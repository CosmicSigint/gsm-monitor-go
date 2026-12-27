# gsmsniff — build targets
BIN := gsmsniff

.PHONY: all uhd rtlsdr radios test clean
all:        ## file-mode build (pure Go)
	go build -o $(BIN) .
uhd:        ## live B210 build (needs libuhd-dev)
	go build -tags uhd -o $(BIN) .
rtlsdr:     ## live RTL-SDR build (needs librtlsdr-dev)
	go build -tags rtlsdr -o $(BIN) .
radios:     ## both B210 and RTL-SDR
	go build -tags "uhd rtlsdr" -o $(BIN) .
test:
	go test ./...
clean:
	rm -f $(BIN)
