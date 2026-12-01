package main

var shard = Test{"Sequential shard 1", "Hive · 4.18 · FIPS"}

func demoHistory() *history {
	sanity := Test{"Sanity", "Hosted · 4.22 · clean"}
	rollouts := Test{"Rollouts", "Hosted · 4.22 · clean"}
	var builds []RC
	for n := 1; n <= 3; n++ {
		dex := Component{Version: "2.43.0", SourceURL: "https://github.com/dexidp/dex.git", Commit: "8e96058e71257eb0a32e1b0a42303094dea9d8fb", Digest: "demo-dex-a"}
		if n > 1 {
			dex = Component{Version: "2.43.1", SourceURL: "https://github.com/dexidp/dex.git", Commit: "6e602d3315ea09d0cdeef6b51e61f2fd4ae52502", Digest: "demo-dex-b"}
		}
		ro := Component{Version: "1.9.0", SourceURL: "https://github.com/rh-gitops-midstream/argo-rollouts.git", Commit: "53052f202eba02d651190fad7cc4b3e06b875af9", Digest: "demo-rollouts-a"}
		if n == 3 {
			ro.Digest = "demo-rollouts-b"
		}
		r := RC{Number: n, Components: map[string]Component{"Dex": dex, "Rollouts": ro}, Results: map[Test][]Attempt{sanity: {{Suite: "Sanity", Status: "Passed"}}, rollouts: {{Suite: "Rollouts", Status: "Failed", FailedTests: []string{"TestPause"}}}}}
		if n == 1 {
			r.Results[shard] = []Attempt{{Suite: shard.Suite, Status: "Passed"}}
		}
		if n == 3 {
			r.Results[rollouts] = []Attempt{{Suite: "Rollouts", Status: "Passed"}}
		}
		r.ShippedBaseline = "1.21.8-4"
		for k, aa := range r.Results {
			for i := range aa {
				a := &aa[i]
				a.OCP = "4.22"
				a.Cluster = "hcp"
				a.Arch = "amd64"
				a.Installation = "fresh"
				a.FIPS = "disabled"
				if k == shard {
					a.OCP = "4.18"
					a.FIPS = "enabled"
					a.Cluster = "hive"
				}
				a.CSV = "openshift-gitops-operator.v1.21.9"
				fail, errs, total := 0, 0, 24
				if a.Status == "Failed" {
					if n == 2 {
						a.FailedTests = append(a.FailedTests, "TestResume")
					}
					fail = len(a.FailedTests)
				}
				a.TestsFailed = &fail
				a.TestsErrors = &errs
				a.TestsTotal = &total
			}
		}
		builds = append(builds, r)
	}
	prior := builds[0]
	prior.Number = 4
	prior.ShippedBaseline = ""
	prior.Results = map[Test][]Attempt{}
	a := builds[0].Results[rollouts][0]
	a.Status = "Passed"
	a.FailedTests = nil
	z := 0
	a.TestsFailed = &z
	a.CSV = "openshift-gitops-operator.v1.21.8"
	prior.Results[rollouts] = []Attempt{a}
	return &history{byVersion: map[string][]RC{"1.21.9": builds, "1.21.8": {prior}}, versions: []string{"1.21.9", "1.21.8"}, sample: true}
}
