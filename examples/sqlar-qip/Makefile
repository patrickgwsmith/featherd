# Builds the QIP components with Odin. Each is a freestanding wasm32 module
# with fixed memory: its maximum is set here, and it never grows.
#
# build/browse.wasm is for sqlar-browser.js, not a QIP component: it has
# no maximum, because it grows its memory to the size of the archive.

ODIN ?= odin
ODIN_FLAGS = -target:freestanding_wasm32 -no-entry-point -o:speed
SHARED = $(wildcard components/sqlite/*.odin components/zlib/*.odin)

COMPONENTS = list-objects get-object
WASM = $(COMPONENTS:%=build/%.wasm)
BROWSE = build/browse.wasm

# Memory per component: its buffers, rounded up.
MEM_list-objects = 85983232
MEM_get-object = 202375168

all: $(WASM) $(BROWSE)

$(BROWSE): $(wildcard components/browse/*.odin) $(SHARED)
	@mkdir -p build
	$(ODIN) build components/browse $(ODIN_FLAGS) \
		-extra-linker-flags:"-z stack-size=65536" -out:$@

.SECONDEXPANSION:
build/%.wasm: $$(wildcard components/%/*.odin) $(SHARED)
	@mkdir -p build
	$(ODIN) build components/$* $(ODIN_FLAGS) \
		-extra-linker-flags:"-z stack-size=65536 --max-memory=$(MEM_$*)" -out:$@

test: all
	node --test

comply: all
	npx @qip.dev/qipx comply $(WASM)

# Serves index.html and the archives in ARCHIVES, a .sqlite3 file or a
# directory of them, with range requests. DELAY is milliseconds added to
# each response.
ARCHIVES ?= ../../data
DELAY ?= 0
serve: $(BROWSE)
	node serve.mjs --delay $(DELAY) $(ARCHIVES)

clean:
	rm -rf build

.PHONY: all test comply serve clean
