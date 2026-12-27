package source

import (
	"io"
	"testing"
	"time"
)

// ramp is a fake radio whose sample values are their own index.
type ramp struct{ at, end int }

func (r *ramp) Read(b []complex64) (int, error) {
	n := 0
	for ; n < len(b) && r.at < r.end; n++ {
		b[n] = complex(float32(r.at), 0)
		r.at++
	}
	if r.at >= r.end {
		return n, io.EOF
	}
	return n, nil
}
func (r *ramp) Lost() int64         { return 0 }
func (r *ramp) Overflows() int      { return 0 }
func (r *ramp) SampleRate() float64 { return 1e6 }
func (r *ramp) CenterFreq() float64 { return 0 }
func (r *ramp) Close() error        { return nil }

// A slow consumer must see gaps whose reported size is exactly right.
func TestBufferedAccountsForDrops(t *testing.T) {
	b := NewBuffered(&ramp{end: 8_000_000}, 1000, 0.01)
	defer b.Close()
	buf := make([]complex64, 1000)
	pos, gaps := 0, 0
	for {
		n, err := b.Read(buf)
		if l := int(b.Lost()); l > 0 {
			gaps++
			pos += l
		}
		if n > 0 && int(real(buf[0])) != pos {
			t.Fatalf("block starts at %d, accounting says %d", int(real(buf[0])), pos)
		}
		pos += n
		if err != nil {
			break
		}
		time.Sleep(3 * time.Millisecond)
	}
	if gaps == 0 || b.Dropped.Load() == 0 {
		t.Fatal("test never fell behind")
	}
}
