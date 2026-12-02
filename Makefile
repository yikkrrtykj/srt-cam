.PHONY: test test-scripts test-go test-rust web-build build build-engine demo clean

test: test-scripts test-go test-rust

test-scripts:
	bash -n scripts/init-node.sh

test-go:
	go vet ./...
	go test -race -count=1 ./...

test-rust:
	cd engine && cargo test --workspace

build-engine:
	cd engine && cargo build --release --bin srt-engine
	mkdir -p bin
	cp engine/target/release/srt-engine bin/srt-engine
	@echo "PASS: built Rust media engine -> bin/srt-engine"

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
	rm -rf bin engine/target
