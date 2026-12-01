package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// An explicit operator-reviewed export is the trust boundary for arbitrary
// text. Only an attempt ID and digest enter the manifest; never a client path.
type reviewedLogs struct {
	dir  string
	pins map[string]string
}

func readPins(file string) (reviewedLogs, error) {
	var p reviewedLogs
	p.dir = filepath.Dir(file)
	b, e := os.ReadFile(file)
	if e != nil {
		return p, e
	}
	if e = json.Unmarshal(b, &p.pins); e != nil {
		return p, fmt.Errorf("invalid reviewed-log manifest")
	}
	for k, v := range p.pins {
		if !hexID(k) || !hexID(v) {
			return p, fmt.Errorf("invalid reviewed-log pin")
		}
	}
	return p, nil
}
func hexID(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}
func (p reviewedLogs) read(id string) (Transcript, error) {
	const maxBytes = 2 << 20
	file := filepath.Join(p.dir, id+".txt")
	var t Transcript
	pin, ok := p.pins[id]
	if !ok || !hexID(id) {
		return t, errLogArchive
	}
	st, e := os.Lstat(file)
	if e != nil || !st.Mode().IsRegular() {
		return t, errLogArchive
	}
	if st.Size() > maxBytes {
		return t, errLogLimit
	}
	f, e := os.Open(file)
	if e != nil {
		return t, errLogArchive
	}
	defer f.Close()
	opened, e := f.Stat()
	if e != nil || !os.SameFile(st, opened) {
		return t, errLogArchive
	}
	b, e := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if e != nil || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 || fmt.Sprintf("%x", sha256.Sum256(b)) != pin {
		return t, errLogArchive
	}
	if len(b) > maxBytes || bytes.Count(b, []byte{'\n'}) > 15000 {
		return t, errLogLimit
	}
	t.Rows = []TranscriptRow{}
	for len(b) > 0 {
		line, rest, _ := bytes.Cut(b, []byte{'\n'})
		t.Total++
		t.Rows = append(t.Rows, TranscriptRow{Start: t.Total, End: t.Total, Text: string(bytes.TrimSuffix(line, []byte{'\r'}))})
		b = rest
	}
	return t, nil
}
