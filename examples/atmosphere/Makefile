# Mirror NASA GISTEMP, NOAA GML and Our World in Data's climate files into
# a featherd bucket, and draw them on view/index.html.
#
#   make sync    revalidate every file and store any that changed, once
#   make run     keep syncing every hour
#
# FEATHERD, BUCKET, AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are read from
# the environment by atmosphere-sync, so pass them as usual:
#   FEATHERD=http://127.0.0.1:8333 make sync

GO ?= go
SYNC ?= ./atmosphere-sync

atmosphere-sync: $(wildcard *.go) go.mod
	$(GO) build -o $@ .

sync: $(SYNC)
	$(SYNC) -once

run: $(SYNC)
	$(SYNC)

test:
	$(GO) test ./...

clean:
	rm -f atmosphere-sync

.PHONY: sync run test clean
