BIN ?= agent-telemetry
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test lint vuln python e2e check ci clean

build:
	go build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN) ./cmd/agent-telemetry

test:
	go test -race -count=1 ./...

lint:
	golangci-lint run ./...

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

python:
	uv run --no-project --python 3.9 python -m py_compile client/agent-telemetry client/import_transcripts.py client/proxy/tee_otlp.py scripts/*.py

e2e:
	go test -count=1 -v -timeout 10m ./e2e/

check: lint test vuln

ci: check python

clean:
	rm -f $(BIN) $(BIN).exe
