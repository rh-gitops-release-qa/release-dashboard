package main

import (
	"bytes"
	"regexp"
)

// Rows is nil if the selected suite member was absent. Otherwise the rows
// partition [1, Total], including when the display budget is exhausted.
type Transcript struct {
	Redacted int

	Rows    []TranscriptRow
	Total   int
	Limited bool // at least one otherwise-safe line was omitted for space
}

type TranscriptRow struct {
	Start, End int // inclusive, one-based
	Text       string
	Withheld   bool
}

const transcriptRowLimit = 512  // includes the final withheld range
const transcriptLineLimit = 512 // raw bytes before SGR removal, excluding line ending

// Exact producer messages (catalog/.tekton/test-image/scripts/run-*.sh)
// and fixed runner diagnostics. Never reuse the summary's substring matcher:
// projecting a category is safe even when reproducing the original is not.
func transcriptLiteral(s string) bool {
	switch s {
	case "=== Running cluster-scoped E2E tests ===", "=== Running namespace-scoped E2E tests ===",
		"=== Running upstream argo-rollouts E2E tests ===", "=== Running rollouts OpenShift route plugin E2E tests ===",
		"ERROR: Could not resolve argo-rollouts-manager commit from go.mod", "ERROR: One or more rollouts test suites failed", "All rollouts tests passed",
		"1. Bundle / CSV Validation", "2. Operator Health Check", "3. Toolchain Version Report", "4. ArgoCD Login Test", "5. App Sync Smoke Test", "Sanity Test Summary", "All sanity checks PASSED",
		"=== Running the full suite", "=== Deploying the runner pod", "=== Installing tools in the runner", "=== Compiling the suite -- 10-15 minutes, once per pod",
		"Step 1: Deploy ArgoCD Standalone", "Step 2: Deploy Test Infrastructure", "Step 3: Copy Helper Scripts to Pod", "Step 4: Build and Run Tests in Pod",
		"Running ArgoCD E2E Tests", "Running ArgoCD E2E Tests in Pod", "ERROR: test compilation failed", "Final Results",
		"Running UI E2E tests...", "All UI E2E tests passed.",
		"PASS", "FAIL", "context deadline exceeded", "error: timed out waiting for the condition", "CrashLoopBackOff", "ImagePullBackOff", "panic: runtime error: invalid memory address or nil pointer dereference":
		return true
	}
	return false
}

const transcriptCount = `[0-9]{1,7}`
const transcriptSeconds = transcriptCount + `(?:\.[0-9]{1,6})?`

var transcriptSummary = regexp.MustCompile(`^(?:` +
	`Will run ` + transcriptCount + ` of ` + transcriptCount + ` specs|` +
	`Ran ` + transcriptCount + ` of ` + transcriptCount + ` Specs(?: in ` + transcriptSeconds + ` seconds)?|` +
	`(?:SUCCESS!|FAIL!) -- ` + transcriptCount + ` Passed \| ` + transcriptCount + ` Failed \| ` + transcriptCount + ` Pending \| ` + transcriptCount + ` Skipped|` +
	`=== ` + transcriptCount + ` passed, ` + transcriptCount + ` failed, ` + transcriptCount + ` skipped \(exit [0-9]{1,3}\)` +
	`)$`)

// Even a published failure name is data, not a grammar: reject arbitrary paths,
// whitespace and other payloads. Top-level Go identifiers and the runner's
// fixed upstream package prefix are the only variable name formats.
const transcriptTest = `Test[A-Za-z0-9_]{1,196}`

var transcriptVerdict = regexp.MustCompile(`^[ \t]{0,8}(?:--- )?(?:PASS|FAIL):? {1,4}(` + transcriptTest + `)(?: \(` + transcriptSeconds + `s\))?$`)
var transcriptRerun = regexp.MustCompile(`^FAIL (test/e2e\.` + transcriptTest + `) \(re-run [0-9]{1,3}\)$`)

func safeTranscriptLine(part []byte, known map[string]string) string {
	if len(part) > 0 && part[len(part)-1] == '\n' {
		part = part[:len(part)-1]
		part = bytes.TrimSuffix(part, []byte("\r"))
	}
	if len(part) < 4 || len(part) > transcriptLineLimit {
		return ""
	}
	if bytes.IndexByte(part, '\x1b') >= 0 {
		part = logANSI.ReplaceAll(part, nil)
	}
	s := string(part)
	if transcriptLiteral(s) || transcriptSummary.MatchString(s) {
		return s
	}
	if len(known) > 0 {
		m := transcriptVerdict.FindStringSubmatch(s)
		if m == nil {
			m = transcriptRerun.FindStringSubmatch(s)
		}
		if m != nil {
			if _, ok := known[m[1]]; ok {
				return s
			}
		}
	}
	return ""
}

func (t *Transcript) capture(part []byte, overlong bool, known map[string]string) {
	t.Total++
	var text string
	if !t.Limited && !overlong {
		text = safeTranscriptLine(part, known)
	}
	n := len(t.Rows)
	// Reserve one row to represent all remaining physical lines. Even a log
	// alternating printable and withheld lines cannot exceed the row budget.
	if text != "" && n >= transcriptRowLimit-1 {
		t.Limited = true
		text = ""
	}
	if text == "" && n > 0 && t.Rows[n-1].Withheld {
		t.Rows[n-1].End = t.Total
		return
	}
	t.Rows = append(t.Rows, TranscriptRow{Start: t.Total, End: t.Total, Text: text, Withheld: text == ""})
}

// Full diagnostic view: retain normal suite stdout rather than just known
// producer messages. Never fall back to raw bytes when classification fails.
func (t *Transcript) captureScrubbed(part []byte, overlong bool, s *logScrubber) error {
	t.Total++
	text, hidden := s.line(part, overlong)
	if hidden {
		t.Redacted++
		n := len(t.Rows)
		if n > 0 && t.Rows[n-1].Withheld {
			t.Rows[n-1].End = t.Total
			return nil
		}
	}
	if len(t.Rows) >= 50000 {
		return errLogLimit
	}
	t.Rows = append(t.Rows, TranscriptRow{Start: t.Total, End: t.Total, Text: text, Withheld: hidden})
	return nil
}
