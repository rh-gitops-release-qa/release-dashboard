package main

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapshotReloadKeepsLastGood(t *testing.T) {
	path := filepath.Join(t.TempDir(), "results.jsonl")
	row := `{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-2-3-%s-hcp-ocp50-abcde","testScript":"sanity.sh","status":"Succeeded","timestamp":"t1"}` + "\n"
	write := func(rcs ...string) {
		var b strings.Builder
		for _, rc := range rcs {
			b.WriteString(strings.Replace(row, "%s", rc, 1))
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	builds := func(s *snapshot) int { return len(s.current.Load().byVersion["1.2.3"]) }
	write("1")
	s, err := newSnapshot(func() (*history, error) { return loadHistory("", "", path) })
	if err != nil || builds(s) != 1 {
		t.Fatalf("initial load: %v, %d builds", err, builds(s))
	}
	write("1", "2")
	if err := s.refresh(); err != nil || builds(s) != 2 {
		t.Fatalf("reload: %v, %d builds", err, builds(s))
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := s.refresh(); err == nil || builds(s) != 2 {
		t.Fatalf("failed reload replaced the snapshot: %v, %d builds", err, builds(s))
	}
	if _, err := newSnapshot(func() (*history, error) { return nil, errors.New("boom") }); err == nil {
		t.Fatal("initial load error swallowed")
	}
}

func TestAllowedHosts(t *testing.T) {
	h := localDashboard(demoHistory(), "dash.apps.example.com")
	for host, code := range map[string]int{
		"127.0.0.1:8080":        200,
		"dash.apps.example.com": 200,
		"DASH.apps.example.com": 200,
		"evil.example.com":      403,
		"10.128.0.5:8080":       403,
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = host
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Errorf("%s: got %d, want %d", host, w.Code, code)
		}
	}
}
