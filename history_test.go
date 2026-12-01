package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinnedHistoryToPage(t *testing.T) {
	repo, rev := releaseFixture(t, "v1.2.3-10", "sources: [{path: sources/dex, ref: stable}]")
	m := filepath.Join(t.TempDir(), "builds.json")
	d, _ := json.Marshal([]Build{{ID: "1.2.3-10", Revision: rev, Runs: map[string]RunInfo{"legacy-run": {Cluster: "hcp"}}}})
	if e := os.WriteFile(m, d, 0600); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(t.TempDir(), "results.jsonl")
	if e := os.WriteFile(p, []byte(`{"pipeline":"gitops-z-stream","pipelineRun":"legacy-run","testScript":"sanity","status":"Failed","installedCSV":"operator.v0","failedTests":["TestPause"],"logsArtifact":"never-render-this"}`), 0600); e != nil {
		t.Fatal(e)
	}
	db, e := loadHistory(m, repo, p)
	if e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	db.ServeHTTP(w, httptest.NewRequest("GET", "/?version=1.2.3&rc=10", nil))
	s := w.Body.String()
	for _, expected := range []string{"Testing through RC-10", "Installed CSV differs", "TestPause", "legacy-run", "hcp"} {
		if !strings.Contains(s, expected) {
			t.Errorf("missing %s", expected)
		}
	}
	if strings.Contains(s, "never-render-this") || strings.Contains(s, "SYNTHETIC PREVIEW") {
		t.Fatal("unexpected public link or demo data")
	}
}
func TestOneSidedDigestNotARebuild(t *testing.T) {
	if (Delta{Before: Component{Ref: "stable"}, After: Component{Ref: "stable", Digest: "example"}}).Changed() {
		t.Fatal("new metadata reported as a change")
	}
}
