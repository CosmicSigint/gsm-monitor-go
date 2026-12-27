// Package sniff assembles detected bursts into BCCH/CCCH L2 frames.
//
// A block is 4 bursts in the same timeslot of 4 consecutive TDMA frames, so its
// bursts are exactly 5000 samples apart. For each burst the next three are
// looked up on that grid and the block is decoded; the 40-bit FIRE parity
// rejects starts that are not block-aligned.
package sniff

import (
	"sort"

	"gsmsniff/internal/gsm"
)

const (
	FrameLen = 8 * 625 // one TDMA frame at 4 samples/symbol
	SlotLen  = 625
	// GridTol is how far a burst may sit off the frame grid. Real jitter is
	// 1-3 samples; a wide tolerance would join bursts of different timeslots.
	GridTol = 12
)

// DetBurst is one detected normal burst.
type DetBurst struct {
	Mid    int // global sample index of the midamble
	TSC    int
	FoffHz float64
	MidErr int
	SNRdB  float64
	Soft   []float32 // 114 coded data bits, for decoding
	Bits   []byte    // 148 hard bits, for forwarding traffic bursts
	Steal  bool      // both stealing flags set: the burst carries FACCH, not speech
}

// Frame is a decoded 23-octet signalling frame. Primary marks the broadcast/
// common-control (BCCH/CCCH) messages; the rest are LAPDm DCCH frames.
type Frame struct {
	FirstMid int
	Channel  int
	Name     string
	Primary  bool
	TSC      int
	Flips    int
	L2       []byte
}

// Attempt describes what happened to one possible block start (for -debug).
type Attempt struct {
	Bursts  []DetBurst // the 1..4 bursts found on the grid
	Slip    int        // nearest burst to the first missing one, minus its expected position
	HasSlip bool       // such a burst exists within half a slot
	FireOK  bool
	Flips   int
	Name    string
}

// Stats counts block assembly outcomes. Bursts already used by a decoded block
// are not counted as starts again.
type Stats struct {
	Starts    int    // bursts tried as the first of a block
	Reach     [5]int // starts with exactly k consecutive bursts on the grid
	Decoded   int    // FIRE valid
	Output    int    // of those, BCCH/CCCH (primary)
	Extra     int    // of those, other channel types (SDCCH/SACCH, LAPDm)
	Facch     int    // FACCH/F blocks decoded off a traffic channel
	FireFail  int
	Slips     map[int]int // off-grid distance of the nearest burst, when a partner is missing
	FlipsOK   int         // sum over decoded blocks
	FlipsFail int         // sum over failed blocks
	Names     map[string]int
	PerSlot   [8]int // starts by position in the TDMA frame (relative)
}

// Assembler builds blocks from a stream of bursts in time order.
type Assembler struct {
	Stats  Stats
	Trace  func(Attempt)  // optional
	OnDrop func(DetBurst) // optional: a burst that never joined a valid block (traffic/TCH)

	bs   []DetBurst
	next int
	used map[int]bool
}

// dropUnused forwards, via OnDrop, every one of the first upto bursts that no
// FIRE-valid block ever used -- i.e. traffic (TCH) and unmatched bursts.
func (a *Assembler) dropUnused(upto int) {
	if a.OnDrop == nil {
		return
	}
	for _, b := range a.bs[:upto] {
		if !a.used[b.Mid] {
			a.OnDrop(b)
		}
	}
}

// NewAssembler returns an empty assembler.
func NewAssembler() *Assembler {
	return &Assembler{used: map[int]bool{}, Stats: Stats{Slips: map[int]int{}, Names: map[string]int{}}}
}

// Add appends a burst; bursts must arrive in time order.
func (a *Assembler) Add(b DetBurst) { a.bs = append(a.bs, b) }

// Break marks a loss of samples: nothing may be chained across it.
func (a *Assembler) Break() []Frame {
	out := a.Advance(1 << 62)
	a.dropUnused(a.next) // flush whatever Advance did not prune
	a.bs, a.next, a.used = a.bs[:0], 0, map[int]bool{}
	return out
}

// Advance decodes every start whose whole block lies before horizon. Each burst
// is tried exactly once.
func (a *Assembler) Advance(horizon int) []Frame {
	var out []Frame
	// 7 frames of margin so an 8-burst FACCH/F block is fully buffered before
	// its start is tried (a 4-burst block needs only 3, but waiting is cheap).
	for ; a.next < len(a.bs) && a.bs[a.next].Mid+7*FrameLen+SlotLen < horizon; a.next++ {
		s := a.bs[a.next]
		if a.used[s.Mid] {
			continue
		}
		if f, ok := a.try(a.next); ok {
			out = append(out, f)
		} else if a.bs[a.next].Steal { // stolen burst: try FACCH/F (8-burst)
			if f, ok := a.tryFacch(a.next); ok {
				out = append(out, f)
			}
		}
	}
	if a.next > 256 { // prune
		a.dropUnused(a.next)
		for _, b := range a.bs[:a.next] {
			delete(a.used, b.Mid)
		}
		a.bs = append(a.bs[:0], a.bs[a.next:]...)
		a.next = 0
	}
	return out
}

// tryFacch attempts a FACCH/F block: 8 bursts one frame apart on the same TSC,
// mostly carrying stealing flags. On success the 8 bursts are marked used so
// they are not also forwarded as raw traffic.
func (a *Assembler) tryFacch(i int) (Frame, bool) {
	s := a.bs[i]
	var idx [8]int
	idx[0] = i
	steal := 0
	if s.Steal {
		steal++
	}
	for k := 1; k < 8; k++ {
		j, d := a.nearest(s.Mid + k*FrameLen)
		if j < 0 || d > GridTol || d < -GridTol || a.bs[j].TSC != s.TSC {
			return Frame{}, false
		}
		idx[k] = j
		if a.bs[j].Steal {
			steal++
		}
	}
	if steal < 6 { // tolerate a couple of flipped stealing flags
		return Frame{}, false
	}
	var soft [8][]float32
	for k, ci := range idx {
		soft[k] = a.bs[ci].Soft
	}
	l2, ok, flips := gsm.FacchDecode(soft)
	if !ok {
		return Frame{}, false
	}
	for _, ci := range idx {
		a.used[a.bs[ci].Mid] = true
	}
	a.Stats.Facch++
	a.Stats.Extra++
	_, name, _ := gsm.ClassifyL2(l2)
	a.Stats.Names["FACCH"]++
	return Frame{FirstMid: s.Mid, Channel: gsm.GSMTAPChannelTCHF, Name: "FACCH/" + name,
		Primary: false, TSC: s.TSC, Flips: flips, L2: l2}, true
}

func (a *Assembler) try(i int) (Frame, bool) {
	st := &a.Stats
	s := a.bs[i]
	st.Starts++
	st.PerSlot[(s.Mid+SlotLen/2)/SlotLen%8]++
	at := Attempt{Bursts: []DetBurst{s}}
	for k := 1; k < 4; k++ {
		want := s.Mid + k*FrameLen
		j, d := a.nearest(want)
		if j < 0 || d > GridTol || d < -GridTol || a.bs[j].TSC != s.TSC {
			if j >= 0 && (d > GridTol || d < -GridTol) && d <= SlotLen/2 && d >= -SlotLen/2 {
				at.Slip, at.HasSlip = d, true
				st.Slips[d]++
			}
			break
		}
		at.Bursts = append(at.Bursts, a.bs[j])
	}
	st.Reach[len(at.Bursts)]++
	var fr Frame
	emit := false
	if len(at.Bursts) == 4 {
		var soft [4][]float32
		for k := range soft {
			soft[k] = at.Bursts[k].Soft
		}
		var l2 []byte
		l2, at.FireOK, at.Flips = gsm.XcchDecode(soft)
		if at.FireOK {
			st.Decoded++
			st.FlipsOK += at.Flips
			for _, b := range at.Bursts {
				a.used[b.Mid] = true
			}
			ch, name, primary := gsm.ClassifyL2(l2)
			at.Name = name
			if primary {
				st.Output++
			} else {
				st.Extra++
			}
			st.Names[name]++
			fr = Frame{FirstMid: s.Mid, Channel: ch, Name: name, Primary: primary, TSC: s.TSC, Flips: at.Flips, L2: l2}
			emit = true
		} else {
			st.FireFail++
			st.FlipsFail += at.Flips
		}
	}
	if a.Trace != nil {
		a.Trace(at)
	}
	return fr, emit
}

// nearest returns the burst closest to position want and its signed distance.
func (a *Assembler) nearest(want int) (int, int) {
	j := sort.Search(len(a.bs), func(i int) bool { return a.bs[i].Mid >= want })
	best, bd := -1, 0
	for _, c := range [2]int{j - 1, j} {
		if c >= 0 && c < len(a.bs) {
			if d := a.bs[c].Mid - want; best < 0 || d*d < bd*bd {
				best, bd = c, d
			}
		}
	}
	return best, bd
}
