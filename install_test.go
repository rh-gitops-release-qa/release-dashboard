package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const sampleInstallerLog = `time="2026-12-03T10:07:20Z" level=debug msg="OpenShift Installer 4.18.56"
time="2026-12-03T10:18:55Z" level=info msg="Waiting up to 15m0s (until 10:33AM UTC) for machines [bootstrap master-0] to provision..."
time="2026-12-03T10:19:40Z" level=info msg="Control-plane machines are ready"
time="2026-12-03T10:19:40Z" level=info msg="Cluster API resources have been created. Waiting for cluster to become ready..."
time="2026-12-03T10:22:21Z" level=info msg="API v1.31.14 up"
time="2026-12-03T10:22:30Z" level=warning msg="Using credentials AKIAABCDEFGHIJKLMNOP for the bootstrap bucket"
time="2026-12-03T10:40:02Z" level=info msg="Bootstrap status: complete"
time="2026-12-03T11:05:00Z" level=info msg="Install complete!"
time="2026-12-03T11:05:00Z" level=info msg="Login to the console with user: \"kubeadmin\", and password: \"aB3cD-eF4gH-iJ5kL-mN6oP\""
I1203 10:29:26.020121      99 awsmachine_controller.go:971] noise
`

func TestInstallProgressFilters(t *testing.T) {
	ms, lines, withheld := installProgress([]byte(sampleInstallerLog))
	text := strings.Join(lines, "\n")
	for _, secret := range []string{"aB3cD-eF4gH", "kubeadmin", "AKIAABCDEFGHIJKLMNOP"} {
		if strings.Contains(text, secret) {
			t.Fatalf("credential %q shown:\n%s", secret, text)
		}
	}
	if withheld != 2 {
		t.Errorf("withheld %d lines, want 2 (password, access key)", withheld)
	}
	for _, want := range []string{"10:19:40 Control-plane machines are ready", "10:22:21 API v1.31.14 up", "11:05:00 Install complete!"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "OpenShift Installer") || strings.Contains(text, "awsmachine_controller") {
		t.Errorf("debug output shown:\n%s", text)
	}
	done := map[string]string{}
	for _, m := range ms {
		if m.Done {
			done[m.Label] = m.At
		}
	}
	want := map[string]string{"Control-plane machines ready": "10:19:40", "Infrastructure created": "10:19:40",
		"Kubernetes API up": "10:22:21", "Bootstrap complete": "10:40:02", "Install complete": "11:05:00"}
	for label, at := range want {
		if done[label] != at {
			t.Errorf("milestone %q at %q, want %q", label, done[label], at)
		}
	}
	if _, ok := done["Cluster initialized"]; ok {
		t.Error("milestone marked without its message")
	}
}

func TestInstallPage(t *testing.T) {
	hub := http.NewServeMux()
	hub.HandleFunc("/apis/hive.openshift.io/v1/namespaces/aws-418-xh277/clusterdeployments", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"items":[{"metadata":{"name":"aws-418-xh277","namespace":"aws-418-xh277","creationTimestamp":"2026-12-03T10:07:01Z"},
			"spec":{"installed":false,"clusterPoolRef":{"namespace":"hive-pool-aws-418","poolName":"aws-418"}},"status":{"provisionRef":{"name":"aws-418-xh277-0-vzwm9"}}}]}`))
	})
	hub.HandleFunc("/apis/hive.openshift.io/v1/namespaces/not-a-pool/clusterdeployments", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"items":[{"metadata":{"name":"gcp-gitops-1","namespace":"not-a-pool"},"spec":{"installed":true}}]}`))
	})
	hub.HandleFunc("/apis/hive.openshift.io/v1/namespaces/aws-418-xh277/clusterprovisions/aws-418-xh277-0-vzwm9", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"metadata":{"name":"aws-418-xh277-0-vzwm9"},"spec":{"stage":"provisioning","attempt":0}}`))
	})
	hub.HandleFunc("/api/v1/namespaces/aws-418-xh277/pods", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("labelSelector") != "hive.openshift.io/cluster-provision=aws-418-xh277-0-vzwm9" {
			http.Error(w, `{"message":"bad selector"}`, 400)
			return
		}
		w.Write([]byte(`{"items":[{"metadata":{"name":"aws-418-xh277-0-vzwm9-provision-5j2xl"},"status":{"phase":"Running"}}]}`))
	})
	hub.HandleFunc("/api/v1/namespaces/aws-418-xh277/pods/aws-418-xh277-0-vzwm9-provision-5j2xl/log", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("container") != "installer" {
			http.Error(w, `{"message":"bad container"}`, 400)
			return
		}
		w.Write([]byte(sampleInstallerLog))
	})
	srv := httptest.NewServer(hub)
	defer srv.Close()
	c := &clusters{api: &kubeAPI{base: srv.URL, client: srv.Client()}, now: func() time.Time { return time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC) }}

	get := func(q string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c.ServeHTTP(w, httptest.NewRequest("GET", "/clusters/install?namespace="+q, nil))
		return w
	}
	w := get("aws-418-xh277")
	s := w.Body.String()
	for _, want := range []string{"provisioning", "attempt 1", "running for 23m", "installer pod Running", "API v1.31.14 up", `class="done">Kubernetes API up`, "2 lines withheld", `http-equiv="refresh"`} {
		if !strings.Contains(s, want) {
			t.Errorf("install page missing %q", want)
		}
	}
	if strings.Contains(s, "aB3cD") {
		t.Fatal("password on the page")
	}
	for _, q := range []string{"not-a-pool", "../etc", "Bad_NS"} {
		if code := get(q).Code; code != http.StatusNotFound {
			t.Errorf("namespace %q: %d, want 404", q, code)
		}
	}
}
