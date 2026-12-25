package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Known failures come from known-failures.yaml in catalog-results, the same hand-kept list
// the test pipeline reads. The matching rules follow classify-failures.py in the catalog
// repo, with one difference: an entry's expiry is compared with the day the run finished, not
// with today. Otherwise every old run would turn red again the day an entry expires.

// oneOrMany accepts `x` and `[x, y]`, as the pipeline's reader does.
type oneOrMany []string

func (o *oneOrMany) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag != "!!null" {
			*o = oneOrMany{n.Value}
		}
		return nil
	case yaml.SequenceNode:
		for _, c := range n.Content {
			if c.Kind != yaml.ScalarNode {
				return fmt.Errorf("line %d: expected a plain value", c.Line)
			}
			*o = append(*o, c.Value)
		}
		return nil
	}
	return fmt.Errorf("line %d: expected a value or a list", n.Line)
}

type knownFailure struct {
	Test     string    `yaml:"test"`
	Pattern  string    `yaml:"pattern"`
	Suite    oneOrMany `yaml:"suite"`
	Channels oneOrMany `yaml:"channels"`
	OCP      oneOrMany `yaml:"ocp"`
	FIPS     string    `yaml:"fips"`
	Reason   string    `yaml:"reason"`
	Link     string    `yaml:"link"`
	Expires  string    `yaml:"expires"`
	match    *regexp.Regexp
}

// knownList is nil when no list was configured; then nothing is classified. A list that
// could not be read is not nil: it explains nothing and says so on the page.
type knownList struct {
	entries []knownFailure
	Problem string
}

// loadKnownFailures never fails the load: a typo in the list must not take the results
// down with it. An entry that cannot be used explains nothing, so its failures stay loud.
func loadKnownFailures(path string) *knownList {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = errors.New("file not found")
		}
		return &knownList{Problem: err.Error()}
	}
	return parseKnownFailures(data)
}

func parseKnownFailures(data []byte) *knownList {
	var file struct {
		KnownFailures []yaml.Node `yaml:"knownFailures"`
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		return &knownList{Problem: err.Error()}
	}
	list := &knownList{}
	var bad []string
	for _, node := range file.KnownFailures {
		var k knownFailure
		err := node.Decode(&k)
		if err == nil {
			switch {
			case strings.TrimSpace(k.Reason) == "":
				err = errors.New("no reason")
			case k.Test == "" && k.Pattern == "" && len(k.Suite) == 0:
				err = errors.New("no test, pattern or suite")
			case k.Test == "" && k.Pattern != "":
				k.match, err = regexp.Compile(k.Pattern)
			}
		}
		if err == nil && k.Expires != "" {
			_, err = time.Parse(time.DateOnly, k.Expires)
		}
		if err != nil {
			bad = append(bad, fmt.Sprintf("line %d: %v", node.Line, err))
			continue
		}
		k.FIPS = strings.ToLower(k.FIPS)
		list.entries = append(list.entries, k)
	}
	if len(bad) > 0 {
		list.Problem = "ignored " + strings.Join(bad, "; ")
	}
	return list
}

func (k knownFailure) appliesTo(a Attempt) bool {
	// Timestamps are RFC 3339 in UTC, so the first ten characters are the day.
	if day := a.Timestamp; k.Expires != "" && (len(day) < 10 || k.Expires < day[:10]) {
		return false
	}
	allows := func(allowed oneOrMany, value string) bool {
		return len(allowed) == 0 || slices.Contains(allowed, value)
	}
	if len(k.Suite) > 0 && !slices.ContainsFunc(k.Suite, func(s string) bool {
		return strings.TrimSuffix(s, ".sh") == strings.TrimSuffix(a.Suite, ".sh")
	}) {
		return false
	}
	if !allows(k.Channels, a.Channel) || !allows(k.OCP, a.RequestedOCP) {
		return false
	}
	switch k.FIPS {
	case "":
		return true
	case "true":
		return a.FIPS == "enabled"
	case "false":
		return a.FIPS == "disabled"
	}
	return false
}

var kuttlID = regexp.MustCompile(`\b\d+-\d{3}_[A-Za-z0-9_-]+`)

func (k knownFailure) explains(name string) bool {
	switch {
	case k.Test != "":
		return k.Test == name || k.Test == kuttlID.FindString(name)
	case k.match != nil:
		return k.match.MatchString(name)
	}
	return true // the whole suite
}

// KnownGroup is the failures one entry explains.
type KnownGroup struct {
	Reason, Link string
	Tests        []string
}

// Verdict splits a failed attempt's failures. Unnamed counts failures the suite reported
// without a name; nothing can explain those, except an entry for the whole suite.
type Verdict struct {
	Known       []KnownGroup
	Unexplained []string
	Unnamed     int
}

func (v Verdict) KnownCount() int {
	n := 0
	for _, g := range v.Known {
		n += max(1, len(g.Tests))
	}
	return n
}
func (v Verdict) UnexplainedCount() int { return len(v.Unexplained) + v.Unnamed }

func (a Attempt) failed() bool { return a.FailureHeadline() != "" }

// classify returns nil when there is nothing to say: no list, or no failure.
func (l *knownList) classify(a Attempt) *Verdict {
	if l == nil || !a.failed() {
		return nil
	}
	var entries []knownFailure
	for _, k := range l.entries {
		if k.appliesTo(a) {
			entries = append(entries, k)
		}
	}
	var names []string
	for _, n := range a.FailedTests {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	v := &Verdict{}
	if len(names) == 0 {
		for _, k := range entries {
			if k.Test == "" && k.match == nil {
				v.Known = []KnownGroup{{Reason: k.Reason, Link: k.Link}}
				return v
			}
		}
		v.Unnamed = 1
		if n := reportedFailures(a); n > 1 {
			v.Unnamed = n
		}
		return v
	}
	groups := map[int]int{}
	for _, n := range names {
		i := slices.IndexFunc(entries, func(k knownFailure) bool { return k.explains(n) })
		if i < 0 {
			v.Unexplained = append(v.Unexplained, n)
			continue
		}
		g, ok := groups[i]
		if !ok {
			g = len(v.Known)
			groups[i] = g
			v.Known = append(v.Known, KnownGroup{Reason: entries[i].Reason, Link: entries[i].Link})
		}
		v.Known[g].Tests = append(v.Known[g].Tests, n)
	}
	v.Unnamed = max(0, reportedFailures(a)-len(names))
	return v
}

func reportedFailures(a Attempt) int {
	n := 0
	if a.TestsFailed != nil {
		n += *a.TestsFailed
	}
	if a.TestsErrors != nil {
		n += *a.TestsErrors
	}
	return n
}

// Ginkgo names carry the whole describe chain; the part from the test's number on is what
// people recognise. Some ids use a dash after the number (1-040-validate_...).
var testNumber = regexp.MustCompile(`\b\d+-\d{3}[_-][A-Za-z]`)

func shortTest(name string) string {
	if at := testNumber.FindStringIndex(name); at != nil {
		return name[at[0]:]
	}
	if _, rest, ok := strings.Cut(name, "[It] "); ok {
		return rest
	}
	return name
}

// Finding is one unexplained failure of the selected build, over all its attempts.
type Finding struct {
	Name, Suite string
	Where       []string // which runs it failed in
	Runs        int
	SeenIn      []string // earlier builds with the same failure, oldest first
}

type FailureSummary struct {
	Failed, KnownOnly int // attempts
	KnownFailures     int
	New, Recurring    []Finding
	Unnamed           []Finding // no test name, so nothing to compare or look up
}

type failureKey struct{ suite, name string }

const unnamedFailure = "Failed without naming a test"

// Shards move tests between scripts, so the two sequential shards count as one suite here.
func suiteFamily(s string) string {
	s = strings.TrimSuffix(s, ".sh")
	if strings.HasPrefix(s, "run-sequential-tests-shard") {
		return "run-sequential-tests"
	}
	return s
}

var runSuffix = regexp.MustCompile(`-[a-z0-9]{5}$`)

// runLabel is what a release-candidate run's name says about it, e.g. hcp-upgrade-ocp50.
func runLabel(run string) string {
	if at := resultRunPrefix.FindStringIndex(run); at != nil {
		return runSuffix.ReplaceAllString(run[at[1]:], "")
	}
	return run
}

type sighting struct{ build, timestamp string }

// indexFailures records where every named failure was seen, in every loaded build.
func (db *history) indexFailures() {
	db.seen = map[failureKey][]sighting{}
	for version, builds := range db.byVersion {
		for _, rc := range builds {
			id := fmt.Sprintf("%s-%d", version, rc.Number)
			for _, attempts := range rc.Results {
				for _, a := range attempts {
					if !a.failed() {
						continue
					}
					for _, n := range a.FailedTests {
						if n = strings.TrimSpace(n); n != "" {
							k := failureKey{suiteFamily(a.Suite), shortTest(n)}
							db.seen[k] = append(db.seen[k], sighting{id, a.Timestamp})
						}
					}
				}
			}
		}
	}
}

// summarize describes the selected build's attempts, which are the last cell of each row,
// after the scenario filters.
func (db *history) summarize(v *View) *FailureSummary {
	if db.known == nil {
		return nil
	}
	s := &FailureSummary{}
	found := map[failureKey]*Finding{}
	first := map[failureKey]string{}
	for _, row := range v.Rows {
		for _, a := range row.Cells[len(row.Cells)-1] {
			if a.Verdict == nil {
				continue
			}
			s.Failed++
			s.KnownFailures += a.Verdict.KnownCount()
			if a.Verdict.UnexplainedCount() == 0 {
				s.KnownOnly++
			}
			names := a.Verdict.Unexplained
			if a.Verdict.Unnamed > 0 {
				names = append(slices.Clone(names), unnamedFailure)
			}
			counted := map[failureKey]bool{}
			for _, n := range names {
				k := failureKey{suiteFamily(a.Suite), shortTest(n)}
				if counted[k] {
					continue
				}
				counted[k] = true
				f := found[k]
				if f == nil {
					f = &Finding{Name: k.name, Suite: k.suite}
					found[k], first[k] = f, a.Timestamp
				}
				first[k] = min(first[k], a.Timestamp)
				f.Runs++
				if where := runLabel(a.Run); !slices.Contains(f.Where, where) {
					f.Where = append(f.Where, where)
				}
			}
		}
	}
	current := fmt.Sprintf("%s-%d", v.Version, v.Selected)
	for k, f := range found {
		earliest := map[string]string{}
		for _, at := range db.seen[k] {
			if at.build != current && at.timestamp != "" && at.timestamp < first[k] {
				if t, ok := earliest[at.build]; !ok || at.timestamp < t {
					earliest[at.build] = at.timestamp
				}
			}
		}
		for b := range earliest {
			f.SeenIn = append(f.SeenIn, b)
		}
		slices.SortFunc(f.SeenIn, func(a, b string) int {
			return cmp.Or(cmp.Compare(earliest[a], earliest[b]), cmp.Compare(a, b))
		})
		switch {
		case k.name == unnamedFailure:
			s.Unnamed = append(s.Unnamed, *f)
		case len(f.SeenIn) == 0:
			s.New = append(s.New, *f)
		default:
			s.Recurring = append(s.Recurring, *f)
		}
	}
	for _, list := range [][]Finding{s.New, s.Recurring, s.Unnamed} {
		slices.SortFunc(list, func(a, b Finding) int {
			return cmp.Or(cmp.Compare(a.Suite, b.Suite), cmp.Compare(a.Name, b.Name))
		})
	}
	return s
}
