package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func view(selected, base int) View {
	return makeView(demoHistory().byVersion["1.21.9"], selected-1, base-1)
}
func TestHistoricalComparison(t *testing.T) {
	v := view(3, 1)
	if len(v.Changes) != 2 || len(view(3, 2).Changes) != 1 {
		t.Fatal("incorrect comparison range")
	}
	for _, r := range v.Rows {
		if r.Test == shard && len(r.Cells[2]) != 0 {
			t.Fatal("earlier pass carried forward")
		}
	}
	if len(view(2, 1).Columns) != 2 {
		t.Fatal("future build included")
	}
}
func TestRoutes(t *testing.T) {
	for _, tc := range []struct {
		path string
		code int
		text string
	}{{"/", 200, "Testing through RC-3"}, {"/?rc=3&from=1", 200, "RC-1 → RC-3"}, {"/?rc=1", 200, "First loaded RC"}, {"/?rc=2&from=3", 400, "earlier"}, {"/?rc=0", 400, "Unknown"}} {
		w := httptest.NewRecorder()
		demoHistory().ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.text) {
			t.Errorf("%s: %d, missing %q", tc.path, w.Code, tc.text)
		}
	}
}

func TestEvidenceNavigation(t *testing.T) {
	for _, tc := range []struct{ query, want, absent string }{{"?tab=inventory&rc=2", "Exact values recorded for RC-2", "Testing through RC-2"}, {"?rc=3&from=1", "RC-1 → RC-3", "class=\"matrix\""}, {"?rc=3&from=1&tab=tests", "Testing through RC-3", "class=\"change-list\""}, {"?tab=changes&rc=1", "No earlier loaded RC", "name=\"from\""}} {
		w := httptest.NewRecorder()
		demoHistory().ServeHTTP(w, httptest.NewRequest("GET", "/"+tc.query, nil))
		s := w.Body.String()
		picker := strings.Index(s, `id="version"`)
		if w.Code != 200 || picker < 0 || picker > strings.Index(s, "<h1>") || !strings.Contains(s, tc.want) || strings.Contains(s, tc.absent) {
			t.Errorf("invalid navigation state: %s", tc.query)
		}
	}
}

func TestVersionDiffAndSourceLinks(t *testing.T) {
	for _, tab := range []string{"tests", "changes"} {
		w := httptest.NewRecorder()
		demoHistory().ServeHTTP(w, httptest.NewRequest("GET", "/?rc=3&from=1&tab="+tab, nil))
		s := w.Body.String()
		for _, want := range []string{"Version 2.43.0 → 2.43.1", "Version 1.9.0 (unchanged)", "https://github.com/dexidp/dex/commit/8e96058e71257eb0a32e1b0a42303094dea9d8fb", "https://github.com/dexidp/dex/commit/6e602d3315ea09d0cdeef6b51e61f2fd4ae52502", "https://github.com/rh-gitops-midstream/argo-rollouts/commit/53052f202eba02d651190fad7cc4b3e06b875af9"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s missing %s", tab, want)
			}
		}
	}
	d := Delta{Before: Component{Ref: "main"}, After: Component{Ref: "stable"}}
	if d.VersionSummary() != "Version not recorded · Source ref main → stable" {
		t.Fatal(d.VersionSummary())
	}
}

func TestTraceabilityPage(t *testing.T) {
	h := localDashboard(http.HandlerFunc(serveTraceability))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1/traceability", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<title>GitOps 1.23 Test Traceability</title>") {
		t.Fatalf("GET /traceability: %d, title missing", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type %q", got)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "http://127.0.0.1/traceability", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /traceability: %d, want 405", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://evil.example/traceability", nil))
	if rec.Code != http.StatusForbidden {
		t.Errorf("foreign Host: %d, want 403", rec.Code)
	}
}
