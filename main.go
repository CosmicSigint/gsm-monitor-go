// Command gsmsniff is a self-contained multi-ARFCN GSM downlink receiver for the
// USRP B210. It reads IQ from a capture file or live from the B210 (via libuhd,
// the Ettus driver, NOT GNU Radio), splits the GSM900 downlink into its 200 kHz
// ARFCNs, demodulates normal bursts, and decodes BCCH/CCCH blocks into L2
// frames, output as GSMTAP (for Wireshark) and/or JSON.
//
//	go build                 # file mode only
//	go build -tags uhd       # + live B210 (needs libuhd)
package main

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"gsmsniff/internal/dsp"
	"gsmsniff/internal/gsm"
	"gsmsniff/internal/sniff"
	"gsmsniff/internal/source"
)

const (
	osr    = 4     // samples per symbol after channelization
	window = 10000 // detector window, samples (2 TDMA frames)
)

type chanState struct {
	arfcn  int
	freq   float64
	off    float64 // offset from the capture centre
	ch     *dsp.Channel
	det    *dsp.Detector
	fcch   *dsp.FCCH
	asm    *sniff.Assembler
	buf    []complex128
	base   int // global channel-sample index of buf[0]
	seg    int // global index where the current unbroken stretch began
	ts0    int // midamble position of timeslot 0 (mod frame), if known
	hasTS0 bool
	nFrame int
	nTCH   int // traffic bursts forwarded
	bad    int // test only
	dbg    *chanDebug
}

func main() {
	var (
		file      = flag.String("file", "", "input capture file")
		format    = flag.String("format", "fc32", "capture file format: fc32 (.cfile) or sc16 (UHD 'short')")
		useUHD    = flag.Bool("uhd", false, "capture live from the B210 (needs -tags uhd build)")
		uhdArgs   = flag.String("args", "type=b200", "UHD device args")
		useRTL    = flag.Bool("rtlsdr", false, "capture live from an RTL-SDR (needs -tags rtlsdr build)")
		rtlIndex  = flag.Int("rtl-dev", 0, "RTL-SDR device index")
		ppm       = flag.Int("ppm", 0, "RTL-SDR frequency correction in ppm (set this for GSM; dongles drift)")
		rate      = flag.Float64("rate", 26e6, "sample rate (Hz)")
		center    = flag.Float64("center", 0, "centre frequency, Hz or MHz (file: what it was recorded at)")
		bandName  = flag.String("band", "GSM900", "GSM band: GSM900 (default), GSM850, DCS1800, PCS1900, GSM450, GSM480")
		uplink    = flag.Bool("uplink", false, "sniff the uplink (MS->BTS) half of the band instead of the downlink")
		oneARFCN  = flag.Int("arfcn", 0, "decode this single ARFCN; live, also tunes the radio to it")
		oneFreq   = flag.Float64("freq", 0, "same as -arfcn, chosen by carrier frequency (Hz or MHz)")
		gain      = flag.Float64("gain", 40, "RX gain (dB, UHD only)")
		antenna   = flag.String("antenna", "RX2", "RX antenna (UHD only)")
		bufSecs   = flag.Float64("buffer", 1.0, "live: seconds of signal to queue")
		arfcnSpec = flag.String("arfcns", "all", "ARFCNs: 'all', '1,62,95' or '1-20,50-60'")
		gsmtapDst = flag.String("gsmtap", "", "send to host:port (e.g. 127.0.0.1:4729)")
		rawBursts = flag.Bool("bursts", false, "also emit every raw burst (GSMTAP UM_BURST)")
		tch       = flag.Bool("tch", false, "forward traffic-channel bursts (TCH, encrypted or not) as GSMTAP UM_BURST")
		jsonOut   = flag.String("json", "", "write decoded frames as JSON lines ('-' = stdout)")
		threshold = flag.Float64("threshold", 0.75, "midamble correlation threshold (0..1)")
		verifyMin = flag.Float64("verify", 0.80, "midamble bit match to accept a burst (0..1)")
		workers   = flag.Int("workers", runtime.NumCPU(), "parallel channel workers")
		blockSz   = flag.Int("block", 1<<19, "samples per read block")
		debugSpec = flag.String("debug", "", "per-stage report for these ARFCNs ('all', '100', '100-110')")
		debugBlk  = flag.Int("debug-blocks", 12, "with -debug: block attempts to print per ARFCN")
		imsi      = flag.Bool("imsi", false, "print subscriber identities (alias for -ids both)")
		idsFlag   = flag.String("ids", "", "identities to print: imsi,tmsi,imei,all (comma-list ok)")
		allChans  = flag.Bool("all-channels", false, "forward every decoded block (SDCCH/SACCH too), not just BCCH/CCCH")
		bcchOnly  = flag.Bool("bcch-only", false, "only decode ARFCNs where FCCH shows a BCCH carrier (much faster)")
		scan      = flag.Bool("scan", false, "list per-ARFCN power and GSM control carriers, then exit")
		scanSecs  = flag.Float64("scan-secs", 0.5, "seconds of capture to use for -scan")
		quiet     = flag.Bool("quiet", false, "suppress the periodic burst/frame progress line (keeps the final summary)")
	)
	flag.Parse()
	if *useUHD && *useRTL {
		fmt.Fprintln(os.Stderr, "use only one of -uhd and -rtlsdr")
		os.Exit(2)
	}
	live := *useUHD || *useRTL
	if *file == "" && !live {
		fmt.Fprintln(os.Stderr, "need -file <capture>, -uhd, or -rtlsdr")
		flag.Usage()
		os.Exit(2)
	}
	fail := func(what string, err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", what, err)
			os.Exit(1)
		}
	}
	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	*center = toHz(*center)
	// -ids is a comma-separated set of identity kinds to print.
	idKinds := map[string]bool{}
	idAll := false
	spec := strings.ToLower(strings.TrimSpace(*idsFlag))
	if spec == "" && *imsi {
		spec = "all"
	}
	for _, part := range strings.Split(spec, ",") {
		switch strings.TrimSpace(part) {
		case "":
		case "all", "both":
			idAll = true
		case "imsi":
			idKinds["IMSI"] = true
		case "tmsi":
			idKinds["TMSI"] = true
		case "imei":
			idKinds["IMEI"], idKinds["IMEISV"] = true, true
		default:
			fail("-ids", fmt.Errorf("bad value %q in -ids: use imsi, tmsi, imei, all, or a comma-list", part))
		}
	}
	idsOn := idAll || len(idKinds) > 0
	fail("-band", gsm.SetBand(*bandName))
	gsm.SetUplink(*uplink)
	arfcns, err := gsm.ParseARFCNs(*arfcnSpec)
	fail("-arfcns", err)
	single := -1
	if set["arfcn"] || set["freq"] {
		if set["arfcn"] && set["freq"] || set["arfcns"] {
			fail("options", fmt.Errorf("use only one of -arfcn, -freq and -arfcns"))
		}
		if set["freq"] {
			*oneARFCN, err = gsm.NearestARFCN(toHz(*oneFreq))
			fail("-freq", err)
		}
		if _, err := gsm.ChannelHz(*oneARFCN); err != nil {
			fail("-arfcn", err)
		}
		arfcns = []int{*oneARFCN}
		single = *oneARFCN
	}
	var note string
	*center, *rate, note = planTuning(live, set["center"], set["rate"], arfcns, single, *center, *rate)
	if note != "" {
		fmt.Fprintln(os.Stderr, note)
	}
	if *useRTL && *rate > 2.8e6 {
		fmt.Fprintf(os.Stderr, "warning: %.2f MS/s is beyond most RTL-SDRs (~2.4 MS/s). Decode one ARFCN "+
			"(-arfcn N) or a narrow range, or expect dropped samples\n", *rate/1e6)
	}
	debug := map[int]bool{}
	if *debugSpec != "" {
		l, err := gsm.ParseARFCNs(*debugSpec)
		fail("-debug", err)
		for _, a := range l {
			debug[a] = true
		}
	}

	var src source.Source
	switch {
	case *useUHD:
		src, err = source.OpenUHD(*uhdArgs, *rate, *center, *gain, *antenna)
	case *useRTL:
		src, err = source.OpenRTLSDR(*rtlIndex, *rate, *center, *gain, *ppm)
	default:
		src, err = source.OpenFile(*file, *format, *rate, *center)
	}
	fail("source", err)
	fs, fc := src.SampleRate(), src.CenterFreq()
	if math.Abs(fs-*rate) > 1 {
		fmt.Fprintf(os.Stderr, "note: the radio runs at %.3f Hz, not the requested %.3f Hz (handled)\n", fs, *rate)
	}
	if live {
		src = source.NewBuffered(src, *blockSz, *bufSecs)
	}
	defer src.Close()

	chanRate := gsm.ChannelRate(osr)
	p := &pipeline{src: src, fs: fs, chanRate: chanRate, workers: max(1, *workers), live: live,
		rawBursts: *rawBursts, tch: *tch, bcchOnly: *bcchOnly, allChans: *allChans, imsi: idsOn, idAll: idAll, idKinds: idKinds, seen: map[string]bool{}, threshold: *threshold, verify: *verifyMin, start: time.Now()}
	lo, hi := fc-fs/2, fc+fs/2
	skipped := 0
	for _, a := range arfcns {
		f, e := gsm.ChannelHz(a)
		if e != nil || f-100e3 < lo || f+100e3 > hi {
			skipped++
			continue
		}
		cs := &chanState{arfcn: a, freq: f, off: f - fc, ch: dsp.NewChannel(f-fc, fs, chanRate),
			det: dsp.NewDetector(), fcch: dsp.NewFCCH(chanRate), asm: sniff.NewAssembler()}
		cs.det.Threshold, cs.det.VerifyMin = *threshold, *verifyMin
		if debug[a] {
			cs.dbg = newChanDebug(cs, *debugBlk)
			cs.det.Floor = 0.6
		}
		if *tch {
			cs.asm.OnDrop = func(cs *chanState) func(sniff.DetBurst) {
				return func(b sniff.DetBurst) { p.emitTCH(cs, b) }
			}(cs)
		}
		p.chans = append(p.chans, cs)
	}
	if len(p.chans) == 0 {
		fail("-arfcns", fmt.Errorf("no requested ARFCN lies inside the band %.3f-%.3f MHz; check that -center and -rate match the signal", lo/1e6, hi/1e6))
	}
	fmt.Fprintf(os.Stderr, "band %.3f-%.3f MHz: %d ARFCNs (%d..%d), %d outside the band; %d workers\n",
		lo/1e6, hi/1e6, len(p.chans), p.chans[0].arfcn, p.chans[len(p.chans)-1].arfcn, skipped, p.workers)

	if *scan {
		p.scan(int64(*scanSecs*fs), *blockSz)
		return
	}
	p.imsiW = os.Stdout
	if *jsonOut == "-" {
		p.imsiW = os.Stderr
	}
	if *gsmtapDst != "" {
		p.sink, err = gsm.NewGsmtapSink(*gsmtapDst)
		fail("gsmtap", err)
		defer p.sink.Close()
	}
	if *jsonOut != "" {
		w := io.Writer(os.Stdout)
		if *jsonOut != "-" {
			f, e := os.Create(*jsonOut)
			fail("-json", e)
			defer f.Close()
			w = f
		}
		p.jw = bufio.NewWriter(w)
		defer p.jw.Flush()
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	buf := make([]complex64, *blockSz)
	lastPrint, lastDebug := time.Now(), time.Now()
loop:
	for {
		select {
		case <-stop:
			fmt.Fprintln(os.Stderr, "stopping...")
			break loop
		default:
		}
		n, rerr := src.Read(buf)
		if l := src.Lost(); l > 0 && n > 0 {
			p.lose(l)
		}
		if n > 0 {
			p.input.add(buf[:n])
			p.run(buf[:n], false)
			p.total += int64(n)
		}
		if time.Since(lastPrint) >= 2*time.Second {
			if !*quiet {
				p.progress()
			}
			if p.jw != nil {
				p.jw.Flush()
			}
			lastPrint = time.Now()
		}
		if p.live && len(debug) > 0 && time.Since(lastDebug) >= 15*time.Second {
			p.debugReport()
			lastDebug = time.Now()
		}
		if rerr != nil {
			if rerr != io.EOF {
				fmt.Fprintln(os.Stderr, "read:", rerr)
			}
			break
		}
	}
	p.run(nil, true)
	p.summary()
	if len(debug) > 0 {
		p.debugReport()
	}
}

// singleRate is the live rate for one ARFCN: 8 samples/symbol.
const singleRate = 8 * gsm.SymbolRate

// planTuning decides the radio's centre and rate. single is the chosen ARFCN
// when the user named exactly one (-arfcn/-freq), else -1. For -uhd it tunes to
// that channel, or widens to cover an ARFCN range; by hand -center/-rate always
// win. Anything still untuned falls back to the band's default centre. It never
// overwrites a centre an earlier rule already set -- the bug that sent
// '-uhd -arfcn 975' to the default 947 MHz instead of 925.2.
func planTuning(useUHD, setCenter, setRate bool, arfcns []int, single int, center, rate float64) (float64, float64, string) {
	note := ""
	dir := "downlink"
	if gsm.Uplink() {
		dir = "uplink"
	}
	switch {
	case single >= 0 && useUHD:
		f, _ := gsm.ChannelHz(single)
		if !setRate {
			rate = singleRate
		}
		if !setCenter {
			center = singleCenter(f, rate)
		}
		note = fmt.Sprintf("single channel: ARFCN %d %s at %.1f MHz, radio at %.3f MHz, %.3f MS/s",
			single, dir, f/1e6, center/1e6, rate/1e6)
	case useUHD && !setCenter && !setRate && len(arfcns) > 1:
		if c, r, ok := gsm.CoverARFCNs(arfcns); ok {
			center, rate = c, r
			note = fmt.Sprintf("range: ARFCN %d-%d %s, radio at %.3f MHz, %.3f MS/s",
				arfcns[0], arfcns[len(arfcns)-1], dir, c/1e6, r/1e6)
		}
	}
	if center == 0 { // nothing tuned to a channel: fall back to the band centre
		center = gsm.DefaultCenterHz()
	}
	return center, rate, note
}

// singleCenter picks where to tune the radio for one carrier at f: 500 kHz
// above it when the rate allows, because a zero-IF receiver like the B210 has a
// DC spur at exactly the tuned frequency.
func singleCenter(f, rate float64) float64 {
	off := min(500e3, rate/2-200e3)
	if off < 200e3 {
		off = 0
	}
	return f + off
}

// wantKind reports whether an identity of this kind should be printed.
func (p *pipeline) wantKind(kind string) bool {
	return p.idAll || p.idKinds[kind]
}

// toHz accepts a frequency in Hz or, for anything below 100000, in MHz.
func toHz(f float64) float64 {
	if f < 1e5 {
		return f * 1e6
	}
	return f
}

type pipeline struct {
	src       source.Source
	chans     []*chanState
	fs        float64
	chanRate  float64
	workers   int
	live      bool
	threshold float64
	verify    float64
	start     time.Time
	total     int64 // samples processed
	lost      int64 // samples missing
	gaps      int
	input     inputStats

	sink      *gsm.GsmtapSink
	jw        *bufio.Writer
	rawBursts bool
	tch       bool
	bcchOnly  bool
	allChans  bool
	imsi      bool // identity printing on
	idAll     bool
	idKinds   map[string]bool
	imsiW     io.Writer
	seen      map[string]bool
	nID       int
	nIMSI     int
	onFrame   func(*chanState, int) // test hook
	mu        sync.Mutex
}

// each runs f for every channel on the worker pool.
func (p *pipeline) each(f func(*chanState)) {
	work := make(chan *chanState)
	var wg sync.WaitGroup
	for i := 0; i < min(p.workers, len(p.chans)); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for cs := range work {
				f(cs)
			}
		}()
	}
	for _, cs := range p.chans {
		work <- cs
	}
	close(work)
	wg.Wait()
}

// lose accounts for l missing input samples: finish what is buffered, then
// restart every channel at its true position so nothing is joined across it.
func (p *pipeline) lose(l int64) {
	p.each(func(cs *chanState) { p.process(cs, true) })
	p.lost += l
	p.gaps++
	at := int(math.Round(float64(p.total+p.lost) / p.fs * p.chanRate))
	for _, cs := range p.chans {
		cs.ch = dsp.NewChannel(cs.off, p.fs, p.chanRate)
		cs.buf, cs.base, cs.seg, cs.hasTS0 = cs.buf[:0], at, at, false
		cs.fcch.Reset(at)
	}
}

func (p *pipeline) run(block []complex64, final bool) {
	p.each(func(cs *chanState) {
		if block != nil {
			y := cs.ch.Process(block)
			// FCCH is a downlink-only channel (TS 45.002): never look for it on
			// the uplink, where it would only misfire on noise.
			if !gsm.Uplink() {
				cs.fcch.Process(y)
				if h := cs.fcch.Hits; len(h) > 0 && h[len(h)-1].At > cs.seg && (!cs.hasTS0 || dsp.OnSchedule(h[max(0, len(h)-5):]) > dsp.OnSchedule(h[max(0, len(h)-5):len(h)-1])) {
					// The 400-sample tone window sits centred in the 592-sample
					// burst; the midamble position is 244 samples from its start.
					cs.ts0, cs.hasTS0 = h[len(h)-1].At-496+gsm.TSCOffsetInBurst*osr, true
					cs.det.SetOffset(h[len(h)-1].OffHz * 2 * math.Pi / p.chanRate)
				}
			}
			if cs.dbg != nil {
				cs.dbg.addPower(y)
			}
			cs.buf = append(cs.buf, y...)
		}
		p.process(cs, final)
	})
}

// process runs detection over the buffer in overlapping windows. flush also
// consumes the tail, because no contiguous signal will follow.
func (p *pipeline) process(cs *chanState, flush bool) {
	const step = window - dsp.Lead - dsp.Tail
	if p.bcchOnly && !gsm.Uplink() && !dsp.IsBCCH(cs.fcch.Hits) {
		// Not (yet) known to be a control carrier: hold 24 frames, search nothing.
		// (On the uplink there is no FCCH, so this filter cannot apply.)
		if cut := len(cs.buf) - 24*sniff.FrameLen; cut > 0 {
			cs.buf = append(cs.buf[:0], cs.buf[cut:]...)
			cs.base += cut
		}
		return
	}
	for len(cs.buf) >= window {
		p.collect(cs, cs.buf[:window], dsp.Lead, dsp.Lead+step)
		cs.buf = cs.buf[step:]
		cs.base += step
	}
	if !flush {
		p.output(cs, cs.asm.Advance(cs.base))
		return
	}
	p.collect(cs, cs.buf, dsp.Lead, len(cs.buf))
	cs.buf = cs.buf[:0]
	p.output(cs, cs.asm.Break())
}

func (p *pipeline) collect(cs *chanState, x []complex128, lo, hi int) {
	for _, b := range cs.det.Detect(x, lo, hi) {
		soft := append(append(make([]float32, 0, 114), b.Soft[3:60]...), b.Soft[88:145]...)
		d := sniff.DetBurst{Mid: cs.base + b.MidSample, TSC: b.TSC, MidErr: b.MidErr, SNRdB: b.SNRdB,
			FoffHz: b.Foff * p.chanRate / (2 * math.Pi), Soft: soft}
		d.Steal = b.Bits[60] == 1 && b.Bits[87] == 1 // both stealing flags: FACCH
		if p.tch {
			d.Bits = append([]byte(nil), b.Bits...) // kept for forwarding as a traffic burst
		}
		cs.asm.Add(d)
		if cs.dbg != nil {
			cs.dbg.addBurst(d)
		}
		if p.rawBursts && p.sink != nil {
			p.mu.Lock()
			p.sink.Send(gsm.GsmtapBurst(cs.arfcn, cs.slot(d.Mid), d.Mid/sniff.FrameLen, gsm.GSMTAPBurstNormal, b.Bits))
			p.mu.Unlock()
		}
	}
}

// emitTCH forwards one traffic-channel burst (a normal burst that never formed
// a control block) as a GSMTAP raw burst, so a downstream tool can decode the
// speech/data or feed a decryptor. The bits are forwarded as received, ciphered
// or not; this tool does not decrypt or run the speech codec.
func (p *pipeline) emitTCH(cs *chanState, b sniff.DetBurst) {
	if p.sink == nil || b.Bits == nil {
		return
	}
	cs.nTCH++
	p.mu.Lock()
	p.sink.Send(gsm.GsmtapBurst(cs.arfcn, cs.slot(b.Mid), b.Mid/sniff.FrameLen, gsm.GSMTAPBurstNormal, b.Bits))
	p.mu.Unlock()
}

// slot is the timeslot number: real once an FCCH was seen, else relative.
func (cs *chanState) slot(mid int) int {
	if cs.hasTS0 {
		mid -= cs.ts0
	}
	mid = (mid%sniff.FrameLen + sniff.FrameLen + sniff.SlotLen/2) / sniff.SlotLen
	return mid % 8
}

func (p *pipeline) output(cs *chanState, frames []sniff.Frame) {
	if len(frames) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, fr := range frames {
		ts, fn := cs.slot(fr.FirstMid), fr.FirstMid/sniff.FrameLen
		// Harvest identities from every decoded block (paging + LAPDm MM),
		// independent of whether the block is forwarded to GSMTAP.
		ids := gsm.Identities(fr.L2)
		for _, id := range ids {
			key := id.String()
			if p.nID++; id.Kind == "IMSI" {
				p.nIMSI++
			}
			if p.imsi && p.wantKind(id.Kind) && !p.seen[key] {
				p.seen[key] = true
				fmt.Fprintf(p.imsiW, "%-6s %-16s  ARFCN %-3d  fn %-7d  %s\n", id.Kind, id.Value, cs.arfcn, fn, fr.Name)
			}
		}
		if !fr.Primary && !p.allChans {
			continue // other channel types forwarded only with -all-channels
		}
		cs.nFrame++
		if p.onFrame != nil && cs.hasTS0 {
			p.onFrame(cs, ts)
		}
		if p.sink != nil {
			p.sink.Send(gsm.GsmtapL2(cs.arfcn, ts, fn, fr.Channel, fr.L2))
		}
		if p.jw != nil {
			ch := map[int]string{gsm.GSMTAPChannelBCCH: "BCCH", gsm.GSMTAPChannelCCCH: "CCCH",
				gsm.GSMTAPChannelSDCCH: "SDCCH", gsm.GSMTAPChannelTCHF: "FACCH", gsm.GSMTAPChannelPDCH: "PDCH"}[fr.Channel]
			rec := map[string]any{"arfcn": cs.arfcn, "freq_mhz": math.Round(cs.freq/1e3) / 1e3,
				"timeslot": ts, "timeslot_known": cs.hasTS0, "frame_rel": fn, "channel": ch, "message": fr.Name,
				"msg_type": fmt.Sprintf("0x%02x", fr.L2[2]), "bit_errors": fr.Flips, "l2": hex.EncodeToString(fr.L2)}
			if len(ids) > 0 {
				strs := make([]string, len(ids))
				for i, id := range ids {
					strs[i] = id.String()
				}
				rec["identities"] = strs
			}
			enc, _ := json.Marshal(rec)
			p.jw.Write(append(enc, '\n'))
		}
	}
}

// progress prints a compact stats line: ARFCN(bursts/complete 4-chains/frames).
func (p *pipeline) progress() {
	var parts []string
	nb, nf := 0, 0
	for _, cs := range p.chans {
		nb += cs.det.Stats.Accepted
		nf += cs.nFrame
		if cs.det.Stats.Accepted > 0 {
			parts = append(parts, fmt.Sprintf("%d(%db/%dC/%df)", cs.arfcn, cs.det.Stats.Accepted, cs.asm.Stats.Reach[4], cs.nFrame))
		}
	}
	fmt.Fprintf(os.Stderr, "[t=%.1fs] %d bursts, %d frames%s | %s\n", float64(p.total)/p.fs, nb, nf, p.lossNote(), strings.Join(parts, " "))
}

func (p *pipeline) lossNote() string {
	if p.lost == 0 {
		return ""
	}
	return fmt.Sprintf(", LOST %.0f%% of the signal in %d gaps", 100*float64(p.lost)/float64(p.lost+p.total), p.gaps)
}

func (p *pipeline) summary() {
	active := slices.DeleteFunc(slices.Clone(p.chans), func(cs *chanState) bool { return cs.det.Stats.Accepted == 0 })
	fmt.Fprintf(os.Stderr, "done: %.2f s of signal; %d/%d ARFCNs had bursts%s\n", float64(p.total)/p.fs, len(active), len(p.chans), p.lossNote())
	if p.nID > 0 {
		fmt.Fprintf(os.Stderr, "identities: %d seen (%d IMSI, %d unique)\n", p.nID, p.nIMSI, len(p.seen))
	}
	for _, cs := range active {
		c0 := ""
		if !gsm.Uplink() && dsp.IsBCCH(cs.fcch.Hits) {
			c0 = "  [BCCH carrier]"
		}
		extra := ""
		if cs.nTCH > 0 {
			extra += fmt.Sprintf(", %d traffic bursts", cs.nTCH)
		}
		if cs.asm.Stats.Facch > 0 {
			extra += fmt.Sprintf(", %d FACCH", cs.asm.Stats.Facch)
		}
		fmt.Fprintf(os.Stderr, "  ARFCN %3d (%.1f MHz): %d bursts, %d complete 4-burst chains, %d L2 frames%s%s\n",
			cs.arfcn, cs.freq/1e6, cs.det.Stats.Accepted, cs.asm.Stats.Reach[4], cs.nFrame, extra, c0)
	}
}
