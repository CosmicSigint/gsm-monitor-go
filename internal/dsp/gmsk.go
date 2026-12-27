// Package dsp implements the host-side GSM physical layer: a GMSK modulator
// (for tests), a coherent GMSK demodulator, a per-ARFCN channelizer, and
// midamble-correlation burst detection. Pure Go, no external DSP libraries.
//
// The demodulator mirrors a reference Python implementation validated against
// synthetic GMSK: it removes the inherent pi/2-per-symbol GMSK rotation
// ("derotation"), estimates the residual BPSK axis from the data, and slices.
// This beats a 1-bit differential detector, which fails on GMSK BT=0.3.
package dsp

import (
	"math"
	"math/cmplx"
)

// qfunc is the Gaussian Q-function.
func qfunc(x float64) float64 { return 0.5 * math.Erfc(x/math.Sqrt2) }

// GaussianPulse returns the normalised GMSK frequency pulse g(t) sampled at
// sps samples/symbol (BT product bt, support span symbols). Sum normalised to 1
// so each symbol contributes a +/-pi/2 phase step (modulation index 0.5).
func GaussianPulse(sps int, bt float64, span int) []float64 {
	n := span * sps
	g := make([]float64, n+1)
	c := 2 * math.Pi * bt / math.Sqrt(math.Ln2)
	var sum float64
	for i := 0; i <= n; i++ {
		t := (float64(i) - float64(n)/2) / float64(sps)
		g[i] = qfunc(c*(t-0.5)) - qfunc(c*(t+0.5))
		sum += g[i]
	}
	for i := range g {
		g[i] /= sum
	}
	return g
}

// Modulate maps bits to complex GMSK baseband at sps samples/symbol, following
// the GSM convention: differential precoding enc_i = b_i XOR b_{i-1} (seed 0)
// then Gaussian-shaped MSK.
func Modulate(bits []byte, sps int) []complex128 {
	syms := make([]float64, len(bits))
	var prev byte
	for i, b := range bits {
		enc := b ^ prev
		syms[i] = 1 - 2*float64(enc)
		prev = b
	}
	up := make([]float64, len(syms)*sps)
	for i, s := range syms {
		up[i*sps] = s
	}
	g := GaussianPulse(sps, 0.3, 4)
	freq := convolveSame(up, g)
	out := make([]complex128, len(freq))
	var phase float64
	for n, f := range freq {
		phase += math.Pi / 2 * f
		out[n] = cmplx.Exp(complex(0, phase))
	}
	return out
}

// convolveSame returns the central len(a)-length part of full convolution a*b.
func convolveSame(a, b []float64) []float64 {
	full := make([]float64, len(a)+len(b)-1)
	for i, av := range a {
		if av == 0 {
			continue
		}
		for j, bv := range b {
			full[i+j] += av * bv
		}
	}
	start := (len(b) - 1) / 2
	out := make([]float64, len(a))
	copy(out, full[start:start+len(a)])
	return out
}

// Derotate removes the pi/2-per-symbol GMSK rotation.
func Derotate(x []complex128, sps int) []complex128 {
	out := make([]complex128, len(x))
	k := -math.Pi / 2 / float64(sps)
	for n, v := range x {
		out[n] = v * cmplx.Exp(complex(0, k*float64(n)))
	}
	return out
}

// bestSamplingPhase picks the sub-symbol instant whose BPSK line is strongest
// (|sum s^2| maximised), independent of the unknown axis angle.
func bestSamplingPhase(xr []complex128, sps int) int {
	bestP, bestM := 0, -1.0
	for p := 0; p < sps; p++ {
		var acc complex128
		for k := p; k < len(xr); k += sps {
			acc += xr[k] * xr[k]
		}
		if m := cmplx.Abs(acc); m > bestM {
			bestM, bestP = m, p
		}
	}
	return bestP
}

// DemodBits coherently demodulates a time-aligned GMSK segment. If p < 0 the
// sampling phase is chosen automatically. phase is a coarse channel phase to
// remove first (0 if unknown). A 180-degree ambiguity remains for the caller to
// resolve with a known midamble. Returns the hard bits and the phase used.
func DemodBits(x []complex128, sps int, p int, phase float64) ([]byte, int) {
	xr := Derotate(x, sps)
	if phase != 0 {
		r := cmplx.Exp(complex(0, -phase))
		for i := range xr {
			xr[i] *= r
		}
	}
	if p < 0 {
		p = bestSamplingPhase(xr, sps)
	}
	var s2 complex128
	var syms []complex128
	for k := p; k < len(xr); k += sps {
		syms = append(syms, xr[k])
		s2 += xr[k] * xr[k]
	}
	theta := 0.5 * cmplx.Phase(s2)
	rot := cmplx.Exp(complex(0, -theta))
	bits := make([]byte, len(syms))
	for i, sv := range syms {
		if real(sv*rot) < 0 {
			bits[i] = 1
		}
	}
	return bits, p
}
