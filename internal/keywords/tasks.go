package keywords

import "strings"

type taskKind struct {
	key, label string
	terms      []string // Korean: substring of the text; Latin: token prefix
}

// taskKinds is in tie-break priority order; etc is the fallback.
var taskKinds = []taskKind{
	{"fix", "오류 해결", []string{"오류", "에러", "버그", "안돼", "안 돼", "안되", "안 되", "실패", "고쳐", "고치", "수정", "해결", "깨져", "깨짐", "먹통", "디버그", "error", "bug", "fix", "fail", "crash", "debug", "broken"}},
	{"install", "설치·세팅", []string{"설치", "세팅", "셋업", "설정", "연동", "업데이트", "업그레이드", "깔아", "install", "setup", "configure", "config", "upgrade", "plugin", "mcp"}},
	{"infra", "서버·네트워크", []string{"서버", "네트워크", "도커", "배포", "포트", "방화벽", "도메인", "인증서", "프록시", "클라우드", "쿠버네티스", "docker", "deploy", "ssh", "dns", "vpn", "tailscale", "nginx", "aws", "k8s", "kubernetes", "proxy", "server"}},
	{"media", "디자인·이미지·영상", []string{"디자인", "이미지", "사진", "영상", "동영상", "비디오", "썸네일", "로고", "그림", "아이콘", "배너", "렌더", "블렌더", "음성", "오디오", "design", "image", "video", "figma", "blender", "logo", "icon", "audio"}},
	{"write", "글쓰기·문서", []string{"글쓰기", "글을", "글 써", "글 작성", "블로그", "작성", "문서", "보고서", "요약", "번역", "포스팅", "원고", "기사", "윤문", "이메일", "write", "blog", "docs", "readme", "summary", "translate", "email"}},
	{"research", "조사·검색", []string{"조사", "검색", "찾아", "리서치", "알아봐", "비교", "추천", "트렌드", "시장", "research", "search", "compare"}},
	{"build", "개발·구현", []string{"구현", "개발", "만들어", "만들기", "코드", "기능", "추가", "리팩터", "리팩토링", "스크립트", "웹사이트", "implement", "build", "refactor", "feature", "api", "app", "code", "script"}},
	{"files", "파일·데이터 정리", []string{"파일", "폴더", "데이터", "정리", "엑셀", "백업", "옮겨", "압축", "변환", "디렉토리", "시트", "데이터베이스", "csv", "pdf", "excel", "backup", "convert", "file", "folder"}},
	{"check", "확인·점검", []string{"확인", "점검", "체크", "검토", "리뷰", "테스트", "상태", "모니터", "검증", "check", "review", "test", "verify", "status", "audit"}},
	{"explain", "질문·설명", []string{"설명", "뭐야", "뭔가요", "뭐지", "무엇", "알려줘", "질문", "차이", "어떻게", "의미", "이유", "왜", "?", "explain", "what", "how", "why"}},
}

const etcKey = "etc"

// ValidKind reports whether key names a task kind other than the fallback.
func ValidKind(key string) bool {
	for _, k := range taskKinds {
		if k.key == key {
			return true
		}
	}
	return false
}

func taskLabel(key string) string {
	for _, k := range taskKinds {
		if k.key == key {
			return k.label
		}
	}
	return "기타"
}

// classify picks one task kind for a request: from its text first, then
// from the title; requests matching nothing are etc.
func classify(text, title string) string {
	for _, s := range []string{text, title} {
		if k := bestKind(s); k != "" {
			return k
		}
	}
	return etcKey
}

func bestKind(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	lower := strings.ToLower(s)
	var latin []string
	for _, w := range rawTokens(lower) {
		if w[0] < 0x80 {
			latin = append(latin, w)
		}
	}
	best, bestN := "", 0
	for _, k := range taskKinds {
		n := 0
		for _, t := range k.terms {
			if t[0] < 0x80 && t != "?" {
				for _, w := range latin {
					if strings.HasPrefix(w, t) {
						n++
						break
					}
				}
			} else if strings.Contains(lower, t) {
				n++
			}
		}
		if n > bestN {
			best, bestN = k.key, n
		}
	}
	return best
}
