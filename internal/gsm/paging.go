package gsm

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// Identity is a subscriber identity read from a paging request.
type Identity struct {
	Kind  string // "IMSI", "TMSI", "IMEI", "IMEISV"
	Value string // IMSI/IMEI digits, or TMSI as "0x" + 8 hex
}

func (id Identity) String() string { return id.Kind + " " + id.Value }

// decodeMI parses a Mobile Identity value (TS 24.008 10.5.1.4) — the octets
// after the length field. A TMSI there is 4 octets behind a filler nibble; an
// IMSI/IMEI/IMEISV is BCD with the first digit in the top nibble of octet 0 and
// an odd/even flag saying whether the final nibble is a filler.
func decodeMI(v []byte) (Identity, bool) {
	if len(v) == 0 {
		return Identity{}, false
	}
	odd := v[0]&0x08 != 0
	switch v[0] & 0x07 {
	case 1, 2, 3:
		kind := map[byte]string{1: "IMSI", 2: "IMEI", 3: "IMEISV"}[v[0]&0x07]
		nib := make([]byte, 0, 2*len(v))
		nib = append(nib, v[0]>>4)
		for _, o := range v[1:] {
			nib = append(nib, o&0x0f, o>>4)
		}
		if !odd { // the last nibble must be the 0xF filler
			if nib[len(nib)-1] != 0x0f {
				return Identity{}, false
			}
			nib = nib[:len(nib)-1]
		}
		var sb strings.Builder
		for _, d := range nib {
			if d > 9 {
				return Identity{}, false
			}
			sb.WriteByte('0' + d)
		}
		if sb.Len() < 6 { // an IMSI has MCC+MNC+MSIN; shorter is a mis-parse
			return Identity{}, false
		}
		return Identity{kind, sb.String()}, true
	case 4:
		if len(v) >= 5 {
			return Identity{"TMSI", fmt.Sprintf("0x%08x", binary.BigEndian.Uint32(v[1:5]))}, true
		}
	}
	return Identity{}, false
}

// Identities returns every subscriber identity in a decoded downlink block:
// paging requests on CCCH, and Mobile Identity IEs inside LAPDm MM messages
// (Location Updating Accept, TMSI Reallocation Command, ...).
func Identities(l2 []byte) []Identity {
	if _, _, ok := L2Channel(l2); ok { // Bbis BCCH/CCCH, incl. paging
		return PagingIdentities(l2)
	}
	if !isLAPDm(l2) { // GPRS RLC/MAC etc.: no LAPDm Mobile Identity to read here
		return nil
	}
	seen := map[string]bool{}
	var ids []Identity
	for _, l3 := range lapdmL3(l2) { // try SDCCH and SACCH header lengths
		for _, id := range mmIdentities(l3) {
			if !seen[id.String()] {
				seen[id.String()] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// lapdmL3 returns the L3 payload under a LAPDm frame, read as SDCCH (3-octet
// header) and as SACCH (a 2-octet L1 header before it), since we cannot always
// tell which; a wrong guess almost never yields a valid Mobile Identity.
func lapdmL3(l2 []byte) [][]byte {
	var out [][]byte
	for _, h := range []int{3, 5} {
		if len(l2) >= h {
			if n := int(l2[h-1]) >> 2; n > 0 && h+n <= len(l2) {
				out = append(out, l2[h:h+n])
			}
		}
	}
	return out
}

// mmIdentities pulls Mobile Identity IEs from an RR/MM L3 message. It handles
// the mandatory (untagged) Mobile Identity LV in the messages that carry one --
// the uplink Location Updating Request, CM Service/Re-establishment Request,
// Identity Response, IMSI Detach and Paging Response, plus the downlink TMSI
// Reallocation Command -- and any 0x17-tagged optional one. Every candidate is
// validated by decodeMI, so wrong offsets or stray 0x17 bytes yield nothing.
func mmIdentities(l3 []byte) []Identity {
	if len(l3) < 2 {
		return nil
	}
	pd, mt := l3[0]&0x0f, l3[1]
	if pd == 0x05 || pd == 0x03 { // MM/CC: bit 7 is the N(SD) send-sequence number
		mt &^= 0x40
	}
	var ids []Identity
	// addLV reads a length-prefixed Mobile Identity at offset off.
	addLV := func(off int) {
		if off < 2 || off >= len(l3) {
			return
		}
		n := int(l3[off])
		if off+1+n <= len(l3) {
			if id, ok := decodeMI(l3[off+1 : off+1+n]); ok {
				ids = append(ids, id)
			}
		}
	}
	// afterCM2 is the MI offset in messages laid out [1 octet][Classmark 2 LV][MI LV].
	afterCM2 := func() int {
		if len(l3) < 4 {
			return -1
		}
		return 4 + int(l3[3])
	}
	switch {
	case pd == 0x05 && mt == 0x08: // Location Updating Request: type/cksn(1)+LAI(5)+CM1(1)+MI
		addLV(9)
	case pd == 0x05 && mt == 0x19: // Identity Response: MI first
		addLV(2)
	case pd == 0x05 && mt == 0x01: // IMSI Detach Indication: detach/cksn(1)+CM1(1)+MI
		addLV(4)
	case pd == 0x05 && mt == 0x1a: // TMSI Reallocation Command (downlink): LAI(5)+MI
		addLV(7)
	case pd == 0x05 && (mt == 0x24 || mt == 0x28): // CM Service / Re-establishment Request
		addLV(afterCM2())
	case pd == 0x06 && mt == 0x27: // Paging Response
		addLV(afterCM2())
	}
	for i := 2; i+1 < len(l3); i++ { // any 0x17-tagged optional Mobile Identity
		if l3[i] == 0x17 {
			addLV(i + 1)
		}
	}
	return ids
}

// PagingIdentities returns the identities carried by a Paging Request (type 1,
// 2 or 3). Other messages yield none.
func PagingIdentities(l2 []byte) []Identity {
	if len(l2) < 4 {
		return nil
	}
	end := min(len(l2), 1+int(l2[0]>>2)) // ignore rest octets / filler
	var ids []Identity
	tmsi := func(b []byte) {
		if v := binary.BigEndian.Uint32(b); v != 0xffffffff { // 0xff.. = "no identity"
			ids = append(ids, Identity{"TMSI", fmt.Sprintf("0x%08x", v)})
		}
	}
	lv := func(p int) int { // decode a length-prefixed MI at p, return next index
		if p >= end {
			return p
		}
		n := int(l2[p])
		if p+1+n <= end {
			if id, ok := decodeMI(l2[p+1 : p+1+n]); ok {
				ids = append(ids, id)
			}
		}
		return p + 1 + n
	}
	tagged := func(p int) { // optional MI behind IEI 0x17
		if p+1 < end && l2[p] == 0x17 {
			lv(p + 1)
		}
	}
	switch l2[2] {
	case 0x21: // Type 1: MI1 (LV), optional MI2
		tagged(lv(4))
	case 0x22: // Type 2: two fixed TMSIs, optional MI3
		if end >= 12 {
			tmsi(l2[4:8])
			tmsi(l2[8:12])
			tagged(12)
		}
	case 0x24: // Type 3: four fixed TMSIs
		for off := 4; off+4 <= end && off <= 16; off += 4 {
			tmsi(l2[off : off+4])
		}
	}
	return ids
}
