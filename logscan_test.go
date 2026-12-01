package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

const fakeTag = "example-task-run-rollouts-tests-logs"
const fakePrefix = fakeTag + "/./"
const logCanary = "NEVER_SHOW_SYNTHETIC_CANARY"

type fakeLogEntry struct {
	name, data string
	kind       byte
	target     string
}

func fakeFile(name, data string) fakeLogEntry {
	return fakeLogEntry{name: name, data: data, kind: tar.TypeReg}
}
func makeLogArchive(t *testing.T, entries ...fakeLogEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)
	for _, e := range entries {
		h := tar.Header{Name: e.name, Mode: 0600, Typeflag: e.kind, Size: int64(len(e.data)), Linkname: e.target}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
func TestLogArchiveProjectsOnlyAllowlistedEvidence(t *testing.T) {
	log := strings.Join([]string{"token=" + logCanary, "  \x1b[31m--- FAIL:\x1b[0m    TestPause (0.01s) " + logCanary, "--- FAIL: " + logCanary, "  PASS: TestResume\r", "=== Running cluster-scoped E2E tests ===", "error: timed out waiting for the condition: " + logCanary, "make: *** [" + logCanary + "] Error 1", "ERROR: One or more rollouts test suites failed"}, "\n")
	const misleading = "--- FAIL: TestResume"
	archive := makeLogArchive(t, fakeFile(fakePrefix+"kubeconfig", misleading), fakeFile(fakePrefix+logCanary+".log", misleading), fakeFile("elsewhere/./run-rollouts-tests.log", misleading), fakeFile(fakePrefix+"run-sanity-tests.log", misleading), fakeFile(fakeTag+"/run-rollouts-tests.log", misleading), fakeFile(fakePrefix+"nested/run-rollouts-tests.log", misleading), fakeFile(fakePrefix+"./run-rollouts-tests.log", misleading), fakeFile(fakePrefix+"run-rollouts-tests.log", log), fakeFile(fakePrefix+"test-results.json", `{"failed":1,"errors":0,"failedTests":["TestPause","`+logCanary+`"],"summary":"`+logCanary+`"}`), fakeFile(fakePrefix+"junit-results.xml", `<testsuites><testsuite failures="1" errors="0" tests="2" name="`+logCanary+`"><testcase><failure message="`+logCanary+`">`+logCanary+`</failure></testcase></testsuite></testsuites>`))
	got, err := scanLogArchive(bytes.NewReader(archive), fakeTag, []string{"TestPause", "TestResume"})
	if err != nil || got.Truncated {
		t.Fatal(err, got)
	}
	want := []string{"Suite line 2: FAIL TestPause", "Suite line 4: PASS TestResume", "Suite line 5: Rollouts phase: cluster-scoped", "Suite line 6: Rollouts error: timeout", "Suite line 7: Rollouts error: make target failed", "Suite line 8: Rollouts error: suite failure", "Result: 1 failed", "Result: 0 errors", "Result: FAIL TestPause", "JUnit: 1 failed", "JUnit: 0 errors", "JUnit: 2 total"}
	if !slices.Equal(got.Lines, want) {
		t.Fatalf("projected lines: %q", got.Lines)
	}
}
func TestLogArchiveFailsClosed(t *testing.T) {
	first := fakeFile(fakePrefix+"run-rollouts-tests.log", "--- PASS: TestPause")
	for _, entry := range []fakeLogEntry{fakeFile(fakePrefix+"../"+logCanary, ""), fakeFile("/"+logCanary, ""), fakeFile(fakePrefix+`sub\`+logCanary, ""), {name: fakePrefix + "test-results.json", kind: tar.TypeSymlink, target: logCanary}, {name: fakePrefix + "test-results.json", kind: tar.TypeLink, target: logCanary}, first, fakeFile(fakePrefix+"junit-results.xml", "<"+logCanary+">"), fakeFile(fakePrefix+"test-results.json", `{"errors":"`+logCanary+`"}`)} {
		b := makeLogArchive(t, first, entry)
		assertBadArchive(t, b)
	}
	b := makeLogArchive(t, first)
	assertBadArchive(t, append(bytes.Clone(b), b...))
	b[len(b)-6] ^= 0xff
	assertBadArchive(t, b)
}
func assertBadArchive(t *testing.T, b []byte) {
	t.Helper()
	got, err := scanLogArchive(bytes.NewReader(b), fakeTag, []string{"TestPause"})
	if err == nil || strings.Contains(err.Error(), logCanary) || len(got.Lines) != 0 {
		t.Fatalf("expected private error, got %v, %v", got, err)
	}
}
func TestLogArchiveOutputBounds(t *testing.T) {
	log := strings.Repeat("a", logLineLimit*2) + "--- FAIL: TestPause\n" + strings.Repeat("--- PASS: TestPause\n", logExcerptLimit+12)
	got, err := scanLogArchive(bytes.NewReader(makeLogArchive(t, fakeFile(fakePrefix+"run-rollouts-tests.log", log))), fakeTag, []string{"TestPause"})
	if err != nil || !got.Truncated || len(got.Lines) != logExcerptLimit || got.Lines[0] != "Suite line 2: PASS TestPause" {
		t.Fatal(got, err)
	}
}
func TestLogArchiveResourceBoundsIncludeSkippedMembers(t *testing.T) {
	entries := make([]fakeLogEntry, logMemberCount+1)
	for i := range entries {
		entries[i] = fakeFile(fmt.Sprintf("skip/%d", i), "")
	}
	assertBadArchive(t, makeLogArchive(t, entries...))
	// Two individually legal, highly compressible, ignored bodies cross the
	// expanded budget while Next advances. No oversized allocation on input.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)
	block := make([]byte, 64<<10)
	for i := 0; i < 2; i++ {
		if err := w.WriteHeader(&tar.Header{Name: "skip", Mode: 0600, Size: logMemberLimit}); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < logMemberLimit/len(block); j++ {
			if _, err := w.Write(block); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	assertBadArchive(t, buf.Bytes())
}

func TestLogJUnitMissingCountersAreUnknown(t *testing.T) {
	report := `<testsuites tests="19"><testsuite tests="10" errors="0" failures="2"/><testsuite tests="9" failures="1"/></testsuites>`
	got, err := scanLogArchive(bytes.NewReader(makeLogArchive(t, fakeFile(fakePrefix+"junit-results.xml", report))), fakeTag, nil)
	if err != nil || !slices.Equal(got.Lines, []string{"JUnit: 3 failed", "JUnit: 19 total"}) {
		t.Fatal(got, err)
	}
}
