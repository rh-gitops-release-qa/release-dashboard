package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestImportResultsPreservesEvidence(t *testing.T) {
	builds := []Build{{ID: "1.2.3-1", Runs: map[string]RunInfo{
		"manual-run": {OCP: "4.18", Profile: "fips", Cluster: "hive"},
	}}, {ID: "1.2.3-10"}}
	input := `{"pipeline":"other","pipelineRun":"manual-run","failedTests":false}
{"pipeline":"gitops-z-stream","pipelineRun":"manual-run","testScript":"sanity.sh","status":"Failed","failedTests":["TestPause"],"timestamp":"t1","installedCSV":"unrelated.v9.9.9"}
{"pipeline":"gitops-z-stream","pipelineRun":"manual-run","testScript":"sanity.sh","status":"Succeeded","timestamp":"t2"}

{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-2-3-10-rerun","openshiftVersion":"latest","resolvedOpenshiftVersion":"4.22.1","fipsEnabled":false,"upgrade":"true"}
{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-2-3-1-without-config","status":"new-status"}`
	n, err := importResults(strings.NewReader(input), builds)
	if err != nil || n != 0 {
		t.Fatalf("importResults: unmatched=%d err=%v", n, err)
	}
	want := []Attempt{
		{Run: "manual-run", Suite: "sanity.sh", OCP: "4.18", Profile: "fips", Installation: "fresh", FIPS: "enabled", Cluster: "hive", Status: "Failed", FailedTests: []string{"TestPause"}, CSV: "unrelated.v9.9.9", Timestamp: "t1"},
		{Run: "manual-run", Suite: "sanity.sh", OCP: "4.18", Profile: "fips", Installation: "fresh", FIPS: "enabled", Cluster: "hive", Status: "Succeeded", Timestamp: "t2"},
		{Run: "rc-1-2-3-1-without-config", Status: "new-status"},
	}
	if !reflect.DeepEqual(builds[0].Attempts, want) {
		t.Errorf("first build attempts: got %+v, want %+v", builds[0].Attempts, want)
	}
	if got := builds[1].Attempts; len(got) != 1 || got[0].OCP != "4.22.1" || got[0].Profile != "upgrade" || got[0].Cluster != "" {
		t.Errorf("tenth build attempts: %+v", got)
	}
}

func TestImportResultsRejectsWeakMatches(t *testing.T) {
	builds := []Build{{ID: "1.2.3-1"}}
	var rows strings.Builder
	for _, run := range []string{"other-rc-1-2-3-1-job", "rc-1-2-3-1", "rc-1-2-3-10-job", "unrelated", ""} {
		rows.WriteString(`{"pipeline":"gitops-z-stream","pipelineRun":"` + run + `","installedCSV":"operator.v1.2.3-1"}` + "\n")
	}
	n, err := importResults(strings.NewReader(rows.String()), builds)
	if n != 5 || err != nil || len(builds[0].Attempts) != 0 {
		t.Fatalf("unmatched=%d attempts=%v err=%v", n, builds[0].Attempts, err)
	}
}

func TestImportResultsErrorsAreAtomic(t *testing.T) {
	const conflict = "rc-1-2-3-2-check"
	for _, tc := range []struct{ name, second string }{
		{"explicit and prefix disagree", `{"pipeline":"gitops-z-stream","pipelineRun":"` + conflict + `"}`},
		{"duplicate explicit", `{"pipeline":"gitops-z-stream","pipelineRun":"shared"}`},
		{"duplicate ID", `{"pipeline":"gitops-z-stream","pipelineRun":"rc-2-0-0-1-run"}`},
		{"malformed JSON", `{`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			builds := []Build{
				{ID: "1.2.3-1", Runs: map[string]RunInfo{conflict: {}, "shared": {}}},
				{ID: "1.2.3-2", Runs: map[string]RunInfo{"shared": {}}},
				{ID: "2.0.0-1"}, {ID: "2.0.0-1"},
			}
			const first = `{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-2-3-1-run"}`
			_, err := importResults(strings.NewReader(first+"\n"+tc.second), builds)
			if err == nil || !strings.Contains(err.Error(), "line 2") {
				t.Fatalf("expected line 2 error, got %v", err)
			}
			for _, b := range builds {
				if len(b.Attempts) != 0 {
					t.Fatal("error left partial results")
				}
			}
		})
	}
}

func TestHistoricalNameDiscovery(t *testing.T) {
	var builds []Build
	r := strings.NewReader(`{"pipeline":"gitops-z-stream","pipelineRun":"nightly-1-2-3-9-upgrade-ocp422-abc","installedCSV":"operator.v1.2.2"}
{"pipeline":"gitops-z-stream","pipelineRun":"gitops-1-2-3-9c-ocp422-other"}
{"pipeline":"gitops-z-stream","pipelineRun":"gitops-catalog-release-1-2-ocp422-other"}`)
	n, err := ingestResults(r, &builds, true)
	if err != nil || n != 2 || len(builds) != 1 || builds[0].ID != "1.2.3-9" || builds[0].Attempts[0].CSV != "operator.v1.2.2" {
		t.Fatalf("unexpected discovery: %d %v %+v", n, err, builds)
	}
}

func TestPartialResultEnvironment(t *testing.T) {
	builds := []Build{{ID: "1.2.3-1", Runs: map[string]RunInfo{"mapped": {Arch: "s390x", Installation: "upgrade", FIPS: "enabled"}}}}
	input := `{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-2-3-1-upgrade-amd64","fipsEnabled":false,"architecture":"arm64","clusterSource":"hcp","config":"compact"}
{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-2-3-1-fips-ocp420","upgrade":"false"}
{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-2-3-1-run","config":{"fipsEnabled":"true","upgrade":true,"clusterSource":"hive","architecture":"amd64","resolvedOpenshiftVersion":"4.19"}}
{"pipeline":"gitops-z-stream","pipelineRun":"mapped","upgrade":false,"architecture":"amd64","fipsEnabled":false}`
	if n, err := importResults(strings.NewReader(input), builds); err != nil || n != 0 {
		t.Fatalf("unmatched=%d err=%v", n, err)
	}
	want := []Attempt{
		{Run: "rc-1-2-3-1-upgrade-amd64", FIPS: "disabled", Arch: "arm64", Cluster: "hcp", Profile: "compact"},
		{Run: "rc-1-2-3-1-fips-ocp420", Installation: "fresh"},
		{Run: "rc-1-2-3-1-run", Installation: "upgrade", FIPS: "enabled", Arch: "amd64", Cluster: "hive", Profile: "fips-upgrade", OCP: "4.19"},
		{Run: "mapped", Installation: "fresh", FIPS: "disabled", Arch: "amd64", Profile: "default"},
	}
	if !reflect.DeepEqual(builds[0].Attempts, want) {
		t.Fatalf("attempts = %+v; want %+v", builds[0].Attempts, want)
	}
}

func TestFailureHeadlinesFromResults(t *testing.T) {
	for _, tc := range []struct{ fields, want string }{
		{`"status":"Failed","testsFailed":2,"testsErrors":1,"testsTotal":9,"failedTests":["only-one-name"]`, "2 failed · 1 error · 9 total"},
		{`"status":"FAIL","testsFailed":0,"testsErrors":0,"testsTotal":0`, "0 failed · 0 errors · 0 total"},
		{`"status":"Failure","failedTests":["TestA","TestB"]`, "2 named failures"},
		{`"status":"Failed","testsFailed":null,"testsErrors":3`, "Failure count not recorded · 3 errors"},
		{`"status":"Failed"`, "Failure count not recorded"},
		{`"status":"Succeeded","testsFailed":0`, ""},
	} {
		builds := []Build{{ID: "1.2.3-1"}}
		row := `{"pipeline":"gitops-z-stream","pipelineRun":"rc-1-2-3-1-run",` + tc.fields + `}`
		if _, err := importResults(strings.NewReader(row), builds); err != nil {
			t.Fatal(err)
		}
		if got := builds[0].Attempts[0].FailureHeadline(); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.fields, got, tc.want)
		}
	}
}

func TestShippedBaselineFromManifest(t *testing.T) {
	repo, rev := releaseFixture(t, "v1.2.3-10", "sources: [{path: sources/dex, ref: stable}]")
	path := filepath.Join(t.TempDir(), "pins.json")
	if err := os.WriteFile(path, []byte(fmt.Sprintf(`[{"id":"1.2.3-10","revision":%q,"shippedBaseline":"1.2.2-6"}]`, rev)), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := loadHistory(path, repo, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := db.byVersion["1.2.3"][0].ShippedBaseline; got != "1.2.2-6" {
		t.Fatalf("shipped baseline = %q", got)
	}
}
