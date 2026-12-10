# Mirror sea level, ocean temperature, heat and pH, sea ice and river flow
# files from NOAA, PSMSL, the Met Office, HOT, NSIDC and USGS into a
# featherd bucket, and draw them on view/index.html.
#
#   make sync    revalidate every file and store any that changed, once
#   make run     keep syncing every hour
#
# FEATHERD, BUCKET, AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are read from
# the environment by hydrosphere-sync, so pass them as usual:
#   FEATHERD=http://127.0.0.1:8333 make sync

GO ?= go
SYNC ?= ./hydrosphere-sync

hydrosphere-sync: $(wildcard *.go) go.mod
	$(GO) build -o $@ .

sync: $(SYNC)
	$(SYNC) -once

run: $(SYNC)
	$(SYNC)

test:
	$(GO) test ./...

clean:
	rm -f hydrosphere-sync

.PHONY: sync run test clean
