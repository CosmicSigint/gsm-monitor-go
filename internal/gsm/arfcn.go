// Package gsm holds GSM air-interface constants and helpers: the symbol rate,
// the band plans, training sequences, and GSMTAP packetisation.
package gsm

import (
	"fmt"
	"math"
	"strings"
)

// SymbolRate is the GSM GMSK symbol (and bit) rate: 1625000/6 = 270833.33 sym/s.
const SymbolRate = 1625000.0 / 6.0

// Burst / framing constants (3GPP TS 45.002).
const (
	BitsPerBurst      = 148    // active bits of a normal/sync burst
	BitsPerTimeslot   = 156.25 // incl. 8.25-bit guard
	TimeslotsPerFrame = 8
	TSCOffsetInBurst  = 61 // first midamble bit inside a 148-bit normal burst
	ChannelSpacing    = 200e3
)

// Band is one GSM frequency band (3GPP TS 45.005). ARFCN numbers repeat between
// bands -- 512 is both DCS 1800 and PCS 1900 -- so the receiver works in one
// band at a time, chosen with SetBand.
type Band struct {
	Name      string
	ranges    [][2]int            // inclusive ARFCN ranges that exist in this band
	dl        func(n int) float64 // downlink Hz for an ARFCN in those ranges
	duplexHz  float64             // uplink = downlink - duplexHz
	pcs       bool                // set the GSMTAP PCS flag (needed to disambiguate 1900)
	defCenter float64             // default -center for the band (Hz)
}

func lin(base float64, anchor int) func(int) float64 {
	return func(n int) float64 { return base + ChannelSpacing*float64(n-anchor) }
}

// bands are keyed by their canonical name. GSM900 is the E-GSM superset: it
// covers P-GSM (1..124) identically and adds 0 and 975..1023.
var bands = map[string]*Band{
	"GSM450": {Name: "GSM450", ranges: [][2]int{{259, 293}}, dl: lin(460.6e6, 259), duplexHz: 10e6, defCenter: 464.0e6},
	"GSM480": {Name: "GSM480", ranges: [][2]int{{306, 340}}, dl: lin(489.0e6, 306), duplexHz: 10e6, defCenter: 492.4e6},
	"GSM850": {Name: "GSM850", ranges: [][2]int{{128, 251}}, dl: lin(869.2e6, 128), duplexHz: 45e6, defCenter: 881.5e6},
	"GSM900": {Name: "GSM900", ranges: [][2]int{{0, 124}, {975, 1023}}, duplexHz: 45e6, defCenter: 947.4e6,
		dl: func(n int) float64 {
			if n >= 975 { // E-GSM/R-GSM wrap: these sit just below 935 MHz
				n -= 1024
			}
			return 935e6 + ChannelSpacing*float64(n)
		}},
	"DCS1800": {Name: "DCS1800", ranges: [][2]int{{512, 885}}, dl: lin(1805.2e6, 512), duplexHz: 95e6, defCenter: 1842.5e6},
	"PCS1900": {Name: "PCS1900", ranges: [][2]int{{512, 810}}, dl: lin(1930.2e6, 512), duplexHz: 80e6, pcs: true, defCenter: 1960.0e6},
}

// aliases maps friendly spellings to canonical band names.
var aliases = map[string]string{
	"450": "GSM450", "480": "GSM480", "850": "GSM850",
	"900": "GSM900", "pgsm": "GSM900", "egsm": "GSM900", "rgsm": "GSM900", "gsm900e": "GSM900",
	"1800": "DCS1800", "dcs": "DCS1800", "gsm1800": "DCS1800",
	"1900": "PCS1900", "pcs": "PCS1900", "gsm1900": "PCS1900",
}

var band = bands["GSM900"] // current band; default keeps the old 1..124 behaviour

// SetBand selects the active band by name or alias (case-insensitive).
func SetBand(name string) error {
	key := strings.ToUpper(strings.TrimSpace(name))
	if b, ok := bands[key]; ok {
		band = b
		return nil
	}
	if canon, ok := aliases[strings.ToLower(strings.TrimSpace(name))]; ok {
		band = bands[canon]
		return nil
	}
	names := make([]string, 0, len(bands))
	for n := range bands {
		names = append(names, n)
	}
	return fmt.Errorf("unknown band %q; pick one of %s", name, strings.Join(names, " "))
}

// BandName returns the active band's name.
func BandName() string { return band.Name }

var uplink bool // receive the uplink (MS->BTS) half of the active band

// SetUplink selects the uplink direction (downlink is the default).
func SetUplink(b bool) { uplink = b }

// Uplink reports whether the uplink direction is active.
func Uplink() bool { return uplink }

// ChannelHz returns an ARFCN's centre frequency in the active direction.
func ChannelHz(arfcn int) (float64, error) {
	if uplink {
		return UplinkHz(arfcn)
	}
	return DownlinkHz(arfcn)
}

// DefaultCenterHz is a sensible -center for the active band/direction when the
// user gives none (a file must still be read at the rate/centre it was taped).
func DefaultCenterHz() float64 {
	if uplink {
		return band.defCenter - band.duplexHz
	}
	return band.defCenter
}

// ValidARFCN reports whether n exists in the active band.
func ValidARFCN(n int) bool {
	for _, r := range band.ranges {
		if n >= r[0] && n <= r[1] {
			return true
		}
	}
	return false
}

// DownlinkHz returns the downlink centre frequency of an ARFCN in the active band.
func DownlinkHz(arfcn int) (float64, error) {
	if !ValidARFCN(arfcn) {
		return 0, fmt.Errorf("ARFCN %d is not in band %s (valid: %s)", arfcn, band.Name, arfcnRanges())
	}
	return band.dl(arfcn), nil
}

// UplinkHz returns the uplink (MS->BTS) frequency of an ARFCN in the active band.
func UplinkHz(arfcn int) (float64, error) {
	f, err := DownlinkHz(arfcn)
	return f - band.duplexHz, err
}

// ArfcnField packs an ARFCN into the 14-bit GSMTAP field, setting the PCS flag
// when the active band is PCS 1900 (how Wireshark tells 1800 from 1900).
func ArfcnField(arfcn int) uint16 {
	v := uint16(arfcn & 0x3FFF)
	if band.pcs {
		v |= 0x8000 // GSMTAP_ARFCN_F_PCS
	}
	if uplink {
		v |= 0x4000 // GSMTAP_ARFCN_F_UPLINK
	}
	return v
}

func arfcnRanges() string {
	var p []string
	for _, r := range band.ranges {
		p = append(p, fmt.Sprintf("%d-%d", r[0], r[1]))
	}
	return strings.Join(p, ",")
}

// NearestARFCN returns the active-band/direction ARFCN whose carrier is closest
// to hz, failing if hz is more than 20 kHz off the 200 kHz raster.
func NearestARFCN(hz float64) (int, error) {
	best, bd := -1, math.Inf(1)
	for _, r := range band.ranges {
		for n := r[0]; n <= r[1]; n++ {
			f, _ := ChannelHz(n)
			if d := math.Abs(f - hz); d < bd {
				best, bd = n, d
			}
		}
	}
	if best < 0 {
		return 0, fmt.Errorf("band %s has no ARFCNs", band.Name)
	}
	if bd > 20e3 {
		f, _ := ChannelHz(best)
		return 0, fmt.Errorf("%.3f MHz is not a GSM %s carrier; nearest is ARFCN %d at %.1f MHz",
			hz/1e6, band.Name, best, f/1e6)
	}
	return best, nil
}

// CoverARFCNs returns the centre frequency and sample rate a live receiver
// needs to span every ARFCN in the set at once, with a 200 kHz guard on each
// edge. Spans are measured in frequency (ARFCN order is not frequency order in
// E-GSM). For -uhd; a file plays at the rate it was recorded.
func CoverARFCNs(arfcns []int) (center, rate float64, ok bool) {
	flo, fhi := math.Inf(1), math.Inf(-1)
	for _, a := range arfcns {
		f, err := ChannelHz(a)
		if err != nil {
			continue
		}
		flo, fhi = math.Min(flo, f), math.Max(fhi, f)
	}
	if math.IsInf(flo, 1) {
		return 0, 0, false
	}
	center = (flo + fhi) / 2
	span := fhi - flo + 400e3
	rate = math.Ceil(span/5e5) * 5e5 // next 0.5 MS/s
	if lo := 8 * SymbolRate; rate < lo {
		rate = lo
	}
	return center, rate, true
}

// ChannelRate returns the per-channel baseband rate for a given oversampling
// ratio (OSR), i.e. OSR * SymbolRate. OSR=4 -> 1083333.33 Hz.
func ChannelRate(osr int) float64 { return float64(osr) * SymbolRate }

// ParseARFCNs expands a spec like "all", "1,62,95" or "1-20,50-60". "all" is
// every ARFCN in the active band.
func ParseARFCNs(spec string) ([]int, error) {
	if spec == "all" {
		var out []int
		for _, r := range band.ranges {
			for a := r[0]; a <= r[1]; a++ {
				out = append(out, a)
			}
		}
		return out, nil
	}
	var out []int
	var a, b int
	for _, part := range splitComma(spec) {
		if n, _ := fmt.Sscanf(part, "%d-%d", &a, &b); n == 2 {
			for x := a; x <= b; x++ {
				out = append(out, x)
			}
			continue
		}
		if n, _ := fmt.Sscanf(part, "%d", &a); n == 1 {
			out = append(out, a)
			continue
		}
		return nil, fmt.Errorf("bad ARFCN spec %q", part)
	}
	return out, nil
}

func splitComma(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ',' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
		} else {
			cur += string(r)
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
