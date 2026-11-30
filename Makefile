.PHONY: sync sync-latest build build-all test test-race vet

sync:
	go run ./internal/cmd/sync

sync-latest:
	go run ./internal/cmd/sync --ref=main --update-manifest

build:
	go build ./...

build-all:
	GOOS=darwin GOARCH=arm64 go build ./...
	GOOS=linux GOARCH=amd64 go build ./...
	GOOS=windows GOARCH=amd64 go build ./...

test:
	go test ./...

test-race:
	go test -race ./...

vet:
	go vet ./...
