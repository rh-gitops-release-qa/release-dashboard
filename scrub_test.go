package main

import (
	"encoding/base64"
	"strings"
	"testing"
)

// All input is constructed test text, never sampled environment or log data.
func TestScrubReadable(t *testing.T) {
	var s logScrubber
	for _, tc := range []struct{ in, want string }{
		{"", ""}, {"\r\n", ""}, {"\t", "\t"},
		{"\x1b[1;31mFAIL\x1b[0m: expected 4 replicas, got 2\r\n", "FAIL: expected 4 replicas, got 2"},
		{"\t/work/pkg/controller/reconcile_test.go:319 +0x185", "\t/work/pkg/controller/reconcile_test.go:319 +0x185"},
		{"+ kubectl get pods --namespace=example -o wide", "+ kubectl get pods --namespace=example -o wide"},
		{"go test -p 2 ./...", "go test -p 2 ./..."},
		{"PASS", "PASS"}, {"All 5 checks passed", "All 5 checks passed"},
		{"custom probe: status was not set", "custom probe: status was not set"},
	} {
		if got, hidden := s.line([]byte(tc.in), false); hidden || got != tc.want {
			t.Errorf("%q => %q, withheld=%t", tc.in, got, hidden)
		}
	}
}

func TestScrubSignals(t *testing.T) {
	const marker = "tiny-demo"
	blob := base64.StdEncoding.EncodeToString([]byte("made up opaque fixture string"))
	for _, in := range []string{
		"failure: api_key=" + marker, "DEBUG:X_CLIENT_SECRET=" + marker, "assert got authorization: Basic " + marker,
		"DEBUG:Be\x1b[32marer\x1b[0m " + marker, "+ login --password=" + marker, "+ curl -u sample:" + marker,
		"Set-Cookie: a=" + marker, "at https://x:" + marker + "@unit.invalid/a", "ERR:/foo?sig=" + marker,
		"GET /?%74ok=en&x=" + marker, "client-key-data: " + marker, `{"privateKey":"` + marker + `"}`,
		"tiny b64: eA==", "DEBUG:dGVzdGRhdGE", blob, "assertion:got=" + blob, "value:eyJmaXh0dXJl.e30.demo-only", "actual=DEMO_ONLY_NOT_A_VALUE",
	} {
		var s logScrubber
		if got, hidden := s.line([]byte(in), false); !hidden || got != "" {
			t.Errorf("failed to withhold synthetic case %q", in)
		}
	}
}

func TestScrubBlocks(t *testing.T) {
	// Each row is a fresh stream. All nonempty input lines except the final
	// diagnostic (where resume=true) MUST be withheld, even if trivially short.
	for _, tc := range []struct {
		name, body string
		resume     bool
	}{
		{"pem", "panic:-----BEGIN DEMO MATERIAL-----\none\n-----END OTHER MATERIAL-----\ntwo\n-----END DEMO MATERIAL-----", true},
		{"here", "+ cat <<-'DEMO_END'\nx\n  DEMO_END\ny\n\tDEMO_END", true},
		{"complex here", "+ cat <<A <<B\nx\nA\ny\nB", false},
		{"yaml", "apiVersion: v1\nkind: Secret\ndata:\n  a: x\n\nmetadata:\n  name: y\n...", true},
		{"config", "contexts:\n- context:\n    a: x\n---\nusers:\n- name: y", false},
		{"env", "+ env | sort\na=x\nPASS\n=\n\ny", false},
		{"json", "{\n  \"unremarkable\": {\"a\": \"} ]\"},\n  \"d\": [\n    \"x\"\n  ]\n}", true},
		{"bad json", "{\n]\nx", false},
		{"prefix json", "ERR:{\nERR:  a: x\nERR:}", false},
		{"next value", "--password\n\n# synthetic comment\nx", true},
		{"comment within sensitive mapping", "token:\n  first: x\n# separator\n  other: y", true},
		{"yaml scalar", "password: >-\n  x\n\n  y", true},
		{"yaml flow sequence", "token: [x,\ny]", false},
		{"yaml seq", "token:\n- x\n- y", true},
		{"prefixed scalar", "ERR:token: |\nERR:x\nERR:y", false},
		{"shell continuation", "tool --token \\\nx\ny", false},
		{"multiline quoted", "export TOKEN='x\n\ny'", false},
		{"manifest command", "kubectl get secret example -o jsonpath='{.data.a}'\nx", false},
		{"var print", "echo $DEMO_PASSWORD\nx\ny", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s logScrubber
			for i, in := range strings.Split(tc.body, "\n") {
				got, h := s.line([]byte(in+"\n"), false)
				if got != "" || h != (in != "") {
					t.Fatalf("unexpected disclosure or lost empty line at %d", i+1)
				}
			}
			got, h := s.line([]byte("ordinary diagnostic"), false)
			if h == tc.resume || (tc.resume && got != "ordinary diagnostic") || (!tc.resume && got != "") {
				t.Fatal("wrong framing after synthetic block")
			}
		})
	}
}

func TestScrubFramingLoss(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		overlong bool
	}{
		{"discarded", true}, {strings.Repeat("x", scrubLineLimit+1), false}, {"ERR\x1b[2K", false}, {"a\rb", false}, {"a\x00b", false}, {"broken\xff", false}, {"bidi\u202e", false}, {strings.Repeat("{", 65), false},
	} {
		var s logScrubber
		got, h := s.line([]byte(tc.raw), tc.overlong)
		if !h || got != "" {
			t.Fatal("invalid line visible")
		}
		if got, h = s.line([]byte("x"), false); !h || got != "" {
			t.Fatal("continued after losing framing")
		}
	}
}

func TestDiagnosticFormattingDoesNotHideLaterFailure(t *testing.T) {
	var s logScrubber
	for _, in := range []string{"+ VAR=\"staging-test\"", "+ [[ -z '' ]]", "+ kubectl patch deployment app -p '{\"spec\":{}}'", "<< Timeline"} {
		s.line([]byte(in), false)
	}
	want := "[FAILED] Expected replicas to become ready within 60s."
	if text, hidden := s.line([]byte(want), false); hidden || text != want {
		t.Fatal("normal diagnostics were quarantined")
	}
}
func TestYAMLContextRecovery(t *testing.T) {
	var s logScrubber
	for _, in := range []string{"---", "kind: Secret", "data:", "  --- PASS: TestSafe (1.2s)", "  example: small"} {
		if _, hidden := s.line([]byte(in), false); !hidden {
			t.Fatal("YAML should be redacted")
		}
	}
	if _, hidden := s.line([]byte("=== RUN   TestAnotherSuite"), false); hidden {
		t.Fatal("failed to recover at runner boundary")
	}
}
