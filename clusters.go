package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

var clustersPage = template.Must(template.ParseFS(assets, "clusters.html"))

const (
	// Labels on claims this dashboard creates. The hub's admission policy only lets the
	// dashboard's service account create claims carrying them and delete claims that do.
	labelCreatedBy = "release-dashboard/created-by"
	labelOwner     = "release-dashboard/owner"
	createdByValue = "release-dashboard"
	// Set by the release-test pipeline on its claims and slot leases.
	labelPipelineRun = "hive-ops/pipelinerun"
	labelSlot        = "hive-ops/hcp-slot"
	slotNamespace    = "hcp-slots"
	// The hub's claim policy for people caps lifetimes at 8h; keep to the same choices.
	maxClaimsPerUser = 2
)

var claimLifetimes = []string{"2h", "4h", "8h"}

type clusters struct {
	api *kubeAPI
	// Whether X-Forwarded-User can be believed: only when the dashboard sits behind
	// oauth-proxy on loopback, which overwrites the header with the logged-in user.
	trustUser bool
	// Hostnames the dashboard is served on (-allow-host), for the Origin check.
	hosts []string
	now   func() time.Time
}

type meta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	CreationTimestamp time.Time         `json:"creationTimestamp,omitempty"`
	DeletionTimestamp *time.Time        `json:"deletionTimestamp,omitempty"`
}

type condition struct{ Type, Status, Reason, Message string }

type poolObj struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		Size        int `json:"size"`
		MaxSize     int `json:"maxSize"`
		ImageSetRef struct {
			Name string `json:"name"`
		} `json:"imageSetRef"`
		Platform map[string]struct {
			Region string `json:"region"`
		} `json:"platform"`
	} `json:"spec"`
}

type subject struct {
	APIGroup string `json:"apiGroup,omitempty"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
}

type claimObj struct {
	APIVersion string `json:"apiVersion,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Metadata   meta   `json:"metadata"`
	Spec       struct {
		ClusterPoolName string    `json:"clusterPoolName"`
		Subjects        []subject `json:"subjects,omitempty"`
		Namespace       string    `json:"namespace,omitempty"`
		Lifetime        string    `json:"lifetime,omitempty"`
	} `json:"spec"`
	Status struct {
		Conditions []condition `json:"conditions,omitempty"`
		Lifetime   string      `json:"lifetime,omitempty"`
	} `json:"status,omitempty"`
}

type deploymentObj struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		Installed      bool `json:"installed"`
		ClusterPoolRef *struct {
			Namespace string `json:"namespace"`
			PoolName  string `json:"poolName"`
			ClaimName string `json:"claimName"`
		} `json:"clusterPoolRef"`
		ClusterMetadata *struct {
			AdminKubeconfigSecretRef struct {
				Name string `json:"name"`
			} `json:"adminKubeconfigSecretRef"`
		} `json:"clusterMetadata"`
	} `json:"spec"`
	Status struct {
		PowerState    string `json:"powerState"`
		WebConsoleURL string `json:"webConsoleURL"`
		ProvisionRef  *struct {
			Name string `json:"name"`
		} `json:"provisionRef"`
	} `json:"status"`
}

type leaseObj struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		HolderIdentity string `json:"holderIdentity"`
	} `json:"spec"`
}

type hostedObj struct {
	Metadata meta `json:"metadata"`
	Status   struct {
		Version struct {
			History []struct{ Version string } `json:"history"`
		} `json:"version"`
		Conditions []condition `json:"conditions"`
	} `json:"status"`
}

type list[T any] struct {
	Items []T `json:"items"`
}

// What the page shows.
type PoolRow struct {
	Namespace, Name, Version, Platform    string
	MaxSize, Clusters, Installing, Claims int
	Installs                              []InstallRow
}
type ClaimRow struct {
	Namespace, Name, Pool, Owner, Pipeline, State, ConsoleURL, Access string
	Age, Remaining                                                    string
	Mine, CanRelease                                                  bool
}
type SlotRow struct{ Name, Holder, Version, State string }
type ClustersView struct {
	User, Error, Flash string
	Pools              []PoolRow
	Claims             []ClaimRow
	Slots              []SlotRow
	Lifetimes          []string
	MyClaims, MaxMine  int
	Connected          bool
}

func (c *clusters) user(r *http.Request) string {
	if !c.trustUser {
		return ""
	}
	return r.Header.Get("X-Forwarded-User")
}

func (c *clusters) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/clusters" && (r.Method == "GET" || r.Method == "HEAD"):
		c.page(w, r)
	case r.URL.Path == "/clusters/install" && (r.Method == "GET" || r.Method == "HEAD"):
		c.install(w, r)
	case r.URL.Path == "/clusters/claim" && r.Method == "POST":
		c.claim(w, r)
	case r.URL.Path == "/clusters/release" && r.Method == "POST":
		c.release(w, r)
	case r.URL.Path == "/clusters/claim" || r.URL.Path == "/clusters/release" || r.URL.Path == "/clusters":
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func (c *clusters) page(w http.ResponseWriter, r *http.Request) {
	v := ClustersView{User: c.user(r), Lifetimes: claimLifetimes, MaxMine: maxClaimsPerUser, Connected: c.api != nil}
	v.Flash = r.URL.Query().Get("done")
	if msg := r.URL.Query().Get("error"); msg != "" {
		v.Error = msg
	}
	if c.api != nil {
		if err := c.load(r.Context(), &v); err != nil {
			log.Printf("cluster view: %v", err)
			v.Error = "Could not read the hub: " + err.Error()
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// same-origin, not no-referrer: browsers then send a real Origin on the claim forms.
	w.Header().Set("Referrer-Policy", "same-origin")
	if err := clustersPage.ExecuteTemplate(w, "clusters.html", v); err != nil {
		log.Print(err)
	}
}

func (c *clusters) load(ctx context.Context, v *ClustersView) error {
	var pools list[poolObj]
	var claims list[claimObj]
	var cds list[deploymentObj]
	if err := c.api.do(ctx, "GET", "/apis/hive.openshift.io/v1/clusterpools", nil, &pools); err != nil {
		return err
	}
	if err := c.api.do(ctx, "GET", "/apis/hive.openshift.io/v1/clusterclaims", nil, &claims); err != nil {
		return err
	}
	if err := c.api.do(ctx, "GET", "/apis/hive.openshift.io/v1/clusterdeployments", nil, &cds); err != nil {
		return err
	}
	byNS := map[string]deploymentObj{}
	for _, cd := range cds.Items {
		byNS[cd.Metadata.Namespace] = cd
	}
	now := c.now()
	rows := map[string]*PoolRow{}
	for _, p := range pools.Items {
		row := &PoolRow{Namespace: p.Metadata.Namespace, Name: p.Metadata.Name, MaxSize: p.Spec.MaxSize,
			Version: strings.TrimPrefix(p.Spec.ImageSetRef.Name, "openshift-v")}
		for name, pl := range p.Spec.Platform {
			row.Platform = strings.ToUpper(name) + " " + pl.Region
		}
		rows[row.Namespace+"/"+row.Name] = row
	}
	for _, cd := range cds.Items {
		if ref := cd.Spec.ClusterPoolRef; ref != nil {
			if row := rows[ref.Namespace+"/"+ref.PoolName]; row != nil {
				row.Clusters++
				if !cd.Spec.Installed {
					row.Installing++
				}
			}
		}
	}
	for _, cl := range claims.Items {
		if row := rows[cl.Metadata.Namespace+"/"+cl.Spec.ClusterPoolName]; row != nil {
			row.Claims++
		}
		cr := ClaimRow{Namespace: cl.Metadata.Namespace, Name: cl.Metadata.Name, Pool: cl.Spec.ClusterPoolName,
			Pipeline: cl.Metadata.Labels[labelPipelineRun], Age: ago(now.Sub(cl.Metadata.CreationTimestamp))}
		var users []string
		for _, s := range cl.Spec.Subjects {
			if s.Kind == "User" {
				users = append(users, s.Name)
			}
		}
		cr.Owner = strings.Join(users, ", ")
		cr.Mine = v.User != "" && slices.Contains(users, v.User)
		cr.CanRelease = cr.Mine && cl.Metadata.Labels[labelCreatedBy] == createdByValue && cl.Metadata.Labels[labelOwner] == v.User
		if cr.Mine && cl.Metadata.DeletionTimestamp == nil {
			v.MyClaims++
		}
		lifetime := cl.Spec.Lifetime
		if lifetime == "" {
			lifetime = cl.Status.Lifetime
		}
		if d, err := time.ParseDuration(lifetime); err == nil {
			if left := cl.Metadata.CreationTimestamp.Add(d).Sub(now); left > 0 {
				cr.Remaining = ago(left)
			} else {
				cr.Remaining = "expired"
			}
		}
		cd, assigned := byNS[cl.Spec.Namespace]
		switch {
		case cl.Metadata.DeletionTimestamp != nil:
			cr.State = "Releasing"
		case cl.Spec.Namespace == "" || !assigned:
			cr.State = "Waiting for a cluster"
		case !cd.Spec.Installed:
			cr.State = "Installing"
		case cd.Status.PowerState != "" && cd.Status.PowerState != "Running":
			cr.State = cd.Status.PowerState
		default:
			cr.State = "Ready"
			for _, cond := range cl.Status.Conditions {
				if cond.Type == "ClusterRunning" && cond.Status != "True" {
					cr.State = "Starting"
				}
			}
		}
		if assigned {
			cr.ConsoleURL = cd.Status.WebConsoleURL
			if cr.Mine && cd.Spec.ClusterMetadata != nil && cd.Spec.ClusterMetadata.AdminKubeconfigSecretRef.Name != "" {
				// Hive lets a claim's subjects read this Secret with their own hub login.
				cr.Access = "oc extract -n " + cl.Spec.Namespace + " secret/" + cd.Spec.ClusterMetadata.AdminKubeconfigSecretRef.Name +
					" --keys=kubeconfig --to=- > kubeconfig-" + cl.Spec.Namespace
			}
		}
		v.Claims = append(v.Claims, cr)
	}
	installs := installsFrom(cds.Items, now)
	sort.Slice(installs, func(i, j int) bool { return installs[i].Namespace < installs[j].Namespace })
	for _, in := range installs {
		if row := rows[in.PoolNamespace+"/"+in.Pool]; row != nil {
			row.Installs = append(row.Installs, in)
		}
	}
	for _, row := range rows {
		v.Pools = append(v.Pools, *row)
	}
	sort.Slice(v.Pools, func(i, j int) bool { return v.Pools[i].Name < v.Pools[j].Name })
	sort.SliceStable(v.Claims, func(i, j int) bool {
		if v.Claims[i].Mine != v.Claims[j].Mine {
			return v.Claims[i].Mine
		}
		return v.Claims[i].Name < v.Claims[j].Name
	})
	return c.loadSlots(ctx, v)
}

// Hosted slots are read-only here: the pipeline holds them through Leases.
func (c *clusters) loadSlots(ctx context.Context, v *ClustersView) error {
	var leases list[leaseObj]
	var hosted list[hostedObj]
	sel := "?labelSelector=" + url.QueryEscape(labelSlot)
	if err := c.api.do(ctx, "GET", "/apis/coordination.k8s.io/v1/namespaces/"+slotNamespace+"/leases"+sel, nil, &leases); err != nil {
		return err
	}
	if err := c.api.do(ctx, "GET", "/apis/hypershift.openshift.io/v1beta1/namespaces/"+slotNamespace+"/hostedclusters", nil, &hosted); err != nil {
		var ke *kubeError
		if !errors.As(err, &ke) || ke.Code != http.StatusNotFound {
			return err
		}
	}
	hcs := map[string]hostedObj{}
	for _, h := range hosted.Items {
		hcs[h.Metadata.Name] = h
	}
	for _, l := range leases.Items {
		row := SlotRow{Name: l.Metadata.Name, Holder: l.Spec.HolderIdentity, State: "Free"}
		if h, ok := hcs[l.Metadata.Name]; ok {
			row.State = "Provisioning"
			for _, cond := range h.Status.Conditions {
				if cond.Type == "Available" && cond.Status == "True" {
					row.State = "Available"
				}
			}
			if len(h.Status.Version.History) > 0 {
				row.Version = h.Status.Version.History[0].Version
			}
		}
		v.Slots = append(v.Slots, row)
	}
	sort.Slice(v.Slots, func(i, j int) bool { return v.Slots[i].Name < v.Slots[j].Name })
	return nil
}

// sameOrigin is the CSRF check for the two write endpoints. Browsers mark every request
// with Sec-Fetch-Site; a form posted from our own page says "same-origin". Without that
// header, fall back to Origin, which must name one of the hostnames the dashboard serves.
// (Origin alone is not enough: under Referrer-Policy: no-referrer, which the release pages
// send, browsers post "Origin: null" even from the same page.)
func (c *clusters) sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}
	o, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || o.Host == "" {
		return false
	}
	host := o.Hostname()
	return host == "127.0.0.1" || host == "localhost" || host == "::1" || slices.Contains(c.hosts, strings.ToLower(host))
}

func (c *clusters) guard(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !c.sameOrigin(r) {
		http.Error(w, "Cross-site request refused", http.StatusForbidden)
		return "", false
	}
	user := c.user(r)
	if user == "" || c.api == nil {
		http.Error(w, "Claiming needs a logged-in user and a connected hub", http.StatusForbidden)
		return "", false
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return "", false
	}
	return user, true
}

func back(w http.ResponseWriter, r *http.Request, key, msg string) {
	http.Redirect(w, r, "/clusters?"+key+"="+url.QueryEscape(msg), http.StatusSeeOther)
}

var nonName = regexp.MustCompile(`[^a-z0-9-]+`)

func (c *clusters) claim(w http.ResponseWriter, r *http.Request) {
	user, ok := c.guard(w, r)
	if !ok {
		return
	}
	ns, pool, lifetime := r.PostForm.Get("namespace"), r.PostForm.Get("pool"), r.PostForm.Get("lifetime")
	if !slices.Contains(claimLifetimes, lifetime) {
		back(w, r, "error", "Choose a lifetime of "+strings.Join(claimLifetimes, ", "))
		return
	}
	var v ClustersView
	v.User = user
	if err := c.load(r.Context(), &v); err != nil {
		back(w, r, "error", "Could not read the hub: "+err.Error())
		return
	}
	if !slices.ContainsFunc(v.Pools, func(p PoolRow) bool { return p.Namespace == ns && p.Name == pool }) {
		back(w, r, "error", "Unknown pool")
		return
	}
	if v.MyClaims >= maxClaimsPerUser {
		back(w, r, "error", "You already hold the maximum number of claims; release one first")
		return
	}
	suffix := make([]byte, 3)
	if _, err := rand.Read(suffix); err != nil {
		back(w, r, "error", err.Error())
		return
	}
	base := strings.Trim(nonName.ReplaceAllString(strings.ToLower(user), "-"), "-")
	if len(base) > 40 {
		base = base[:40]
	}
	obj := claimObj{APIVersion: "hive.openshift.io/v1", Kind: "ClusterClaim"}
	obj.Metadata = meta{Name: base + "-" + hex.EncodeToString(suffix), Namespace: ns,
		Labels: map[string]string{labelCreatedBy: createdByValue, labelOwner: user}}
	obj.Spec.ClusterPoolName = pool
	obj.Spec.Lifetime = lifetime
	obj.Spec.Subjects = []subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "User", Name: user}}
	if err := c.api.do(r.Context(), "POST", "/apis/hive.openshift.io/v1/namespaces/"+url.PathEscape(ns)+"/clusterclaims", obj, nil); err != nil {
		back(w, r, "error", "Claim refused: "+err.Error())
		return
	}
	log.Printf("claim %s/%s created for %s (pool %s, %s)", ns, obj.Metadata.Name, user, pool, lifetime)
	back(w, r, "done", "Claimed "+obj.Metadata.Name+" from "+pool+". A pool of size 0 installs a new cluster, which takes about 40 minutes.")
}

func (c *clusters) release(w http.ResponseWriter, r *http.Request) {
	user, ok := c.guard(w, r)
	if !ok {
		return
	}
	ns, name := r.PostForm.Get("namespace"), r.PostForm.Get("name")
	var obj claimObj
	path := "/apis/hive.openshift.io/v1/namespaces/" + url.PathEscape(ns) + "/clusterclaims/" + url.PathEscape(name)
	if err := c.api.do(r.Context(), "GET", path, nil, &obj); err != nil {
		back(w, r, "error", "Could not read the claim: "+err.Error())
		return
	}
	mine := slices.ContainsFunc(obj.Spec.Subjects, func(s subject) bool { return s.Kind == "User" && s.Name == user })
	if !mine || obj.Metadata.Labels[labelCreatedBy] != createdByValue || obj.Metadata.Labels[labelOwner] != user {
		back(w, r, "error", "You can release only claims you made here")
		return
	}
	if err := c.api.do(r.Context(), "DELETE", path, nil, nil); err != nil {
		back(w, r, "error", "Release refused: "+err.Error())
		return
	}
	log.Printf("claim %s/%s released by %s", ns, name, user)
	back(w, r, "done", "Released "+name+". Hive deletes the cluster.")
}

func ago(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Minute {
		return "<1m"
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}
