package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHub answers the few hub API calls the cluster view makes and records writes.
type fakeHub struct {
	mu      sync.Mutex
	created []claimObj
	deleted []string
}

var hubNow = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

const fakeLists = `{
"/apis/hive.openshift.io/v1/clusterpools": {"items":[
  {"metadata":{"name":"aws-422","namespace":"hive-pool-aws-422"},"spec":{"size":0,"maxSize":4,"imageSetRef":{"name":"openshift-v4.22.12"},"platform":{"aws":{"region":"us-east-1"}}}}]},
"/apis/hive.openshift.io/v1/clusterclaims": {"items":[
  {"metadata":{"name":"adam-abc123","namespace":"hive-pool-aws-422","creationTimestamp":"2026-12-03T11:00:00Z","labels":{"release-dashboard/created-by":"release-dashboard","release-dashboard/owner":"adam"}},
   "spec":{"clusterPoolName":"aws-422","namespace":"aws-422-x1","lifetime":"4h","subjects":[{"kind":"User","name":"adam"}]}},
  {"metadata":{"name":"rc-run","namespace":"hive-pool-aws-422","creationTimestamp":"2026-12-03T10:00:00Z","labels":{"hive-ops/pipelinerun":"rc-1-23-0-1-hive-ocp422-abcde"}},
   "spec":{"clusterPoolName":"aws-422","namespace":"aws-422-x2","subjects":[{"kind":"Group","name":"system:authenticated:oauth"}]}},
  {"metadata":{"name":"other-def456","namespace":"hive-pool-aws-422","creationTimestamp":"2026-12-03T11:30:00Z","labels":{"release-dashboard/created-by":"release-dashboard","release-dashboard/owner":"other"}},
   "spec":{"clusterPoolName":"aws-422","lifetime":"2h","subjects":[{"kind":"User","name":"other"}]}}]},
"/apis/hive.openshift.io/v1/clusterdeployments": {"items":[
  {"metadata":{"name":"aws-422-x1","namespace":"aws-422-x1"},"spec":{"installed":true,"clusterPoolRef":{"namespace":"hive-pool-aws-422","poolName":"aws-422","claimName":"adam-abc123"},"clusterMetadata":{"adminKubeconfigSecretRef":{"name":"aws-422-x1-admin-kubeconfig"}}},"status":{"powerState":"Running","webConsoleURL":"https://console.example"}},
  {"metadata":{"name":"aws-422-x2","namespace":"aws-422-x2"},"spec":{"installed":false,"clusterPoolRef":{"namespace":"hive-pool-aws-422","poolName":"aws-422","claimName":"rc-run"}}}]},
"/apis/coordination.k8s.io/v1/namespaces/hcp-slots/leases": {"items":[
  {"metadata":{"name":"slot-1"},"spec":{"holderIdentity":"rc-1-23-0-1-hcp-ocp50-z7l6k"}},{"metadata":{"name":"slot-2"},"spec":{}}]},
"/apis/hypershift.openshift.io/v1beta1/namespaces/hcp-slots/hostedclusters": {"items":[
  {"metadata":{"name":"slot-1"},"status":{"version":{"history":[{"version":"5.0.0"}]},"conditions":[{"type":"Available","status":"True"}]}}]}
}`

func (f *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var lists map[string]json.RawMessage
	if err := json.Unmarshal([]byte(fakeLists), &lists); err != nil {
		panic(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == "GET" && lists[r.URL.Path] != nil:
		w.Write(lists[r.URL.Path])
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/apis/hive.openshift.io/v1/namespaces/hive-pool-aws-422/clusterclaims/"):
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		var all list[claimObj]
		json.Unmarshal(lists["/apis/hive.openshift.io/v1/clusterclaims"], &all)
		for _, c := range all.Items {
			if c.Metadata.Name == name {
				json.NewEncoder(w).Encode(c)
				return
			}
		}
		http.Error(w, `{"message":"not found"}`, 404)
	case r.Method == "POST" && r.URL.Path == "/apis/hive.openshift.io/v1/namespaces/hive-pool-aws-422/clusterclaims":
		var c claimObj
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &c)
		f.created = append(f.created, c)
		w.WriteHeader(201)
		w.Write(body)
	case r.Method == "DELETE":
		f.deleted = append(f.deleted, r.URL.Path)
		w.Write([]byte(`{}`))
	default:
		http.Error(w, `{"message":"unexpected `+r.Method+` `+r.URL.Path+`"}`, 500)
	}
}

func newTestClusters(t *testing.T, trust bool) (*clusters, *fakeHub) {
	hub := &fakeHub{}
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	return &clusters{api: &kubeAPI{base: srv.URL, client: srv.Client()}, trustUser: trust, hosts: []string{"dash.example"}, now: func() time.Time { return hubNow }}, hub
}

func post(c http.Handler, path, user, origin string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "http://dash.example"+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if user != "" {
		r.Header.Set("X-Forwarded-User", user)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	c.ServeHTTP(w, r)
	return w
}

func TestClustersPage(t *testing.T) {
	c, _ := newTestClusters(t, true)
	r := httptest.NewRequest("GET", "/clusters", nil)
	r.Header.Set("X-Forwarded-User", "adam")
	w := httptest.NewRecorder()
	c.ServeHTTP(w, r)
	s := w.Body.String()
	for _, want := range []string{
		"Signed in as <strong>adam</strong>", "4.22.12", "AWS us-east-1", "2 of 4", "Installing <code>aws-422-x2</code>", `href="/clusters/install?namespace=aws-422-x2"`,
		"Pipeline <code>rc-1-23-0-1-hive-ocp422-abcde</code>", "Waiting for a cluster", "Ready",
		"3h", // 4h claim made an hour ago
		"oc extract -n aws-422-x1 secret/aws-422-x1-admin-kubeconfig --keys=kubeconfig",
		`action="/clusters/release"`, "rc-1-23-0-1-hcp-ocp50-z7l6k", "5.0.0", "Available",
		"You hold 1 claims", // not at the limit: a claim form is still there
	} {
		if want == "You hold 1 claims" {
			if strings.Contains(s, want) {
				t.Errorf("claim form hidden below the limit")
			}
			continue
		}
		if !strings.Contains(s, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Count(s, `action="/clusters/release"`) != 1 {
		t.Errorf("release offered for claims that are not the user's")
	}
	if strings.Count(s, "oc extract") != 1 {
		t.Errorf("kubeconfig command shown for someone else's claim")
	}
}

func TestClaimCreatesOwnedClaim(t *testing.T) {
	c, hub := newTestClusters(t, true)
	w := post(c, "/clusters/claim", "adam", "http://dash.example", url.Values{"namespace": {"hive-pool-aws-422"}, "pool": {"aws-422"}, "lifetime": {"8h"}})
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "done=") {
		t.Fatalf("claim: %d %s", w.Code, w.Header().Get("Location"))
	}
	if len(hub.created) != 1 {
		t.Fatalf("created %d claims", len(hub.created))
	}
	got := hub.created[0]
	if got.Spec.ClusterPoolName != "aws-422" || got.Spec.Lifetime != "8h" || got.Metadata.Labels[labelOwner] != "adam" ||
		got.Metadata.Labels[labelCreatedBy] != createdByValue || len(got.Spec.Subjects) != 1 ||
		got.Spec.Subjects[0] != (subject{APIGroup: "rbac.authorization.k8s.io", Kind: "User", Name: "adam"}) ||
		!strings.HasPrefix(got.Metadata.Name, "adam-") {
		t.Errorf("claim object: %+v", got)
	}
}

func TestClaimRefusals(t *testing.T) {
	form := url.Values{"namespace": {"hive-pool-aws-422"}, "pool": {"aws-422"}, "lifetime": {"4h"}}
	for name, tc := range map[string]struct {
		trust          bool
		user, origin   string
		form           url.Values
		code           int
		wantErrorQuery bool
	}{
		"no origin":         {true, "adam", "", form, 403, false},
		"cross-site":        {true, "adam", "https://evil.example", form, 403, false},
		"untrusted header":  {false, "adam", "http://dash.example", form, 403, false},
		"no user":           {true, "", "http://dash.example", form, 403, false},
		"lifetime too long": {true, "adam", "http://dash.example", url.Values{"namespace": {"hive-pool-aws-422"}, "pool": {"aws-422"}, "lifetime": {"24h"}}, 303, true},
		"unknown pool":      {true, "adam", "http://dash.example", url.Values{"namespace": {"hive"}, "pool": {"nope"}, "lifetime": {"4h"}}, 303, true},
	} {
		c, hub := newTestClusters(t, tc.trust)
		w := post(c, "/clusters/claim", tc.user, tc.origin, tc.form)
		if w.Code != tc.code || (tc.wantErrorQuery && !strings.Contains(w.Header().Get("Location"), "error=")) || len(hub.created) != 0 {
			t.Errorf("%s: %d %s, %d created", name, w.Code, w.Header().Get("Location"), len(hub.created))
		}
	}
}

func TestReleaseOnlyOwnDashboardClaims(t *testing.T) {
	for name, tc := range map[string]struct {
		user, claim string
		deleted     bool
	}{
		"own":            {"adam", "adam-abc123", true},
		"someone else's": {"adam", "other-def456", false},
		"pipeline's":     {"adam", "rc-run", false},
	} {
		c, hub := newTestClusters(t, true)
		w := post(c, "/clusters/release", tc.user, "http://dash.example", url.Values{"namespace": {"hive-pool-aws-422"}, "name": {tc.claim}})
		if w.Code != http.StatusSeeOther || (len(hub.deleted) == 1) != tc.deleted {
			t.Errorf("%s: %d %s, deleted %v", name, w.Code, w.Header().Get("Location"), hub.deleted)
		}
	}
}

func TestAgo(t *testing.T) {
	for d, want := range map[time.Duration]string{20 * time.Second: "<1m", 5 * time.Minute: "5m", 3 * time.Hour: "3h", 90 * time.Minute: "1h30m"} {
		if got := ago(d); got != want {
			t.Errorf("ago(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestClaimOriginChecks(t *testing.T) {
	form := url.Values{"namespace": {"hive-pool-aws-422"}, "pool": {"aws-422"}, "lifetime": {"4h"}}
	for name, tc := range map[string]struct {
		site, origin, host string
		ok                 bool
	}{
		// What a browser sends from our page behind oauth-proxy under no-referrer.
		"same-origin, Origin null":     {"same-origin", "null", "127.0.0.1:8080", true},
		"cross-site fetch metadata":    {"cross-site", "https://dash.example", "dash.example", false},
		"same-site, other subdomain":   {"same-site", "https://other.example", "dash.example", false},
		"no fetch metadata, our host":  {"", "https://dash.example", "127.0.0.1:8080", true},
		"no fetch metadata, elsewhere": {"", "https://evil.example", "dash.example", false},
		"nothing at all":               {"", "", "dash.example", false},
	} {
		c, hub := newTestClusters(t, true)
		r := httptest.NewRequest("POST", "/clusters/claim", strings.NewReader(form.Encode()))
		r.Host = tc.host
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("X-Forwarded-User", "adam")
		if tc.site != "" {
			r.Header.Set("Sec-Fetch-Site", tc.site)
		}
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		c.ServeHTTP(w, r)
		if got := w.Code == http.StatusSeeOther && len(hub.created) == 1; got != tc.ok {
			t.Errorf("%s: %d, created %d", name, w.Code, len(hub.created))
		}
	}
}
