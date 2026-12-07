VERSION ?= $(shell cat VERSION 2>/dev/null || echo 1.0.0)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -s -w -X github.com/esas/supports-go/internal/version.Version=$(VERSION) \
  -X github.com/esas/supports-go/internal/version.Commit=$(COMMIT) \
  -X github.com/esas/supports-go/internal/version.Date=$(shell date -u +%Y-%m-%dT%H:%M:%SZ)

.PHONY: build build-face build-production manifest test vet run-face run-speech run-ocr
build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/fsa ./cmd/fsa
build-face:
	./scripts/build_production.sh face bin/fsa-face
build-production:
	./scripts/build_production.sh $(ROLE) $(OUT)
manifest: build
	bin/fsa --build-manifest
test:
	go test -race ./...
vet:
	go vet ./...
run-face:   ; FSA_DEBUG=true go run ./cmd/fsa --role face
run-speech: ; FSA_DEBUG=true go run ./cmd/fsa --role speech
run-ocr:    ; FSA_DEBUG=true go run ./cmd/fsa --role ocr
