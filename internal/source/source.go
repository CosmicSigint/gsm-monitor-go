// Package source provides IQ sample sources: a capture-file reader and (behind
// the "uhd" build tag) a live USRP B210 streamer via libuhd.
package source

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
)

// Source yields complex baseband samples.
type Source interface {
	// Read fills buf with up to len(buf) samples, returning the count read.
	Read(buf []complex64) (int, error)
	// Lost is how many samples are missing between the previous block and the
	// one just read. Callers must not join signal across a loss.
	Lost() int64
	// Overflows counts loss events reported by the hardware.
	Overflows() int
	SampleRate() float64
	CenterFreq() float64
	Close() error
}

// FileSource reads interleaved IQ: fc32 (.cfile) or sc16 (UHD "short").
type FileSource struct {
	f            *os.File
	rate, center float64
	sc16         bool
	raw          []byte
}

// OpenFile opens a capture. format is "fc32" or "sc16".
func OpenFile(path, format string, rate, center float64) (*FileSource, error) {
	if format != "fc32" && format != "sc16" {
		return nil, fmt.Errorf("unknown -format %q (use fc32 or sc16)", format)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return &FileSource{f: f, rate: rate, center: center, sc16: format == "sc16"}, nil
}

func (s *FileSource) SampleRate() float64 { return s.rate }
func (s *FileSource) CenterFreq() float64 { return s.center }
func (s *FileSource) Lost() int64         { return 0 }
func (s *FileSource) Overflows() int      { return 0 }
func (s *FileSource) Close() error        { return s.f.Close() }

func (s *FileSource) Read(buf []complex64) (int, error) {
	size := 8
	if s.sc16 {
		size = 4
	}
	if cap(s.raw) < len(buf)*size {
		s.raw = make([]byte, len(buf)*size)
	}
	raw := s.raw[:len(buf)*size]
	n, err := io.ReadFull(s.f, raw)
	n /= size
	for i := 0; i < n; i++ {
		b := raw[i*size:]
		if s.sc16 {
			buf[i] = complex(float32(int16(binary.LittleEndian.Uint16(b)))/32768,
				float32(int16(binary.LittleEndian.Uint16(b[2:])))/32768)
		} else {
			buf[i] = complex(math.Float32frombits(binary.LittleEndian.Uint32(b)),
				math.Float32frombits(binary.LittleEndian.Uint32(b[4:])))
		}
	}
	if err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	return n, err
}
