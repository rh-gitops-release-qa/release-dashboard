package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func transcriptArchive(t *testing.T, body string) []byte {
	t.Helper()
	return makeLogArchive(t, fakeFile(fakePrefix+"run-rollouts-tests.log", body))
}

func TestTranscriptKeepsOnlyWholeSafeOriginals(t *testing.T) {
	const goVerdict = "    --- FAIL:  TestPause (0.01s)"
	allowed := []string{goVerdict, "PASS: TestResume", "FAIL test/e2e.TestPause (re-run 5)", "Will run 2 of 5 specs", "Ran 2 of 5 Specs in 0.123 seconds", "FAIL! -- 1 Passed | 1 Failed | 0 Pending | 3 Skipped", "=== Running namespace-scoped E2E tests ===", "All rollouts tests passed", "context deadline exceeded", "=== 1 passed, 2 failed, 3 skipped (exit 1)"}
	raw := []string{strings.Replace(goVerdict, "FAIL", "\x1b[31mFAIL\x1b[0m", 1) + "\r"}
	raw = append(raw, allowed[1:]...)
	rejected := []string{"", "FAIL: TestUnknown", "--- PASS: TestPause/" + logCanary, "--- FAIL: /" + logCanary, "--- FAIL: TestPause\x1b[2K", "PASS: Test\rResume", "panic: " + logCanary, "make: *** [/" + logCanary + "] Error 1", "=== Results: {\"token\":\"" + logCanary + "\"}", "Ran 1234567890123 of 5 Specs", "Ran 1 of 1 Specs in 1." + logCanary + " seconds"}
	for _, line := range allowed {
		rejected = append(rejected, line+logCanary, logCanary+line, line+" token="+logCanary)
	}
	raw = append(raw, rejected...)
	raw = append(raw, "PASS")
	got, err := scanLogArchive(bytes.NewReader(transcriptArchive(t, strings.Join(raw, "\n"))), fakeTag, []string{"TestPause", "TestResume", "test/e2e.TestPause", "TestPause/" + logCanary, "/" + logCanary})
	if err != nil {
		t.Fatal(err)
	}
	var want []TranscriptRow
	for i, s := range allowed {
		want = append(want, TranscriptRow{Start: i + 1, End: i + 1, Text: s})
	}
	want = append(want, TranscriptRow{Start: len(allowed) + 1, End: len(raw) - 1, Withheld: true}, TranscriptRow{Start: len(raw), End: len(raw), Text: "PASS"})
	tr := got.Transcript
	if tr.Total != len(raw) || tr.Limited || !slices.Equal(tr.Rows, want) {
		t.Fatalf("unexpected transcript: %+v", tr)
	}
}

func TestTranscriptSurvivesSummaryCap(t *testing.T) {
	log := strings.Repeat("context deadline exceeded\n", logExcerptLimit+8) + "All rollouts tests passed\n"
	got, err := scanLogArchive(bytes.NewReader(transcriptArchive(t, log)), fakeTag, nil)
	if err != nil || !got.Truncated || len(got.Lines) != logExcerptLimit {
		t.Fatal(got, err)
	}
	tr := got.Transcript
	if tr.Total != logExcerptLimit+9 || len(tr.Rows) != tr.Total || tr.Limited || tr.Rows[tr.Total-1] != (TranscriptRow{Start: tr.Total, End: tr.Total, Text: "All rollouts tests passed"}) {
		t.Fatal(tr)
	}
}

func TestTranscriptBoundedAlternating(t *testing.T) {
	log := strings.Repeat("PASS\nsecret\n", transcriptRowLimit*3)
	got, err := scanLogArchive(bytes.NewReader(transcriptArchive(t, log)), fakeTag, nil)
	if err != nil {
		t.Fatal(err)
	}
	tr := got.Transcript
	if !tr.Limited || tr.Total != transcriptRowLimit*6 || len(tr.Rows) > transcriptRowLimit || len(tr.Rows) == 0 {
		t.Fatal(tr)
	}
	end := 0
	for _, r := range tr.Rows {
		if r.Start != end+1 || r.End < r.Start || (r.Withheld && r.Text != "") || (!r.Withheld && (r.Start != r.End || r.Text != "PASS")) {
			t.Fatal(r)
		}
		end = r.End
	}
	if end != tr.Total || !tr.Rows[len(tr.Rows)-1].Withheld {
		t.Fatal(tr)
	}
}

func TestTranscriptOverlongAndExactBufferEOF(t *testing.T) {
	log := strings.Repeat("s", logLineLimit) + "PASS\nFAIL\n" + strings.Repeat("z", logLineLimit*2)
	got, err := scanLogArchive(bytes.NewReader(transcriptArchive(t, log)), fakeTag, nil)
	want := []TranscriptRow{{Start: 1, End: 1, Withheld: true}, {Start: 2, End: 2, Text: "FAIL"}, {Start: 3, End: 3, Withheld: true}}
	if err != nil || got.Transcript.Total != 3 || !slices.Equal(got.Transcript.Rows, want) {
		t.Fatal(got, err)
	}
}

func TestTranscriptPresentEmptyAbsentAndInvalid(t *testing.T) {
	for _, tc := range []struct {
		archive []byte
		present bool
	}{{transcriptArchive(t, ""), true}, {makeLogArchive(t, fakeFile(fakePrefix+"env.sh", "PASS")), false}} {
		got, err := scanLogArchive(bytes.NewReader(tc.archive), fakeTag, nil)
		if err != nil || (got.Transcript.Rows != nil) != tc.present || got.Transcript.Total != 0 {
			t.Fatal(got, err)
		}
	}
	b := transcriptArchive(t, "All rollouts tests passed\n")
	b[len(b)-8] ^= 1
	got, err := scanLogArchive(bytes.NewReader(b), fakeTag, nil)
	if err == nil || got.Transcript.Rows != nil || got.Transcript.Total != 0 || got.Transcript.Limited {
		t.Fatal(got, err)
	}
}
