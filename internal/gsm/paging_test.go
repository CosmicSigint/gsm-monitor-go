package gsm

import "testing"

func frame(b ...byte) []byte {
	f := make([]byte, 23)
	for i := range f {
		f[i] = 0x2b
	}
	copy(f, b)
	return f
}

func join(ids []Identity) string {
	s := ""
	for i, id := range ids {
		if i > 0 {
			s += ","
		}
		s += id.String()
	}
	return s
}

func TestPagingIdentities(t *testing.T) {
	cases := []struct {
		name string
		l2   []byte
		want string
	}{
		{"type1 IMSI odd", frame(0x31, 0x06, 0x21, 0x00, 0x08, 0x09, 0x10, 0x10, 0x10, 0x32, 0x54, 0x76, 0x98), "IMSI 001010123456789"},
		{"type1 IMSI even", frame(0x2d, 0x06, 0x21, 0x00, 0x07, 0x01, 0x10, 0x32, 0x54, 0x76, 0x98, 0xf0), "IMSI 001234567890"},
		{"type1 IMSI + TMSI2", frame(0x4d, 0x06, 0x21, 0x00, 0x08, 0x09, 0x10, 0x10, 0x10, 0x32, 0x54, 0x76, 0x98, 0x17, 0x05, 0xf4, 0xde, 0xad, 0xbe, 0xef), "IMSI 001010123456789,TMSI 0xdeadbeef"},
		{"type1 no identity", frame(0x19, 0x06, 0x21, 0x00, 0x01, 0xf0), ""},
		{"type2 two TMSIs", frame(0x2d, 0x06, 0x22, 0x00, 0x11, 0x22, 0x33, 0x44, 0xaa, 0xbb, 0xcc, 0xdd), "TMSI 0x11223344,TMSI 0xaabbccdd"},
		{"type3 four TMSIs", frame(0x4d, 0x06, 0x24, 0x00, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16), "TMSI 0x01020304,TMSI 0x05060708,TMSI 0x090a0b0c,TMSI 0x0d0e0f10"},
		{"not paging", frame(0x49, 0x06, 0x1b, 0x00), ""},
	}
	for _, c := range cases {
		if got := join(PagingIdentities(c.l2)); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestClassifyL2(t *testing.T) {
	si3 := frame(0x49, 0x06, 0x1b, 0x00, 0x01, 0x00, 0xf1, 0x10) // Bbis RR SI3
	if c, n, p := ClassifyL2(si3); c != GSMTAPChannelBCCH || n != "SI3" || !p {
		t.Errorf("SI3 -> %d %q primary=%v, want BCCH SI3 true", c, n, p)
	}
	// A LAPDm UI frame (addr, ctrl, len, then L3 with a protocol discriminator).
	rr := frame(0x01, 0x03, 0x0d, 0x06, 0x21) // L3 PD low-nibble 6 = RR
	if c, n, p := ClassifyL2(rr); c != GSMTAPChannelSDCCH || n != "RR" || p {
		t.Errorf("LAPDm RR -> %d %q primary=%v, want SDCCH RR false", c, n, p)
	}
	mm := frame(0x01, 0x03, 0x0d, 0x05, 0x02) // PD 5 = MM
	if c, n, _ := ClassifyL2(mm); c != GSMTAPChannelSDCCH || n != "MM" {
		t.Errorf("LAPDm MM -> %d %q, want SDCCH MM", c, n)
	}
}

func TestLapdmIdentities(t *testing.T) {
	// SDCCH LAPDm: addr, ctrl, len=(16<<2|1), then MM TMSI Realloc Cmd carrying
	// IMSI 001010123456789 as the mandatory Mobile Identity after the 5-byte LAI.
	realloc := frame(0x03, 0x03, 0x41, 0x05, 0x1a, 0x00, 0xf1, 0x10, 0x00, 0x01,
		0x08, 0x09, 0x10, 0x10, 0x10, 0x32, 0x54, 0x76, 0x98)
	if got := join(Identities(realloc)); got != "IMSI 001010123456789" {
		t.Errorf("TMSI-realloc IMSI: got %q", got)
	}
	// Location Updating Accept with an optional Mobile Identity (TMSI) TLV 0x17.
	accept := frame(0x03, 0x03, 0x39, 0x05, 0x02, 0x00, 0xf1, 0x10, 0x00, 0x01,
		0x17, 0x05, 0xf4, 0xde, 0xad, 0xbe, 0xef)
	if got := join(Identities(accept)); got != "TMSI 0xdeadbeef" {
		t.Errorf("loc-upd-accept TMSI: got %q", got)
	}
	// A plain BCCH SI3 still yields nothing.
	if got := join(Identities(frame(0x49, 0x06, 0x1b, 0x00))); got != "" {
		t.Errorf("SI3 should carry no identity, got %q", got)
	}
}

func TestClassifyGPRSvsLAPDm(t *testing.T) {
	// The user's real frame: not LAPDm (addr 0x40 EA=0, len octet 0x88 EL=0) ->
	// a GPRS CS-1 block, must be labelled PDCH, never SDCCH.
	gprs := []byte{0x40, 0x23, 0x88, 0xd8, 0x21, 0xec, 0x6b, 0x8b, 0x2b, 0x2b, 0x2b,
		0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b, 0x2b}
	if c, n, _ := ClassifyL2(gprs); c != GSMTAPChannelPDCH || n != "PDCH" {
		t.Errorf("GPRS block -> %d %q, want PDCH", c, n)
	}
	if ids := Identities(gprs); ids != nil {
		t.Errorf("no identities should be read from a GPRS block, got %v", ids)
	}
	// A genuine circuit LAPDm frame still classifies as SDCCH.
	lapdm := []byte{0x03, 0x03, 0x0d, 0x06, 0x21, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	if c, n, _ := ClassifyL2(lapdm); c != GSMTAPChannelSDCCH || n != "RR" {
		t.Errorf("LAPDm RR -> %d %q, want SDCCH RR", c, n)
	}
}

func TestUplinkIdentities(t *testing.T) {
	// IMSI 001010123456789 as a mandatory Mobile Identity LV.
	mi := []byte{0x09, 0x10, 0x10, 0x10, 0x32, 0x54, 0x76, 0x98} // len 8
	want := "IMSI 001010123456789"
	// LAPDm-wrap an L3 body: addr 0x01, ctrl 0x00, length octet, L3, fill to 23.
	wrap := func(l3 ...byte) []byte {
		f := append([]byte{0x01, 0x00, byte(len(l3)<<2 | 1)}, l3...)
		for len(f) < 23 {
			f = append(f, 0x2b)
		}
		return f
	}
	cases := []struct {
		name string
		l3   []byte
	}{
		{"LocationUpdatingRequest", append([]byte{0x05, 0x08, 0x00, 0x00, 0xf1, 0x10, 0x00, 0x01, 0x00, 0x08}, mi...)},
		{"IdentityResponse", append([]byte{0x05, 0x19, 0x08}, mi...)},
		{"CMServiceRequest", append([]byte{0x05, 0x24, 0x01, 0x03, 0xaa, 0xbb, 0xcc, 0x08}, mi...)},
		{"PagingResponse", append([]byte{0x06, 0x27, 0x00, 0x03, 0xaa, 0xbb, 0xcc, 0x08}, mi...)},
		{"IMSIDetach", append([]byte{0x05, 0x01, 0x00, 0x00, 0x08}, mi...)},
	}
	for _, c := range cases {
		if got := join(Identities(wrap(c.l3...))); got != want {
			t.Errorf("%s: got %q want %q", c.name, got, want)
		}
		// Uplink MM messages set the N(SD) bit (0x40) in the message type; the
		// same frame with that bit set must still be parsed.
		nsd := append([]byte(nil), c.l3...)
		if nsd[0]&0x0f == 0x05 {
			nsd[1] |= 0x40
			if got := join(Identities(wrap(nsd...))); got != want {
				t.Errorf("%s with N(SD)=1 (mt=0x%02x): got %q want %q", c.name, nsd[1], got, want)
			}
		}
	}
}
