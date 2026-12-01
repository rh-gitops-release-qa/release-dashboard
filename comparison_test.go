package main

import (
	"strings"
	"testing"
)

func comparisonExample() Attempt {
	return Attempt{Suite: "sanity", OCP: "4.18.1", Cluster: "hive", Installation: "upgrade", Arch: "amd64", FIPS: "false", CSV: "operator.v1.2.1", Status: "Failed", FailedTests: []string{"Login", "Sync"}}
}

func TestCompareFailureReportedNamesAndCounts(t *testing.T) {
	b := comparisonExample()
	a := b
	a.CSV = "operator.v1.2.2" // Caller validated different shipped/current versions.
	a.FailedTests = []string{"Sync", "Pause", "Pause"}
	old, cur, zero := 5, 1, 0
	b.TestsFailed, a.TestsFailed = &old, &cur
	b.TestsErrors, a.TestsErrors = &zero, &zero
	got := compareFailure(a, []Attempt{b})
	want := "Newly reported: Pause; Not reported now: Login; JUnit failures: 5 → 1; JUnit errors: 0 → 0"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	a.Status = "Succeeded"
	if compareFailure(a, []Attempt{b}) != "" {
		t.Error("successful attempt received failure summary")
	}
}

func TestCompareFailureIncompleteEvidence(t *testing.T) {
	b := comparisonExample()
	a := b
	n := 2
	b.FailedTests = nil
	a.TestsFailed = &n
	b.TestsErrors = &n
	if got := compareFailure(a, []Attempt{b}); got != "Named now: Login, Sync (no baseline names recorded)" {
		t.Error(got)
	}
	a.FailedTests = nil
	if got := compareFailure(a, []Attempt{b}); got != "Failure names and comparable JUnit counts unavailable" {
		t.Error(got)
	}
}

func TestCompareFailureRequiresCompatibility(t *testing.T) {
	for _, field := range []func(*Attempt) *string{
		func(a *Attempt) *string { return &a.Suite },
		func(a *Attempt) *string { return &a.OCP },
		func(a *Attempt) *string { return &a.Cluster },
		func(a *Attempt) *string { return &a.Installation },
		func(a *Attempt) *string { return &a.Arch },
		func(a *Attempt) *string { return &a.FIPS },
	} {
		a := comparisonExample()
		b := a
		*field(&b) = "different"
		if got := compareFailure(a, []Attempt{b}); got != "No comparable baseline attempt" {
			t.Error(got)
		}
		for _, v := range []string{"", "unknown"} {
			*field(&a) = v
			*field(&b) = v
			if got := compareFailure(a, []Attempt{b}); !strings.Contains(got, "Not comparable") {
				t.Errorf("unknown dimensions: %s", got)
			}
		}
	}
	a := comparisonExample()
	b := a
	b.CSV = ""
	if got := compareFailure(a, []Attempt{b}); got != "No comparable baseline attempt" {
		t.Error(got)
	}
	if got := compareFailure(b, []Attempt{a}); !strings.Contains(got, "Not comparable") {
		t.Error(got)
	}
}

func TestCompareFailureMixedRetries(t *testing.T) {
	a := comparisonExample()
	a.Timestamp = "2025-01-01T13:00:00Z"
	old, latest, future := a, a, a
	old.Timestamp = "2025-01-01T14:00:00+04:00"
	old.FailedTests = []string{"older"}
	latest.Timestamp = "2025-01-01T12:00:00Z"
	latest.FailedTests = []string{"recent"}
	future.Timestamp = "2025-01-01T15:00:00Z"
	future.FailedTests = []string{"future"}
	for _, bs := range [][]Attempt{{old, latest, future}, {future, latest, old}} {
		if got := compareFailure(a, bs); !strings.Contains(got, "Not reported now: recent") || strings.Contains(got, "older") || strings.Contains(got, "future") {
			t.Error(got)
		}
	}
	for _, timestamp := range []string{"2025-01-01T13:00:00+01:00", "", "invalid"} {
		old.Timestamp = timestamp
		for _, bs := range [][]Attempt{{old, latest}, {latest, old}} {
			if got := compareFailure(a, bs); !strings.Contains(got, "Not comparable: ") {
				t.Errorf("ambiguous retry: %s", got)
			}
		}
	}
}
