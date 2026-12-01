package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinnedLogReader(t *testing.T) {
	db := demoHistory()
	a := Attempt{Suite: "run-rollouts-tests.sh", Run: "r", LogTag: "r-task-run-rollouts-tests"}
	db.byVersion["1.21.9"][0].Results[shard] = []Attempt{a}
	b := makeLogArchive(t, fakeFile("run-rollouts-tests-logs/./run-rollouts-tests.log", "PASS\n"+logCanary+"\nFAIL\n"))
	loader := func(context.Context, string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
	url := "/logs/" + a.LogID() + "?view=text"
	get := func(url string) string {
		w := httptest.NewRecorder()
		db.serveLog(w, httptest.NewRequest("GET", url, nil), loader)
		return w.Body.String()
	}
	s := get(url)
	for _, v := range []string{`id="L3"`, `class="line-text">PASS`, fmt.Sprintf("rev=%x", sha256.Sum256(b)), "[withheld]"} {
		if !strings.Contains(s, v) {
			t.Fatalf("missing %s", v)
		}
	}
	if strings.Contains(s, logCanary) {
		t.Fatal("unknown archive text rendered")
	}
	if s = get(url + "&rev=" + strings.Repeat("a", 64)); !strings.Contains(s, "older revision") || strings.Contains(s, `class="line-text"`) {
		t.Fatal("replaced pinned transcript")
	}
	d := t.TempDir()
	text := []byte("reviewed <example> output\n\nthird line\n")
	pin := fmt.Sprintf("%x", sha256.Sum256(text))
	if e := os.WriteFile(filepath.Join(d, a.LogID()+".txt"), text, 0600); e != nil {
		t.Fatal(e)
	}
	db.reviewed = reviewedLogs{dir: d, pins: map[string]string{a.LogID(): pin}}
	s = get(url)
	if !strings.Contains(s, "reviewed &lt;example&gt; output") || !strings.Contains(s, `id="L3"`) || !strings.Contains(s, "rev="+pin) {
		t.Fatal("bad reviewed log")
	}
	if s = get(url + "&src=archive&rev=" + fmt.Sprintf("%x", sha256.Sum256(b))); !strings.Contains(s, "[withheld]") {
		t.Fatal("archive link silently switched source")
	}
	if err := os.WriteFile(filepath.Join(d, a.LogID()+".txt"), []byte(logCanary), 0600); err != nil {
		t.Fatal(err)
	}
	s = get(url)
	if strings.Contains(s, logCanary) || !strings.Contains(s, "could not be verified") {
		t.Fatal("accepted changed reviewed export")
	}
}

func TestDiagnosticReaderDoesNotAllowlistNormalOutput(t *testing.T) {
	a := Attempt{Run: "r", Suite: "run-rollouts-tests.sh", LogTag: "r-task-run-rollouts-tests"}
	db := demoHistory()
	db.byVersion["1.21.9"][0].Results[shard] = []Attempt{a}
	b := makeLogArchive(t, fakeFile("run-rollouts-tests-logs/./run-rollouts-tests.log", strings.Repeat("debug: reconciling rollout\n", 1200)+"authorization: "+logCanary+"\nFAIL: expected 3 replicas, got 1\n"), fakeFile("run-rollouts-tests-logs/./other.log", logCanary))
	w := httptest.NewRecorder()
	db.serveLog(w, httptest.NewRequest("GET", "/logs/"+a.LogID()+"?view=text", nil), func(context.Context, string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil })
	page := w.Body.String()
	for _, required := range []string{"1 lines redacted", "1202 source lines", `id="L1202"`, "FAIL: expected 3 replicas, got 1", "src=scrubbed"} {
		if !strings.Contains(page, required) {
			t.Fatalf("missing %s", required)
		}
	}
	if strings.Contains(page, logCanary) {
		t.Fatal("sensitive content escaped file/line filtering")
	}
}
