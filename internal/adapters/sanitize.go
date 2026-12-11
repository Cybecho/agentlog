package adapters

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Field length limits (in runes) for evidence that leaves the machine.
const (
	MaxFirstRequestRunes  = 300
	MaxLastReplyTailRunes = 500
	MaxSnippetRunes       = 200
	MaxTitleRunes         = 200
	MaxFilesTouched       = 30
	MaxPathRunes          = 300

	// Redacted replaces any detected secret.
	Redacted = "[REDACTED]"
)

type redactRule struct {
	re   *regexp.Regexp
	repl string
}

// Order matters: specific token formats first, then generic key=value forms.
var redactRules = []redactRule{
	// PEM private keys.
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`), Redacted},
	// JWTs (header.payload.signature) and bare base64 JSON blobs starting with eyJ.
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]{5,}`), Redacted},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_\-+/=]{16,}`), Redacted},
	// OpenAI / Anthropic style keys (sk-..., sk-ant-..., sk-proj-...).
	{regexp.MustCompile(`\bsk-[A-Za-z0-9][A-Za-z0-9_\-]{15,}`), Redacted},
	// GitHub tokens.
	{regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}`), Redacted},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`), Redacted},
	// Google API keys.
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{30,}`), Redacted},
	// Slack tokens.
	{regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9\-]{8,}`), Redacted},
	// AWS access key IDs.
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), Redacted},
	// Authorization: Bearer <token>.
	{regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._~+/\-]{8,}=*`), "$1 " + Redacted},
	// URL credentials scheme://user:pass@host.
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://[^/\s:@]+):[^/\s@]+@`), "$1:" + Redacted + "@"},
	// key=value / key: value secrets.
	{regexp.MustCompile(`(?i)\b(password|passwd|pwd|passphrase|secret|client[_-]?secret|token|access[_-]?token|refresh[_-]?token|auth[_-]?token|api[_-]?key|apikey|access[_-]?key|private[_-]?key)(["']?\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s"'&,;]+)`), "$1$2" + Redacted},
}

var (
	genericHomeRe = regexp.MustCompile(`(?:/home|/Users)/[^/\s"'<>:]+`)
	winHomeRe     = regexp.MustCompile(`(?i)[a-z]:\\Users\\[^\\\s"'<>:]+`)
	spaceRe       = regexp.MustCompile(`\s+`)
)

// Sanitizer masks secrets, anonymizes home paths, and bounds field lengths.
type Sanitizer struct {
	home string
}

// NewSanitizer builds a sanitizer for the given home directory (may be empty).
func NewSanitizer(home string) *Sanitizer {
	home = strings.TrimRight(home, "/\\")
	if home == "/" {
		home = ""
	}
	return &Sanitizer{home: home}
}

// Redact masks API keys, tokens, JWTs, bearer credentials and password assignments.
func Redact(s string) string {
	for _, r := range redactRules {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}

// HomePath replaces the home directory prefix (and any other user home) with "~".
func (z *Sanitizer) HomePath(s string) string {
	if z != nil && z.home != "" {
		s = replaceHome(s, z.home)
		if real, err := filepath.EvalSymlinks(z.home); err == nil && real != z.home {
			s = replaceHome(s, real)
		}
	}
	s = genericHomeRe.ReplaceAllString(s, "~")
	s = winHomeRe.ReplaceAllString(s, "~")
	return s
}

func replaceHome(s, home string) string {
	if home == "" || !strings.Contains(s, home) {
		return s
	}
	var b strings.Builder
	for {
		i := strings.Index(s, home)
		if i < 0 {
			b.WriteString(s)
			break
		}
		end := i + len(home)
		// Only replace when the match ends at a path boundary.
		if end == len(s) || s[end] == '/' || s[end] == '\\' || !isPathChar(s[end]) {
			b.WriteString(s[:i])
			b.WriteString("~")
		} else {
			b.WriteString(s[:end])
		}
		s = s[end:]
	}
	return b.String()
}

func isPathChar(c byte) bool {
	return c == '.' || c == '-' || c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// Text redacts secrets and anonymizes home paths, collapsing whitespace.
func (z *Sanitizer) Text(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = Redact(s)
	s = z.HomePath(s)
	s = spaceRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

// FirstRequest returns a sanitized first user request (<= 300 runes).
func (z *Sanitizer) FirstRequest(s string) string {
	return TruncateRunes(z.Text(s), MaxFirstRequestRunes)
}

// LastReplyTail returns the sanitized tail of the last reply (<= 500 runes).
func (z *Sanitizer) LastReplyTail(s string) string {
	return TailRunes(z.Text(s), MaxLastReplyTailRunes)
}

// Snippet returns a sanitized snippet (<= 200 runes).
func (z *Sanitizer) Snippet(s string) string {
	return TruncateRunes(z.Text(s), MaxSnippetRunes)
}

// Title returns a sanitized title (<= 200 runes).
func (z *Sanitizer) Title(s string) string {
	return TruncateRunes(z.Text(s), MaxTitleRunes)
}

// Path sanitizes one file path.
func (z *Sanitizer) Path(p string) string {
	p = strings.TrimSpace(strings.ToValidUTF8(p, ""))
	if p == "" {
		return ""
	}
	p = z.HomePath(Redact(p))
	return TruncateRunes(p, MaxPathRunes)
}

// Files sanitizes, de-duplicates (order preserving) and caps a list of file paths at 30.
func (z *Sanitizer) Files(files []string) []string {
	if len(files) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(files))
	out := make([]string, 0, min(len(files), MaxFilesTouched))
	for _, f := range files {
		p := z.Path(f)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
		if len(out) >= MaxFilesTouched {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Project sanitizes a project name derived from a cwd (basename only).
func (z *Sanitizer) Project(cwd string) string {
	cwd = strings.TrimRight(strings.TrimSpace(cwd), "/\\")
	if cwd == "" {
		return ""
	}
	if z != nil && z.home != "" && cwd == z.home {
		return "~"
	}
	base := cwd
	if i := strings.LastIndexAny(cwd, "/\\"); i >= 0 {
		base = cwd[i+1:]
	}
	return TruncateRunes(Redact(base), 120)
}

// Tools sanitizes tool names (keys) and drops empty ones.
func (z *Sanitizer) Tools(tools map[string]int) map[string]int {
	if len(tools) == 0 {
		return nil
	}
	out := make(map[string]int, len(tools))
	for k, v := range tools {
		k = TruncateRunes(strings.TrimSpace(Redact(k)), 80)
		if k == "" || v <= 0 {
			continue
		}
		out[k] += v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// TruncateRunes cuts s to at most n runes without splitting a UTF-8 sequence.
func TruncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// TailRunes keeps the last n runes of s.
func TailRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	total := utf8.RuneCountInString(s)
	if total <= n {
		return s
	}
	skip := total - n
	i := 0
	for pos := range s {
		if i == skip {
			return s[pos:]
		}
		i++
	}
	return s
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
