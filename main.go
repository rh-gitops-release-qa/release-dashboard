package main

import (
	"embed"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed page.html logs.html reader.html clusters.html install.html dashboard.css filters.js reader.js reader.css traceability.html
var assets embed.FS
var page = template.Must(template.ParseFS(assets, "page.html"))

type Test struct{ Suite, Environment string }
type RC struct {
	Number                    int
	Revision, ShippedBaseline string
	Components                map[string]Component
	Results                   map[Test][]Attempt
}
type Row struct {
	Test  Test
	Cells [][]Attempt
}
type Delta struct {
	Name          string
	Before, After Component
}
type Column struct {
	Number   int
	Summary  string
	Deltas   []Delta
	Previous int
}

func (c Column) GapCount() int {
	n := 0
	for _, d := range c.Deltas {
		if !d.Changed() {
			n++
		}
	}
	return n
}

type View struct {
	Selected, Base         int
	Builds                 []RC
	Columns                []Column
	Rows                   []Row
	Changes                []Delta
	Snapshot               map[string]Component
	Version, Revision, Tab string
	Versions               []string
	Sample, HasResults     bool
	FilterQuery            string
	Filters                []Facet
	ShownAttempts          int
	Unmatched              int
	Failures               *FailureSummary
	KnownProblem           string
}

func diff(a, b RC) []Delta {
	names := map[string]bool{}
	for n := range a.Components {
		names[n] = true
	}
	for n := range b.Components {
		names[n] = true
	}
	keys := []string{}
	for n := range names {
		keys = append(keys, n)
	}
	slices.Sort(keys)
	var out []Delta
	for _, n := range keys {
		old, ok := a.Components[n]
		now, exists := b.Components[n]
		if ok != exists || old != now {
			out = append(out, Delta{n, old, now})
		}
	}
	return out
}

// Changed requires evidence on both sides. A missing inventory is not a rebuild.
func (d Delta) Changed() bool {
	return len(d.changedFields()) > 0
}
func (d Delta) Fields() string { return strings.Join(d.changedFields(), " · ") }
func (d Delta) VersionSummary() string {
	pair := func(label, a, b string) string {
		if a == b {
			return label + " " + a + " (unchanged)"
		}
		if a == "" {
			a = "not recorded"
		}
		if b == "" {
			b = "not recorded"
		}
		return label + " " + a + " → " + b
	}
	if d.Before.Version != "" || d.After.Version != "" {
		return pair("Version", d.Before.Version, d.After.Version)
	}
	if d.Before.Ref != "" || d.After.Ref != "" {
		return "Version not recorded · " + pair("Source ref", d.Before.Ref, d.After.Ref)
	}
	return "Version not recorded"
}
func (d Delta) changedFields() []string {
	a, b := d.Before, d.After
	var changed []string
	for _, f := range [][3]string{{"Version", a.Version, b.Version}, {"Source ref", a.Ref, b.Ref}, {"Repository", a.SourceURL, b.SourceURL}, {"Source commit", a.Commit, b.Commit}, {"Image digest", a.Digest, b.Digest}, {"Go version", a.GoVersion, b.GoVersion}, {"Base image", a.BaseImage, b.BaseImage}} {
		if f[1] != "" && f[2] != "" && f[1] != f[2] {
			changed = append(changed, f[0])
		}
	}
	return changed
}
func makeView(builds []RC, selected, base int) View {
	rc := builds[selected]
	v := View{Selected: rc.Number, Base: -1, Builds: builds, Snapshot: rc.Components}
	seen := map[Test]bool{}
	for i, r := range builds[:selected+1] {
		col := Column{Number: r.Number, Previous: -1, Summary: "First loaded RC"}
		if i > 0 {
			col.Previous = builds[i-1].Number
			col.Deltas = diff(builds[i-1], r)
			col.Summary = "No recorded change"
		}
		if len(r.Components) == 0 {
			col.Summary = "Component metadata not loaded"
		}
		v.Columns = append(v.Columns, col)
		for t := range r.Results {
			seen[t] = true
		}
	}
	for t := range seen {
		row := Row{Test: t}
		for _, r := range builds[:selected+1] {
			row.Cells = append(row.Cells, r.Results[t])
		}
		v.Rows = append(v.Rows, row)
	}
	slices.SortFunc(v.Rows, func(a, b Row) int {
		if c := strings.Compare(a.Test.Suite, b.Test.Suite); c != 0 {
			return c
		}
		return strings.Compare(a.Test.Environment, b.Test.Environment)
	})
	if base >= 0 {
		v.Base = builds[base].Number
		v.Changes = diff(builds[base], rc)
		slices.SortStableFunc(v.Changes, func(a, b Delta) int {
			if a.Changed() == b.Changed() {
				return 0
			}
			if a.Changed() {
				return -1
			}
			return 1
		})
	}
	return v
}

func (db *history) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/assets/reader.css" || r.URL.Path == "/assets/reader.js" {
		http.ServeFileFS(w, r, assets, strings.TrimPrefix(r.URL.Path, "/assets/"))
		return
	}
	if r.URL.Path == "/assets/filters.js" {
		http.ServeFileFS(w, r, assets, "filters.js")
		return
	}
	if r.URL.Path == "/assets/dashboard.css" {
		http.ServeFileFS(w, r, assets, "dashboard.css")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/logs/") {
		db.serveLog(w, r, fetchLogArchive)
		return
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Read only", 405)
		return
	}
	q := r.URL.Query()
	version := q.Get("version")
	if version == "" {
		version = db.versions[0]
	}
	builds := db.byVersion[version]
	if len(builds) == 0 {
		http.Error(w, "Unknown version", 404)
		return
	}
	index := func(s string) int {
		n, e := strconv.Atoi(s)
		if e != nil {
			return -1
		}
		return slices.IndexFunc(builds, func(b RC) bool { return b.Number == n })
	}
	selected := len(builds) - 1
	if s := q.Get("rc"); s != "" {
		selected = index(s)
	}
	if selected < 0 {
		http.Error(w, "Unknown RC", 400)
		return
	}
	base := selected - 1
	if s := q.Get("from"); s != "" {
		base = index(s)
		if base < 0 || base >= selected {
			http.Error(w, "Choose an earlier comparison RC", 400)
			return
		}
	}
	v := makeView(builds, selected, base)
	v.Tab = q.Get("tab")
	if v.Tab == "" {
		v.Tab = "tests"
		if q.Has("from") {
			v.Tab = "changes"
		}
	} // Previously shared comparison URLs have no tab parameter.
	switch v.Tab {
	case "tests", "changes", "inventory":
	default:
		http.Error(w, "Unknown view", 400)
		return
	}
	v.FilterQuery = facetQuery(q)
	v.Version = version
	if v.Tab == "tests" {
		db.prepareEvidence(&v, q)
		v.Failures = db.summarize(&v)
		if db.known != nil {
			v.KnownProblem = db.known.Problem
		}
	}
	v.Revision = builds[selected].Revision
	v.Versions = db.versions
	v.Sample = db.sample
	v.HasResults = db.hasResults
	v.Unmatched = db.unmatched
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if err := page.ExecuteTemplate(w, "page.html", v); err != nil {
		log.Print(err)
	}
}

// Serve private results only to the hosts we advertise: loopback, plus any hostname
// named with -allow-host, which a deployment sets to its Route behind the login proxy.
// Browser requests carrying any other Host (DNS rebinding, a stray Route) are refused.
func localDashboard(h http.Handler, allowed ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if v, _, err := net.SplitHostPort(host); err == nil {
			host = v
		}
		if host != "127.0.0.1" && host != "localhost" && host != "::1" && !slices.Contains(allowed, strings.ToLower(host)) {
			http.Error(w, "Local dashboard only", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}
func main() {
	manifest := flag.String("manifest", "", "JSON list of pinned release builds (default: synthetic demo)")
	repo := flag.String("release-repo", "../release", "local release Git checkout")
	rows := flag.String("results", "", "optional private results.jsonl path")
	knownPath := flag.String("known-failures", "", "known-failures.yaml from catalog-results: sorts failures into known and unexplained (default: not sorted)")
	port := flag.Uint("port", 8080, "loopback HTTP port")
	listen := flag.String("listen", "", "address to listen on instead of loopback, e.g. :8080; requires -allow-host")
	var hosts []string
	flag.Func("allow-host", "hostname served besides loopback, e.g. the Route behind the login proxy (repeatable)", func(value string) error {
		if value == "" || strings.ContainsAny(value, ":/ ") {
			return fmt.Errorf("expected a bare hostname")
		}
		hosts = append(hosts, strings.ToLower(value))
		return nil
	})
	clusterView := flag.Bool("clusters", false, "serve /clusters from the hub API, as this pod's service account")
	trustUser := flag.Bool("trust-forwarded-user", false, "take the signed-in user from X-Forwarded-User; only behind oauth-proxy, which overwrites it")
	reload := flag.Duration("reload", 0, "re-read -manifest and -results this often, keeping the last good snapshot on error (0 = never)")
	ship := map[string]string{}
	flag.Func("shipped", "trusted previous shipped build for version, e.g. x.y.z=x.y.previous-n (repeatable)", func(value string) error {
		ver, id, ok := strings.Cut(value, "=")
		if !ok || !releaseBuildID.MatchString(ver+"-0") || !releaseBuildID.MatchString(id) || strings.HasPrefix(id, ver+"-") {
			return fmt.Errorf("expected version=previous-shipped-build")
		}
		ship[ver] = id
		return nil
	})
	reviewed := flag.String("reviewed-logs", "", "optional digest manifest of explicitly reviewed, sanitized private text exports")
	traceData := flag.String("traceability-data", "", "serve /traceability from this JSON file (catalog-results traceability/data.json), re-read when it changes; default: the embedded snapshot")
	commentsDB := flag.String("traceability-comments", "", "SQLite file for comments on /traceability features; needs -traceability-data (default: comments off)")
	var traceAdmins []string
	flag.Func("traceability-admin", "user who may mark any traceability comment handled (repeatable)", func(value string) error {
		if value == "" {
			return fmt.Errorf("expected a user name")
		}
		traceAdmins = append(traceAdmins, value)
		return nil
	})
	flag.Parse()
	addr := "127.0.0.1:" + strconv.FormatUint(uint64(*port), 10)
	if *listen != "" {
		// Off loopback, the Host check is the only thing tying requests to the proxy's Route.
		if len(hosts) == 0 {
			log.Fatal("-listen needs at least one -allow-host")
		}
		addr = *listen
	}
	load := func() (*history, error) {
		db := demoHistory()
		if *manifest != "" || *rows != "" {
			var err error
			if db, err = loadHistory(*manifest, *repo, *rows); err != nil {
				return nil, err
			}
		}
		if *knownPath != "" {
			known := loadKnownFailures(*knownPath)
			if known.Problem != "" {
				log.Printf("known failures: %s", known.Problem)
			}
			db.classify(known)
		}
		for ver, id := range ship {
			if len(db.byVersion[ver]) == 0 {
				return nil, fmt.Errorf("version %s not loaded", ver)
			}
			for i := range db.byVersion[ver] {
				db.byVersion[ver][i].ShippedBaseline = id
			}
		}
		if *reviewed != "" {
			p, err := readPins(*reviewed)
			if err != nil {
				return nil, err
			}
			db.reviewed = p
		}
		return db, nil
	}
	snap, err := newSnapshot(load)
	if err != nil {
		log.Fatal(err)
	}
	if *reload > 0 {
		go snap.every(*reload)
	}
	cl := &clusters{trustUser: *trustUser, hosts: hosts, now: time.Now}
	if *clusterView {
		if cl.api, err = inClusterAPI(); err != nil {
			log.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	mux.Handle("/clusters", cl)
	mux.Handle("/clusters/", cl)
	tr := &traceability{dataPath: *traceData, trustUser: *trustUser, admins: traceAdmins, hosts: hosts}
	if *commentsDB != "" {
		if *traceData == "" {
			log.Fatal("-traceability-comments needs -traceability-data")
		}
		if tr.store, err = openCommentStore(*commentsDB); err != nil {
			log.Fatal(err)
		}
	}
	mux.Handle("/traceability", tr)
	mux.Handle("/traceability/", tr)
	mux.Handle("/", snap)
	log.Printf("Release dashboard: http://%s", addr)
	log.Fatal((&http.Server{Addr: addr, Handler: localDashboard(mux, hosts...), ReadHeaderTimeout: 5 * time.Second}).ListenAndServe())
}
