// hydrosphere-sync mirrors ocean, ice and river datasets into a featherd
// bucket and draws them on one static page: global mean sea level from
// satellites and a century of it at Sydney's tide gauge, sea surface
// temperature, ocean heat content, the ocean's pH at Station ALOHA, Arctic
// and Antarctic sea ice, and the Mississippi's flow at St. Louis. Each run
// revalidates every file with its ETag or Last-Modified, stores the raw
// file under refs/ only when its sha256 changed, and redraws
// view/index.html when anything did.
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
		fmt.Fprintln(os.Stderr, "hydrosphere-sync:", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) string) error {
	fs := flag.NewFlagSet("hydrosphere-sync", flag.ContinueOnError)
	once := fs.Bool("once", false, "sync once and exit")
	interval := fs.Duration("interval", time.Hour, "time between syncs")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), `usage: hydrosphere-sync [-once] [-interval 1h]

Each sync revalidates these files and stores any that changed, raw, under
refs/<host><path>:

  NOAA LSA        global mean sea level from satellite altimetry, since 1993
  PSMSL           monthly mean sea level at Fort Denison, Sydney, since 1914
  Met Office      HadSST4 global sea surface temperature anomalies, monthly
  NOAA NCEI       ocean heat content, 0-700 m and 0-2000 m, yearly
  HOT             surface seawater pH and pCO2 at Station ALOHA, since 1988
  NSIDC           Arctic and Antarctic sea ice extent, daily, since 1978
  USGS            the Mississippi's daily flow at St. Louis, since 1861

It then redraws view/index.html, a page of line charts, from the copies in
the bucket, and records each file's ETag, Last-Modified and sha256 in
mut/sources.

Environment:
  FEATHERD               featherd's URL (default http://127.0.0.1:8333)
  BUCKET                 the bucket (default hydrosphere)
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
	bucket := getenv("BUCKET")
	if bucket == "" {
		bucket = "hydrosphere"
	}
	id, secret := getenv("AWS_ACCESS_KEY_ID"), getenv("AWS_SECRET_ACCESS_KEY")
	if (id == "") != (secret == "") {
		return nil, errors.New("set both AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, or neither")
	}
	region := getenv("AWS_REGION")
	if region == "" {
		region = "us-east-1" // featherd has no regions and accepts any
	}
	return &syncer{
		s3: &s3Client{
			endpoint: u, bucket: bucket,
			accessKeyID: id, secretAccessKey: secret, region: region,
			// NSIDC's and USGS's files are about 2 MB each.
			http: &http.Client{Timeout: 2 * time.Minute},
			now:  time.Now,
		},
		web:     &http.Client{Timeout: 2 * time.Minute},
		sources: defaultSources,
		now:     time.Now,
		log:     log.New(os.Stderr, "hydrosphere-sync: ", log.LstdFlags),
	}, nil
}
