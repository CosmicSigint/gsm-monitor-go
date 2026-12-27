//go:build uhd

// Live USRP B210 source via the Ettus UHD C API (libuhd). This is the Ettus
// driver, not GNU Radio. Build with:  go build -tags uhd   (needs libuhd-dev).
//
// The B210 runs its stock FPGA image; all GSM DSP happens here on the host.
package source

/*
#cgo LDFLAGS: -luhd
#include <uhd.h>
#include <stdlib.h>
#include <string.h>

// Helper: recv one buffer of fc32 (interleaved float) samples.
static uhd_error rx_recv(uhd_rx_streamer_handle rx, float* buf, size_t nsamps,
                         uhd_rx_metadata_handle* md, size_t* recvd) {
    void* buffs[1];
    buffs[0] = (void*)buf;
    return uhd_rx_streamer_recv(rx, buffs, nsamps, md, 3.0, false, recvd);
}
*/
import "C"

import (
	"fmt"
	"math"
	"unsafe"
)

type uhdSource struct {
	usrp   C.uhd_usrp_handle
	rx     C.uhd_rx_streamer_handle
	md     C.uhd_rx_metadata_handle
	cbuf   *C.float
	cbufN  C.size_t
	rate   float64
	center float64

	started  bool
	wantFull int64 // device time expected for the next sample
	wantFrac float64
	lost     int64
	events   int
}

// OpenUHD opens a B210, tunes/configures RX, and starts continuous streaming.
func OpenUHD(args string, rate, center, gain float64, antenna string) (Source, error) {
	s := &uhdSource{rate: rate, center: center}

	cargs := C.CString(args)
	defer C.free(unsafe.Pointer(cargs))
	if e := C.uhd_usrp_make(&s.usrp, cargs); e != 0 {
		return nil, fmt.Errorf("uhd_usrp_make failed (%d)", int(e))
	}

	var actual C.double
	C.uhd_usrp_set_rx_rate(s.usrp, C.double(rate), 0)
	C.uhd_usrp_get_rx_rate(s.usrp, 0, &actual)
	s.rate = float64(actual)

	var tr C.uhd_tune_request_t
	tr.target_freq = C.double(center)
	tr.rf_freq_policy = C.UHD_TUNE_REQUEST_POLICY_AUTO
	tr.dsp_freq_policy = C.UHD_TUNE_REQUEST_POLICY_AUTO
	var trr C.uhd_tune_result_t
	if e := C.uhd_usrp_set_rx_freq(s.usrp, &tr, 0, &trr); e != 0 {
		return nil, fmt.Errorf("set_rx_freq failed (%d)", int(e))
	}
	C.uhd_usrp_set_rx_gain(s.usrp, C.double(gain), 0, C.CString(""))
	cant := C.CString(antenna)
	defer C.free(unsafe.Pointer(cant))
	C.uhd_usrp_set_rx_antenna(s.usrp, cant, 0)

	// Stream: fc32 on the host, sc16 over the wire.
	var sa C.uhd_stream_args_t
	sa.cpu_format = C.CString("fc32")
	sa.otw_format = C.CString("sc16")
	sa.args = C.CString("")
	chans := (*C.size_t)(C.malloc(C.sizeof_size_t))
	*chans = 0
	sa.channel_list = chans
	sa.n_channels = 1
	if e := C.uhd_rx_streamer_make(&s.rx); e != 0 {
		return nil, fmt.Errorf("rx_streamer_make failed (%d)", int(e))
	}
	if e := C.uhd_usrp_get_rx_stream(s.usrp, &sa, s.rx); e != 0 {
		return nil, fmt.Errorf("get_rx_stream failed (%d)", int(e))
	}
	C.uhd_rx_metadata_make(&s.md)

	var cmd C.uhd_stream_cmd_t
	cmd.stream_mode = C.UHD_STREAM_MODE_START_CONTINUOUS
	cmd.stream_now = true
	if e := C.uhd_rx_streamer_issue_stream_cmd(s.rx, &cmd); e != 0 {
		return nil, fmt.Errorf("issue_stream_cmd failed (%d)", int(e))
	}
	return s, nil
}

func (s *uhdSource) SampleRate() float64 { return s.rate }
func (s *uhdSource) CenterFreq() float64 { return s.center }

func (s *uhdSource) Read(buf []complex64) (int, error) {
	n := C.size_t(len(buf))
	if s.cbufN < n {
		if s.cbuf != nil {
			C.free(unsafe.Pointer(s.cbuf))
		}
		s.cbuf = (*C.float)(C.malloc(C.size_t(2) * n * C.sizeof_float))
		s.cbufN = n
	}
	var recvd C.size_t
	if e := C.rx_recv(s.rx, s.cbuf, n, &s.md, &recvd); e != 0 {
		return 0, fmt.Errorf("rx recv error (%d)", int(e))
	}
	var code C.uhd_rx_metadata_error_code_t
	C.uhd_rx_metadata_error_code(s.md, &code)
	switch code {
	case C.UHD_RX_METADATA_ERROR_CODE_NONE:
	case C.UHD_RX_METADATA_ERROR_CODE_OVERFLOW:
		s.events++ // the size of the hole follows from the next timestamp
	case C.UHD_RX_METADATA_ERROR_CODE_TIMEOUT:
		return 0, fmt.Errorf("no samples from the USRP for 3 s (timeout)")
	default:
		return 0, fmt.Errorf("USRP stream error 0x%x", int(code))
	}
	s.lost = 0
	if recvd == 0 {
		return 0, nil
	}
	// Compare the device timestamp with where this block should have started.
	var full C.int64_t
	var frac C.double
	C.uhd_rx_metadata_time_spec(s.md, &full, &frac)
	if s.started {
		gap := float64(int64(full)-s.wantFull) + float64(frac) - s.wantFrac
		if g := int64(math.Round(gap * s.rate)); g > 1 {
			s.lost = g
		}
	}
	s.started = true
	s.wantFull = int64(full)
	s.wantFrac = float64(frac) + float64(recvd)/s.rate
	fs := unsafe.Slice((*float32)(unsafe.Pointer(s.cbuf)), int(recvd)*2)
	for i := 0; i < int(recvd); i++ {
		buf[i] = complex(fs[2*i], fs[2*i+1])
	}
	return int(recvd), nil
}

// Lost is the number of samples missing before the last block read.
func (s *uhdSource) Lost() int64 { return s.lost }

// Overflows counts overflow events reported by the USRP.
func (s *uhdSource) Overflows() int { return s.events }

func (s *uhdSource) Close() error {
	var cmd C.uhd_stream_cmd_t
	cmd.stream_mode = C.UHD_STREAM_MODE_STOP_CONTINUOUS
	C.uhd_rx_streamer_issue_stream_cmd(s.rx, &cmd)
	if s.cbuf != nil {
		C.free(unsafe.Pointer(s.cbuf))
	}
	C.uhd_rx_metadata_free(&s.md)
	C.uhd_rx_streamer_free(&s.rx)
	C.uhd_usrp_free(&s.usrp)
	return nil
}
