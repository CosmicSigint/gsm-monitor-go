# gsmsniff: multi-ARFCN GSM900 downlink receiver (Go, no GNU Radio)

Reads wideband IQ from a file or live from a USRP B210 (stock FPGA image, via
libuhd), splits it into 200 kHz ARFCNs, demodulates normal bursts and decodes
BCCH/CCCH into L2 frames for Wireshark (GSMTAP) and/or JSON.

## Build

```bash
go build -o gsmsniff .                  # capture files only
go build -tags uhd -o gsmsniff .        # + live USRP B210 (needs libuhd-dev)
go build -tags rtlsdr -o gsmsniff .     # + live RTL-SDR (needs librtlsdr-dev)
go build -tags "uhd rtlsdr" -o gsmsniff . # both radios
go test ./...
```

## Run

```bash
# 1. Find the BCCH carriers. L2 frames exist ONLY on these.
./gsmsniff -file cap.cfile -rate 26e6 -center 947.4e6 -scan

# 2. Decode them
./gsmsniff -file cap.cfile -rate 26e6 -center 947.4e6 -arfcns 100,112 -gsmtap 127.0.0.1:4729

# Or let it pick the BCCH carriers itself
./gsmsniff -file cap.cfile -rate 26e6 -center 947.4e6 -bcch-only -json frames.jsonl

# Live
./gsmsniff -uhd -rate 26e6 -center 947.4e6 -gain 45 -arfcns 100,112 -gsmtap 127.0.0.1:4729

Usage of ./gsmsniff:
  -all-channels
    	forward every decoded block (SDCCH/SACCH too), not just BCCH/CCCH
  -antenna string
    	RX antenna (UHD only) (default "RX2")
  -arfcn int
    	decode this single ARFCN; live, also tunes the radio to it
  -arfcns string
    	ARFCNs: 'all', '1,62,95' or '1-20,50-60' (default "all")
  -args string
    	UHD device args (default "type=b200")
  -band string
    	GSM band: GSM900 (default), GSM850, DCS1800, PCS1900, GSM450, GSM480 (default "GSM900")
  -bcch-only
    	only decode ARFCNs where FCCH shows a BCCH carrier (much faster)
  -block int
    	samples per read block (default 524288)
  -buffer float
    	live: seconds of signal to queue (default 1)
  -bursts
    	also emit every raw burst (GSMTAP UM_BURST)
  -center float
    	centre frequency, Hz or MHz (file: what it was recorded at)
  -debug string
    	per-stage report for these ARFCNs ('all', '100', '100-110')
  -debug-blocks int
    	with -debug: block attempts to print per ARFCN (default 12)
  -file string
    	input capture file
  -format string
    	capture file format: fc32 (.cfile) or sc16 (UHD 'short') (default "fc32")
  -freq float
    	same as -arfcn, chosen by carrier frequency (Hz or MHz)
  -gain float
    	RX gain (dB, UHD only) (default 40)
  -gsmtap string
    	send to host:port (e.g. 127.0.0.1:4729)
  -ids string
    	identities to print: imsi,tmsi,imei,all (comma-list ok)
  -imsi
    	print subscriber identities (alias for -ids both)
  -json string
    	write decoded frames as JSON lines ('-' = stdout)
  -quiet
    	suppress the periodic burst/frame progress line (keeps the final summary)
  -rate float
    	sample rate (Hz) (default 2.6e+07)
  -scan
    	list per-ARFCN power and GSM control carriers, then exit
  -scan-secs float
    	seconds of capture to use for -scan (default 0.5)
  -tch
    	forward traffic-channel bursts (TCH, encrypted or not) as GSMTAP UM_BURST
  -threshold float
    	midamble correlation threshold (0..1) (default 0.75)
  -uhd
    	capture live from the B210 (needs -tags uhd build)
  -uplink
    	sniff the uplink (MS->BTS) half of the band instead of the downlink
  -verify float
    	midamble bit match to accept a burst (0..1) (default 0.8)
  -workers int
    	parallel channel workers (default 24)

```

### One channel

```bash
./gsmsniff -uhd -arfcn 100 -gain 45 -gsmtap 127.0.0.1:4729   # by ARFCN
./gsmsniff -uhd -freq 955.0 -gain 45                         # by carrier frequency
```

Live, this tunes the radio by itself: 2.167 MS/s, 500 kHz above the carrier so
the B210's DC spur stays outside the channel. `-rate` and `-center` override it.
With `-file`, `-arfcn`/`-freq` only select the channel; `-center` and `-rate`
must still say how the file was recorded.

### A range of ARFCNs

Give a range or list and, live, the radio centres and widens itself to cover it
(file mode keeps the recorded `-center`/`-rate`):

```bash
./gsmsniff -uhd -arfcns 40-60 -scan          # tunes to 945.0 MHz at 4.5 MS/s
./gsmsniff -uhd -arfcns 1,62,124 -bcch-only  # covers the whole span
```

`-center`/`-rate` given by hand override this. To pick a band directly, give the
centre and the width: `-uhd -center 955 -rate 5e6`.

`-center` and `-freq` take MHz or Hz (`955.0` or `955e6`).

In Wireshark capture on loopback and filter `gsmtap`.

A one-line burst/frame count is printed to stderr every 2 s; `-quiet` suppresses
it (the startup line and final summary still print).

### RTL-SDR

With a `-tags rtlsdr` build, `-rtlsdr` captures from an RTL-SDR dongle:

```bash
./gsmsniff -rtlsdr -arfcn 56 -ppm 40 -gsmtap 127.0.0.1:4729
```

An RTL-SDR is receive-only and tops out near 2.4 MS/s, so it fits **one ARFCN**
(the single-channel mode runs at 2.167 MS/s) or a narrow range — not the whole
band; a wider `-rate` prints a warning and will drop samples. `-rtl-dev` picks
the device index, `-gain` sets the tuner gain in dB (negative = automatic). Set
`-ppm`: these dongles drift tens of ppm, which at 900 MHz is tens of kHz —
beyond the per-burst correction — so without it detection fails (find your
dongle's value once with `rtl_test -p` or Kalibrate). Common R820T dongles tune
~24–1766 MHz, which covers GSM850/900 and DCS1800 but **not PCS1900** (1930 MHz).

### IMSIs and TMSIs

`-ids` prints subscriber identities, once each, as they are seen. It takes a
comma-separated set of kinds: `imsi`, `tmsi`, `imei` (covers IMEI and IMEISV),
or `all` -- e.g. `-ids imsi`, `-ids imei`, `-ids imsi,imei`, `-ids all`. `-imsi`
is shorthand for `-ids all`. It reads paging requests on
CCCH, and the Mobile Identity in LAPDm MM/RR messages on SDCCH -- including the
uplink ones that carry the IMSI in the clear: Location Updating Request, CM
Service/Re-establishment Request, Identity Response, IMSI Detach and Paging
Response, plus downlink TMSI Reallocation Command and Location Updating Accept:

```
./gsmsniff -uhd -arfcn 100 -imsi
IMSI   001010000001234   ARFCN 100  fn 6        Paging1
TMSI   0x1a2b3c4d        ARFCN 100  fn 41       Paging1
```

Most networks page by TMSI and only occasionally by IMSI. Identities also go
into the JSON (`"identities":["IMSI 001010..."]`). They go to stdout, or to
stderr when `-json -` already uses stdout. `-imsi` works regardless of
`-all-channels`: identities are harvested from every decoded block even when the
SDCCH blocks themselves are not forwarded to GSMTAP. On the downlink most identities are TMSIs; for IMSIs
in the clear, sniff the uplink (`-uplink`), where the phone sends them in
Location Updating / CM Service / Identity Response messages.

Files made by UHD's `rx_samples_to_file` are sc16 by default: add `-format sc16`.
Any sample rate works, but `-rate` must be the real one.

### Uplink

`-uplink` receives the uplink (MS->BTS) half of the band -- the ARFCN's
frequency minus the band's duplex spacing (45 MHz for GSM900/850, 95 for
DCS1800, 80 for PCS1900, 10 for GSM450/480) -- instead of the downlink:

```bash
./gsmsniff -uhd -arfcn 56 -uplink -ids both     # listen to ARFCN 56's uplink
```

The uplink is where the phone sends **Location Updating Request**, **CM Service
Request** and **Identity Response** -- the messages that carry the **IMSI in the
clear** -- so `-uplink` with `-ids`/`-imsi` is the best source of identities.
Dedicated uplink channels (SDCCH/SACCH/TCH) use the same bursts and coding as
the downlink, so detection, decoding, FACCH and identities all work unchanged;
GSMTAP frames are tagged with the uplink flag so Wireshark shows the direction.
RACH (random-access) bursts use a different, shorter burst format and are not
detected. One run is one direction; capture both by running two instances (two
SDRs, or the B210's two RX channels) or two files.

FCCH is a downlink-only channel (TS 45.002), so it is not searched on the
uplink: there is no `[BCCH carrier]` tag and no absolute timeslot there, and the
debug report shows `FCCH n/a`. The frequency offset is tracked from the burst
midambles instead. Because the uplink gives no absolute timeslot and no SDCCH
sub-channel number, Wireshark may mis-reassemble a *segmented* DTAP message
(one split across several LAPDm frames on a busy SDCCH/8); single-frame messages
and the decoded bytes themselves are unaffected (every block passed FIRE).

### Bands

`-band` selects the frequency band; ARFCN numbers repeat between bands, so this
is what makes an ARFCN unambiguous (512 is DCS 1800 *and* PCS 1900).

```
GSM900   (default; E-GSM, ARFCN 0-124 and 975-1023)   GSM850   (128-251)
DCS1800  (512-885)         PCS1900  (512-810)          GSM450   (259-293)
GSM480   (306-340)
```

```bash
./gsmsniff -uhd -band DCS1800 -arfcn 512          # 1805.2 MHz
./gsmsniff -uhd -band PCS1900 -arfcn 512 -scan     # 1930.2 MHz, PCS-flagged in GSMTAP
./gsmsniff -uhd -band GSM850  -arfcns 128-251 -bcch-only
```

Everything else (`-arfcn`, `-freq`, `-arfcns`, `-scan`, auto rate/centre) works
the same in every band. PCS 1900 frames carry the GSMTAP PCS flag so Wireshark
labels them correctly.

## Debug mode

```bash
./gsmsniff ... -debug 100          # or 100,112 / 100-123 / all
./gsmsniff ... -debug 100 2> report.txt
```

Prints a report at the end (or on Ctrl-C; live, also every 15 s). It follows the
signal stage by stage and ends with `==>` naming the first stage that fails:

| Stage | Shows | Healthy |
|---|---|---|
| INPUT / SPEED | level, clipping, zeros, NaN; real-time factor; lost samples | no losses |
| 1 power | channel level | well above the other channels |
| 2 FCCH | tones only a BCCH carrier sends; carrier offset | nearly all on schedule |
| 3 detect | midamble correlation, including near misses | peaks at 0.90 and up |
| 4 verify | accepted bursts, TSC, offset, SNR | one TSC, narrow offset range |
| 5 chain | 4 bursts exactly 5000 samples apart; how far off if not | many complete |
| 6 FIRE | valid blocks; corrected bit errors | some valid |
| 7 L2 | message types | SI1-4, paging |

Then one line per block attempt (`-debug-blocks N`): `grid` is each burst's
distance in samples from where it should be.

| Verdict | Meaning |
|---|---|
| NOT A BCCH CARRIER | Clean GSM, but a traffic carrier. It has no BCCH/CCCH to decode |
| SAMPLES ARE BEING LOST | Computer too slow for live. Fewer ARFCNs, lower rate, or record first |
| TIMING SLIPS | The recording itself has holes |
| WRONG SAMPLE RATE | Prints the rate the signal was really recorded at |
| NO GSM SEEN | Nothing there, too weak, or a UMTS/LTE carrier |
| GATES TOO LOW | You lowered -threshold/-verify; noise is being accepted as bursts |
| SIGNAL TOO WEAK | Bursts sit at the noise floor; a distant cell or a strong neighbour's skirt |
| NOISE | Gates set too low |
| BCCH CARRIER, TOO MANY BIT ERRORS | Improve the signal |

## CPU load

About 0.4 CPU core per ARFCN live, and 0.3 for ARFCNs skipped by `-bcch-only`
(measured on a 2-core cloud machine). When decoding falls behind, the tool drops
long stretches rather than many small ones, so whole blocks still decode, and it
reports `LOST n%`. For the full band, record to a file first.

## How it works

```
IQ -> per-ARFCN down-converter + sharp channel filter + resampler to 4 samples/symbol
   -> FCCH search (BCCH carrier? carrier offset, timeslot 0)
   -> midamble correlation against the 8 TSCs, sub-sample timing
   -> 5-tap channel estimate -> 16-state equaliser with soft output
   -> 4 bursts on the 5000-sample frame grid
   -> deinterleave -> soft Viterbi -> FIRE check -> L2
```

## Output

`GSMTAP_TYPE_UM` frames, channel BCCH or CCCH (or SDCCH with `-all-channels`).
`-bursts` adds every raw 148-bit burst as `GSMTAP_TYPE_UM_BURST`. JSON lines
carry `arfcn`, `timeslot`, `channel`, `message`, `bit_errors` and `l2`.
`timeslot` is real when `timeslot_known` is true. `frame_rel` counts from the
start of the capture; SCH is not decoded, so it is not the network's frame
number.

By default only broadcast/common-control messages are forwarded; `-all-channels`
adds the other decoded signalling (SDCCH/SACCH, FACCH, and GPRS PDCH).

GPRS packet carriers use **CS-1** blocks, which share SDCCH's conv+FIRE coding
and so pass the same check, but are RLC/MAC (LLC -> GMM/SM), not LAPDm. Such
blocks are detected (their L2 header is not a valid LAPDm address/length) and
labelled **PDCH** with GSMTAP channel 0x0d, so Wireshark runs the RLC/MAC
dissector rather than mangling them as circuit DTAP ("length of contained item
exceeds ...").

### Traffic channels (`-tch`)

`-tch` forwards traffic-channel bursts as raw bursts (`GSMTAP_TYPE_UM_BURST`,
tagged with timeslot and frame). These are the normal bursts that never form a
valid control block -- TCH (speech or data) and other dedicated traffic --
forwarded whether or not the call is ciphered. gsmsniff does **not** run the
speech codec or decrypt: it hands the bursts, as received, to a downstream tool
(gr-gsm, a GSM-FR decoder, or an A5 decryptor with the key). For a ciphered call
the forwarded bits are ciphertext; for an unciphered one they are the plaintext
bursts a decoder turns into audio. Needs `-gsmtap`. Nothing is decrypted here.

**FACCH/F is decoded.** The in-call signalling stolen from a full-rate traffic
channel (FACCH -- 8-burst diagonal interleaving, detected by the stealing flags)
uses the same conv+FIRE coding as the control channels, so gsmsniff decodes it
to L2 whenever the call is unciphered, no flag needed. FACCH frames are
forwarded to GSMTAP (channel TCH/F) with `-all-channels`, and `-ids`/`-imsi`
read identities from them regardless. Speech itself is not decoded (that needs
the vocoder) and still goes out as raw bursts under `-tch`. SACCH and ciphered
FACCH are not decoded.

## Validation

`go test ./...` runs a simulated cell through the whole receiver: random
alignment, 6 kHz offset, 9 dB SNR, 2 / 4.33 / 5 MS/s, only 4 of 8 timeslots on,
unreported sample loss, traffic-only carrier, noise. `GSM_SWEEP=1 go test -v -run
Sweep .` prints decode rate against SNR, with and without urban echoes. The live
UHD path compiles but has not been run against real hardware here.

## Legal

Receiving GSM is regulated in most countries. Use it on your own test network or
with the operator's consent.
