package keywords

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type token struct {
	key     string // normalized key (lower-case for Latin)
	surface string // form shown as the label
}

var (
	codeBlockRe  = regexp.MustCompile("(?s)```.*?(?:```|$)")
	inlineCodeRe = regexp.MustCompile("`[^`]*`")
	redactedRe   = regexp.MustCompile(`\[REDACTED[^\]]*\]`)
	urlRe        = regexp.MustCompile(`(?i)\b(?:[a-z][a-z0-9+.-]*://|www\.)\S+`)
	emailRe      = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	ipRe         = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`)
	uuidRe       = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	runRe        = regexp.MustCompile(`[가-힣]+|[A-Za-z0-9]+(?:[-_][A-Za-z0-9]+)*`)
	driveRe      = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	fileNameRe   = regexp.MustCompile(`(?i)^[\w.-]+\.(?:go|md|mdx|txt|json|jsonl|ya?ml|toml|js|mjs|cjs|jsx|ts|tsx|py|rs|java|kt|swift|dart|c|h|cc|cpp|hpp|cs|rb|php|sh|bash|zsh|ps1|bat|sql|html?|css|scss|csv|tsv|xlsx?|docx?|pptx?|pdf|png|jpe?g|gif|svg|webp|mp4|mov|mp3|wav|zip|tar|gz|tgz|log|env|ini|cfg|conf|lock|xml|db|sqlite|ipynb|hwpx?|arb|tf|vue|svelte)$`)
	hexRe        = regexp.MustCompile(`^[0-9a-f]{7,}$`)
)

// rawTokens strips code, links and identifiers from text and returns the
// remaining Hangul and Latin/digit runs ("codex에서" -> "codex", "에서").
func rawTokens(text string) []string {
	t := codeBlockRe.ReplaceAllString(text, " ")
	t = inlineCodeRe.ReplaceAllString(t, " ")
	for _, re := range []*regexp.Regexp{redactedRe, urlRe, emailRe, uuidRe, ipRe} {
		t = re.ReplaceAllString(t, " ")
	}
	var out []string
	for _, f := range strings.Fields(t) {
		w := strings.Trim(f, "\"'()[]{}<>,;:!?.…“”‘’「」『』·*#~|=+")
		if w == "" || isPathLike(w) {
			continue
		}
		out = append(out, runRe.FindAllString(w, -1)...)
	}
	return out
}

func isPathLike(w string) bool {
	if strings.HasPrefix(w, "/") || strings.HasPrefix(w, "~") || strings.HasPrefix(w, "./") ||
		strings.HasPrefix(w, "../") || strings.Contains(w, `\`) || driveRe.MatchString(w) || strings.Count(w, "/") >= 2 {
		return true
	}
	base := strings.TrimRightFunc(w, isHangul)
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	return fileNameRe.MatchString(base)
}

func isHangul(r rune) bool { return r >= '가' && r <= '힣' }

func hangulRuns(text string) []string {
	var out []string
	for _, w := range rawTokens(text) {
		if r, _ := utf8.DecodeRuneInString(w); isHangul(r) {
			out = append(out, w)
		}
	}
	return out
}

// tokenize returns the normalized keyword tokens of one request.
func tokenize(text string, corpus map[string]bool) []token {
	var out []token
	for _, w := range rawTokens(text) {
		if r, _ := utf8.DecodeRuneInString(w); isHangul(r) {
			if k, ok := normalizeHangul(w, corpus); ok {
				out = append(out, token{key: k, surface: k})
			}
			continue
		}
		if k, ok := normalizeLatin(w); ok {
			out = append(out, token{key: k, surface: w})
		}
	}
	return out
}

func normalizeLatin(w string) (string, bool) {
	k := strings.ToLower(w)
	if len(k) < 2 || enStop[k] {
		return "", false
	}
	digits, letters := 0, 0
	for _, r := range k {
		switch {
		case unicode.IsDigit(r):
			digits++
		case unicode.IsLetter(r):
			letters++
		}
	}
	switch {
	case letters == 0: // numbers, versions like 1-2
		return "", false
	case digits > 0 && hexRe.MatchString(k): // commit hashes
		return "", false
	case digits > 0 && len(k) >= 16: // ids and keys
		return "", false
	}
	return k, true
}

// Korean normalization: stage A removes unambiguous endings (하다/되다
// forms, multi-letter particles, 을/를); stage B removes an ambiguous
// one-letter ending only when the remaining word occurs on its own in the
// corpus, so 스포티파이, 회의, 경로 or 메모리 stay intact.
var (
	verbEndings = byLength([]string{
		"해주세요", "해주시겠어요", "해주실래요", "해줄래요", "해줄래", "해주라", "해주고", "해주면", "해줘요", "해줘",
		"해봐줘", "해봐요", "해봐", "해보자", "해보고", "해볼까", "해보려고", "하고싶어", "하고싶은데", "하고싶다", "하고싶음",
		"하려고", "하려는", "하려면", "하는데", "하는지", "하는거", "하는", "하고", "하면", "하면서", "하기", "하자", "하지",
		"하게", "하도록", "하다", "하니", "하나요", "합니다", "합시다", "해요", "해서", "해도", "해야", "했는데", "했어요",
		"했어", "했다", "했던", "했고", "했지만", "했음", "한다", "한데", "할까", "할래", "할게", "할수", "할때", "할거",
		"됩니다", "된다", "되는데", "되는", "되고", "되면", "되어", "되었", "되서", "돼서", "돼요", "됐어", "됐는데", "됐다",
		"되지", "되게", "될까", "시켜줘", "시켜", "된", "될", "됨", "돼",
	})
	multiParticles = byLength([]string{
		"에서는", "에서도", "에서의", "으로는", "으로도", "으로의", "에게서", "한테서", "이라고", "이라는", "이라도",
		"에서", "으로", "까지", "부터", "한테", "에게", "께서", "처럼", "마다", "조차", "밖에", "이랑", "라도", "에는",
		"에도", "와는", "과는", "로는", "로도", "이란", "라는", "라고", "을", "를",
	})
	ambiguousEndings = []string{"이", "가", "은", "는", "도", "로", "의", "만", "에", "와", "과", "들", "한", "할", "함", "해", "하"}
	predicateEnds    = []string{"줘", "줘요", "주세요", "주라", "줄래", "는데", "은데", "인데", "니다", "세요", "어요", "아요",
		"여요", "었어", "았어", "였어", "겠어", "려고", "는지", "을까", "할까", "나요", "까요", "싶어", "싶다", "싶음", "싶은", "보자", "봐", "봐요", "볼까"}
	predicateHeads = []string{"있", "없", "안되", "안돼", "안된", "못하", "못해"}
)

func byLength(ss []string) []string {
	sort.SliceStable(ss, func(i, j int) bool { return utf8.RuneCountInString(ss[i]) > utf8.RuneCountInString(ss[j]) })
	return ss
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func stageA(w string) string {
	for range 4 {
		changed := false
		for _, e := range verbEndings {
			if stem, ok := strings.CutSuffix(w, e); ok && runeLen(stem) >= 2 {
				w, changed = stem, true
				break
			}
		}
		if !changed {
			for _, p := range multiParticles {
				min := 1
				if p == "을" {
					min = 2 // 마을, 가을
				}
				if stem, ok := strings.CutSuffix(w, p); ok && runeLen(stem) >= min {
					w, changed = stem, true
					break
				}
			}
		}
		if !changed {
			return w
		}
	}
	return w
}

func normalizeHangul(w string, corpus map[string]bool) (string, bool) {
	if particleWord[w] || koStop[w] {
		return "", false
	}
	// Predicates are judged after stage A so 설치해줘 keeps 설치.
	w = stageA(w)
	for range 2 {
		changed := false
		for _, e := range ambiguousEndings {
			if stem, ok := strings.CutSuffix(w, e); ok && runeLen(stem) >= 2 && corpus[stem] {
				w, changed = stem, true
				break
			}
		}
		if !changed {
			break
		}
	}
	if runeLen(w) < 2 || koStop[w] || particleWord[w] || isPredicate(w) {
		return "", false
	}
	return w, true
}

func isPredicate(w string) bool {
	if koPredicates[w] {
		return true
	}
	for _, e := range predicateEnds {
		if strings.HasSuffix(w, e) {
			return true
		}
	}
	for _, h := range predicateHeads {
		if strings.HasPrefix(w, h) && runeLen(w) <= 5 {
			return true
		}
	}
	return false
}

func set(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}

var particleWord = set("에서", "으로", "까지", "부터", "한테", "에게", "께서", "처럼", "마다", "조차", "밖에", "이랑",
	"라도", "에는", "에도", "이나", "이란", "라는", "라고", "보다", "하고", "에서는", "으로는")

var koStop = set(
	"안에", "대해서", "말고", "만들어서", "아래", "전반적", "이거", "그거", "저거", "이것", "그것", "저것", "여기", "거기", "저기", "지금", "현재", "관련", "그리고", "대한", "대해",
	"위해", "위한", "통해", "그냥", "일단", "혹시", "이제", "다시", "너무", "정말", "진짜", "어떻게", "어떤", "무엇", "뭔가",
	"이런", "그런", "저런", "이렇게", "그렇게", "저렇게", "우리", "내가", "나는", "제가", "저는", "너는", "당신", "모든",
	"또는", "하지만", "그래서", "그러면", "그럼", "근데", "그런데", "같이", "다음", "먼저", "이번", "해당", "경우", "정도",
	"부분", "하나", "계속", "아직", "바로", "전부", "모두", "많이", "조금", "약간", "한번", "다른", "같은", "이상", "이하",
	"가장", "제일", "최대한", "자세히", "제대로", "그대로", "좋은", "많은", "새로", "새로운", "각각", "어디", "언제", "누가",
	"왜냐", "만약", "아마", "확실히", "보통", "항상", "자주", "가끔", "방금", "오늘", "내일", "어제", "이후", "이전", "그거랑",
	"이거랑", "뭐야", "뭐지", "뭔데", "이게", "그게", "저게", "거의", "또한", "및", "등등", "부탁", "부탁해", "감사", "고마워",
	"해줘", "해봐", "하기", "하자", "이건", "그건", "저건", "이를", "이와", "그리", "모든걸", "전체적으로", "대충",
)

var koPredicates = set("있는데", "없는데", "안되는데", "안돼", "알려줘", "봐줘", "만들어줘", "찾아줘", "있어", "없어", "같아",
	"같은데", "됐어", "했어", "싶어", "원해", "좋아", "좋겠어", "맞아", "아니", "아니야", "그래", "응", "네", "예", "있음",
	"없음", "있다", "없다", "같다", "좋다", "된다", "한다", "하는", "되는", "있는", "없는", "해서", "하면", "되면", "하고")

var enStop = set(
	"a", "an", "the", "and", "or", "but", "if", "then", "so", "to", "of", "in", "on", "at", "by", "for", "with",
	"from", "as", "is", "are", "was", "were", "be", "been", "being", "am", "do", "does", "did", "done", "have", "has",
	"had", "it", "its", "this", "that", "these", "those", "there", "here", "me", "my", "we", "our", "us", "you",
	"your", "he", "she", "they", "them", "their", "his", "her", "what", "which", "who", "whom", "how", "why", "when",
	"where", "can", "could", "will", "would", "should", "shall", "may", "might", "must", "not", "no", "yes", "ok",
	"okay", "please", "pls", "just", "also", "about", "into", "out", "up", "down", "all", "any", "some", "more",
	"most", "very", "too", "than", "only", "now", "let", "lets", "like", "want", "need", "thanks", "thank", "hi",
	"hello", "hey", "use", "user", "files", "attached", "im", "dont", "cant", "via", "etc", "vs", "each", "other", "such", "same", "own", "again",
)
