# Draw the earth page from atmosphere's and hydrosphere's buckets and the
# UN's World Population Prospects, which earth-sync mirrors itself.
#
#   make sync    read every file that changed and redraw the page, once
#   make run     keep syncing every hour
#
# FEATHERD, BUCKET, ATMOSPHERE_BUCKET, HYDROSPHERE_BUCKET, AWS_ACCESS_KEY_ID
# and AWS_SECRET_ACCESS_KEY are read from the environment by earth-sync:
#   FEATHERD=http://127.0.0.1:8333 make sync

GO ?= go
SYNC ?= ./earth-sync

earth-sync: $(wildcard *.go) go.mod
	$(GO) build -o $@ .

sync: $(SYNC)
	$(SYNC) -once

run: $(SYNC)
	$(SYNC)

test:
	$(GO) test ./...

clean:
	rm -f earth-sync

.PHONY: sync run test clean
