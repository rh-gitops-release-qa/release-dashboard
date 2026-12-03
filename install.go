package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var installPage = template.Must(template.ParseFS(assets, "install.html"))

const (
	installLogTail  = 3000    // installer lines read from the provision pod
	installLogBytes = 4 << 20 // and at most this much of them
	installShown    = 40      // progress lines shown
)

type provisionObj struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		Stage   string `json:"stage"`
		Attempt int    `json:"attempt"`
	} `json:"spec"`
}

type podObj struct {
	Metadata meta `json:"metadata"`
	Status   struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

// InstallRow is one cluster Hive is installing for a pool.
type InstallRow struct {
	Namespace, Pool, PoolNamespace, Elapsed string
}

type Milestone struct {
	Label, At string
	Done      bool
}

type InstallView struct {
	Namespace, Pool, Stage, Elapsed, PodPhase, Error string
	Attempt                                          int
	Installed                                        bool
	Milestones                                       []Milestone
	Lines                                            []string
	Withheld                                         int
}

// The installer's own milestones, in order, recognised by message text.
var installMilestones = []struct{ label, match string }{
	{"Infrastructure created", "Cluster API resources have been created"},
	{"Control-plane machines ready", "Control-plane machines are ready"},
	{"Kubernetes API up", " up"},
	{"Bootstrap complete", "Bootstrap status: complete"},
	{"Bootstrap removed", "Destroying the bootstrap resources"},
	{"Cluster initialized", "Cluster is initialized"},
	{"Install complete", "Install complete!"},
}

var (
	installerLine = regexp.MustCompile(`^time="([^"]+)" level=(info|warning|error|fatal) msg="(.*)"\s*$`)
	// The installer ends by printing the kubeadmin password; never let such a line through,
	// whatever the scrubber makes of it.
	installSecret = regexp.MustCompile(`(?i)password|kubeadmin|token|secret`)
	// A run of 32+ token characters: fine when it is a DNS name or path with dots
	// (AWS resource names, hostnames), withheld otherwise.
	installToken = regexp.MustCompile(`[A-Za-z0-9+/_.=-]{32,}`)
)

// installsFrom lists the pool clusters that are not installed yet.
func installsFrom(cds []deploymentObj, now time.Time) []InstallRow {
	var out []InstallRow
	for _, cd := range cds {
		if cd.Spec.Installed || cd.Spec.ClusterPoolRef == nil || cd.Metadata.DeletionTimestamp != nil {
			continue
		}
		out = append(out, InstallRow{Namespace: cd.Metadata.Namespace, Pool: cd.Spec.ClusterPoolRef.PoolName,
			PoolNamespace: cd.Spec.ClusterPoolRef.Namespace, Elapsed: ago(now.Sub(cd.Metadata.CreationTimestamp))})
	}
	return out
}

// installRisky says whether an installer message must be withheld. The archive scrubber
// (scrub.go) is built for arbitrary stdout and treats any capitalised word that also
// decodes as base64 as opaque, which withholds lines like "Install complete!". Installer
// messages are short prose, so this uses its targeted patterns only, and still drops
// anything that names a credential, carries a cloud key, JWT, PEM block, URL credential
// or padded base64, or contains a long unbroken token.
func installRisky(msg string) bool {
	if installSecret.MatchString(msg) || scrubName.MatchString(msg) || scrubProviderID.MatchString(msg) ||
		scrubPEM.MatchString(msg) || scrubURL.MatchString(msg) ||
		strings.Contains(msg, ".") && scrubJWT.MatchString(msg) || strings.Contains(msg, "=") && scrubPadded.MatchString(msg) {
		return true
	}
	for _, w := range installToken.FindAllString(msg, -1) {
		if !strings.Contains(w, ".") || scrubHex.MatchString(w) {
			return true
		}
	}
	return false
}

// installProgress reduces installer output to its info-and-above messages and drops any
// that installRisky flags.
func installProgress(logText []byte) (milestones []Milestone, lines []string, withheld int) {
	for _, m := range installMilestones {
		milestones = append(milestones, Milestone{Label: m.label})
	}
	sc := bufio.NewScanner(bytes.NewReader(logText))
	sc.Buffer(make([]byte, 64<<10), scrubLineLimit+2)
	for sc.Scan() {
		m := installerLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		at, level, msg := m[1], m[2], strings.ReplaceAll(m[3], `\"`, `"`)
		if !utf8.ValidString(msg) || installRisky(msg) {
			withheld++
			continue
		}
		for i, ms := range installMilestones {
			if !milestones[i].Done && strings.Contains(msg, ms.match) &&
				(ms.label != "Kubernetes API up" || strings.HasPrefix(msg, "API v")) {
				milestones[i].Done, milestones[i].At = true, shortTime(at)
			}
		}
		prefix := shortTime(at) + " "
		if level != "info" {
			prefix += strings.ToUpper(level) + " "
		}
		lines = append(lines, prefix+msg)
	}
	if len(lines) > installShown {
		lines = lines[len(lines)-installShown:]
	}
	return milestones, lines, withheld
}

func shortTime(rfc string) string {
	if t, err := time.Parse(time.RFC3339, rfc); err == nil {
		return t.UTC().Format("15:04:05")
	}
	return rfc
}

func (c *clusters) install(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	v := InstallView{Namespace: ns}
	if c.api == nil {
		http.Error(w, "Cluster view not connected", http.StatusNotFound)
		return
	}
	if err := c.loadInstall(r.Context(), &v); err != nil {
		var ke *kubeError
		if errors.As(err, &ke) && ke.Code == http.StatusNotFound {
			http.NotFound(w, r)
			return
		}
		log.Printf("install view %s: %v", ns, err)
		v.Error = "Could not read the hub: " + err.Error()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	if err := installPage.ExecuteTemplate(w, "install.html", v); err != nil {
		log.Print(err)
	}
}

var nsName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func (c *clusters) loadInstall(ctx context.Context, v *InstallView) error {
	if !nsName.MatchString(v.Namespace) {
		return &kubeError{http.StatusNotFound, "not a namespace"}
	}
	base := "/apis/hive.openshift.io/v1/namespaces/" + v.Namespace
	var cds list[deploymentObj]
	if err := c.api.do(ctx, "GET", base+"/clusterdeployments", nil, &cds); err != nil {
		return err
	}
	// Only pool clusters: this page is about installs the dashboard can claim from.
	if len(cds.Items) != 1 || cds.Items[0].Spec.ClusterPoolRef == nil {
		return &kubeError{http.StatusNotFound, "no pool cluster here"}
	}
	cd := cds.Items[0]
	v.Pool, v.Installed = cd.Spec.ClusterPoolRef.PoolName, cd.Spec.Installed
	v.Elapsed = ago(c.now().Sub(cd.Metadata.CreationTimestamp))
	if cd.Status.ProvisionRef == nil {
		v.Stage = "Waiting to start"
		return nil
	}
	var prov provisionObj
	if err := c.api.do(ctx, "GET", base+"/clusterprovisions/"+url.PathEscape(cd.Status.ProvisionRef.Name), nil, &prov); err != nil {
		return err
	}
	v.Stage, v.Attempt = prov.Spec.Stage, prov.Spec.Attempt+1
	var pods list[podObj]
	sel := url.QueryEscape("hive.openshift.io/cluster-provision=" + prov.Metadata.Name)
	if err := c.api.do(ctx, "GET", "/api/v1/namespaces/"+v.Namespace+"/pods?labelSelector="+sel, nil, &pods); err != nil {
		return err
	}
	if len(pods.Items) == 0 {
		return nil
	}
	pod := pods.Items[len(pods.Items)-1]
	v.PodPhase = pod.Status.Phase
	logText, err := c.api.raw(ctx, "/api/v1/namespaces/"+v.Namespace+"/pods/"+url.PathEscape(pod.Metadata.Name)+
		"/log?container=installer&tailLines="+strconv.Itoa(installLogTail)+"&limitBytes="+strconv.Itoa(installLogBytes), installLogBytes)
	if err != nil {
		return err
	}
	v.Milestones, v.Lines, v.Withheld = installProgress(logText)
	return nil
}
