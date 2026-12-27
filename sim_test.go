package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"math/cmplx"
	"math/rand"
	"os"
	"os/exec"
	"strings"
	"testing"

	"gsmsniff/internal/dsp"
	"gsmsniff/internal/gsm"
	"gsmsniff/internal/sniff"
)

// sim describes a synthetic BCCH carrier as a radio would capture it.
type sim struct {
	fs     float64
	snr    float64 // dB, in the 200 kHz channel
	offHz  float64 // receiver frequency error
	echoes bool    // COST-207 typical-urban profile, random phases/fading
	lose   bool    // drop 1056 samples every 40 ms, unreported
	half   bool    // transmit timeslots 0-3 only
	noC0   bool    // traffic carrier: no FCCH, random data everywhere
	mf     int     // 51-multiframes (235 ms each)
	seed   int64
}

const (
	simARFCN  = 62
	simOffset = 400e3 // carrier position relative to the capture centre
)

var (
	siBody   = []byte{0x49, 0x06, 0x1b, 0x00, 0x01, 0x00, 0xf1, 0x10, 0x00, 0x01, 0x58, 0x04, 0x3c, 0x55, 0x65, 0x04, 0xa5, 0x00, 0x00, 0x3c, 0x2b, 0x2b, 0x2b}
	pageBody = []byte{0x31, 0x06, 0x21, 0x00, 0x08, 0x09, 0x10, 0x10, 0x00, 0x00, 0x00, 0x21, 0x43, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b}
)

func (s sim) samples() []complex64 {
	rng := rand.New(rand.NewSource(s.seed))
	const up = 16
	const tsc = 3
	nb := func(data []byte) []byte {
		b := make([]byte, 148)
		if data == nil {
			data = make([]byte, 114)
			for i := range data {
				data[i] = byte(rng.Intn(2))
			}
		}
		copy(b[3:60], data[:57])
		copy(b[88:145], data[57:])
		copy(b[61:87], gsm.TrainingSequences[tsc][:])
		b[60], b[87] = 1, 1
		return b
	}
	si, page := gsm.XcchEncode(siBody), gsm.XcchEncode(pageBody)
	frames := 51 * s.mf
	bb := make([]complex128, frames*8*2500+2500) // 156.25 symbols * 16
	for f := 0; f < frames; f++ {
		for ts := 0; ts < 8; ts++ {
			if s.half && ts > 3 {
				continue
			}
			bits := nb(nil)
			if m := f % 51; ts == 0 && !s.noC0 {
				switch {
				case m == 50:
					continue
				case m%10 == 0:
					bits = make([]byte, 148)
				case m%10 == 1:
					copy(bits[61:87], make([]byte, 26)) // stand-in for SCH
				case m < 6:
					bits = nb(si[m-2])
				default:
					bits = nb(page[((m%10)-2)%4])
				}
			}
			x := dsp.Modulate(bits, up)
			at := (f*8+ts)*2500 + 100
			ph := cmplx.Exp(complex(0, 2*math.Pi*rng.Float64()))
			for i, v := range x {
				bb[at+i] += v * ph
			}
		}
	}
	if s.echoes {
		out := make([]complex128, len(bb))
		for _, p := range [][2]float64{{0, -3}, {.2, 0}, {.5, -2}, {1.6, -6}, {2.3, -8}, {5, -10}} {
			g := complex(rng.NormFloat64(), rng.NormFloat64()) * complex(math.Pow(10, p[1]/20)/2.5, 0)
			d := int(math.Round(p[0] * 1e-6 * up * gsm.SymbolRate))
			for i := d; i < len(bb); i++ {
				out[i] += g * bb[i-d]
			}
		}
		bb = out
	}
	var pw float64
	for _, v := range bb {
		pw += real(v)*real(v) + imag(v)*imag(v)
	}
	pw /= float64(len(bb))
	sigma := math.Sqrt(pw / math.Pow(10, s.snr/10) * s.fs / 200e3 / 2)
	scale := 0.1 / math.Sqrt(pw)
	step := up * gsm.SymbolRate / s.fs
	start := rng.Float64() * 20000 // arbitrary alignment
	n := int((float64(len(bb))-start)/step) - 2
	out := make([]complex64, 0, n)
	for i := 0; i < n; i++ {
		t := start + float64(i)*step
		k := int(t)
		v := bb[k] + (bb[k+1]-bb[k])*complex(t-float64(k), 0)
		v *= cmplx.Exp(complex(0, 2*math.Pi*math.Mod((simOffset+s.offHz)/s.fs*float64(i), 1)))
		v += complex(sigma*rng.NormFloat64(), sigma*rng.NormFloat64())
		if per := int(0.04 * s.fs); s.lose && i%per < 1056 {
			continue
		}
		out = append(out, complex64(v*complex(scale, 0)))
	}
	return out
}

type memSource struct {
	x      []complex64
	fs, fc float64
}

func (m *memSource) Read(b []complex64) (int, error) {
	n := copy(b, m.x)
	m.x = m.x[n:]
	if len(m.x) == 0 {
		return n, io.EOF
	}
	return n, nil
}
func (m *memSource) Lost() int64         { return 0 }
func (m *memSource) Overflows() int      { return 0 }
func (m *memSource) SampleRate() float64 { return m.fs }
func (m *memSource) CenterFreq() float64 { return m.fc }
func (m *memSource) Close() error        { return nil }

func receive(x []complex64, fs, thr, ver float64, cfg ...func(*pipeline)) (*pipeline, *chanState) {
	f, _ := gsm.DownlinkHz(simARFCN)
	p := &pipeline{fs: fs, chanRate: gsm.ChannelRate(osr), workers: 1, threshold: thr, verify: ver}
	cs := &chanState{arfcn: simARFCN, freq: f, off: simOffset, ch: dsp.NewChannel(simOffset, fs, p.chanRate),
		det: dsp.NewDetector(), fcch: dsp.NewFCCH(p.chanRate), asm: sniff.NewAssembler()}
	cs.det.Threshold, cs.det.VerifyMin, cs.det.Floor = thr, ver, 0.6
	cs.dbg = newChanDebug(cs, 5)
	p.chans = []*chanState{cs}
	for _, c := range cfg {
		c(p)
	}
	p.onFrame = func(cs *chanState, ts int) {
		if ts != 0 {
			cs.bad++
		}
	}
	src := &memSource{x: x, fs: fs}
	buf := make([]complex64, 70001)
	for {
		n, err := src.Read(buf)
		p.input.add(buf[:n])
		p.run(buf[:n], false)
		p.total += int64(n)
		if err != nil {
			break
		}
	}
	p.run(nil, true)
	return p, cs
}

const fsClean = 4 * 13e6 / 12 // 4.333 MS/s

func check(t *testing.T, name string, s sim, minFrames int, verdict string) {
	t.Run(name, func(t *testing.T) {
		p, cs := receive(s.samples(), s.fs, 0.75, 0.80)
		slips := 0
		for _, c := range cs.asm.Stats.Slips {
			slips += c
		}
		v := p.verdict(cs, slips)
		t.Logf("%d frames of ~%d; %s", cs.nFrame, 10*s.mf, v)
		if n := cs.nFrame; n > 0 && !s.lose && (!cs.hasTS0 || cs.bad != 0) {
			t.Fatalf("%d of %d frames not on timeslot 0", cs.bad, n)
		}
		if cs.nFrame < minFrames || !strings.HasPrefix(v, verdict) {
			p.debugReport()
			t.Fatalf("want >= %d frames and verdict %q", minFrames, verdict)
		}
	})
}

func TestReceive(t *testing.T) {
	base := sim{fs: fsClean, snr: 20, mf: 3, seed: 1}
	with := func(f func(*sim)) sim { s := base; f(&s); return s }
	for i := int64(0); i < 6; i++ { // random alignments
		check(t, fmt.Sprintf("align%d", i), with(func(s *sim) { s.seed = 10 + i; s.offHz = 1700 }), 28, "OK")
	}
	check(t, "snr9", with(func(s *sim) { s.snr = 9 }), 27, "OK")
	check(t, "offset-6k", with(func(s *sim) { s.offHz = -6000 }), 27, "OK")
	check(t, "rate5M", with(func(s *sim) { s.fs = 5e6 }), 28, "OK")
	check(t, "rate2M", with(func(s *sim) { s.fs = 2e6 }), 28, "OK")
	check(t, "4of8slots", with(func(s *sim) { s.half = true; s.snr = 40 }), 28, "OK")
	check(t, "traffic", with(func(s *sim) { s.noC0 = true }), 0, "NOT A BCCH")
	check(t, "noise", with(func(s *sim) { s.snr = -40 }), 0, "NO GSM")
	check(t, "loss", with(func(s *sim) { s.lose = true }), 0, "")
}

func TestLowGatesAreDiagnosed(t *testing.T) {
	s := sim{fs: fsClean, snr: -40, mf: 2, seed: 3}
	p, cs := receive(s.samples(), s.fs, 0.5, 0.5)
	if v := p.verdict(cs, 0); !strings.HasPrefix(v, "GATES TOO LOW") && !strings.HasPrefix(v, "NOISE") {
		t.Fatalf("%d bursts, verdict %q", cs.det.Stats.Accepted, v)
	}
}

func TestWrongRateIsDiagnosed(t *testing.T) {
	s := sim{fs: fsClean, snr: 25, mf: 3, seed: 4}
	p, cs := receive(s.samples(), s.fs*0.95, 0.75, 0.80)
	// The carrier also moves when the rate is wrong; it stays inside the search range here.
	if v := p.verdict(cs, 0); !strings.HasPrefix(v, "WRONG SAMPLE RATE") {
		p.debugReport()
		t.Fatalf("verdict %q", v)
	}
}

func TestPagingIMSIExtraction(t *testing.T) {
	var buf bytes.Buffer
	s := sim{fs: fsClean, snr: 25, mf: 3, seed: 2}
	p, _ := receive(s.samples(), s.fs, 0.75, 0.80, func(p *pipeline) {
		p.imsi, p.idAll, p.imsiW, p.seen = true, true, &buf, map[string]bool{}
	})
	if !strings.Contains(buf.String(), "001010000001234") {
		t.Fatalf("IMSI not printed; got:\n%s", buf.String())
	}
	if p.nIMSI == 0 {
		t.Fatal("no IMSI counted")
	}
}

func TestRandomFlips(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	sum := 0
	for i := 0; i < 200; i++ {
		var b [4][]float32
		for k := range b {
			b[k] = make([]float32, 114)
			for j := range b[k] {
				b[k][j] = float32(1 - 2*rng.Intn(2))
			}
		}
		_, _, f := gsm.XcchDecode(b)
		sum += f
	}
	if m := sum / 200; m < randomFlips-4 || m > randomFlips+4 {
		t.Fatalf("random blocks flip %d bits, constant says %d", m, randomFlips)
	}
}

// TestSweep prints decode rates; set GSM_SWEEP=1, and GSM_OLD=<binary> to run
// another build on the same signals.
func TestSweep(t *testing.T) {
	if os.Getenv("GSM_SWEEP") == "" {
		t.Skip()
	}
	old := os.Getenv("GSM_OLD")
	for _, echo := range []bool{false, true} {
		for _, snr := range []float64{30, 20, 15, 12, 10, 8, 6} {
			got, prev, want := 0, 0, 0
			for seed := int64(0); seed < 12; seed++ {
				s := sim{fs: fsClean, snr: snr, echoes: echo, mf: 2, seed: 100 + seed, offHz: 1700}
				x := s.samples()
				_, cs := receive(x, s.fs, 0.75, 0.80)
				got += cs.nFrame
				want += 20
				if old != "" {
					raw := make([]byte, 0, 8*len(x))
					for _, v := range x {
						raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(real(v)))
						raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(imag(v)))
					}
					os.WriteFile("/tmp/sweep.cfile", raw, 0o600)
					o, _ := exec.Command(old, "-file", "/tmp/sweep.cfile", "-rate", fmt.Sprint(s.fs), "-center", "947000000", "-arfcns", "62").CombinedOutput()
					var b, c, f int
					if i := strings.Index(string(o), "MHz): "); i >= 0 {
						fmt.Sscanf(string(o)[i+6:], "%d bursts, %d block candidates, %d decoded", &b, &c, &f)
					}
					prev += f
				}
			}
			t.Logf("echoes=%-5v SNR %2.0f dB: new %3d/%d  old %3d/%d", echo, snr, got, want, prev, want)
		}
	}
}

func TestSingleChannelTuning(t *testing.T) {
	for _, rate := range []float64{singleRate, 1.3e6, 1e6, 26e6} {
		f := 955e6
		c := singleCenter(f, rate)
		if f-100e3 < c-rate/2 || f+100e3 > c+rate/2 {
			t.Errorf("rate %.0f: carrier not inside the band around %.0f", rate, c)
		}
		if d := c - f; d != 0 && d < 200e3 {
			t.Errorf("rate %.0f: DC spur falls %.0f Hz from the carrier", rate, d)
		}
	}
	for _, c := range []struct {
		mhz  float64
		want int
	}{{955.0, 100}, {935.2, 1}, {959.8, 124}, {955.1, 0}, {960.0, 0}, {1805.2, 0}} {
		n, err := gsm.NearestARFCN(toHz(c.mhz))
		if n != c.want || (err == nil) != (c.want != 0) {
			t.Errorf("%.1f MHz: got %d, %v", c.mhz, n, err)
		}
	}
}

func TestPlanTuning(t *testing.T) {
	const r8 = singleRate
	mhz := func(x float64) float64 { return x * 1e6 }
	near := func(a, b float64) bool { return a > b-1 && a < b+1 }

	// The reported bug: -uhd -arfcn 975 (E-GSM, 925.2 MHz) must tune near there,
	// NOT the 947.4 MHz band default.
	if c, rate, _ := planTuning(true, false, false, []int{975}, 975, 0, 0); !near(c, mhz(925.7)) || !near(rate, r8) {
		t.Errorf("arfcn 975: centre %.4f MHz rate %.4f, want ~925.7 / %.4f", c/1e6, rate, r8)
	}
	// Explicit -center wins and is never clobbered.
	if c, _, _ := planTuning(true, true, false, []int{975}, 975, mhz(925.0), 0); !near(c, mhz(925.0)) {
		t.Errorf("explicit centre overwritten: %.4f MHz", c/1e6)
	}
	// A range widens and centres on the span.
	if c, rate, _ := planTuning(true, false, false, []int{40, 60}, -1, 0, 0); !near(c, mhz(945.0)) || !near(rate, mhz(4.5)) {
		t.Errorf("range 40-60: centre %.4f MHz rate %.4f MS/s, want 945.0 / 4.5", c/1e6, rate/1e6)
	}
	// File mode (not UHD) never tunes; it falls back to the band default.
	if c, rate, _ := planTuning(false, false, false, []int{975}, 975, 0, 0); !near(c, gsm.DefaultCenterHz()) || rate != 0 {
		t.Errorf("file mode: centre %.4f MHz rate %.4f, want default / 0", c/1e6, rate)
	}
}

func TestAllChannelsGate(t *testing.T) {
	si3 := []byte{0x49, 0x06, 0x1b, 0x00, 0x01, 0x00, 0xf1, 0x10, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	dcch := []byte{0x01, 0x03, 0x0d, 0x06, 0x21, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	frames := []sniff.Frame{
		{FirstMid: 1000, Channel: gsm.GSMTAPChannelBCCH, Name: "SI3", Primary: true, L2: si3},
		{FirstMid: 1625, Channel: gsm.GSMTAPChannelSDCCH, Name: "RR", Primary: false, L2: dcch},
	}
	count := func(all bool) int {
		var buf bytes.Buffer
		p := &pipeline{jw: bufio.NewWriter(&buf), seen: map[string]bool{}, allChans: all}
		cs := &chanState{arfcn: 1, freq: 935.2e6}
		p.output(cs, frames)
		p.jw.Flush()
		return strings.Count(buf.String(), "\n")
	}
	if n := count(false); n != 1 {
		t.Errorf("default: forwarded %d frames, want 1 (BCCH/CCCH only)", n)
	}
	if n := count(true); n != 2 {
		t.Errorf("-all-channels: forwarded %d frames, want 2", n)
	}
}

func TestImsiFromLapdmWithoutAllChannels(t *testing.T) {
	// A non-primary SDCCH block (TMSI Realloc Cmd carrying an IMSI).
	realloc := []byte{0x03, 0x03, 0x41, 0x05, 0x1a, 0x00, 0xf1, 0x10, 0x00, 0x01,
		0x08, 0x09, 0x10, 0x10, 0x10, 0x32, 0x54, 0x76, 0x98, 0, 0, 0, 0}
	var imsiBuf, jsonBuf bytes.Buffer
	p := &pipeline{jw: bufio.NewWriter(&jsonBuf), seen: map[string]bool{}, imsi: true, idAll: true,
		imsiW: &imsiBuf, allChans: false}
	cs := &chanState{arfcn: 56, freq: 946.2e6}
	p.output(cs, []sniff.Frame{{FirstMid: 1000, Channel: gsm.GSMTAPChannelSDCCH,
		Name: "MM", Primary: false, L2: realloc}})
	p.jw.Flush()
	if !strings.Contains(imsiBuf.String(), "001010123456789") {
		t.Errorf("IMSI not printed from SDCCH without -all-channels; got %q", imsiBuf.String())
	}
	if jsonBuf.Len() != 0 {
		t.Errorf("SDCCH frame should not be forwarded without -all-channels; got %q", jsonBuf.String())
	}
	if p.nIMSI != 1 {
		t.Errorf("nIMSI=%d want 1", p.nIMSI)
	}
}

func TestIdFilter(t *testing.T) {
	// Paging type 1 carrying both an IMSI and a TMSI.
	l2 := []byte{0x4d, 0x06, 0x21, 0x00, 0x08, 0x09, 0x10, 0x10, 0x10, 0x32, 0x54,
		0x76, 0x98, 0x17, 0x05, 0xf4, 0xde, 0xad, 0xbe, 0xef, 0, 0, 0}
	// Identity Response carrying an IMEI (type 3 -> IMEISV; use type 2 IMEI here).
	imei := []byte{0x01, 0x00, 0x2d, 0x05, 0x19, 0x08, 0x0a, 0x10, 0x10, 0x10, 0x32,
		0x54, 0x76, 0x98, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b}
	run := func(spec string, frame []byte, ch int, name string) string {
		var buf bytes.Buffer
		kinds := map[string]bool{}
		all := false
		for _, p := range strings.Split(spec, ",") {
			switch p {
			case "all", "both":
				all = true
			case "imsi":
				kinds["IMSI"] = true
			case "tmsi":
				kinds["TMSI"] = true
			case "imei":
				kinds["IMEI"], kinds["IMEISV"] = true, true
			}
		}
		p := &pipeline{seen: map[string]bool{}, imsi: true, idAll: all, idKinds: kinds, imsiW: &buf,
			jw: bufio.NewWriter(&bytes.Buffer{})}
		p.output(&chanState{arfcn: 1}, []sniff.Frame{{Channel: ch, Name: name, Primary: ch == gsm.GSMTAPChannelCCCH, L2: frame}})
		return buf.String()
	}
	for _, c := range []struct{ spec, want, notWant string }{
		{"imsi", "IMSI", "TMSI"},
		{"tmsi", "TMSI", "IMSI"},
		{"both", "IMSI", ""},
		{"imsi,tmsi", "TMSI", ""},
	} {
		got := run(c.spec, l2, gsm.GSMTAPChannelCCCH, "Paging1")
		if !strings.Contains(got, c.want) || (c.notWant != "" && strings.Contains(got, c.notWant)) {
			t.Errorf("spec %q: got %q, want contains %q and not %q", c.spec, got, c.want, c.notWant)
		}
	}
	if !strings.Contains(run("both", l2, gsm.GSMTAPChannelCCCH, "Paging1"), "TMSI") {
		t.Error("both should print the TMSI too")
	}
	// IMEI prints under -ids imei and all, but not under imsi/tmsi.
	if got := run("imei", imei, gsm.GSMTAPChannelSDCCH, "MM"); !strings.Contains(got, "IMEI") {
		t.Errorf("imei filter should print IMEI, got %q", got)
	}
	if got := run("imsi,tmsi", imei, gsm.GSMTAPChannelSDCCH, "MM"); strings.Contains(got, "IMEI") {
		t.Errorf("imsi,tmsi must not print IMEI, got %q", got)
	}
	if got := run("all", imei, gsm.GSMTAPChannelSDCCH, "MM"); !strings.Contains(got, "IMEI") {
		t.Errorf("all should print IMEI, got %q", got)
	}
}
