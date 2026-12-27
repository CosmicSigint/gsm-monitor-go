//go:build !uhd

package source

import "errors"

// OpenUHD is a stub: the binary was built without libuhd support. Rebuild with
//
//	go build -tags uhd
//
// on a host with the Ettus UHD driver (libuhd) installed.
func OpenUHD(args string, rate, center, gain float64, antenna string) (Source, error) {
	return nil, errors.New("built without UHD; rebuild with -tags uhd and libuhd installed")
}
