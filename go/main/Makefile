# Go build. Run from go/main (or: make -C go/main ...).
BINS = cached cachectl loadgen weblab

.PHONY: build test integ webtest enginetest web clean

build:
	@mkdir -p bin
	@for b in $(BINS); do go build -o bin/$$b ./cmd/$$b || exit 1; done

test:
	go vet ./...
	go test -race ./...

# Runs the same shell test as the C daemon, against the Go daemon.
# (it uses the C cachectl as the client; it is built here from ../../c/main)
integ: build
	$(MAKE) -C ../../c/main bin/cachectl
	cd ../../c/main && CACHED=../../go/main/bin/cached sh tests/integration.sh

# Golden hit counts of the in-browser demo engine vs the Go caches (needs node).
enginetest:
	node tests/engine_policies.js

# Black-box test of the HTTP API (needs node + curl; run `make web` in another terminal first).
webtest:
	sh ../../c/main/tests/web_api.sh http://127.0.0.1:8081

clean:
	rm -rf bin

# Start the web bridge on http://127.0.0.1:8081 (in-process daemons).
web: build
	bin/weblab
