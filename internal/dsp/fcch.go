package dsp

import (
	"math"
	"math/cmplx"
	"sort"
)

// FCCH finds frequency-correction bursts: 148 zero bits, i.e. a pure tone at
// symbolRate/4 = +67.7 kHz. Only a cell's C0 (BCCH) carrier sends them, so they
// answer "is this a GSM control carrier at all?" without needing any midamble,
// timing or channel decoding.
type FCCH struct {
	rate      float64
	x         []complex128
	n         int // global index of the next sample
	c16, c4   complex128
	en        float64 // window energy
	en2       float64 // energy of its newer half
	run       int
	best      float64
	bestAt    int
	bestF     float64
	bestCoh   float64
	Hits      []FCCHHit
	MaxCoh    float64
	CWSamples int // samples inside implausibly long tones (spur / bare carrier)
}

// FCCHHit is one detected frequency-correction burst.
type FCCHHit struct {
	At    int     // global sample index of the end of the best window
	OffHz float64 // carrier frequency offset measured from the tone
	Coh   float64 // tone coherence 0..1
}

const (
	fccWin  = 400 // 100 symbols of the 148-symbol burst
	fccLag  = 16  // 4 symbols: the FCCH tone turns exactly once
	fccGate = 0.75
)

// NewFCCH builds a detector for a stream at rate Hz (4 samples/symbol).
func NewFCCH(rate float64) *FCCH { return &FCCH{rate: rate} }

// Reset drops signal history after a sample gap; at is the new global index.
func (f *FCCH) Reset(at int) {
	f.x, f.c16, f.c4, f.en, f.en2, f.run, f.best = f.x[:0], 0, 0, 0, 0, 0, 0
	f.n = at
}

func sqmag(v complex128) float64 { return real(v)*real(v) + imag(v)*imag(v) }

// Process consumes channel samples and appends to Hits.
func (f *FCCH) Process(in []complex128) {
	const keep = fccWin + fccLag
	pre := len(f.x)
	f.x = append(f.x, in...)
	x := f.x
	for i := pre; i < len(x); i++ {
		f.n++
		if i < fccLag {
			continue
		}
		f.c16 += x[i] * cmplx.Conj(x[i-fccLag])
		f.c4 += x[i] * cmplx.Conj(x[i-4])
		f.en += (sqmag(x[i]) + sqmag(x[i-fccLag])) / 2
		f.en2 += sqmag(x[i])
		if i >= fccLag+fccWin/2 {
			f.en2 -= sqmag(x[i-fccWin/2])
		}
		if i < keep {
			continue
		}
		o := i - fccWin
		f.c16 -= x[o] * cmplx.Conj(x[o-fccLag])
		f.c4 -= x[o] * cmplx.Conj(x[o-4])
		f.en -= (sqmag(x[o]) + sqmag(x[o-fccLag])) / 2
		// Work with squares; the exact value is only needed near the gate.
		m2, e2 := sqmag(f.c16), f.en*f.en+1e-60
		coh := 0.0
		if m2 > f.MaxCoh*f.MaxCoh*e2 || m2 >= fccGate*fccGate*e2 {
			// Lag 4 (one symbol) must turn by about +90 degrees, which rejects DC,
			// and the tone must fill both halves of the window: the first symbols
			// of any burst after a silent slot are briefly tone-like too.
			if f.en2 > 0.3*f.en && f.en2 < 0.7*f.en && math.Abs(cmplx.Phase(f.c4)-math.Pi/2) <= 0.6 {
				coh = math.Min(1, math.Sqrt(m2/e2))
				f.MaxCoh = math.Max(f.MaxCoh, coh)
			}
		}
		if coh >= fccGate {
			f.run++
			// Strongest tone energy, not highest coherence: next to a silent slot
			// coherence is perfect before the window is inside the burst.
			if m2 > f.best {
				f.best, f.bestAt, f.bestCoh = m2, f.n, coh
				f.bestF = cmplx.Phase(f.c16) / (2 * math.Pi * fccLag) * f.rate
			}
			continue
		}
		if f.run > 700 {
			f.CWSamples += f.run
		} else if f.run > 8 {
			f.Hits = append(f.Hits, FCCHHit{At: f.bestAt, OffHz: f.bestF, Coh: f.bestCoh})
		}
		f.run, f.best = 0, 0
	}
	if len(x) > keep {
		// Recompute the running sums from what is kept: no rounding drift.
		f.x = append(f.x[:0], x[len(x)-keep:]...)
		f.c16, f.c4, f.en, f.en2 = 0, 0, 0, 0
		for i := fccLag; i < keep; i++ {
			f.c16 += f.x[i] * cmplx.Conj(f.x[i-fccLag])
			f.c4 += f.x[i] * cmplx.Conj(f.x[i-4])
			f.en += (sqmag(f.x[i]) + sqmag(f.x[i-fccLag])) / 2
			if i >= keep-fccWin/2 {
				f.en2 += sqmag(f.x[i])
			}
		}
	}
}

// IsBCCH decides whether the hits come from a real control carrier: most of them
// must follow the schedule, so that a few chance hits on noise do not count.
func IsBCCH(h []FCCHHit) bool {
	n := OnSchedule(h)
	return n >= 1 && len(h) <= 3 || n >= 3 && n*4 >= len(h)
}

// RateError returns the true sample rate divided by the assumed one, judged from
// the spacing of the tones (mostly 10 TDMA frames = 50000 samples). ok is false
// when the spacing is too irregular to tell.
func RateError(h []FCCHHit) (ratio float64, ok bool) {
	if len(h) < 6 {
		return 0, false
	}
	var d []int
	for i := 1; i < len(h); i++ {
		d = append(d, h[i].At-h[i-1].At)
	}
	sort.Ints(d)
	m := d[len(d)/2]
	same := 0
	for _, v := range d {
		if abs(v-m) < 300 {
			same++
		}
	}
	return float64(m) / 50000, same*2 > len(d)
}

// OnSchedule counts hits that follow an earlier one by 10 or 11 TDMA frames,
// the spacing only a real GSM control carrier has.
func OnSchedule(h []FCCHHit) int {
	n := 0
	for i := 1; i < len(h); i++ {
		for j := i - 1; j >= 0 && j >= i-4; j-- {
			d := h[i].At - h[j].At
			if abs(d-50000) < 200 || abs(d-55000) < 200 {
				n++
				break
			}
		}
	}
	return n
}
