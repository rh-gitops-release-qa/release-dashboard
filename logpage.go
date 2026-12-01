package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const logRepo = "quay.io/devtools_gitops/test_image:"

func recordedTag(ref, run string) string {
	tag, ok := strings.CutPrefix(ref, logRepo)
	if run == "" || !ok || !quayTag.MatchString(tag) || !strings.HasPrefix(tag, run+"-task-") || len(tag) == len(run+"-task-") {
		return ""
	}
	return tag
}

// The browser gets only an attempt ID, not an artifact reference. Only rows
// already loaded into this private dashboard can initiate registry requests.
func (a Attempt) LogID() string {
	if a.LogTag == "" {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{a.Run, a.Suite, a.Timestamp, a.LogTag}, "\x00"))))
}

var logPage = template.Must(template.ParseFS(assets, "logs.html"))
var readerPage = template.Must(template.ParseFS(assets, "reader.html"))
var logSlots = make(chan struct{}, 3)

type logView struct {
	Scrubbed bool
	FullURL  string

	ReaderURL, SummaryURL string
	Reviewed              bool
	Transcript            Transcript
	Attempt               Attempt
	Build, Back, Message  string
	Excerpt               LogExcerpt
}

func (db *history) serveLog(w http.ResponseWriter, r *http.Request, fetch func(context.Context, string) (io.ReadCloser, error)) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'")
	if r.Method != "GET" && r.Method != "HEAD" {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Read only", 405)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/logs/")
	if len(id) != 64 {
		http.NotFound(w, r)
		return
	}
	var v logView
search:
	for version, rs := range db.byVersion {
		for _, rc := range rs {
			for _, cell := range rc.Results {
				for _, a := range cell {
					if a.LogID() != id {
						continue
					}
					v.Attempt = a
					v.Build = version + "-" + strconv.Itoa(rc.Number)
					q, _ := url.ParseQuery(facetQuery(r.URL.Query()))
					q.Set("version", version)
					q.Set("tab", "tests")
					target := rc.Number
					if r.URL.Query().Get("version") == version {
						for _, candidate := range rs {
							if candidate.Number >= target && strconv.Itoa(candidate.Number) == r.URL.Query().Get("rc") {
								target = candidate.Number
								break
							}
						}
					}
					q.Set("rc", strconv.Itoa(target))
					v.Back = "/?" + q.Encode()
					break search
				}
			}
		}
	}
	if v.Build == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == "HEAD" {
		return
	}
	// Both views use a stable attempt route. Pin individual line links to
	// content, not just the mutable Quay tag. Keep the return filters intact.
	q, _ := url.ParseQuery(strings.TrimPrefix(v.Back, "/?"))
	v.SummaryURL = r.URL.Path + "?" + q.Encode()
	q.Set("view", "text")
	v.ReaderURL = r.URL.Path + "?" + q.Encode()
	reader := r.URL.Query().Get("view") == "text"
	page := logPage
	if reader {
		page = readerPage
	}
	source := r.URL.Query().Get("src")
	rev := r.URL.Query().Get("rev")
	pin := db.reviewed.pins[id]
	useReviewed := reader && (source == "reviewed" || source == "" && pin != "")
	if rev != "" && !hexID(rev) || source != "" && source != "reviewed" && source != "archive" && source != "scrubbed" {
		http.Error(w, "Invalid transcript link", 400)
		return
	}
	if useReviewed {
		v.Reviewed = true
		switch {
		case pin == "" || rev != "" && rev != pin:
			v.Message = "The reviewed transcript at this revision is no longer available."
		default:
			var e error
			v.Transcript, e = db.reviewed.read(id)
			if e != nil {
				v.Message = "The reviewed transcript could not be verified or exceeds the reader limit."
			} else {
				q.Set("src", "reviewed")
				q.Set("rev", pin)
				v.ReaderURL = r.URL.Path + "?" + q.Encode()
			}
		}
		_ = page.Execute(w, v)
		return
	}
	select {
	case logSlots <- struct{}{}:
		defer func() { <-logSlots }()
	default:
		w.Header().Set("Retry-After", "5")
		v.Message = "Other logs are being read. Try again shortly."
		w.WriteHeader(429)
		_ = page.Execute(w, v)
		return
	}
	body, err := fetch(r.Context(), v.Attempt.LogTag)
	if err == nil {
		defer body.Close()
		root := strings.TrimPrefix(v.Attempt.LogTag, v.Attempt.Run+"-task-") + "-logs"
		hash := sha256.New()
		v.Scrubbed = reader && source != "archive"
		v.Excerpt, err = scanLogMode(io.TeeReader(body, hash), root, v.Attempt.FailedTests, v.Scrubbed)
		if err == nil {
			digest := fmt.Sprintf("%x", hash.Sum(nil))
			if reader && rev != "" && rev != digest {
				v.Message = "This archive has changed. The line link refers to an older revision; no replacement text is shown."
				_ = page.Execute(w, v)
				return
			}
			v.Transcript = v.Excerpt.Transcript
			if reader || pin == "" {
				q.Set("src", "scrubbed")
				if reader && source == "archive" {
					q.Set("src", "archive")
				}
				q.Set("rev", digest)
				v.ReaderURL = r.URL.Path + "?" + q.Encode()
				q.Set("src", "scrubbed")
				v.FullURL = r.URL.Path + "?" + q.Encode()
			}
		}
	}
	switch err {
	case nil:
		if !reader && len(v.Excerpt.Lines) == 0 {
			v.Message = "The archive was read, but it contained no supported log events or counters for this attempt."
		}
	case errQuayMissing:
		v.Message = "The recorded archive was not found. Its tag may have expired."
	case errQuayDenied:
		v.Message = "Anonymous read access to this archive was denied."
	case errQuayLarge, errLogLimit:
		v.Message = "This archive exceeds the safe preview size limit."
	case errQuayUnsupported, errLogArchive:
		v.Message = "This archive could not be verified or does not have a supported log layout."
	default:
		v.Message = "Quay could not be reached or the download did not complete. Try again later."
	}
	_ = page.Execute(w, v)
}
