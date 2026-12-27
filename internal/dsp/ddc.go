package dsp

import "math"

// Channel is a streaming down-converter for one ARFCN. Stage 1 is a short
// frequency-shifted (band-pass) FIR evaluated only at the decimated instants,
// so there is no full-rate mixer. Stage 2 runs at the channel rate: a sharp
// channel-select filter, plus an interpolator that lands on exactly
// 4 samples/symbol for ANY input rate.
type Channel struct {
	tr, ti []float64 // stage-1 taps, already multiplied by the carrier phasor
	decim  int
	hist   []complex64
	next   int        // index in the next block of the next output instant
	rot    complex128 // residual rotation at the current output instant
	rotInc complex128

	sel   []float64 // stage-2 taps
	shist []complex128

	ratio float64 // stage-2 samples per output sample (1 when rates match)
	pos   float64
	ihist []complex128
}

// NewChannel builds a DDC moving offsetHz to DC and resampling fs -> outRate.
func NewChannel(offsetHz, fs, outRate float64) *Channel {
	decim := int(math.Floor(fs/outRate + 1e-6))
	if decim < 1 {
		decim = 1
	}
	mid := fs / float64(decim)
	taps := []float64{1}
	if decim > 1 {
		// Pass 110 kHz; aliases onto it start at mid-110 kHz.
		n := int(math.Ceil(3.3*fs/(mid-220e3))) | 1
		taps = LowPass(n, mid/2, fs)
	}
	w := 2 * math.Pi * offsetHz / fs
	c := &Channel{decim: decim, tr: make([]float64, len(taps)), ti: make([]float64, len(taps)),
		hist: make([]complex64, len(taps)-1), rot: 1}
	// Stored time-reversed so the inner loop walks memory forwards.
	for k := range taps {
		s, co := math.Sincos(w * float64(k))
		c.tr[len(taps)-1-k], c.ti[len(taps)-1-k] = taps[k]*co, taps[k]*s
	}
	s, co := math.Sincos(-w * float64(decim))
	c.rotInc = complex(co, s)
	c.sel = LowPass(33, 110e3, mid)
	c.shist = make([]complex128, len(c.sel)-1)
	c.ratio = mid / outRate
	if math.Abs(c.ratio-1) < 1e-9 {
		c.ratio = 1
	}
	c.ihist = make([]complex128, 3)
	c.pos = 1
	return c
}

// Process down-converts a wideband block and returns channel-rate samples.
func (c *Channel) Process(block []complex64) []complex128 {
	L := len(c.tr)
	buf := make([]complex64, 0, len(c.hist)+len(block))
	buf = append(append(buf, c.hist...), block...)
	mid := make([]complex128, 0, len(block)/c.decim+1)
	p := c.next
	for ; p < len(block); p += c.decim {
		x := buf[p : p+L]
		tr, ti := c.tr[:len(x)], c.ti[:len(x)]
		var ar, ai float64
		for k, v := range x {
			vr, vi := float64(real(v)), float64(imag(v))
			ar += vr*tr[k] - vi*ti[k]
			ai += vr*ti[k] + vi*tr[k]
		}
		mid = append(mid, complex(ar, ai)*c.rot)
		c.rot *= c.rotInc
	}
	c.rot *= complex(1/math.Hypot(real(c.rot), imag(c.rot)), 0)
	c.next = p - len(block)
	c.hist = append(c.hist[:0], buf[len(buf)-(L-1):]...)

	// Channel-select filter (symmetric taps).
	S := len(c.sel)
	sb := append(append(make([]complex128, 0, len(c.shist)+len(mid)), c.shist...), mid...)
	out := make([]complex128, len(mid))
	h := S / 2
	for i := range out {
		x := sb[i : i+S]
		acc := x[h] * complex(c.sel[h], 0)
		for k := 0; k < h; k++ {
			acc += (x[k] + x[S-1-k]) * complex(c.sel[k], 0)
		}
		out[i] = acc
	}
	c.shist = append(c.shist[:0], sb[len(sb)-(S-1):]...)
	if c.ratio == 1 {
		return out
	}
	// Fractional resampler.
	ib := append(append(make([]complex128, 0, len(out)+3), c.ihist...), out...)
	rs := make([]complex128, 0, int(float64(len(out))/c.ratio)+2)
	for ; c.pos < float64(len(ib)-2); c.pos += c.ratio {
		rs = append(rs, cubic(ib, c.pos))
	}
	c.pos -= float64(len(ib) - 3)
	c.ihist = append(c.ihist[:0], ib[len(ib)-3:]...)
	return rs
}

// cubic interpolates x at fractional index t (4-point Lagrange). Needs
// 1 <= floor(t) and floor(t)+2 < len(x).
func cubic(x []complex128, t float64) complex128 {
	i := int(t)
	m := t - float64(i)
	if m == 0 {
		return x[i]
	}
	a := -m * (m - 1) * (m - 2) / 6
	b := (m + 1) * (m - 1) * (m - 2) / 2
	c := -(m + 1) * m * (m - 2) / 2
	d := (m + 1) * m * (m - 1) / 6
	return complex(a, 0)*x[i-1] + complex(b, 0)*x[i] + complex(c, 0)*x[i+1] + complex(d, 0)*x[i+2]
}
