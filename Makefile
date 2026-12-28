.PHONY: build test check
build:
	CGO_ENABLED=0 go build -trimpath -o bin/scriberr ./cmd/scriberr
test:
	go test -race ./...
check:
	go vet ./...
	@test -z "$$(gofmt -l cmd internal)"
