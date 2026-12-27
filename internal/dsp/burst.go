package dsp

import (
	"math"
	"math/cmplx"
	"sort"

	"gsmsniff/internal/gsm"
)

// Burst is one detected normal burst within a channel's baseband stream.
type Burst struct {
	TSC       int       // training-sequence code (0..7)
	MidSample int       // sample index of the midamble start
	Foff      float64   // frequency offset used for demodulation (rad/sample)
	Metric    float64   // normalised midamble correlation (0..1)
	MidErr    int       // midamble bit errors before equalisation (0..26)
	SNRdB     float64   // from the channel-estimate residual
	Bits      []byte    // 148 hard bits
	Soft      []float32 // 148 log-likelihoods, positive = bit 0
}

const (
	sps     = 4  // samples per symbol; the whole receiver is built for 4
	midLen  = 26 // training sequence length, symbols
	halfMid = midLen / 2
	symPeak = 2 // offset of a symbol's decision instant from its start, samples
	// Lead/Tail: samples needed before/after a midamble start to demodulate.
	Lead = (gsm.TSCOffsetInBurst+4)*sps + 4
	Tail = (gsm.BitsPerBurst-gsm.TSCOffsetInBurst+4)*sps + 4
)

// DetectorStats counts what happened to every correlation peak.
type DetectorStats struct {
	Hist     [20]int // peaks by metric, bins of 0.05 (only >= Floor)
	Best     float64 // best metric seen
	Above    int     // peaks >= Threshold
	Rejected int     // of those, failed the midamble bit check
	Accepted int
	MidErr   [27]int // midamble errors of every peak >= Threshold
	TSC      [8]int  // accepted, by training sequence
}

// Detector finds and demodulates normal bursts in one ARFCN's stream.
type Detector struct {
	Threshold float64 // min normalised correlation for a peak
	VerifyMin float64 // min midamble bit match to accept a burst
	Floor     float64 // lowest metric tracked in Stats (debug)
	MinSepSym int     // minimum burst separation, symbols
	Stats     DetectorStats

	sign  [8][midLen]float64
	tmpl  [8][midLen]complex128
	norm  [8][2]float64
	ls    [8][chTaps][lsRows]float64
	track float64 // smoothed carrier offset, rad/sample
	nTrk  int
}

// NewDetector builds a burst detector for 4 samples/symbol input.
func NewDetector() *Detector {
	d := &Detector{Threshold: 0.75, VerifyMin: 0.80, MinSepSym: 120}
	for t := range d.tmpl {
		seq := gsm.TrainingSequences[t]
		// Pad so the edge symbols are shaped like mid-burst ones.
		bits := append(append(make([]byte, 4), seq[:]...), 0, 0, 0, 0)
		x := Modulate(bits, sps)
		for i := 0; i < midLen; i++ {
			d.sign[t][i] = 1 - 2*float64(seq[i])
			d.tmpl[t][i] = x[(i+4)*sps+symPeak] * derot(i)
			d.norm[t][i/halfMid] += sqmag(d.tmpl[t][i])
		}
		d.ls[t] = lsInverse(seq)
	}
	return d
}

// derot returns (-j)^i, removing GMSK's pi/2 per symbol.
func derot(i int) complex128 {
	return [4]complex128{1, -1i, -1, 1i}[((i%4)+4)%4]
}

type cand struct {
	k      int // sample index of the first midamble symbol's decision instant
	tsc    int
	metric float64
	foff   float64
	frac   float64
}

// SetOffset seeds the carrier-offset tracker (rad/sample) from an FCCH, which
// measures it far better than one midamble can.
func (d *Detector) SetOffset(w float64) { d.track, d.nTrk = w, max(d.nTrk, 8) }

// Detect returns the bursts whose midamble starts in [lo, hi). x must extend
// Lead samples before lo and Tail after hi for those to be demodulated.
func (d *Detector) Detect(x []complex128, lo, hi int) []Burst {
	n := len(x)
	const span = (midLen-1)*sps + 1
	if n < span+8 {
		return nil
	}
	// Split I/Q after removing pi/2 per symbol (pi/8 per sample).
	re, im, en := make([]float64, n), make([]float64, n), make([]float64, n)
	var tab [16]complex128
	for i := range tab {
		tab[i] = cmplx.Exp(complex(0, -math.Pi/8*float64(i)))
	}
	var tot float64
	for i, v := range x {
		w := v * tab[i&15]
		re[i], im[i] = real(w), imag(w)
		en[i] = sqmag(v)
		tot += en[i]
		if i >= sps {
			en[i] += en[i-sps] // running energy per symbol phase
		}
	}
	eps := 1e-4*tot/float64(n)*halfMid + 1e-30
	energy := func(k int) float64 { // 13 symbol-spaced samples from k
		e := en[k+(halfMid-1)*sps]
		if k >= sps {
			e -= en[k-sps]
		}
		return e + eps
	}

	// Coarse search: sign-only templates at half-symbol steps.
	keep := d.Threshold
	if d.Floor > 0 && d.Floor < keep {
		keep = d.Floor
	}
	gate := 2 * (keep - 0.12) * (keep - 0.12)
	var cands []cand
	for k := 1; k+span+1 < n; k += 2 {
		na, nb := 1/(halfMid*energy(k)), 1/(halfMid*energy(k+halfMid*sps))
		r, q := re[k:k+span], im[k:k+span]
		bt, bm := -1, gate
		for t := range d.sign {
			s := &d.sign[t]
			var ar, ai, br, bi float64
			for j, p := 0, 0; j < halfMid; j, p = j+1, p+sps {
				ar += s[j] * r[p]
				ai += s[j] * q[p]
				br += s[j+halfMid] * r[p+halfMid*sps]
				bi += s[j+halfMid] * q[p+halfMid*sps]
			}
			if m := (ar*ar+ai*ai)*na + (br*br+bi*bi)*nb; m > bm {
				bt, bm = t, m
			}
		}
		if bt >= 0 {
			cands = append(cands, cand{k: k, tsc: bt})
		}
	}

	// Refine with the shaped template at every sample.
	fine := func(k, t int) (m float64, ca, cb complex128) {
		tm := &d.tmpl[t]
		for j := 0; j < halfMid; j++ {
			a, b := k+j*sps, k+(j+halfMid)*sps
			ca += complex(re[a], im[a]) * cmplx.Conj(tm[j])
			cb += complex(re[b], im[b]) * cmplx.Conj(tm[j+halfMid])
		}
		m = 0.5 * (cmplx.Abs(ca)/math.Sqrt(energy(k)*d.norm[t][0]) +
			cmplx.Abs(cb)/math.Sqrt(energy(k+halfMid*sps)*d.norm[t][1]))
		return
	}
	out := cands[:0]
	for _, c := range cands {
		best := c
		var pa, pb complex128
		for dk := -1; dk <= 1; dk++ {
			k := c.k + dk
			if m, ca, cb := fine(k, c.tsc); m > best.metric {
				best.k, best.metric, pa, pb = k, m, ca, cb
			}
		}
		if best.metric < keep {
			continue
		}
		best.foff = cmplx.Phase(pb*cmplx.Conj(pa)) / float64(halfMid*sps)
		out = append(out, best)
	}
	cands = out

	// Strongest first; drop overlaps.
	sort.Slice(cands, func(i, j int) bool { return cands[i].metric > cands[j].metric })
	guard := d.MinSepSym * sps
	var chosen []cand
next:
	for _, c := range cands {
		for _, q := range chosen {
			if abs(c.k-q.k) < guard {
				continue next
			}
		}
		chosen = append(chosen, c)
	}
	sort.Slice(chosen, func(i, j int) bool { return chosen[i].k < chosen[j].k })

	var bursts []Burst
	for _, c := range chosen {
		mid := c.k - symPeak
		if mid < lo || mid >= hi {
			continue // belongs to the neighbouring window
		}
		d.Stats.Hist[min(19, int(c.metric*20))]++
		d.Stats.Best = math.Max(d.Stats.Best, c.metric)
		if c.metric < d.Threshold {
			continue
		}
		d.Stats.Above++
		if c.k > 1 && c.k+span+1 < n { // sub-sample timing: parabola through 3 points
			l, _, _ := fine(c.k-1, c.tsc)
			r, _, _ := fine(c.k+1, c.tsc)
			if den := l - 2*c.metric + r; den < 0 {
				c.frac = math.Max(-0.5, math.Min(0.5, 0.5*(l-r)/den))
			}
		}
		b, ok := d.demod(x, c)
		if !ok {
			continue
		}
		d.Stats.MidErr[b.MidErr]++
		if float64(midLen-b.MidErr)/midLen < d.VerifyMin {
			d.Stats.Rejected++
			continue
		}
		d.Stats.Accepted++
		d.Stats.TSC[b.TSC]++
		if b.MidErr > 2 {
			bursts = append(bursts, b) // too doubtful to steer the tracker
			continue
		}
		if d.nTrk++; d.nTrk == 1 {
			d.track = b.Foff
		} else {
			d.track += (b.Foff - d.track) * math.Max(0.05, 1/float64(d.nTrk))
		}
		bursts = append(bursts, b)
	}
	return bursts
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
