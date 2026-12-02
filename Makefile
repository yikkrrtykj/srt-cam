.PHONY: test test-scripts test-go web-build build demo clean

test: test-scripts test-go

test-scripts:
	bash -n scripts/init-node.sh

test-go:
	go vet ./...
	go test -race -count=1 ./...

web-build:
	cd web && npm install && npm run build

build: web-build
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/srt-camd ./cmd/srt-camd
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/srt-relayd ./cmd/srt-relayd
	@echo "PASS: built Go binaries -> bin/srt-camd, bin/srt-relayd"

demo: build
	./bin/srt-camd --demo --events deploy/event-sheet.example.json --listen 127.0.0.1:8080

clean:
	rm -rf bin
