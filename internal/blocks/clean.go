package blocks

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// pathPlaceholder matches unexpanded workspace variables seen in agent file lists.
var pathPlaceholder = regexp.MustCompile(`(?i)\$\{(?:w|wd|dir|path|workspace|cwd|pwd|root|home)\}`)

// noisyProjects are filesystem leaves that are not real project names.
// Intentional labels (spaces, non-ASCII, multi-character names) are kept.
var noisyProjects = map[string]bool{
	"d": true, "e": true, "g": true, "~": true,
	"tmp": true, "temp": true, "cache": true, "state": true,
	".": true, "..": true, "/": true,
}

// genericDirs are wrapper directories skipped while inferring a project
// from an absolute path, when a more specific child follows.
var genericDirs = map[string]bool{
	"sbu": true, "src": true, "work": true, "workspace": true, "workspaces": true,
	"projects": true, "project": true, "repos": true, "repo": true, "code": true,
	"git": true, "github": true, "dev": true, "documents": true, "desktop": true,
	"downloads": true, "home": true, "users": true, "opt": true, "srv": true,
	"mnt": true, "tmp": true, "temp": true, "var": true, "data": true,
	"cache": true, "state": true,
}

// CleanFilePath strips unexpanded placeholders, stray quotes, and duplicate
// slashes. Home-directory folding stays with the view layer.
func CleanFilePath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.Trim(p, " \t\"'`")
	p = pathPlaceholder.ReplaceAllString(p, "")
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	p = strings.TrimSpace(p)
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	if p == "" || p == "/" || p == "." {
		return ""
	}
	return p
}

// NoisyProject reports filesystem-derived buckets that should not be their
// own project. Names with spaces or non-ASCII letters are never noisy.
func NoisyProject(name string) bool {
	name = strings.Trim(strings.ToLower(strings.TrimSpace(name)), " \t\r\n\"'`")
	if name == "" {
		return true
	}
	if noisyProjects[name] {
		return true
	}
	if utf8.RuneCountInString(name) == 1 && name[0] < 128 {
		return true
	}
	return false
}

// KeepProjectLabel reports whether name is an intentional project or bot label.
func KeepProjectLabel(name string) bool {
	if _, ok := IdentityProject(name); ok {
		return true
	}
	name = strings.Trim(name, " \t\r\n\"'`")
	if name == "" {
		return false
	}
	for _, r := range name {
		if r > 127 || unicode.IsSpace(r) {
			return true
		}
	}
	return !NoisyProject(name)
}

// IdentityProject recognizes a fleet identity such as "grokbot/빌더 봇".
// The slash is a namespace separator, not a filesystem path: the "grokbot/"
// prefix and the bot name are both kept, including when the bot name is
// Korean, contains spaces, or would be a noisy path leaf on its own ("tmp").
func IdentityProject(name string) (string, bool) {
	name = strings.Trim(name, " \t\r\n\"'`")
	lower := strings.ToLower(name)
	const prefix = "grokbot/"
	if !strings.HasPrefix(lower, prefix) {
		return "", false
	}
	rest := strings.TrimSpace(name[len(prefix):])
	if rest == "" || strings.ContainsAny(rest, `/\`) {
		return "", false
	}
	return name[:len(prefix)] + rest, true
}

// ResolveProject keeps intentional labels (including grokbot/<bot> identities
// and Korean names) and replaces noisy path leaves with a name inferred from
// touched files. It never reduces "grokbot/빌더 봇" to the last segment.
func ResolveProject(name string, files []string) string {
	name = strings.Trim(name, " \t\r\n\"'`")
	if id, ok := IdentityProject(name); ok {
		return id
	}
	if KeepProjectLabel(name) {
		return name
	}
	if inf := InferProject(files); KeepProjectLabel(inf) {
		return inf
	}
	return ""
}

// InferProject votes on the first meaningful directory of each absolute path.
// Relative paths are ignored.
func InferProject(files []string) string {
	counts := map[string]int{}
	var order []string
	for _, f := range files {
		dir := parentDir(foldHome(CleanFilePath(f)))
		if dir == "" {
			continue
		}
		segs := pathSegs(dir)
		if segs == nil {
			continue
		}
		cand := ""
		for i, s := range segs {
			if s == "" {
				continue
			}
			generic := genericDirs[strings.ToLower(s)] || strings.HasPrefix(s, ".")
			if generic && i < len(segs)-1 {
				continue
			}
			cand = s
			break
		}
		if cand == "" || !KeepProjectLabel(cand) && NoisyProject(cand) {
			continue
		}
		if counts[cand] == 0 {
			order = append(order, cand)
		}
		counts[cand]++
	}
	best := ""
	for _, c := range order {
		if best == "" || counts[c] > counts[best] {
			best = c
		}
	}
	return best
}

func pathSegs(dir string) []string {
	switch {
	case strings.HasPrefix(dir, "~/"):
		return strings.Split(dir[2:], "/")
	case strings.HasPrefix(dir, "/"):
		return strings.Split(dir[1:], "/")
	default:
		parts := strings.Split(dir, "/")
		if len(parts[0]) != 2 || parts[0][1] != ':' || len(parts) < 2 {
			return nil
		}
		return parts[1:]
	}
}

func parentDir(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "~" {
		return ""
	}
	if i := strings.LastIndex(p, "/"); i >= 0 {
		if i == 0 {
			return ""
		}
		return p[:i]
	}
	return ""
}

func foldHome(p string) string {
	segs := strings.Split(p, "/")
	switch {
	case p == "/root" || strings.HasPrefix(p, "/root/"):
		return "~" + strings.TrimPrefix(p, "/root")
	case len(segs) >= 3 && segs[0] == "" && (segs[1] == "home" || segs[1] == "Users") && segs[2] != "":
		return strings.Join(append([]string{"~"}, segs[3:]...), "/")
	case len(segs) >= 3 && len(segs[0]) == 2 && segs[0][1] == ':' && strings.EqualFold(segs[1], "Users") && segs[2] != "":
		return strings.Join(append([]string{"~"}, segs[3:]...), "/")
	default:
		return p
	}
}

// CleanTitle replaces raw system-prompt titles with a short snippet or the
// first concise line. Ordinary titles are returned trimmed.
func CleanTitle(title string, snippets []string) string {
	title = strings.TrimSpace(title)
	if !looksLikePrompt(title) {
		return clipRunes(title, 180)
	}
	for _, sn := range snippets {
		sn = clipRunes(strings.TrimSpace(sn), 80)
		if sn != "" && !looksLikePrompt(sn) {
			return sn
		}
	}
	for _, line := range strings.Split(title, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || looksLikePrompt(line) {
			continue
		}
		if utf8.RuneCountInString(line) <= 80 {
			return line
		}
	}
	return clipRunes(firstLine(title), 80)
}

func looksLikePrompt(title string) bool {
	if title == "" {
		return false
	}
	if strings.Contains(title, "작업 규칙") || strings.Contains(title, "[작업 규칙") {
		return true
	}
	if strings.Contains(title, "\n") && utf8.RuneCountInString(title) > 120 {
		return true
	}
	if strings.HasPrefix(title, "너는 ") && utf8.RuneCountInString(title) > 80 {
		return true
	}
	return utf8.RuneCountInString(title) > 240
}

func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n])) + "…"
}

// PreferOutcome keeps the more severe explicit outcome (failed > incomplete > completed).
func PreferOutcome(a, b string) string {
	if outcomeRank(b) > outcomeRank(a) {
		return normalizeOutcome(b)
	}
	return normalizeOutcome(a)
}

func normalizeOutcome(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if protocol.ValidOutcome(s) {
		return s
	}
	return ""
}

func outcomeRank(s string) int {
	switch normalizeOutcome(s) {
	case protocol.OutcomeFailed:
		return 3
	case protocol.OutcomeIncomplete:
		return 2
	case protocol.OutcomeCompleted:
		return 1
	default:
		return 0
	}
}

// InferOutcome returns a block outcome. explicit wins when it is a known value.
// Otherwise a block dominated by tool errors is failed, an open block or a
// block with leftover errors is incomplete, and a closed quiet block is completed.
func InferOutcome(explicit string, errors, toolCalls int, open bool) (status, source string) {
	if s := normalizeOutcome(explicit); s != "" {
		return s, "explicit"
	}
	if errors > 0 && (toolCalls == 0 || errors*2 >= toolCalls) {
		return protocol.OutcomeFailed, "inferred"
	}
	if open || errors > 0 {
		return protocol.OutcomeIncomplete, "inferred"
	}
	return protocol.OutcomeCompleted, "inferred"
}

// BlockOpen reports whether a block is still inside the idle gap of now.
func BlockOpen(endTS, now, gapSec int64) bool {
	if now <= 0 || gapSec <= 0 {
		return false
	}
	return endTS >= now-gapSec
}

// ToolCalls sums a tool-count map.
func ToolCalls(tools map[string]int) int {
	n := 0
	for _, v := range tools {
		n += v
	}
	return n
}
