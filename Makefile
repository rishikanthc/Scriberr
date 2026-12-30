.PHONY: build test check test-recovery
build:
	CGO_ENABLED=0 go build -trimpath -o bin/scriberr ./cmd/scriberr
test:
	go test -race ./...
check:
	go vet ./...
	@test -z "$$(gofmt -l cmd internal)"

# Local deterministic faults only; does not contact a shared ASR server.
test-recovery: build
	python3 scripts/validate-failures.py
