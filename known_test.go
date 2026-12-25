package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

const testList = `
knownFailures:
  - test: 1-051_validate_agent
    channels: [gitops-1.2]
    reason: "wrong image name"
    link: https://example.com/51
    expires: 2027-01-31
  - pattern: \b1-06[678]_redis
    fips: true
    reason: "curve left out on FIPS"
  - pattern: ^(TestA|TestB)$
    suite: run-argocd-e2e-standalone.sh
    ocp: ["4.18"]
    reason: "needs a registry"
  - suite: run-rollouts-tests.sh
    channels: gitops-1.1
    reason: "suite reports no names"
    expires: 2026-01-10
`

func intp(n int) *int { return &n }

func TestClassifyFailures(t *testing.T) {
	list := parseKnownFailures([]byte(testList))
	if list.Problem != "" || len(list.entries) != 4 {
		t.Fatalf("list: %+v", list)
	}
	base := Attempt{Suite: "run-parallel-tests.sh", Status: "Failed", Channel: "gitops-1.2", RequestedOCP: "5.0", FIPS: "disabled", Timestamp: "2026-12-22T10:00:00Z"}
	agent, redis := "Suite/[It] E2E Tests 1-051_validate_agent does a thing", "Suite/[It] E2E Tests 1-066_redis_tls works"
	for _, tc := range []struct {
		name                        string
		change                      func(*Attempt)
		known, unexplained, unnamed int
	}{
		{"known by short name", func(a *Attempt) { a.FailedTests = []string{agent} }, 1, 0, 0},
		{"other channel", func(a *Attempt) { a.FailedTests = []string{agent}; a.Channel = "gitops-1.3" }, 0, 1, 0},
		{"expired when it ran", func(a *Attempt) { a.FailedTests = []string{agent}; a.Timestamp = "2027-02-01T00:00:00Z" }, 0, 1, 0},
		{"valid on the last day", func(a *Attempt) { a.FailedTests = []string{agent}; a.Timestamp = "2027-01-31T23:59:59Z" }, 1, 0, 0},
		{"no timestamp cannot beat an expiry", func(a *Attempt) { a.FailedTests = []string{agent}; a.Timestamp = "" }, 0, 1, 0},
		{"FIPS only", func(a *Attempt) { a.FailedTests = []string{redis}; a.FIPS = "enabled" }, 1, 0, 0},
		{"not FIPS", func(a *Attempt) { a.FailedTests = []string{redis} }, 0, 1, 0},
		{"FIPS unknown stays loud", func(a *Attempt) { a.FailedTests = []string{redis}; a.FIPS = "" }, 0, 1, 0},
		{"suite and OCP", func(a *Attempt) {
			a.Suite, a.RequestedOCP, a.FailedTests = "run-argocd-e2e-standalone.sh", "4.18", []string{"TestA", "TestB", "TestAB"}
		}, 2, 1, 0},
		{"more failures than names", func(a *Attempt) { a.FailedTests = []string{agent}; a.TestsFailed = intp(3) }, 1, 0, 2},
		{"no names", func(a *Attempt) {}, 0, 0, 1},
		{"whole suite", func(a *Attempt) {
			a.Suite, a.Channel, a.Timestamp = "run-rollouts-tests.sh", "gitops-1.1", "2026-01-09T00:00:00Z"
		}, 1, 0, 0},
		{"whole suite, expired", func(a *Attempt) { a.Suite, a.Channel = "run-rollouts-tests.sh", "gitops-1.1" }, 0, 0, 1},
	} {
		a := base
		tc.change(&a)
		v := list.classify(a)
		if v == nil || v.KnownCount() != tc.known || len(v.Unexplained) != tc.unexplained || v.Unnamed != tc.unnamed {
			t.Errorf("%s: %+v", tc.name, v)
		}
	}
	base.Status = "Succeeded"
	if list.classify(base) != nil {
		t.Error("a passed attempt has no failures to sort")
	}
	base.Status = "Failed"
	if (*knownList)(nil).classify(base) != nil {
		t.Error("without a list nothing is sorted")
	}
}

func TestBrokenListStaysLoud(t *testing.T) {
	list := parseKnownFailures([]byte("knownFailures:\n  - test: A\n  - pattern: '('\n    reason: r\n  - reason: matches everything\n  - test: B\n    reason: r\n    expires: soon\n  - test: C\n    reason: ok\n"))
	if len(list.entries) != 1 || list.entries[0].Test != "C" {
		t.Errorf("entries: %+v", list.entries)
	}
	for _, line := range []string{"line 2", "line 3", "line 5", "line 6"} {
		if !strings.Contains(list.Problem, line) {
			t.Errorf("problem does not mention %s: %s", line, list.Problem)
		}
	}
	for _, l := range []*knownList{parseKnownFailures([]byte("{")), loadKnownFailures(t.TempDir() + "/none.yaml")} {
		if l.Problem == "" || len(l.entries) != 0 {
			t.Errorf("unreadable list: %+v", l)
		}
	}
}

func TestFailureSummaryOnPage(t *testing.T) {
	rows := `{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-1-0-1-hive-aaaaa","testScript":"run-sequential-tests-shard2.sh","status":"Failed","operatorChannel":"gitops-1.1","timestamp":"2026-12-01T00:00:00Z","installedCSV":"openshift-gitops-operator.v1.1.0","failedTests":["S/[It] T 1-009_manage other"]}
{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-2-0-1-hive-bbbbb","testScript":"run-sequential-tests-shard1.sh","status":"Failed","operatorChannel":"gitops-1.2","timestamp":"2026-12-02T00:00:00Z","installedCSV":"openshift-gitops-operator.v1.2.0","failedTests":["S/[It] T 1-009_manage other","S/[It] T 1-051_validate_agent x","S/[It] T 1-077_fresh <b>y</b>"]}
{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-2-0-2-hive-ccccc","testScript":"run-sequential-tests-shard1.sh","status":"Failed","operatorChannel":"gitops-1.2","timestamp":"2026-12-03T00:00:00Z","installedCSV":"openshift-gitops-operator.v1.2.0","failedTests":["S/[It] T 1-077_fresh <b>y</b>"]}`
	var builds []Build
	if _, err := ingestResults(strings.NewReader(rows), &builds, true); err != nil {
		t.Fatal(err)
	}
	db := &history{byVersion: map[string][]RC{}, versions: []string{"1.2.0", "1.1.0"}, hasResults: true}
	for _, b := range builds {
		v, n, _ := strings.Cut(b.ID, "-")
		rc := RC{Number: int(n[0] - '0'), Results: map[Test][]Attempt{}}
		for _, a := range b.Attempts {
			rc.Results[Test{a.Suite, scenarioLabel(a)}] = append(rc.Results[Test{a.Suite, scenarioLabel(a)}], a)
		}
		db.byVersion[v] = append(db.byVersion[v], rc)
	}
	get := func(url string) string {
		w := httptest.NewRecorder()
		db.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d", url, w.Code)
		}
		return w.Body.String()
	}
	if strings.Contains(get("/?version=1.2.0&rc=1"), "Failures in RC-1") {
		t.Error("summary shown without a list")
	}
	db.classify(parseKnownFailures([]byte(testList)))
	body := get("/?version=1.2.0&rc=1")
	for _, want := range []string{"Failures in RC-1", ">1 new<", ">1 seen before, unexplained<", ">1 known<", "before in 1.1.0-1", "failed in hive", "1-077_fresh &lt;b&gt;", "Known: wrong image name", "https://example.com/51"} {
		if !strings.Contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	// A later build must not make this one's failure look old, and the other way round it must.
	if body := get("/?version=1.2.0&rc=2"); !strings.Contains(body, ">0 new<") || !strings.Contains(body, "before in 1.2.0-1") {
		t.Error("RC-2 should list 1-077 as seen in 1.2.0-1")
	}
	db.classify(&knownList{Problem: "file not found"})
	if body := get("/?version=1.2.0&rc=1"); !strings.Contains(body, "file not found") || !strings.Contains(body, ">2 new<") {
		t.Error("an unreadable list must be reported and explain nothing")
	}
}

func TestUnnamedFailureIsNotCalledNew(t *testing.T) {
	db := &history{byVersion: map[string][]RC{"1.2.0": {{Number: 1, Results: map[Test][]Attempt{{"run-x.sh", "e"}: {{Suite: "run-x.sh", Status: "Failed", Run: "rc-1-2-0-1-hive-aaaaa"}}}}}}}
	db.classify(&knownList{})
	v := makeView(db.byVersion["1.2.0"], 0, -1)
	v.Version = "1.2.0"
	if s := db.summarize(&v); len(s.New) != 0 || len(s.Recurring) != 0 || len(s.Unnamed) != 1 || s.KnownOnly != 0 {
		t.Errorf("%+v", s)
	}
}
