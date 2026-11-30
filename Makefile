.PHONY: build test vet

build:
	go build -o bin/herdr-restore .

test:
	go test ./...

vet:
	go vet ./...
