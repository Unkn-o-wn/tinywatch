VERSION ?= $(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
BIN     := bin/hc

.PHONY: all build test test-race test-icmp lint docker demo demo-check demo-down

all: lint test build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/hc

test:
	go test ./...

test-race:
	CGO_ENABLED=1 go test -race ./...

# Real ICMP ping to 127.0.0.1; on Linux needs net.ipv4.ping_group_range or CAP_NET_RAW.
test-icmp:
	go test -tags icmp -v ./internal/check/

lint:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	go vet ./...
	@! grep -rnE 'TODO|FIXME|XXX' --include='*.go' .

docker:
	docker build --build-arg VERSION=$(VERSION) -t health_check:local .

demo:
	docker compose up -d --build

demo-check:
	./scripts/demo-check.sh

demo-down:
	docker compose down -v
