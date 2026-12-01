package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// LogExcerpt separates projected evidence from allowlisted original lines.
// An empty result means no matching evidence, not a successful suite.
type LogExcerpt struct {
	Transcript Transcript
	Lines      []string
	Truncated  bool
}

const (
	logCompressedLimit = 16 << 20
	logTarLimit        = 48 << 20
	logMemberLimit     = 24 << 20
	logReportLimit     = 2 << 20
	logMemberCount     = 256
	logLineLimit       = 32 << 10
	logExcerptLimit    = 64
)

var errLogArchive = errors.New("invalid log evidence archive")
var errLogLimit = errors.New("log evidence archive exceeds scan limit")
var logTagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// The wrapper tees stdout to ${TASK_LOG_NAME}.log. Select only the log for
// this suite, never other .log files left in the shared output directory.
func logSuite(tag string) string {
	stem := strings.TrimSuffix(tag, "-logs")
	if i := strings.LastIndex(stem, "-task-"); i >= 0 {
		stem = stem[i+6:]
	}
	switch stem {
	case "run-argocd-e2e-standalone", "run-argocd-e2e-full", "run-argocd-e2e-tests", "run-argocd-e2e-tests-in-pod", "run-sanity-tests", "run-parallel-tests", "run-sequential-tests", "run-sequential-tests-shard1", "run-sequential-tests-shard2", "run-e2e-tests", "run-rollouts-tests", "run-ui-e2e-tests", "test-argocd", "test-operator":
		return stem
	}
	return ""
}

func (e *LogExcerpt) add(line string) {
	if len(e.Lines) < logExcerptLimit {
		e.Lines = append(e.Lines, line)
	} else {
		e.Truncated = true
	}
}

// scanLogArchive operates entirely on the stream. Limits below gzip and tar
// cover compressed headers, decompression, padding and tar.Next's implicit
// discard of skipped bodies. Errors from the underlying layers are private.
func scanLogArchive(r io.Reader, tag string, knownNames []string) (LogExcerpt, error) {
	return scanLogMode(r, tag, knownNames, false)
}
func scanLogMode(r io.Reader, tag string, knownNames []string, scrub bool) (LogExcerpt, error) {
	var out LogExcerpt
	if r == nil || !logTagPattern.MatchString(tag) {
		return out, errLogArchive
	}
	known := make(map[string]string)
	for i, n := range knownNames {
		if i >= 2048 {
			out.Truncated = true
			break
		}
		if n != "" && len(n) <= 200 && strings.IndexFunc(n, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
			known[n] = n
		}
	}
	compressed := &io.LimitedReader{R: r, N: logCompressedLimit + 1}
	input := bufio.NewReader(compressed)
	gz, err := gzip.NewReader(input)
	if err != nil {
		return LogExcerpt{}, errLogArchive
	}
	defer gz.Close()
	gz.Multistream(false)
	expanded := &io.LimitedReader{R: gz, N: logTarLimit + 1}
	tr := tar.NewReader(expanded)
	seen := map[string]bool{}
	suite := logSuite(tag)
	prefix := tag + "/./"
	for count := 0; ; count++ {
		h, err := tr.Next()
		if expanded.N == 0 || compressed.N == 0 {
			return LogExcerpt{}, errLogLimit
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return LogExcerpt{}, errLogArchive
		}
		if count >= logMemberCount || h.Size > logMemberLimit {
			return LogExcerpt{}, errLogLimit
		}
		if strings.Contains(h.Name, `\`) || strings.HasPrefix(h.Name, "/") || strings.Contains("/"+h.Name+"/", "/../") || h.Linkname != "" {
			return LogExcerpt{}, errLogArchive
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			return LogExcerpt{}, errLogArchive
		}
		for k := range h.PAXRecords {
			if strings.HasPrefix(k, "GNU.sparse.") {
				return LogExcerpt{}, errLogArchive
			}
		}
		if !strings.HasPrefix(h.Name, prefix) {
			continue
		}
		name := strings.TrimPrefix(h.Name, prefix)
		isLog := suite != "" && name == suite+".log"
		if !isLog && name != "test-results.json" && name != "junit-results.xml" {
			continue
		}
		if seen[name] {
			return LogExcerpt{}, errLogArchive
		}
		seen[name] = true
		if !isLog && h.Size > logReportLimit {
			out.Truncated = true
			continue
		}
		switch {
		case isLog:
			err = projectSuiteLog(tr, suite, known, &out, scrub)
		case name == "test-results.json":
			err = projectResultJSON(tr, known, &out)
		default:
			err = projectJUnit(tr, &out)
		}
		if expanded.N == 0 || compressed.N == 0 {
			return LogExcerpt{}, errLogLimit
		}
		if err == errLogLimit {
			return LogExcerpt{}, errLogLimit
		}
		if err != nil {
			return LogExcerpt{}, errLogArchive
		}
	}
	// tar stops before gzip verifies its checksum. GNU tar can append zero
	// padding to the final block; no additional archive or payload is expected.
	var buf [4096]byte
	for {
		n, e := expanded.Read(buf[:])
		if expanded.N == 0 || compressed.N == 0 {
			return LogExcerpt{}, errLogLimit
		}
		if len(bytes.Trim(buf[:n], "\x00")) != 0 {
			return LogExcerpt{}, errLogArchive
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return LogExcerpt{}, errLogArchive
		}
	}
	if _, err := input.Peek(1); err != io.EOF {
		return LogExcerpt{}, errLogArchive
	}
	return out, nil
}

var logANSI = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// Some runners prefix plain output with an ISO timestamp or wall-clock time.
var logTimestamp = regexp.MustCompile(`^\[?(?:[0-9]{4}-[0-9]{2}-[0-9]{2}[T ])?[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?(?:Z|[-+][0-9]{2}:[0-9]{2})?\]?\s+`)
var logVerdict = regexp.MustCompile(`^(?:---\s*)?(PASS|FAIL|CRASH)(?:\s*:\s*|\s+)(\S+)`)
var rolloutPhases = map[string]string{
	"=== running cluster-scoped e2e tests ===":                  "cluster-scoped",
	"=== running namespace-scoped e2e tests ===":                "namespace-scoped",
	"=== running upstream argo-rollouts e2e tests ===":          "upstream",
	"=== running rollouts openshift route plugin e2e tests ===": "route plugin",
}

// Extract bounded numeric outcomes, not arbitrary surrounding stdout. A name
// absent from the published result never becomes browser-visible text.
var ranSpecs = regexp.MustCompile(`^Ran ([0-9]{1,7}) of ([0-9]{1,7}) Specs\b`)
var finalRollout = regexp.MustCompile(`^FAIL test/e2e\.[^[:space:]]+ \(re-run ([0-9]{1,3})\)\s*$`)

func diagnostic(s string) string {
	if m := ranSpecs.FindStringSubmatch(s); m != nil {
		return "Ginkgo ran " + m[1] + " of " + m[2] + " specs"
	}
	low := strings.ToLower(s)
	switch {
	case strings.HasPrefix(low, "panic:"):
		return "Go panic reported"
	case strings.Contains(low, "context deadline exceeded"):
		return "deadline exceeded"
	case strings.Contains(low, "crashloopbackoff"):
		return "pod in CrashLoopBackOff"
	case strings.Contains(low, "imagepullbackoff"):
		return "pod in ImagePullBackOff"
	case strings.Contains(low, "segmentation violation"), strings.Contains(low, "segmentation fault"):
		return "segmentation fault reported"
	}
	return ""
}
func projectSuiteLog(r io.Reader, suite string, known map[string]string, out *LogExcerpt, scrub bool) error {
	var sanitizer logScrubber
	out.Transcript.Rows = []TranscriptRow{} // distinguish an empty member from an absent one
	b := bufio.NewReaderSize(r, logLineLimit)
	overlong := false
	for lineNo := 1; ; {
		part, err := b.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			overlong = true
			out.Truncated = true
			continue
		}
		if err != nil && err != io.EOF {
			return errLogArchive
		}
		if overlong || len(part) > 0 {
			if scrub {
				if err := out.Transcript.captureScrubbed(part, overlong, &sanitizer); err != nil {
					return err
				}
			} else {
				out.Transcript.capture(part, overlong, known)
			}
		}
		if !overlong && len(part) > 0 && len(out.Lines) < logExcerptLimit {
			s := strings.TrimSpace(string(part))
			if strings.Contains(s, "\x1b") {
				s = logANSI.ReplaceAllString(s, "")
			}
			s = strings.TrimSpace(s)
			if end := logTimestamp.FindStringIndex(s); end != nil {
				s = s[end[1]:]
			}
			if m := logVerdict.FindStringSubmatch(s); m != nil {
				if name, ok := known[m[2]]; ok {
					out.add(fmt.Sprintf("Suite line %d: %s %s", lineNo, m[1], name))
				}
			}
			if msg := diagnostic(s); msg != "" {
				out.add(fmt.Sprintf("Suite line %d: %s", lineNo, msg))
			}
			if suite == "run-rollouts-tests" {
				if m := finalRollout.FindStringSubmatch(s); m != nil {
					out.add(fmt.Sprintf("Suite line %d: upstream test FAIL (re-run %s)", lineNo, m[1]))
				}
				if category := rolloutCategory(s); category != "" {
					out.add(fmt.Sprintf("Suite line %d: Rollouts %s", lineNo, category))
				}
			}
		} else if len(part) > 0 && len(out.Lines) >= logExcerptLimit {
			out.Truncated = true
		}
		if err == io.EOF {
			return nil
		}
		overlong = false
		lineNo++
	}
}

func rolloutCategory(s string) string {
	s = strings.ToLower(s)
	if phase, ok := rolloutPhases[s]; ok {
		return "phase: " + phase
	}
	switch {
	case strings.Contains(s, "did not finish within 60m"), strings.Contains(s, "timed out waiting"), strings.Contains(s, "timeout waiting"), strings.Contains(s, "context deadline exceeded"), strings.Contains(s, "timed out after"), strings.Contains(s, "i/o timeout"):
		return "error: timeout"
	case s == "error: one or more rollouts test suites failed":
		return "error: suite failure"
	case s == "error: could not resolve argo-rollouts-manager commit from go.mod":
		return "error: commit resolution"
	case strings.HasPrefix(s, "make: ***") || strings.HasPrefix(s, "make[1]: ***"):
		return "error: make target failed"
	case s == "all rollouts tests passed":
		return "suites passed"
	}
	return ""
}

func projectResultJSON(r io.Reader, known map[string]string, out *LogExcerpt) error {
	// Ginkgo also writes an array report to this path. It isn't a publisher
	// count summary; skip that variant instead of mining arbitrary strings.
	b := bufio.NewReader(r)
	for {
		c, err := b.ReadByte()
		if err != nil {
			return errLogArchive
		}
		if strings.ContainsRune(" \t\r\n", rune(c)) {
			continue
		}
		if c == '[' {
			return nil
		}
		if c != '{' {
			return errLogArchive
		}
		_ = b.UnreadByte()
		break
	}
	var summary struct {
		Total, Failed, Errors *int
		FailedTests           []string
	}
	d := json.NewDecoder(b)
	if d.Decode(&summary) != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		return errLogArchive
	}
	emitLogCount(out, "Result", "failed", summary.Failed)
	emitLogCount(out, "Result", "errors", summary.Errors)
	emitLogCount(out, "Result", "total", summary.Total)
	for _, n := range summary.FailedTests {
		if name, ok := known[n]; ok {
			out.add("Result: FAIL " + name)
		}
	}
	return nil
}

func emitLogCount(out *LogExcerpt, source, label string, n *int) {
	if n != nil && *n >= 0 && *n <= 1_000_000 {
		out.add(fmt.Sprintf("%s: %d %s", source, *n, label))
	}
}

// Prefer aggregate attributes on <testsuites>. Otherwise sum the direct
// <testsuite> children, but only for counters present in every suite. Missing
// counts are unknown, not zero; a root and its children are not additive.
func projectJUnit(r io.Reader, out *LogExcerpt) error {
	d := xml.NewDecoder(r)
	root := ""
	depth := 0
	closed := false
	suites := 0
	keys := [3]string{"failures", "errors", "tests"}
	aggregate := [3]int{-1, -1, -1}
	var children [3]int
	for {
		t, e := d.Token()
		if e == io.EOF && closed {
			break
		}
		if e != nil {
			return errLogArchive
		}
		switch el := t.(type) {
		case xml.StartElement:
			depth++
			if depth > 128 || closed {
				return errLogArchive
			}
			if depth == 1 && el.Name.Space == "" {
				root = el.Name.Local
			}
			atRoot := depth == 1 && (root == "testsuites" || root == "testsuite")
			child := depth == 2 && root == "testsuites" && el.Name == (xml.Name{Local: "testsuite"})
			if !atRoot && !child {
				continue
			}
			counts := [3]int{-1, -1, -1}
			for _, a := range el.Attr {
				for i, k := range keys {
					if a.Name == (xml.Name{Local: k}) {
						if n, err := strconv.Atoi(a.Value); err == nil && n >= 0 && n <= 1_000_000 {
							counts[i] = n
						}
					}
				}
			}
			if atRoot {
				aggregate = counts
				continue
			}
			suites++
			for i, n := range counts {
				if n < 0 || children[i] < 0 || children[i]+n > 1_000_000 {
					children[i] = -1
				} else {
					children[i] += n
				}
			}
		case xml.EndElement:
			depth--
			if depth == 0 {
				closed = true
			}
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(el)) > 0 {
				return errLogArchive
			}
		}
	}
	for i, label := range []string{"failed", "errors", "total"} {
		n := aggregate[i]
		if n < 0 && suites > 0 {
			n = children[i]
		}
		emitLogCount(out, "JUnit", label, &n)
	}
	return nil
}
