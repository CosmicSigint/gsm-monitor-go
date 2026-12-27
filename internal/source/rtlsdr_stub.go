//go:build !rtlsdr

package source

import "errors"

// OpenRTLSDR is a stub: the binary was built without librtlsdr support. Rebuild
// with
//
//	go build -tags rtlsdr
//
// on a host with librtlsdr installed.
func OpenRTLSDR(index int, rate, center, gain float64, ppm int) (Source, error) {
	return nil, errors.New("built without RTL-SDR; rebuild with -tags rtlsdr and librtlsdr installed")
}
