package web

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func do(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStaticAssets(t *testing.T) {
	h := NewHandler()
	cases := []struct {
		path     string
		ctPrefix string
		contains string
	}{
		{"/", "text/html", "<!DOCTYPE html>"},
		{"/index.html", "text/html", "app.js"},
		{"/app.css", "text/css", "--surface-container"},
		{"/app.js", "javascript", "/auth/status"},
		{"/static/app.js", "javascript", "'/api/v1'"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			rec := do(t, h, http.MethodGet, tc.path)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			ct := rec.Header().Get("Content-Type")
			if !strings.Contains(ct, tc.ctPrefix) {
				t.Fatalf("Content-Type = %q, want containing %q", ct, tc.ctPrefix)
			}
			if !strings.Contains(rec.Body.String(), tc.contains) {
				t.Fatalf("body does not contain %q", tc.contains)
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("missing nosniff header")
			}
		})
	}
}

func asset(t *testing.T, path string) string {
	t.Helper()
	rec := do(t, NewHandler(), http.MethodGet, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status = %d, want 200", path, rec.Code)
	}
	return rec.Body.String()
}

func assertContains(t *testing.T, name, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing %q", name, want)
		}
	}
}

func TestIndexRendersShell(t *testing.T) {
	index := asset(t, "/")
	assertContains(t, "index.html", index,
		`<title>AgentLog</title>`,
		// Root-absolute so nested SPA routes such as /devices/abc still load.
		`href="/app.css?v=`,
		`src="/app.js?v=`,
		`family=Alata`, `family=Instrument+Sans`, `family=Spline+Sans+Mono`, `family=Material+Symbols+Outlined`,
		`class="mobile-header"`, `id="mobile-menu"`, `id="mobile-theme-btn"`,
		`id="brand-version"`, `aria-label="주 메뉴"`, `id="nav-fleet-count"`,
		`id="sidebar-mini-cal"`, `id="sidebar-agent-legend"`, `id="sidebar-machines"`,
		`id="theme-toggle-btn"`, `⌘⇧L`, `id="logout-btn"`,
		`id="nav-prev"`, `id="nav-next"`, `id="nav-today"`, `id="page-title"`,
		`data-view="month"`, `data-view="week"`, `data-view="day"`,
		`id="login-modal"`,
	)

	// Primary navigation order, with the calendar as the first (landing) entry.
	last := -1
	for _, tab := range []string{"calendar", "journal", "timeline", "projects", "analytics", "devices", "settings"} {
		i := strings.Index(index, `data-tab="`+tab+`"`)
		if i <= last {
			t.Errorf("nav tab %q missing or out of order", tab)
		}
		last = i
	}
	if strings.Contains(index, `data-tab="dashboard"`) {
		t.Error("dashboard is folded into the devices view and must not be a nav entry")
	}
	assertContains(t, "app.js", asset(t, "/app.js"), `return TABS.indexOf(p) >= 0 ? p : 'calendar';`, `if (p === 'dashboard') return 'devices';`)
}

// Every id the script looks up must exist exactly once in the markup.
func TestScriptBindingsResolve(t *testing.T) {
	index := asset(t, "/")
	js := asset(t, "/app.js")

	ids := map[string]int{}
	for _, m := range regexp.MustCompile(`\sid="([^"]+)"`).FindAllStringSubmatch(index, -1) {
		ids[m[1]]++
	}
	for id, n := range ids {
		if n != 1 {
			t.Errorf("id %q declared %d times", id, n)
		}
	}
	refs := regexp.MustCompile(`'#([a-z][a-z0-9-]*[a-z0-9])[' ]`).FindAllStringSubmatch(js, -1)
	if len(refs) < 60 {
		t.Fatalf("only %d id references found; pattern is stale", len(refs))
	}
	for _, m := range refs {
		// Colour literals such as '#3b82f6' are not selectors.
		if regexp.MustCompile(`^[0-9a-f]{6}$`).MatchString(m[1]) {
			continue
		}
		if ids[m[1]] == 0 {
			t.Errorf("app.js references #%s, which index.html does not declare", m[1])
		}
	}

	for _, tab := range []string{"calendar", "journal", "timeline", "projects", "analytics", "devices", "settings"} {
		if ids["view-"+tab] != 1 {
			t.Errorf("missing view container for tab %q", tab)
		}
	}

	// Every data-action in the markup has a handler.
	for _, m := range regexp.MustCompile(`data-action="([^"]+)"`).FindAllStringSubmatch(index, -1) {
		if !strings.Contains(js, `act === '`+m[1]+`'`) {
			t.Errorf("data-action %q has no handler", m[1])
		}
	}
}

func TestStitchDesignTokens(t *testing.T) {
	css := asset(t, "/app.css")
	assertContains(t, "app.css", css,
		// dark
		"--surface: #0E0E11", "--surface-lowest: #000000", "--surface-low: #131317", "--surface-container: #19191E",
		"--surface-high: #1F1F26", "--surface-highest: #24252D", "--surface-bright: #2A2B35",
		"--on-surface: #E6E4EF", "--on-surface-variant: #ABAAB4", "--outline-variant: #474750",
		"--hairline: rgba(71, 71, 80, 0.55)", "--primary: #C8C5D0", "--error: #EC7C8A",
		// light
		"#FBF8FC", "#F5F2F8", "#EFEDF4", "#E9E7F0", "#E3E1EC", "#31323A", "#5E5E67", "#B2B1BB", "#5E5D67", "#FAF6FF",
		// agent brand and tonal containers
		"#f59e0b", "#FFB95F", "#653E00", "#FFDDB8",
		"#10b981", "#4EDEA3", "#005236", "#6FFBBE",
		"#6366f1", "#C0C1FF", "#2F2EBE", "#E1E0FF",
		"#06b6d4", "#4CD7F6", "#004E5C", "#ACEDFF",
		"#a855f7", "#DDB7FF", "#6900B3", "#F0DBFF",
		"#fb7185", "#FECDD3", "#9F1239", "#FFE4E6", ".ag-grokbot", ".accent-grokbot",
		// radii, shell and layout proportions
		"--r-sm: 2px", "--r: 3px", "--r-md: 4px", "--r-lg: 6px",
		"width: 240px", "max-width: 1160px", "minmax(0, 1fr) 300px", "min-height: 126px",
		"minmax(0, 1.4fr) minmax(0, 1fr)", "max-width: 512px",
		"prefers-reduced-motion",
	)
	// Self-contained: no CSS framework or third-party script.
	index := asset(t, "/")
	for _, bad := range []string{"cdn.tailwindcss.com", "<script src=\"http"} {
		if strings.Contains(index, bad) {
			t.Errorf("index.html must not load %q", bad)
		}
	}
}

func TestCalendarViews(t *testing.T) {
	assertContains(t, "index.html", asset(t, "/"),
		`id="month-kpis"`, `id="month-calendar"`, `id="month-agents"`, `이번 달 에이전트 작업 요약`,
		`id="cal-collector"`, `id="cal-agent"`, `id="cal-project"`, `id="cal-agent-chips"`,
		`id="cal-gap" type="range" min="5" max="60" step="5" value="15"`, `유휴 간격 병합`,
		`id="week-scroll"`, `주간 에이전트 토큰`, `id="cal-token-summary"`, `이번 주 에이전트 작업 요약`,
		`id="cal-infra"`, `인프라별 실행 내역`, `id="cal-anomalies"`,
	)
	assertContains(t, "app.js", asset(t, "/app.js"),
		`'총 활성 시간'`, `'작업 블록'`, `'일반 vs 캐시 토큰'`, `'이상 징후'`, `'에이전트 비중'`,
		`var WEEKDAYS = ['일', '월', '화', '수', '목', '금', '토'];`, `' · 오늘'`, `기록 없음`,
		`openDay(iso)`, `aria-pressed`, `state.agentsOff`, `dayLayout`, `length: 24`,
		`params.summary_only = 1`, `isSummary && prev && !prev._summaryOnly`,
	)
}

func TestJournalAndDetailDrawer(t *testing.T) {
	assertContains(t, "index.html", asset(t, "/"),
		`최근 6개월 활동 내역 · 잔디 클릭 시 해당 날짜로 이동`, `id="activity-strip"`,
		`오늘의 에이전트 작업 요약`, `id="daily-summary"`, `오늘의 인프라 분포`, `id="journal-infra"`,
		`id="j-q"`, `id="j-collector"`, `id="j-agent"`, `id="j-date"`,
		`data-action="journal-copy"`, `data-action="journal-export"`,
		`id="block-modal"`, `id="drawer"`,
	)
	assertContains(t, "app.js", asset(t, "/app.js"),
		`'/activity-days?months=6'`, `w < 26`, `wb_twilight`, `오전 (06:00–12:00)`, `오후 (12:00–18:00)`, `밤 / 심야 (18:00–06:00)`,
		`'개 파일'`, `한 줄 요약`, `AI 작업 요약`, `auto_awesome`, `/resummarize`, `병합된 하위 에이전트`, `branch: `,
		`도구 사용 내역`, `수정한 파일`, `토큰 세부 내역`,
		`['input', 'output', 'cache_read', 'cache_write', 'reasoning']`,
	)
}

func TestTimelineGantt(t *testing.T) {
	assertContains(t, "index.html", asset(t, "/"),
		`href="/timeline"`, `data-tab="timeline"`, `id="view-timeline"`, `id="timeline-gantt"`, `id="tl-kpis"`,
		`data-range="day" aria-pressed="true"`, `data-range="week"`, `data-range="month"`,
		`data-tl-mode="infra" aria-pressed="true"`, `data-tl-mode="project"`,
		`data-color="agent"`, `data-color="project"`, `id="tl-active-only" type="checkbox">`, `id="tl-split" type="checkbox">`,
		`id="tl-collector"`, `id="tl-agent"`, `id="tl-q"`,
	)
	assertContains(t, "app.js", asset(t, "/app.js"),
		`'/views/timeline'`, `merge_projects`, `tlRange: 'day'`, `infra_lanes`, `project_lanes`,
		`gantt-bar`, `gantt-now`, `gantt-link`, `packLanes`, `openBlock(b.block_id)`, `collector_ip`,
		`'활성 인프라'`, `jumpToProject`, `view === 'timeline'`,
	)
	assertContains(t, "app.css", asset(t, "/app.css"), `--gantt-head: 240px`, `position: sticky; left: 0`, `.gantt-bar`)
}

func TestProjectFolderExplorer(t *testing.T) {
	assertContains(t, "index.html", asset(t, "/"),
		`href="/projects"`, `data-tab="projects"`, `id="view-projects"`, `id="proj-kpis"`,
		`id="project-list"`, `id="folder-panel"`, `id="folder-tree"`, `id="project-blocks"`,
		`data-span="1"`, `data-span="30"`, `data-span="90"`, `data-merge="true" aria-pressed="true"`, `data-merge="false"`,
		`id="proj-collector"`, `id="proj-agent"`, `id="proj-q"`, `프로젝트, 폴더 경로 검색…`,
	)
	assertContains(t, "app.js", asset(t, "/app.js"),
		`'/views/projects'`, `merge_projects`, `projDays: 30`, `folder_tree`, `top_folders`, `agent_sec`,
		`'chevron_right'`, `'expand_more'`, `'탐지된 폴더 수'`, `' · 필터 해제'`, `view === 'projects'`,
	)
	assertContains(t, "app.css", asset(t, "/app.css"), `minmax(0, 1.15fr) minmax(0, 1fr)`, `.proj-card`)
}

func TestAnalyticsAndLogs(t *testing.T) {
	assertContains(t, "index.html", asset(t, "/"),
		`BI 매트릭스`, `실시간 서버 LOG`, `data-days="7"`, `data-days="14"`, `data-days="30"`, `data-days="90"`,
		`id="metric-collector"`, `id="metric-agent"`, `id="metric-kpis"`, `id="metric-trend"`, `id="metric-agents"`,
		`id="metric-infra"`, `id="metric-infra-toggle"`, `24시간 상세`, `id="metric-projects"`, `id="metric-chips"`,
		`id="log-levels"`, `id="log-event"`, `<option>export</option>`, `id="log-q"`, `id="log-refresh"`, `id="log-auto"`, `id="log-table"`,
	)
	assertContains(t, "app.js", asset(t, "/app.js"),
		`'/metrics'`, `'/logs'`, `function safeTZ`, `setInterval(loadLogs, 5000)`,
		`savings`, `timelapse`, `check_circle`, `'hub'`,
		`'새벽 (00–06)'`, `'오전 (06–12)'`, `'오후 (12–18)'`, `'심야 (18–24)'`, `[0, 6, 12, 18]`, `hourly_minutes`,
		`'프로젝트', '활성 시간', '총 토큰', '도구 호출', '오류율'`,
	)
}

func TestPairingDevicesAndSettings(t *testing.T) {
	assertContains(t, "index.html", asset(t, "/"),
		`id="pair-form"`, `id="pair-name"`, `id="pair-color"`, `id="pair-auto-approve" type="checkbox" checked`,
		`id="pair-countdown"`, `id="pending-list"`, `id="device-list"`, `id="device-status"`, `id="settings-form"`,
	)
	assertContains(t, "app.js", asset(t, "/app.js"),
		`'/pairing/codes'`, `auto_approve:`, `'/install.sh | sh -s -- '`, `'/install.ps1 | iex'`,
		`api('PATCH', '/collectors/'`, `/approve`, `/rotate`, `/revoke`, `api('GET', '/dashboard')`,
		`collector_ip`, `last_ip`, `infraTag`, `이름·색상 편집`, `런타임 상세`,
		`var RUNTIMES = ['claude', 'codex', 'hermes', 'antigravity', 'copilot', 'pi', 'grokbot'];`,
		`{ id: 'grokbot', label: 'Grokbot' }`, `['grokbot', 'Grokbot']`, `function safeTZ`,
		`api('PUT', '/settings'`, `'/auth/status'`, `fetch('/healthz'`,
	)
}

func TestExportUIAndClientCache(t *testing.T) {
	assertContains(t, "index.html", asset(t, "/"),
		`id="export-modal"`, `id="exp-from"`, `id="exp-to"`, `id="exp-collector"`, `id="exp-agent"`,
		`id="exp-project"`, `id="exp-q"`, `id="exp-btn-xlsx"`, `id="exp-btn-csv"`,
		`data-preset="today"`, `data-preset="7d"`, `data-preset="this-month"`, `data-preset="last-month"`,
		`data-preset="30d"`, `data-preset="90d"`,
		`data-action="open-export"`, `data-action="open-export-current"`, `data-action="open-export-journal"`,
		`data-action="open-export-bi"`, `data-action="journal-export-csv"`, `data-action="journal-export-xlsx"`,
		`data-action="refresh"`,
	)
	assertContains(t, "app.js", asset(t, "/app.js"),
		`'/export'`, `format: 'xlsx'`, `format: 'csv'`, `Content-Disposition`,
		`CACHE_TTL_HISTORY = 60000`, `CACHE_TTL_DATA = 30000`,
		`apiCache`, `apiInflight`, `cachedGet`, `invalidateCache`, `onRefresh`,
	)
}

func TestSafeRenderingAndNoBakedInData(t *testing.T) {
	js := asset(t, "/app.js")
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval("} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js must not use %q", bad)
		}
	}
	assertContains(t, "app.js", js, `createTextNode`, `textContent`)

	privateIP := regexp.MustCompile(`\b(192\.168|100\.\d{1,3}|10\.\d{1,3}|172\.(1[6-9]|2\d|3[01]))\.\d{1,3}\.\d{1,3}\b`)
	for _, path := range []string{"/", "/app.js", "/app.css"} {
		body := asset(t, path)
		if ip := privateIP.FindString(body); ip != "" {
			t.Errorf("%s contains a hardcoded private IP %s", path, ip)
		}
		for _, mock := range []string{"ryzen7900", "macmini-m4", "homelab-nas", "agentlog-core", "rust-indexer"} {
			if strings.Contains(body, mock) {
				t.Errorf("%s contains mock data %q", path, mock)
			}
		}
	}
}

func TestPasswordChangeSection(t *testing.T) {
	h := NewHandler()
	body := do(t, h, http.MethodGet, "/settings").Body.String()
	for _, want := range []string{
		`id="password-card"`,
		`보안 · 관리자 비밀번호 변경`,
		`id="pw-source"`,
		`id="pw-disabled"`,
		`id="password-form"`,
		`id="pw-current"`,
		`name="current_password"`,
		`autocomplete="current-password"`,
		`id="pw-new"`,
		`name="new_password"`,
		`minlength="8"`,
		`id="pw-confirm"`,
		`id="pw-error"`,
		`id="pw-success"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("settings view missing %q", want)
		}
	}
	// The password form must sit inside the settings view, not the generic settings form.
	settings := body[strings.Index(body, `id="view-settings"`):]
	if !strings.Contains(settings, `id="password-form"`) {
		t.Errorf("password form is not inside the settings view")
	}

	js := do(t, h, http.MethodGet, "/app.js").Body.String()
	for _, want := range []string{
		`'/auth/password'`,
		`current_password:`,
		`new_password:`,
		`password_source`,
		`proxy_header`,
		`비밀번호가 변경되었습니다. 다른 기기의 세션은 만료되었습니다.`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
}

func TestSPAFallback(t *testing.T) {
	h := NewHandler()
	for _, p := range []string{"/calendar", "/journal", "/timeline", "/projects", "/analytics", "/dashboard", "/devices/abc"} {
		rec := do(t, h, http.MethodGet, p)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", p, rec.Code)
		}
		if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s: want html fallback, got %q", p, rec.Header().Get("Content-Type"))
		}
	}
}

func TestNotFoundCases(t *testing.T) {
	h := NewHandler()
	if rec := do(t, h, http.MethodGet, "/missing.js"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing asset: status = %d, want 404", rec.Code)
	}
	rec := do(t, h, http.MethodGet, "/api/v1/unknown")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("api path: status = %d, want 404", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("api path must not fall back to HTML, got %q", rec.Header().Get("Content-Type"))
	}
}

func TestMethodNotAllowed(t *testing.T) {
	if rec := do(t, NewHandler(), http.MethodPost, "/"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHead(t *testing.T) {
	rec := do(t, NewHandler(), http.MethodHead, "/app.css")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestPathTraversalStaysInEmbed(t *testing.T) {
	rec := do(t, NewHandler(), http.MethodGet, "/../../web.go")
	if strings.Contains(rec.Body.String(), "package web") {
		t.Fatalf("source file leaked via traversal")
	}
}

// Every period chooser offers 전체 (all time), sent to the server as days=all / from=all.
func TestAllTimePeriodOptions(t *testing.T) {
	assertContains(t, "index.html", asset(t, "/"),
		`data-span="all"`, `data-days="all"`, `data-range="all"`, `data-preset="all"`,
	)
	assertContains(t, "app.js", asset(t, "/app.js"),
		`params.days = 'all'`, `days: 'all'`, `state.exportAll ? 'all'`, `months=all`,
	)
	if strings.Contains(asset(t, "/app.js"), "최대 366일") {
		t.Error("export modal still caps the range at 366 days")
	}
}

// Usability: state survives reload/Back, keyboard shortcuts, grouped exports.
func TestUsabilityAffordances(t *testing.T) {
	index := asset(t, "/")
	js := asset(t, "/app.js")
	assertContains(t, "index.html", index,
		`aria-keyshortcuts="/"`, `aria-keyshortcuts="t"`, `class="menu"`, `role="listbox"`, `class="shortcut-hint`,
	)
	assertContains(t, "app.js", js,
		// Back/Forward re-read the URL query before switching views.
		`window.addEventListener('popstate', function () {`, `state.pendingQuery = new URLSearchParams(location.search)`,
		// The query is applied before the header and history entry are written.
		"applyPendingQuery();\n    writePageURL(!!push);\n    loadTab(tab);",
		`function shortcut(e)`, `function emptyDay(`, `function errorBox(`, `localStorage.setItem('agentlog.prefs'`,
	)
}

func TestIndexVersionsAssetURLs(t *testing.T) {
	h := NewHandler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	for _, name := range []string{"app.css", "app.js"} {
		m := regexp.MustCompile(`"(/` + regexp.QuoteMeta(name) + `\?v=[0-9a-f]{12})"`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("index does not version %s", name)
		}
		asset := httptest.NewRecorder()
		h.ServeHTTP(asset, httptest.NewRequest(http.MethodGet, m[1], nil))
		if asset.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", m[1], asset.Code)
		}
	}
}
