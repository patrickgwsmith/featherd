# Builds the QIP components with Odin. Each is a freestanding wasm32 module
# with fixed memory: its maximum is set here, and it never grows.

ODIN ?= odin
ODIN_FLAGS = -target:freestanding_wasm32 -no-entry-point -o:speed
SHARED = $(wildcard components/sqlite/*.odin)

COMPONENTS = list-objects get-object
WASM = $(COMPONENTS:%=build/%.wasm)

# Memory per component: its buffers, rounded up.
MEM_list-objects = 85983232
MEM_get-object = 202375168

all: $(WASM)

.SECONDEXPANSION:
build/%.wasm: $$(wildcard components/%/*.odin) $(SHARED)
	@mkdir -p build
	$(ODIN) build components/$* $(ODIN_FLAGS) \
		-extra-linker-flags:"-z stack-size=65536 --max-memory=$(MEM_$*)" -out:$@

test: all
	node --test

comply: all
	npx @qip.dev/qipx comply $(WASM)

clean:
	rm -rf build

.PHONY: all test comply clean
