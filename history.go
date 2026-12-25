package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
)

type Component struct{ Version, Ref, SourceURL, Commit, Digest, GoVersion, BaseImage string }

func (c Component) CommitLink() string {
	u, e := url.Parse(c.SourceURL)
	if e != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || !releaseObjectID.MatchString(c.Commit) {
		return ""
	}
	return "https://github.com" + strings.TrimSuffix(u.EscapedPath(), ".git") + "/commit/" + c.Commit
}

type Attempt struct {
	LogTag                                                                              string
	Run, Suite, OCP, Profile, Cluster, Installation, Arch, FIPS, Status, CSV, Timestamp string
	Channel, RequestedOCP                                                               string
	PreviousSummary, ReleaseSummary                                                     string
	TestsFailed, TestsErrors, TestsTotal                                                *int
	FailedTests                                                                         []string
	Verdict                                                                             *Verdict
}
type RunInfo struct{ OCP, Profile, Cluster, CatalogImage, Installation, Arch, FIPS string }
type Build struct {
	ID, Revision, ShippedBaseline string
	ReadCSV                       bool
	Components                    map[string]Component
	Runs                          map[string]RunInfo
	Attempts                      []Attempt `json:"-"`
}
type history struct {
	reviewed           reviewedLogs
	byVersion          map[string][]RC
	versions           []string
	sample, hasResults bool
	unmatched          int
	known              *knownList
	seen               map[failureKey][]sighting
}

// classify sorts every loaded failure into known and unexplained.
func (db *history) classify(known *knownList) {
	db.known = known
	for _, builds := range db.byVersion {
		for _, rc := range builds {
			for _, attempts := range rc.Results {
				for i := range attempts {
					attempts[i].Verdict = known.classify(attempts[i])
				}
			}
		}
	}
	db.indexFailures()
}

func loadHistory(manifest, repo, results string) (*history, error) {
	var builds []Build
	if manifest != "" {
		data, e := os.ReadFile(manifest)
		if e != nil {
			return nil, e
		}
		if e = json.Unmarshal(data, &builds); e != nil {
			return nil, e
		}
		if len(builds) == 0 {
			return nil, fmt.Errorf("no build pins in manifest")
		}
		seen := map[string]bool{}
		for i := range builds {
			b := &builds[i]
			if seen[b.ID] {
				return nil, fmt.Errorf("duplicate build %s", b.ID)
			}
			seen[b.ID] = true
			if e := loadRelease(repo, b); e != nil {
				return nil, e
			}
		}
	}
	db := &history{byVersion: map[string][]RC{}}
	if results != "" {
		f, e := os.Open(results)
		if e != nil {
			return nil, e
		}
		defer f.Close()
		db.unmatched, e = ingestResults(f, &builds, manifest == "")
		if e != nil {
			return nil, e
		}
		db.hasResults = true
	}
	if len(builds) == 0 {
		return nil, fmt.Errorf("no build-addressed release results or release pins found")
	}
	for _, b := range builds {
		v, s, _ := strings.Cut(b.ID, "-")
		n, e := strconv.Atoi(s)
		if e != nil || strconv.Itoa(n) != s {
			return nil, fmt.Errorf("invalid RC suffix %s", s)
		}
		r := RC{Number: n, Revision: b.Revision, ShippedBaseline: b.ShippedBaseline, Components: b.Components, Results: map[Test][]Attempt{}}
		slices.SortStableFunc(b.Attempts, func(a, b Attempt) int { return cmp.Compare(a.Timestamp, b.Timestamp) })
		for _, a := range b.Attempts {
			a = scenario(a)
			key := Test{a.Suite, scenarioLabel(a)}
			r.Results[key] = append(r.Results[key], a)
		}
		db.byVersion[v] = append(db.byVersion[v], r)
	}
	for v, builds := range db.byVersion {
		db.versions = append(db.versions, v)
		slices.SortFunc(builds, func(a, b RC) int { return cmp.Compare(a.Number, b.Number) })
	}
	slices.SortFunc(db.versions, func(a, b string) int {
		aa, bb := strings.Split(a, "."), strings.Split(b, ".")
		for i := 0; i < 3; i++ {
			if d := cmp.Compare(len(bb[i]), len(aa[i])); d != 0 {
				return d
			}
			if d := cmp.Compare(bb[i], aa[i]); d != 0 {
				return d
			}
		}
		return 0
	})
	return db, nil
}
