package server

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Cybecho/agentlog/internal/blocks"
	"github.com/Cybecho/agentlog/pkg/protocol"
)

const (
	maxExportRangeDays = 366
	xlsxMaxCellRunes   = 32000

	xlsxStyleNormal  = 0
	xlsxStyleHeader  = 1
	xlsxStyleInteger = 2
	xlsxStyleDecimal = 3
)

var (
	exportBlockHeaders = []string{
		"날짜",
		"시작 시각",
		"종료 시각",
		"소요 시간(분)",
		"인프라",
		"인프라 IP",
		"에이전트",
		"프로젝트",
		"제목",
		"모델",
		"입력 토큰",
		"출력 토큰",
		"캐시 읽기",
		"캐시 쓰기",
		"추론 토큰",
		"비캐시 합계",
		"총 토큰",
		"이벤트 수",
		"하위 스레드",
		"오류 수",
		"도구 호출",
		"변경 파일 수",
		"브랜치",
		"특이사항",
		"요약",
	}
	exportBlockColWidths = []float64{
		12, 10, 10, 13, 16, 16, 13, 22, 34, 24,
		13, 13, 13, 13, 13, 14, 14, 11, 12, 10,
		11, 13, 18, 22, 52,
	}

	exportDailyHeaders = []string{
		"날짜",
		"블록 수",
		"활성 시간(분)",
		"비캐시 토큰",
		"캐시 읽기",
		"총 토큰",
		"오류 수",
		"에이전트",
		"인프라",
	}
	exportDailyColWidths = []float64{
		12, 10, 14, 14, 14, 14, 10, 22, 26,
	}

	exportInfraAgentHeaders = []string{
		"인프라",
		"인프라 IP",
		"에이전트",
		"블록 수",
		"활성 시간(분)",
		"비캐시 토큰",
		"캐시 읽기",
		"총 토큰",
		"캐시 적중률(%)",
		"도구 호출",
		"오류 수",
	}
	exportInfraAgentColWidths = []float64{
		18, 16, 14, 10, 14, 14, 14, 14, 15, 11, 10,
	}
)

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	format := strings.ToLower(strings.TrimSpace(q.Get("format")))
	if format == "" {
		format = "csv"
	}
	if format != "csv" && format != "xlsx" {
		s.writeError(w, r, errBadRequest("format must be csv or xlsx"))
		return
	}

	st, loc, err := s.svc.settings(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	p := paramsFrom(r)
	from, to, err := s.parseExportRange(strings.TrimSpace(q.Get("date")), p.From, p.To, loc)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	gap, err := s.svc.idleGap(p.IdleGap, st)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	resp, err := s.svc.queryBlocks(r.Context(), blocks.Query{
		FromTS:      from,
		ToTS:        to,
		IdleGapMin:  gap,
		Timezone:    st.Timezone,
		CollectorID: strings.TrimSpace(p.Collector),
		Agent:       strings.TrimSpace(p.Agent),
		Project:     p.Project,
		Q:           p.Q,
	}, false)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	filename := exportFilename(from, to, loc, format)

	switch format {
	case "csv":
		if err := writeExportCSV(w, filename, resp.Blocks, loc); err != nil {
			s.writeError(w, r, err)
			return
		}
	case "xlsx":
		if err := writeExportXLSX(w, filename, resp.Blocks, loc); err != nil {
			s.writeError(w, r, err)
			return
		}
	}

	s.log.Info("export.generated", "format", format, "blocks", len(resp.Blocks), "from_ts", from, "to_ts", to)
}

func (s *Server) parseExportRange(dateStr, fromStr, toStr string, loc *time.Location) (int64, int64, error) {
	if dateStr != "" {
		day, err := time.ParseInLocation("2006-01-02", dateStr, loc)
		if err != nil {
			return 0, 0, errBadRequest("date must be YYYY-MM-DD")
		}
		return day.Unix(), day.AddDate(0, 0, 1).Unix(), nil
	}

	var from, to int64
	var err error
	if strings.TrimSpace(fromStr) == "" && strings.TrimSpace(toStr) == "" {
		now := s.now().In(loc)
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		from = today.AddDate(0, 0, -29).Unix()
		to = today.AddDate(0, 0, 1).Unix()
	} else {
		from, err = parseTimeParam(fromStr, loc, false)
		if err != nil {
			return 0, 0, errBadRequest("from: " + err.Error())
		}
		to, err = parseTimeParam(toStr, loc, true)
		if err != nil {
			return 0, 0, errBadRequest("to: " + err.Error())
		}
		if to == 0 {
			now := s.now().In(loc)
			today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
			to = today.AddDate(0, 0, 1).Unix()
		}
		if from == 0 {
			from = to - 30*24*3600
		}
	}

	if from >= to {
		return 0, 0, errBadRequest("from must be before to")
	}
	if to-from > maxExportRangeDays*24*3600 {
		return 0, 0, errBadRequest(fmt.Sprintf("range must not exceed %d days", maxExportRangeDays))
	}
	return from, to, nil
}

func exportFilename(from, to int64, loc *time.Location, format string) string {
	if loc == nil {
		loc = time.UTC
	}
	startDate := time.Unix(from, 0).In(loc).Format("20060102")
	endTS := to - 1
	if endTS < from {
		endTS = from
	}
	endDate := time.Unix(endTS, 0).In(loc).Format("20060102")
	if startDate == endDate {
		return fmt.Sprintf("agentlog-%s.%s", startDate, format)
	}
	return fmt.Sprintf("agentlog-%s-%s.%s", startDate, endDate, format)
}

func blockCollectorLabel(b protocol.WorkBlock) string {
	if s := strings.TrimSpace(b.CollectorName); s != "" {
		return s
	}
	return b.CollectorID
}

func blockToolTotal(b protocol.WorkBlock) int {
	total := 0
	for _, v := range b.Tools {
		total += v
	}
	return total
}

func blockAnomalyText(b protocol.WorkBlock) string {
	if len(b.Anomalies) == 0 {
		return ""
	}
	parts := make([]string, 0, len(b.Anomalies))
	for _, a := range b.Anomalies {
		if label := strings.TrimSpace(a.Label); label != "" {
			parts = append(parts, label)
		} else if code := strings.TrimSpace(a.Code); code != "" {
			parts = append(parts, code)
		}
	}
	return strings.Join(parts, ", ")
}

func blockSummaryText(b protocol.WorkBlock) string {
	if s := strings.TrimSpace(b.LLMSummary); s != "" {
		return s
	}
	return b.RuleSummary
}

func blockDurationMinutes(b protocol.WorkBlock) float64 {
	sec := b.DurationSec
	if sec < 0 {
		sec = 0
	}
	return math.Round(float64(sec)/60.0*10) / 10
}

// sanitizeSpreadsheetText prevents CSV/Excel formula injection on string cells.
// Never call this on numeric columns.
func sanitizeSpreadsheetText(s string) string {
	if s == "" {
		return ""
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	trimmed := strings.TrimSpace(s)
	if trimmed != "" {
		switch trimmed[0] {
		case '=', '+', '-', '@':
			return "'" + s
		}
	}
	return s
}

// ---------------------------------------------------------------- CSV export

func writeExportCSV(w http.ResponseWriter, filename string, bs []protocol.WorkBlock, loc *time.Location) error {
	data, err := buildExportCSV(bs, loc)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return nil
}

func buildExportCSV(bs []protocol.WorkBlock, loc *time.Location) ([]byte, error) {
	if loc == nil {
		loc = time.UTC
	}
	var buf bytes.Buffer
	// UTF-8 BOM for clean Korean display in Excel on Windows/macOS.
	buf.Write([]byte{0xEF, 0xBB, 0xBF})

	cw := csv.NewWriter(&buf)
	if err := cw.Write(exportBlockHeaders); err != nil {
		return nil, err
	}

	for _, b := range bs {
		st := time.Unix(b.StartTS, 0).In(loc)
		et := time.Unix(b.EndTS, 0).In(loc)
		row := []string{
			sanitizeSpreadsheetText(st.Format("2006-01-02")),
			sanitizeSpreadsheetText(st.Format("15:04:05")),
			sanitizeSpreadsheetText(et.Format("15:04:05")),
			fmt.Sprintf("%.1f", blockDurationMinutes(b)),
			sanitizeSpreadsheetText(blockCollectorLabel(b)),
			sanitizeSpreadsheetText(b.CollectorIP),
			sanitizeSpreadsheetText(b.Agent),
			sanitizeSpreadsheetText(b.Project),
			sanitizeSpreadsheetText(b.Title),
			sanitizeSpreadsheetText(strings.Join(b.Models, ", ")),
			strconv.FormatInt(b.Tokens.Input, 10),
			strconv.FormatInt(b.Tokens.Output, 10),
			strconv.FormatInt(b.Tokens.CacheRead, 10),
			strconv.FormatInt(b.Tokens.CacheWrite, 10),
			strconv.FormatInt(b.Tokens.Reasoning, 10),
			strconv.FormatInt(b.Tokens.NonCacheTotal(), 10),
			strconv.FormatInt(b.Tokens.Total(), 10),
			strconv.Itoa(b.EventCount),
			strconv.Itoa(len(b.ChildThreadIDs)),
			strconv.Itoa(b.Errors),
			strconv.Itoa(blockToolTotal(b)),
			strconv.Itoa(len(b.FilesTouched)),
			sanitizeSpreadsheetText(b.GitBranch),
			sanitizeSpreadsheetText(blockAnomalyText(b)),
			sanitizeSpreadsheetText(blockSummaryText(b)),
		}
		if err := cw.Write(row); err != nil {
			return nil, err
		}
	}

	cw.Flush()
	if err := cw.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ---------------------------------------------------------------- XLSX export

func writeExportXLSX(w http.ResponseWriter, filename string, bs []protocol.WorkBlock, loc *time.Location) error {
	data, err := buildExportXLSX(bs, loc)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return nil
}

type xlsxCell struct {
	isNum bool
	str   string
	num   string
	style int
}

func xlsxStrCell(v string, style int) xlsxCell {
	return xlsxCell{str: v, style: style}
}

func xlsxIntCell(v int64) xlsxCell {
	return xlsxCell{isNum: true, num: strconv.FormatInt(v, 10), style: xlsxStyleInteger}
}

func xlsxFloatCell(v float64) xlsxCell {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		v = 0
	}
	return xlsxCell{isNum: true, num: strconv.FormatFloat(v, 'f', 1, 64), style: xlsxStyleDecimal}
}

type exportDailyRow struct {
	date       string
	blocks     int
	activeSec  int64
	nonCache   int64
	cacheRead  int64
	total      int64
	errors     int
	agents     map[string]bool
	collectors map[string]bool
}

type exportInfraAgentRow struct {
	collectorID   string
	collectorName string
	collectorIP   string
	agent         string
	blocks        int
	activeSec     int64
	tokens        protocol.TokenUsage
	toolCalls     int
	errors        int
}

func buildExportXLSX(bs []protocol.WorkBlock, loc *time.Location) ([]byte, error) {
	if loc == nil {
		loc = time.UTC
	}

	sheet1XML := renderBlocksSheet(bs, loc)
	sheet2XML := renderDailySummarySheet(bs, loc)
	sheet3XML := renderInfraAgentSheet(bs)

	files := []struct {
		name string
		data []byte
	}{
		{"[Content_Types].xml", []byte(xlsxContentTypesXML)},
		{"_rels/.rels", []byte(xlsxRootRelsXML)},
		{"xl/workbook.xml", []byte(xlsxWorkbookXML)},
		{"xl/_rels/workbook.xml.rels", []byte(xlsxWorkbookRelsXML)},
		{"xl/styles.xml", []byte(xlsxStylesXML)},
		{"xl/worksheets/sheet1.xml", sheet1XML},
		{"xl/worksheets/sheet2.xml", sheet2XML},
		{"xl/worksheets/sheet3.xml", sheet3XML},
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	modTime := time.Now().UTC()
	for _, f := range files {
		hdr := &zip.FileHeader{
			Name:     f.name,
			Method:   zip.Deflate,
			Modified: modTime,
		}
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			return nil, err
		}
		if _, err := fw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func renderBlocksSheet(bs []protocol.WorkBlock, loc *time.Location) []byte {
	rows := make([][]xlsxCell, 0, len(bs))
	for _, b := range bs {
		st := time.Unix(b.StartTS, 0).In(loc)
		et := time.Unix(b.EndTS, 0).In(loc)
		rows = append(rows, []xlsxCell{
			xlsxStrCell(st.Format("2006-01-02"), xlsxStyleNormal),
			xlsxStrCell(st.Format("15:04:05"), xlsxStyleNormal),
			xlsxStrCell(et.Format("15:04:05"), xlsxStyleNormal),
			xlsxFloatCell(blockDurationMinutes(b)),
			xlsxStrCell(blockCollectorLabel(b), xlsxStyleNormal),
			xlsxStrCell(b.CollectorIP, xlsxStyleNormal),
			xlsxStrCell(b.Agent, xlsxStyleNormal),
			xlsxStrCell(b.Project, xlsxStyleNormal),
			xlsxStrCell(b.Title, xlsxStyleNormal),
			xlsxStrCell(strings.Join(b.Models, ", "), xlsxStyleNormal),
			xlsxIntCell(b.Tokens.Input),
			xlsxIntCell(b.Tokens.Output),
			xlsxIntCell(b.Tokens.CacheRead),
			xlsxIntCell(b.Tokens.CacheWrite),
			xlsxIntCell(b.Tokens.Reasoning),
			xlsxIntCell(b.Tokens.NonCacheTotal()),
			xlsxIntCell(b.Tokens.Total()),
			xlsxIntCell(int64(b.EventCount)),
			xlsxIntCell(int64(len(b.ChildThreadIDs))),
			xlsxIntCell(int64(b.Errors)),
			xlsxIntCell(int64(blockToolTotal(b))),
			xlsxIntCell(int64(len(b.FilesTouched))),
			xlsxStrCell(b.GitBranch, xlsxStyleNormal),
			xlsxStrCell(blockAnomalyText(b), xlsxStyleNormal),
			xlsxStrCell(blockSummaryText(b), xlsxStyleNormal),
		})
	}
	return renderWorksheet(exportBlockHeaders, exportBlockColWidths, rows, true, true)
}

func renderDailySummarySheet(bs []protocol.WorkBlock, loc *time.Location) []byte {
	byDate := map[string]*exportDailyRow{}
	for _, b := range bs {
		day := time.Unix(b.StartTS, 0).In(loc).Format("2006-01-02")
		d := byDate[day]
		if d == nil {
			d = &exportDailyRow{
				date:       day,
				agents:     map[string]bool{},
				collectors: map[string]bool{},
			}
			byDate[day] = d
		}
		d.blocks++
		d.activeSec += blockSeconds(b)
		d.nonCache += b.Tokens.NonCacheTotal()
		d.cacheRead += b.Tokens.CacheRead
		d.total += b.Tokens.Total()
		d.errors += b.Errors
		if a := strings.TrimSpace(b.Agent); a != "" {
			d.agents[a] = true
		}
		if c := blockCollectorLabel(b); c != "" {
			d.collectors[c] = true
		}
	}

	dates := make([]string, 0, len(byDate))
	for k := range byDate {
		dates = append(dates, k)
	}
	sort.Strings(dates)

	rows := make([][]xlsxCell, 0, len(dates))
	for _, day := range dates {
		d := byDate[day]
		activeMin := math.Round(float64(d.activeSec)/60.0*10) / 10
		rows = append(rows, []xlsxCell{
			xlsxStrCell(d.date, xlsxStyleNormal),
			xlsxIntCell(int64(d.blocks)),
			xlsxFloatCell(activeMin),
			xlsxIntCell(d.nonCache),
			xlsxIntCell(d.cacheRead),
			xlsxIntCell(d.total),
			xlsxIntCell(int64(d.errors)),
			xlsxStrCell(sortedSetJoin(d.agents), xlsxStyleNormal),
			xlsxStrCell(sortedSetJoin(d.collectors), xlsxStyleNormal),
		})
	}
	return renderWorksheet(exportDailyHeaders, exportDailyColWidths, rows, false, true)
}

func renderInfraAgentSheet(bs []protocol.WorkBlock) []byte {
	type pairKey struct {
		collectorID string
		agent       string
	}
	byKey := map[pairKey]*exportInfraAgentRow{}
	for _, b := range bs {
		k := pairKey{collectorID: b.CollectorID, agent: b.Agent}
		r := byKey[k]
		if r == nil {
			r = &exportInfraAgentRow{
				collectorID:   b.CollectorID,
				collectorName: blockCollectorLabel(b),
				collectorIP:   b.CollectorIP,
				agent:         b.Agent,
			}
			byKey[k] = r
		}
		if r.collectorIP == "" && b.CollectorIP != "" {
			r.collectorIP = b.CollectorIP
		}
		r.blocks++
		r.activeSec += blockSeconds(b)
		r.tokens.Add(b.Tokens)
		r.toolCalls += blockToolTotal(b)
		r.errors += b.Errors
	}

	items := make([]*exportInfraAgentRow, 0, len(byKey))
	for _, r := range byKey {
		items = append(items, r)
	}
	sort.Slice(items, func(i, j int) bool {
		ti, tj := items[i].tokens.Total(), items[j].tokens.Total()
		if ti != tj {
			return ti > tj
		}
		if items[i].collectorName != items[j].collectorName {
			return items[i].collectorName < items[j].collectorName
		}
		if items[i].collectorID != items[j].collectorID {
			return items[i].collectorID < items[j].collectorID
		}
		return items[i].agent < items[j].agent
	})

	rows := make([][]xlsxCell, 0, len(items))
	for _, r := range items {
		activeMin := math.Round(float64(r.activeSec)/60.0*10) / 10
		rows = append(rows, []xlsxCell{
			xlsxStrCell(r.collectorName, xlsxStyleNormal),
			xlsxStrCell(r.collectorIP, xlsxStyleNormal),
			xlsxStrCell(r.agent, xlsxStyleNormal),
			xlsxIntCell(int64(r.blocks)),
			xlsxFloatCell(activeMin),
			xlsxIntCell(r.tokens.NonCacheTotal()),
			xlsxIntCell(r.tokens.CacheRead),
			xlsxIntCell(r.tokens.Total()),
			xlsxFloatCell(cacheRate(r.tokens)),
			xlsxIntCell(int64(r.toolCalls)),
			xlsxIntCell(int64(r.errors)),
		})
	}
	return renderWorksheet(exportInfraAgentHeaders, exportInfraAgentColWidths, rows, false, true)
}

func renderWorksheet(headers []string, widths []float64, rows [][]xlsxCell, tabSelected, autoFilter bool) []byte {
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	buf.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)

	lastCol := xlsxColName(len(headers))
	lastRow := len(rows) + 1
	ref := fmt.Sprintf("A1:%s%d", lastCol, lastRow)

	fmt.Fprintf(&buf, `<dimension ref="%s"/>`, ref)

	if tabSelected {
		buf.WriteString(`<sheetViews><sheetView tabSelected="1" workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>`)
	} else {
		buf.WriteString(`<sheetViews><sheetView workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>`)
	}

	if len(widths) > 0 {
		buf.WriteString(`<cols>`)
		for i, w := range widths {
			fmt.Fprintf(&buf, `<col min="%d" max="%d" width="%.1f" customWidth="1"/>`, i+1, i+1, w)
		}
		buf.WriteString(`</cols>`)
	}

	buf.WriteString(`<sheetData>`)

	// Header row (r="1")
	buf.WriteString(`<row r="1" ht="22" customHeight="1">`)
	for ci, h := range headers {
		writeXLSXInlineString(&buf, xlsxColName(ci+1)+"1", xlsxStyleHeader, h, false)
	}
	buf.WriteString(`</row>`)

	// Data rows (r="2"..)
	for ri, row := range rows {
		rowNum := ri + 2
		fmt.Fprintf(&buf, `<row r="%d">`, rowNum)
		for ci, cell := range row {
			cellRef := xlsxColName(ci+1) + strconv.Itoa(rowNum)
			if cell.isNum {
				fmt.Fprintf(&buf, `<c r="%s" t="n" s="%d"><v>%s</v></c>`, cellRef, cell.style, cell.num)
			} else {
				writeXLSXInlineString(&buf, cellRef, cell.style, cell.str, true)
			}
		}
		buf.WriteString(`</row>`)
	}

	buf.WriteString(`</sheetData>`)

	if autoFilter {
		fmt.Fprintf(&buf, `<autoFilter ref="%s"/>`, ref)
	}

	buf.WriteString(`</worksheet>`)
	return buf.Bytes()
}

func writeXLSXInlineString(buf *bytes.Buffer, cellRef string, style int, raw string, sanitizeFormula bool) {
	cleaned := cleanXMLString(raw)
	if sanitizeFormula {
		cleaned = sanitizeSpreadsheetText(cleaned)
	}
	cleaned = truncateRunes(cleaned, xlsxMaxCellRunes)
	fmt.Fprintf(buf, `<c r="%s" t="inlineStr" s="%d"><is><t xml:space="preserve">`, cellRef, style)
	_ = xml.EscapeText(buf, []byte(cleaned))
	buf.WriteString(`</t></is></c>`)
}

// cleanXMLString removes characters illegal in XML 1.0:
// \x00-\x08, \x0B, \x0C, \x0E-\x1F, surrogates, and \uFFFE-\uFFFF.
func cleanXMLString(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == 0x09 || r == 0x0A || r == 0x0D ||
			(r >= 0x20 && r <= 0xD7FF) ||
			(r >= 0xE000 && r <= 0xFFFD) ||
			(r >= 0x10000 && r <= 0x10FFFF) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func xlsxColName(n int) string {
	if n <= 0 {
		return "A"
	}
	var chars [8]byte
	i := len(chars)
	for n > 0 {
		n--
		i--
		chars[i] = byte('A' + n%26)
		n /= 26
	}
	return string(chars[i:])
}

func sortedSetJoin(m map[string]bool) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

const xlsxContentTypesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
	`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
	`<Default Extension="xml" ContentType="application/xml"/>` +
	`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
	`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>` +
	`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>` +
	`<Override PartName="/xl/worksheets/sheet2.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>` +
	`<Override PartName="/xl/worksheets/sheet3.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>` +
	`</Types>`

const xlsxRootRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
	`</Relationships>`

const xlsxWorkbookXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
	`<sheets>` +
	`<sheet name="작업 블록" sheetId="1" r:id="rId1"/>` +
	`<sheet name="일별 요약" sheetId="2" r:id="rId2"/>` +
	`<sheet name="인프라·에이전트 요약" sheetId="3" r:id="rId3"/>` +
	`</sheets>` +
	`</workbook>`

const xlsxWorkbookRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
	`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/>` +
	`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet3.xml"/>` +
	`<Relationship Id="rId4" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>` +
	`</Relationships>`

const xlsxStylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
	`<numFmts count="1">` +
	`<numFmt numFmtId="164" formatCode="0.0"/>` +
	`</numFmts>` +
	`<fonts count="2">` +
	`<font><sz val="10"/><color rgb="FF111827"/><name val="Malgun Gothic"/></font>` +
	`<font><b/><sz val="10"/><color rgb="FFFFFFFF"/><name val="Malgun Gothic"/></font>` +
	`</fonts>` +
	`<fills count="3">` +
	`<fill><patternFill patternType="none"/></fill>` +
	`<fill><patternFill patternType="gray125"/></fill>` +
	`<fill><patternFill patternType="solid"><fgColor rgb="FF1F2937"/><bgColor indexed="64"/></patternFill></fill>` +
	`</fills>` +
	`<borders count="2">` +
	`<border><left/><right/><top/><bottom/><diagonal/></border>` +
	`<border><left/><right/><top/><bottom style="thin"><color rgb="FF374151"/></bottom><diagonal/></border>` +
	`</borders>` +
	`<cellStyleXfs count="1">` +
	`<xf numFmtId="0" fontId="0" fillId="0" borderId="0"/>` +
	`</cellStyleXfs>` +
	`<cellXfs count="4">` +
	`<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>` +
	`<xf numFmtId="0" fontId="1" fillId="2" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment vertical="center"/></xf>` +
	`<xf numFmtId="3" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"/>` +
	`<xf numFmtId="164" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"/>` +
	`</cellXfs>` +
	`<cellStyles count="1">` +
	`<cellStyle name="Normal" xfId="0" builtinId="0"/>` +
	`</cellStyles>` +
	`</styleSheet>`
