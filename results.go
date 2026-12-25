package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Only a leading, fully delimited build ID identifies a build. In particular,
// rc-1-2-3-10- must not match 1.2.3-1, and installedCSV is not provenance.
var resultRunPrefix = regexp.MustCompile(`^rc-([0-9]+)-([0-9]+)-([0-9]+)-([0-9]+)-`)

// Older, build-addressed launchers use the same four numeric fields, followed
// by an explicit OCP configuration. Channel-only scenario names are not joins.
var legacyRunPrefix = regexp.MustCompile(`^(?:gitops|nightly|hub2b|sno-ginkgo)-([0-9]+)-([0-9]+)-([0-9]+)-([0-9]+)-(?:upgrade-)?ocp[0-9]+-`)

func intendedBuild(run string) string {
	for _, p := range []*regexp.Regexp{resultRunPrefix, legacyRunPrefix} {
		if m := p.FindStringSubmatch(run); m != nil {
			return m[1] + "." + m[2] + "." + m[3] + "-" + m[4]
		}
	}
	return ""
}

type resultRecord struct {
	LogsArtifact string   `json:"logsArtifact"`
	PipelineRun  string   `json:"pipelineRun"`
	TestScript   string   `json:"testScript"`
	Status       string   `json:"status"`
	Timestamp    string   `json:"timestamp"`
	InstalledCSV string   `json:"installedCSV"`
	Channel      string   `json:"operatorChannel"`
	FailedTests  []string `json:"failedTests"`
	TestsFailed  *int     `json:"testsFailed"`
	TestsErrors  *int     `json:"testsErrors"`
	TestsTotal   *int     `json:"testsTotal"`
	resultEnvironment
	Config json.RawMessage `json:"config"`
}

type resultEnvironment struct {
	ResolvedOpenshiftVersion string          `json:"resolvedOpenshiftVersion"`
	OpenshiftVersion         string          `json:"openshiftVersion"`
	Architecture             string          `json:"architecture"`
	ClusterSource            string          `json:"clusterSource"`
	Installation             string          `json:"installation"`
	FIPS                     json.RawMessage `json:"fipsEnabled"`
	Upgrade                  json.RawMessage `json:"upgrade"`
	Profile                  string          `json:"profile"`
	Cluster                  string          `json:"cluster"`
}

// A failed pipeline need not have run any tests. Report the individual JUnit
// counters as published; a name list alone is not a complete count.
func (a Attempt) FailureHeadline() string {
	switch strings.ToLower(strings.TrimSpace(a.Status)) {
	case "fail", "failed", "failure", "error":
	default:
		return ""
	}
	var parts []string
	if a.TestsFailed != nil {
		parts = append(parts, fmt.Sprintf("%d failed", *a.TestsFailed))
	} else {
		names := map[string]bool{}
		for _, name := range a.FailedTests {
			if name = strings.TrimSpace(name); name != "" {
				names[name] = true
			}
		}
		if len(names) > 0 {
			parts = append(parts, counted(len(names), "named failure"))
		} else {
			parts = append(parts, "Failure count not recorded")
		}
	}
	if a.TestsErrors != nil {
		parts = append(parts, counted(*a.TestsErrors, "error"))
	}
	if a.TestsTotal != nil {
		parts = append(parts, fmt.Sprintf("%d total", *a.TestsTotal))
	}
	return strings.Join(parts, " · ")
}

func counted(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

func firstResultValue(values ...string) string {
	for _, s := range values {
		if s != "" {
			return s
		}
	}
	return ""
}

// Publishers may serialize these flags as strings or booleans. Unknown is
// distinct from false: incomplete evidence must not imply a default profile.
func resultFlag(v json.RawMessage) (value, known bool) {
	switch string(v) {
	case `true`, `"true"`:
		return true, true
	case `false`, `"false"`:
		return false, true
	}
	return false, false
}

// Derive the legacy display profile only from the final, known dimensions.
// A partial flag or a publisher-specific label cannot establish a default.
func resultProfile(installation, fips string) string {
	switch {
	case installation == "upgrade" && fips == "enabled":
		return "fips-upgrade"
	case installation == "fresh" && fips == "enabled":
		return "fips"
	case installation == "upgrade" && fips == "disabled":
		return "upgrade"
	case installation == "fresh" && fips == "disabled":
		return "default"
	default:
		return ""
	}
}

func flagLabel(raw json.RawMessage, on, off string) string {
	value, known := resultFlag(raw)
	if !known {
		return ""
	}
	if value {
		return on
	}
	return off
}

// A config string is a profile label, not proof of any individual dimension.
// For structured config, explicit top-level row fields take precedence.
func (r resultRecord) environment() (resultEnvironment, error) {
	var config resultEnvironment
	if len(r.Config) > 0 && r.Config[0] == '"' {
		if err := json.Unmarshal(r.Config, &config.Profile); err != nil {
			return config, err
		}
	} else if len(r.Config) > 0 {
		if err := json.Unmarshal(r.Config, &config); err != nil {
			return config, err
		}
	}
	env := r.resultEnvironment
	env.ResolvedOpenshiftVersion = firstResultValue(env.ResolvedOpenshiftVersion, config.ResolvedOpenshiftVersion)
	env.OpenshiftVersion = firstResultValue(env.OpenshiftVersion, config.OpenshiftVersion)
	env.Profile = firstResultValue(env.Profile, config.Profile)
	env.Architecture = firstResultValue(env.Architecture, config.Architecture)
	env.Cluster = firstResultValue(env.Cluster, env.ClusterSource, config.Cluster, config.ClusterSource)
	env.Installation = firstResultValue(env.Installation, config.Installation)
	if _, ok := resultFlag(env.Upgrade); !ok {
		env.Upgrade = config.Upgrade
	}
	if _, ok := resultFlag(env.FIPS); !ok {
		env.FIPS = config.FIPS
	}
	return env, nil
}

// importResults reads the publisher's results.jsonl stream. Unmatched counts
// eligible rows only. Commit the additions together, so a bad line late in a
// file cannot leave evidence behind that would be duplicated on retry.
func importResults(r io.Reader, builds []Build) (unmatched int, err error) {
	return ingestResults(r, &builds, false)
}
func ingestResults(r io.Reader, target *[]Build, discover bool) (unmatched int, err error) {
	builds := *target
	byID, byRun := map[string][]int{}, map[string][]int{}
	for i, b := range builds {
		byID[b.ID] = append(byID[b.ID], i)
		for run := range b.Runs {
			if run != "" {
				byRun[run] = append(byRun[run], i)
			}
		}
	}
	pending := make([][]Attempt, len(builds))
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	line := 0
	for scanner.Scan() {
		line++
		data := bytes.TrimSpace(scanner.Bytes())
		if len(data) == 0 {
			continue
		}
		var header struct {
			Pipeline string `json:"pipeline"`
		}
		if err := json.Unmarshal(data, &header); err != nil {
			return unmatched, fmt.Errorf("results line %d: %w", line, err)
		}
		if header.Pipeline != "gitops-z-stream" {
			continue
		}
		var row resultRecord
		if err := json.Unmarshal(data, &row); err != nil {
			return unmatched, fmt.Errorf("results line %d: %w", line, err)
		}
		explicit := byRun[row.PipelineRun]
		var prefix []int
		if id := intendedBuild(row.PipelineRun); id != "" {
			if discover && len(byID[id]) == 0 {
				byID[id] = []int{len(builds)}
				builds = append(builds, Build{ID: id})
				pending = append(pending, nil)
			}
			prefix = byID[id]
		}
		if len(explicit) > 1 || len(prefix) > 1 || (len(explicit) == 1 && len(prefix) == 1 && explicit[0] != prefix[0]) {
			return unmatched, fmt.Errorf("results line %d: ambiguous build for run %q", line, row.PipelineRun)
		}
		match := explicit
		if len(match) == 0 {
			match = prefix
		}
		if len(match) == 0 {
			unmatched++
			continue
		}
		i := match[0]
		meta := builds[i].Runs[row.PipelineRun]
		env, err := row.environment()
		if err != nil {
			return unmatched, fmt.Errorf("results line %d config: %w", line, err)
		}
		profile := firstResultValue(env.Profile, meta.Profile)
		var profileInstall, profileFIPS string
		switch strings.ToLower(profile) {
		case "clean", "default", "fresh":
			profileInstall = "fresh"
		case "upgrade":
			profileInstall = "upgrade"
		case "fips":
			profileInstall = "fresh"
			profileFIPS = "enabled"
		case "fips-upgrade":
			profileInstall = "upgrade"
			profileFIPS = "enabled"
		}
		installation := firstResultValue(flagLabel(env.Upgrade, "upgrade", "fresh"), env.Installation, meta.Installation, profileInstall)
		fips := firstResultValue(flagLabel(env.FIPS, "enabled", "disabled"), meta.FIPS, profileFIPS)
		pending[i] = append(pending[i], Attempt{
			Run: row.PipelineRun, Suite: row.TestScript, Status: row.Status,
			LogTag: recordedTag(row.LogsArtifact, row.PipelineRun),
			CSV:    row.InstalledCSV, Timestamp: row.Timestamp, FailedTests: row.FailedTests,
			OCP:          firstResultValue(env.ResolvedOpenshiftVersion, meta.OCP, env.OpenshiftVersion),
			Profile:      firstResultValue(meta.Profile, env.Profile, resultProfile(installation, fips)),
			Cluster:      firstResultValue(env.Cluster, meta.Cluster),
			Arch:         firstResultValue(env.Architecture, meta.Arch),
			Installation: installation,
			FIPS:         fips,
			Channel:      row.Channel,
			RequestedOCP: env.OpenshiftVersion,
			TestsFailed:  row.TestsFailed, TestsErrors: row.TestsErrors, TestsTotal: row.TestsTotal,
		})
	}
	if err := scanner.Err(); err != nil {
		return unmatched, fmt.Errorf("reading results line %d: %w", line+1, err)
	}
	for i := range builds {
		builds[i].Attempts = append(builds[i].Attempts, pending[i]...)
	}
	*target = builds
	return unmatched, nil
}
