package sniff

import (
	"bytes"
	"testing"

	"gsmsniff/internal/gsm"
)

var si3 = []byte{
	0x49, 0x06, 0x1b, 0x00, 0x01, 0x00, 0xf1, 0x10, 0x00, 0x01, 0x58, 0x04,
	0x3c, 0x55, 0x65, 0x04, 0xa5, 0x00, 0x00, 0x3c, 0x2b, 0x2b, 0x2b,
}

// bursts places an SI3 block on one slot and an unrelated full slot beside it.
// slip shifts everything from the third frame on, like lost samples do.
func run(slip int) (*Assembler, []Frame) {
	a := NewAssembler()
	enc := gsm.XcchEncode(si3)
	for i := 0; i < 4; i++ {
		s := 0
		if i >= 2 {
			s = slip
		}
		a.Add(DetBurst{Mid: 777 + i*FrameLen + s, TSC: 2, Soft: gsm.HardToSoft(enc[i])})
		a.Add(DetBurst{Mid: 777 + i*FrameLen + SlotLen + s, TSC: 2, Soft: make([]float32, 114)})
	}
	return a, a.Advance(1 << 62)
}

func TestAssemblerFindsSI3(t *testing.T) {
	a, fr := run(0)
	if len(fr) != 1 || fr[0].Name != "SI3" || fr[0].Channel != gsm.GSMTAPChannelBCCH {
		t.Fatalf("got %+v", fr)
	}
	if a.Stats.Reach[4] != 2 || a.Stats.Decoded != 1 {
		t.Fatalf("stats %+v", a.Stats)
	}
}

// Bursts 44 samples off the frame grid must be reported as a slip, not joined.
func TestAssemblerReportsSlip(t *testing.T) {
	a, fr := run(44)
	if len(fr) != 0 || a.Stats.Reach[4] != 0 || a.Stats.Slips[44] == 0 {
		t.Fatalf("frames %d stats %+v", len(fr), a.Stats)
	}
}

func TestOnDropForwardsOnlyTraffic(t *testing.T) {
	a := NewAssembler()
	dropped := map[int]bool{}
	a.OnDrop = func(b DetBurst) { dropped[b.Mid] = true }
	enc := gsm.XcchEncode(si3)
	// A valid SI3 block: 4 bursts one frame apart. These are control, not traffic.
	ctrl := map[int]bool{}
	soft := map[int][]float32{}
	for i := 0; i < 4; i++ {
		m := 5000 + i*FrameLen
		ctrl[m] = true
		soft[m] = gsm.HardToSoft(enc[i])
	}
	traffic := map[int]bool{3000: true, 9000: true, 14000: true, 21000: true}
	// Bursts must be added in time order, as the live pipeline delivers them.
	all := []int{3000, 5000, 9000, 10000, 14000, 15000, 20000, 21000}
	for _, m := range all {
		b := DetBurst{Mid: m, TSC: 5, Soft: make([]float32, 114)}
		if ctrl[m] {
			b.TSC, b.Soft = 2, soft[m]
		}
		a.Add(b)
	}
	a.Break() // flush
	for m := range ctrl {
		if dropped[m] {
			t.Errorf("control burst %d was forwarded as traffic", m)
		}
	}
	for m := range traffic {
		if !dropped[m] {
			t.Errorf("traffic burst %d was not forwarded", m)
		}
	}
}

func TestFacchDecodeInAssembler(t *testing.T) {
	a := NewAssembler()
	var tchBursts int
	a.OnDrop = func(b DetBurst) { tchBursts++ }
	enc := gsm.FacchEncode(si3) // 8 x 114, an arbitrary L2 payload
	// 8 stolen bursts, one frame apart, on timeslot 2 of 8 consecutive frames.
	for i := 0; i < 8; i++ {
		a.Add(DetBurst{Mid: 2*SlotLen + i*FrameLen, TSC: 4, Steal: true,
			Soft: gsm.HardToSoft(enc[i])})
	}
	// A couple of ordinary speech bursts (not stolen) that should be forwarded.
	a.Add(DetBurst{Mid: 2*SlotLen + 8*FrameLen, TSC: 4, Soft: make([]float32, 114)})
	frames := a.Break()
	var fc *Frame
	for i := range frames {
		if frames[i].Channel == gsm.GSMTAPChannelTCHF {
			fc = &frames[i]
		}
	}
	if fc == nil {
		t.Fatalf("no FACCH frame decoded; got %+v", frames)
	}
	if !bytes.Equal(fc.L2, si3) || fc.Primary {
		t.Fatalf("FACCH frame wrong: %x primary=%v", fc.L2, fc.Primary)
	}
	if a.Stats.Facch != 1 {
		t.Errorf("Facch stat = %d, want 1", a.Stats.Facch)
	}
	if tchBursts == 0 {
		t.Error("the speech burst should have been forwarded as traffic")
	}
}
