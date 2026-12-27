package gsm

import (
	"bytes"
	"fmt"
	"testing"
)

// si3 is a real System Information Type 3 for PLMN 001/01 (00 f1 10 = MCC/MNC).
var si3 = []byte{
	0x49, 0x06, 0x1b, 0x00, 0x01, 0x00, 0xf1, 0x10, 0x00, 0x01, 0x58, 0x04,
	0x3c, 0x55, 0x65, 0x04, 0xa5, 0x00, 0x00, 0x3c, 0x2b, 0x2b, 0x2b,
}

func plmn(l2 []byte) string {
	o := l2[5:8]
	mcc := fmt.Sprintf("%d%d%d", o[0]&0xf, o[0]>>4, o[1]&0xf)
	mnc := fmt.Sprintf("%d%d", o[2]&0xf, o[2]>>4)
	return mcc + "/" + mnc
}

func TestXcchRoundTrip(t *testing.T) {
	bursts := XcchEncode(si3)
	if len(bursts) != 4 || len(bursts[0]) != 114 {
		t.Fatalf("encode shape wrong: %d bursts", len(bursts))
	}
	l2, ok, _ := XcchDecode(soft4(bursts[0], bursts[1], bursts[2], bursts[3]))
	if !ok {
		t.Fatal("FIRE parity failed on clean round-trip")
	}
	if !bytes.Equal(l2, si3) {
		t.Fatalf("decoded != original\n got %x\nwant %x", l2, si3)
	}
	if got := plmn(l2); got != "001/01" {
		t.Fatalf("PLMN parse: got %s want 001/01", got)
	}
	ch, name, ok := L2Channel(l2)
	if !ok || ch != GSMTAPChannelBCCH || name != "SI3" {
		t.Fatalf("classified as %d %q %v, want BCCH SI3", ch, name, ok)
	}
}

func TestXcchRejectsMisaligned(t *testing.T) {
	// A straddled/mis-aligned 4-tuple must fail the FIRE check.
	b := XcchEncode(si3)
	bad := XcchEncode([]byte{0x59, 0x06, 0x1a, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10,
		11, 12, 13, 14, 15, 16, 0xff, 0xa5, 0, 0})
	if _, ok, _ := XcchDecode(soft4(b[1], b[2], b[3], bad[0])); ok {
		t.Fatal("misaligned block wrongly passed FIRE")
	}
}

func soft4(b ...[]byte) (s [4][]float32) {
	for i := range s {
		s[i] = HardToSoft(b[i])
	}
	return
}

func TestFacchRoundTrip(t *testing.T) {
	enc := FacchEncode(si3) // reuse the SI3 bytes as an arbitrary 23-octet L2
	if len(enc) != 8 || len(enc[0]) != 114 {
		t.Fatalf("encode shape %dx%d", len(enc), len(enc[0]))
	}
	var soft [8][]float32
	for i := range soft {
		soft[i] = HardToSoft(enc[i])
	}
	l2, ok, flips := FacchDecode(soft)
	if !ok || flips != 0 {
		t.Fatalf("FACCH round-trip failed: ok=%v flips=%d", ok, flips)
	}
	if !bytes.Equal(l2, si3) {
		t.Fatalf("decoded != original\n got %x\nwant %x", l2, si3)
	}
}
