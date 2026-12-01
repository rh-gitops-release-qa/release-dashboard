package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	quayBase          = "https://quay.io/v2/devtools_gitops/test_image/"
	quayTokenURL      = "https://quay.io/v2/auth?service=quay.io&scope=repository%3Adevtools_gitops%2Ftest_image%3Apull"
	quayManifestType  = "application/vnd.oci.image.manifest.v1+json"
	quayLogsType      = "application/vnd.konflux.logs.v1+tar"
	quayManifestLimit = 256 << 10
	quayTokenLimit    = 16 << 10
	quayBlobLimit     = 64 << 20
)

var (
	errQuayMissing     = errors.New("log archive not found or expired")
	errQuayDenied      = errors.New("log archive access denied")
	errQuayUnavailable = errors.New("log archive unavailable")
	errQuayUnsupported = errors.New("unsupported log archive")
	errQuayLarge       = errors.New("log archive too large")
	quayTag            = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)
	quayDigest         = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	quayBearer         = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)
	// No environment proxy, cookie jar, credential helpers or transparent decompression.
	quayTransport = &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 10 * time.Second,
		IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 32 << 10, DisableCompression: true,
	}
)

// fetchLogArchive opens a compressed stream. The caller must Close it, and
// consume it to EOF for full length and digest verification.
func fetchLogArchive(ctx context.Context, tag string) (io.ReadCloser, error) {
	return fetchQuayArchive(ctx, tag, quayTransport)
}

func quayRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 || len(via) > 3 || !strings.HasPrefix(via[0].URL.String(), quayBase+"blobs/sha256:") ||
		req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Opaque != "" || req.URL.Fragment != "" {
		return errQuayUnavailable
	}
	switch req.URL.Host { // Exact hosts only: no ports, suffix matching, or arbitrary object stores.
	case "cdn.quay.io", "cdn01.quay.io", "cdn02.quay.io", "cdn03.quay.io":
		req.Header = make(http.Header) // No Authorization or Referer (could include signed query parameters).
		return nil
	}
	return errQuayUnavailable
}

func quayGet(ctx context.Context, client *http.Client, endpoint, token, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errQuayUnavailable
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", accept)
	resp, err := client.Do(req)
	if err != nil {
		return nil, errQuayUnavailable
	}
	return resp, nil
}

func quayStatus(status int) error {
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusNotFound, http.StatusGone:
		return errQuayMissing
	case http.StatusUnauthorized, http.StatusForbidden:
		return errQuayDenied
	default:
		return errQuayUnavailable
	}
}

func quayJSON(resp *http.Response, limit int64, out any, malformed error) error {
	defer resp.Body.Close()
	if err := quayStatus(resp.StatusCode); err != nil {
		return err
	}
	if resp.ContentLength > limit {
		return errQuayLarge
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return errQuayUnavailable
	}
	if int64(len(b)) > limit {
		return errQuayLarge
	}
	if json.Unmarshal(b, out) != nil {
		return malformed
	}
	return nil
}

type quayLayer struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations"`
}

func fetchQuayArchive(parent context.Context, tag string, rt http.RoundTripper) (archive io.ReadCloser, err error) {
	if !quayTag.MatchString(tag) {
		return nil, errQuayUnsupported
	}
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer func() {
		if err != nil {
			cancel()
		}
	}()
	client := &http.Client{Transport: rt, CheckRedirect: quayRedirect}
	token := ""
	registryGet := func(endpoint, accept string) (*http.Response, error) {
		resp, err := quayGet(ctx, client, endpoint, token, accept)
		if err != nil || resp.StatusCode != http.StatusUnauthorized || token != "" || resp.Request.URL.Host != "quay.io" {
			return resp, err
		}
		resp.Body.Close()
		// Ignore the challenge URL, service, and scope. Only anonymous pull on this repository.
		auth, err := quayGet(ctx, client, quayTokenURL, "", "application/json")
		if err != nil {
			return nil, err
		}
		var grant struct {
			Token string `json:"token"`
		}
		if err := quayJSON(auth, quayTokenLimit, &grant, errQuayDenied); err != nil {
			return nil, err
		}
		if !quayBearer.MatchString(grant.Token) {
			return nil, errQuayDenied
		}
		token = grant.Token
		return quayGet(ctx, client, endpoint, token, accept)
	}
	resp, err := registryGet(quayBase+"manifests/"+tag, quayManifestType)
	if err != nil {
		return nil, err
	}
	var manifest struct {
		SchemaVersion int    `json:"schemaVersion"`
		MediaType     string `json:"mediaType"`
		ArtifactType  string `json:"artifactType"`
		Config        struct {
			MediaType string `json:"mediaType"`
		} `json:"config"`
		Layers []quayLayer `json:"layers"`
	}
	if err := quayJSON(resp, quayManifestLimit, &manifest, errQuayUnsupported); err != nil {
		return nil, err
	}
	// ORAS represents artifact type in config.mediaType for OCI 1.0 and
	// artifactType for OCI 1.1. Reject other artifacts (e.g. build caches).
	if manifest.ArtifactType == "" {
		manifest.ArtifactType = manifest.Config.MediaType
	}
	if manifest.ArtifactType != quayLogsType || manifest.SchemaVersion != 2 || manifest.MediaType != quayManifestType || len(manifest.Layers) != 1 {
		return nil, errQuayUnsupported
	}
	l := manifest.Layers[0]
	if !quayDigest.MatchString(l.Digest) || l.Size <= 0 || !strings.HasSuffix(l.Annotations["org.opencontainers.image.title"], ".tar.gz") {
		return nil, errQuayUnsupported
	}
	switch l.MediaType {
	case "application/octet-stream", "application/gzip", "application/x-gzip", "application/vnd.oci.image.layer.v1.tar+gzip", "application/vnd.oci.image.layer.v1.tar":
	default:
		return nil, errQuayUnsupported
	}
	if l.Size > quayBlobLimit {
		return nil, errQuayLarge
	}
	blob, err := registryGet(quayBase+"blobs/"+l.Digest, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	switch {
	case blob.StatusCode != http.StatusOK:
		err = quayStatus(blob.StatusCode)
	case blob.ContentLength > l.Size:
		err = errQuayLarge
	case blob.ContentLength >= 0 && blob.ContentLength != l.Size:
		err = errQuayUnavailable
	}
	if err != nil {
		blob.Body.Close()
		return nil, err
	}
	return &quayStream{body: blob.Body, remaining: l.Size, digest: l.Digest, hash: sha256.New(), cancel: cancel}, nil
}

type quayStream struct {
	body      io.ReadCloser
	remaining int64
	digest    string
	hash      hash.Hash
	cancel    context.CancelFunc
	done      error
}

func (s *quayStream) Read(p []byte) (int, error) {
	if s.done != nil {
		return 0, s.done
	}
	if len(p) == 0 {
		return 0, nil
	}
	if int64(len(p)) > s.remaining {
		p = p[:s.remaining]
	}
	n, err := s.body.Read(p)
	s.remaining -= int64(n)
	s.hash.Write(p[:n])
	if err != nil && err != io.EOF || err == io.EOF && s.remaining != 0 {
		s.done = errQuayUnavailable
	}
	if s.done == nil && s.remaining == 0 {
		if err == nil {
			var extra [1]byte
			k, e := io.ReadFull(s.body, extra[:])
			if k != 0 {
				s.done = errQuayLarge
			} else if e != io.EOF {
				s.done = errQuayUnavailable
			}
		}
		if s.done == nil {
			if "sha256:"+hex.EncodeToString(s.hash.Sum(nil)) != s.digest {
				s.done = errQuayUnavailable
			} else {
				s.done = io.EOF
			}
		}
	}
	if s.done != nil && s.done != io.EOF {
		return 0, s.done
	}
	return n, s.done
}

func (s *quayStream) Close() error {
	s.cancel()
	if s.body.Close() != nil {
		return errQuayUnavailable
	}
	return nil
}
