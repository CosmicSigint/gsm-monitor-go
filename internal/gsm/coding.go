package gsm

import "math"

// GSM 05.03 channel coding for the BCCH/CCCH/SDCCH "xCCH" blocks: FIRE CRC-40,
// a K=5 rate-1/2 convolutional code (+ Viterbi decoder), and the TS 05.03
// 4.1.4 block interleaver over 4 bursts. Constants match libosmocore. Decode is
// what the sniffer needs; the encoders are kept for round-trip tests.

const (
	fireGen  = 0x10004820009 // x^40 + x^26+x^23+x^17+x^3+1 (incl. x^40 term)
	fireMask = 0xFFFFFFFFFF  // all-ones target remainder (parity is inverted)
)

func polyRem(bits []byte, gen uint64, deg uint) uint64 {
	var reg uint64
	for _, b := range bits {
		reg = (reg << 1) | uint64(b&1)
		if (reg>>deg)&1 == 1 {
			reg ^= gen
		}
	}
	return reg & ((1 << deg) - 1)
}

// FireCheck reports whether a 224-bit codeword (184 info + 40 parity) satisfies
// the GSM FIRE code (remainder == all-ones).
func FireCheck(cw []byte) bool { return polyRem(cw, fireGen, 40) == fireMask }

// FireParity returns the 40 parity bits for 184 info bits.
func FireParity(info []byte) []byte {
	aug := make([]byte, len(info)+40)
	copy(aug, info)
	rem := polyRem(aug, fireGen, 40) ^ fireMask
	p := make([]byte, 40)
	for i := 0; i < 40; i++ {
		p[i] = byte((rem >> uint(39-i)) & 1)
	}
	return p
}

// convOutputs gives the two coded bits and next state for input b from state.
// G0 = 1+D^3+D^4, G1 = 1+D+D^3+D^4.
func convOutputs(state, b int) (g0, g1, next int) {
	r0 := state & 1
	r2 := (state >> 2) & 1
	r3 := (state >> 3) & 1
	g0 = b ^ r2 ^ r3
	g1 = b ^ r0 ^ r2 ^ r3
	next = ((state << 1) | b) & 0xF
	return
}

// ConvEncode rate-1/2 encodes bits (output order g0,g1).
func ConvEncode(bits []byte) []byte {
	out := make([]byte, 0, len(bits)*2)
	state := 0
	for _, b := range bits {
		g0, g1, ns := convOutputs(state, int(b))
		out = append(out, byte(g0), byte(g1))
		state = ns
	}
	return out
}

// ConvDecode is a soft-decision Viterbi for the terminated code (ends in state
// 0). llr holds two values per bit, positive meaning the coded bit is 0.
func ConvDecode(llr []float32, nbits int) []byte {
	inf := math.Inf(1)
	var pm [16]float64
	for i := 1; i < 16; i++ {
		pm[i] = inf
	}
	bp := make([][16]uint8, nbits)
	for t := 0; t < nbits; t++ {
		y0, y1 := float64(llr[2*t]), float64(llr[2*t+1])
		var npm [16]float64
		for i := range npm {
			npm[i] = inf
		}
		for s := 0; s < 16; s++ {
			for b := 0; b < 2; b++ {
				g0, g1, ns := convOutputs(s, b)
				m := pm[s]
				if g0 == 1 {
					m += y0
				}
				if g1 == 1 {
					m += y1
				}
				if m < npm[ns] {
					npm[ns] = m
					bp[t][ns] = uint8(s)
				}
			}
		}
		pm = npm
	}
	bits := make([]byte, nbits)
	s := 0
	for t := nbits - 1; t >= 0; t-- {
		bits[t] = byte(s & 1)
		s = int(bp[t][s])
	}
	return bits
}

// XcchInterleave maps 456 coded bits onto 4x114 (TS 05.03 4.1.4).
func XcchInterleave(c []byte) []byte {
	iB := make([]byte, 456)
	for k := 0; k < 456; k++ {
		B := k & 3
		j := 2*((49*k)%57) + ((k & 7) >> 2)
		iB[B*114+j] = c[k]
	}
	return iB
}

// BytesToBitsLSB unpacks octets LSB-first (GSM/LAPDm transmission order).
func BytesToBitsLSB(data []byte) []byte {
	out := make([]byte, 0, len(data)*8)
	for _, b := range data {
		for i := 0; i < 8; i++ {
			out = append(out, (b>>uint(i))&1)
		}
	}
	return out
}

// BitsToBytesLSB packs bits LSB-first into octets.
func BitsToBytesLSB(bits []byte) []byte {
	out := make([]byte, len(bits)/8)
	for i := range out {
		var v byte
		for j := 0; j < 8; j++ {
			v |= (bits[i*8+j] & 1) << uint(j)
		}
		out[i] = v
	}
	return out
}

// XcchEncode turns a 23-octet L2 frame into 4 x 114 interleaved burst bits.
func XcchEncode(l2 []byte) [][]byte {
	d := BytesToBitsLSB(l2) // 184
	u := make([]byte, 0, 228)
	u = append(u, d...)
	u = append(u, FireParity(d)...) // +40
	u = append(u, 0, 0, 0, 0)       // +4 tail
	c := ConvEncode(u)              // 456
	iB := XcchInterleave(c)
	out := make([][]byte, 4)
	for b := 0; b < 4; b++ {
		out[b] = iB[b*114 : (b+1)*114]
	}
	return out
}

// XcchDecode deinterleaves 4 bursts (114 soft data bits each, positive = 0),
// Viterbi-decodes, and checks the FIRE parity. It returns the 23-octet L2 frame,
// whether it is valid, and how many of the 456 received bits the decoder had to
// flip: the channel bit errors for a valid block, and roughly 60-90 for bits
// that were never this code at all.
func XcchDecode(burst [4][]float32) (l2 []byte, ok bool, flips int) {
	c := make([]float32, 456)
	for k := range c {
		c[k] = burst[k&3][2*((49*k)%57)+((k&7)>>2)]
	}
	u := ConvDecode(c, 228)
	for k, b := range ConvEncode(u) {
		if (c[k] < 0) != (b == 1) {
			flips++
		}
	}
	if !FireCheck(u[:224]) {
		return nil, false, flips
	}
	return BitsToBytesLSB(u[:184]), true, flips
}

// HardToSoft converts bits to unit-confidence soft values.
func HardToSoft(bits []byte) []float32 {
	s := make([]float32, len(bits))
	for i, b := range bits {
		s[i] = 1 - 2*float32(b)
	}
	return s
}

// facchBJ maps coded bit k (0..455) to its (burst, position) in the diagonal
// interleaving of TCH/FS and FACCH/F over 8 bursts (3GPP TS 45.003 3.1.3/4.2.4).
func facchBJ(k int) (b, j int) {
	return k % 8, 2*((49*k)%57) + ((k % 8) / 4)
}

// FacchEncode turns a 23-octet L2 frame into 8 x 114 burst bits (FACCH/F). One
// block fills half of each of 8 bursts; the other half belongs to the adjacent
// speech/FACCH block and is left zero here (for round-trip tests).
func FacchEncode(l2 []byte) [][]byte {
	d := BytesToBitsLSB(l2) // 184
	u := make([]byte, 0, 228)
	u = append(u, d...)
	u = append(u, FireParity(d)...)
	u = append(u, 0, 0, 0, 0)
	c := ConvEncode(u) // 456
	out := make([][]byte, 8)
	for i := range out {
		out[i] = make([]byte, 114)
	}
	for k := 0; k < 456; k++ {
		b, j := facchBJ(k)
		out[b][j] = c[k]
	}
	return out
}

// FacchDecode de-interleaves 8 bursts (114 soft bits each, positive = 0),
// Viterbi-decodes and checks the FIRE parity. Only this block's 57 positions in
// each burst are read, so speech in the other half is ignored.
func FacchDecode(bursts [8][]float32) (l2 []byte, ok bool, flips int) {
	c := make([]float32, 456)
	for k := 0; k < 456; k++ {
		b, j := facchBJ(k)
		if bursts[b] == nil || j >= len(bursts[b]) {
			return nil, false, 0
		}
		c[k] = bursts[b][j]
	}
	u := ConvDecode(c, 228)
	for k, bit := range ConvEncode(u) {
		if (c[k] < 0) != (bit == 1) {
			flips++
		}
	}
	if !FireCheck(u[:224]) {
		return nil, false, flips
	}
	return BitsToBytesLSB(u[:184]), true, flips
}
