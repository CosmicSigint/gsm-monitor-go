package main

import (
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"gsmsniff/internal/dsp"
	"gsmsniff/internal/gsm"
	"gsmsniff/internal/sniff"
	"gsmsniff/internal/source"
)

// inputStats checks the raw samples before any DSP.
type inputStats struct {
	n, bad, zero, clip int64
	pw                 float64
	peak               float64
	dcI, dcQ           float64
}

func (s *inputStats) add(x []complex64) {
	for _, v := range x {
		i, q := float64(real(v)), float64(imag(v))
		p := i*i + q*q
		if !(p < 1e12) { // also true for NaN
			s.bad++
			continue
		}
		if p == 0 {
			s.zero++
		}
		if m := math.Max(math.Abs(i), math.Abs(q)); m > s.peak {
			s.peak = m
		}
		if math.Abs(i) >= 0.999 || math.Abs(q) >= 0.999 {
			s.clip++
		}
		s.pw += p
		s.dcI += i
		s.dcQ += q
	}
	s.n += int64(len(x))
}

func db(x float64) float64 { return 10 * math.Log10(x+1e-20) }

// problem names an input fault. fatal means nothing downstream can work.
func (s *inputStats) problem() (msg string, fatal bool) {
	n := float64(max(1, s.n))
	switch {
	case s.n == 0:
		return "no samples were read", true
	case float64(s.bad)/n > 1e-6:
		return "samples are NaN or absurdly large: the file is probably not fc32. Try -format sc16", true
	case math.Sqrt(s.pw/n) < 1e-5:
		return "almost no signal at all: check antenna, port (-antenna) and -gain", false
	case float64(s.zero)/n > 0.2:
		return fmt.Sprintf("%.0f%% of samples are exactly zero: dropouts, or the wrong -format", 100*float64(s.zero)/n), false
	case s.peak < 1.02 && float64(s.clip)/n > 1e-3:
		return fmt.Sprintf("%.2f%% of samples are at full scale: the receiver is probably clipping, try a lower -gain", 100*float64(s.clip)/n), false
	}
	return "", false
}

// chanDebug collects per-ARFCN detail that normal operation does not need.
type chanDebug struct {
	pw       float64
	n        int
	foff     []float64
	snr      []float64
	merr     [27]int
	attempts []string
	maxLines int
}

func newChanDebug(cs *chanState, lines int) *chanDebug {
	d := &chanDebug{maxLines: lines}
	cs.asm.Trace = d.trace
	return d
}

func (d *chanDebug) addPower(y []complex128) {
	for _, v := range y {
		d.pw += real(v)*real(v) + imag(v)*imag(v)
	}
	d.n += len(y)
}

func (d *chanDebug) addBurst(b sniff.DetBurst) {
	d.merr[b.MidErr]++
	if len(d.foff) < 20000 {
		d.foff = append(d.foff, b.FoffHz)
		d.snr = append(d.snr, b.SNRdB)
	}
}

func (d *chanDebug) trace(a sniff.Attempt) {
	if len(d.attempts) >= d.maxLines {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "blk mid=%d TSC=%d", a.Bursts[0].Mid, a.Bursts[0].TSC)
	var grid, foff, merr, snr []string
	for k, x := range a.Bursts {
		grid = append(grid, fmt.Sprintf("%+d", x.Mid-a.Bursts[0].Mid-k*sniff.FrameLen))
		foff = append(foff, fmt.Sprintf("%.0f", x.FoffHz))
		merr = append(merr, fmt.Sprint(x.MidErr))
		snr = append(snr, fmt.Sprintf("%.0f", x.SNRdB))
	}
	fmt.Fprintf(&b, " grid=[%s] foffHz=[%s] midErr=[%s] snr=[%s] ", strings.Join(grid, " "),
		strings.Join(foff, " "), strings.Join(merr, " "), strings.Join(snr, " "))
	switch {
	case a.FireOK:
		fmt.Fprintf(&b, "FIRE=OK %s (%d/456 bit errors)", a.Name, a.Flips)
	case len(a.Bursts) == 4:
		fmt.Fprintf(&b, "FIRE=fail (%d/456 bits disagree)", a.Flips)
	case a.HasSlip:
		fmt.Fprintf(&b, "NO CHAIN: burst %d of 4 is %+d samples off the frame grid", len(a.Bursts)+1, a.Slip)
	default:
		fmt.Fprintf(&b, "NO CHAIN: burst %d of 4 not detected", len(a.Bursts)+1)
	}
	d.attempts = append(d.attempts, b.String())
}

func quantile(x []float64, q float64) float64 {
	if len(x) == 0 {
		return math.NaN()
	}
	s := slices.Clone(x)
	slices.Sort(s)
	return s[int(q*float64(len(s)-1))]
}

// histogram prints the most common entries of m, largest first.
func histogram[K int | string](m map[K]int, format string, limit int) string {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b K) int {
		if m[a] != m[b] {
			return m[b] - m[a]
		}
		if a < b {
			return -1
		}
		return 1
	})
	var out []string
	for i, k := range keys {
		if i == limit {
			out = append(out, "...")
			break
		}
		out = append(out, fmt.Sprintf(format+" x%d", k, m[k]))
	}
	return strings.Join(out, ", ")
}

func (p *pipeline) debugReport() {
	w := os.Stderr
	in := &p.input
	n := float64(max(1, in.n))
	wall := time.Since(p.start).Seconds()
	air := float64(p.total) / p.fs
	fmt.Fprintf(w, "\n===== DEBUG REPORT =====\n")
	fmt.Fprintf(w, "INPUT   %.2f s at %.3f MS/s; level %.1f dBFS rms, peak %.3f, at full scale %.3f%%, zero %.2f%%, NaN %d, DC %.1f dBFS\n",
		air, p.fs/1e6, db(in.pw/n), in.peak, 100*float64(in.clip)/n, 100*float64(in.zero)/n, in.bad,
		db((in.dcI*in.dcI+in.dcQ*in.dcQ)/n/n))
	fmt.Fprintf(w, "SPEED   %.2fx real time on %d workers", air/wall, p.workers)
	if b, ok := p.src.(*source.Buffered); ok {
		fmt.Fprintf(w, "; USRP overflows %d (%d samples), dropped because decoding is behind %d samples",
			b.Overflows(), b.HardwareLost(), b.Dropped.Load())
	}
	fmt.Fprintf(w, "%s\n", p.lossNote())
	fmt.Fprintf(w, "GATES   -threshold %.2f -verify %.2f\n", p.threshold, p.verify)
	bad, fatal := in.problem()
	if bad != "" {
		fmt.Fprintf(w, "  ==> INPUT: %s\n", bad)
	}

	var floor []float64
	for _, cs := range p.chans {
		if cs.dbg != nil && cs.dbg.n > 0 {
			floor = append(floor, db(cs.dbg.pw/float64(cs.dbg.n)))
		}
	}
	med := quantile(floor, 0.5)
	for _, cs := range p.chans {
		if cs.dbg != nil {
			p.debugChannel(cs, med, len(floor), fatal)
		}
	}
	fmt.Fprintf(w, "========================\n")
}

func (p *pipeline) debugChannel(cs *chanState, med float64, nch int, fatal bool) {
	w := os.Stderr
	d, ds, as := cs.dbg, &cs.det.Stats, &cs.asm.Stats
	pw := db(d.pw / float64(max(1, d.n)))
	fmt.Fprintf(w, "\nARFCN %d (%.1f MHz)\n", cs.arfcn, cs.freq/1e6)
	fmt.Fprintf(w, "  1 power   %.1f dBFS", pw)
	if nch >= 5 {
		fmt.Fprintf(w, " (%+.1f dB vs median of %d debugged ARFCNs)", pw-med, nch)
	}
	if gsm.Uplink() {
		fmt.Fprintf(w, "\n  2 FCCH    n/a (downlink-only channel; not searched on the uplink)")
	} else {
		hits := cs.fcch.Hits
		sched := dsp.OnSchedule(hits)
		var fo []float64
		for _, h := range hits {
			fo = append(fo, h.OffHz)
		}
		fmt.Fprintf(w, "\n  2 FCCH    %d tones, %d on the 10/11-frame schedule, best coherence %.2f", len(hits), sched, cs.fcch.MaxCoh)
		if len(hits) > 0 {
			fmt.Fprintf(w, ", carrier offset %+.0f Hz", quantile(fo, 0.5))
		}
		if cs.fcch.CWSamples*20 > d.n {
			fmt.Fprintf(w, " (plus a steady tone: spur or bare carrier)")
		}
	}
	var near []string
	for i := 12; i < 20; i++ {
		near = append(near, fmt.Sprintf("%.2f:%d", float64(i)/20, ds.Hist[i]))
	}
	fmt.Fprintf(w, "\n  3 detect  best correlation %.2f; %d peaks over threshold; by level %s\n", ds.Best, ds.Above, strings.Join(near, " "))
	fmt.Fprintf(w, "  4 verify  %d bursts accepted, %d rejected", ds.Accepted, ds.Rejected)
	if ds.Accepted > 0 {
		tsc := map[int]int{}
		for t, c := range ds.TSC {
			if c > 0 {
				tsc[t] = c
			}
		}
		fmt.Fprintf(w, "; TSC %s; offset %+.0f Hz (10-90%%: %+.0f..%+.0f); SNR %.0f dB",
			histogram(tsc, "%d", 4), quantile(d.foff, .5), quantile(d.foff, .1), quantile(d.foff, .9), quantile(d.snr, .5))
	}
	missing := as.Reach[1] + as.Reach[2] + as.Reach[3]
	fmt.Fprintf(w, "\n  5 chain   %d starts: %d complete (4 bursts 5000 samples apart), %d broken after 1/2/3 bursts: %d/%d/%d",
		as.Starts, as.Reach[4], missing, as.Reach[1], as.Reach[2], as.Reach[3])
	slips := 0
	for _, c := range as.Slips {
		slips += c
	}
	if slips > 0 {
		fmt.Fprintf(w, "\n            %d partners exist but OFF the grid, by samples: %s", slips, histogram(as.Slips, "%+d", 6))
	}
	fmt.Fprintf(w, "\n            starts per slot %v", as.PerSlot)
	fmt.Fprintf(w, "\n  6 FIRE    %d blocks valid, %d failed", as.Decoded, as.FireFail)
	if as.Decoded > 0 {
		fmt.Fprintf(w, "; %.1f/456 bit errors per valid block", float64(as.FlipsOK)/float64(as.Decoded))
	}
	if as.FireFail > 0 {
		fmt.Fprintf(w, "; %.0f/456 per failed one (random data gives ~%d)", float64(as.FlipsFail)/float64(as.FireFail), randomFlips)
	}
	fmt.Fprintf(w, "\n  7 L2      %d BCCH/CCCH frames: %s", as.Output, histogram(as.Names, "%s", 12))
	if as.Extra > 0 {
		if p.allChans {
			fmt.Fprintf(w, "; +%d other-channel frames forwarded (SDCCH/SACCH)", as.Extra)
		} else {
			fmt.Fprintf(w, " (+%d other-channel blocks decoded; add -all-channels to forward them)", as.Extra)
		}
	}
	fmt.Fprintln(w)
	for _, l := range d.attempts {
		fmt.Fprintln(w, "    "+l)
	}
	v := p.verdict(cs, slips)
	if fatal {
		v = "fix the INPUT problem above first"
	}
	fmt.Fprintf(w, "  ==> %s\n", v)
}

// randomFlips is the typical Viterbi disagreement for bits that are not an xCCH
// block at all, measured in TestRandomFlips.
const randomFlips = 61

// verdict names the first stage that fails and what to do about it.
func (p *pipeline) verdict(cs *chanState, slips int) string {
	ds, as := &cs.det.Stats, &cs.asm.Stats
	c0 := dsp.IsBCCH(cs.fcch.Hits)
	stretch := float64(p.total) / p.fs / float64(p.gaps+1)
	merr := 0
	for i, seen := 0, 0; i < 27; i++ {
		if seen += cs.dbg.merr[i]; seen*2 >= ds.Accepted {
			merr = i
			break
		}
	}
	gates := ""
	lowGates := p.threshold < 0.75 || p.verify < 0.80
	if lowGates {
		gates = ". Put -threshold and -verify back to their defaults (0.75, 0.80)"
	}
	medSNR := quantile(cs.dbg.snr, .5)
	ratio, rateOK := dsp.RateError(cs.fcch.Hits)
	switch {
	case as.Output > 0:
		return fmt.Sprintf("OK: %d L2 frames", as.Output)
	case lowGates && ds.Accepted >= 8 && medSNR < 3:
		// Noise admitted by a sub-default gate; every later stat (chains,
		// "slips", the FCCH tag) is then unreliable, so say this first.
		return fmt.Sprintf("GATES TOO LOW: at -threshold %.2f -verify %.2f the accepted bursts are noise "+
			"(median SNR %.0f dB, midamble errors ~%d/26), which cannot form real chains. Re-run at the "+
			"defaults 0.75/0.80 -- only a genuinely strong carrier (SNR 8 dB+) decodes", p.threshold, p.verify, medSNR, merr)
	case p.gaps > 0 && stretch < 0.25:
		return fmt.Sprintf("SAMPLES ARE BEING LOST: unbroken stretches average %.0f ms and a BCCH cycle needs 235 ms. "+
			"Decode fewer ARFCNs, lower -rate, or record to a file first", 1000*stretch)
	case float64(p.total)/p.fs < 0.25:
		return "capture too short: the BCCH repeats every 235 ms, use at least 0.5 s"
	case rateOK && math.Abs(ratio-1) > 0.01:
		return fmt.Sprintf("WRONG SAMPLE RATE: the FCCH spacing says the signal was recorded at about %.4g MS/s, not %.4g. Fix -rate",
			ratio*p.fs/1e6, p.fs/1e6)
	case as.Decoded > 0 && (gsm.Uplink() || as.Extra >= as.Output):
		// Dedicated signalling decodes (normal on the uplink, which has no
		// BCCH/CCCH). This is success, not an anomaly.
		return fmt.Sprintf("OK: %d signalling blocks decoded (%d BCCH/CCCH, %d SDCCH/SACCH/FACCH). "+
			"Forward the latter with -all-channels; read identities with -ids", as.Decoded, as.Output, as.Extra)
	case as.Decoded > 0:
		return "BLOCKS DECODE, BUT ARE NOT BCCH/CCCH MESSAGES: other channel types, or a test signal with the wrong bit order in each octet"
	case !c0 && ds.Accepted < 8:
		return "NO GSM SEEN: no FCCH and almost no bursts. Nothing here, too weak, or a wideband (UMTS/LTE) carrier. Run -scan"
	case !c0 && merr > 3:
		return "NOISE: the accepted bursts do not match their midamble" + gates
	case c0 && ds.Accepted < 8:
		return "BCCH CARRIER SEEN BUT NO BURSTS: check stage 3; if the best correlation is just under -threshold the signal is weak or distorted"
	case medSNR < 3:
		// Bursts are at or below the noise floor: the scattered off-grid
		// "partners" below are noise, not genuine timing slips, so don't blame
		// the rate or lost samples here.
		return fmt.Sprintf("SIGNAL TOO WEAK: accepted bursts sit at the noise floor (median SNR %.0f dB), so they "+
			"do not line up into chains. This ARFCN is ~%.0f dB below a decodable carrier; it is a distant cell or "+
			"the skirt of a strong neighbour, not something more antenna/gain fixes without overloading the strong one", medSNR, 12-medSNR)
	case slips > as.Reach[4]:
		return "TIMING SLIPS: bursts are there but not one frame apart. Samples were lost while recording, or -rate is not the real rate"
	case as.Reach[4] == 0:
		return "NO CHAINS: bursts too sparse for 4 in a row. Weak/fading signal, or a mostly idle traffic carrier"
	case !c0:
		return "NOT A BCCH CARRIER: clean bursts but no FCCH, so this is a traffic carrier. No BCCH/CCCH exists here; decode the cell's BCCH ARFCN (see -scan)"
	case merr > 1 || quantile(cs.dbg.snr, .5) < 6:
		return "BCCH CARRIER, TOO MANY BIT ERRORS: improve the signal (antenna, gain, interference from a neighbour)"
	default:
		return "BCCH CARRIER, CLEAN BURSTS, NO VALID BLOCK: this points at the decoder. Please send this whole report"
	}
}
