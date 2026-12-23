package keywords

import (
	"regexp"
	"strings"
)

var (
	userReqOpenRe  = regexp.MustCompile(`(?i)^<USER_REQUEST>`)
	userReqEndRe   = regexp.MustCompile(`(?i)</USER_REQUEST|<ADDITIONAL_METADATA`)
	partialTagRe   = regexp.MustCompile(`</?[A-Za-z_]*$`)
	leadingTagRe   = regexp.MustCompile(`^<[A-Za-z][A-Za-z0-9_:.-]*(?:[\s/>]|$)`)
	roleEnRe       = regexp.MustCompile(`(?i)^you\s+are\b`)
	skillLinkRe    = regexp.MustCompile(`\[\$?[^\[\]]*\]\([^()\s]*SKILL\.md\)`)
	commandRe      = regexp.MustCompile(`^[$/][A-Za-z][A-Za-z0-9_:-]*(?:\s+|$)`)
	automatedHeads = []string{
		"guardian review",
		"you are omx",
		"private instruction profile",
		"다음 json을",
		"<openbot_",
		"[important: the user has invoked",
		"## referenced chatgpt conversation",
		"authentication diagnostic only",
	}
	// Model connection checks ("Reply with exactly OK.").
	pingRe = regexp.MustCompile(`(?i)^reply\s+(?:with\s+)?(?:exactly|just|only)\b`)
	// Attachment blocks appended by the client; the cap may cut them off.
	attachRe = regexp.MustCompile(`(?i)(?:---\s*attached context\s*---|\[attached files?:|#\s*files mentioned by the user).*$`)
)

// extractUserText returns the user-written body of a first request.
// user=false means the text was produced by a tool or another agent
// (a wrapper tag or a known automated header).
func extractUserText(raw string) (text string, user bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	if hasAutomatedHead(s) {
		return "", false
	}
	if loc := userReqOpenRe.FindStringIndex(s); loc != nil {
		body := s[loc[1]:]
		if end := userReqEndRe.FindStringIndex(body); end != nil {
			body = body[:end[0]]
		} else {
			// The 300-rune cap may cut the closing tag in half.
			body = partialTagRe.ReplaceAllString(body, "")
		}
		body = collapse(body)
		if hasAutomatedHead(body) {
			return "", false
		}
		body = collapse(attachRe.ReplaceAllString(body, ""))
		if pingRe.MatchString(body) {
			return "", false
		}
		return stripCommands(body), true
	}
	if leadingTagRe.MatchString(s) {
		return "", false
	}
	body := collapse(attachRe.ReplaceAllString(collapse(s), ""))
	if pingRe.MatchString(body) {
		return "", false
	}
	return stripCommands(body), true
}

// stripCommands removes skill links and leading slash/dollar commands the
// user typed ("$plan", "/goal", "[$name](…/SKILL.md)"), keeping the rest.
func stripCommands(s string) string {
	s = collapse(skillLinkRe.ReplaceAllString(s, " "))
	for {
		// A path such as "/home/x" does not match: '/' may not follow.
		loc := commandRe.FindStringIndex(s)
		if loc == nil {
			return s
		}
		s = strings.TrimSpace(s[loc[1]:])
	}
}

func hasAutomatedHead(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	for _, h := range automatedHeads {
		if strings.HasPrefix(l, h) {
			return true
		}
	}
	return false
}

// isAutomatedTitle reports titles that mark a session as automated.
func isAutomatedTitle(title string) bool { return hasAutomatedHead(title) }

// isRoleDirective matches role prompts ("You are …", "너는 … 담당/작업 규칙").
func isRoleDirective(text string) bool {
	if roleEnRe.MatchString(text) {
		return true
	}
	if !strings.HasPrefix(text, "너는 ") {
		return false
	}
	head := clipRunes(text, 120)
	return strings.Contains(head, "담당") || strings.Contains(head, "작업 규칙")
}

// isChatTitle reports chat-room names used as titles ("Bot Chat",
// "Group: a · b", "OpenBot · OpenBot"); they say nothing about the task.
func isChatTitle(title string) bool {
	l := strings.ToLower(title)
	if l == "bot chat" || strings.HasPrefix(l, "bot chat ") || strings.HasPrefix(l, "group:") {
		return true
	}
	parts := strings.Split(title, " · ")
	if len(parts) < 2 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(parts[0]), "openbot") {
		return true
	}
	for _, p := range parts[1:] {
		if strings.TrimSpace(p) != strings.TrimSpace(parts[0]) {
			return false
		}
	}
	return true
}

// repeatKey is the first RepeatPrefix runes of a long request; short
// requests (<= RepeatPrefix runes) never count as automated repeats.
func repeatKey(text string) string {
	r := []rune(text)
	if len(r) <= RepeatPrefix {
		return ""
	}
	return string(r[:RepeatPrefix])
}

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }
