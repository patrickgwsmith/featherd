package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// rebuildView renders the newest posts in const/items/ to view/index.html.
// The keys list newest first, so it's one LIST and a GET per post, in
// parallel. The view is a projection: it can always be rebuilt from const/,
// so it's written with a plain PUT by the one reader.
func (r *reader) rebuildView(ctx context.Context) error {
	keys, err := r.s3.list(ctx, itemsPrefix, r.viewSize)
	if err != nil {
		return err
	}
	entries := make([]entry, len(keys))
	errs := make([]error, len(keys))
	var wg sync.WaitGroup
	for i, key := range keys {
		wg.Go(func() {
			resp, err := r.s3.get(ctx, key)
			if err == nil && resp.status != http.StatusOK {
				err = fmt.Errorf("%s vanished", key)
			}
			if err == nil {
				err = xml.Unmarshal(resp.body, &entries[i])
			}
			errs[i] = err
		})
	}
	wg.Wait()

	page := viewPage{Generated: r.now(), Archive: r.archive}
	for i, e := range entries {
		if errs[i] != nil {
			return fmt.Errorf("%s: %w", keys[i], errs[i])
		}
		page.Posts = append(page.Posts, newViewPost(e))
	}
	var b bytes.Buffer
	if err := indexTemplate.Execute(&b, page); err != nil {
		return err
	}
	_, err = r.s3.put(ctx, indexKey, "text/html; charset=utf-8", b.Bytes(), "", "")
	return err
}

type viewPage struct {
	Generated time.Time
	Archive   string // a page that browses the whole bucket, if any
	Posts     []viewPost
}

type viewPost struct {
	Title, Link, Related, Source string
	Body                         []string // the full text, as paragraphs
	Date                         time.Time
}

func newViewPost(e entry) viewPost {
	p := viewPost{Title: e.Title, Link: e.link("alternate"), Related: e.link("related"), Source: e.Source.Title}
	if p.Title == "" {
		p.Title = "(untitled)"
	}
	if p.Source == "" {
		p.Source = e.Source.ID
	}
	p.Date, _ = time.Parse(time.RFC3339, firstNonEmpty(e.Published, e.Updated))
	// The full content if the feed gave it, else the summary.
	for _, t := range []*atomText{e.Content, e.Summary} {
		if t != nil {
			if p.Body = paragraphs(t.Body); len(p.Body) > 0 {
				break
			}
		}
	}
	return p
}

// host labels a post's link with the site it goes to, which for a
// linked-list post is the article being linked to, not the feed's own site.
func host(s string) string {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return strings.TrimPrefix(u.Hostname(), "www.")
	}
	return "link"
}

// html/template escapes every value and drops unsafe URLs such as
// javascript:, so a hostile feed can't inject markup into the page.
var indexTemplate = template.Must(template.New("index").Funcs(template.FuncMap{
	"date": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format("Mon 2 Jan 2006, 15:04 UTC")
	},
	"iso":  func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"host": host,
}).Parse(`<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Latest posts</title>
<style>
body { font: 16px/1.5 system-ui, sans-serif; max-width: 40rem; margin: 2rem auto; padding: 0 1rem; color: #222; }
article { border-bottom: 1px solid #ddd; padding: 0.75rem 0; }
summary { cursor: pointer; }
h2 { display: inline; font-size: 1.05rem; margin: 0; }
a { color: #0645ad; text-decoration: none; }
.meta { color: #666; font-size: 0.85rem; }
p { margin: 0.5rem 0 0; }
footer { color: #888; font-size: 0.8rem; margin-top: 1rem; }
@media (prefers-color-scheme: dark) { body { background: #111; color: #ddd; } a { color: #8ab4f8; } article { border-color: #333; } }
</style>
<h1>Latest posts</h1>
{{range .Posts}}<article><details>
<summary><h2>{{.Title}}</h2></summary>
<p class="meta">{{.Source}}{{if not .Date.IsZero}} · <time datetime="{{iso .Date}}">{{date .Date}}</time>{{end}}{{with .Link}} · <a href="{{.}}">{{host .}}</a>{{end}}{{with .Related}} · <a href="{{.}}">permalink</a>{{end}}</p>
{{range .Body}}<p>{{.}}</p>
{{end}}</details></article>
{{else}}<p>No posts yet.</p>
{{end}}<footer>Built {{date .Generated}} from const/items/ by rss-reader.{{with .Archive}} <a href="{{.}}">Browse every post</a>.{{end}}</footer>
</html>
`))
