package main

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A scrubber belongs to one ordered stream, never to a request or a pool of
// streams. It retains framing information, not lines or credential values.
type logScrubber struct {
	lost, yaml        bool
	end               string // exact, unprefixed PEM footer or simple heredoc terminator
	stripTabs         bool   // shell <<- permits leading TABs on its terminator
	jsonStack         []byte
	pending, indented bool
	indent            int
}

const scrubLineLimit = 32 << 10

var (
	scrubEscape         = regexp.MustCompile(`\\(?:x[[:xdigit:]]{2}|u[[:xdigit:]]{4}|U[[:xdigit:]]{8}|[0-7]{3})`)
	scrubSGR            = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	scrubProviderID     = regexp.MustCompile(`(?i)(?:\bgh[pousr]_|\bgithub_pat_|\bxox[baprs]-|\bAIza[[:alnum:]_-]{10,}|\b(?:AKIA|ASIA)[0-9A-Z]{12,}|\bsha256~|\bsk-(?:proj-)?[[:alnum:]_-]{8,})`)
	scrubPEM            = regexp.MustCompile(`-----BEGIN ([A-Z0-9][A-Z0-9 -]{0,63})-----`)
	scrubHere           = regexp.MustCompile(`<<-?\s*(?:'([A-Za-z_][A-Za-z0-9_]{0,63})'|"([A-Za-z_][A-Za-z0-9_]{0,63})"|([A-Za-z_][A-Za-z0-9_]{0,63}))\s*$`)
	scrubEnv            = regexp.MustCompile(`(?i)(?:\b(?:printenv|export -p|declare -[px])\b|(?:^|[+:;$|]\s*)\s*(?:env|set|setenv)\s*(?:$|[;|>])|\b(?:environment|env)\s+(?:dump|vars|variables)\b|\b(?:environment(?: variables| dump)?|env(?: vars| dump|iron)?)\s*(?:[:={\[]|$)|\b(?:dump(?:ing)?|begin|start of)\s+(?:the )?(?:env|environment)\b)`)
	scrubDump           = regexp.MustCompile(`(?i)(?:\b(?:kubectl|oc)\b.*\bget\s+secrets?\b|\b(?:kubectl|oc)\b.*\bconfig\s+view\b|\b(?:cat|echo|printf|base64)\s+.*(?:kubeconfig|\$[^ ]*(?:token|pass|key|secret|credential))|\b(?:secrets|credentials|kubeconfig)\s*:$)`)
	scrubEnvEntry       = regexp.MustCompile(`(?:^|[\s:+])(?:export\s+|declare -x\s+)?[A-Z_][A-Z0-9_]*=`)
	scrubTimeBoundary   = regexp.MustCompile(`^(?:time="[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.+Z-]+" level=(?:debug|info|warning|error|fatal) msg=|[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.+Z-]+[ \t]+(?:Normal|Warning)[ \t]+)`)
	scrubStackBoundary  = regexp.MustCompile(`^(?:goroutine [0-9]+ \[[a-zA-Z0-9 ,]+\]:|(?:panic|fatal error): .+|(?:testing|runtime)\.[a-zA-Z_][a-zA-Z_0-9]*\(.*\)|FAIL[ \t]+[A-Za-z0-9_./-]+[ \t]+[0-9.]+s)$`)
	scrubManifest       = regexp.MustCompile(`(?i)(?:["']?(?:apiVersion|metadata|clusters|contexts|current-context|users|stringData|binaryData|data|kubeconfig|imagePullSecrets)["']?\s*:\s*|["']?kind["']?\s*:\s*["']?(?:Secret|Config)\b|\btype\s*:\s*(?:Opaque|kubernetes\.io/)\b)`)
	scrubName           = regexp.MustCompile(`(?i)pass(?:word|wd|phrase)|(?:^|[_-]|\b)pass\s*[:=]|\bpwd\b|token|secret|credential|authorization|authenticate|\bauth\b|kubeconfig|docker_auth_config|[._-]auth\b|bearer|\bbasic(?:\s+\S|\s*$)|cookie|(?:api|access|account|signing|encryption|private|public|ssh|client)[-_ .]?key|(?:tls|client)[-_.]?(?:crt|cert|key)|certificate|\bkey\s*[=:]|(?:^|[_-])key\s*[=:]|\busername\b|\buser\s*[:=]|\bsession(?:id)?\s*[:=]|\.dockerconfigjson|\bssh-(?:rsa|ed25519)\b`)
	scrubOption         = regexp.MustCompile(`(?:^|\s)(?:--(?:user|header|proxy-user|oauth2-bearer|cert|key|from-literal|form|authfile|identity-file)(?:\s|=|$)|-[uH](?:\S|\s|$))`)
	scrubShortOption    = regexp.MustCompile(`(?:^|[\s/])(?:curl|wget|sshpass|mysql|redis-cli|(?:\w+[ -])*login)\b.*\s-[uHpba](?:\S|\s|$)`)
	scrubURL            = regexp.MustCompile(`(?:[a-zA-Z][a-zA-Z0-9+.-]*:)?//[^\s/?#]*@|[^\s/:@]+:[^\s/:@]+@[\w.-]+|[?&](?i:(?:sig(?:nature)?|code|key|auth|sid|ticket|session(?:id)?|policy|x-amz-[\w-]+|[^&=#\s]*%[^&=#\s]*)=)`)
	scrubJWT            = regexp.MustCompile(`(?:[A-Za-z0-9_-]{4,}\.){2}[A-Za-z0-9_-]{8,}|eyJ[A-Za-z0-9_-]+\.`)
	scrubChunk          = regexp.MustCompile(`[A-Za-z0-9_/+\-]{6,}={0,2}`)
	scrubJSONKey        = regexp.MustCompile(`\{\s*"`)
	scrubRunnerBoundary = regexp.MustCompile(`^(?:=== (?:RUN|CONT|PAUSE) +Test[[:alnum:]_/.-]+|--- (?:PASS|FAIL|SKIP): Test[[:alnum:]_/.-]+ \([0-9.]+s\)|=== Running (?:cluster-scoped E2E tests|namespace-scoped E2E tests|upstream argo-rollouts E2E tests|rollouts OpenShift route plugin E2E tests) ===)$`)
	scrubDangling       = regexp.MustCompile(`(?i)(?:pass(?:word|wd|phrase)|secret|token|api[-_]?key|authorization|credential|cookie|bearer|basic)["']?\s*$`)
	scrubPadded         = regexp.MustCompile(`(?:^|[^\w/+\-])[A-Za-z0-9/+_-]{2,}={1,2}(?:$|[\s"'.,;)}\]])`)
	scrubBareKey        = regexp.MustCompile(`(?i)^[-\w.]+\s*:\s*(?:[|>][-+1-9]{0,2})?(?:\s*#.*)?$`)
	scrubMapping        = regexp.MustCompile(`[-\w.]+["']?\s*:(?:\s|$)`)
	scrubPlainMapping   = regexp.MustCompile(`^[-\w.]+\s*:`)
	scrubEnvName        = regexp.MustCompile(`(?i)\bname\s*:\s*\S`)
	scrubHex            = regexp.MustCompile(`^[a-fA-F0-9]{16,}$`)
	scrubBlock          = regexp.MustCompile(`:\s*[|>][-+1-9]{0,2}(?:\s*#.*)?\s*$`)
	scrubPending        = regexp.MustCompile(`(?:[:=]|(?:^|\s)--?[A-Za-z][\w-]*|(?i:\bbearer|\bbasic))\s*(?:#.*)?$`)
)

// jsonFragment tracks only structural delimiters outside strings. No input is
// buffered. On malformed/ambiguous framing, quarantine to the end of stream.
func (s *logScrubber) jsonFragment(line string) {
	quoted, escaped := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quoted {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				quoted = false
			}
			continue
		}
		switch c {
		case '"':
			quoted = true
		case '{', '[':
			if len(s.jsonStack) >= 64 {
				s.lost = true
				return
			}
			s.jsonStack = append(s.jsonStack, c)
		case '}', ']':
			n := len(s.jsonStack)
			if n == 0 || (c == '}') != (s.jsonStack[n-1] == '{') {
				s.lost = true
				return
			}
			s.jsonStack = s.jsonStack[:n-1]
			if tail := strings.TrimSpace(line[i+1:]); n == 1 && tail != "" && tail != "'" {
				s.lost = true
				return
			}
		}
	}
	if quoted {
		s.lost = true
	}
}

func scrubOpaque(line string) bool {
	if scrubProviderID.MatchString(line) {
		return true
	}
	if strings.Contains(line, ".") && scrubJWT.MatchString(line) || strings.Contains(line, "=") && scrubPadded.MatchString(line) {
		return true
	}
	// Bound false positives on prose and ordinary source paths. A lone long
	// word is ambiguous; padded, mixed-case and digit-heavy runs in prose are
	// also suspect. Short arbitrary strings need surrounding sensitive context.
	trimmed := strings.TrimSpace(line)
	for _, loc := range scrubChunk.FindAllStringIndex(line, -1) {
		w := line[loc[0]:loc[1]]
		if strings.HasSuffix(w, "=") && (loc[1] == len(line) || strings.ContainsRune(" \t\"'.,;)]}", rune(line[loc[1]]))) {
			return true
		}

		upper, lower, digit := 0, 0, 0
		for _, r := range w {
			if r >= 'A' && r <= 'Z' {
				upper++
			}
			if r >= 'a' && r <= 'z' {
				lower++
			}
			if r >= '0' && r <= '9' {
				digit++
			}
		}
		// Some short unpadded base64 words look just like identifiers. Test for
		// text in the decoded bytes without retaining or displaying them. Only
		// probe short runs; the longer-run rules below cover binary data.
		if len(w) <= 64 && upper > 0 && lower > 0 {
			enc := base64.RawStdEncoding
			if strings.ContainsAny(w, "-_") {
				enc = base64.RawURLEncoding
			}
			var buf [48]byte
			n, err := enc.Decode(buf[:], []byte(w))
			if err == nil && n >= 4 && utf8.Valid(buf[:n]) && bytes.IndexFunc(buf[:n], func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
				return true
			}
		}
		if scrubHex.MatchString(w) || (upper >= 2 && lower >= 2 && digit > 0 && !strings.Contains(w, "/")) ||
			len(w) >= 16 && (trimmed == w || (upper >= 4 && !strings.Contains(w, "/")) || (!strings.ContainsAny(w, "/-_") && len(w) >= 32)) {
			return true
		}
	}
	return false
}

// line accepts one physical line (with or without its newline). On rejection
// the returned text is always empty. Do not fall back to the original bytes.
func (s *logScrubber) line(raw []byte, overlong bool) (string, bool) {
	// Even in quarantine an actual empty physical line discloses nothing.
	if !overlong && (len(raw) == 0 || len(raw) <= 2 && (string(raw) == "\n" || string(raw) == "\r\n")) {
		return "", false
	}
	if s.lost {
		return "", true
	}
	if overlong || len(raw) > scrubLineLimit+2 {
		s.lost = true
		return "", true
	}
	if bytes.HasSuffix(raw, []byte("\n")) {
		raw = bytes.TrimSuffix(raw, []byte("\n"))
		raw = bytes.TrimSuffix(raw, []byte("\r"))
	}
	if len(raw) > scrubLineLimit {
		s.lost = true
		return "", true
	}
	if bytes.IndexByte(raw, 0x1b) >= 0 {
		raw = scrubSGR.ReplaceAll(raw, nil)
	}
	if !utf8.Valid(raw) || bytes.IndexFunc(raw, func(r rune) bool { return r != '\t' && !unicode.IsPrint(r) }) >= 0 {
		s.lost = true
		return "", true
	}
	line := string(raw)
	t := strings.TrimSpace(line)
	if line == "" {
		return "", false
	}
	if s.end != "" {
		footer := line
		if s.stripTabs {
			footer = strings.TrimLeft(footer, "\t")
		}
		if footer == s.end {
			s.stripTabs = false
			s.end = ""
		}
		return "", true
	}
	if len(s.jsonStack) > 0 {
		s.jsonFragment(line)
		return "", true
	}
	if s.yaml {
		// A scalar inside a YAML mapping is indented. Only recognize exact,
		// column-zero test harness boundaries, never markers inside a value.
		if scrubRunnerBoundary.MatchString(line) || scrubStackBoundary.MatchString(line) || scrubTimeBoundary.MatchString(line) {
			s.yaml = false
		} else {
			if line == "..." {
				s.yaml = false
			}
			return "", true
		}
	}
	if t == "" {
		return line, false
	}
	indent := len(line) - len(strings.TrimLeft(line, " \t"))
	// A withheld value can itself open a block, so don't return early here.
	seqItem := t == "-" || strings.HasPrefix(t, "- ")
	waiting := s.pending
	hide := waiting || s.indented && (indent > s.indent || indent == s.indent && seqItem)
	if strings.HasPrefix(t, "#") && (s.pending || s.indented) {
		return "", true
	}
	s.pending = false
	if indent < s.indent || indent == s.indent && !seqItem {
		s.indented = false
	}
	if scrubEnv.MatchString(line) || scrubDump.MatchString(line) {
		s.lost = true
		return "", true
	}
	// Ginkgo closes a captured timeline with this literal. It is not a shell heredoc.
	if t == "<< End Timeline" || t == "<< Timeline" {
		return line, false
	}
	if strings.Contains(line, "<<") {
		m := scrubHere.FindStringSubmatch(line)
		if m == nil || strings.Count(line, "<<") != 1 {
			s.lost = true
		} else {
			s.end = strings.Clone(m[1] + m[2] + m[3])
			s.stripTabs = strings.Contains(m[0], "<<-")
		}
		return "", true
	}
	if m := scrubPEM.FindStringSubmatch(line); m != nil {
		s.end = "-----END " + m[1] + "-----"
		return "", true
	}
	if strings.Contains(t, "-----BEGIN") {
		s.lost = true
		return "", true
	}
	// Recognize complete outer JSON framing before matching individual keys.
	jsonArray := false
	if strings.HasPrefix(t, "[") {
		rest := strings.TrimSpace(t[1:])
		jsonArray = rest == "" || strings.IndexByte(`[{]"`, rest[0]) >= 0
	}
	if strings.HasPrefix(t, "{") || jsonArray {
		s.jsonFragment(t)
		return "", true
	}
	if ix := scrubJSONKey.FindStringIndex(t); ix != nil {
		s.jsonFragment(t[ix[0]:])
		if len(s.jsonStack) > 0 {
			s.lost = true
		}
		return "", true
	}
	if strings.HasSuffix(t, "{") || strings.HasSuffix(t, "[") {
		s.lost = true
		return "", true
	}
	if t == "---" || strings.HasPrefix(t, "%YAML ") || scrubManifest.MatchString(line) {
		s.yaml = true
		return "", true
	}
	if strings.Contains(t, `\`) && scrubEscape.MatchString(t) {
		s.lost = true
		return "", true
	}
	sensitive := scrubName.MatchString(line) || scrubOption.MatchString(line) || scrubShortOption.MatchString(line) || scrubURL.MatchString(line) || scrubEnvEntry.MatchString(line)
	block := scrubBlock.MatchString(line)
	if sensitive || hide || block {
		// Per-line logger prefixes destroy YAML indentation. Do not try to infer a
		// dedent if the header wasn't an unprefixed simple mapping.
		if (block || sensitive && strings.HasSuffix(t, ":")) && !scrubBareKey.MatchString(t) {
			s.lost = true
		}
		if sensitive && (block || strings.HasSuffix(t, ":")) && scrubMapping.MatchString(t) && !scrubName.MatchString(scrubPlainMapping.FindString(t)) {
			s.lost = true
		}
		if sensitive && scrubEnvName.MatchString(t) {
			s.yaml = true
		}
		// Do not guess a shell quote/continuation boundary in arbitrary output.
		if (strings.HasSuffix(t, "\\") || strings.Count(t, "[") > strings.Count(t, "]") || strings.Count(t, "{") > strings.Count(t, "}") || strings.Count(t, "`")%2 != 0) || strings.Count(line, `"`)%2 != 0 || strings.Count(line, `'`)%2 != 0 {
			s.lost = true
		}
		if waiting && !s.indented {
			s.indent = indent
			s.indented = true
		}
		if sensitive || block {
			s.pending = scrubPending.MatchString(t) || scrubDangling.MatchString(t) || block
			if !s.indented && (s.pending || block || scrubPlainMapping.MatchString(t)) {
				s.indent = indent
				s.indented = true
			}
		}
		return "", true
	}
	if scrubOpaque(line) {
		return "", true
	}
	return line, false
}
