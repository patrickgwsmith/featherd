// earth-sync draws one page of Earth: the air, from the files the
// atmosphere example mirrors; the water, from hydrosphere's; and the
// people, from the UN's World Population Prospects, which it mirrors
// itself; and charts where they meet, such as the ocean's pH against the
// air's CO₂. It reads the other examples' copies from their buckets with
// featherd's ETags, so an unchanged copy is a 304 and no file is fetched
// from its publisher twice. Each run redraws view/index.html when any
// file changed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	if err := run(os.Args[1:], os.Getenv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "earth-sync:", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) string) error {
	fs := flag.NewFlagSet("earth-sync", flag.ContinueOnError)
	once := fs.Bool("once", false, "sync once and exit")
	interval := fs.Duration("interval", time.Hour, "time between syncs")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), `usage: earth-sync [-once] [-interval 1h]

Each sync reads these files, each only if it changed since the last:

  atmosphere's bucket    GISTEMP, Mauna Loa CO2, global CH4, OWID's emissions
  hydrosphere's bucket   sea level, sea temperature, ocean heat and pH,
                         sea ice and the Mississippi's flow
  the UN                 World Population Prospects 2024, mirrored under
                         refs/<host><path> in earth's own bucket

It then redraws view/index.html, a page of charts, and records each
file's ETag and sha256 in mut/sources.

Environment:
  FEATHERD               featherd's URL (default http://127.0.0.1:8333)
  BUCKET                 earth's bucket (default earth)
  ATMOSPHERE_BUCKET      atmosphere's bucket (default atmosphere)
  HYDROSPHERE_BUCKET     hydrosphere's bucket (default hydrosphere)
  AWS_ACCESS_KEY_ID      with AWS_SECRET_ACCESS_KEY, sign requests with SigV4
  AWS_SECRET_ACCESS_KEY  for FEATHERD_AUTH=sigv4; unset for FEATHERD_AUTH=none

`)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 || *interval <= 0 {
		fs.Usage()
		return flag.ErrHelp
	}
	s, err := newSyncer(getenv)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	for {
		res, err := s.sync(ctx)
		if err != nil {
			if *once || ctx.Err() != nil {
				return err
			}
			s.log.Printf("sync: %v", err)
		} else {
			s.log.Print(res)
		}
		if *once {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(*interval):
		}
	}
}

func newSyncer(getenv func(string) string) (*syncer, error) {
	endpoint := getenv("FEATHERD")
	if endpoint == "" {
		endpoint = "http://127.0.0.1:8333"
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("FEATHERD=%q is not an http(s) URL", endpoint)
	}
	or := func(k, def string) string {
		if v := getenv(k); v != "" {
			return v
		}
		return def
	}
	id, secret := getenv("AWS_ACCESS_KEY_ID"), getenv("AWS_SECRET_ACCESS_KEY")
	if (id == "") != (secret == "") {
		return nil, errors.New("set both AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, or neither")
	}
	return &syncer{
		s3: &s3Client{
			endpoint: u, bucket: or("BUCKET", "earth"),
			accessKeyID: id, secretAccessKey: secret,
			region: or("AWS_REGION", "us-east-1"), // featherd has no regions and accepts any
			// OWID's file, read from atmosphere's bucket, is about 15 MB.
			http: &http.Client{Timeout: 2 * time.Minute},
			now:  time.Now,
		},
		web:     &http.Client{Timeout: 5 * time.Minute},
		sources: defaultSources,
		buckets: map[string]string{
			"atmosphere":  or("ATMOSPHERE_BUCKET", "atmosphere"),
			"hydrosphere": or("HYDROSPHERE_BUCKET", "hydrosphere"),
		},
		now: time.Now,
		log: log.New(os.Stderr, "earth-sync: ", log.LstdFlags),
	}, nil
}
