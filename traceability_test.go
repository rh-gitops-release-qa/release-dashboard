package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testTraceData = `{"features":[{"id":"P001","name":"Install </script><script>alert(1)</script>"},{"id":"N022","name":"TLS"}],"groups":{"areas":[]},"jira":{}}`

func newTestTraceability(t *testing.T, comments bool) *traceability {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "data.json")
	if err := os.WriteFile(data, []byte(testTraceData), 0o600); err != nil {
		t.Fatal(err)
	}
	tr := &traceability{dataPath: data, trustUser: true, admins: []string{"boss"}, hosts: []string{"dash.example"}}
	if comments {
		s, err := openCommentStore(filepath.Join(dir, "comments.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.db.Close() })
		tr.store = s
	}
	return tr
}

func traceReq(h http.Handler, method, path, user, body string, hdr map[string]string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, "http://dash.example"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, "http://dash.example"+path, nil)
	}
	if user != "" {
		r.Header.Set("X-Forwarded-User", user)
	}
	for k, v := range hdr {
		if v == "" {
			r.Header.Del(k)
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestTraceabilityLivePage(t *testing.T) {
	tr := newTestTraceability(t, true)
	w := traceReq(tr, "GET", "/traceability", "adam", "", nil)
	if w.Code != 200 {
		t.Fatalf("GET: %d %s", w.Code, w.Body)
	}
	page := w.Body.String()
	for _, want := range []string{`<title>`, `"id":"N022"`, `"comments":true`, `"user":"adam"`, `"admin":false`, `Release QA dashboard</a>`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, left := range []string{"__DATA__", "__CONFIG__", "__BACKLINK__", "</script><script>alert"} {
		if strings.Contains(page, left) {
			t.Errorf("page still contains %q", left)
		}
	}
	// The data's "</script>" stays inside the JSON string, escaped.
	if want := strings.ReplaceAll(`Install </script><script>alert(1)</script>`, "<", escapedLT); !strings.Contains(page, want) {
		t.Error("data not escaped as expected")
	}

	// Data replaced on disk (git-sync) is picked up without a restart.
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(tr.dataPath, []byte(strings.Replace(testTraceData, `"TLS"`, `"TLS v2"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(traceReq(tr, "GET", "/traceability", "adam", "", nil).Body.String(), `TLS v2`) {
		t.Error("new data not served")
	}

	if err := os.WriteFile(tr.dataPath, []byte(`{"features":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := traceReq(&traceability{dataPath: tr.dataPath}, "GET", "/traceability", "", "", nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("empty data: %d, want 503", w.Code)
	}
}

func TestTraceabilityComments(t *testing.T) {
	tr := newTestTraceability(t, true)
	post := func(user, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
		return traceReq(tr, "POST", path, user, body, hdr)
	}

	w := post("adam", "/traceability/comments", `{"feature":"N022","body":"  missing: mTLS to Redis\r\n<b>bold</b> "}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	var c comment
	json.Unmarshal(w.Body.Bytes(), &c)
	if c.ID == 0 || c.Author != "adam" || c.Feature != "N022" || c.Body != "missing: mTLS to Redis\n<b>bold</b>" || c.HandledBy != "" {
		t.Fatalf("stored %+v", c)
	}

	for name, tc := range map[string]struct {
		user, body string
		hdr        map[string]string
		code       int
	}{
		"no user":           {"", `{"feature":"N022","body":"x"}`, nil, http.StatusUnauthorized},
		"unknown feature":   {"adam", `{"feature":"P999","body":"x"}`, nil, http.StatusBadRequest},
		"bad feature id":    {"adam", `{"feature":"../x","body":"x"}`, nil, http.StatusBadRequest},
		"empty":             {"adam", `{"feature":"N022","body":"   "}`, nil, http.StatusBadRequest},
		"too long":          {"adam", `{"feature":"N022","body":"` + strings.Repeat("é", maxCommentRunes+1) + `"}`, nil, http.StatusBadRequest},
		"control char":      {"adam", `{"feature":"N022","body":"a\u0007b"}`, nil, http.StatusBadRequest},
		"extra field":       {"adam", `{"feature":"N022","body":"x","author":"boss"}`, nil, http.StatusBadRequest},
		"form post":         {"adam", `{"feature":"N022","body":"x"}`, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, http.StatusUnsupportedMediaType},
		"other origin":      {"adam", `{"feature":"N022","body":"x"}`, map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		"cross-site fetch":  {"adam", `{"feature":"N022","body":"x"}`, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		"same-origin fetch": {"adam", `{"feature":"N022","body":"ok"}`, map[string]string{"Origin": "https://dash.example", "Sec-Fetch-Site": "same-origin"}, http.StatusCreated},
	} {
		if w := post(tc.user, "/traceability/comments", tc.body, tc.hdr); w.Code != tc.code {
			t.Errorf("%s: %d, want %d (%s)", name, w.Code, tc.code, strings.TrimSpace(w.Body.String()))
		}
	}

	id := "/traceability/comments/" + itoa(c.ID)
	if w := post("eve", id, `{"handled":true}`, nil); w.Code != http.StatusForbidden {
		t.Errorf("handled by a stranger: %d, want 403", w.Code)
	}
	if w := post("adam", id, `{}`, nil); w.Code != http.StatusBadRequest {
		t.Errorf("handled without value: %d, want 400", w.Code)
	}
	if w := post("adam", "/traceability/comments/99999", `{"handled":true}`, nil); w.Code != http.StatusNotFound {
		t.Errorf("unknown comment: %d, want 404", w.Code)
	}
	w = post("boss", id, `{"handled":true}`, nil)
	json.Unmarshal(w.Body.Bytes(), &c)
	if w.Code != 200 || c.HandledBy != "boss" || c.HandledAt == "" {
		t.Fatalf("admin handles: %d %+v", w.Code, c)
	}
	w = post("adam", id, `{"handled":false}`, nil)
	c = comment{}
	json.Unmarshal(w.Body.Bytes(), &c)
	if w.Code != 200 || c.HandledBy != "" || c.HandledAt != "" {
		t.Fatalf("author reopens: %d %+v", w.Code, c)
	}

	w = traceReq(tr, "GET", "/traceability/comments", "eve", "", nil)
	var list []comment
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != 200 || len(list) != 2 || list[0].ID != c.ID {
		t.Fatalf("list: %d %v %s", w.Code, err, w.Body)
	}
	if w := traceReq(tr, "DELETE", "/traceability/comments", "adam", "", nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: %d, want 405", w.Code)
	}
}

func TestTraceabilityCommentsOff(t *testing.T) {
	tr := newTestTraceability(t, false)
	if w := traceReq(tr, "POST", "/traceability/comments", "adam", `{"feature":"N022","body":"x"}`, nil); w.Code != http.StatusNotFound {
		t.Errorf("POST with comments off: %d, want 404", w.Code)
	}
	if !strings.Contains(traceReq(tr, "GET", "/traceability", "adam", "", nil).Body.String(), `"comments":false`) {
		t.Error("page does not say comments are off")
	}
}

func TestCommentStorePersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.db")
	s, err := openCommentStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.add("P001", "adam", "hello", time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	s.db.Close()
	s, err = openCommentStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	list, err := s.list()
	if err != nil || len(list) != 1 || list[0].Body != "hello" || list[0].Created != "2026-12-09T12:00:00Z" {
		t.Fatalf("after reopen: %v %+v", err, list)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }
