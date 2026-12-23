package server

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

func TestExportCSV(t *testing.T) {
	loc := time.FixedZone("KST", 9*3600)
	start := time.Date(2026, 12, 10, 9, 15, 30, 0, loc).Unix()
	end := start + 750 // 12.5 minutes

	bs := []protocol.WorkBlock{
		{
			BlockID:        "blk_1",
			CollectorID:    "col-1",
			CollectorName:  "개발-워크스테이션",
			CollectorIP:    "192.0.2.10",
			Agent:          protocol.AgentClaude,
			RootThreadID:   "t1",
			ChildThreadIDs: []string{"t1-a", "t1-b"},
			Project:        "agentlog",
			Title:          "=SUM(A1:A10) 작업 제목",
			StartTS:        start,
			EndTS:          end,
			DurationSec:    750,
			EventCount:     7,
			Models:         []string{"claude-sonnet-4", "claude-haiku"},
			Tokens: protocol.TokenUsage{
				Input:      1000,
				Output:     500,
				CacheRead:  4000,
				CacheWrite: 200,
				Reasoning:  300,
			},
			FilesTouched: []string{"a.go", "b.go", "c.go"},
			Tools:        map[string]int{"read": 4, "edit": 2},
			Errors:       1,
			GitBranch:    "-feature/export",
			Anomalies: []protocol.AnomalyFlag{
				{Code: "token_spike", Label: "토큰 급증"},
				{Code: "custom_code", Label: ""},
			},
			RuleSummary: "규칙 요약",
			LLMSummary:  "LLM 한국어 요약 내용",
		},
		{
			BlockID:     "blk_2",
			CollectorID: "col-fallback",
			CollectorIP: "198.51.100.7",
			Agent:       protocol.AgentCodex,
			Project:     "+proj",
			Title:       "  @cmd()",
			StartTS:     start + 3600,
			EndTS:       start + 3600,
			DurationSec: 0,
			EventCount:  1,
			GitBranch:   "\tmain",
			RuleSummary: "\r규칙 기반 폴백 요약",
		},
	}

	raw, err := buildExportCSV(bs, loc)
	if err != nil {
		t.Fatalf("buildExportCSV: %v", err)
	}

	bom := []byte{0xEF, 0xBB, 0xBF}
	if !bytes.HasPrefix(raw, bom) {
		t.Fatalf("missing UTF-8 BOM prefix")
	}

	rows, err := csv.NewReader(bytes.NewReader(raw[len(bom):])).ReadAll()
	if err != nil {
		t.Fatalf("csv parse: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("want 3 rows (header + 2 blocks), got %d", len(rows))
	}
	if len(rows[0]) != 25 {
		t.Fatalf("want 25 header columns, got %d", len(rows[0]))
	}
	for i, want := range exportBlockHeaders {
		if rows[0][i] != want {
			t.Fatalf("header[%d]: want %q, got %q", i, want, rows[0][i])
		}
	}

	r1 := rows[1]
	wantR1 := []string{
		"2026-12-10",
		"09:15:30",
		"09:28:00",
		"12.5",
		"개발-워크스테이션",
		"192.0.2.10",
		"claude",
		"agentlog",
		"'=SUM(A1:A10) 작업 제목",
		"claude-sonnet-4, claude-haiku",
		"1000",
		"500",
		"4000",
		"200",
		"300",
		"1800",
		"6000",
		"7",
		"2",
		"1",
		"6",
		"3",
		"'-feature/export",
		"토큰 급증, custom_code",
		"LLM 한국어 요약 내용",
	}
	for i, want := range wantR1 {
		if r1[i] != want {
			t.Errorf("row1[%d] (%s): want %q, got %q", i, exportBlockHeaders[i], want, r1[i])
		}
	}

	r2 := rows[2]
	if r2[4] != "col-fallback" {
		t.Errorf("collector fallback: want col-fallback, got %q", r2[4])
	}
	if r2[7] != "'+proj" {
		t.Errorf("formula + sanitization: got %q", r2[7])
	}
	if r2[8] != "'  @cmd()" {
		t.Errorf("formula leading-space @ sanitization: got %q", r2[8])
	}
	if r2[22] != "'\tmain" {
		t.Errorf("formula tab sanitization: got %q", r2[22])
	}
	if r2[24] != "'\r규칙 기반 폴백 요약" {
		t.Errorf("rule fallback & CR sanitization: got %q", r2[24])
	}

	// Empty blocks must still emit BOM + 25 headers.
	emptyRaw, err := buildExportCSV(nil, loc)
	if err != nil {
		t.Fatalf("empty buildExportCSV: %v", err)
	}
	if !bytes.HasPrefix(emptyRaw, bom) {
		t.Fatalf("empty CSV missing UTF-8 BOM")
	}
	emptyRows, err := csv.NewReader(bytes.NewReader(emptyRaw[len(bom):])).ReadAll()
	if err != nil {
		t.Fatalf("empty csv parse: %v", err)
	}
	if len(emptyRows) != 1 || len(emptyRows[0]) != 25 {
		t.Fatalf("empty csv rows: want 1x25, got %dx%d", len(emptyRows), len(emptyRows[0]))
	}
}

type xmlWorksheet struct {
	XMLName   xml.Name `xml:"worksheet"`
	Dimension struct {
		Ref string `xml:"ref,attr"`
	} `xml:"dimension"`
	SheetViews struct {
		SheetView []struct {
			TabSelected string `xml:"tabSelected,attr"`
			Pane        *struct {
				YSplit      string `xml:"ySplit,attr"`
				TopLeftCell string `xml:"topLeftCell,attr"`
				State       string `xml:"state,attr"`
			} `xml:"pane"`
		} `xml:"sheetView"`
	} `xml:"sheetViews"`
	SheetData struct {
		Rows []struct {
			R     int `xml:"r,attr"`
			Cells []struct {
				R  string `xml:"r,attr"`
				T  string `xml:"t,attr"`
				S  int    `xml:"s,attr"`
				V  string `xml:"v"`
				IS struct {
					T string `xml:"t"`
				} `xml:"is"`
			} `xml:"c"`
		} `xml:"row"`
	} `xml:"sheetData"`
	AutoFilter *struct {
		Ref string `xml:"ref,attr"`
	} `xml:"autoFilter"`
}

func readZipEntries(t *testing.T, raw []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	entries := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		entries[f.Name] = data
	}
	return entries
}

func validateAllXML(t *testing.T, entries map[string][]byte) {
	t.Helper()
	for name, data := range entries {
		dec := xml.NewDecoder(bytes.NewReader(data))
		for {
			_, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("invalid XML in %s: %v\ncontent: %s", name, err, string(data))
			}
		}
	}
}

func TestExportXLSX(t *testing.T) {
	loc := time.FixedZone("KST", 9*3600)
	day1 := time.Date(2026, 12, 9, 10, 0, 0, 0, loc).Unix()
	day2 := time.Date(2026, 12, 10, 14, 30, 0, 0, loc).Unix()

	bs := []protocol.WorkBlock{
		{
			BlockID:       "blk_day2",
			CollectorID:   "col-b",
			CollectorName: "빌드서버",
			CollectorIP:   "198.51.100.22",
			Agent:         protocol.AgentCodex,
			Project:       "alpha & <beta>",
			Title:         "bad\x00ctrl\x07chars\x08\x0B\x0C\x1F and =FORMULA()",
			StartTS:       day2,
			EndTS:         day2 + 1800,
			DurationSec:   1800,
			EventCount:    5,
			Models:        []string{"gpt-5-codex"},
			Tokens:        protocol.TokenUsage{Input: 2000, Output: 1000, CacheRead: 6000, CacheWrite: 0, Reasoning: 500},
			Tools:         map[string]int{"shell": 3, "read": 5},
			Errors:        2,
			RuleSummary:   "=HYPERLINK(\"http://example.com\")\x00테스트",
		},
		{
			BlockID:       "blk_day1",
			CollectorID:   "col-a",
			CollectorName: "맥북-프로",
			CollectorIP:   "192.0.2.5",
			Agent:         protocol.AgentClaude,
			Project:       "web",
			Title:         "UI 개선",
			StartTS:       day1,
			EndTS:         day1 + 900,
			DurationSec:   900,
			EventCount:    3,
			Models:        []string{"claude-sonnet-4"},
			Tokens:        protocol.TokenUsage{Input: 500, Output: 500, CacheRead: 1500},
			Tools:         map[string]int{"edit": 2},
			Errors:        0,
			LLMSummary:    "컴포넌트 정리 완료",
		},
	}

	raw, err := buildExportXLSX(bs, loc)
	if err != nil {
		t.Fatalf("buildExportXLSX: %v", err)
	}

	entries := readZipEntries(t, raw)
	required := []string{
		"[Content_Types].xml",
		"_rels/.rels",
		"xl/workbook.xml",
		"xl/_rels/workbook.xml.rels",
		"xl/styles.xml",
		"xl/worksheets/sheet1.xml",
		"xl/worksheets/sheet2.xml",
		"xl/worksheets/sheet3.xml",
	}
	for _, name := range required {
		if _, ok := entries[name]; !ok {
			t.Fatalf("missing required OOXML entry %q", name)
		}
	}

	validateAllXML(t, entries)

	// Verify workbook sheets.
	var wb struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := xml.Unmarshal(entries["xl/workbook.xml"], &wb); err != nil {
		t.Fatalf("unmarshal workbook.xml: %v", err)
	}
	wantSheets := []string{"작업 블록", "일별 요약", "인프라·에이전트 요약"}
	if len(wb.Sheets) != len(wantSheets) {
		t.Fatalf("want %d sheets, got %d", len(wantSheets), len(wb.Sheets))
	}
	for i, want := range wantSheets {
		if wb.Sheets[i].Name != want {
			t.Errorf("sheet[%d]: want %q, got %q", i, want, wb.Sheets[i].Name)
		}
	}

	// Verify sheet1 (작업 블록).
	var s1 xmlWorksheet
	if err := xml.Unmarshal(entries["xl/worksheets/sheet1.xml"], &s1); err != nil {
		t.Fatalf("unmarshal sheet1: %v", err)
	}
	if s1.AutoFilter == nil || s1.AutoFilter.Ref != "A1:Y3" {
		t.Fatalf("sheet1 autoFilter: got %+v, want A1:Y3", s1.AutoFilter)
	}
	if len(s1.SheetViews.SheetView) == 0 || s1.SheetViews.SheetView[0].Pane == nil || s1.SheetViews.SheetView[0].Pane.YSplit != "1" {
		t.Fatalf("sheet1 missing frozen top row: %+v", s1.SheetViews)
	}
	if len(s1.SheetData.Rows) != 3 {
		t.Fatalf("sheet1 want 3 rows, got %d", len(s1.SheetData.Rows))
	}
	if len(s1.SheetData.Rows[0].Cells) != 25 || s1.SheetData.Rows[0].Cells[0].S != xlsxStyleHeader {
		t.Fatalf("sheet1 header cells invalid")
	}
	row1 := s1.SheetData.Rows[1].Cells
	if row1[3].T != "n" || row1[3].V != "30.0" || row1[3].S != xlsxStyleDecimal {
		t.Errorf("sheet1 duration cell: %+v", row1[3])
	}
	if row1[7].IS.T != "alpha & <beta>" {
		t.Errorf("sheet1 XML escaped project: got %q", row1[7].IS.T)
	}
	if row1[8].IS.T != "badctrlchars and =FORMULA()" {
		t.Errorf("sheet1 control-char stripped title: got %q", row1[8].IS.T)
	}
	if row1[16].T != "n" || row1[16].V != "9500" || row1[16].S != xlsxStyleInteger {
		t.Errorf("sheet1 total tokens cell: %+v", row1[16])
	}
	if !strings.HasPrefix(row1[24].IS.T, "'=HYPERLINK") || strings.ContainsRune(row1[24].IS.T, 0) {
		t.Errorf("sheet1 summary sanitization/control-strip failed: %q", row1[24].IS.T)
	}

	// Verify sheet2 (일별 요약) sorted by date ascending.
	var s2 xmlWorksheet
	if err := xml.Unmarshal(entries["xl/worksheets/sheet2.xml"], &s2); err != nil {
		t.Fatalf("unmarshal sheet2: %v", err)
	}
	if len(s2.SheetData.Rows) != 3 {
		t.Fatalf("sheet2 want 3 rows (header + 2 days), got %d", len(s2.SheetData.Rows))
	}
	if s2.SheetData.Rows[1].Cells[0].IS.T != "2026-12-09" || s2.SheetData.Rows[2].Cells[0].IS.T != "2026-12-10" {
		t.Errorf("sheet2 not sorted ascending: %q, %q", s2.SheetData.Rows[1].Cells[0].IS.T, s2.SheetData.Rows[2].Cells[0].IS.T)
	}
	if s2.SheetData.Rows[1].Cells[2].V != "15.0" || s2.SheetData.Rows[1].Cells[5].V != "2500" {
		t.Errorf("sheet2 day1 metrics: active=%s total=%s", s2.SheetData.Rows[1].Cells[2].V, s2.SheetData.Rows[1].Cells[5].V)
	}
	if s2.SheetData.Rows[2].Cells[6].V != "2" || s2.SheetData.Rows[2].Cells[7].IS.T != "codex" || s2.SheetData.Rows[2].Cells[8].IS.T != "빌드서버" {
		t.Errorf("sheet2 day2 fields: %+v", s2.SheetData.Rows[2].Cells)
	}

	// Verify sheet3 (인프라·에이전트 요약) sorted by total tokens descending.
	var s3 xmlWorksheet
	if err := xml.Unmarshal(entries["xl/worksheets/sheet3.xml"], &s3); err != nil {
		t.Fatalf("unmarshal sheet3: %v", err)
	}
	if len(s3.SheetData.Rows) != 3 {
		t.Fatalf("sheet3 want 3 rows (header + 2 pairs), got %d", len(s3.SheetData.Rows))
	}
	// col-b/codex has 9500 tokens (> col-a/claude 2500) so it must come first.
	first := s3.SheetData.Rows[1].Cells
	if first[0].IS.T != "빌드서버" || first[1].IS.T != "198.51.100.22" || first[2].IS.T != "codex" {
		t.Errorf("sheet3 row1 identity: %+v", first[:3])
	}
	if first[7].V != "9500" || first[8].V != "75.0" || first[9].V != "8" || first[10].V != "2" {
		t.Errorf("sheet3 row1 metrics: total=%s hit=%s tools=%s err=%s", first[7].V, first[8].V, first[9].V, first[10].V)
	}
	second := s3.SheetData.Rows[2].Cells
	if second[0].IS.T != "맥북-프로" || second[7].V != "2500" || second[8].V != "75.0" {
		t.Errorf("sheet3 row2: name=%s total=%s hit=%s", second[0].IS.T, second[7].V, second[8].V)
	}

	// Verify empty blocks produce a valid XLSX with headers on all 3 sheets.
	emptyRaw, err := buildExportXLSX(nil, loc)
	if err != nil {
		t.Fatalf("empty buildExportXLSX: %v", err)
	}
	emptyEntries := readZipEntries(t, emptyRaw)
	validateAllXML(t, emptyEntries)
	for _, sheetPath := range []string{"xl/worksheets/sheet1.xml", "xl/worksheets/sheet2.xml", "xl/worksheets/sheet3.xml"} {
		var ws xmlWorksheet
		if err := xml.Unmarshal(emptyEntries[sheetPath], &ws); err != nil {
			t.Fatalf("empty unmarshal %s: %v", sheetPath, err)
		}
		if len(ws.SheetData.Rows) != 1 {
			t.Fatalf("empty %s: want 1 header row, got %d", sheetPath, len(ws.SheetData.Rows))
		}
	}
}

func TestExportHandler(t *testing.T) {
	buf := NewLogBuffer(50)
	logger := slog.New(NewTeeHandler(slog.NewTextHandler(io.Discard, nil), buf))
	e := newEnv(t, Config{AuthMode: AuthNone, Logger: logger, LogBuffer: buf}, nil)

	pr := e.pair("edge-mac")
	e.mustCode(e.do("POST", "/api/v1/collectors/"+pr.CollectorID+"/approve", protocol.PairApproveRequest{
		Name:  "개발노트북",
		Color: "#2563eb",
	}, nil), 200)

	now := e.now.Load() // 2026-12-10 12:00:00 UTC = 2026-12-10 21:00:00 KST
	ingestReq := protocol.IngestRequest{
		Sessions: []protocol.SessionMeta{
			{
				Agent:     protocol.AgentClaude,
				ThreadID:  "th-1",
				SourceSeq: 1,
				Project:   "agentlog",
				Title:     "배치 내보내기 구현",
				Evidence: protocol.SessionEvidence{
					FilesTouched: []string{"export.go"},
					GitBranch:    "feat/export",
				},
			},
			{
				Agent:     protocol.AgentCodex,
				ThreadID:  "th-2",
				SourceSeq: 1,
				Project:   "other-proj",
				Title:     "테스트 작업",
			},
		},
		Events: []protocol.UsageEvent{
			{
				Agent:         protocol.AgentClaude,
				ThreadID:      "th-1",
				SourceEventID: "ev-1",
				EventTS:       now - 600,
				Model:         "claude-sonnet-4",
				Tokens:        protocol.TokenUsage{Input: 400, Output: 200, CacheRead: 1200},
				ToolCounts:    map[string]int{"edit": 2},
			},
			{
				Agent:         protocol.AgentClaude,
				ThreadID:      "th-1",
				SourceEventID: "ev-2",
				EventTS:       now - 300,
				Model:         "claude-sonnet-4",
				Tokens:        protocol.TokenUsage{Input: 100, Output: 100},
			},
			{
				Agent:         protocol.AgentCodex,
				ThreadID:      "th-2",
				SourceEventID: "ev-3",
				EventTS:       now - 100,
				Model:         "gpt-5-codex",
				Tokens:        protocol.TokenUsage{Input: 300, Output: 150},
			},
		},
	}
	e.mustCode(e.do("POST", "/api/v1/ingest", ingestReq, bearer(pr.Token)), 200)

	callExport := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		e.srv.handleExport(rec, req)
		return rec
	}

	// 1. Default format (csv) with single date.
	rec := callExport("/api/v1/export?date=2026-12-10")
	if rec.Code != http.StatusOK {
		t.Fatalf("csv date export status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Errorf("unexpected Content-Type: %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("unexpected Cache-Control: %q", cc)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="agentlog-20261210.csv"` {
		t.Errorf("unexpected Content-Disposition: %q", cd)
	}
	body := rec.Body.Bytes()
	if !bytes.HasPrefix(body, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("missing BOM in HTTP CSV response")
	}
	rows, err := csv.NewReader(bytes.NewReader(body[3:])).ReadAll()
	if err != nil {
		t.Fatalf("parse HTTP CSV: %v", err)
	}
	if len(rows) != 3 { // header + 2 blocks
		t.Fatalf("want 3 CSV rows, got %d", len(rows))
	}

	// 2. Agent & project filter.
	recFiltered := callExport("/api/v1/export?date=2026-12-10&agent=claude&project=agentlog")
	if recFiltered.Code != http.StatusOK {
		t.Fatalf("filtered export status=%d", recFiltered.Code)
	}
	fRows, err := csv.NewReader(bytes.NewReader(recFiltered.Body.Bytes()[3:])).ReadAll()
	if err != nil {
		t.Fatalf("parse filtered CSV: %v", err)
	}
	if len(fRows) != 2 || fRows[1][6] != "claude" || fRows[1][4] != "개발노트북" {
		t.Fatalf("unexpected filtered CSV rows: %+v", fRows)
	}

	// 3. XLSX export with multi-day range (case-insensitive format).
	recXLSX := callExport("/api/v1/export?format=XLSX&from=2026-12-01&to=2026-12-10")
	if recXLSX.Code != http.StatusOK {
		t.Fatalf("xlsx export status=%d body=%s", recXLSX.Code, recXLSX.Body.String())
	}
	if ct := recXLSX.Header().Get("Content-Type"); ct != "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet" {
		t.Errorf("unexpected XLSX Content-Type: %q", ct)
	}
	if cd := recXLSX.Header().Get("Content-Disposition"); cd != `attachment; filename="agentlog-20261201-20261210.xlsx"` {
		t.Errorf("unexpected XLSX Content-Disposition: %q", cd)
	}
	entries := readZipEntries(t, recXLSX.Body.Bytes())
	validateAllXML(t, entries)

	// 4. Default range (no date/from/to) succeeds with 30-day window.
	recDefault := callExport("/api/v1/export")
	if recDefault.Code != http.StatusOK {
		t.Fatalf("default range status=%d body=%s", recDefault.Code, recDefault.Body.String())
	}
	if cd := recDefault.Header().Get("Content-Disposition"); cd != `attachment; filename="agentlog-20261111-20261210.csv"` {
		t.Errorf("unexpected default range Content-Disposition: %q", cd)
	}

	// 5. There is no maximum range: one year, multiple years and from=all succeed.
	for _, u := range []string{"/api/v1/export?from=2025-01-01&to=2026-01-01", "/api/v1/export?from=2020-01-01&to=2026-12-10", "/api/v1/export?from=all"} {
		if rec := callExport(u); rec.Code != http.StatusOK {
			t.Fatalf("%s should succeed, got %d: %s", u, rec.Code, rec.Body.String())
		}
	}

	// 6. Error cases -> 400.
	badCases := []struct {
		name string
		url  string
	}{
		{"unsupported format", "/api/v1/export?format=pdf"},
		{"invalid date", "/api/v1/export?date=2026/12/10"},
		{"from after to", "/api/v1/export?from=2026-12-10&to=2026-12-09"},
		{"invalid idle_gap", "/api/v1/export?date=2026-12-10&idle_gap=0"},
	}
	for _, tc := range badCases {
		r := callExport(tc.url)
		if r.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d (%s)", tc.name, r.Code, r.Body.String())
		}
	}

	// 7. Verify export.generated log entry was emitted.
	logs := buf.Query("INFO", "export.generated", "", 20)
	if len(logs.Entries) == 0 {
		t.Fatalf("expected export.generated log entry in buffer")
	}

	// 8. Verify wired route through full HTTP middleware chain: XLSX must NOT be double-gzipped.
	rXLSX := e.mustCode(e.do("GET", "/api/v1/export?format=xlsx&date=2026-12-10", nil, map[string]string{"Accept-Encoding": "gzip"}), 200)
	if enc := rXLSX.hdr.Get("Content-Encoding"); enc != "" {
		t.Errorf("xlsx must not be gzip-encoded, got Content-Encoding=%q", enc)
	}
	validateAllXML(t, readZipEntries(t, rXLSX.body))

	// 9. Auth enforcement on /api/v1/export.
	pe := newEnv(t, Config{AuthMode: AuthPassword, AdminPassword: "secret-password"}, nil)
	pe.mustCode(pe.do("GET", "/api/v1/export?format=csv", nil, nil), 401)
}
