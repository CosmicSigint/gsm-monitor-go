package dsp

import "math"

// LowPass designs a windowed-sinc (Hamming) low-pass FIR with the given number
// of taps, cutoff frequency and sample rate. Unity DC gain.
func LowPass(numtaps int, cutoff, fs float64) []float64 {
	taps := make([]float64, numtaps)
	fc := cutoff / fs
	mid := float64(numtaps-1) / 2
	var sum float64
	for i := range taps {
		n := float64(i) - mid
		h := 2 * fc
		if n != 0 {
			h = math.Sin(2*math.Pi*fc*n) / (math.Pi * n)
		}
		taps[i] = h * (0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(numtaps-1)))
		sum += taps[i]
	}
	for i := range taps {
		taps[i] /= sum
	}
	return taps
}
