//go:build rtlsdr

// Live RTL-SDR source via librtlsdr. Build with:  go build -tags rtlsdr
// (needs librtlsdr-dev). RTL-SDR is receive-only and tops out around 2.4 MS/s,
// so it suits a single ARFCN or a narrow range, not the whole band.
package source

/*
#cgo LDFLAGS: -lrtlsdr
#include <rtl-sdr.h>
#include <stdlib.h>
*/
import "C"

import (
	"fmt"
	"unsafe"
)

type rtlsdrSource struct {
	dev    *C.rtlsdr_dev_t
	rate   float64
	center float64
	raw    []byte
}

// OpenRTLSDR opens dongle `index`, tunes it, and prepares synchronous reads.
// gain is in dB; a negative gain selects the tuner's automatic gain. ppm is the
// crystal frequency correction (RTL dongles drift tens of ppm; at 900 MHz even
// 20 ppm is 18 kHz, beyond the per-burst correction, so set this for GSM).
func OpenRTLSDR(index int, rate, center, gain float64, ppm int) (Source, error) {
	s := &rtlsdrSource{rate: rate, center: center}
	if e := C.rtlsdr_open(&s.dev, C.uint32_t(index)); e != 0 {
		return nil, fmt.Errorf("rtlsdr_open(%d) failed (%d); is a dongle plugged in?", index, int(e))
	}
	C.rtlsdr_set_sample_rate(s.dev, C.uint32_t(rate))
	s.rate = float64(C.rtlsdr_get_sample_rate(s.dev))
	if ppm != 0 {
		C.rtlsdr_set_freq_correction(s.dev, C.int(ppm))
	}
	if e := C.rtlsdr_set_center_freq(s.dev, C.uint32_t(center)); e != 0 {
		C.rtlsdr_close(s.dev)
		return nil, fmt.Errorf("set_center_freq %.3f MHz failed (%d); outside the tuner's range?", center/1e6, int(e))
	}
	s.center = float64(C.rtlsdr_get_center_freq(s.dev))
	if gain < 0 {
		C.rtlsdr_set_tuner_gain_mode(s.dev, 0) // 0 = automatic
	} else {
		C.rtlsdr_set_tuner_gain_mode(s.dev, 1) // 1 = manual
		C.rtlsdr_set_tuner_gain(s.dev, C.int(gain*10))
	}
	C.rtlsdr_reset_buffer(s.dev)
	return s, nil
}

func (s *rtlsdrSource) SampleRate() float64 { return s.rate }
func (s *rtlsdrSource) CenterFreq() float64 { return s.center }

// Lost/Overflows: librtlsdr's synchronous reader drops samples silently when the
// host falls behind and gives no count, so losses can only be inferred from the
// decode side (the Buffered wrapper), not reported here.
func (s *rtlsdrSource) Lost() int64    { return 0 }
func (s *rtlsdrSource) Overflows() int { return 0 }

func (s *rtlsdrSource) Read(buf []complex64) (int, error) {
	need := len(buf) * 2 // 8-bit I + 8-bit Q per sample
	if cap(s.raw) < need {
		s.raw = make([]byte, need)
	}
	raw := s.raw[:need]
	var n C.int
	if e := C.rtlsdr_read_sync(s.dev, unsafe.Pointer(&raw[0]), C.int(need), &n); e != 0 {
		return 0, fmt.Errorf("rtlsdr_read_sync failed (%d)", int(e))
	}
	got := int(n) / 2
	for i := 0; i < got; i++ {
		// Unsigned 8-bit offset-binary centred at 127.5.
		buf[i] = complex(float32((float64(raw[2*i])-127.5)/127.5),
			float32((float64(raw[2*i+1])-127.5)/127.5))
	}
	return got, nil
}

func (s *rtlsdrSource) Close() error {
	if s.dev != nil {
		C.rtlsdr_close(s.dev)
		s.dev = nil
	}
	return nil
}
