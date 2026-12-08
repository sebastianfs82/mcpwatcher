.PHONY: build test lint vet tidy clean

build:
	go build -o mcpwatcher ./cmd/mcpwatcher

test:
	go test ./...

test-verbose:
	go test -v ./...

test-cover:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

vet:
	go vet ./...

lint: vet
	golangci-lint run

tidy:
	go mod tidy

clean:
	rm -f mcpwatcher coverage.out
