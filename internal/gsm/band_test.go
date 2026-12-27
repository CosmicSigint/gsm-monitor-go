package gsm

import (
	"math"
	"testing"
)

func mhz(t *testing.T, arfcn int, want float64) {
	t.Helper()
	f, err := DownlinkHz(arfcn)
	if err != nil || math.Abs(f-want*1e6) > 1 {
		t.Errorf("%s ARFCN %d: got %.4f MHz (%v), want %.4f", BandName(), arfcn, f/1e6, err, want)
	}
}

func TestBandPlans(t *testing.T) {
	t.Cleanup(func() { SetBand("GSM900") })

	SetBand("GSM900")
	mhz(t, 1, 935.2)
	mhz(t, 124, 959.8)
	mhz(t, 0, 935.0)
	mhz(t, 975, 925.2) // E-GSM wraps below 935
	mhz(t, 1023, 934.8)

	SetBand("GSM850")
	mhz(t, 128, 869.2)
	mhz(t, 251, 893.8)
	if _, err := DownlinkHz(1); err == nil {
		t.Error("ARFCN 1 should be invalid in GSM850")
	}

	// ARFCN 512 means different frequencies in the two 1800/1900 bands.
	SetBand("DCS1800")
	mhz(t, 512, 1805.2)
	mhz(t, 885, 1879.8)
	SetBand("PCS1900")
	mhz(t, 512, 1930.2)
	if !band.pcs || ArfcnField(512)&0x8000 == 0 {
		t.Error("PCS1900 must set the GSMTAP PCS flag")
	}
	if ArfcnField(512) == 0x8000|512 && func() bool { SetBand("DCS1800"); return ArfcnField(512)&0x8000 != 0 }() {
		t.Error("DCS1800 must not set the PCS flag")
	}

	SetBand("1900") // alias
	if BandName() != "PCS1900" {
		t.Errorf("alias 1900 -> %s", BandName())
	}
	if err := SetBand("GSM700"); err == nil {
		t.Error("unknown band should error")
	}
}

func TestNearestARFCNPerBand(t *testing.T) {
	t.Cleanup(func() { SetBand("GSM900") })
	SetBand("DCS1800")
	if n, err := NearestARFCN(1805.2e6); err != nil || n != 512 {
		t.Fatalf("DCS1800 1805.2 MHz -> %d (%v)", n, err)
	}
	if _, err := NearestARFCN(1805.25e6); err == nil {
		t.Error("off-raster frequency should fail")
	}
}

func TestUplink(t *testing.T) {
	t.Cleanup(func() { SetBand("GSM900"); SetUplink(false) })
	SetBand("GSM900")
	SetUplink(true)
	// GSM900 duplex is 45 MHz: ARFCN 1 downlink 935.2 -> uplink 890.2.
	if f, _ := ChannelHz(1); math.Abs(f-890.2e6) > 1 {
		t.Errorf("GSM900 uplink ARFCN 1 = %.3f MHz, want 890.2", f/1e6)
	}
	if ArfcnField(1)&0x4000 == 0 {
		t.Error("uplink must set the GSMTAP uplink flag")
	}
	// -freq on the uplink maps against uplink frequencies.
	if n, err := NearestARFCN(890.2e6); err != nil || n != 1 {
		t.Errorf("uplink NearestARFCN(890.2) = %d (%v), want 1", n, err)
	}
	SetUplink(false)
	if ArfcnField(1)&0x4000 != 0 {
		t.Error("downlink must not set the uplink flag")
	}
	SetBand("DCS1800")
	SetUplink(true) // DCS duplex 95 MHz: 512 downlink 1805.2 -> uplink 1710.2
	if f, _ := ChannelHz(512); math.Abs(f-1710.2e6) > 1 {
		t.Errorf("DCS1800 uplink ARFCN 512 = %.3f MHz, want 1710.2", f/1e6)
	}
}
