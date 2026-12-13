# Makefile for the LRU/LFU caching daemon.
#
#   make            build the 4 programs into bin/
#   make test       build + run every unit test with AddressSanitizer
#   make integration  start a real daemon and test it end to end
#   make leakcheck  run the unit tests under macOS `leaks` (finds memory leaks)
#   make clean      remove bin/

CC      = cc
CFLAGS  = -std=c11 -Wall -Wextra -Wpedantic -g -D_POSIX_C_SOURCE=200809L -D_DARWIN_C_SOURCE $(EXTRA)
EXTRA   =
SAN     = -fsanitize=address,undefined -fno-omit-frame-pointer

# CORE_SRC: the cache itself + protocol parser. No sockets, so it is easy to test.
# LIB_SRC : CORE_SRC plus everything the daemon needs to talk to the outside world.
CORE_SRC = src/hashtable.c src/policy.c src/policy_lru.c src/policy_lfu.c \
           src/cache.c src/backend.c src/protocol.c
LIB_SRC  = $(CORE_SRC) src/log.c src/daemonize.c src/server.c
# TOOL_SRC: traffic patterns shared by loadgen and viewer. Not part of the daemon.
TOOL_SRC = src/workload.c

TESTS   = $(patsubst tests/%.c,bin/%,$(wildcard tests/test_*.c))

all: bin/cached bin/cachectl bin/loadgen bin/viewer

bin/cached: src/cached.c $(LIB_SRC) | bin
	$(CC) $(CFLAGS) -o $@ src/cached.c $(LIB_SRC)

bin/cachectl: src/cachectl.c | bin
	$(CC) $(CFLAGS) -o $@ src/cachectl.c

bin/loadgen: src/loadgen.c $(TOOL_SRC) | bin
	$(CC) $(CFLAGS) -o $@ src/loadgen.c $(TOOL_SRC)

bin/viewer: src/viewer.c $(TOOL_SRC) | bin
	$(CC) $(CFLAGS) -o $@ src/viewer.c $(TOOL_SRC) -lncurses

# Unit tests: sanitized build, run immediately.
bin/test_%: tests/test_%.c $(CORE_SRC) $(TOOL_SRC) | bin
	$(CC) $(CFLAGS) $(SAN) -Isrc -o $@ $< $(CORE_SRC) $(TOOL_SRC)

test: $(TESTS)
	@for t in $(TESTS); do echo "== $$t"; $$t || exit 1; done
	@echo "ALL UNIT TESTS PASSED"

# Same tests, built WITHOUT sanitizers and run under `leaks` (macOS).
leakcheck: | bin
	@for f in tests/test_*.c; do \
	  n=bin/leak_$$(basename $$f .c); \
	  $(CC) $(CFLAGS) -Isrc -o $$n $$f $(CORE_SRC) $(TOOL_SRC) || exit 1; \
	  echo "== leaks: $$n"; leaks --atExit -- $$n | grep -E "leaks for|ALL|FAIL" || exit 1; \
	done

# Start a real daemon and drive it with cachectl (uses a sanitized daemon build).
integration:
	$(MAKE) clean
	$(MAKE) EXTRA="$(SAN)" bin/cached bin/cachectl
	sh tests/integration.sh

bin:
	mkdir -p bin

clean:
	rm -rf bin

.PHONY: all test leakcheck integration clean
