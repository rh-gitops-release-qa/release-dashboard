package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// compareFailure summarizes observations, not test transitions: a test not
// named by a run might have passed, been skipped, or not been reported at all.
// The caller checks each CSV against its selected version (which may differ
// between current and baseline). A missing CSV is never version evidence.
func compareFailure(a Attempt, baseline []Attempt) string {
	return compareEvidence(a, baseline, false)
}
func compareEvidence(a Attempt, baseline []Attempt, brief bool) string {
	switch strings.ToLower(strings.TrimSpace(a.Status)) {
	case "failed", "fail", "failure", "error":
	default:
		return ""
	}
	if !comparisonKnown(a.CSV) {
		return "Not comparable: installed CSV not recorded"
	}
	key := comparisonKey(a)
	partial := false
	for i, v := range key {
		if !comparisonKnown(v) {
			if !brief || i == 0 || i == 1 || i == 3 || i == 5 {
				return "Not comparable: suite or configuration unknown"
			}
			partial = true
		}
		if strings.HasSuffix(v, " (requested)") {
			partial = true
		}
	}

	var candidates []Attempt
	currentTime, _ := time.Parse(time.RFC3339, a.Timestamp)
	for _, b := range baseline {
		if !comparisonKnown(b.CSV) || comparisonKey(b) != key {
			continue
		}
		when, err := time.Parse(time.RFC3339, b.Timestamp)
		if err == nil && !currentTime.IsZero() && !when.Before(currentTime) {
			continue
		}
		candidates = append(candidates, b)
	}
	if len(candidates) == 0 {
		return "No comparable baseline attempt"
	}
	b := candidates[0]
	if len(candidates) > 1 {
		// Never use input order or run name to break a chronological tie.
		var latest time.Time
		var tied bool
		for i, c := range candidates {
			t, err := time.Parse(time.RFC3339, c.Timestamp)
			if err != nil {
				return "Not comparable: baseline retries lack ordering timestamps"
			}
			if i == 0 || t.After(latest) {
				b, latest, tied = c, t, false
			} else if t.Equal(latest) {
				tied = true
			}
		}
		if tied {
			return "Not comparable: latest baseline retries have the same timestamp"
		}
	}

	var parts []string
	now, before := comparisonNames(a.FailedTests), comparisonNames(b.FailedTests)
	if brief {
		if a.TestsFailed != nil && b.TestsFailed != nil {
			parts = append(parts, fmt.Sprintf("%d → %d failed", *b.TestsFailed, *a.TestsFailed))
		} else {
			parts = append(parts, "was "+firstResultValue(b.Status, "unreported"))
		}
		if b.TestsErrors != nil && a.TestsErrors != nil && *b.TestsErrors != *a.TestsErrors {
			parts = append(parts, fmt.Sprintf("%d → %d errors", *b.TestsErrors, *a.TestsErrors))
		}
		if len(now) > 0 && (len(before) > 0 || (b.TestsFailed != nil && *b.TestsFailed == 0 && b.TestsErrors != nil && *b.TestsErrors == 0)) {
			added, gone := 0, 0
			for n := range now {
				if !before[n] {
					added++
				}
			}
			for n := range before {
				if !now[n] {
					gone++
				}
			}
			if added+gone == 0 {
				parts = append(parts, "same named failures")
			} else {
				parts = append(parts, fmt.Sprintf("%d newly reported · %d no longer listed", added, gone))
			}
		}
		if partial {
			parts = append(parts, "partial scenario match")
		}
		return strings.Join(parts, " · ")
	}

	switch {
	case len(now) > 0 && len(before) > 0:
		if added := comparisonDifference(now, before); added != "" {
			parts = append(parts, "Newly reported: "+added)
		}
		if missing := comparisonDifference(before, now); missing != "" {
			parts = append(parts, "Not reported now: "+missing)
		}
		if len(parts) == 0 {
			parts = append(parts, "Same named failures")
		}
	case len(now) > 0:
		parts = append(parts, "Named now: "+comparisonDifference(now, nil)+" (no baseline names recorded)")
	case len(before) > 0:
		parts = append(parts, "Named before: "+comparisonDifference(before, nil)+" (no current names recorded)")
	}
	for _, metric := range []struct {
		label     string
		prev, cur *int
	}{{"JUnit failures", b.TestsFailed, a.TestsFailed}, {"JUnit errors", b.TestsErrors, a.TestsErrors}} {
		if metric.prev != nil && metric.cur != nil && *metric.prev >= 0 && *metric.cur >= 0 {
			parts = append(parts, fmt.Sprintf("%s: %d → %d", metric.label, *metric.prev, *metric.cur))
		}
	}
	if len(parts) == 0 {
		return "Failure names and comparable JUnit counts unavailable"
	}
	return strings.Join(parts, "; ")
}

func comparisonKnown(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "", "unknown", "n/a", "none", "null", "not recorded", "unspecified", "latest", "-", "?":
		return false
	}
	return !strings.HasSuffix(v, " unknown")
}

func comparisonKey(a Attempt) [6]string {
	return [6]string{a.Suite, a.OCP, a.Cluster, a.Installation, a.Arch, a.FIPS}
}

func comparisonNames(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		if s := strings.TrimSpace(n); s != "" {
			set[s] = true
		}
	}
	return set
}

// Keep a collapsed cell readable even when JUnit contains dozens of names.
func comparisonDifference(left, right map[string]bool) string {
	var names []string
	for n := range left {
		if !right[n] {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	if len(names) > 2 {
		return fmt.Sprintf("%s (+%d more)", strings.Join(names[:2], ", "), len(names)-2)
	}
	return strings.Join(names, ", ")
}
