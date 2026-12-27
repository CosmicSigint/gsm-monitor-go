package gsm

import (
	"encoding/binary"
	"net"
)

// GSMTAP (libosmocore gsmtap.h) constants.
const (
	GSMTAPVersion     = 0x02
	GSMTAPTypeUM      = 0x01 // decoded Um L2/L3 frames (Wireshark dissects these)
	GSMTAPTypeUMBurst = 0x03 // raw Um bursts
	// Burst sub-types (gsmtap.h). Note NORMAL is 0x06, not 0x01 (0x01 is FCCH).
	GSMTAPBurstUnknown = 0x00
	GSMTAPBurstFCCH    = 0x01
	GSMTAPBurstSCH     = 0x03
	GSMTAPBurstNormal  = 0x06
	GSMTAPBurstDummy   = 0x07
	// Channel sub-types for GSMTAP_TYPE_UM (gsmtap.h).
	GSMTAPChannelBCCH  = 0x01
	GSMTAPChannelCCCH  = 0x02
	GSMTAPChannelSDCCH = 0x06 // any LAPDm DCCH; tells Wireshark to parse the L2 header
	GSMTAPChannelTCHF  = 0x09 // FACCH/F (signalling stolen from a full-rate traffic channel)
	GSMTAPChannelPDCH  = 0x0d // GPRS packet data (RLC/MAC); same CS-1 coding as SDCCH
	GSMTAPUDPPort      = 4729
)

// isLAPDm reports whether a 23-octet block is a plausible LAPDm frame (format B):
// a 1-octet address with EA=1, and a length octet with EL=1 and L <= 20. GPRS
// CS-1 blocks share SDCCH's channel coding but are RLC/MAC, not LAPDm, and fail
// this -- so they are not mis-fed to Wireshark's circuit DTAP dissector.
func isLAPDm(l2 []byte) bool {
	return len(l2) >= 3 && l2[0]&1 == 1 && l2[2]&1 == 1 && int(l2[2]>>2) <= 20
}

// pdName labels an L3 protocol discriminator (3GPP TS 24.007 11.2.3.1.1).
var pdName = map[byte]string{
	0x03: "CC", 0x05: "MM", 0x06: "RR", 0x08: "GMM", 0x09: "SMS", 0x0a: "SM", 0x0b: "SS",
}

// ClassifyL2 returns a GSMTAP channel type and short name for ANY FIRE-valid
// block, so every decoded block can be forwarded. primary is true for the
// broadcast/common-control RR messages (Bbis BCCH/CCCH, no LAPDm header);
// everything else is a LAPDm DCCH frame, sent as SDCCH so Wireshark parses its
// address/control/length header and the L3 message inside.
func ClassifyL2(l2 []byte) (channel int, name string, primary bool) {
	if c, n, ok := L2Channel(l2); ok {
		return c, n, true
	}
	if !isLAPDm(l2) {
		// FIRE-valid but not LAPDm: a GPRS CS-1 RLC/MAC block. Label it PDCH so
		// Wireshark runs the RLC/MAC dissector, not the circuit DTAP one.
		return GSMTAPChannelPDCH, "PDCH", false
	}
	name = "DCCH"
	if len(l2) >= 4 && l2[2]>>2 > 0 { // length indicator says an L3 payload follows
		if pn, ok := pdName[l2[3]&0x0f]; ok {
			name = pn
		}
	}
	return GSMTAPChannelSDCCH, name, false
}

// rrNames lists the RR messages broadcast on BCCH and CCCH (TS 44.018 10.4).
var rrNames = map[byte]string{
	0x19: "SI1", 0x1a: "SI2", 0x1b: "SI3", 0x1c: "SI4", 0x02: "SI2bis", 0x03: "SI2ter",
	0x07: "SI2quater", 0x04: "SI9", 0x00: "SI13", 0x18: "SI8", 0x1f: "SI7",
	0x3d: "SI16", 0x3e: "SI17",
	0x21: "Paging1", 0x22: "Paging2", 0x24: "Paging3",
	0x3f: "ImmAssign", 0x39: "ImmAssignExt", 0x3a: "ImmAssignRej",
}

// L2Channel classifies a decoded downlink block as BCCH or CCCH and names the
// message. ok is false for blocks that share the channel coding but are not
// broadcast/common control (SDCCH, SACCH); those are counted, not output.
func L2Channel(l2 []byte) (channel int, name string, ok bool) {
	if len(l2) < 3 || l2[0]&3 != 1 || l2[1]&0x0f != 0x06 {
		return 0, "", false // no B4/Bbis pseudo-length + RR header
	}
	name, ok = rrNames[l2[2]]
	if !ok {
		return 0, "", false
	}
	if l2[2] == 0x3f || l2[2] == 0x39 || l2[2] == 0x3a || (l2[2] >= 0x21 && l2[2] <= 0x24) {
		return GSMTAPChannelCCCH, name, true
	}
	return GSMTAPChannelBCCH, name, true
}

// GsmtapL2 builds a GSMTAP v2 packet carrying a decoded L2 frame (TYPE_UM) on
// the given channel. Wireshark dissects the RR/DTAP message from the payload.
func GsmtapL2(arfcn, timeslot, frameNr, channel int, l2 []byte) []byte {
	pkt := make([]byte, 16+len(l2))
	pkt[0] = GSMTAPVersion
	pkt[1] = 4
	pkt[2] = GSMTAPTypeUM
	pkt[3] = byte(timeslot)
	binary.BigEndian.PutUint16(pkt[4:], ArfcnField(arfcn))
	binary.BigEndian.PutUint32(pkt[8:], uint32(frameNr))
	pkt[12] = byte(channel)
	copy(pkt[16:], l2)
	return pkt
}

// GsmtapBurst builds a GSMTAP v2 packet carrying one burst's bits (one byte per
// bit), big-endian header per gsmtap.h.
func GsmtapBurst(arfcn, timeslot, frameNr int, subType int, bits []byte) []byte {
	pkt := make([]byte, 16+len(bits))
	pkt[0] = GSMTAPVersion
	pkt[1] = 4 // header length in 32-bit words (16 bytes)
	pkt[2] = GSMTAPTypeUMBurst
	pkt[3] = byte(timeslot)
	binary.BigEndian.PutUint16(pkt[4:], ArfcnField(arfcn))
	pkt[6] = 0 // signal dBm
	pkt[7] = 0 // SNR dB
	binary.BigEndian.PutUint32(pkt[8:], uint32(frameNr))
	pkt[12] = byte(subType)
	// pkt[13]=antenna, pkt[14]=sub-slot, pkt[15]=reserved already 0
	for i, b := range bits {
		pkt[16+i] = b & 1
	}
	return pkt
}

// GsmtapSink sends GSMTAP packets over UDP.
type GsmtapSink struct {
	conn *net.UDPConn
}

// NewGsmtapSink dials host:port (UDP) for GSMTAP output.
func NewGsmtapSink(addr string) (*GsmtapSink, error) {
	ua, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	conn, err := net.DialUDP("udp", nil, ua)
	if err != nil {
		return nil, err
	}
	return &GsmtapSink{conn: conn}, nil
}

func (s *GsmtapSink) Send(pkt []byte) error { _, err := s.conn.Write(pkt); return err }
func (s *GsmtapSink) Close() error          { return s.conn.Close() }
