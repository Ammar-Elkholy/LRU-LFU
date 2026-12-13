# Plain rustc, standard library only. Run from anywhere: make -C rust/main <target>
# (the tests read ../../c/main/tests/workload_ref.txt, so they run from rust/main).

RUSTC  ?= rustc
FLAGS  := --edition 2021

LIB    := bin/liblrulfu.rlib
SOURCES := $(wildcard src/*.rs src/web/*.rs) src/index.html

all: test study build

bin:
	mkdir -p bin

# The library, and the three programs that link it.
$(LIB): $(SOURCES) | bin
	$(RUSTC) $(FLAGS) -O --crate-type lib --crate-name lrulfu src/lib.rs -o $@

bin/%: src/bin/%.rs $(LIB)
	$(RUSTC) $(FLAGS) -O --extern lrulfu=$(LIB) $< -o $@

build: bin/cached bin/cachectl bin/loadgen bin/weblab

# Unit tests of the library, then the server tests in tests/server.rs.
test: $(LIB) | bin
	$(RUSTC) $(FLAGS) --test src/lib.rs -o bin/tests
	bin/tests
	$(RUSTC) $(FLAGS) --test tests/server.rs --extern lrulfu=$(LIB) -o bin/server_tests
	bin/server_tests
	$(RUSTC) $(FLAGS) --test tests/web.rs --extern lrulfu=$(LIB) -o bin/web_tests
	bin/web_tests

# The same shell test the C daemon passes (uses the C cachectl, built from ../../c/main).
integ: build
	$(MAKE) -C ../../c/main bin/cachectl
	cd ../../c/main && CACHED=../../rust/main/bin/cached sh tests/integration.sh

# Black-box test of the HTTP API (needs node + curl; run `make web` in another terminal first).
webtest:
	sh ../../c/main/tests/web_api.sh http://127.0.0.1:8082

# The single-file study version (mirrors study/lru_lfu.c).
study: | bin
	$(RUSTC) $(FLAGS) study/lru_lfu.rs -o bin/lru_lfu

# Warnings are errors, and the formatting is checked.
check: | bin
	$(RUSTC) $(FLAGS) -D warnings --crate-type lib --crate-name lrulfu src/lib.rs -o bin/liblrulfu.rlib
	$(RUSTC) $(FLAGS) -D warnings --test src/lib.rs -o bin/tests
	for p in cached cachectl loadgen weblab; do \
	  $(RUSTC) $(FLAGS) -D warnings --extern lrulfu=bin/liblrulfu.rlib src/bin/$$p.rs -o bin/$$p || exit 1; done
	$(RUSTC) $(FLAGS) -D warnings --test tests/server.rs --extern lrulfu=bin/liblrulfu.rlib -o bin/server_tests
	$(RUSTC) $(FLAGS) -D warnings --test tests/web.rs --extern lrulfu=bin/liblrulfu.rlib -o bin/web_tests
	$(RUSTC) $(FLAGS) -D warnings study/lru_lfu.rs -o bin/lru_lfu
	rustfmt --edition 2021 --check src/*.rs src/web/*.rs src/bin/*.rs tests/*.rs
	# the study file is one self-contained page, kept in rustfmt's default style
	rustfmt --edition 2021 --check --config use_small_heuristics=Default study/lru_lfu.rs

# Run the web bridge with its own daemons: http://127.0.0.1:8082
web: bin/weblab
	bin/weblab --addr 127.0.0.1:8082

clean:
	rm -rf bin

.PHONY: all build test integ webtest study check web clean
