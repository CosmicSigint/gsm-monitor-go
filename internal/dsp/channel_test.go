package dsp

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"

	"gsmsniff/internal/gsm"
)

func normalBurst(tsc int, rng *rand.Rand) []byte {
	b := make([]byte, gsm.BitsPerBurst)
	for i := 3; i < 60; i++ {
		b[i] = byte(rng.Intn(2))
	}
	copy(b[61:87], gsm.TrainingSequences[tsc][:])
	for i := 88; i < 145; i++ {
		b[i] = byte(rng.Intn(2))
	}
	return b
}

func TestChannelizerMultiARFCN(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	const fs = 26e6
	center := 947.4e6
	spsWide := int(math.Round(fs / gsm.SymbolRate)) // 96, exact
	active := map[int]int{12: 5, 100: 2}            // ARFCN -> TSC

	// Build each channel at the wideband rate, place at its offset, sum.
	type chdef struct {
		arfcn, tsc int
		sig        []complex128
	}
	var defs []chdef
	maxLen := 0
	for arfcn, tsc := range active {
		var bits []byte
		for f := 0; f < 8; f++ { // 8 frames of back-to-back bursts
			bits = append(bits, normalBurst(tsc, rng)...)
			bits = append(bits, make([]byte, 8)...) // guard-ish gap
		}
		sig := Modulate(bits, spsWide)
		defs = append(defs, chdef{arfcn, tsc, sig})
		if len(sig) > maxLen {
			maxLen = len(sig)
		}
	}
	wide := make([]complex128, maxLen)
	for _, d := range defs {
		fhz, _ := gsm.DownlinkHz(d.arfcn)
		off := fhz - center
		w := 2 * math.Pi * off / fs
		for i, v := range d.sig {
			wide[i] += v * cmplx.Exp(complex(0, w*float64(i)))
		}
	}
	// A little noise.
	for i := range wide {
		wide[i] += complex(0.02*rng.NormFloat64(), 0.02*rng.NormFloat64())
	}

	in := make([]complex64, len(wide))
	for i, v := range wide {
		in[i] = complex64(v)
	}
	det := NewDetector()

	// Active channels must be found with the right TSC; a silent one must not.
	for _, arfcn := range []int{12, 100, 50} {
		fhz, _ := gsm.DownlinkHz(arfcn)
		ch := NewChannel(fhz-center, fs, gsm.ChannelRate(sps))
		base := ch.Process(in)
		bursts := det.Detect(base, 0, len(base))
		if want, ok := active[arfcn]; ok {
			if len(bursts) == 0 {
				t.Fatalf("ARFCN %d: no bursts detected", arfcn)
			}
			for _, b := range bursts {
				if b.TSC != want {
					t.Fatalf("ARFCN %d: got TSC %d want %d", arfcn, b.TSC, want)
				}
			}
			t.Logf("ARFCN %d: %d bursts, TSC %d (metric %.2f)", arfcn, len(bursts), want, bursts[0].Metric)
		} else if len(bursts) > 0 {
			t.Fatalf("silent ARFCN %d: %d false bursts", arfcn, len(bursts))
		} else {
			t.Logf("ARFCN %d: silent (correct)", arfcn)
		}
	}
}
