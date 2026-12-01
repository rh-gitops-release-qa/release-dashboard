package main

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLogPageFromRecordedAttempt(t *testing.T) {
	db := demoHistory()
	a := Attempt{Run: "sample-run", Suite: "run-rollouts-tests.sh", LogTag: recordedTag(logRepo+"sample-run-task-run-rollouts-tests", "sample-run"), FailedTests: []string{"TestPause"}}
	db.byVersion["1.21.9"][1].Results[shard] = []Attempt{a}
	archive := makeLogArchive(t, fakeFile("run-rollouts-tests-logs/./run-rollouts-tests.log", "--- FAIL: TestPause (0.1s)\nFAIL test/e2e.Unknown (re-run 5)\nphase did not finish within 60m\n"+logCanary), fakeFile("run-rollouts-tests-logs/./env.sh", logCanary))
	calls := 0
	loader := func(ctx context.Context, tag string) (io.ReadCloser, error) {
		calls++
		if tag != a.LogTag {
			t.Fatal("wrong tag")
		}
		return io.NopCloser(bytes.NewReader(archive)), nil
	}
	w := httptest.NewRecorder()
	db.serveLog(w, httptest.NewRequest("GET", "/logs/"+a.LogID()+"?version=1.21.9&rc=3&ocp=4.18&ocp=4.22", nil), loader)
	s := w.Body.String()
	for _, v := range []string{"Suite line 1: FAIL TestPause", "upstream test FAIL (re-run 5)", "Rollouts error: timeout", "ocp=4.18&amp;ocp=4.22", "rc=3"} {
		if !strings.Contains(s, v) {
			t.Errorf("missing %s", v)
		}
	}
	if strings.Contains(s, logCanary) || strings.Contains(s, logRepo) || calls != 1 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invalid response")
	}
	for _, tc := range []struct {
		method, id string
		status     int
	}{{"GET", strings.Repeat("0", 64), 404}, {"POST", a.LogID(), 405}, {"HEAD", a.LogID(), 200}} {
		w = httptest.NewRecorder()
		db.serveLog(w, httptest.NewRequest(tc.method, "/logs/"+tc.id, nil), loader)
		if w.Code != tc.status || calls != 1 {
			t.Fatal(tc)
		}
	}
}
func TestLogRefBoundToRunAndRegistry(t *testing.T) {
	for _, ref := range []string{"https://example.org/a", logRepo + "other-task-suite", logRepo + "sample-task-suite/foo", logRepo + "sample-logs"} {
		if recordedTag(ref, "sample") != "" {
			t.Fatal("accepted unexpected reference")
		}
	}
}
