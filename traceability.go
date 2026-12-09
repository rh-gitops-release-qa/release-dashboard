package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	_ "embed"

	_ "modernc.org/sqlite"
)

// The page template the snapshot is built from (tools/traceability/build.sh). With
// -traceability-data the dashboard fills it in per request from the JSON file git-sync
// keeps current (catalog-results traceability/data.json), so new data needs no new image.
//
//go:embed tools/traceability/template.html
var traceabilityTemplate string

const traceabilityHead = "<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n" +
	"<meta name=\"viewport\" content=\"width=device-width,initial-scale=1,viewport-fit=cover\">\n" +
	"<style>body{margin:0;font:14px system-ui,sans-serif}img{max-width:100%}[hidden]{display:none!important}</style>\n</head>\n<body>\n"

const traceabilityBackLink = `<a href="/" style="color:inherit">Release QA dashboard</a> · `

// escapedLT is the JSON escape for "<", spelled out so no editor or tool folds it back.
const escapedLT = "\\" + "u003c"

var featureID = regexp.MustCompile(`^[A-Z][0-9]{3}$`)

const (
	maxTraceabilityData = 32 << 20
	maxCommentRunes     = 4000
	maxCommentBody      = 64 << 10
	maxComments         = 50000
)

// traceability serves /traceability and, when a store is configured, its comments.
type traceability struct {
	dataPath  string        // live data; "" serves the embedded snapshot
	store     *commentStore // nil: comments off
	trustUser bool          // take the user from X-Forwarded-User (behind oauth-proxy)
	admins    []string      // may mark any comment handled
	hosts     []string      // Origin hosts accepted on writes, besides loopback

	mu    sync.Mutex
	stamp string // size and mtime of the cached data
	data  []byte // escaped for embedding
	ids   map[string]bool
}

func (t *traceability) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/traceability":
		t.page(w, r)
	case r.URL.Path == "/traceability/comments" && t.store != nil:
		if r.Method == http.MethodPost {
			t.addComment(w, r)
		} else if r.Method == http.MethodGet || r.Method == http.MethodHead {
			t.listComments(w, r)
		} else {
			w.Header().Set("Allow", "GET, HEAD, POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	case strings.HasPrefix(r.URL.Path, "/traceability/comments/") && t.store != nil:
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		t.setHandled(w, r, strings.TrimPrefix(r.URL.Path, "/traceability/comments/"))
	default:
		http.NotFound(w, r)
	}
}

// user is who is signed in: the proxy's X-Forwarded-User when it can be trusted, and
// "local" for someone running the dashboard on their own machine.
func (t *traceability) user(r *http.Request) string {
	if !t.trustUser {
		return "local"
	}
	return strings.TrimSpace(r.Header.Get("X-Forwarded-User"))
}

func (t *traceability) page(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Read only", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if t.dataPath == "" {
		http.ServeFileFS(w, r, assets, "traceability.html")
		return
	}
	data, _, err := t.load()
	if err != nil {
		log.Printf("traceability data: %v", err)
		http.Error(w, "traceability data unavailable", http.StatusServiceUnavailable)
		return
	}
	user := t.user(r)
	cfg, _ := json.Marshal(map[string]any{
		"comments": t.store != nil,
		"user":     user,
		"admin":    user != "" && slices.Contains(t.admins, user),
	})
	body := strings.NewReplacer("__BACKLINK__", traceabilityBackLink, "__DATA__", string(data), "__CONFIG__", string(cfg)).Replace(traceabilityTemplate)
	w.Write([]byte(traceabilityHead + body + "\n</body>\n</html>\n"))
}

// load returns the data, escaped for a <script> element, and the feature IDs in it,
// re-reading the file only when git-sync has replaced it.
func (t *traceability) load() ([]byte, map[string]bool, error) {
	st, err := os.Stat(t.dataPath)
	if err != nil {
		return nil, nil, err
	}
	stamp := strconv.FormatInt(st.Size(), 10) + "@" + st.ModTime().UTC().Format(time.RFC3339Nano)
	t.mu.Lock()
	defer t.mu.Unlock()
	if stamp == t.stamp {
		return t.data, t.ids, nil
	}
	if st.Size() > maxTraceabilityData {
		return nil, nil, fmt.Errorf("%s: %d bytes, over the %d limit", t.dataPath, st.Size(), maxTraceabilityData)
	}
	raw, err := os.ReadFile(t.dataPath)
	if err != nil {
		return nil, nil, err
	}
	var doc struct {
		Features []struct {
			ID string `json:"id"`
		} `json:"features"`
		Groups json.RawMessage `json:"groups"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", t.dataPath, err)
	}
	if len(doc.Features) == 0 || len(doc.Groups) == 0 {
		return nil, nil, fmt.Errorf("%s: no features or no groups", t.dataPath)
	}
	ids := make(map[string]bool, len(doc.Features))
	for _, f := range doc.Features {
		ids[f.ID] = true
	}
	// "<" only occurs inside JSON strings, where < means the same; without it nothing
	// in the data can close or reopen the <script> element.
	t.data = bytes.ReplaceAll(raw, []byte("<"), []byte(escapedLT))
	t.ids, t.stamp = ids, stamp
	return t.data, t.ids, nil
}

// writable checks what every write needs: a signed-in user, a JSON body (which a plain
// HTML form on another site cannot send), and, when the browser says where the request
// comes from, that it is this dashboard.
func (t *traceability) writable(w http.ResponseWriter, r *http.Request) (string, bool) {
	user := t.user(r)
	if user == "" {
		http.Error(w, "sign in to comment", http.StatusUnauthorized)
		return "", false
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
		return "", false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return "", false
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		host := ""
		if err == nil {
			host = strings.ToLower(u.Hostname())
		}
		if host != "127.0.0.1" && host != "localhost" && host != "::1" && !slices.Contains(t.hosts, host) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return "", false
		}
	}
	return user, true
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCommentBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return false
	}
	return true
}

func cleanComment(s string) (string, error) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if s == "" {
		return "", errors.New("empty comment")
	}
	if !utf8.ValidString(s) {
		return "", errors.New("comment is not valid UTF-8")
	}
	if utf8.RuneCountInString(s) > maxCommentRunes {
		return "", fmt.Errorf("comment longer than %d characters", maxCommentRunes)
	}
	if strings.IndexFunc(s, func(c rune) bool { return unicode.IsControl(c) && c != '\n' && c != '\t' }) >= 0 {
		return "", errors.New("comment contains control characters")
	}
	return s, nil
}

func (t *traceability) addComment(w http.ResponseWriter, r *http.Request) {
	user, ok := t.writable(w, r)
	if !ok {
		return
	}
	var in struct {
		Feature string `json:"feature"`
		Body    string `json:"body"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if !featureID.MatchString(in.Feature) {
		http.Error(w, "unknown feature", http.StatusBadRequest)
		return
	}
	if t.dataPath != "" {
		if _, ids, err := t.load(); err != nil || !ids[in.Feature] {
			http.Error(w, "unknown feature", http.StatusBadRequest)
			return
		}
	}
	body, err := cleanComment(in.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c, err := t.store.add(in.Feature, user, body, time.Now().UTC())
	if err != nil {
		log.Printf("add comment: %v", err)
		http.Error(w, "could not save the comment", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (t *traceability) setHandled(w http.ResponseWriter, r *http.Request, idText string) {
	user, ok := t.writable(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(idText, 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	var in struct {
		Handled *bool `json:"handled"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Handled == nil {
		http.Error(w, "expected {\"handled\": true|false}", http.StatusBadRequest)
		return
	}
	c, err := t.store.get(id)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		log.Printf("get comment %d: %v", id, err)
		http.Error(w, "could not read the comment", http.StatusInternalServerError)
		return
	}
	if c.Author != user && !slices.Contains(t.admins, user) {
		http.Error(w, "only the author or a dashboard admin can change this", http.StatusForbidden)
		return
	}
	by := ""
	if *in.Handled {
		by = user
	}
	if c, err = t.store.handle(id, by, time.Now().UTC()); err != nil {
		log.Printf("handle comment %d: %v", id, err)
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (t *traceability) listComments(w http.ResponseWriter, r *http.Request) {
	list, err := t.store.list()
	if err != nil {
		log.Printf("list comments: %v", err)
		http.Error(w, "could not read comments", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// comment is one row; HandledBy is empty while it is open.
type comment struct {
	ID        int64  `json:"id"`
	Feature   string `json:"feature"`
	Author    string `json:"author"`
	Body      string `json:"body"`
	Created   string `json:"created"`
	HandledBy string `json:"handled_by,omitempty"`
	HandledAt string `json:"handled_at,omitempty"`
}

// commentStore keeps comments in SQLite on the pod's volume. One connection: the
// dashboard is a single replica and writes are a handful a day.
type commentStore struct{ db *sql.DB }

func openCommentStore(path string) (*commentStore, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS comments (
		id INTEGER PRIMARY KEY,
		feature TEXT NOT NULL,
		author TEXT NOT NULL,
		body TEXT NOT NULL,
		created TEXT NOT NULL,
		handled_by TEXT NOT NULL DEFAULT '',
		handled_at TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &commentStore{db: db}, nil
}

const commentCols = "id, feature, author, body, created, handled_by, handled_at"

func scanComment(row interface{ Scan(...any) error }) (comment, error) {
	var c comment
	err := row.Scan(&c.ID, &c.Feature, &c.Author, &c.Body, &c.Created, &c.HandledBy, &c.HandledAt)
	return c, err
}

func (s *commentStore) add(feature, author, body string, now time.Time) (comment, error) {
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM comments`).Scan(&n); err != nil {
		return comment{}, err
	}
	if n >= maxComments {
		return comment{}, fmt.Errorf("store full (%d comments)", n)
	}
	res, err := s.db.Exec(`INSERT INTO comments (feature, author, body, created) VALUES (?, ?, ?, ?)`,
		feature, author, body, now.Format(time.RFC3339))
	if err != nil {
		return comment{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return comment{}, err
	}
	return s.get(id)
}

func (s *commentStore) get(id int64) (comment, error) {
	return scanComment(s.db.QueryRow(`SELECT `+commentCols+` FROM comments WHERE id = ?`, id))
}

func (s *commentStore) handle(id int64, by string, now time.Time) (comment, error) {
	at := ""
	if by != "" {
		at = now.Format(time.RFC3339)
	}
	if _, err := s.db.Exec(`UPDATE comments SET handled_by = ?, handled_at = ? WHERE id = ?`, by, at, id); err != nil {
		return comment{}, err
	}
	return s.get(id)
}

func (s *commentStore) list() ([]comment, error) {
	rows, err := s.db.Query(`SELECT ` + commentCols + ` FROM comments ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []comment{}
	for rows.Next() {
		c, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
