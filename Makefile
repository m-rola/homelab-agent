VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test lint cover release clean

build:            ## build for this machine
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/homelab-agent ./cmd/homelab-agent

test:             ## tests with the race detector
	go test -race -count=1 ./...

lint:             ## go vet + gofmt check
	go vet ./...
	@test -z "$$(gofmt -l .)" || (gofmt -l .; exit 1)

cover:            ## coverage summary
	go test -coverprofile=coverage.out ./... && go tool cover -func=coverage.out | tail -1

release:          ## static binaries for linux/arm64 and linux/amd64 in dist/
	@mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/homelab-agent-linux-arm64 ./cmd/homelab-agent
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/homelab-agent-linux-amd64 ./cmd/homelab-agent
	cd dist && sha256sum homelab-agent-linux-* > checksums.txt

clean:
	rm -rf bin dist coverage.out
