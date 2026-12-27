package main

import (
	"fmt"
	"os"
	"slices"

	"gsmsniff/internal/dsp"
	"gsmsniff/internal/gsm"
)

// scan lists channel power and looks for FCCH, which only BCCH carriers send.
func (p *pipeline) scan(budget int64, blockSz int) {
	buf := make([]complex64, blockSz)
	for _, cs := range p.chans {
		cs.dbg = &chanDebug{}
	}
	for p.total < budget {
		n, err := p.src.Read(buf)
		if l := p.src.Lost(); l > 0 && n > 0 {
			p.lose(l)
		}
		if n > 0 {
			p.input.add(buf[:n])
			p.each(func(cs *chanState) {
				y := cs.ch.Process(buf[:n])
				if !gsm.Uplink() { // no FCCH on the uplink
					cs.fcch.Process(y)
				}
				cs.dbg.addPower(y)
			})
			p.total += int64(n)
		}
		if err != nil {
			break
		}
	}
	w := os.Stderr
	fmt.Fprintf(w, "scan of %.2f s%s\n", float64(p.total)/p.fs, p.lossNote())
	if s, _ := p.input.problem(); s != "" {
		fmt.Fprintln(w, "INPUT:", s)
	}
	pw := func(cs *chanState) float64 { return db(cs.dbg.pw / float64(max(1, cs.dbg.n))) }
	slices.SortFunc(p.chans, func(a, b *chanState) int {
		if pw(a) > pw(b) {
			return -1
		}
		return 1
	})
	fmt.Fprintf(w, "%-6s %-9s %8s %6s %10s\n", "ARFCN", "MHz", "dBFS", "FCCH", "offset Hz")
	var c0 []int
	for _, cs := range p.chans {
		h := cs.fcch.Hits
		off, tag := "", ""
		if dsp.IsBCCH(h) {
			var fo []float64
			for _, x := range h {
				fo = append(fo, x.OffHz)
			}
			off, tag = fmt.Sprintf("%+.0f", quantile(fo, .5)), "<- BCCH carrier"
			c0 = append(c0, cs.arfcn)
		}
		fmt.Fprintf(w, "%-6d %-9.1f %8.1f %6d %10s  %s\n", cs.arfcn, cs.freq/1e6, pw(cs), len(h), off, tag)
	}
	if len(c0) == 0 {
		fmt.Fprintln(w, "\nNo BCCH carrier found (no FCCH bursts on schedule). L2 frames only exist on BCCH carriers.")
		return
	}
	slices.Sort(c0)
	fmt.Fprintf(w, "\nBCCH carriers: use -arfcns %s\n", joinInts(c0))
}

func joinInts(x []int) string {
	s := ""
	for i, v := range x {
		if i > 0 {
			s += ","
		}
		s += fmt.Sprint(v)
	}
	return s
}
