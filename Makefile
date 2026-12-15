.PHONY: sync sync-latest build build-all test test-race vet examples

TEST_PKGS := . ./tsgen/... ./inspect/... ./internal/...
VET_PKGS  := . ./tsgen/... ./inspect/... ./internal/... ./examples/...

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
	go test $(TEST_PKGS)

test-race:
	go test -race $(TEST_PKGS)

vet:
	go vet $(VET_PKGS)

examples:
	go run ./examples/go_to_ts > /dev/null
	go run ./examples/static_analysis > /dev/null
	go run ./examples/ts_to_jsonschema > /dev/null
