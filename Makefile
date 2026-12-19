.PHONY: build test check fmt release benchmark stress agent-test

build:
	go build -trimpath -o bin/crease ./cmd/crease

test:
	go test -race -timeout 120s ./...

check:
	go vet ./...
	test -z "$$(gofmt -l cmd internal scripts/benchserver)"
	go test -race -timeout 120s ./...

fmt:
	gofmt -w cmd internal scripts/benchserver

release:
	python3 scripts/release.py

benchmark: build
	python3 scripts/benchmark.py --binary bin/crease

stress: build
	python3 scripts/stress.py --binary bin/crease

agent-test: build
	python3 -B scripts/agent_workflow.py --binary bin/crease
