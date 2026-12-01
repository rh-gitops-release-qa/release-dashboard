package main

import (
	"net/http/httptest"
	"net/url"
	"slices"

	"strings"
	"testing"
)

func TestScenarioFilterAndBaselines(t *testing.T) {
	db := demoHistory()
	for _, tc := range []struct{ q, want, absent string }{{"ocp=4.22&arch=amd64&cluster=hcp&fips=disabled&installation=fresh", "6 attempts", "Sequential shard 1"}, {"fips=enabled", "1 attempt", "TestPause"}, {"arch=s390x", "No suite attempts match", "class=\"attempt\""}, {"cluster=hcp", "1 → 2 failed", "No suite attempts match"}, {"cluster=hcp", "1.21.8-4: 0 → 2 failed", "partial scenario match"}} {
		w := httptest.NewRecorder()
		db.ServeHTTP(w, httptest.NewRequest("GET", "/?version=1.21.9&rc=3&tab=tests&"+tc.q, nil))
		s := w.Body.String()
		if !strings.Contains(s, tc.want) || strings.Contains(s, tc.absent) {
			t.Errorf("%s: want %q, not %q", tc.q, tc.want, tc.absent)
		}
	}
}
func TestNightlyScenarioIsOnlyIntent(t *testing.T) {
	a := scenario(Attempt{Run: "nightly-1-2-3-9-upgrade-ocp422-abc", Suite: "sanity", OCP: "4.22", Status: "Failed", CSV: "operator.v1.2.3"})
	if a.Installation != "upgrade (requested)" || a.Arch != "" || a.Cluster != "" {
		t.Fatal(a)
	}
	if s := compareEvidence(a, []Attempt{a}, true); !strings.Contains(s, "partial scenario match") {
		t.Fatal(s)
	}
	b := a
	b.FIPS = "enabled"
	if s := compareEvidence(a, []Attempt{b}, true); s != "No comparable baseline attempt" {
		t.Fatal(s)
	}
}

func TestRepeatedFacets(t *testing.T) {
	db := demoHistory()
	for _, tc := range []struct{ query, want string }{{"ocp=4.18&ocp=4.22", "7 attempts"}, {"ocp=4.18&ocp=4.22&cluster=hive", "1 attempt"}, {"ocp=4.18&ocp=4.18&ocp=", "1 attempt"}, {"ocp=4.18&fips=disabled", "0 attempts"}} {
		w := httptest.NewRecorder()
		db.ServeHTTP(w, httptest.NewRequest("GET", "/?rc=3&tab=tests&"+tc.query, nil))
		if !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s: want %s", tc.query, tc.want)
		}
	}
	q := url.Values{"ocp": {"4.22", "4.18", "4.22"}, "arch": {"amd64"}}
	v := View{Version: "1.21.9", FilterQuery: facetQuery(q)}
	u, e := url.Parse(v.NavURL(2, "changes", 1))
	if e != nil || !slices.Equal(u.Query()["ocp"], []string{"4.18", "4.22"}) || u.Query().Get("arch") != "amd64" {
		t.Fatal(u, e)
	}
}
