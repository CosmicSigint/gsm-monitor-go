package source

import (
	"sync"
	"sync/atomic"
)

// Buffered decouples a live radio from processing. A goroutine always keeps
// reading, so the radio itself never overflows just because decoding is slow.
// If the queue fills, it discards everything until the queue has drained and
// then resumes. That turns "too slow" into long unbroken stretches with clean
// gaps between them, instead of constant small losses that break every block.
type Buffered struct {
	Source
	q       chan block
	free    chan []complex64
	quit    chan struct{}
	once    sync.Once
	lost    int64
	Dropped atomic.Int64 // samples discarded because processing was behind
	hwLost  atomic.Int64 // samples the hardware lost
}

type block struct {
	x    []complex64
	lost int64
	err  error
}

// NewBuffered queues up to secs of signal in blocks of n samples.
func NewBuffered(src Source, n int, secs float64) *Buffered {
	depth := max(4, int(secs*src.SampleRate()/float64(n)))
	b := &Buffered{Source: src, q: make(chan block, depth), free: make(chan []complex64, depth),
		quit: make(chan struct{})}
	for i := 0; i < depth; i++ { // never more than the queue holds, so pump cannot block
		b.free <- make([]complex64, n)
	}
	go b.pump()
	return b
}

func (b *Buffered) pump() {
	defer close(b.q)
	var lost int64
	dropping := false
	scratch := make([]complex64, 1<<16)
	for {
		select {
		case <-b.quit:
			return
		default:
		}
		var buf []complex64
		if dropping && len(b.q) == 0 {
			dropping = false
		}
		if !dropping {
			select {
			case buf = <-b.free:
			default:
				dropping = true
			}
		}
		if dropping {
			n, err := b.Source.Read(scratch)
			b.hwLost.Add(b.Source.Lost())
			b.Dropped.Add(int64(n))
			lost += b.Source.Lost() + int64(n)
			if err != nil {
				select {
				case b.q <- block{lost: lost, err: err}:
				case <-b.quit:
				}
				return
			}
			continue
		}
		n, err := b.Source.Read(buf[:cap(buf)])
		b.hwLost.Add(b.Source.Lost())
		lost += b.Source.Lost()
		if n == 0 && err == nil {
			b.free <- buf
			continue
		}
		select {
		case b.q <- block{x: buf[:n], lost: lost, err: err}:
		case <-b.quit:
			return
		}
		lost = 0
		if err != nil {
			return
		}
	}
}

// Read returns the next queued block.
func (b *Buffered) Read(buf []complex64) (int, error) {
	bl, ok := <-b.q
	if !ok {
		return 0, errClosed
	}
	n := copy(buf, bl.x)
	b.lost = bl.lost
	if bl.x != nil {
		b.free <- bl.x
	}
	return n, bl.err
}

// Lost reports samples missing before the last block, from any cause.
func (b *Buffered) Lost() int64 { return b.lost }

// HardwareLost reports samples the radio itself failed to deliver.
func (b *Buffered) HardwareLost() int64 { return b.hwLost.Load() }

// Close stops the reader and closes the radio.
func (b *Buffered) Close() error {
	b.once.Do(func() { close(b.quit) })
	for range b.q { // wait for the reader to stop touching the source
	}
	return b.Source.Close()
}

type closedErr struct{}

func (closedErr) Error() string { return "source closed" }

var errClosed error = closedErr{}
