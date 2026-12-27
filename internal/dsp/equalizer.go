package dsp

import (
	"math"
	"math/cmplx"

	"gsmsniff/internal/gsm"
)

// The equaliser models the derotated, symbol-spaced signal as
//
//	y[i] = sum_{l=-2..2} h[l] * d[i-l] + noise,   d = +1 for bit 0, -1 for bit 1
//
// h is least-squares fitted on the known midamble and covers both GMSK's own
// inter-symbol interference and echoes up to ~2 symbols (7 us) either side.
// A 16-state max-log MAP search then gives a soft value for every bit.
const (
	chTaps = 5
	chHalf = chTaps / 2
	lsRows = midLen - chTaps + 1
	nBits  = gsm.BitsPerBurst
	midAt  = gsm.TSCOffsetInBurst
)

// lsInverse returns the pseudo-inverse mapping midamble samples to taps.
func lsInverse(seq [midLen]byte) (p [chTaps][lsRows]float64) {
	var a [lsRows][chTaps]float64
	for r := range a {
		for l := range a[r] {
			a[r][l] = 1 - 2*float64(seq[r+chTaps-1-l])
		}
	}
	// Solve (A'A) P = A' by Gauss-Jordan.
	var m [chTaps][chTaps + lsRows]float64
	for i := 0; i < chTaps; i++ {
		for j := 0; j < chTaps; j++ {
			for r := range a {
				m[i][j] += a[r][i] * a[r][j]
			}
		}
		for r := range a {
			m[i][chTaps+r] = a[r][i]
		}
	}
	for i := 0; i < chTaps; i++ {
		piv := m[i][i]
		for j := range m[i] {
			m[i][j] /= piv
		}
		for k := 0; k < chTaps; k++ {
			if k == i {
				continue
			}
			f := m[k][i]
			for j := range m[k] {
				m[k][j] -= f * m[i][j]
			}
		}
	}
	for i := range p {
		copy(p[i][:], m[i][chTaps:])
	}
	return
}

// demod demodulates the burst around candidate c.
func (d *Detector) demod(x []complex128, c cand) (Burst, bool) {
	t0 := float64(c.k) + c.frac // decision instant of midamble symbol 0
	if t0-midAt*sps-1 < 0 || t0+float64((nBits-midAt)*sps)+2 >= float64(len(x)) {
		return Burst{}, false
	}
	// One 26-symbol midamble gives a noisy frequency estimate; the carrier
	// offset is common to all bursts, so prefer the running average.
	w := c.foff
	if d.nTrk >= 4 && math.Abs(w-d.track) < 2*math.Pi*1500/1083333.0 {
		w = d.track
	}
	var raw, y [nBits]complex128
	for i := range raw {
		raw[i] = cubic(x, t0+float64((i-midAt)*sps)) * derot(i-midAt)
	}
	var llr [nBits]float64
	var h [chTaps]complex128
	var resid, power float64
	for pass := 0; pass < 2; pass++ {
		for i := range y {
			y[i] = raw[i] * cmplx.Exp(complex(0, -w*float64((i-midAt-halfMid)*sps)))
		}
		h, resid, power = d.fit(y[:], c.tsc)
		mapEqualise(y[:], h, resid, &llr)
		if pass == 1 {
			break
		}
		// Decision-directed frequency refinement over the whole burst.
		var a, b complex128
		for i := 3; i < nBits-3; i++ {
			var r complex128
			for l := -chHalf; l <= chHalf; l++ {
				if llr[i-l] >= 0 {
					r += h[l+chHalf]
				} else {
					r -= h[l+chHalf]
				}
			}
			switch z := y[i] * cmplx.Conj(r); {
			case i < 60:
				a += z
			case i >= 88:
				b += z
			}
		}
		dw := cmplx.Phase(b*cmplx.Conj(a)) / float64(85*sps)
		if math.Abs(dw)*74*sps < 0.05 {
			break
		}
		w += dw
	}
	out := Burst{TSC: c.tsc, MidSample: c.k - symPeak, Foff: w, Metric: c.metric,
		SNRdB: 10 * math.Log10(math.Max(1e-3, power/resid-1)),
		Bits:  make([]byte, nBits), Soft: make([]float32, nBits)}
	for i, v := range llr {
		out.Soft[i] = float32(v)
		if v < 0 {
			out.Bits[i] = 1
		}
	}
	// Independent check: slice the raw midamble against the main tap only. The
	// equalised midamble would be biased, since the channel was fitted to it.
	for i := 0; i < midLen; i++ {
		bit := byte(0)
		if real(y[midAt+i]*cmplx.Conj(h[chHalf])) < 0 {
			bit = 1
		}
		if bit != gsm.TrainingSequences[c.tsc][i] {
			out.MidErr++
		}
	}
	return out, true
}

// fit least-squares estimates the channel; resid and power are per symbol.
func (d *Detector) fit(y []complex128, tsc int) (h [chTaps]complex128, resid, power float64) {
	m := y[midAt+chHalf : midAt+chHalf+lsRows]
	for l := range h {
		for r, v := range m {
			h[l] += v * complex(d.ls[tsc][l][r], 0)
		}
	}
	seq := &gsm.TrainingSequences[tsc]
	for r, v := range m {
		var e complex128
		for l := range h {
			e += h[l] * complex(1-2*float64(seq[r+chTaps-1-l]), 0)
		}
		resid += sqmag(v - e)
		power += sqmag(v)
	}
	resid = resid/(lsRows-chTaps) + 1e-30
	power = power / lsRows
	resid = math.Max(resid, 1e-3*power) // never trust better than 30 dB
	return
}

// mapEqualise runs max-log MAP over a 16-state trellis. A state is the last 4
// bits (newest in bit 0); introducing bit t completes sample t-2.
func mapEqualise(y []complex128, h [chTaps]complex128, nv float64, llr *[nBits]float64) {
	const S, T = 16, nBits + chHalf
	var ref [32]complex128 // index: newest bit in bit 0 ... oldest in bit 4
	for i := range ref {
		for l := 0; l < chTaps; l++ {
			if i>>l&1 == 0 {
				ref[i] += h[l]
			} else {
				ref[i] -= h[l]
			}
		}
	}
	var g [T][32]float64
	var fwd [T + 1][S]float64
	for t := 0; t < T; t++ {
		if t >= chHalf {
			for i := range ref {
				g[t][i] = sqmag(y[t-chHalf]-ref[i]) / nv
			}
		}
		for s := range fwd[t+1] {
			// Predecessors differ only in their oldest bit.
			i0, i1 := s, s|16
			fwd[t+1][s] = math.Min(fwd[t][i0>>1]+g[t][i0], fwd[t][i1>>1]+g[t][i1])
		}
	}
	var bwd [S]float64
	for t := T - 1; t >= 0; t-- {
		m := [2]float64{math.Inf(1), math.Inf(1)}
		var nb [S]float64
		for s := range nb {
			nb[s] = math.Inf(1)
		}
		for i := range ref {
			v := g[t][i] + bwd[i&15]
			if tot := fwd[t][i>>1] + v; tot < m[i&1] {
				m[i&1] = tot
			}
			if v < nb[i>>1] {
				nb[i>>1] = v
			}
		}
		bwd = nb
		if t < nBits {
			llr[t] = m[1] - m[0]
		}
	}
}
