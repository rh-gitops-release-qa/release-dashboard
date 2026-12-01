package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type quayMock func(*http.Request) (*http.Response, error)

func (m quayMock) RoundTrip(r *http.Request) (*http.Response, error) { return m(r) }
func quayReply(r *http.Request, status int, data string) *http.Response {
	return &http.Response{Request: r, StatusCode: status, Header: make(http.Header), ContentLength: -1, Body: io.NopCloser(strings.NewReader(data))}
}
func quayFixture(data string) string {
	return fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"artifactType":%q,"layers":[{"mediaType":"application/octet-stream","digest":"sha256:%x","size":%d,"annotations":{"org.opencontainers.image.title":"test.tar.gz"}}]}`, quayManifestType, quayLogsType, sha256.Sum256([]byte(data)), len(data))
}

func TestQuayAnonymousPull(t *testing.T) {
	const payload = "mock compressed bytes"
	const cdn = "https://cdn01.quay.io/object?signature=mock"
	calls := 0
	var reqCtx context.Context
	stream, err := fetchQuayArchive(context.Background(), "rc_1.2-a", quayMock(func(r *http.Request) (*http.Response, error) {
		calls++
		reqCtx = r.Context()
		if _, ok := reqCtx.Deadline(); !ok || r.Method != "GET" || r.Header.Get("Cookie") != "" {
			t.Fatal("unexpected request")
		}
		var wantToken string
		resp := quayReply(r, 200, "")
		switch calls {
		case 1, 3:
			if r.URL.String() != quayBase+"manifests/rc_1.2-a" || r.Header.Get("Accept") != quayManifestType {
				t.Fatal("wrong manifest request")
			}
			if calls == 1 {
				resp.StatusCode = 401
				resp.Header.Set("WWW-Authenticate", `Bearer realm="https://outside.invalid/"`)
			} else {
				wantToken = "Bearer mock"
				resp = quayReply(r, 200, quayFixture(payload))
			}
		case 2:
			if r.URL.String() != quayTokenURL {
				t.Fatal("wrong anonymous scope or realm")
			}
			resp = quayReply(r, 200, `{"token":"mock"}`)
		case 4:
			if r.URL.String() != fmt.Sprintf("%sblobs/sha256:%x", quayBase, sha256.Sum256([]byte(payload))) {
				t.Fatal("wrong blob")
			}
			wantToken = "Bearer mock"
			resp.StatusCode = 307
			resp.Header.Set("Location", cdn)
		case 5:
			if r.URL.String() != cdn || r.Referer() != "" {
				t.Fatal("wrong CDN request")
			}
			resp = quayReply(r, 200, payload)
		default:
			t.Fatal("extra call")
		}
		if r.Header.Get("Authorization") != wantToken {
			t.Fatal("credential handling")
		}
		return resp, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(io.LimitReader(stream, 100))
	closeErr := stream.Close()
	if closeErr != nil || err != nil || string(b) != payload || calls != 5 {
		t.Fatal("bad stream", err)
	}
	if reqCtx.Err() == nil {
		t.Fatal("close did not cancel")
	}
}

func TestQuayRejectsNonTags(t *testing.T) {
	for _, tag := range []string{"", "../latest", "https://quay.io/x", "x:y", "x?y", "a%2fb", ".x", strings.Repeat("x", 129)} {
		_, err := fetchQuayArchive(context.Background(), tag, quayMock(func(*http.Request) (*http.Response, error) { t.Fatal("invalid tag reached network"); return nil, nil }))
		if err != errQuayUnsupported {
			t.Error(tag, err)
		}
	}
}

func TestQuayRejectsRedirects(t *testing.T) {
	for _, location := range []string{"http://cdn01.quay.io/x", "https://evilcdn01.quay.io/x", "https://cdn01.quay.io.evil.invalid/x", "https://cdn01.quay.io:8443/x", "https://user@cdn01.quay.io/x", "https://quay.io/v2/auth"} {
		calls := 0
		_, err := fetchQuayArchive(context.Background(), "tag", quayMock(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return quayReply(r, 200, quayFixture("ok")), nil
			}
			if calls > 2 {
				t.Fatal("followed disallowed redirect")
			}
			resp := quayReply(r, 302, "")
			resp.Header.Set("Location", location+"?private=test")
			return resp, nil
		}))
		if err != errQuayUnavailable {
			t.Error(location, err)
		}
	}
}

func TestQuayRejectsBadManifest(t *testing.T) {
	ok := quayFixture("abc")
	for _, tc := range []struct {
		name, data string
		want       error
	}{
		{"too large", strings.Repeat(" ", quayManifestLimit+1), errQuayLarge}, {"broken JSON", "{", errQuayUnsupported},
		{"not logs", strings.ReplaceAll(ok, quayLogsType, "other"), errQuayUnsupported}, {"wrong title", strings.ReplaceAll(ok, ".tar.gz", ".zip"), errQuayUnsupported},
		{"extra layer", strings.Replace(ok, `"layers":[`, `"layers":[{},`, 1), errQuayUnsupported},
		{"huge descriptor", strings.Replace(ok, `"size":3`, `"size":999999999`, 1), errQuayLarge}, {"bad digest", strings.Replace(ok, "sha256:", "../", 1), errQuayUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			_, err := fetchQuayArchive(context.Background(), "tag", quayMock(func(r *http.Request) (*http.Response, error) { calls++; return quayReply(r, 200, tc.data), nil }))
			if calls != 1 || err != tc.want {
				t.Fatal(calls, err)
			}
		})
	}
}

func TestQuayStreamLimitsAndIntegrity(t *testing.T) {
	for _, tc := range []struct {
		data string
		want error
	}{{"ab", errQuayUnavailable}, {"abd", errQuayUnavailable}, {"abcd", errQuayLarge}, {"abc", nil}} {
		s, err := fetchQuayArchive(context.Background(), "tag", quayMock(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/manifests/") {
				return quayReply(r, 200, quayFixture("abc")), nil
			}
			return quayReply(r, 200, tc.data), nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, io.LimitReader(s, 4))
		s.Close()
		if err != tc.want {
			t.Error(tc.data, err)
		}
	}
}

func TestQuayStatusErrors(t *testing.T) {
	for _, tc := range []struct {
		code int
		want error
	}{{404, errQuayMissing}, {410, errQuayMissing}, {401, errQuayDenied}, {403, errQuayDenied}, {502, errQuayUnavailable}} {
		_, err := fetchQuayArchive(context.Background(), "tag", quayMock(func(r *http.Request) (*http.Response, error) { return quayReply(r, tc.code, "not for display"), nil }))
		if err != tc.want {
			t.Error(tc.code, err)
		}
	}
}
