package main

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Infer requested settings ONLY from the documented nightly naming convention.
// Keep these distinct from observed values all the way through the UI.
var nightlyScenario = regexp.MustCompile(`^nightly-\d+-\d+-\d+-\d+-(upgrade-)?ocp\d+(-fips)?-[a-z0-9]+$`)

func scenario(a Attempt) Attempt {
	if m := nightlyScenario.FindStringSubmatch(a.Run); m != nil {
		if a.Installation == "" {
			a.Installation = "fresh (requested)"
			if m[1] != "" {
				a.Installation = "upgrade (requested)"
			}
		}
		if a.FIPS == "" {
			a.FIPS = "disabled (requested)"
			if m[2] != "" {
				a.FIPS = "enabled (requested)"
			}
		}
	}
	return a
}
func scenarioLabel(a Attempt) string {
	return strings.Join([]string{firstResultValue(a.OCP, "OCP unknown"), firstResultValue(a.Cluster, "cluster unknown"), firstResultValue(a.Installation, "installation unknown"), firstResultValue(a.Arch, "arch unknown"), "FIPS: " + firstResultValue(a.FIPS, "unknown")}, " · ")
}

type Facet struct {
	Param, Label      string
	Selected, Options []string
}

func (f Facet) Checked(value string) bool { return slices.Contains(f.Selected, value) }
func selections(q url.Values, k string) []string {
	var values []string
	for _, val := range q[k] {
		if val != "" {
			values = append(values, val)
		}
	}
	slices.Sort(values)
	return slices.Compact(values)
}
func scenarioValues(a Attempt) []string {
	return []string{a.OCP, a.Cluster, a.Installation, a.Arch, a.FIPS}
}
func eligible(rc RC, version string) []Attempt {
	var out []Attempt
	for _, attempts := range rc.Results {
		for _, a := range attempts {
			if a.CSV == "openshift-gitops-operator.v"+version {
				out = append(out, a)
			}
		}
	}
	return out
}
func (db *history) shipped(id string) ([]Attempt, bool) {
	ver, n, ok := strings.Cut(id, "-")
	if !ok {
		return nil, false
	}
	for _, r := range db.byVersion[ver] {
		if strconv.Itoa(r.Number) == n {
			return eligible(r, ver), true
		}
	}
	return nil, false
}
func (db *history) prepareEvidence(v *View, q url.Values) {
	v.Filters = []Facet{{Param: "ocp", Label: "OpenShift"}, {Param: "cluster", Label: "Cluster type"}, {Param: "installation", Label: "Installation"}, {Param: "arch", Label: "Architecture"}, {Param: "fips", Label: "FIPS"}}
	for i := range v.Filters {
		v.Filters[i].Selected = selections(q, v.Filters[i].Param)
	}
	previous := make([][]Attempt, len(v.Columns))
	shipped := make([][]Attempt, len(v.Columns))
	loaded := make([]bool, len(v.Columns))
	for i := range v.Columns {
		if i > 0 {
			previous[i] = eligible(v.Builds[i-1], v.Version)
		}
		shipped[i], loaded[i] = db.shipped(v.Builds[i].ShippedBaseline)
	}
	var visible []Row
	for _, row := range v.Rows {
		matches := 0
		for i, cell := range row.Cells {
			var filtered []Attempt
			for _, a := range cell {
				include := true
				for j, val := range scenarioValues(a) {
					f := &v.Filters[j]
					val = firstResultValue(val, "Unknown")
					if !slices.Contains(f.Options, val) {
						f.Options = append(f.Options, val)
					}
					if len(f.Selected) > 0 && !f.Checked(val) {
						include = false
					}
				}
				if !include {
					continue
				}
				if a.FailureHeadline() != "" {
					report := func(bs []Attempt) string {
						if a.CSV != "openshift-gitops-operator.v"+v.Version {
							return "Not comparable: installed CSV missing or different"
						}
						return compareEvidence(a, bs, true)
					}
					a.PreviousSummary = "No earlier loaded RC"
					if i > 0 {
						a.PreviousSummary = fmt.Sprintf("RC-%d: %s", v.Columns[i-1].Number, report(previous[i]))
					}
					a.ReleaseSummary = "Shipped build not identified"
					if id := v.Builds[i].ShippedBaseline; id != "" {
						a.ReleaseSummary = id + ": results not loaded"
						if loaded[i] {
							a.ReleaseSummary = id + ": " + report(shipped[i])
						}
					}
				}
				filtered = append(filtered, a)
				matches++
			}
			row.Cells[i] = filtered
		}
		if matches > 0 {
			visible = append(visible, row)
			v.ShownAttempts += matches
		}
	}
	v.Rows = visible
	for i := range v.Filters {
		f := &v.Filters[i]
		for _, val := range f.Selected {
			if !slices.Contains(f.Options, val) {
				f.Options = append(f.Options, val)
			}
		}
		slices.Sort(f.Options)
	}
}

// Build complete URLs so html/template escapes each link exactly once.
func facetQuery(q url.Values) string {
	out := url.Values{}
	for _, k := range []string{"ocp", "cluster", "installation", "arch", "fips"} {
		out[k] = selections(q, k)
	}
	return out.Encode()
}
func (v View) NavURL(rc int, tab string, base int) string {
	q, _ := url.ParseQuery(v.FilterQuery)
	q.Set("version", v.Version)
	q.Set("rc", strconv.Itoa(rc))
	q.Set("tab", tab)
	if base >= 0 {
		q.Set("from", strconv.Itoa(base))
	}
	return "?" + q.Encode()
}

func (v View) FilterParams() url.Values { q, _ := url.ParseQuery(v.FilterQuery); return q }
