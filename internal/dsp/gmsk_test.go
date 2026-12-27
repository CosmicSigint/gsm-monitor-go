package dsp

import (
	"math/rand"
	"testing"
)

// berMin compares two bit slices allowing a global inversion (BPSK ambiguity).
func berMin(a, b []byte) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var e0, e1 int
	for i := 2; i < n-2; i++ {
		if a[i] != b[i] {
			e0++
		}
		if a[i] != (1 - b[i]) {
			e1++
		}
	}
	d := float64(n - 4)
	if float64(e1) < float64(e0) {
		return float64(e1) / d
	}
	return float64(e0) / d
}

func TestGMSKRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	bits := make([]byte, 400)
	for i := range bits {
		bits[i] = byte(rng.Intn(2))
	}
	x := Modulate(bits, sps)
	rec, p := DemodBits(x, sps, -1, 0)
	ber := berMin(bits, rec)
	t.Logf("noiseless round-trip BER=%.4f (sampling phase p=%d)", ber, p)
	if ber != 0 {
		t.Fatalf("expected bit-exact noiseless demod, got BER=%.4f", ber)
	}
}
