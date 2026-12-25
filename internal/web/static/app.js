/* AgentLog Web UI — dependency-free vanilla JS.
 * All user/server-provided text is inserted via textContent / createTextNode.
 */
(function () {
  'use strict';

  // ---------------------------------------------------------------- constants
  var API = '/api/v1';
  // Display families: Pi and OMP share one brand ("Pi/OMP").
  var FAMILIES = [
    { id: 'claude', label: 'Claude' },
    { id: 'codex', label: 'Codex' },
    { id: 'hermes', label: 'Hermes' },
    { id: 'antigravity', label: 'Antigravity' },
    { id: 'copilot', label: 'Copilot' },
    { id: 'pi', label: 'Pi/OMP' },
    { id: 'grokbot', label: 'Grokbot' }
  ];
  // Server-side agent filter values. grokbot has no file scanner; it is ingested directly.
  var AGENT_OPTIONS = [['claude', 'Claude'], ['codex', 'Codex'], ['hermes', 'Hermes'], ['antigravity', 'Antigravity'], ['copilot', 'Copilot'], ['pi', 'Pi'], ['omp', 'OMP'], ['grokbot', 'Grokbot']];
  var RUNTIMES = ['claude', 'codex', 'hermes', 'antigravity', 'copilot', 'pi', 'grokbot'];
  var STATUS = {
    online: { label: '온라인', color: 'var(--codex)' },
    delayed: { label: '지연', color: 'var(--claude)' },
    offline: { label: '오프라인', color: 'var(--outline)' },
    error: { label: '수집 이상', color: 'var(--error)' },
    paused: { label: '일시중지', color: 'var(--hermes)' },
    pending: { label: '승인대기', color: 'var(--pi)' }
  };
  var WEEKDAYS = ['일', '월', '화', '수', '목', '금', '토'];
  var PERIODS = [
    { id: 'morning', icon: 'wb_twilight', label: '오전 (06:00–12:00)' },
    { id: 'afternoon', icon: 'light_mode', label: '오후 (12:00–18:00)' },
    { id: 'night', icon: 'bedtime', label: '밤 / 심야 (18:00–06:00)' }
  ];
  var INFRA_PALETTE = ['#3b82f6', '#10b981', '#f59e0b', '#6366f1', '#ec4899', '#06b6d4', '#a855f7', '#ef4444'];
  var HOUR_PX = 48;
  var MIN_BLOCK_PX = 52; // two meta lines plus one title line

  var CACHE_TTL_HISTORY = 60000;
  var CACHE_TTL_DATA = 30000;
  var CACHE_MAX_ENTRIES = 80;

  var ANALYTICS_PANELS = ['bi', 'words', 'logs'];
  var TABS = ['calendar', 'journal', 'timeline', 'projects', 'analytics', 'devices', 'settings'];

  var state = {
    tab: 'calendar',
    auth: { mode: 'none', authenticated: true },
    settings: null,
    collectors: [],
    date: '',            // selected day (YYYY-MM-DD, configured timezone)
    miniMonth: '',       // month shown in the sidebar mini calendar (YYYY-MM)
    calView: 'month',
    calData: null,
    calDataKey: '',
    agentsOff: {},       // calendar agent families toggled off (client-side filter)
    weekScrolled: '',
    journal: null,
    tlRange: 'day',      // day | week | month
    tlMode: 'infra',     // infra | project
    tlColor: 'agent',    // agent | project
    tlData: null,
    tlDataKey: '',
    tlSeq: 0,
    projDays: 30,
    projOffset: 0,
    projMerge: true,
    projFilter: '',      // exact project name sent as ?project=
    projSel: '',         // selected project key
    folderSel: '',       // selected folder path
    folderOpen: {},
    projData: null,
    projDataKey: '',
    projSeq: 0,
    metrics: null,
    metricDays: 14,
    metricOffset: 0,
    analyticsPanel: 'bi', // bi | words | logs
    kwView: 'topics',     // topics | words | tasks
    kwArea: '',           // topic view: the one area shown, '' = all
    kwData: null,
    kwSel: '',
    kwSeq: 0,
    kwWidth: 0,
    infraDetail: false,
    logLevel: '',
    logOpen: {},
    blockIndex: {},
    openBlockId: '',
    pairTimer: null,
    logTimer: null,
    fleetTimer: null,
    calSeq: 0,
    journalSeq: 0,
    metricSeq: 0,
    logSeq: 0,
    deviceSeq: 0,
    cacheGen: 0,
    apiCache: {},
    apiInflight: {},
    exportIdleGap: '',
    returnFocus: null,
    wired: false
  };

  // ---------------------------------------------------------------- helpers
  function $(sel, root) { return (root || document).querySelector(sel); }
  function $all(sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); }

  /** h('div', {class:'x', onclick:fn}, child1, 'text', [children]) */
  function h(tag, attrs) {
    var el = document.createElement(tag);
    if (attrs) {
      Object.keys(attrs).forEach(function (k) {
        var v = attrs[k];
        if (v === null || v === undefined || v === false) return;
        if (k === 'class') el.className = v;
        else if (k === 'style' && typeof v === 'object') Object.keys(v).forEach(function (p) { el.style.setProperty(p, v[p]); });
        else if (k.slice(0, 2) === 'on' && typeof v === 'function') el.addEventListener(k.slice(2), v);
        else if (k === 'text') el.textContent = v;
        else if (v === true) el.setAttribute(k, '');
        else el.setAttribute(k, String(v));
      });
    }
    for (var i = 2; i < arguments.length; i++) append(el, arguments[i]);
    return el;
  }
  function append(el, c) {
    if (c === null || c === undefined || c === false) return;
    if (Array.isArray(c)) { c.forEach(function (x) { append(el, x); }); return; }
    el.appendChild(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  function clear(el) { while (el.firstChild) el.removeChild(el.firstChild); return el; }
  function icon(name) { return h('span', { class: 'icon', 'aria-hidden': 'true' }, name); }
  function empty(msg) { return h('div', { class: 'empty' }, msg); }

  function asArray(v, key) {
    if (Array.isArray(v)) return v;
    if (v && key && Array.isArray(v[key])) return v[key];
    return [];
  }
  function sum(list, fn) { return list.reduce(function (n, x) { return n + (fn(x) || 0); }, 0); }
  function uniq(list) { return list.filter(function (x, i) { return x && list.indexOf(x) === i; }); }
  function pad2(n) { return String(n).padStart(2, '0'); }

  // ---------------------------------------------------------------- formatting
  function fmtNum(n) {
    n = Number(n) || 0;
    if (n >= 1e9) return (n / 1e9).toFixed(2) + 'B';
    if (n >= 1e7) return (n / 1e6).toFixed(1) + 'M';
    if (n >= 1e6) return (n / 1e6).toFixed(2) + 'M';
    if (n >= 1e3) return (n / 1e3).toFixed(1) + 'K';
    return String(n);
  }
  function fmtCount(n) { return (Number(n) || 0).toLocaleString('ko-KR'); }
  function fmtDur(sec) {
    var m = Math.round((Number(sec) || 0) / 60);
    if (m < 60) return m + '분';
    return Math.floor(m / 60) + '시간 ' + (m % 60) + '분';
  }
  function fmtHours(sec) { return ((Number(sec) || 0) / 3600).toFixed(1) + '시간'; }
  function fmtH(sec) { return ((Number(sec) || 0) / 3600).toFixed(1) + 'h'; }
  function pct(n) {
    n = Number(n);
    if (!isFinite(n) || n < 0) return '-';
    return n.toFixed(1) + '%';
  }

  function tz() { return (state.settings && state.settings.timezone) || 'Asia/Seoul'; }
  var partsCache = {};
  function formatParts(ts, opts) {
    var z = tz();
    var key = z + '\0' + Object.keys(opts).sort().join(',');
    if (!partsCache[key]) {
      var o = {};
      Object.keys(opts).forEach(function (k) { o[k] = opts[k]; });
      try { o.timeZone = z; partsCache[key] = new Intl.DateTimeFormat('en-CA', o); }
      catch (e) { delete o.timeZone; partsCache[key] = new Intl.DateTimeFormat('en-CA', o); }
    }
    var p = {};
    partsCache[key].formatToParts(new Date(ts * 1000)).forEach(function (x) { if (x.type !== 'literal') p[x.type] = x.value; });
    return p;
  }
  // hour 24 is local midnight. The calendar day comes from a date-only format:
  // asking for the hour in the same formatToParts call makes some engines report
  // hour 24 on the previous date, which drew 00:xx blocks in the prior column.
  function normalizeZonedClock(dateOnly, hour, minute) {
    hour = Number(hour);
    minute = Number(minute);
    if (!isFinite(hour)) hour = 0;
    if (!isFinite(minute)) minute = 0;
    if (hour >= 24) hour = hour % 24;
    if (hour < 0) hour = 0;
    return { date: dateOnly, hour: hour, minute: minute };
  }
  /** Wall-clock parts of an epoch-seconds timestamp in the configured zone. */
  function tzParts(ts) {
    var dateP = formatParts(ts, { year: 'numeric', month: '2-digit', day: '2-digit' });
    var timeP = formatParts(ts, { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
    var date = (dateP.year || '0000') + '-' + (dateP.month || '01') + '-' + (dateP.day || '01');
    return normalizeZonedClock(date, timeP.hour, timeP.minute);
  }
  /** Run fn(zone), falling back when the configured zone is rejected. */
  function safeTZ(fn) {
    var zones = [tz(), 'UTC'];
    for (var i = 0; i < zones.length; i++) {
      try { return fn(zones[i]); } catch (e) { /* try the next zone */ }
    }
    try { return fn(undefined); } catch (e2) { return ''; }
  }
  function dayOf(ts) { return tzParts(ts).date; }
  function fmtTime(ts) {
    if (!ts) return '-';
    var p = tzParts(ts);
    return pad2(p.hour) + ':' + pad2(p.minute);
  }
  function fmtDateTime(ts) {
    if (!ts) return '-';
    var d = dayOf(ts);
    return d.slice(5, 7) + '/' + d.slice(8) + ' ' + fmtTime(ts);
  }
  /** Clock range. A different end date is printed so 20:53–13:10 is not inverted. */
  function fmtRange(start, end) {
    if (!start) return '-';
    var sd = dayOf(start), ed = dayOf(end || start);
    if (sd === ed) return fmtTime(start) + '–' + fmtTime(end);
    return fmtDateTime(start) + '–' + fmtDateTime(end);
  }
  /** Range that always carries the date: for lists that span several days. */
  function fmtSpan(start, end) {
    if (!start) return '-';
    if (dayOf(start) === dayOf(end || start)) return fmtDateTime(start) + '–' + fmtTime(end || start);
    return fmtRange(start, end);
  }
  /** Seconds between the minute-truncated clocks, matching the printed range. */
  function clockSpanSec(start, end) {
    var s = tzParts(start), e = tzParts(end || start);
    var a = parseISO(s.date), b = parseISO(e.date);
    if (!a || !b) return 0;
    var sec = Math.round((b.getTime() - a.getTime()) / 1000) + ((e.hour * 60 + e.minute) - (s.hour * 60 + s.minute)) * 60;
    return sec > 0 ? sec : 0;
  }
  function fmtAgo(ts) {
    if (!ts) return '기록 없음';
    var s = Math.max(0, Math.floor(Date.now() / 1000 - ts));
    if (s < 60) return s + '초 전';
    if (s < 3600) return Math.floor(s / 60) + '분 전';
    if (s < 86400) return Math.floor(s / 3600) + '시간 전';
    return fmtDateTime(ts);
  }

  // Calendar-date arithmetic on ISO strings (timezone independent).
  function todayISO() { return dayOf(Math.floor(Date.now() / 1000)); }
  function parseISO(iso) {
    var p = String(iso || '').split('-');
    if (p.length !== 3) return null;
    var y = Number(p[0]), m = Number(p[1]), d = Number(p[2]);
    if (!y || !m || !d) return null;
    return new Date(Date.UTC(y, m - 1, d, 12, 0, 0));
  }
  function formatUTCISO(d) { return d.getUTCFullYear() + '-' + pad2(d.getUTCMonth() + 1) + '-' + pad2(d.getUTCDate()); }
  function shiftISO(iso, days) {
    var d = parseISO(iso);
    if (!d) return iso;
    d.setUTCDate(d.getUTCDate() + days);
    return formatUTCISO(d);
  }
  function shiftMonth(iso, n) {
    var d = parseISO(iso);
    var first = new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth() + n, 1, 12));
    var last = new Date(Date.UTC(first.getUTCFullYear(), first.getUTCMonth() + 1, 0, 12)).getUTCDate();
    first.setUTCDate(Math.min(d.getUTCDate(), last));
    return formatUTCISO(first);
  }
  function isoDiffDays(fromISO, toISO) {
    var a = parseISO(fromISO), b = parseISO(toISO);
    if (!a || !b) return NaN;
    return Math.round((b.getTime() - a.getTime()) / 86400000);
  }
  function weekdayOf(iso) { return parseISO(iso).getUTCDay(); }
  function monthStart(iso) { return iso.slice(0, 7) + '-01'; }
  function monthEnd(iso) { return shiftISO(shiftMonth(monthStart(iso), 1), -1); }
  function weekStart(iso) { return shiftISO(iso, -((weekdayOf(iso) + 6) % 7)); } // Monday
  function monthLabel(iso) { return Number(iso.slice(0, 4)) + '년 ' + Number(iso.slice(5, 7)) + '월'; }
  function dayLabel(iso) { return monthLabel(iso) + ' ' + Number(iso.slice(8)) + '일 (' + WEEKDAYS[weekdayOf(iso)] + ')'; }
  function mmdd(iso) { return iso.slice(5, 7) + '/' + iso.slice(8); }
  function weekLabel(iso) {
    var a = weekStart(iso), b = shiftISO(a, 6);
    var tail = a.slice(0, 7) === b.slice(0, 7) ? Number(b.slice(8)) + '일'
      : (a.slice(0, 4) === b.slice(0, 4) ? Number(b.slice(5, 7)) + '월 ' : monthLabel(b) + ' ') + Number(b.slice(8)) + '일';
    return monthLabel(a) + ' ' + Number(a.slice(8)) + '일 – ' + tail;
  }

  // ---------------------------------------------------------------- domain
  function famOf(a) {
    if (a === 'omp') return 'pi';
    return FAMILIES.some(function (f) { return f.id === a; }) ? a : 'other';
  }
  function famLabel(id) {
    var f = FAMILIES.filter(function (x) { return x.id === id; })[0];
    return f ? f.label : '기타';
  }
  function agentLabel(a) { return famOf(a) === 'other' ? (a || '-') : famLabel(famOf(a)); }
  function gatewayLabel(g) { return g === 'openbot' ? 'OpenBot' : g; }
  function agClass(a) { return 'ag-' + famOf(a); }
  function totalTokens(t) { t = t || {}; return (t.input || 0) + (t.output || 0) + (t.cache_read || 0) + (t.cache_write || 0) + (t.reasoning || 0); }
  function nonCache(t) { t = t || {}; return (t.input || 0) + (t.output || 0) + (t.reasoning || 0); }
  function cacheTokens(t) { t = t || {}; return (t.cache_read || 0) + (t.cache_write || 0); }
  /** 일반 + 캐시 equals totalTokens (reasoning is inside 일반, cache write inside 캐시). */
  function tokenPartsLabel(t) { return '일반 ' + fmtNum(nonCache(t)) + ' / 캐시 ' + fmtNum(cacheTokens(t)); }
  function tokenExactTitle(t) {
    return '일반 ' + fmtCount(nonCache(t)) + ' + 캐시 ' + fmtCount(cacheTokens(t)) + ' = ' + fmtCount(totalTokens(t));
  }
  function cacheRate(t) {
    t = t || {};
    var d = (t.input || 0) + (t.cache_read || 0) + (t.cache_write || 0);
    return d > 0 ? (t.cache_read || 0) / d * 100 : 0;
  }
  function tokensKnown(b) {
    if (b && typeof b.tokens_known === 'boolean') return b.tokens_known;
    return totalTokens((b && b.tokens) || b) > 0;
  }
  function tokenLabel(b) {
    if (!tokensKnown(b)) return '토큰 미집계';
    return fmtNum(totalTokens((b && b.tokens) || b)) + ' tokens';
  }
  function tokenSumLabel(t) {
    return totalTokens(t) ? fmtNum(totalTokens(t)) : '토큰 미집계';
  }
  function fileCountOf(b) {
    if (b && typeof b.file_count === 'number') return b.file_count;
    return asArray(b && b.files_touched).length;
  }
  /** File count is omitted when zero so a block with no telemetry is not "0파일 · 0 tokens". */
  function activityBits(b, opts) {
    opts = opts || {};
    var parts = [];
    if (opts.project && b && b.project) parts.push(b.project);
    var n = fileCountOf(b);
    if (n > 0) parts.push(n + '파일');
    parts.push(tokenLabel(b));
    return parts.join(' · ');
  }
  function cachePct(t) {
    if (!totalTokens(t)) return '-';
    return Math.round(cacheRate(t)) + '%';
  }
  var OUTCOME_LABEL = { completed: '완료', failed: '실패', incomplete: '미완료' };
  var TRIAGE_LABEL = { open: '미확인', acknowledged: '확인', resolved: '해결', muted: '묵음' };
  function addTokens(into, t) {
    t = t || {};
    ['input', 'output', 'cache_read', 'cache_write', 'reasoning'].forEach(function (k) { into[k] = (into[k] || 0) + (t[k] || 0); });
    return into;
  }
  function tokensOf(blocks) { return blocks.reduce(function (acc, b) { return addTokens(acc, b.tokens); }, {}); }
  // Same rule as blocks.ActiveSec / server blockSeconds.
  function activeSec(b) {
    var s = Number(b && b.duration_sec) || 0;
    return s < 60 ? 60 : s;
  }
  function duration(blocks) { return sum(blocks, activeSec); }
  function hasAnomaly(b) { return asArray(b.anomalies).length > 0; }
  function anomalyText(b) { return asArray(b.anomalies).map(function (a) { return a.label || a.code; }).join(', '); }
  function summaryText(b) { return b.llm_summary || b.rule_summary || ''; }

  function collectorLabel(c) { return c.name || c.hostname || c.id; }
  function hostnameDup(c) {
    var host = c && c.hostname;
    if (!host) return false;
    var n = 0;
    asArray(state.collectors).forEach(function (x) { if (x && x.hostname === host) n++; });
    return n > 1;
  }
  /** Disambiguate identical hostnames with alias, IP, and a short device id. */
  function deviceDisplayName(c) {
    if (!c) return '';
    var base = c.name || c.hostname || c.id || '';
    if (!hostnameDup(c)) return base;
    var bits = [];
    if (c.name && c.hostname && c.name !== c.hostname) bits.push(c.hostname);
    if (c.last_ip) bits.push(c.last_ip);
    if (c.id) bits.push(String(c.id).slice(0, 6));
    return bits.length ? base + ' · ' + bits.join(' · ') : base;
  }
  function collectorOptionLabel(c) {
    var name = deviceDisplayName(c);
    if (c.last_ip && name.indexOf(c.last_ip) < 0) return name + ' (' + c.last_ip + ')';
    return name;
  }
  function outboxThreshold() {
    var s = state.settings;
    if (!s || s.outbox_alert_threshold == null || s.outbox_alert_threshold === '') return 20;
    return Number(s.outbox_alert_threshold);
  }
  function outboxHot(c) {
    var limit = outboxThreshold();
    var n = (c && c.outbox_pending) || 0;
    if (limit <= 0 || n <= 0) return false;
    if (n >= limit || c.status === 'error') return true;
    var floor = Math.max(10, Math.floor(limit / 2));
    if (floor > limit) floor = limit;
    return c.status === 'offline' && n >= floor;
  }
  function collectorColor(color) { return color && /^#[0-9a-fA-F]{6}$/.test(color) ? color : '#6b7280'; }
  function osLabel(os) { return { darwin: 'macOS', linux: 'Linux', windows: 'Windows' }[os] || os || ''; }
  function infraName(b) { return b.collector_name || b.collector_id || '-'; }
  function infraText(m) { return m.ip ? m.name + ' · ' + m.ip : m.name; }

  function groupBy(list, keyFn) {
    var map = {}, order = [];
    list.forEach(function (x) {
      var k = keyFn(x);
      if (!map[k]) { map[k] = []; order.push(k); }
      map[k].push(x);
    });
    return order.map(function (k) { return { key: k, items: map[k] }; });
  }
  /** Per-collector rollup of blocks, busiest first. */
  function infraRollup(blocks) {
    return groupBy(blocks, function (b) { return b.collector_id || b.collector_name || 'unknown'; }).map(function (g) {
      var b = g.items[0];
      return { id: b.collector_id || '', name: infraName(b), color: b.collector_color, ip: b.collector_ip, count: g.items.length, sec: duration(g.items), tokens: tokensOf(g.items) };
    }).sort(function (a, b) { return b.sec - a.sec; });
  }
  /** Per-agent-family rollup of blocks in the canonical family order. */
  function agentRollup(blocks) {
    var order = FAMILIES.map(function (f) { return f.id; }).concat('other');
    return groupBy(blocks, function (b) { return famOf(b.agent); }).map(function (g) {
      return { fam: g.key, items: g.items, sec: duration(g.items), tokens: tokensOf(g.items) };
    }).sort(function (a, b) { return order.indexOf(a.fam) - order.indexOf(b.fam); });
  }
  /** Short "what was worked on" line from titles and projects, falling back to summaries. */
  function workDigest(items, max) {
    var recent = items.slice().sort(function (a, b) { return (b.duration_sec || 0) - (a.duration_sec || 0); });
    var titles = uniq(recent.map(function (b) { return b.title; })).slice(0, max);
    var projects = uniq(recent.map(function (b) { return b.project; })).slice(0, 3);
    if (titles.length) return (projects.length ? projects.join(', ') + ' — ' : '') + titles.join(', ');
    var summaries = uniq(recent.map(summaryText)).slice(0, 1);
    if (summaries.length) return summaries[0].length > 160 ? summaries[0].slice(0, 160) + '…' : summaries[0];
    return projects.length ? projects.join(', ') : '요약할 제목이 없습니다.';
  }

  function infraTag(name, color, ip, onclick) {
    var attrs = { class: 'infra-tag', style: { '--infra': collectorColor(color) } };
    if (onclick) { attrs.type = 'button'; attrs.onclick = onclick; attrs.title = name + ' 필터'; }
    return h(onclick ? 'button' : 'span', attrs,
      h('span', { class: 'dot', 'aria-hidden': 'true' }),
      h('span', { class: 'truncate' }, ip ? name + ' · ' + ip : name));
  }
  function agentBadge(agent) {
    return h('span', { class: 'agent-badge ' + agClass(agent) }, h('span', { class: 'dot', 'aria-hidden': 'true' }), agentLabel(agent));
  }
  function statusBadge(status, c) {
    var s = STATUS[status] || { label: status || '알 수 없음', color: 'var(--outline)' };
    var label = s.label;
    if (c && status === 'delayed' && c.last_heartbeat_at) label += ' ' + Math.max(1, Math.floor((Date.now() / 1000 - c.last_heartbeat_at) / 60)) + '분';
    if (c && status === 'offline' && c.last_heartbeat_at) label += ' · ' + fmtDateTime(c.last_heartbeat_at);
    return h('span', { class: 'status-badge', style: { '--badge': s.color } }, label);
  }

  // ---------------------------------------------------------------- feedback
  var toastTimer = null;
  function toast(msg, isError) {
    var t = $('#toast');
    t.textContent = msg;
    t.classList.toggle('is-error', !!isError);
    t.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { t.hidden = true; }, 3200);
  }
  function isAuthError(e) { return e && e.message === '로그인이 필요합니다'; }

  function copyText(text) {
    if (navigator.clipboard && window.isSecureContext) {
      return navigator.clipboard.writeText(text).then(function () { toast('복사했습니다'); }, function () { legacyCopy(text); });
    }
    legacyCopy(text);
    return Promise.resolve();
  }
  function legacyCopy(text) {
    var ta = h('textarea', { style: { position: 'fixed', opacity: '0' } });
    ta.value = text;
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand('copy'); toast('복사했습니다'); } catch (e) { toast('복사 실패', true); }
    document.body.removeChild(ta);
  }
  function saveBlob(blob, filename) {
    var url = URL.createObjectURL(blob);
    var a = h('a', { href: url, download: filename });
    document.body.appendChild(a);
    a.click();
    setTimeout(function () { URL.revokeObjectURL(url); a.remove(); }, 100);
  }

  // ---------------------------------------------------------------- API
  function api(method, path, body) {
    var opts = { method: method, credentials: 'same-origin', headers: { 'Accept': 'application/json' } };
    if (body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    }
    busy(1);
    return fetch(API + path, opts).finally(function () { busy(-1); }).then(function (res) {
      if (res.status === 401 && path.indexOf('/auth/') !== 0) {
        showLogin();
        throw new Error('로그인이 필요합니다');
      }
      return res.text().then(function (txt) {
        var data = null;
        if (txt) { try { data = JSON.parse(txt); } catch (e) { data = txt; } }
        if (!res.ok) {
          var err = new Error((data && (data.error || data.message)) || ('HTTP ' + res.status));
          err.status = res.status;
          throw err;
        }
        return data;
      });
    });
  }
  /** Global progress bar while any request is in flight (shown after a short delay by CSS). */
  var inflight = 0;
  function busy(n) {
    inflight = Math.max(0, inflight + n);
    if (typeof document !== 'undefined' && document.body) {
      document.body.classList.toggle('is-busy', inflight > 0);
      var main = document.getElementById('main');
      if (main) main.setAttribute('aria-busy', String(inflight > 0));
    }
  }
  function qs(params) {
    var parts = [];
    Object.keys(params).forEach(function (k) {
      var v = params[k];
      if (v === '' || v === null || v === undefined) return;
      parts.push(encodeURIComponent(k) + '=' + encodeURIComponent(v));
    });
    return parts.length ? '?' + parts.join('&') : '';
  }

  // Short-lived client cache: TTL, in-flight dedup, stale-while-revalidate.
  function cacheGet(key, ttlMs) {
    var entry = state.apiCache[key];
    if (!entry) return null;
    if (Date.now() - entry.ts > ttlMs) { delete state.apiCache[key]; return null; }
    return entry;
  }
  function cacheSet(key, data) {
    var keys = Object.keys(state.apiCache);
    if (keys.length >= CACHE_MAX_ENTRIES && !state.apiCache[key]) {
      var oldest = keys.sort(function (a, b) { return state.apiCache[a].ts - state.apiCache[b].ts; })[0];
      if (oldest) delete state.apiCache[oldest];
    }
    state.apiCache[key] = { data: data, ts: Date.now() };
  }
  function invalidateCache(prefix) {
    // Responses already in flight predate the mutation and must not be reused.
    state.cacheGen++;
    state.apiInflight = {};
    Object.keys(state.apiCache).forEach(function (k) {
      if (!prefix || k.indexOf(prefix) === 0) delete state.apiCache[k];
    });
  }
  function fetchAndCache(path) {
    if (state.apiInflight[path]) return state.apiInflight[path];
    var gen = state.cacheGen;
    var p = api('GET', path).then(function (data) {
      if (gen === state.cacheGen) { delete state.apiInflight[path]; cacheSet(path, data); }
      return data;
    }, function (err) {
      if (gen === state.cacheGen) delete state.apiInflight[path];
      throw err;
    });
    state.apiInflight[path] = p;
    return p;
  }
  function cachedGet(path, ttlMs, opts) {
    opts = opts || {};
    if (opts.force) { delete state.apiCache[path]; delete state.apiInflight[path]; return fetchAndCache(path); }
    var hit = cacheGet(path, ttlMs);
    if (!hit) return fetchAndCache(path);
    if (opts.onRefresh && Date.now() - hit.ts > ttlMs * 0.6 && !state.apiInflight[path]) {
      fetchAndCache(path).then(opts.onRefresh, function () {});
    }
    return Promise.resolve(hit.data);
  }

  // ---------------------------------------------------------------- auth
  function syncLogoutButton() {
    $('#logout-btn').hidden = !(state.auth.mode === 'password' && state.auth.authenticated);
  }
  function checkAuth() {
    return api('GET', '/auth/status').then(function (s) {
      state.auth = s || { mode: 'none', authenticated: true };
      syncLogoutButton();
      if (state.auth.mode === 'password' && !state.auth.authenticated) { showLogin(); return false; }
      hideLogin();
      return true;
    }).catch(function () {
      // Server unreachable or no auth endpoint — try to continue.
      return true;
    });
  }
  function showLogin() {
    var m = $('#login-modal');
    if (!m.hidden) return;
    m.hidden = false;
    setTimeout(function () { $('#login-password').focus(); }, 0);
  }
  function hideLogin() { $('#login-modal').hidden = true; }
  function onLogin(e) {
    e.preventDefault();
    var err = $('#login-error');
    err.hidden = true;
    api('POST', '/auth/login', { password: $('#login-password').value }).then(function () {
      $('#login-password').value = '';
      return checkAuth();
    }).then(function (ok) {
      if (ok) { hideLogin(); invalidateCache(); boot(); }
    }).catch(function (ex) {
      err.textContent = ex.status === 429 ? '시도가 너무 많습니다. 잠시 후 다시 시도하세요.' : '비밀번호가 올바르지 않습니다.';
      err.hidden = false;
    });
  }
  function onLogout() {
    api('POST', '/auth/logout').catch(function () {}).then(function () {
      invalidateCache();
      state.auth.authenticated = false;
      syncLogoutButton();
      showLogin();
    });
  }

  // ---------------------------------------------------------------- routing / shell
  function tabFromLocation() {
    var hsh = location.hash.replace(/^#\/?/, '');
    if (TABS.indexOf(hsh) >= 0) return hsh;
    var p = location.pathname.replace(/^\/+/, '').split('/')[0];
    if (p === 'dashboard') return 'devices';
    return TABS.indexOf(p) >= 0 ? p : 'calendar';
  }
  function setTab(tab, push) {
    if (TABS.indexOf(tab) < 0) tab = 'calendar';
    var changed = state.tab !== tab;
    state.tab = tab;
    $all('.nav-item').forEach(function (a) {
      if (a.dataset.tab === tab) a.setAttribute('aria-current', 'page');
      else a.removeAttribute('aria-current');
    });
    TABS.forEach(function (t) { $('#view-' + t).hidden = t !== tab; });
    closeSidebar();
    closeSearch();
    renderLegend({}, '불러오는 중');
    if (changed || push) window.scrollTo(0, 0);
    // The URL query (deep link, reload, Back) must be applied before the
    // header and the push, or the old period is drawn and recorded.
    applyPendingQuery();
    writePageURL(!!push);
    loadTab(tab);
    renderFilterBanner();
  }
  /** Records a navigation step (period, view, date) so Back returns to it. */
  function navStep() { writePageURL(true); state.navPush = false; }
  function loadTab(tab) {
    if (state.auth.mode === 'password' && !state.auth.authenticated) return;
    clearInterval(state.logTimer);
    applyPendingQuery();
    savePrefs();
    renderHeader();
    renderMiniCalendar();
    if (tab === 'calendar') ensureCollectors().then(loadCalendar);
    else if (tab === 'timeline') ensureCollectors().then(function () { loadTimeline(); });
    else if (tab === 'projects') ensureCollectors().then(function () { loadProjects(); });
    else if (tab === 'journal') { loadActivity(); ensureCollectors().then(function () { loadJournal(); }); }
    else if (tab === 'analytics') ensureCollectors().then(function () { loadAnalyticsPanel(); });
    else if (tab === 'devices') loadDevices();
    else if (tab === 'settings') { loadSettingsForm(); refreshAuthStatus(); }
  }
  function currentView() { return state.tab === 'journal' ? 'day' : state.tab === 'calendar' ? state.calView : ''; }

  function renderHeader() {
    var tab = state.tab;
    var gantt = tab === 'timeline', explorer = tab === 'projects';
    var dated = tab === 'calendar' || tab === 'journal' || tab === 'analytics' || gantt || explorer;
    var title = '설정';
    if (tab === 'calendar') title = state.calView === 'month' ? monthLabel(state.date) : weekLabel(state.date);
    else if (tab === 'journal') title = dayLabel(state.date);
    else if (tab === 'analytics') {
      var r = metricRange(), panel = activePanel();
      var spanLabel = isAll(state.metricDays) ? allRangeLabel(panel === 'words' ? state.kwData : state.metrics) : state.metricOffset ? mmdd(r.from) + ' – ' + mmdd(r.to) : '최근 ' + state.metricDays + '일';
      title = panel === 'logs' ? '통계 · 실시간 서버 LOG' : (panel === 'words' ? '키워드 지도 · ' : '통계 및 BI · ') + spanLabel;
    } else if (gantt) {
      title = (state.tlMode === 'infra' ? '인프라 간트 · ' : '프로젝트 간트 · ') +
        (state.tlRange === 'all' ? allRangeLabel(state.tlData) : state.tlRange === 'day' ? dayLabel(state.date) : state.tlRange === 'week' ? weekLabel(state.date) : monthLabel(state.date));
    } else if (explorer) {
      var pr = projRange();
      title = '프로젝트 · 폴더 · ' + (isAll(state.projDays) ? allRangeLabel(state.projData) : state.projDays === 1 ? dayLabel(pr.to) : state.projOffset ? mmdd(pr.from) + ' – ' + mmdd(pr.to) : '최근 ' + state.projDays + '일');
    } else if (tab === 'devices') title = '기기 및 페어링';
    $('#page-title').textContent = title;
    document.title = (tab === 'settings' ? '설정' : title) + ' · AgentLog';
    // "전체" has no previous/next period.
    var allTime = (tab === 'analytics' && isAll(state.metricDays)) || (explorer && isAll(state.projDays)) || (gantt && state.tlRange === 'all');
    // The server log has no period; only BI has an export.
    var logs = tab === 'analytics' && activePanel() === 'logs';
    if (logs) dated = false;
    $('#period-nav').hidden = !dated || allTime;
    $('#nav-today').hidden = !dated || allTime;
    // 월간/주간/일간 only switches the calendar and the journal.
    $('#view-switcher').hidden = !(tab === 'calendar' || tab === 'journal');
    $('#tl-range-switcher').hidden = !gantt;
    $('#header-export').hidden = !dated || (tab === 'analytics' && activePanel() !== 'bi');
    $all('#tl-range-switcher button').forEach(function (b) { b.setAttribute('aria-pressed', String(b.dataset.range === state.tlRange)); });
    var view = currentView();
    $all('#view-switcher button').forEach(function (b) { b.setAttribute('aria-pressed', String(b.dataset.view === view)); });
    var unit = tab === 'calendar' ? (state.calView === 'month' ? '달' : '주') : tab === 'journal' ? '날짜'
      : gantt ? ({ day: '날짜', week: '주', month: '달' }[state.tlRange] || '기간') : '기간';
    $('#nav-prev').setAttribute('aria-label', '이전 ' + unit + ' (←)');
    $('#nav-next').setAttribute('aria-label', '다음 ' + unit + ' (→)');
    $('#nav-prev').title = '이전 ' + unit + ' (←)';
    $('#nav-next').title = '다음 ' + unit + ' (→)';
    // Do not offer a future period that cannot have data.
    var atNow = (tab === 'analytics' && !state.metricOffset) || (explorer && !state.projOffset);
    $('#nav-next').disabled = atNow;
  }

  // ---------------------------------------------------------------- all-time ranges
  function isAll(v) { return v === 'all'; }
  /** "전체 기간" plus the resolved span once the server answered. */
  function allRangeLabel(data) {
    if (data && data.from_ts && data.to_ts) {
      var from = dayOf(data.from_ts), to = dayOf(Math.max(data.from_ts, data.to_ts - 1));
      return '전체 기간 (' + from.replace(/-/g, '.') + ' – ' + to.replace(/-/g, '.') + ')';
    }
    return '전체 기간';
  }

  // ---------------------------------------------------------------- remembered choices
  var PREF_KEYS = ['calView', 'tlRange', 'tlMode', 'tlColor', 'projDays', 'projMerge', 'metricDays'];
  function loadPrefs() {
    try {
      var p = JSON.parse(localStorage.getItem('agentlog.prefs') || '{}');
      PREF_KEYS.forEach(function (k) { if (p[k] !== undefined && p[k] !== null) state[k] = p[k]; });
    } catch (e) {}
    if (['month', 'week'].indexOf(state.calView) < 0) state.calView = 'month';
    if (['day', 'week', 'month', 'all'].indexOf(state.tlRange) < 0) state.tlRange = 'day';
    if (!validSpan(state.projDays)) state.projDays = 30;
    if (!validSpan(state.metricDays) || state.metricDays === 1) state.metricDays = 14;
  }
  function validSpan(v) { return v === 'all' || [1, 7, 14, 30, 90].indexOf(Number(v)) >= 0; }
  function savePrefs() {
    var p = {};
    PREF_KEYS.forEach(function (k) { p[k] = state[k]; });
    try { localStorage.setItem('agentlog.prefs', JSON.stringify(p)); } catch (e) {}
  }

  function selectDate(iso) {
    state.date = iso;
    state.miniMonth = iso.slice(0, 7);
    $('#j-date').value = iso;
  }
  function openDay(iso) {
    selectDate(iso);
    setTab('journal', true);
  }
  /** Mini calendar / heatmap click: move the current dated view to that day. */
  function goToDay(iso) {
    var tab = state.tab;
    if (tab === 'calendar' || tab === 'timeline') {
      selectDate(iso);
      if (tab === 'timeline' && state.tlRange === 'all') state.tlRange = 'day';
      closeSidebar();
      navStep();
      loadTab(tab);
    } else {
      openDay(iso);
    }
  }
  function movePeriod(n) {
    if ($('#period-nav').hidden || (n > 0 && $('#nav-next').disabled)) return;
    state.navPush = true; // the reload inside records the new period as a history step
    movePeriodRaw(n);
    navStep();
  }
  function movePeriodRaw(n) {
    if (state.tab === 'calendar') {
      selectDate(state.calView === 'month' ? shiftMonth(state.date, n) : shiftISO(state.date, n * 7));
      loadTab('calendar');
    } else if (state.tab === 'journal') {
      selectDate(shiftISO(state.date, n));
      loadTab('journal');
    } else if (state.tab === 'timeline') {
      selectDate(state.tlRange === 'month' ? shiftMonth(state.date, n) : shiftISO(state.date, state.tlRange === 'week' ? n * 7 : n));
      loadTab('timeline');
    } else if (state.tab === 'projects') {
      state.projOffset = Math.min(0, state.projOffset + n);
      loadTab('projects');
    } else if (state.tab === 'analytics') {
      state.metricOffset = Math.min(0, state.metricOffset + n);
      renderHeader();
      loadAnalyticsPanel();
    }
  }
  function goToday() {
    selectDate(todayISO());
    state.metricOffset = 0;
    state.projOffset = 0;
    state.weekScrolled = '';
    navStep();
    loadTab(state.tab);
  }
  function switchView(view) {
    if (view === 'day') { setTab('journal', true); return; }
    state.calView = view;
    savePrefs();
    setTab('calendar', true);
  }

  // ---------------------------------------------------------------- empty-day guidance
  /** Nearest day with recorded activity before (dir<0) or after (dir>0) iso. */
  function nearestActiveDay(iso, dir) {
    var days = Object.keys(state.activeDays || {}).sort();
    if (dir < 0) { for (var i = days.length - 1; i >= 0; i--) if (days[i] < iso) return days[i]; }
    else { for (var j = 0; j < days.length; j++) if (days[j] > iso) return days[j]; }
    return '';
  }
  function ensureActiveDays() {
    if (state.activeDays) return Promise.resolve(state.activeDays);
    return cachedGet('/activity-days?months=all', CACHE_TTL_HISTORY).then(function (r) {
      state.activeDays = activityMap(r);
      return state.activeDays;
    }, function () { return {}; });
  }
  /** Empty state for a single day, with one-click jumps to the nearest active days. */
  function emptyDay(msg, iso, go) {
    var box = h('div', { class: 'empty empty-day' }, h('p', null, msg));
    var row = h('div', { class: 'row wrap gap-sm center-row' });
    box.appendChild(row);
    ensureActiveDays().then(function () {
      var prev = nearestActiveDay(iso, -1), next = nearestActiveDay(iso, 1);
      if (prev) row.appendChild(h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { go(prev); } }, icon('chevron_left'), '이전 기록일 · ' + mmdd(prev)));
      if (next) row.appendChild(h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { go(next); } }, '다음 기록일 · ' + mmdd(next), icon('chevron_right')));
      if (!prev && !next) row.appendChild(h('span', { class: 'body-sm muted' }, '아직 수집된 기록이 없습니다. [기기 및 페어링]에서 기기를 연결하세요.'));
    });
    return box;
  }
  function jumpJournal(iso) { selectDate(iso); navStep(); loadTab('journal'); }
  function jumpTimeline(iso) { selectDate(iso); navStep(); loadTab('timeline'); }

  /** Inline error with a retry button instead of a disappearing toast. */
  function errorBox(msg, retry) {
    return h('div', { class: 'empty is-error', role: 'alert' },
      h('p', null, msg),
      retry ? h('button', { class: 'btn btn-sm', type: 'button', onclick: retry }, icon('refresh'), '다시 시도') : null);
  }

  function openSidebar() {
    $('#sidebar').classList.add('open');
    $('#sidebar-backdrop').hidden = false;
    $('#mobile-menu').setAttribute('aria-expanded', 'true');
  }
  function closeSidebar() {
    $('#sidebar').classList.remove('open');
    $('#sidebar-backdrop').hidden = true;
    $('#mobile-menu').setAttribute('aria-expanded', 'false');
  }

  function syncThemeControls() {
    var light = document.documentElement.getAttribute('data-theme') === 'light';
    $all('.theme-icon').forEach(function (el) { el.textContent = light ? 'dark_mode' : 'light_mode'; });
    $('#theme-label').textContent = light ? '다크 모드' : '라이트 모드';
  }
  function toggleTheme() {
    var next = document.documentElement.getAttribute('data-theme') === 'light' ? 'dark' : 'light';
    document.documentElement.setAttribute('data-theme', next);
    try { localStorage.setItem('agentlog.theme', next); } catch (e) {}
    syncThemeControls();
  }

  function loadVersion() {
    return fetch('/healthz', { credentials: 'same-origin' }).then(function (res) { return res.json(); }).then(function (r) {
      if (!r || !r.version) return;
      var el = $('#brand-version');
      el.textContent = 'v' + String(r.version).replace(/^v/, '');
      el.hidden = false;
    }).catch(function () {});
  }

  // ---------------------------------------------------------------- sidebar
  var miniSeq = 0;
  function activityMonthsFor(month) {
    var now = todayISO();
    var back = (Number(now.slice(0, 4)) - Number(month.slice(0, 4))) * 12 + Number(now.slice(5, 7)) - Number(month.slice(5, 7));
    return back < 6 ? '/activity-days?months=6' : '/activity-days?months=24';
  }
  function renderMiniCalendar() {
    var month = state.miniMonth;
    var first = month + '-01';
    var seq = ++miniSeq;
    function paint(active) {
      var grid = clear($('#sidebar-mini-cal'));
      $('#mini-month').textContent = monthLabel(first);
      for (var i = 0; i < weekdayOf(first); i++) grid.appendChild(h('span'));
      var last = Number(monthEnd(first).slice(8)), today = todayISO();
      for (var d = 1; d <= last; d++) {
        (function (iso, n) {
          var cls = 'mini-day' + (active[iso] ? ' active' : '') + (iso === today ? ' today' : '') + (iso === state.date ? ' selected' : '');
          grid.appendChild(h('button', { class: cls, type: 'button', 'aria-current': iso === state.date ? 'date' : null, 'aria-label': dayLabel(iso) + (state.tab === 'calendar' || state.tab === 'timeline' ? ' 보기' : ' 일지 보기') + (active[iso] ? ' (활동 있음)' : ''), onclick: function () { goToDay(iso); } }, n));
        })(month + '-' + pad2(d), d);
      }
    }
    var path = activityMonthsFor(month);
    var hit = cacheGet(path, CACHE_TTL_HISTORY);
    paint(hit ? activityMap(hit.data) : {});
    if (!hit) cachedGet(path, CACHE_TTL_HISTORY).then(function (r) { if (seq === miniSeq) paint(activityMap(r)); }).catch(function () {});
  }
  function activityMap(r) {
    var map = {};
    asArray(r && r.days).forEach(function (d) { if (/^\d{4}-\d{2}-\d{2}$/.test(d.date)) map[d.date] = d; });
    return map;
  }

  /** Agent share of active time in whatever range the current view loaded. */
  function renderLegend(secByFam, basis) {
    var list = clear($('#sidebar-agent-legend'));
    var total = sum(Object.keys(secByFam || {}), function (k) { return secByFam[k]; });
    FAMILIES.forEach(function (f) {
      var share = total ? Math.round((secByFam[f.id] || 0) / total * 100) + '%' : '–';
      list.appendChild(h('li', { class: 'ag-' + f.id, title: basis ? basis + ' 활성 시간 비중' : null },
        h('span', { class: 'row gap-sm' }, h('span', { class: 'dot', 'aria-hidden': 'true' }), f.label),
        h('span', { class: 'mono muted' }, share)));
    });
  }
  function legendFromBlocks(blocks, basis) {
    var by = {}, total = 0;
    blocks.forEach(function (b) { var f = famOf(b.agent), v = activeSec(b); by[f] = (by[f] || 0) + v; total += v; });
    if (!total && blocks.length) {
      by = {};
      blocks.forEach(function (b) { var f = famOf(b.agent); by[f] = (by[f] || 0) + (totalTokens(b.tokens) || 1); });
    }
    renderLegend(by, basis);
  }

  function activeCollectors() { return state.collectors.filter(function (c) { return c.approved && !c.revoked; }); }
  function renderFleet() {
    var cols = activeCollectors();
    var online = cols.filter(function (c) { return c.status === 'online'; }).length;
    $('#nav-fleet-count').textContent = cols.length ? online + '/' + cols.length : '';
    var box = clear($('#sidebar-machines'));
    if (!cols.length) box.appendChild(h('span', { class: 'side-label' }, '연결된 기기 없음'));
    cols.forEach(function (c) {
      var s = STATUS[c.status] || STATUS.offline;
      var shown = deviceDisplayName(c);
      var text = shown + ((c.last_ip && shown.indexOf(c.last_ip) < 0) || (!c.last_ip && c.os) ? ' · ' + (c.last_ip || osLabel(c.os)) : '');
      box.appendChild(h('button', { class: 'machine', type: 'button', style: { '--infra': collectorColor(c.color) }, title: text + ' · ' + s.label, onclick: function () { closeSidebar(); openDrawer(c.id); } },
        h('span', { class: 'square', 'aria-hidden': 'true' }),
        h('span', { class: 'truncate' }, text),
        h('span', { class: 'dot', style: { background: s.color }, role: 'img', 'aria-label': s.label })));
    });
  }

  // ---------------------------------------------------------------- collectors
  function setCollectors(list) {
    state.collectors = list;
    fillCollectorSelects();
    renderFleet();
  }
  function loadCollectors() {
    return api('GET', '/collectors').then(function (r) {
      setCollectors(asArray(r, 'collectors'));
      return state.collectors;
    });
  }
  function ensureCollectors() {
    if (state.collectors.length) return Promise.resolve(state.collectors);
    return loadCollectors().catch(function () { return []; });
  }
  function fillCollectorSelects() {
    var cols = activeCollectors();
    ['#cal-collector', '#j-collector', '#tl-collector', '#proj-collector', '#metric-collector', '#exp-collector'].forEach(function (sel) {
      var s = $(sel);
      var cur = s.dataset.want || s.value;
      clear(s).appendChild(h('option', { value: '' }, '모든 기기 (' + cols.length + ')'));
      cols.forEach(function (c) { s.appendChild(h('option', { value: c.id }, collectorOptionLabel(c))); });
      s.value = cur;
      if (s.selectedIndex < 0) s.value = '';
      if (s.value === cur || cols.length) delete s.dataset.want;
    });
  }
  function fillAgentSelects() {
    ['#j-agent', '#tl-agent', '#proj-agent', '#metric-agent', '#exp-agent'].forEach(function (sel) {
      var s = $(sel);
      clear(s).appendChild(h('option', { value: '' }, '모든 에이전트'));
      AGENT_OPTIONS.forEach(function (a) { s.appendChild(h('option', { value: a[0] }, a[1])); });
    });
    var cal = clear($('#cal-agent'));
    cal.appendChild(h('option', { value: '' }, '모든 에이전트'));
    FAMILIES.forEach(function (f) { cal.appendChild(h('option', { value: f.id }, f.label)); });
    var chips = clear($('#cal-agent-chips'));
    FAMILIES.forEach(function (f) {
      chips.appendChild(h('button', { class: 'chip ag-' + f.id, type: 'button', 'data-agent': f.id, 'aria-pressed': 'true', onclick: function () {
        state.agentsOff[f.id] = !state.agentsOff[f.id];
        syncAgentFilter();
        renderCalendar();
        writePageURL(false);
        renderFilterBanner();
      } }, h('span', { class: 'dot', 'aria-hidden': 'true' }), f.label));
    });
  }
  function enabledFamilies() { return FAMILIES.map(function (f) { return f.id; }).filter(function (id) { return !state.agentsOff[id]; }); }
  function syncAgentFilter() {
    var on = enabledFamilies();
    $all('#cal-agent-chips .chip').forEach(function (c) { c.setAttribute('aria-pressed', String(!state.agentsOff[c.dataset.agent])); });
    $('#cal-agent').value = on.length === 1 ? on[0] : '';
  }
  function setOnlyAgent(fam) {
    state.agentsOff = {};
    if (fam) FAMILIES.forEach(function (f) { if (f.id !== fam) state.agentsOff[f.id] = true; });
    syncAgentFilter();
    renderCalendar();
    writePageURL(false);
    renderFilterBanner();
  }

  // ---------------------------------------------------------------- calendar
  function calRange() {
    if (state.calView === 'month') return { from: monthStart(state.date), to: monthEnd(state.date) };
    var from = weekStart(state.date);
    return { from: from, to: shiftISO(from, 6) };
  }
  function indexBlocks(list, isSummary) {
    list.forEach(function (b) {
      var prev = state.blockIndex[b.block_id];
      // Summary records never overwrite full records.
      if (isSummary && prev && !prev._summaryOnly) return;
      if (isSummary) b._summaryOnly = true;
      state.blockIndex[b.block_id] = b;
    });
  }
  function calBlocks() {
    return asArray(state.calData && state.calData.blocks).filter(function (b) { return !state.agentsOff[famOf(b.agent)]; });
  }

  function loadCalendar(force) {
    writePageURL(false);
    var month = state.calView === 'month';
    var range = calRange();
    var params = {
      from: range.from, to: range.to,
      idle_gap: $('#cal-gap').value,
      collector: $('#cal-collector').value,
      project: $('#cal-project').value.trim()
    };
    if (month) params.summary_only = 1;
    var path = '/blocks' + qs(params);
    var seq = ++state.calSeq;
    $('#month-view').hidden = !month;
    $('#week-view').hidden = month;
    $all('#cal-filters .month-only').forEach(function (el) { el.hidden = !month; });
    $all('#cal-filters .week-only').forEach(function (el) { el.hidden = month; });
      function apply(r) {
      if (seq !== state.calSeq) return;
      state.calLoading = false;
      state.calData = r || {};
      state.calDataKey = state.calView + ':' + range.from;
      indexBlocks(asArray(state.calData.blocks), month);
      indexBlocks(asArray(state.calData.anomalies), month);
      renderCalendar();
    }
    var view = $(month ? '#month-view' : '#week-view');
    // Never show another period's data under the new heading while loading.
    if (state.calDataKey !== state.calView + ':' + range.from) {
      state.calData = {};
      if (!cacheGet(path, CACHE_TTL_DATA)) showCalendarSkeleton(view);
    }
    return cachedGet(path, CACHE_TTL_DATA, {
      force: force === true,
      onRefresh: function (fresh) { if (state.tab === 'calendar') apply(fresh); }
    }).then(apply).catch(function (e) {
      if (seq !== state.calSeq) return;
      state.calLoading = false;
      renderCalendar();
      if (!isAuthError(e)) toast('블록 조회 실패: ' + e.message, true);
    }).then(function () { if (seq === state.calSeq) view.style.removeProperty('opacity'); });
  }

  function showCalendarSkeleton(view) {
    state.calLoading = true;
    if (view) view.style.removeProperty('opacity');
    var note = h('p', { class: 'muted skeleton', role: 'status' }, '불러오는 중…');
    if (state.calView === 'month') {
      clear($('#month-kpis')).appendChild(h('p', { class: 'muted skeleton', role: 'status' }, '불러오는 중…'));
      clear($('#month-calendar')).appendChild(note);
    } else if ($('#week-scroll')) {
      clear($('#week-scroll')).appendChild(note);
    }
  }
  function renderCalendar() {
    if (state.calLoading && !(state.calData && asArray(state.calData.blocks).length) && !state.calDataKey) return;
    state.calLoading = false;
    if (!state.calData) return;
    var blocks = calBlocks();
    var projects = uniq(asArray(state.calData.blocks).map(function (b) { return b.project; })).sort();
    var list = clear($('#cal-project-list'));
    projects.forEach(function (p) { list.appendChild(h('option', { value: p })); });
    if (state.tab === 'calendar') legendFromBlocks(asArray(state.calData.blocks), state.calView === 'month' ? '이번 달' : '이번 주');
    if (state.calView === 'month') renderMonth(blocks);
    else renderWeek(blocks);
  }

  function kpiCard(title, iconName, iconClass, valueNodes, extra) {
    return h('article', { class: 'kpi' },
      h('header', null, h('h2', null, title), h('span', { class: 'icon ' + (iconClass || ''), 'aria-hidden': 'true' }, iconName)),
      h('div', { class: 'kpi-line' }, valueNodes),
      extra || null);
  }
  function kpiValue(text, cls) { return h('p', { class: 'kpi-value ' + (cls || '') }, text); }
  function mono(text, cls, title) {
    var attrs = { class: 'mono ' + (cls || 'muted') };
    if (title) attrs.title = title;
    return h('span', attrs, text);
  }

  function renderMonthKpis(blocks) {
    var box = clear($('#month-kpis'));
    var sec = duration(blocks);
    var tokens = tokensOf(blocks);
    var activeDays = uniq(blocks.map(function (b) { return dayOf(b.start_ts); })).length;
    var anomalies = {};
    var anomalyBlocks = blocks.filter(hasAnomaly);
    var typeTotal = 0;
    anomalyBlocks.forEach(function (b) {
      asArray(b.anomalies).forEach(function (a) {
        var k = a.label || a.code;
        anomalies[k] = (anomalies[k] || 0) + 1;
        typeTotal++;
      });
    });
    var breakdown = Object.keys(anomalies).sort(function (a, b) { return anomalies[b] - anomalies[a]; }).slice(0, 2).map(function (k) { return k + ' ' + anomalies[k]; }).join(' · ');
    // A block can carry several flags, so type counts are not a partition of the block count.
    var anomalySub = anomalyBlocks.length
      ? '블록 기준' + (typeTotal !== anomalyBlocks.length ? ' · 유형 ' + typeTotal + '건' : '') + (breakdown ? ' · ' + breakdown : '')
      : '감지 없음';
    var mix = agentRollup(blocks).sort(function (a, b) { return b.sec - a.sec; });
    function share(g) { return sec ? Math.round(g.sec / sec * 100) : 0; }

    box.appendChild(kpiCard('총 활성 시간', 'schedule', '', [kpiValue(fmtHours(sec)), mono(activeDays + '일 활성', 'accent-codex')]));
    box.appendChild(kpiCard('작업 블록', 'view_timeline', '', [kpiValue(fmtCount(blocks.length) + '개'), mono('일평균 ' + (activeDays ? (blocks.length / activeDays).toFixed(1) : '0'))]));
    box.appendChild(kpiCard('일반 vs 캐시 토큰', 'token', '', [kpiValue(fmtNum(nonCache(tokens)) + ' / ' + fmtNum(cacheTokens(tokens)), 'md'), mono(pct(cacheRate(tokens)) + ' · ' + tokenExactTitle(tokens), 'accent-antigravity')]));
    box.appendChild(kpiCard('이상 징후', 'warning', 'accent-error', [kpiValue(anomalyBlocks.length + '건', anomalyBlocks.length ? 'is-error' : ''), mono(anomalySub)]));
    box.appendChild(kpiCard('에이전트 비중', 'donut_small', '', [
      h('div', { class: 'mix-bar', role: 'img', 'aria-label': mix.map(function (g) { return famLabel(g.fam) + ' ' + share(g) + '%'; }).join(', ') || '데이터 없음' },
        mix.map(function (g) { return h('span', { class: 'ag-' + g.fam, title: famLabel(g.fam) + ' ' + share(g) + '%', style: { width: share(g) + '%' } }); }))
    ], h('div', { class: 'row between mono muted' }, mix.length ? mix.slice(0, 2).map(function (g) { return h('span', null, famLabel(g.fam) + ' ' + share(g) + '%'); }) : '데이터 없음')));
  }

  function renderMonthCell(iso, items) {
    var today = iso === todayISO();
    var n = Number(iso.slice(8));
    var families = agentRollup(items);
    var infra = infraRollup(items);
    var sec = duration(items), total = totalTokens(tokensOf(items));
    return h('button', { class: 'month-cell' + (today ? ' today' : ''), type: 'button', 'aria-label': dayLabel(iso) + (items.length ? ' · ' + items.length + '개 블록 · ' + fmtDur(sec) : ' · 기록 없음'), onclick: function () { openDay(iso); } },
      h('span', { class: 'row between' },
        h('span', { class: 'day-num' }, n, today ? h('span', { class: 'today-label' }, ' · 오늘') : null),
        items.some(hasAnomaly) ? h('span', { class: 'dot dot-error', title: '이상 징후 감지' }) : null),
      items.length ? [
        h('span', { class: 'agent-pills' }, families.map(function (g) {
          return h('span', { class: 'agent-pill ag-' + g.fam }, h('span', { class: 'dot', 'aria-hidden': 'true' }), h('span', { class: 'agent-label' }, famLabel(g.fam)));
        })),
        h('span', { class: 'cell-infra' }, infra.slice(0, 2).map(function (m) {
          return h('span', { style: { '--infra': collectorColor(m.color) }, title: infraText(m) }, h('span', { class: 'dot', 'aria-hidden': 'true' }), h('span', { class: 'truncate' }, infraText(m)));
        }), infra.length > 2 ? h('span', null, '+' + (infra.length - 2) + '개 기기') : null),
        h('span', { class: 'cell-foot mono' }, h('span', null, fmtDur(sec)), h('span', null, total > 0 ? fmtNum(total) : '토큰 미집계')),
        h('span', { class: 'cell-compact mono' }, fmtH(sec))
      ] : h('span', { class: 'cell-none' }, '기록 없음'));
  }

  function renderMonth(blocks) {
    renderMonthKpis(blocks);
    var first = monthStart(state.date), last = monthEnd(state.date);
    var byDay = {};
    blocks.forEach(function (b) { var d = dayOf(b.start_ts); (byDay[d] || (byDay[d] = [])).push(b); });
    var grid = h('div', { class: 'month-grid' });
    var lead = weekdayOf(first), count = Number(last.slice(8)), cells = Math.ceil((lead + count) / 7) * 7;
    for (var i = 0; i < cells; i++) {
      var iso = shiftISO(first, i - lead);
      if (iso < first || iso > last) {
        grid.appendChild(h('div', { class: 'month-cell outside' }, h('span', { class: 'day-num' }, Number(iso.slice(5, 7)) + '/' + Number(iso.slice(8)))));
      } else {
        grid.appendChild(renderMonthCell(iso, byDay[iso] || []));
      }
    }
    var card = clear($('#month-calendar'));
    card.setAttribute('aria-label', monthLabel(first) + ' 캘린더');
    card.appendChild(h('div', { class: 'month-weekdays' }, WEEKDAYS.map(function (d) { return h('span', null, d); })));
    card.appendChild(grid);

    var box = clear($('#month-agents'));
    var groups = agentRollup(blocks);
    if (!groups.length) box.appendChild(empty('이번 달 작업 기록이 없습니다.'));
    groups.forEach(function (g) {
      box.appendChild(h('article', { class: 'work-card' },
        h('div', { class: 'stack-sm' },
          h('header', { class: 'row between gap-sm' }, agentBadge(g.fam), mono(fmtHours(g.sec) + ' · ' + g.items.length + '블록')),
          h('p', null, workDigest(g.items, 4))),
        h('footer', null, infraRollup(g.items).map(function (m) {
          return infraTag(m.name, m.color, m.ip, function () {
            var sel = $('#cal-collector');
            sel.value = sel.value === m.id ? '' : m.id;
            loadCalendar();
          });
        }))));
    });
  }

  /** Splits blocks into one day column and assigns side-by-side lanes. */
  function dayLayout(blocks, iso) {
    var minSpan = MIN_BLOCK_PX / HOUR_PX * 60;
    var segs = [];
    blocks.forEach(function (b) {
      var s = tzParts(b.start_ts), e = tzParts(Math.max(b.end_ts, b.start_ts + 60));
      if (s.date > iso || e.date < iso) return;
      var start = s.date < iso ? 0 : s.hour * 60 + s.minute;
      var end = e.date > iso ? 1440 : e.hour * 60 + e.minute;
      if (end <= start && s.date < iso) return;
      var visEnd = Math.max(end, start + minSpan);
      if (visEnd > 1440) { start = Math.min(start, 1440 - minSpan); visEnd = 1440; }
      segs.push({ block: b, start: start, end: visEnd });
    });
    segs.sort(function (a, b) { return a.start - b.start || b.end - a.end; });
    var cluster = [], clusterEnd = -1, laneEnds = [];
    function flush() { cluster.forEach(function (x) { x.lanes = laneEnds.length; }); cluster = []; laneEnds = []; }
    segs.forEach(function (seg) {
      if (seg.start >= clusterEnd) flush();
      var lane = 0;
      while (lane < laneEnds.length && laneEnds[lane] > seg.start) lane++;
      laneEnds[lane] = seg.end;
      seg.lane = lane;
      cluster.push(seg);
      clusterEnd = Math.max(clusterEnd, seg.end);
    });
    flush();
    return segs;
  }

  function weekBlock(seg) {
    var b = seg.block;
    var width = 100 / seg.lanes;
    var machine = infraName(b) + (b.collector_ip ? ' · ' + b.collector_ip : '');
    var title = b.title || b.project || agentLabel(b.agent);
    var tip = title + ' · ' + agentLabel(b.agent) + ' · ' + machine + ' · ' + fmtRange(b.start_ts, b.end_ts) + (hasAnomaly(b) ? ' · ' + anomalyText(b) : '');
    return h('button', {
      class: 'week-block ' + agClass(b.agent) + (seg.lanes >= 3 ? ' narrow' : ''), type: 'button', title: tip, 'aria-label': tip,
      style: {
        top: (seg.start / 60 * HOUR_PX) + 'px',
        height: Math.max(MIN_BLOCK_PX, (seg.end - seg.start) / 60 * HOUR_PX - 2) + 'px',
        left: 'calc(' + (seg.lane * width) + '% + 2px)',
        width: 'calc(' + width + '% - 4px)'
      },
      onclick: function () { openBlock(b.block_id); }
    },
      h('span', { class: 'bar', 'aria-hidden': 'true' }),
      h('span', { class: 'content' },
        h('span', { class: 'stack-xs' },
          h('span', { class: 'meta' }, h('span', null, machine), hasAnomaly(b) ? h('span', { class: 'dot dot-sm dot-error' }) : null),
          h('span', { class: 'title' }, title)),
        h('span', { class: 'meta' }, h('span', { title: b.project || '' }, b.project || ''), h('span', null, tokenLabel(b)))));
  }

  function renderWeek(blocks) {
    var from = weekStart(state.date), today = todayISO();
    var scroll = $('#week-scroll');
    var keepTop = scroll.scrollTop;
    var offset = '';
    try {
      offset = new Intl.DateTimeFormat('ko-KR', { timeZone: tz(), timeZoneName: 'short' }).formatToParts(new Date()).filter(function (p) { return p.type === 'timeZoneName'; })[0].value;
    } catch (e) {}
    var head = h('div', { class: 'week-head' }, h('div', { class: 'tz', title: tz() }, tz() === 'Asia/Seoul' ? 'KST' : offset));
    var body = h('div', { class: 'week-body' }, h('div', { class: 'week-hours' }, Array.from({ length: 24 }, function (_, i) { return h('div', null, pad2(i) + ':00'); })));
    var earliest = null;
    for (var i = 0; i < 7; i++) {
      (function (iso) {
        var isToday = iso === today;
        head.appendChild(h('button', { class: isToday ? 'today' : null, type: 'button', title: dayLabel(iso) + ' 일지 보기', onclick: function () { openDay(iso); } },
          h('span', null, WEEKDAYS[weekdayOf(iso)] + (isToday ? ' · 오늘' : '')), h('span', { class: 'mono' }, mmdd(iso))));
        var segs = dayLayout(blocks, iso);
        if (segs.length && (earliest === null || segs[0].start < earliest)) earliest = segs[0].start;
        body.appendChild(h('div', { class: 'week-col' + (isToday ? ' today' : '') }, segs.map(weekBlock)));
      })(shiftISO(from, i));
    }
    clear(scroll).appendChild(h('div', { class: 'week-canvas' }, head, body));
    renderRail(blocks);
    // Scroll once per week to the first activity; refreshes keep the position.
    if (state.weekScrolled !== from && earliest !== null) {
      state.weekScrolled = from;
      var top = Math.max(0, Math.floor(earliest / 60) * HOUR_PX);
      requestAnimationFrame(function () { scroll.scrollTo({ top: top, behavior: reducedMotion() ? 'auto' : 'smooth' }); });
    } else {
      scroll.scrollTop = state.weekScrolled === from ? keepTop : 8 * HOUR_PX;
    }
  }
  function reducedMotion() { return window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches; }

  function renderRail(blocks) {
    var groups = agentRollup(blocks);
    $('#cal-token-total').textContent = '총 ' + tokenSumLabel(tokensOf(blocks));
    var tokenBox = clear($('#cal-token-summary'));
    var workBox = clear($('#cal-work-summary'));
    if (!groups.length) {
      tokenBox.appendChild(h('p', { class: 'body-sm muted' }, '데이터 없음'));
      workBox.appendChild(h('p', { class: 'body-sm muted' }, '데이터 없음'));
    }
    groups.slice().sort(function (a, b) { return totalTokens(b.tokens) - totalTokens(a.tokens); }).forEach(function (g) {
      tokenBox.appendChild(h('div', { class: 'rail-card ag-' + g.fam },
        h('div', { class: 'row between' },
          h('span', { class: 'row gap-sm label-md' }, h('span', { class: 'dot', 'aria-hidden': 'true' }), famLabel(g.fam)),
          h('span', { class: 'mono' }, fmtNum(totalTokens(g.tokens)))),
        h('div', { class: 'row between mono muted', title: tokenExactTitle(g.tokens) }, h('span', null, '일반 ' + fmtNum(nonCache(g.tokens))), h('span', null, '캐시 ' + fmtNum(cacheTokens(g.tokens))))));
    });
    groups.forEach(function (g) {
      workBox.appendChild(h('div', { class: 'rail-card' },
        h('div', { class: 'row between gap-sm' },
          h('span', { class: 'label-md' }, famLabel(g.fam)),
          h('span', { class: 'mono muted truncate' }, infraRollup(g.items).map(infraText).join(', '))),
        h('p', null, workDigest(g.items, 3))));
    });

    var infraBox = clear($('#cal-infra'));
    var infra = infraRollup(blocks);
    if (!infra.length) infraBox.appendChild(h('p', { class: 'body-sm muted' }, '데이터 없음'));
    infra.forEach(function (m) {
      var selected = $('#cal-collector').value === m.id;
      infraBox.appendChild(h('button', { class: 'infra-line', type: 'button', style: { '--infra': collectorColor(m.color) }, 'aria-pressed': String(selected), onclick: function () {
        $('#cal-collector').value = selected ? '' : m.id;
        loadCalendar();
      } },
        h('span', null, h('span', { class: 'dot dot-sm', 'aria-hidden': 'true' }), h('span', { class: 'truncate' }, m.name), m.ip ? h('span', { class: 'badge-mono' }, m.ip) : null),
        h('span', null, fmtH(m.sec) + ' · ' + fmtNum(totalTokens(m.tokens)))));
    });

    var anomalies = blocks.filter(hasAnomaly).sort(function (a, b) { return b.start_ts - a.start_ts; });
    var count = $('#cal-anomaly-count');
    count.textContent = anomalies.length + '건';
    count.hidden = !anomalies.length;
    var box = clear($('#cal-anomalies'));
    if (!anomalies.length) box.appendChild(h('p', { class: 'body-sm muted' }, '이상 징후 없음'));
    anomalies.forEach(function (b) {
      box.appendChild(h('button', { class: 'rail-card', type: 'button', onclick: function () { openBlock(b.block_id); } },
        h('div', { class: 'row between gap-sm' }, h('span', { class: 'label-md accent-error' }, anomalyText(b)), h('span', { class: 'mono muted' }, fmtDateTime(b.start_ts))),
        h('p', null, [infraName(b), agentLabel(b.agent), b.title || b.project].filter(Boolean).join(' · '))));
    });
  }

  // ---------------------------------------------------------------- slide-overs
  function openOverlay(id) {
    var el = $('#' + id);
    if (el.hidden) state.returnFocus = document.activeElement;
    el.hidden = false;
  }
  function closeOverlay(id) {
    var el = $('#' + id);
    if (el.hidden) return;
    el.hidden = true;
    if (id === 'block-modal') state.openBlockId = '';
    var back = state.returnFocus;
    if (back && back.isConnected) back.focus();
  }
  function trapFocus(e) {
    var open = ['login-modal', 'export-modal', 'block-modal', 'drawer', 'mbti-modal'].map(function (id) { return $('#' + id); }).filter(function (el) { return !el.hidden; })[0];
    if (!open) return;
    var items = $all('button, input, select, textarea, [href], [tabindex="0"]', open).filter(function (el) { return !el.disabled && el.offsetParent !== null; });
    if (!items.length) return;
    var first = items[0], last = items[items.length - 1];
    if (!open.contains(document.activeElement)) { e.preventDefault(); first.focus(); }
    else if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  }

  function openBlock(id) {
    var b = state.blockIndex[id];
    if (!b) return;
    state.openBlockId = id;
    renderBlock(b);
    openOverlay('block-modal');
    $('#block-modal .ghost-btn').focus();
    if (!b._summaryOnly) return;
    // Summary records omit files/tools/rule summary: fetch the full day.
    cachedGet('/journal' + qs({ date: dayOf(b.start_ts) }), CACHE_TTL_DATA).then(function (r) {
      indexBlocks(asArray(r && r.blocks), false);
      if (state.openBlockId === id && !state.blockIndex[id]._summaryOnly) renderBlock(state.blockIndex[id]);
    }).catch(function () {});
  }

  function section(title) {
    var el = h('section', { class: 'stack-sm' }, h('h3', null, title));
    for (var i = 1; i < arguments.length; i++) append(el, arguments[i]);
    return el;
  }

  function renderBlock(b) {
    $('#block-title').textContent = b.title || b.project || '작업 블록';
    $('#block-title').title = b.project || b.title || '';
    $('#block-dot').className = 'dot dot-lg ' + agClass(b.agent);
    var body = clear($('#block-body'));
    var t = b.tokens || {};
    var tools = b.tools || {};
    var toolKeys = Object.keys(tools).sort(function (x, y) { return tools[y] - tools[x]; });
    var files = asArray(b.files_touched);
    var children = asArray(b.child_thread_ids).length;
    var llmLabel = { none: '없음', pending: '요약 대기', done: '완료', failed: '실패' }[b.llm_status] || b.llm_status || '없음';

    body.appendChild(h('div', { class: 'row wrap gap-sm' },
      agentBadge(b.agent),
      b.project ? h('span', { class: 'badge-mono', title: b.project }, b.project) : null,
      infraTag(infraName(b), b.collector_color, b.collector_ip),
      h('span', { class: 'badge-mono' }, '결과 ' + (OUTCOME_LABEL[b.outcome] || '미확인')),
      mono(fmtRange(b.start_ts, b.end_ts) + ' (' + fmtDur(clockSpanSec(b.start_ts, b.end_ts)) + ')')));
    body.appendChild(h('div', { class: 'row wrap gap-xs' }, ['completed', 'failed', 'incomplete'].map(function (s) {
      return h('button', { class: 'btn btn-sm', type: 'button', 'aria-pressed': String(b.outcome === s), onclick: function () { setOutcome(b, s); } }, OUTCOME_LABEL[s]);
    })));

    if (hasAnomaly(b)) {
      var anomalyBox = section('이상 징후', asArray(b.anomalies).map(function (a) {
        return h('div', { class: 'row wrap gap-sm' },
          h('span', { class: 'badge-anomaly' }, (a.label || a.code) + (a.state && a.state !== 'open' ? ' · ' + (TRIAGE_LABEL[a.state] || a.state) : '')),
          a.details ? h('span', { class: 'body-sm muted' }, a.details) : null,
          ['open', 'acknowledged', 'resolved', 'muted'].map(function (st) {
            return h('button', { class: 'btn btn-xs', type: 'button', onclick: function () { setTriage([b.block_id], a.code, st, function () { openBlock(b.block_id); }); } }, TRIAGE_LABEL[st]);
          }),
          h('button', { class: 'btn btn-xs', type: 'button', onclick: function (ev) { explainAnomaly(b, a, ev.currentTarget); } }, '원인 설명'));
      }));
      body.appendChild(anomalyBox);
    }

    body.appendChild(section('한 줄 요약', h('p', null, b.rule_summary || (b._summaryOnly ? '불러오는 중…' : '-'))));

    var resBtn = h('button', { class: 'btn', type: 'button' }, icon('refresh'), '재요약');
    resBtn.addEventListener('click', function () { resummarize(b, resBtn); });
    body.appendChild(h('section', { class: 'ai-card' },
      h('div', { class: 'row between gap-sm' },
        h('span', { class: 'row gap-xs label-md' }, icon('auto_awesome'), 'AI 작업 요약 · ' + llmLabel),
        resBtn),
      h('p', null, b.llm_summary || 'LLM 요약이 없습니다. 설정에서 LLM을 활성화하거나 [재요약]을 누르세요.'),
      b.llm_notes ? h('p', null, b.llm_notes) : null,
      h('footer', { class: 'mono' },
        h('span', null, '병합된 하위 에이전트: ' + children + '개'),
        h('span', null, b.git_branch ? 'branch: ' + b.git_branch : 'branch: -'))));

    body.appendChild(section('도구 사용 내역', toolKeys.length
      ? h('div', { class: 'row wrap gap-sm' }, toolKeys.map(function (k) { return h('span', { class: 'tool-chip' }, k + ' (' + tools[k] + ')'); }))
      : h('p', { class: 'body-sm muted' }, '기록 없음')));

    var fileN = fileCountOf(b);
    body.appendChild(section('수정한 파일 (' + fileN + ')', files.length
      ? h('ul', { class: 'file-list' }, files.map(function (f) { return h('li', null, f); }))
      : h('p', { class: 'body-sm muted' }, fileN ? '파일 ' + fileN + '개' : '기록 없음')));

    body.appendChild(section(tokensKnown(b) ? '토큰 세부 내역 · 합계 ' + fmtCount(totalTokens(t)) : '토큰 세부 내역 · 토큰 미집계', tokensKnown(b)
      ? h('div', { class: 'token-grid' }, ['input', 'output', 'cache_read', 'cache_write', 'reasoning'].map(function (k) {
        return h('div', { class: 'token-cell' }, h('div', { class: 'mono muted' }, k), h('div', null, fmtCount(t[k])));
      }))
      : h('p', { class: 'body-sm muted' }, '이 블록에는 토큰 텔레메트리가 없습니다.')));

    var meta = [
      b.project && '프로젝트 ' + b.project,
      asArray(b.models).length && '모델 ' + asArray(b.models).join(', '),
      asArray(b.gateways).length && '실행 경로 ' + asArray(b.gateways).map(gatewayLabel).join(', '),
      b.errors && '오류 ' + b.errors,
      '이벤트 ' + (b.event_count || 0),
      b.block_id + (b.root_thread_id ? ' · root ' + b.root_thread_id : '')
    ].filter(Boolean);
    body.appendChild(h('div', { class: 'stack-xs mono muted' }, meta.map(function (m) { return h('span', null, m); })));
  }

  function setBtnText(btn, text) {
    var kids = btn.childNodes;
    for (var i = kids.length - 1; i >= 0; i--) {
      if (kids[i].nodeType === 3) { kids[i].nodeValue = text; return; }
    }
    btn.appendChild(document.createTextNode(text));
  }
  function resummarize(b, btn) {
    btn.disabled = true;
    setBtnText(btn, ' 요약 중…');
    var gap = state.tab === 'calendar' ? $('#cal-gap').value : '';
    api('POST', '/blocks/' + encodeURIComponent(b.block_id) + '/resummarize' + qs({ idle_gap: gap })).then(function (res) {
      invalidateCache('/blocks');
      invalidateCache('/journal');
      invalidateCache('/views');
      var nb = (res && res.block) || b;
      if (nb === b && res) { b.llm_status = res.status || 'pending'; if (res.llm_summary) b.llm_summary = res.llm_summary; }
      state.blockIndex[nb.block_id] = nb;
      if (state.openBlockId === b.block_id) renderBlock(nb);
      toast(res && res.error ? res.error : '재요약을 요청했습니다', !!(res && res.error));
      if (state.tab === 'journal') loadJournal();
      else if (state.tab === 'calendar') loadCalendar();
      else if (state.tab === 'timeline') loadTimeline();
      else if (state.tab === 'projects') loadProjects();
    }).catch(function (e) {
      btn.disabled = false;
      setBtnText(btn, ' 재요약');
      toast('재요약 실패: ' + e.message, true);
    });
  }
  function setOutcome(b, outcome) {
    api('PUT', '/blocks/' + encodeURIComponent(b.block_id) + '/outcome', { outcome: outcome }).then(function (nb) {
      state.blockIndex[nb.block_id || b.block_id] = nb;
      invalidateCache('/blocks');
      invalidateCache('/journal');
      if (state.openBlockId === b.block_id) renderBlock(nb);
      toast('결과를 ' + (OUTCOME_LABEL[outcome] || outcome) + '(으)로 저장했습니다');
    }).catch(function (e) { toast('결과 저장 실패: ' + e.message, true); });
  }
  function setTriage(ids, code, triageState, done) {
    api('PUT', '/anomalies/triage', { block_ids: ids, code: code, state: triageState }).then(function () {
      invalidateCache();
      toast('이상 징후를 ' + (TRIAGE_LABEL[triageState] || triageState) + '으로 표시했습니다');
      if (done) done();
      if (state.tab === 'analytics') loadAnomalyGroups();
    }).catch(function (e) { toast('상태 변경 실패: ' + e.message, true); });
  }
  function explainAnomaly(b, a, btn) {
    if (btn) { btn.disabled = true; btn.textContent = '설명 중…'; }
    api('POST', '/llm/ask', {
      question: (a.label || a.code) + ' 이상 징후가 왜 발생했는지, 제공된 근거만으로 짧게 설명하세요.',
      block_id: b.block_id, anomaly_code: a.code, date: dayOf(b.start_ts)
    }).then(function (r) {
      if (btn) { btn.disabled = false; btn.textContent = '원인 설명'; }
      toast('원인 설명을 받았습니다');
      var box = btn && btn.parentNode;
      if (box) box.appendChild(h('p', { class: 'body-sm' }, (r && r.answer) || '설명이 비어 있습니다.'));
    }).catch(function (e) {
      if (btn) { btn.disabled = false; btn.textContent = '원인 설명'; }
      toast('원인 설명 실패: ' + e.message, true);
    });
  }

  // ---------------------------------------------------------------- journal
  function loadActivity(force) {
    var path = '/activity-days?months=6';
    function apply(r) { renderStrip(activityMap(r)); }
    var hit = cacheGet(path, CACHE_TTL_HISTORY);
    if (!hit) renderStrip({});
    return cachedGet(path, CACHE_TTL_HISTORY, { force: force === true, onRefresh: apply }).then(function (r) {
      apply(r);
      renderMiniCalendar();
    }).catch(function () {});
  }

  /** 26 Sunday-first weeks ending with the current one, 4-level green scale. */
  function renderStrip(days) {
    var today = todayISO();
    var start = shiftISO(today, -weekdayOf(today) - 25 * 7);
    var counts = Object.keys(days).filter(function (d) { return d >= start; }).map(function (d) { return days[d].events || 0; }).filter(Boolean).sort(function (a, b) { return a - b; });
    var low = counts[Math.floor(counts.length / 3)] || 0, high = counts[Math.floor(counts.length * 2 / 3)] || 0;
    var strip = clear($('#activity-strip'));
    var activeCount = 0;
    for (var w = 0; w < 26; w++) {
      var column = h('div', { class: 'week-column' });
      for (var d = 0; d < 7; d++) {
        (function (iso) {
          if (iso > today) { column.appendChild(h('span', { class: 'heat future', 'aria-hidden': 'true' })); return; }
          var events = (days[iso] && days[iso].events) || 0;
          if (events) activeCount++;
          var level = !events ? 0 : events <= low ? 1 : events <= high ? 2 : 3;
          var label = iso + (events ? ' · ' + events + '개 이벤트' : ' · 기록 없음');
          column.appendChild(h('button', {
            class: 'heat l' + level + (iso === today ? ' today' : '') + (iso === state.date ? ' selected' : ''),
            type: 'button', title: label, 'aria-label': label,
            onclick: function () { openDay(iso); }
          }));
        })(shiftISO(start, w * 7 + d));
      }
      strip.appendChild(column);
    }
    $('#activity-meta').textContent = start.slice(0, 7).replace('-', '.') + ' – ' + today.slice(0, 7).replace('-', '.') + ' · ' + activeCount + '일 활성';
    strip.scrollLeft = strip.scrollWidth;
  }

  function journalParams() {
    return { date: $('#j-date').value || state.date, collector: $('#j-collector').value, agent: $('#j-agent').value, q: $('#j-q').value.trim() };
  }

  function loadJournal(force) {
    if (!$('#j-date').value) $('#j-date').value = state.date;
    writePageURL(false);
    var path = '/journal' + qs(journalParams());
    var seq = ++state.journalSeq;
    function apply(r) { if (seq === state.journalSeq) renderJournal(r); }
    if (force === true || !cacheGet(path, CACHE_TTL_DATA)) {
      state.journal = null;
      clear($('#journal-timeline')).appendChild(h('p', { class: 'muted' }, '불러오는 중…'));
      clear($('#daily-summary'));
      clear($('#journal-infra'));
      $('#daily-summary-meta').textContent = '';
    }
    return cachedGet(path, CACHE_TTL_DATA, {
      force: force === true,
      onRefresh: function (fresh) { if (state.tab === 'journal') apply(fresh); }
    }).then(apply).catch(function (err) {
      if (seq === state.journalSeq && !isAuthError(err)) clear($('#journal-timeline')).appendChild(errorBox('일지를 불러오지 못했습니다: ' + err.message, function () { loadJournal(true); }));
    });
  }

  function periodOf(ts) {
    var hour = tzParts(ts).hour;
    return hour >= 6 && hour < 12 ? 'morning' : hour >= 12 && hour < 18 ? 'afternoon' : 'night';
  }

  function journalCard(b) {
    var files = asArray(b.files_touched);
    var shown = files.slice(0, 2);
    if (files.length > 2) shown.push('+' + (files.length - 2) + '개 파일');
    var t = b.tokens || {};
    var open = function () { openBlock(b.block_id); };
    return h('article', {
      class: 'card-action', tabindex: '0', role: 'button', onclick: open,
      onkeydown: function (e) { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); open(); } }
    },
      h('header', null,
        h('div', { class: 'row wrap gap-sm min0' },
          agentBadge(b.agent),
          b.project ? h('span', { class: 'badge-mono', title: b.project }, b.project) : null,
          b.outcome ? h('span', { class: 'badge-mono' }, OUTCOME_LABEL[b.outcome] || b.outcome) : null,
          infraTag(infraName(b), b.collector_color, b.collector_ip),
          h('h3', { title: b.title || b.project || '' }, b.title || b.project || '작업 블록'),
          asArray(b.anomalies).map(function (a) { return h('span', { class: 'badge-anomaly' }, a.label || a.code); })),
        mono(fmtRange(b.start_ts, b.end_ts) + ' · ' + fmtDur(clockSpanSec(b.start_ts, b.end_ts)))),
      h('p', null, summaryText(b) || '요약 없음'),
      h('footer', null,
        mono(shown.length ? shown.join(' · ') : (b.project || '수정한 파일 없음')),
        h('span', { class: 'badge-mono' }, tokenLabel(b) + (tokensKnown(b) && t.cache_read ? ' · 캐시 ' + Math.round(cacheRate(t)) + '%' : ''))));
  }

  function renderJournal(r) {
    state.journal = r || {};
    var blocks = asArray(state.journal.blocks).slice().sort(function (a, b) { return a.start_ts - b.start_ts; });
    var outcomeFilter = $('#j-outcome') && $('#j-outcome').value;
    if (outcomeFilter) blocks = blocks.filter(function (b) { return b.outcome === outcomeFilter; });
    indexBlocks(blocks, false);
    legendFromBlocks(blocks, '선택한 날짜');
    var groups = agentRollup(blocks);
    var infra = infraRollup(blocks);

    $('#daily-summary-meta').textContent = blocks.length
      ? groups.length + '개 에이전트 · ' + infra.length + '개 인프라 · ' + fmtDur(duration(blocks))
      : '';
    var summary = clear($('#daily-summary'));
    if (!groups.length) summary.appendChild(empty('작업 기록이 없습니다.'));
    groups.forEach(function (g) {
      summary.appendChild(h('div', { class: 'summary-card ag-' + g.fam },
        h('div', { class: 'row between gap-sm' },
          h('span', { class: 'row gap-xs label-md' }, h('span', { class: 'dot', 'aria-hidden': 'true' }), famLabel(g.fam)),
          h('span', { class: 'mono muted truncate' }, infraRollup(g.items).map(infraText).join(', '))),
        h('p', null, workDigest(g.items, 3))));
    });

    var timeline = clear($('#journal-timeline'));
    if (!blocks.length) {
      var filtered = journalParams().q || journalParams().collector || journalParams().agent || outcomeFilter;
      timeline.appendChild(filtered
        ? h('div', { class: 'empty' }, h('p', null, '이 날짜에 조건에 맞는 일지가 없습니다.'), h('button', { class: 'btn btn-sm', type: 'button', onclick: resetFilters }, '필터 초기화'))
        : emptyDay(dayLabel(state.date) + '에는 기록된 작업이 없습니다.', state.date, jumpJournal));
    }
    PERIODS.forEach(function (p) {
      var items = blocks.filter(function (b) { return periodOf(b.start_ts) === p.id; });
      if (!items.length) return;
      timeline.appendChild(h('section', { class: 'period', 'data-period': p.id },
        h('div', { class: 'period-head' }, icon(p.icon), h('h2', { class: 'title-md' }, p.label), mono(fmtDur(duration(items)))),
        items.map(journalCard)));
    });

    if (state.pendingBlock) {
      var want = state.pendingBlock;
      state.pendingBlock = '';
      if (state.blockIndex[want]) openBlock(want);
    }
    var strip = clear($('#journal-infra'));
    if (!infra.length) strip.appendChild(h('span', { class: 'body-sm muted' }, '데이터 없음'));
    infra.forEach(function (m) {
      var selected = $('#j-collector').value === m.id;
      strip.appendChild(h('button', { class: 'infra-card', type: 'button', style: { '--infra': collectorColor(m.color) }, 'aria-pressed': String(selected), title: infraText(m) + ' 필터', onclick: function () {
        $('#j-collector').value = selected ? '' : m.id;
        loadJournal();
      } },
        h('span', null, h('span', { class: 'dot dot-sm', 'aria-hidden': 'true' }), h('span', { class: 'truncate' }, infraText(m))),
        h('strong', null, fmtH(m.sec) + ' · ' + fmtNum(totalTokens(m.tokens)))));
    });
  }

  function journalMarkdown() {
    var r = state.journal || {};
    var blocks = asArray(r.blocks).slice().sort(function (a, b) { return a.start_ts - b.start_ts; });
    var out = ['# AgentLog 작업일지 — ' + ($('#j-date').value || state.date), '',
      '- 블록 ' + blocks.length + '개 · 총 토큰 ' + totalTokens(r.total_tokens).toLocaleString('en-US') + ' (비캐시 ' + nonCache(r.total_tokens).toLocaleString('en-US') + ')', ''];
    blocks.forEach(function (b) {
      var t = b.tokens || {};
      out.push('## ' + fmtRange(b.start_ts, b.end_ts) + ' · ' + b.agent + ' @ ' + infraName(b) + (b.collector_ip ? ' (' + b.collector_ip + ')' : '') + (b.title ? ' · ' + b.title : ''));
      if (b.project) out.push('- 프로젝트: ' + b.project);
      out.push('- 토큰: ' + totalTokens(t).toLocaleString('en-US') + ' (in ' + (t.input || 0) + ' / out ' + (t.output || 0) + ' / cache_r ' + (t.cache_read || 0) + ' / cache_w ' + (t.cache_write || 0) + ' / reasoning ' + (t.reasoning || 0) + ')');
      if (asArray(b.files_touched).length) out.push('- 변경 파일: ' + asArray(b.files_touched).map(function (f) { return '`' + f + '`'; }).join(', '));
      if (hasAnomaly(b)) out.push('- 특이사항: ' + anomalyText(b));
      out.push('');
      out.push(summaryText(b));
      out.push('');
    });
    return out.join('\n');
  }
  function journalExport() {
    saveBlob(new Blob([journalMarkdown()], { type: 'text/markdown;charset=utf-8' }), 'agentlog-' + ($('#j-date').value || state.date) + '.md');
  }

  // ---------------------------------------------------------------- batch CSV / Excel export
  function parseContentDispositionFilename(header) {
    if (!header) return '';
    var mStar = /filename\*\s*=\s*(?:UTF-8''|utf-8'')([^;\r\n]+)/i.exec(header);
    if (mStar && mStar[1]) {
      try { return decodeURIComponent(mStar[1].trim().replace(/^"|"$/g, '')); } catch (e) { return mStar[1].trim(); }
    }
    var m = /filename\s*=\s*"([^"]+)"|filename\s*=\s*([^;\r\n]+)/i.exec(header);
    return m ? (m[1] || m[2] || '').trim() : '';
  }

  function setBtnBusy(btn, busy, busyLabel) {
    if (!btn) return;
    var target = $('.exp-btn-title', btn) || btn;
    if (busy) {
      btn.dataset.origLabel = target.textContent;
      btn.disabled = true;
      target.textContent = busyLabel || '생성 중…';
    } else {
      btn.disabled = false;
      if (btn.dataset.origLabel !== undefined) {
        target.textContent = btn.dataset.origLabel;
        delete btn.dataset.origLabel;
      }
    }
  }

  function downloadExport(params, triggerBtn) {
    var modalBtns = $all('#export-modal .exp-submit');
    modalBtns.forEach(function (b) { b.disabled = true; });
    setBtnBusy(triggerBtn, true, '파일 생성 중…');
    return fetch(API + '/export' + qs(params), { method: 'GET', credentials: 'same-origin', headers: { 'Accept': '*/*' } }).then(function (res) {
      if (res.status === 401) {
        showLogin();
        throw new Error('로그인이 필요합니다');
      }
      if (!res.ok) {
        return res.text().then(function (txt) {
          var data = null;
          if (txt) { try { data = JSON.parse(txt); } catch (e) {} }
          throw new Error((data && (data.error || data.message)) || txt || ('HTTP ' + res.status));
        });
      }
      var ext = params.format === 'csv' ? 'csv' : 'xlsx';
      var fallback = params.date
        ? 'agentlog-' + params.date + '.' + ext
        : 'agentlog-' + (params.from === 'all' ? 'all' : (params.from || todayISO())) + '-' + (params.to || todayISO()) + '.' + ext;
      var filename = parseContentDispositionFilename(res.headers.get('Content-Disposition')) || fallback;
      return res.blob().then(function (blob) {
        saveBlob(blob, filename);
        toast('다운로드를 시작했습니다: ' + filename);
      });
    }).catch(function (err) {
      if (!isAuthError(err)) toast('추출 실패: ' + err.message, true);
    }).then(function () {
      setBtnBusy(triggerBtn, false);
      modalBtns.forEach(function (b) { b.disabled = false; });
    });
  }

  function journalQuickExport(fmt, triggerBtn) {
    var p = journalParams();
    var params = fmt === 'csv' ? Object.assign({ format: 'csv' }, p) : Object.assign({ format: 'xlsx' }, p);
    return downloadExport(params, triggerBtn);
  }

  function applyExportPreset(preset) {
    var today = todayISO();
    var from = today, to = today;
    if (preset === '7d') from = shiftISO(today, -6);
    else if (preset === 'this-month') from = monthStart(today);
    else if (preset === 'last-month') {
      from = shiftMonth(monthStart(today), -1);
      to = monthEnd(from);
    } else if (preset === '30d') from = shiftISO(today, -29);
    else if (preset === '90d') from = shiftISO(today, -89);
    state.exportAll = preset === 'all';
    $('#exp-from').value = state.exportAll ? '' : from;
    $('#exp-to').value = to;
    markPreset(preset);
    updateExportRangeInfo();
    if (state.exportAll) {
      // Show the real first day once known; the request still says from=all.
      ensureActiveDays().then(function (days) {
        var first = Object.keys(days || {}).sort()[0];
        if (state.exportAll && first) { $('#exp-from').value = first; updateExportRangeInfo(); }
      });
    }
  }
  function markPreset(preset) {
    $all('#exp-presets .exp-preset').forEach(function (b) { b.setAttribute('aria-pressed', String(b.dataset.preset === preset)); });
  }

  function updateExportRangeInfo() {
    var from = $('#exp-from').value;
    var to = $('#exp-to').value;
    var info = $('#exp-range-info');
    var err = $('#exp-error');
    err.hidden = true;
    function fail(msg) { err.textContent = msg; err.hidden = false; return false; }
    if (state.exportAll) {
      info.textContent = '선택 기간: 전체 (' + (from ? from + ' 기록 시작일부터 ' : '첫 기록부터 ') + (to || todayISO()) + '까지)';
      return true;
    }
    if (!from || !to) {
      info.textContent = '시작일과 종료일을 선택하세요.';
      return false;
    }
    var diff = isoDiffDays(from, to);
    if (isNaN(diff) || diff < 0) {
      info.textContent = '선택 기간: ' + from + ' ~ ' + to;
      return fail('종료일은 시작일과 같거나 이후여야 합니다.');
    }
    info.textContent = '선택 기간: ' + from + ' ~ ' + to + ' (' + (diff + 1) + '일)';
    return true;
  }

  function openExportModal(prefill) {
    prefill = prefill || {};
    state.exportIdleGap = prefill.idle_gap || '';
    $('#exp-project').value = prefill.project || '';
    $('#exp-q').value = prefill.q || '';
    $('#exp-agent').value = prefill.agent || '';
    if (prefill.from === 'all') prefill.preset = 'all';
    state.exportAll = false;
    if (prefill.preset) {
      applyExportPreset(prefill.preset);
    } else {
      var today = todayISO();
      $('#exp-from').value = prefill.from || today;
      $('#exp-to').value = prefill.to || prefill.from || today;
      markPreset('');
      updateExportRangeInfo();
    }
    closeSidebar();
    openOverlay('export-modal');
    ensureCollectors().then(function () { $('#exp-collector').value = prefill.collector || ''; });
    setTimeout(function () { $('#exp-from').focus(); }, 0);
  }

  /** Prefills the export modal from the current view's range and filters. */
  function exportCurrent(view) {
    view = view || state.tab;
    if (view === 'calendar') {
      var range = calRange();
      var on = enabledFamilies();
      openExportModal({
        from: range.from, to: range.to,
        collector: $('#cal-collector').value,
        agent: on.length === 1 ? on[0] : '',
        project: $('#cal-project').value.trim(),
        idle_gap: $('#cal-gap').value
      });
    } else if (view === 'journal') {
      var p = journalParams();
      openExportModal({ from: p.date, to: p.date, collector: p.collector, agent: p.agent, q: p.q });
    } else if (view === 'analytics') {
      var r = metricRange();
      openExportModal({ from: r.from, to: r.to, collector: $('#metric-collector').value, agent: $('#metric-agent').value });
    } else if (view === 'timeline') {
      var tr = tlRange();
      openExportModal({ from: tr.from, to: tr.to, collector: $('#tl-collector').value, agent: $('#tl-agent').value, q: $('#tl-q').value.trim() });
    } else if (view === 'projects') {
      var pr = projRange();
      var sel = selectedProject();
      openExportModal({
        from: pr.from, to: pr.to, collector: $('#proj-collector').value, agent: $('#proj-agent').value,
        project: state.projFilter || (sel && sel.project) || '', q: $('#proj-q').value.trim()
      });
    } else {
      openExportModal({ preset: '7d' });
    }
  }

  function submitExportModal(fmt, triggerBtn) {
    if (!updateExportRangeInfo()) {
      toast($('#exp-error').textContent || '추출 기간을 확인하세요', true);
      return;
    }
    var base = {
      from: state.exportAll ? 'all' : $('#exp-from').value,
      to: $('#exp-to').value,
      collector: $('#exp-collector').value,
      agent: $('#exp-agent').value,
      project: $('#exp-project').value.trim(),
      q: $('#exp-q').value.trim(),
      idle_gap: state.exportIdleGap || ''
    };
    var params = fmt === 'csv' ? Object.assign({ format: 'csv' }, base) : Object.assign({ format: 'xlsx' }, base);
    return downloadExport(params, triggerBtn);
  }

  // ---------------------------------------------------------------- multi-view shared
  /** Collector colour square, custom name and IP: which machine did the work. */
  function infraPill(ref) {
    var name = ref.collector_name || ref.collector_id || '-';
    return h('span', { class: 'infra-pill', style: { '--infra': collectorColor(ref.collector_color) }, title: ref.collector_ip ? name + ' · ' + ref.collector_ip : name },
      h('span', { class: 'square', 'aria-hidden': 'true' }),
      h('span', { class: 'truncate' }, name),
      ref.collector_ip ? h('span', { class: 'ip' }, ref.collector_ip) : null);
  }
  function infraTitle(ref) {
    var name = ref.collector_name || ref.collector_id || '-';
    return ref.collector_ip ? name + ' (' + ref.collector_ip + ')' : name;
  }
  function agentDots(agents) {
    var fams = uniq(asArray(agents).map(famOf));
    return h('span', { class: 'dot-set', role: 'img', 'aria-label': fams.map(famLabel).join(', '), title: fams.map(famLabel).join(', ') },
      fams.map(function (f) { return h('span', { class: 'dot dot-sm ag-' + f }); }));
  }
  function projectName(name) { return name || '(미지정)'; }
  /** Deterministic colour so one project looks the same in every row and reload. */
  function projectColor(name) {
    var s = String(name || ''), n = 0;
    for (var i = 0; i < s.length; i++) n = (n * 31 + s.charCodeAt(i)) >>> 0;
    return INFRA_PALETTE[n % INFRA_PALETTE.length];
  }
  function uniqueBlocks(lanes) {
    var seen = {}, out = [];
    asArray(lanes).forEach(function (lane) {
      asArray(lane.blocks).forEach(function (b) {
        if (seen[b.block_id]) return;
        seen[b.block_id] = true;
        out.push(b);
      });
    });
    return out;
  }
  /** Keeps the slide-over working for every block a view returned. */
  function indexViewBlocks(list) {
    var full = [], lean = [];
    list.forEach(function (b) { (b.rule_summary || b.tools || b.files_touched ? full : lean).push(b); });
    indexBlocks(full, false);
    indexBlocks(lean, true);
  }
  /** Fetches a view response; never leaves another period's data under a new heading. */
  function loadView(opts) {
    var seq = ++state[opts.seqKey];
    function stale() { return seq !== state[opts.seqKey]; }
    function apply(r) {
      if (stale()) return;
      state[opts.dataKey] = r || {};
      state[opts.dataKey + 'Key'] = opts.rangeKey;
      opts.render();
    }
    if (state[opts.dataKey + 'Key'] !== opts.rangeKey) {
      state[opts.dataKey] = null;
      opts.render();
    }
    if (opts.force !== true && !cacheGet(opts.path, CACHE_TTL_DATA)) opts.root.style.setProperty('opacity', '.5');
    return cachedGet(opts.path, CACHE_TTL_DATA, {
      force: opts.force === true,
      onRefresh: function (fresh) { if (state.tab === opts.tab) apply(fresh); }
    }).then(apply).catch(function (e) {
      if (stale()) return;
      state[opts.dataKey] = null;
      state[opts.dataKey + 'Key'] = '';
      opts.fail(e);
      if (!isAuthError(e)) toast('조회 실패: ' + e.message, true);
    }).then(function () { if (!stale()) opts.root.style.removeProperty('opacity'); });
  }

  // ---------------------------------------------------------------- timeline (Gantt)
  var GANTT_MIN_TRACK = { day: 960, week: 1050, month: 1120, all: 1400 };
  var GANTT_LANE_PX = 36; // 32px bar + 4px gap
  var GANTT_MIN_BAR_PX = 10;

  function tlRange() {
    if (state.tlRange === 'all') {
      var d = state.tlData;
      return { from: d && d.from_ts ? dayOf(d.from_ts) : 'all', to: todayISO() };
    }
    if (state.tlRange === 'month') return { from: monthStart(state.date), to: monthEnd(state.date) };
    if (state.tlRange === 'week') { var from = weekStart(state.date); return { from: from, to: shiftISO(from, 6) }; }
    return { from: state.date, to: state.date };
  }

  function loadTimeline(force) {
    writePageURL(false);
    var range = tlRange();
    var params = {
      collector: $('#tl-collector').value,
      agent: $('#tl-agent').value,
      q: $('#tl-q').value.trim(),
      merge_projects: String(!$('#tl-split').checked)
    };
    if (state.tlRange === 'day') params.date = range.from;
    else if (state.tlRange === 'all') params.days = 'all';
    else { params.from = range.from; params.to = range.to; }
    return loadView({
      tab: 'timeline', seqKey: 'tlSeq', dataKey: 'tlData', rangeKey: state.tlRange + ':' + (state.tlRange === 'all' ? '' : range.from),
      path: '/views/timeline' + qs(params), root: $('#timeline-gantt'), force: force, render: renderTimeline,
      fail: function (e) {
        clear($('#tl-kpis'));
        clear($('#timeline-gantt')).appendChild(errorBox('타임라인을 불러오지 못했습니다: ' + e.message, function () { loadTimeline(true); }));
      }
    });
  }

  function syncTimelineControls() {
    var infra = state.tlMode === 'infra';
    $all('#tl-mode button').forEach(function (b) { b.setAttribute('aria-pressed', String(b.dataset.tlMode === state.tlMode)); });
    $all('#tl-color button').forEach(function (b) { b.setAttribute('aria-pressed', String(b.dataset.color === state.tlColor)); });
    $('#tl-color').hidden = !infra;
    $('#tl-active-wrap').hidden = !infra;
    $('#tl-split-wrap').hidden = infra;
  }

  function renderTimeline() {
    syncTimelineControls();
    var data = state.tlData;
    var box = $('#timeline-gantt');
    var keepLeft = box.scrollLeft;
    clear(box);
    var legend = clear($('#tl-legend'));
    legend.hidden = true;
    if (!data) {
      clear($('#tl-kpis'));
      box.appendChild(h('p', { class: 'gantt-loading muted' }, '불러오는 중…'));
      return;
    }
    var infraLanes = asArray(data.infra_lanes), projectLanes = asArray(data.project_lanes);
    var blocks = uniqueBlocks(infraLanes.concat(projectLanes));
    indexViewBlocks(blocks);
    if (state.tab === 'timeline') legendFromBlocks(blocks, '타임라인 기간');
    renderTimelineKpis(data, infraLanes);

    var infra = state.tlMode === 'infra';
    var lanes = infra ? infraLanes : projectLanes;
    if (infra && $('#tl-active-only').checked) lanes = lanes.filter(function (l) { return l.block_count > 0; });
    if (state.tab === 'timeline') renderHeader();
    if (!lanes.length) {
      box.appendChild(infra ? empty('표시할 기기가 없습니다.') : state.tlRange === 'day'
        ? emptyDay(dayLabel(state.date) + '에는 프로젝트 기록이 없습니다.', state.date, jumpTimeline)
        : empty('이 기간의 프로젝트 기록이 없습니다.'));
      return;
    }
    if (!blocks.length && state.tlRange === 'day') box.appendChild(emptyDay(dayLabel(state.date) + '에는 기록된 작업이 없습니다.', state.date, jumpTimeline));
    if (infra && state.tlColor === 'project') {
      legend.hidden = false;
      uniq(blocks.map(function (b) { return projectName(b.project); })).sort().forEach(function (name) {
        legend.appendChild(h('span', { class: 'infra-pill', style: { '--infra': projectColor(name) } },
          h('span', { class: 'square', 'aria-hidden': 'true' }), h('span', { class: 'truncate' }, name)));
      });
    }

    var from = data.from_ts, span = Math.max(1, data.to_ts - data.from_ts);
    var minTrack = GANTT_MIN_TRACK[state.tlRange];
    var headPx = window.innerWidth < 768 ? 160 : 240;
    var trackPx = Math.max(minTrack, box.clientWidth - headPx);
    var geo = { from: from, to: from + span, span: span, minSec: span * GANTT_MIN_BAR_PX / trackPx };
    var axis = ganttAxis(geo);
    var canvas = h('div', { class: 'gantt-canvas', style: { '--track-min': minTrack + 'px' } },
      h('div', { class: 'gantt-ruler' },
        h('div', { class: 'gantt-corner' }, infra ? '인프라 노드' : '프로젝트'),
        h('div', { class: 'gantt-scale' }, axis.labels)),
      h('div', { class: 'gantt-body' },
        h('div', { class: 'gantt-grid', 'aria-hidden': 'true' }, axis.grid),
        lanes.map(function (lane) { return infra ? infraRow(lane, geo) : projectRow(lane, geo); })));
    box.appendChild(canvas);
    box.scrollLeft = keepLeft;
  }

  function renderTimelineKpis(data, infraLanes) {
    var box = clear($('#tl-kpis'));
    var t = data.total_tokens || {};
    var active = infraLanes.filter(function (l) { return l.block_count > 0; }).length;
    var peak = Math.max.apply(null, [0].concat(infraLanes.map(function (l) { return l.parallel_peak || 0; })));
    box.appendChild(kpiCard('총 활성 시간', 'schedule', '', [kpiValue(fmtDur(data.total_active_sec))]));
    box.appendChild(kpiCard('작업 블록', 'view_timeline', '', [kpiValue(fmtCount(data.total_blocks) + '개'), mono('유휴 간격 ' + (data.idle_gap_minutes || 15) + '분')]));
    box.appendChild(kpiCard('활성 인프라', 'dns', '', [kpiValue(active + ' / ' + infraLanes.length + ' 노드'), mono('최대 병렬 ' + peak + 'x', 'accent-hermes')]));
    box.appendChild(kpiCard('총 토큰', 'token', '', [kpiValue(tokenSumLabel(t)), mono(totalTokens(t) ? tokenPartsLabel(t) : '텔레메트리 없음', 'muted', totalTokens(t) ? tokenExactTitle(t) : '')]));
  }

  /** Time ruler labels plus the shared gridline layer for the current window. */
  function ganttAxis(geo) {
    var labels = [], grid = [];
    var today = todayISO();
    function at(f) { return (f * 100) + '%'; }
    function line(f, cls) { grid.push(h('span', { class: 'gantt-line ' + (cls || ''), style: { left: at(f) } })); }
    if (state.tlRange === 'day') {
      for (var hr = 0; hr <= 24; hr += 2) {
        labels.push(h('span', { class: 'gantt-tick' + (hr === 0 ? ' first' : hr === 24 ? ' last' : ''), style: { left: at(hr / 24) } }, pad2(hr) + ':00'));
        line(hr / 24);
      }
    } else if (state.tlRange === 'all') {
      var first = dayOf(geo.from), lastDay = dayOf(geo.to - 1);
      var totalDays = isoDiffDays(first, lastDay) + 1;
      var stepMonths = totalDays > 900 ? 6 : totalDays > 400 ? 3 : 1;
      var lastOff = -1;
      for (var m = monthStart(first); m <= lastDay; m = shiftMonth(m, stepMonths)) {
        var off = Math.max(0, isoDiffDays(first, m)) / totalDays;
        if (lastOff >= 0 && off - lastOff < 0.06) { labels.pop(); }
        lastOff = off;
        labels.push(h('button', {
          class: 'gantt-day', type: 'button', title: monthLabel(m) + ' 월간 보기',
          style: { left: at(off) }, onclick: openGanttMonth(m < first ? first : m)
        }, labels.length && m.slice(5, 7) !== '01' ? Number(m.slice(5, 7)) + '월' : m.slice(0, 4) + '.' + m.slice(5, 7)));
        line(off);
      }
    } else {
      var range = tlRange();
      var days = isoDiffDays(range.from, range.to) + 1;
      var week = state.tlRange === 'week';
      for (var i = 0; i < days; i++) {
        var iso = shiftISO(range.from, i), wd = weekdayOf(iso);
        var mark = (iso === today ? ' today' : '') + (wd === 0 || wd === 6 ? ' weekend' : '');
        labels.push(h('button', {
          class: 'gantt-day' + mark, type: 'button', title: dayLabel(iso) + ' 일간 보기',
          style: { left: at(i / days), width: at(1 / days) }, onclick: openGanttDay(iso)
        }, week ? WEEKDAYS[wd] + ' ' + mmdd(iso) : String(Number(iso.slice(8)))));
        if (iso === today || (!week && (wd === 0 || wd === 6))) {
          grid.push(h('span', { class: 'gantt-shade' + (iso === today ? ' today' : ''), style: { left: at(i / days), width: at(1 / days) } }));
        }
        line(i / days);
        if (week) line((i + 0.5) / days, 'mid');
      }
    }
    var now = Date.now() / 1000;
    if (now >= geo.from && now < geo.to) {
      grid.push(h('span', { class: 'gantt-now', title: '현재 시각 ' + fmtTime(now), style: { left: at((now - geo.from) / geo.span) } }));
    }
    return { labels: labels, grid: grid };
  }
  function openGanttMonth(iso) {
    return function () { selectDate(iso); state.tlRange = 'month'; navStep(); loadTab('timeline'); };
  }
  function openGanttDay(iso) {
    return function () { selectDate(iso); state.tlRange = 'day'; navStep(); loadTab('timeline'); };
  }

  /** Greedy sub-track assignment so parallel blocks never overlap. */
  function packLanes(blocks, geo) {
    var ends = [];
    var items = asArray(blocks).filter(function (b) {
      return b.start_ts < geo.to && Math.max(b.end_ts, b.start_ts + 1) > geo.from;
    }).sort(function (a, b) { return a.start_ts - b.start_ts || b.end_ts - a.end_ts; }).map(function (b) {
      var start = Math.max(b.start_ts, geo.from), end = Math.min(Math.max(b.end_ts, start), geo.to);
      var visStart = Math.min(start, geo.to - geo.minSec);
      var lane = 0;
      while (lane < ends.length && ends[lane] > visStart) lane++;
      ends[lane] = Math.max(end, visStart + geo.minSec);
      return { block: b, start: start, end: end, lane: lane };
    });
    return { items: items, lanes: ends.length };
  }

  function ganttBar(item, geo, project) {
    var b = item.block;
    var title = b.title || '';
    var label = (project ? agentLabel(b.agent) : projectName(b.project)) + (title ? ' · ' + title : project ? '' : ' · ' + agentLabel(b.agent));
    var tip = [
      infraTitle(b), agentLabel(b.agent), projectName(b.project), title || '(제목 없음)',
      fmtRange(b.start_ts, b.end_ts) + ' (' + fmtDur(clockSpanSec(b.start_ts, b.end_ts)) + ')',
      tokenLabel(b),
      hasAnomaly(b) ? '이상 징후: ' + anomalyText(b) : ''
    ].filter(Boolean).join('\n');
    var byProject = !project && state.tlColor === 'project';
    var style = {
      left: 'min(' + ((item.start - geo.from) / geo.span * 100) + '%, calc(100% - ' + GANTT_MIN_BAR_PX + 'px))',
      width: ((item.end - item.start) / geo.span * 100) + '%',
      top: (8 + item.lane * GANTT_LANE_PX) + 'px'
    };
    if (byProject) style['--proj'] = projectColor(projectName(b.project));
    return h('button', {
      class: 'gantt-bar ' + (byProject ? 'by-project' : agClass(b.agent)), type: 'button', title: tip, 'aria-label': tip,
      style: style, onclick: function () { openBlock(b.block_id); }
    },
      project ? h('span', { class: 'infra-dot', style: { '--infra': collectorColor(b.collector_color) }, 'aria-hidden': 'true' }) : null,
      h('span', { class: 'truncate' }, label),
      hasAnomaly(b) ? h('span', { class: 'dot dot-sm dot-error', 'aria-hidden': 'true' }) : null);
  }

  function ganttTrack(blocks, geo, project, extra) {
    var packed = packLanes(blocks, geo);
    var height = Math.max(56, 12 + packed.lanes * GANTT_LANE_PX);
    return h('div', { class: 'gantt-track', style: { height: height + 'px' } },
      extra || null,
      packed.items.length
        ? packed.items.map(function (item) { return ganttBar(item, geo, project); })
        : h('span', { class: 'gantt-idle' }, '기록 없음'));
  }

  function infraRow(lane, geo) {
    var s = STATUS[lane.status] || STATUS.offline;
    var name = lane.collector_name || lane.hostname || lane.collector_id;
    var platform = [osLabel(lane.os), lane.arch].filter(Boolean).join('/');
    return h('div', { class: 'gantt-row' + (lane.block_count ? '' : ' idle'), style: { '--infra': collectorColor(lane.collector_color) } },
      h('div', { class: 'gantt-head infra' },
        h('div', { class: 'row gap-sm min0' },
          h('span', { class: 'infra-dot', 'aria-hidden': 'true' }),
          h('strong', { class: 'truncate', title: name }, name),
          h('span', { class: 'dot dot-sm', role: 'img', title: s.label, 'aria-label': s.label, style: { background: s.color } })),
        h('div', { class: 'row wrap gap-xs' },
          lane.collector_ip ? h('span', { class: 'badge-mono' }, lane.collector_ip) : null,
          platform ? h('span', { class: 'mono muted' }, platform) : null),
        h('div', { class: 'row wrap gap-xs' },
          h('span', { class: 'mono muted' }, [fmtDur(lane.total_active_sec), (lane.block_count || 0) + '블록', '최대 ' + (lane.parallel_peak || 0) + 'x', tokenSumLabel(lane.total_tokens)].join(' · ')),
          agentDots(lane.agents))),
      ganttTrack(lane.blocks, geo, false));
  }

  function projectRow(lane, geo) {
    var name = projectName(lane.project);
    var connector = null;
    var first = Math.max(lane.first_ts || 0, geo.from), last = Math.min(lane.last_ts || 0, geo.to);
    if (last > first) {
      connector = h('span', { class: 'gantt-link', 'aria-hidden': 'true', style: { left: ((first - geo.from) / geo.span * 100) + '%', width: ((last - first) / geo.span * 100) + '%' } });
    }
    return h('div', { class: 'gantt-row' },
      h('div', { class: 'gantt-head' },
        h('button', { class: 'gantt-project title-md', type: 'button', title: name + ' · 프로젝트 · 폴더에서 보기', onclick: function () { jumpToProject(lane); } }, name),
        h('div', { class: 'row wrap gap-xs min0' }, asArray(lane.collectors).map(infraPill)),
        h('span', { class: 'mono muted' }, [fmtDur(lane.total_active_sec), (lane.block_count || 0) + '블록', tokenSumLabel(lane.total_tokens)].join(' · '))),
      ganttTrack(lane.blocks, geo, true, connector));
  }

  function jumpToProject(lane) {
    state.projFilter = lane.project || '';
    state.projSel = lane.key;
    state.folderSel = '';
    state.projMerge = !$('#tl-split').checked;
    // Show a period that contains the timeline date.
    var back = isoDiffDays(state.date, todayISO());
    state.projOffset = back > 0 && !isAll(state.projDays) ? -Math.floor(back / state.projDays) : 0;
    if (state.tlRange === 'all') state.projDays = 'all';
    $('#proj-collector').value = $('#tl-collector').value;
    $('#proj-agent').value = $('#tl-agent').value;
    $('#proj-q').value = '';
    setTab('projects', true);
  }

  // ---------------------------------------------------------------- project & folder explorer
  function projRange() {
    if (isAll(state.projDays)) {
      var d = state.projData;
      return { from: d && d.from_ts ? dayOf(d.from_ts) : 'all', to: todayISO() };
    }
    var to = shiftISO(todayISO(), state.projOffset * state.projDays);
    return { from: shiftISO(to, -(state.projDays - 1)), to: to };
  }

  function loadProjects(force) {
    writePageURL(false);
    var range = projRange();
    var params = {
      collector: $('#proj-collector').value,
      agent: $('#proj-agent').value,
      q: $('#proj-q').value.trim(),
      project: state.projFilter,
      merge_projects: String(state.projMerge)
    };
    if (isAll(state.projDays)) params.days = 'all';
    else if (state.projOffset) { params.from = range.from; params.to = range.to; }
    else if (state.projDays === 1) params.date = range.to;
    else params.days = state.projDays;
    return loadView({
      tab: 'projects', seqKey: 'projSeq', dataKey: 'projData', rangeKey: (isAll(state.projDays) ? 'all' : range.from + ':' + range.to) + ':' + state.projMerge,
      path: '/views/projects' + qs(params), root: $('#proj-page'), force: force, render: renderProjectsExplorer,
      fail: function (e) {
        clear($('#proj-kpis'));
        clear($('#folder-tree'));
        clear($('#project-blocks'));
        clear($('#project-list')).appendChild(errorBox('프로젝트를 불러오지 못했습니다: ' + e.message, function () { loadProjects(true); }));
      }
    });
  }

  function setProjSpan(span) {
    state.projDays = span === 'all' ? 'all' : Number(span);
    state.projOffset = 0;
    navStep();
    loadTab('projects');
  }
  function projectList() { return asArray(state.projData && state.projData.projects); }
  function selectedProject() {
    return projectList().filter(function (p) { return p.key === state.projSel; })[0] || null;
  }

  /** Mirrors the server's path normalization: forward slashes and home folded to "~". */
  function normPath(p) {
    p = String(p || '').trim().replace(/\\/g, '/').replace(/\/{2,}/g, '/').replace(/^\.\//, '');
    if (p.length > 1) p = p.replace(/\/+$/, '');
    return p.replace(/^(\/root(?=\/|$)|\/(home|Users)\/[^\/]+|[A-Za-z]:\/Users\/[^\/]+)/i, '~');
  }
  function folderOf(file) {
    var p = normPath(file);
    if (/[\/\\]\s*$/.test(String(file))) return p;
    var i = p.lastIndexOf('/');
    return i > 0 ? p.slice(0, i) : '';
  }
  function fileInFolder(file, folder) {
    var dir = folderOf(file), d = normPath(folder);
    return !!dir && (dir === d || dir.indexOf(d + '/') === 0);
  }
  function blockInFolder(b, folder) {
    return asArray(b.files_touched).some(function (f) { return fileInFolder(f, folder); });
  }
  function shortPath(p) {
    var parts = normPath(p).split('/');
    return parts.slice(-2).join('/') + '/';
  }

  function countFolders(nodes) {
    return asArray(nodes).reduce(function (n, x) { return n + 1 + countFolders(x.children); }, 0);
  }
  function refsOfBlocks(blocks) {
    return groupBy(blocks, function (b) { return b.collector_id || b.collector_name; }).map(function (g) {
      var b = g.items[0];
      return { collector_id: b.collector_id, collector_name: b.collector_name, collector_color: b.collector_color, collector_ip: b.collector_ip };
    });
  }
  /** Narrows the server tree to one project's blocks and recomputes the figures. */
  function scopeTree(nodes, blocks) {
    return asArray(nodes).map(function (node) {
      var hits = blocks.filter(function (b) { return blockInFolder(b, node.path); });
      if (!hits.length) return null;
      var files = [];
      hits.forEach(function (b) {
        asArray(b.files_touched).forEach(function (f) { if (fileInFolder(f, node.path)) files.push(f); });
      });
      return {
        path: node.path, name: node.name, depth: node.depth, blocks: hits.length, files: uniq(files).length,
        active_sec: duration(hits), tokens: totalTokens(tokensOf(hits)), collectors: refsOfBlocks(hits),
        agents: uniq(hits.map(function (b) { return b.agent; })), children: scopeTree(node.children, hits)
      };
    }).filter(Boolean);
  }
  /** Folder nodes for the right column: the whole tree, or the selected project's share of it. */
  function visibleTree() {
    var all = asArray(state.projData && state.projData.folder_tree);
    var p = selectedProject();
    if (!p) return all;
    // 긴 기간에서는 서버가 블록을 최근 것만 보내므로, 그때는 서버가 전체로 집계한 상위 폴더를 쓴다.
    var complete = asArray(p.blocks).length >= (p.block_count || 0);
    var scoped = complete ? scopeTree(all, asArray(p.blocks)) : [];
    if (scoped.length) return scoped;
    return asArray(p.top_folders).map(function (f) {
      return Object.assign({ name: f.path, depth: 0, children: [] }, f);
    });
  }

  function renderProjectsExplorer() {
    $all('#proj-period button').forEach(function (b) { b.setAttribute('aria-pressed', String(String(b.dataset.span) === String(state.projDays))); });
    renderHeader();
    $all('#proj-merge button').forEach(function (b) { b.setAttribute('aria-pressed', String((b.dataset.merge === 'true') === state.projMerge)); });
    var chip = $('#proj-filter-chip');
    chip.hidden = !state.projFilter;
    chip.textContent = '프로젝트: ' + state.projFilter + ' · 필터 해제';

    var data = state.projData;
    if (!data) {
      clear($('#proj-kpis'));
      clear($('#folder-tree'));
      clear($('#project-blocks'));
      $('#folder-clear').hidden = true;
      $('#folder-tree-meta').textContent = '';
      clear($('#project-list')).appendChild(h('p', { class: 'muted' }, '불러오는 중…'));
      return;
    }
    var projects = projectList();
    if (state.projSel && !selectedProject()) {
      var match = projects.filter(function (p) { return state.projFilter && p.project === state.projFilter; })[0];
      state.projSel = match ? match.key : '';
    }
    var blocks = uniqueBlocks(projects);
    indexViewBlocks(blocks);
    if (state.tab === 'projects') legendFromBlocks(blocks, '프로젝트 기간');

    var infraIds = [];
    projects.forEach(function (p) { asArray(p.collectors).forEach(function (c) { infraIds.push(c.collector_id); }); });
    var kpis = clear($('#proj-kpis'));
    kpis.appendChild(kpiCard('활성 프로젝트 수', 'account_tree', '', [kpiValue(fmtCount(uniq(projects.map(function (p) { return projectName(p.project); })).length) + '개'), mono(fmtCount(data.total_blocks) + '블록')]));
    kpis.appendChild(kpiCard('총 활성 시간', 'schedule', '', [kpiValue(fmtDur(data.total_active_sec)), mono(totalTokens(data.total_tokens) ? fmtNum(totalTokens(data.total_tokens)) + ' tokens' : '토큰 미집계')]));
    kpis.appendChild(kpiCard('참여 인프라 수', 'dns', '', [kpiValue(uniq(infraIds).length + ' 노드')]));
    kpis.appendChild(kpiCard('탐지된 폴더 수', 'folder', '', [kpiValue(fmtCount(countFolders(data.folder_tree)) + '개')]));

    renderProjectDetail();
  }

  /** Re-renders the cards, tree and chain, keeping keyboard focus where it was. */
  function renderProjectDetail() {
    var focus = document.activeElement && document.activeElement.getAttribute('data-focus');
    renderProjectCards();
    renderFolderTree();
    renderProjectBlocks();
    if (focus) {
      var el = $all('#view-projects [data-focus]').filter(function (x) { return x.getAttribute('data-focus') === focus; })[0];
      if (el) el.focus({ preventScroll: true });
    }
  }
  function selectProject(key) {
    state.projSel = state.projSel === key ? '' : key;
    state.folderSel = '';
    state.chainPage = 0;
    renderProjectDetail();
  }
  function selectFolder(path) {
    state.folderSel = state.folderSel === path ? '' : path;
    renderProjectDetail();
  }

  function renderProjectCards() {
    var box = clear($('#project-list'));
    var projects = projectList();
    if (!projects.length) {
      box.appendChild(h('div', { class: 'empty' }, h('p', null, '이 기간에 조건에 맞는 프로젝트가 없습니다.'),
        isAll(state.projDays) ? null : h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { setProjSpan('all'); } }, '전체 기간으로 보기')));
    }
    projects.forEach(function (p) { box.appendChild(projectCard(p)); });
  }

  function projectCard(p) {
    var name = projectName(p.project);
    var selected = p.key === state.projSel;
    var secByFam = {};
    Object.keys(p.agent_sec || {}).forEach(function (a) { var f = famOf(a); secByFam[f] = (secByFam[f] || 0) + p.agent_sec[a]; });
    asArray(p.agents).forEach(function (a) { var f = famOf(a); if (secByFam[f] === undefined) secByFam[f] = 0; });
    var fams = Object.keys(secByFam).sort(function (a, b) { return secByFam[b] - secByFam[a]; });
    var total = sum(fams, function (f) { return secByFam[f]; });
    function share(f) { return total ? secByFam[f] / total * 100 : 100 / fams.length; }
    var chain = asArray(p.blocks).slice().sort(function (a, b) { return a.start_ts - b.start_ts; }).slice(-60);
    var folders = asArray(p.top_folders).slice(0, 4);
    return h('article', { class: 'proj-card' + (selected ? ' selected' : ''), onclick: function () { selectProject(p.key); } },
      h('header', { class: 'row between wrap gap-sm' },
        h('button', { class: 'row gap-sm min0 proj-title', type: 'button', 'aria-pressed': String(selected), 'data-focus': 'project:' + p.key, onclick: function (e) { e.stopPropagation(); selectProject(p.key); } },
          icon('folder'), h('span', { class: 'title-md', title: name }, name)),
        mono([fmtDur(p.total_active_sec), (p.block_count || 0) + '블록', totalTokens(p.total_tokens) ? fmtNum(totalTokens(p.total_tokens)) : '토큰 미집계'].join(' · '))),
      h('div', { class: 'row wrap gap-xs' }, asArray(p.collectors).map(infraPill)),
      h('div', { class: 'mix-bar thin', role: 'img', 'aria-label': fams.map(function (f) { return famLabel(f) + ' ' + Math.round(share(f)) + '%'; }).join(', ') },
        fams.map(function (f) { return h('span', { class: 'ag-' + f, style: { width: share(f) + '%' } }); })),
      h('div', { class: 'row wrap gap-xs' }, fams.map(function (f) {
        return h('span', { class: 'agent-badge ag-' + f }, h('span', { class: 'dot', 'aria-hidden': 'true' }), famLabel(f) + ' ' + fmtDur(secByFam[f]));
      })),
      chain.length ? h('div', { class: 'stack-xs' },
        h('div', { class: 'relay', role: 'img', 'aria-label': name + ' 작업 연속 흐름 ' + chain.length + '단계' }, chain.map(function (b) {
          return h('span', { class: agClass(b.agent), title: fmtDateTime(b.start_ts) + ' · ' + agentLabel(b.agent) + ' · ' + infraTitle(b), style: { 'flex-grow': String(Math.max(1, Math.round((b.duration_sec || 0) / 600))) } });
        })),
        h('div', { class: 'row between mono muted' }, h('span', null, fmtDateTime(p.first_ts)), h('span', null, fmtDateTime(p.last_ts)))) : null,
      folders.length ? h('div', { class: 'row wrap gap-xs' }, folders.map(function (f) {
        return h('button', {
          class: 'folder-chip', type: 'button', title: f.path, 'aria-pressed': String(selected && state.folderSel === f.path),
          'data-focus': 'chip:' + p.key + ':' + f.path,
          onclick: function (e) {
            e.stopPropagation();
            state.projSel = p.key;
            state.folderSel = f.path;
            renderProjectDetail();
          }
        }, shortPath(f.path) + ' · ' + (f.blocks || 0) + '블록');
      })) : null);
  }

  function renderFolderTree() {
    var box = clear($('#folder-tree'));
    var nodes = visibleTree();
    var p = selectedProject();
    $('#folder-tree-meta').textContent = (p ? projectName(p.project) + ' · ' : '전체 프로젝트 · ') + countFolders(nodes) + '개 폴더';
    if (!nodes.length) { box.appendChild(h('p', { class: 'body-sm muted' }, '탐지된 폴더가 없습니다.')); return; }
    var max = Math.max.apply(null, [1].concat(nodes.map(function (n) { return n.active_sec || 0; })));
    function walk(node, level) {
      var kids = asArray(node.children);
      var open = state.folderOpen[node.path] !== undefined ? state.folderOpen[node.path]
        : level === 0 || (!!state.folderSel && state.folderSel.indexOf(node.path + '/') === 0);
      var selected = state.folderSel === node.path;
      var refs = asArray(node.collectors);
      box.appendChild(h('div', { class: 'tree-row' + (selected ? ' selected' : ''), style: { '--depth': String(level) } },
        kids.length ? h('button', {
          class: 'tree-toggle', type: 'button', 'aria-expanded': String(open), 'aria-label': node.name + (open ? ' 접기' : ' 펼치기'),
          'data-focus': 'toggle:' + node.path,
          onclick: function () { state.folderOpen[node.path] = !open; renderProjectDetail(); }
        }, icon(open ? 'expand_more' : 'chevron_right')) : h('span', { class: 'tree-toggle' }),
        h('button', { class: 'tree-main', type: 'button', 'aria-pressed': String(selected), title: node.path, 'data-focus': 'folder:' + node.path, onclick: function () { selectFolder(node.path); } },
          icon('folder'),
          h('span', { class: 'truncate' }, node.name || node.path),
          h('span', { class: 'tree-bar', 'aria-hidden': 'true' }, h('span', { style: { width: Math.min(100, (node.active_sec || 0) / max * 100) + '%' } })),
          h('span', { class: 'dot-set', title: refs.map(infraTitle).join(', '), role: 'img', 'aria-label': refs.map(infraTitle).join(', ') },
            refs.map(function (c) { return h('span', { class: 'square', style: { '--infra': collectorColor(c.collector_color) } }); })),
          agentDots(node.agents),
          h('span', { class: 'mono muted tree-stats' }, fmtDur(node.active_sec) + ' · ' + (node.blocks || 0) + '블록 · ' + (node.files || 0) + '파일'))));
      if (open) kids.forEach(function (k) { walk(k, level + 1); });
    }
    nodes.forEach(function (n) { walk(n, 0); });
  }

  function renderProjectBlocks() {
    var box = clear($('#project-blocks'));
    var p = selectedProject();
    var blocks = p ? asArray(p.blocks).slice() : uniqueBlocks(projectList());
    if (state.folderSel) blocks = blocks.filter(function (b) { return blockInFolder(b, state.folderSel); });
    blocks.sort(function (a, b) { return a.start_ts - b.start_ts; });
    var clearBtn = $('#folder-clear');
    clearBtn.hidden = !state.folderSel;
    clearBtn.textContent = shortPath(state.folderSel) + ' · 필터 해제';
    clearBtn.title = state.folderSel;
    if (p) {
      box.appendChild(h('div', { class: 'stack-xs' },
        h('p', { class: 'title-md', title: projectName(p.project) }, projectName(p.project)),
        h('p', { class: 'body-sm muted' }, [fmtDur(p.total_active_sec), (p.block_count || 0) + '블록', totalTokens(p.total_tokens) ? fmtNum(totalTokens(p.total_tokens)) + ' tokens' : '토큰 미집계', asArray(p.agents).map(agentLabel).join(', ')].filter(Boolean).join(' · '))));
    }
    if (!blocks.length) { box.appendChild(h('p', { class: 'body-sm muted' }, '해당하는 작업 블록이 없습니다.')); return; }
    var pageSize = 50;
    var pages = Math.max(1, Math.ceil(blocks.length / pageSize));
    var page = Math.min(state.chainPage || 0, pages - 1);
    state.chainPage = page;
    var shown = blocks.slice(page * pageSize, page * pageSize + pageSize);
    box.appendChild(h('div', { class: 'row between wrap gap-sm' },
      h('p', { class: 'body-sm muted' }, '전체 ' + fmtCount(blocks.length) + '개 중 ' + (page * pageSize + 1) + '–' + Math.min(blocks.length, (page + 1) * pageSize) + '개'),
      h('span', { class: 'row gap-xs' },
        h('button', { class: 'btn btn-sm', type: 'button', disabled: page === 0, onclick: function () { state.chainPage = page - 1; renderProjectBlocks(); } }, '이전'),
        h('span', { class: 'mono muted' }, (page + 1) + ' / ' + pages),
        h('button', { class: 'btn btn-sm', type: 'button', disabled: page >= pages - 1, onclick: function () { state.chainPage = page + 1; renderProjectBlocks(); } }, '다음'))));
    shown.forEach(function (b) {
      box.appendChild(h('button', { class: 'rail-card', type: 'button', 'data-focus': 'block:' + b.block_id, onclick: function () { openBlock(b.block_id); } },
        h('span', { class: 'row between wrap gap-sm' },
          h('span', { class: 'row wrap gap-xs min0' }, agentBadge(b.agent), b.project ? h('span', { class: 'badge-mono', title: b.project }, b.project) : null, infraPill(b)),
          mono(fmtSpan(b.start_ts, b.end_ts))),
        h('span', { class: 'label-md', title: b.title || '' }, b.title || projectName(b.project)),
        mono(activityBits(b, { project: false }))));
    });
  }

  // ---------------------------------------------------------------- BI
  function activePanel() { return ANALYTICS_PANELS.indexOf(state.analyticsPanel) >= 0 ? state.analyticsPanel : 'bi'; }
  function logsVisible() { return activePanel() === 'logs'; }
  /** Loads only the data of the visible analytics panel. */
  function loadAnalyticsPanel(force) {
    var panel = activePanel();
    if (panel === 'logs') return loadLogs();
    if (panel === 'words') return loadKeywords(force);
    return loadMetrics(force);
  }
  /** Shared period/device/agent query of BI and keywords. */
  function metricParams() {
    var params = { days: state.metricDays, collector: $('#metric-collector').value, agent: $('#metric-agent').value };
    if (state.metricOffset && !isAll(state.metricDays)) {
      var r = metricRange();
      delete params.days;
      params.from = r.from;
      params.to = r.to;
    }
    $all('#metric-period button').forEach(function (b) { b.setAttribute('aria-pressed', String(String(b.dataset.days) === String(state.metricDays))); });
    return params;
  }
  function metricRange() {
    if (isAll(state.metricDays)) return { from: 'all', to: todayISO() };
    var to = shiftISO(todayISO(), state.metricOffset * state.metricDays);
    return { from: shiftISO(to, -(state.metricDays - 1)), to: to };
  }

  function loadMetrics(force) {
    writePageURL(false);
    var params = metricParams();
    var seq = ++state.metricSeq;
    var path = '/metrics' + qs(params);
    function apply(m) { if (seq === state.metricSeq) renderMetrics(m); }
    if (force !== true && !cacheGet(path, CACHE_TTL_DATA)) $('#analytics-bi').style.setProperty('opacity', '.5');
    return cachedGet(path, CACHE_TTL_DATA, {
      force: force === true,
      onRefresh: function (fresh) { if (state.tab === 'analytics' && activePanel() === 'bi') apply(fresh); }
    }).then(apply).catch(function (e) {
      if (seq === state.metricSeq && !isAuthError(e)) toast('메트릭 조회 실패: ' + e.message, true);
    }).then(function () { if (seq === state.metricSeq) $('#analytics-bi').style.removeProperty('opacity'); });
  }

  function renderMetrics(m) {
    m = state.metrics = m || {};
    renderHeader();
    renderMetricKpis(m);
    renderTrend(m);
    renderAgentDaily(m);
    renderEfficiency(m);
    renderOpenBotModels(m);
    renderInfraMatrix(m);
    renderProjects(m);
    renderProjectCompare(m);
    loadAnomalyGroups();
    if (state.tab === 'analytics') {
      var by = {};
      asArray(m.agent_efficiency).forEach(function (a) { var f = famOf(a.agent); by[f] = (by[f] || 0) + (a.active_sec || 0); });
      renderLegend(by, '분석 기간');
    }
  }

  function renderMetricKpis(m) {
    var box = clear($('#metric-kpis'));
    var t = m.total_tokens || {};
    function card(title, iconName, iconClass, value, badge, badgeClass, sub) {
      return kpiCard(title, iconName, iconClass, [kpiValue(value), mono(badge, badgeClass)], h('p', { class: 'body-sm muted' }, sub));
    }
    var names = asArray(m.infra_hourly).filter(function (x) { return x.blocks; }).map(function (x) { return x.collector_name || x.collector_id; });
    box.appendChild(card('캐시 적중률 및 절감', 'savings', 'accent-codex', pct(m.cache_hit_rate), fmtNum(m.cache_saved_tokens) + ' 절감', 'accent-codex',
      '캐시 읽기 ' + fmtNum(t.cache_read) + ' · 일반 입력 ' + fmtNum(t.input)));
    box.appendChild(card('평균 작업 블록 길이', 'timelapse', '', fmtDur(m.avg_block_duration_sec), fmtCount(m.total_blocks) + '블록', 'muted',
      '총 활성 시간 ' + fmtDur(m.total_active_sec)));
    box.appendChild(card('도구 호출 성공률', 'check_circle', 'accent-antigravity', pct(m.tool_success_rate), fmtCount(m.total_tool_calls) + '회', 'muted',
      '오류 ' + fmtCount(m.total_errors) + '건 · 이상 징후 유형 ' + fmtCount(m.anomaly_count) + '건'));
    box.appendChild(card('멀티 인프라 병렬도', 'hub', 'accent-hermes', '최대 ' + (m.parallelism_peak || 0) + 'x', (m.active_collectors || 0) + '개 기기', 'muted',
      names.length ? names.join(' + ') : '활동한 기기 없음'));
  }

  function renderTrend(m) {
    var trend = clear($('#metric-trend'));
    var days = asArray(m.daily_trend);
    function trendCache(x) {
      var total = x.total_tokens || 0;
      var non = x.non_cache_tokens || 0;
      var cache = total - non;
      return cache > 0 ? cache : 0;
    }
    var max = Math.max.apply(null, [1].concat(days.map(function (x) { return (x.non_cache_tokens || 0) + trendCache(x); })));
    var unit = { week: '주별', month: '월별' }[m.bucket] || '일별';
    $('#metric-trend-title').textContent = unit + ' 토큰 사용량 추이 (' + (isAll(state.metricDays) ? '전체 기간' : state.metricOffset ? days.length + '일' : '최근 ' + state.metricDays + '일') + ')';
    trend.classList.toggle('dense', days.length > 20);
    var every = Math.max(1, Math.ceil(days.length / 14));
    if (!days.length) trend.appendChild(empty('데이터 없음'));
    days.forEach(function (x, i) {
      var cache = trendCache(x);
      var unmetered = !(x.total_tokens > 0) && x.blocks > 0;
      var label = unmetered
        ? x.date + ' · 토큰 미집계 · ' + x.blocks + '블록'
        : x.date + ' · 일반 ' + fmtNum(x.non_cache_tokens) + ' · 캐시 ' + fmtNum(cache) + ' · 합계 ' + fmtNum(x.total_tokens);
      var showTick = (days.length - 1 - i) % every === 0;
      if (m.bucket === 'week' || m.bucket === 'month') label = (m.bucket === 'week' ? x.date + ' 주' : x.date.slice(0, 7) + '월') + label.slice(x.date.length);
      trend.appendChild(h('button', { class: 'trend-item', type: 'button', title: label + ' · 일지로 이동', 'aria-label': label, onclick: function () { openJournal({ date: x.date }); } },
        h('div', { class: 'trend-bars' },
          h('div', { class: 'bar-normal', style: { height: ((x.non_cache_tokens || 0) / max * 100) + '%' } }),
          h('div', { class: 'bar-cache', style: { height: (cache / max * 100) + '%' } })),
        h('small', null, showTick ? (m.bucket === 'month' ? x.date.slice(2, 7).replace('-', '.') : every > 1 || m.bucket === 'week' ? x.date.slice(5).replace('-', '/') : x.date.slice(8)) : '')));
    });
  }

  function renderEfficiency(m) {
    var by = {};
    asArray(m.agent_efficiency).forEach(function (a) {
      var f = famOf(a.agent);
      var g = by[f] || (by[f] = { fam: f, sec: 0, share: 0, tokens: {}, agents: [] });
      if (g.agents.indexOf(a.agent) < 0) g.agents.push(a.agent);
      g.sec += a.active_sec || 0;
      g.share += a.share_pct || 0;
      addTokens(g.tokens, a.tokens);
    });
    $('#metric-agents-total').textContent = totalTokens(m.total_tokens) ? fmtNum(totalTokens(m.total_tokens)) + ' total' : '토큰 미집계';
    var box = clear($('#metric-agents'));
    var rows = Object.keys(by).map(function (k) { return by[k]; }).sort(function (a, b) { return b.share - a.share; });
    if (!rows.length) box.appendChild(h('p', { class: 'body-sm muted' }, '데이터 없음'));
    rows.forEach(function (g) {
      box.appendChild(h('button', { class: 'stack-xs ag-' + g.fam, type: 'button', title: famLabel(g.fam) + ' 일지로 이동', onclick: function () { openJournal({ agent: g.agents && g.agents.length === 1 ? g.agents[0] : (g.fam === 'other' ? '' : g.fam), date: metricRange().to }); } },
        h('div', { class: 'row between wrap gap-sm' },
          h('span', { class: 'row gap-xs label-md' }, h('span', { class: 'dot', 'aria-hidden': 'true' }), famLabel(g.fam)),
          mono(tokenLabel({ tokens: g.tokens, tokens_known: totalTokens(g.tokens) > 0 }) + ' · 캐시 ' + cachePct(g.tokens) + ' · ' + fmtH(g.sec))),
        h('div', { class: 'meter', title: '토큰 비중 ' + pct(g.share) }, h('span', { style: { width: Math.max(0, Math.min(100, g.share)) + '%' } }))));
    });
  }

  /** Which models OpenBot used in the range, whatever runtime carried them. */
  function renderOpenBotModels(m) {
    var rows = asArray(m.openbot_models);
    var box = clear($('#metric-openbot'));
    var total = sum(rows, function (r) { return totalTokens(r.tokens); });
    $('#metric-openbot-meta').textContent = rows.length ? rows.length + '개 모델 · ' + fmtNum(total) + ' 토큰' : '';
    if (!rows.length) { box.appendChild(h('p', { class: 'body-sm muted' }, '이 기간에는 OpenBot 작업 기록이 없습니다.')); return; }
    box.appendChild(h('table', { class: 'table' },
      h('thead', null, h('tr', null, ['모델', '실행 도구', '사용한 봇', '대화', '모델 호출', '총 토큰', '비중'].map(function (x, i) { return h('th', { class: i > 2 ? 'num' : null }, x); }))),
      h('tbody', null, rows.map(function (r) {
        var bots = asArray(r.projects).map(function (p) { return p.replace(/^OpenBot · /, '') || '(미지정)'; });
        var shown = bots.slice(0, 3).join(', ') + (bots.length > 3 ? ' 외 ' + (bots.length - 3) : '');
        var v = totalTokens(r.tokens);
        return h('tr', null,
          h('td', { class: 'mono', title: r.model }, r.model || '(모델 미상)'),
          h('td', null, h('span', { class: 'row gap-xs ' + agClass(r.agent) }, h('span', { class: 'dot', 'aria-hidden': 'true' }), agentLabel(r.agent))),
          h('td', { title: bots.join(', ') }, shown),
          h('td', { class: 'num' }, fmtCount(r.sessions)),
          h('td', { class: 'num' }, fmtCount(r.requests)),
          h('td', { class: 'num', title: tokenPartsLabel(r.tokens) }, v ? fmtNum(v) : '토큰 미집계'),
          h('td', { class: 'num' }, total ? pct(v / total * 100) : '-'));
      }))));
  }

  function renderInfraMatrix(m) {
    var box = clear($('#metric-infra'));
    var rows = asArray(m.infra_hourly);
    $('#metric-infra-meta').textContent = rows.length + '개 노드 · ' + (tz() === 'Asia/Seoul' ? 'KST' : tz()) + ' 기준';
    var toggle = $('#metric-infra-toggle');
    toggle.setAttribute('aria-pressed', String(state.infraDetail));
    if (!rows.length) { box.appendChild(h('p', { class: 'body-sm muted' }, '데이터 없음')); return; }
    var heads = state.infraDetail
      ? Array.from({ length: 24 }, function (_, i) { return pad2(i); })
      : ['새벽 (00–06)', '오전 (06–12)', '오후 (12–18)', '심야 (18–24)'];
    var tones = ['ag-claude', 'ag-codex', 'ag-hermes', 'ag-antigravity', 'ag-pi', 'ag-grokbot', 'ag-copilot'];
    var body = rows.map(function (x, row) {
      var hourly = x.hourly_minutes || [];
      var name = x.collector_name || x.collector_id;
      var node = h('td', null, infraTag(name, x.collector_color, x.collector_ip));
      if (state.infraDetail) {
        var maxHour = Math.max.apply(null, [1].concat(hourly));
        return h('tr', null, node, heads.map(function (_, i) {
          var v = hourly[i] || 0;
          var alpha = v ? 0.2 + 0.8 * v / maxHour : 0;
          return h('td', { title: i + '시 · ' + v + '분' }, h('div', { class: 'hour-cell', style: alpha ? { background: 'rgba(16,185,129,' + alpha.toFixed(2) + ')' } : null }));
        }));
      }
      var sums = [0, 6, 12, 18].map(function (from) { return sum(hourly.slice(from, from + 6), function (v) { return v; }); });
      var max = Math.max.apply(null, [1].concat(sums));
      return h('tr', { class: tones[row % tones.length] }, node, sums.map(function (v) {
        var level = !v ? 0 : v >= max * 0.8 ? 3 : v >= max * 0.5 ? 2 : v >= max * 0.2 ? 1 : 0;
        return h('td', { class: 'center' }, h('span', { class: 'heat-pill h' + level }, (v / 60).toFixed(1) + 'h'));
      }));
    });
    box.appendChild(h('table', { class: 'table' + (state.infraDetail ? ' hours' : '') },
      h('thead', null, h('tr', null, h('th', null, '인프라 노드 (IP)'), heads.map(function (x) { return h('th', { class: 'center' }, x); }))),
      h('tbody', null, body)));
  }

  function renderProjects(m) {
    var all = asArray(m.project_metrics);
    var rows = all.slice(0, 8);
    $('#metric-projects-meta').textContent = rows.length ? '상위 ' + rows.length + '개 저장소' : '';
    var box = clear($('#metric-projects'));
    if (!rows.length) box.appendChild(h('p', { class: 'body-sm muted' }, '데이터 없음'));
    else box.appendChild(h('table', { class: 'table' },
      h('thead', null, h('tr', null, ['프로젝트', '활성 시간', '총 토큰', '도구 호출', '오류율'].map(function (x, i) { return h('th', { class: i ? 'num' : null }, x); }))),
      h('tbody', null, rows.map(function (x) {
        var rate = x.tool_calls ? x.errors / x.tool_calls * 100 : -1;
        var name = x.project || '(미지정)';
        return h('tr', { title: name + ' · 프로젝트로 이동', onclick: function () { state.projFilter = x.project && x.project !== '(미지정)' ? x.project : ''; setTab('projects', true); }, style: { cursor: 'pointer' } },
          h('td', { title: name }, name),
          h('td', { class: 'num' }, fmtH(x.active_sec)),
          h('td', { class: 'num' }, totalTokens(x.tokens) ? fmtNum(totalTokens(x.tokens)) : '토큰 미집계'),
          h('td', { class: 'num' }, x.tool_calls ? fmtCount(x.tool_calls) : '-'),
          h('td', { class: 'num ' + (rate >= 3 ? 'accent-error' : 'accent-codex') }, pct(rate)));
      }))));
    var chips = clear($('#metric-chips'));
    [['블록', m.total_blocks], ['도구 호출', m.total_tool_calls], ['오류', m.total_errors], ['프로젝트', all.length]].forEach(function (x) {
      chips.appendChild(h('span', { class: 'badge-mono' }, x[0] + ' ' + fmtCount(x[1])));
    });
  }

  function renderAgentDaily(m) {
    var box = $('#metric-agent-daily');
    if (!box) return;
    clear(box);
    var days = asArray(m.daily_trend);
    var agents = {};
    days.forEach(function (d) { Object.keys(d.by_agent || {}).forEach(function (a) { if (d.by_agent[a]) agents[a] = true; }); });
    var ids = Object.keys(agents);
    if (!days.length || !ids.length) { box.appendChild(h('p', { class: 'body-sm muted' }, '데이터 없음')); return; }
    var max = 1;
    days.forEach(function (d) {
      var s = 0;
      ids.forEach(function (a) { s += (d.by_agent && d.by_agent[a]) || 0; });
      if (s > max) max = s;
    });
    box.classList.toggle('dense', days.length > 20);
    var every = Math.max(1, Math.ceil(days.length / 14));
    days.forEach(function (d, i) {
      var sumTokens = 0;
      var bars = ids.map(function (a) {
        var v = (d.by_agent && d.by_agent[a]) || 0;
        sumTokens += v;
        return h('div', { class: 'bar-normal ag-' + famOf(a), title: agentLabel(a) + ' ' + (v ? fmtNum(v) : '토큰 미집계'), style: { height: Math.max(v ? 2 : 0, v / max * 100) + '%' } });
      });
      var label = d.date + (sumTokens ? ' · ' + fmtNum(sumTokens) : ' · 토큰 미집계');
      box.appendChild(h('button', { class: 'trend-item', type: 'button', title: label + ' · 일지', onclick: function () { openJournal({ date: d.date }); } },
        h('div', { class: 'trend-bars' }, bars),
        h('small', null, (days.length - 1 - i) % every === 0 ? (m.bucket === 'month' ? d.date.slice(2, 7).replace('-', '.') : every > 1 || m.bucket === 'week' ? d.date.slice(5).replace('-', '/') : d.date.slice(8)) : '')));
    });
  }
  function renderProjectCompare(m) {
    var box = $('#metric-project-compare');
    if (!box) return;
    clear(box);
    var rows = asArray(m.project_metrics).slice(0, 8);
    if (!rows.length) { box.appendChild(h('p', { class: 'body-sm muted' }, '데이터 없음')); return; }
    var max = 1;
    rows.forEach(function (r) { max = Math.max(max, totalTokens(r.tokens) || r.active_sec || r.blocks || 0); });
    rows.forEach(function (r) {
      var name = r.project || '(미지정)';
      var v = totalTokens(r.tokens);
      var width = ((v || r.active_sec || r.blocks || 0) / max * 100);
      box.appendChild(h('button', { class: 'compare-row', type: 'button', title: name, onclick: function () {
        state.projFilter = r.project && r.project !== '(미지정)' ? r.project : '';
        setTab('projects', true);
      } },
        h('span', { class: 'compare-name', title: name }, name),
        h('span', { class: 'meter' }, h('span', { style: { width: width + '%' } })),
        h('span', { class: 'mono' }, v ? fmtNum(v) : '토큰 미집계')));
    });
  }
  function loadAnomalyGroups() {
    var box = $('#metric-anomalies');
    if (!box || state.tab !== 'analytics' || activePanel() !== 'bi') return;
    var r = metricRange();
    var params = { from: r.from, to: r.to, agent: $('#metric-agent').value, collector: $('#metric-collector').value };
    if (state.triageFilter) params.state = state.triageFilter;
    box.textContent = '불러오는 중…';
    api('GET', '/anomalies' + qs(params)).then(function (res) { renderAnomalyGroups(asArray(res && res.groups)); }).catch(function (e) {
      if (!isAuthError(e)) box.textContent = '이상 징후를 불러오지 못했습니다';
    });
  }
  function renderAnomalyGroups(groups) {
    var box = clear($('#metric-anomalies'));
    var filters = h('div', { class: 'row wrap gap-xs' });
    [''].concat(Object.keys(TRIAGE_LABEL)).forEach(function (st) {
      filters.appendChild(h('button', { class: 'chip', type: 'button', 'aria-pressed': String((state.triageFilter || '') === st), onclick: function () {
        state.triageFilter = st;
        loadAnomalyGroups();
      } }, st ? TRIAGE_LABEL[st] : '전체'));
    });
    box.appendChild(filters);
    if (!groups.length) { box.appendChild(h('p', { class: 'body-sm muted' }, '표시할 이상 징후가 없습니다.')); return; }
    groups.forEach(function (g) {
      var open = state.anomalyOpen && state.anomalyOpen[g.key];
      box.appendChild(h('article', { class: 'stack-xs' },
        h('div', { class: 'row between wrap gap-sm' },
          h('button', { class: 'btn btn-sm', type: 'button', onclick: function () {
            state.anomalyOpen = state.anomalyOpen || {};
            state.anomalyOpen[g.key] = !open;
            renderAnomalyGroups(groups);
          } }, (open ? '접기' : '펼치기') + ' · ' + (g.label || g.code) + ' · ' + g.count + '회'),
          h('span', { class: 'badge-mono' }, (TRIAGE_LABEL[g.state] || g.state || '미확인') + ' · ' + agentLabel(g.agent) + (g.project ? ' · ' + g.project : ''))),
        h('p', { class: 'body-sm muted' }, (g.details || '') + ' · ' + fmtRange(g.start_ts, g.end_ts)),
        h('div', { class: 'row wrap gap-xs' }, ['open', 'acknowledged', 'resolved', 'muted'].map(function (st) {
          return h('button', { class: 'btn btn-xs', type: 'button', onclick: function () { setTriage(g.block_ids || [], g.code, st); } }, TRIAGE_LABEL[st]);
        }).concat([h('button', { class: 'btn btn-xs', type: 'button', onclick: function () { openJournal({ date: dayOf(g.start_ts), agent: g.agent }); } }, '일지로')])),
        open ? h('ul', { class: 'file-list' }, asArray(g.block_ids).map(function (id) {
          return h('li', null, h('button', { class: 'btn btn-xs', type: 'button', onclick: function () { openBlock(id); } }, id));
        })) : null));
    });
  }
  function showAnalyticsPanel(panel, quiet) {
    state.analyticsPanel = ANALYTICS_PANELS.indexOf(panel) >= 0 ? panel : 'bi';
    panel = state.analyticsPanel;
    var logs = panel === 'logs';
    $all('.analytics-tab').forEach(function (x) { x.setAttribute('aria-pressed', String(x.dataset.panel === panel)); });
    ANALYTICS_PANELS.forEach(function (p) { $('#analytics-' + p).hidden = p !== panel; });
    // Period and metric filters do not apply to the server log; export is BI only.
    ['#metric-period', '#metric-collector', '#metric-agent'].forEach(function (sel) { $(sel).hidden = logs; });
    $('#metric-export').hidden = panel !== 'bi';
    clearInterval(state.logTimer);
    if (state.tab === 'analytics') { renderHeader(); renderFilterBanner(); }
    if (quiet) return;
    loadAnalyticsPanel();
  }
  function openJournal(opts) {
    opts = opts || {};
    if (opts.date) selectDate(opts.date);
    if ($('#j-agent')) $('#j-agent').value = opts.agent || '';
    if ($('#j-collector')) $('#j-collector').value = opts.collector || '';
    if ($('#j-q') && opts.q != null) $('#j-q').value = opts.q;
    if ($('#j-outcome')) $('#j-outcome').value = opts.outcome || '';
    setTab('journal', true);
  }

  // ---------------------------------------------------------------- keyword map
  /**
   * Squarified treemap: fills x,y,w,h with one rectangle per item whose AREA
   * is proportional to count. Same input, same layout.
   * Returns [{ key, item, rank, x, y, w, h }] in rank order.
   */
  function packTiles(items, x, y, w, h) {
    if (!Array.isArray(items) || !(w > 0) || !(h > 0)) return [];
    var list = items.map(function (it, i) { return { item: it, i: i, c: Math.max(0, Number(it && it.count) || 0) }; })
      .filter(function (e) { return e.c > 0; })
      .sort(function (p, q) { return q.c - p.c || p.i - q.i; });
    var total = list.reduce(function (n, e) { return n + e.c; }, 0);
    if (!total) return [];
    var k = w * h / total, out = [], at = 0;
    function worst(sum, max, min, side) { var s2 = sum * sum, d2 = side * side; return Math.max(d2 * max / s2, s2 / (d2 * min)); }
    while (at < list.length) {
      var side = Math.min(w, h), sum = 0, end = at, best = Infinity;
      while (end < list.length) {
        var next = sum + list[end].c * k;
        var ratio = worst(next, list[at].c * k, list[end].c * k, side);
        if (ratio > best) break;
        best = ratio; sum = next; end++;
      }
      var last = end >= list.length;
      var thick = last ? Math.max(w, h) : sum / side;
      var pos = 0;
      for (var i = at; i < end; i++) {
        var len = list[i].c * k / sum * side;
        var r = w >= h ? { x: x, y: y + pos, w: thick, h: len } : { x: x + pos, y: y, w: len, h: thick };
        out.push({ key: String((list[i].item && list[i].item.key) || ''), item: list[i].item, rank: i + 1, x: r.x, y: r.y, w: r.w, h: r.h });
        pos += len;
      }
      if (w >= h) { x += thick; w -= thick; } else { y += thick; h -= thick; }
      at = end;
    }
    return out;
  }
  /**
   * Splits width×height into one section per group, in cols columns filled in
   * order. Every section keeps head px for its title and the space under it is
   * proportional to the group's count, so tiles compare across sections.
   * Returns [{ group, x, y, w, h }], y/h excluding the title strip.
   */
  function packSections(groups, width, height, cols, head) {
    groups = groups.filter(function (g) { return g.count > 0; });
    if (!groups.length || !(width > 0)) return [];
    cols = Math.max(1, Math.min(cols, groups.length));
    // Contiguous split with the most even column sums.
    var best = null, bestCost = Infinity, total = groups.reduce(function (n, g) { return n + g.count; }, 0);
    (function split(from, left, cuts, cost) {
      if (cost >= bestCost) return;
      if (left === 1) {
        var d = groups.slice(from).reduce(function (n, g) { return n + g.count; }, 0) - total / cols;
        if (cost + d * d < bestCost) { bestCost = cost + d * d; best = cuts.concat(groups.length); }
        return;
      }
      for (var to = from + 1, sum = 0; to <= groups.length - left + 1; to++) {
        sum += groups[to - 1].count;
        split(to, left - 1, cuts.concat(to), cost + Math.pow(sum - total / cols, 2));
      }
    })(0, cols, [], 0);
    var from = 0, columns = best.map(function (to) {
      var list = groups.slice(from, to); from = to;
      return { list: list, sum: list.reduce(function (n, g) { return n + g.count; }, 0), room: Math.max(40, height - list.length * head) };
    });
    var k = width / columns.reduce(function (n, c) { return n + c.sum / c.room; }, 0);
    var x = 0, out = [];
    columns.forEach(function (c) {
      var w = k * c.sum / c.room, y = 0;
      c.list.forEach(function (g) {
        var hh = k * g.count / w;
        out.push({ group: g, x: x, y: y + head, w: w, h: hh });
        y += head + hh;
      });
      x += w;
    });
    return out;
  }

  /** Rough rendered width; CJK and wide glyphs count as a full em. */
  function textWidthEm(str) {
    var w = 0;
    String(str || '').split('').forEach(function (ch) {
      var c = ch.charCodeAt(0);
      if (c >= 0x1100 && !(c >= 0xFF61 && c <= 0xFFDC)) w += 1.0;
      else if (ch === ' ') w += 0.32;
      else w += 0.64;
    });
    return w;
  }
  /** Breaks name into at most max lines no wider than w at size fs, or null. */
  function wrapText(name, fs, w, max) {
    var lines = [], cur = '';
    var parts = String(name).match(/[^ ·]+[ ·]*/g) || [];
    for (var i = 0; i < parts.length; i++) {
      var joined = cur + parts[i];
      if (textWidthEm(joined.trim()) * fs <= w) { cur = joined; continue; }
      if (!cur || textWidthEm(parts[i].trim()) * fs > w) return null;
      lines.push(cur.trim());
      cur = parts[i];
    }
    if (cur) lines.push(cur.trim());
    return lines.length && lines.length <= max ? lines : null;
  }
  /**
   * The largest label a w×h tile holds: name over count ('full'), both on one
   * line ('row'), name only ('name') or nothing ('none').
   */
  function tileLabel(name, countText, w, h) {
    var iw = w - 16, ih = h - 12;
    for (var fs = Math.min(30, Math.floor(Math.sqrt(w * h) / 5.5)); fs >= 12; fs--) {
      var cfs = Math.max(11, Math.round(fs * 0.55));
      var lines = wrapText(name, fs, iw, 3);
      if (lines && lines.length * fs * 1.2 + cfs * 1.5 <= ih && textWidthEm(countText) * cfs <= iw) return { mode: 'full', fs: fs, cfs: cfs, lines: lines };
    }
    for (var f2 = 13; f2 >= 11; f2--) {
      if (f2 * 1.2 <= h - 4 && textWidthEm(name + '  ' + countText) * f2 <= iw) return { mode: 'row', fs: f2, cfs: 11, lines: [name] };
    }
    for (var f3 = 13; f3 >= 10; f3--) {
      var l3 = wrapText(name, f3, w - 10, 3);
      if (l3 && l3.length * f3 * 1.2 <= h - 6) return { mode: 'name', fs: f3, lines: l3 };
    }
    // Last resort: break inside words, then cut with an ellipsis.
    var rows = Math.min(4, Math.floor((h - 6) / 13)), room = (w - 10) / 11, out = [], cur = '';
    if (rows < 1 || room < 2.5) return { mode: 'none' };
    Array.from(name).forEach(function (c) {
      if (cur && textWidthEm((cur + c).trim()) > room) { out.push(cur.trim()); cur = ''; }
      cur += c;
    });
    out.push(cur.trim());
    if (out.length <= rows) return { mode: 'name', fs: 11, lines: out };
    if (rows * room >= 5) {
      out = out.slice(0, rows);
      while (out[rows - 1] && textWidthEm(out[rows - 1] + '…') > room) out[rows - 1] = out[rows - 1].slice(0, -1);
      out[rows - 1] += '…';
      return { mode: 'name', fs: 11, lines: out };
    }
    return { mode: 'none' };
  }

  /** "3일", "5시간", "2주" … for a duration in seconds. */
  function durationText(sec) {
    sec = Math.max(0, Number(sec) || 0);
    if (sec < 3600) return Math.max(1, Math.round(sec / 60)) + '분';
    if (sec < 86400) return Math.round(sec / 3600) + '시간';
    if (sec < 86400 * 14) return Math.round(sec / 86400) + '일';
    if (sec < 86400 * 60) return Math.round(sec / (86400 * 7)) + '주';
    return Math.round(sec / (86400 * 30)) + '개월';
  }
  /** Average spacing between mentions in plain words. */
  function gapPhrase(it) {
    if (!it || (Number(it.requests) || 0) <= 1) return '한 번만 언급';
    if (!(Number(it.avg_gap_sec) > 0)) return '같은 때 여러 번';
    return '약 ' + durationText(it.avg_gap_sec) + '마다';
  }
  function longestGapText(it) {
    if (!it || (Number(it.requests) || 0) <= 1 || !(Number(it.max_gap_sec) > 0)) return '없음';
    return durationText(it.max_gap_sec);
  }
  function kwViewOf(view) { return view === 'words' || view === 'tasks' ? view : 'topics'; }
  function kwItems(d, view) {
    if (!d) return [];
    if (view === 'tasks') return asArray(d.tasks);
    if (view === 'words') return asArray(d.words);
    // Unfiled requests are not a topic: they go last, whatever their count.
    var list = asArray(d.topics).filter(function (t) { return !state.kwArea || t.area === state.kwArea; });
    return list.filter(function (t) { return !t.rest; }).concat(list.filter(function (t) { return t.rest; }));
  }
  function isMobileWidth() {
    return typeof window !== 'undefined' && !!window.matchMedia && window.matchMedia('(max-width: 767px)').matches;
  }
  function kwTileLimit() { return isMobileWidth() ? 24 : 40; }

  /**
   * Groups topics by area for the map, areas by count. The limit most
   * frequent topics keep their own tile (every area keeps at least one); an
   * area's other topics share a single "rest" tile, so no request disappears.
   */
  function topicSections(topics, limit) {
    var kept = {}, n = 0, byArea = {}, order = [];
    topics.forEach(function (t) {
      if (!byArea[t.area]) { byArea[t.area] = { key: t.area, label: t.area_label, count: 0, topics: [], rest: [] }; order.push(byArea[t.area]); }
    });
    topics.forEach(function (t) { if (!t.rest && n < limit) { kept[t.key] = true; n++; } });
    order.forEach(function (g) {
      var own = topics.filter(function (t) { return t.area === g.key; });
      if (!own.some(function (t) { return kept[t.key]; })) kept[own[0].key] = true;
      own.forEach(function (t) { g.count += Number(t.count) || 0; (kept[t.key] ? g.topics : g.rest).push(t); });
      if (g.rest.length === 1) { g.topics.push(g.rest[0]); g.rest = []; }
    });
    return order.sort(function (a, b) { return (a.key === 'other') - (b.key === 'other') || b.count - a.count; });
  }

  function setKwView(view) {
    state.kwView = kwViewOf(view);
    state.kwSel = '';
    state.kwArea = '';
    state.kwListAll = false;
    writePageURL(false);
    if (state.kwData) renderKeywords(state.kwData); else loadKeywords();
  }
  function setKwArea(area) {
    state.kwArea = area;
    state.kwSel = '';
    state.kwListAll = false;
    renderKeywords(state.kwData);
  }
  function kwVisible() { return state.tab === 'analytics' && activePanel() === 'words'; }
  function loadKeywords(force, quiet) {
    writePageURL(false);
    clearTimeout(state.kwPoll);
    var params = metricParams();
    var seq = ++state.kwSeq;
    var path = '/keywords' + qs(params);
    function apply(d) {
      if (seq !== state.kwSeq) return;
      renderKeywords(d);
      loadStory(d, params, seq, false);
      // While the AI is still reading requests, look again quietly.
      if (d && d.llm && ((d.labelled || 0) < (d.task_requests || 0) || d.working)) {
        state.kwPoll = setTimeout(function () { if (kwVisible() && !document.hidden) loadKeywords(true, true); else if (kwVisible()) apply(d); }, 15000);
      }
    }
    if (!quiet && (force === true || !cacheGet(path, CACHE_TTL_DATA))) renderKwStatus(h('p', { class: 'empty', role: 'status' }, '불러오는 중…'), true);
    return cachedGet(path, CACHE_TTL_DATA, {
      force: force === true,
      onRefresh: function (fresh) { if (kwVisible()) apply(fresh); }
    }).then(apply).catch(function (e) {
      if (seq !== state.kwSeq || isAuthError(e) || quiet) return;
      state.kwData = null;
      $('#kw-story').hidden = true;
      renderKwStatus(errorBox('키워드를 불러오지 못했습니다: ' + e.message, function () { loadKeywords(true); }), false);
    });
  }
  function renderKwStatus(node, busyNow) {
    var body = clear($('#kw-body'));
    body.setAttribute('aria-busy', String(!!busyNow));
    body.appendChild(node);
    $('#kw-detail').hidden = true;
    if (!busyNow) $('#kw-note').textContent = '';
  }
  function syncKwMode() {
    $all('#kw-mode button').forEach(function (b) { b.setAttribute('aria-pressed', String(b.dataset.kw === state.kwView)); });
    $('#kw-title').textContent = { topics: '무슨 일을 많이 했나', words: '자주 쓴 단어', tasks: '자주 시킨 일' }[state.kwView];
  }

  // ---- MBTI card: a light reading of usage habits, not a psychological test
  var MBTI_AXES = {
    EI: { title: '에너지 방향', leftName: '밖으로 넓게', rightName: '안으로 깊게',
      leftDesc: '여러 분야와 도구를 오가며 에너지를 얻어요.', rightDesc: '한 우물을 깊이 파고들 때 몰입이 잘 돼요.' },
    SN: { title: '정보를 보는 눈', leftName: '손에 잡히게', rightName: '큰 그림으로',
      leftDesc: '파일, 오류, 설치처럼 눈앞의 구체적인 것부터 봐요.', rightDesc: '원리와 아이디어, 새로운 가능성부터 떠올려요.' },
    TF: { title: '판단 기준', leftName: '효율·검증', rightName: '사람·취향',
      leftDesc: '맞는지, 빠른지, 확실한지 따져서 결정해요.', rightDesc: '누구를 위한 일인지, 어떤 느낌인지 먼저 챙겨요.' },
    JP: { title: '일하는 리듬', leftName: '계획대로', rightName: '흐름대로',
      leftDesc: '순서와 마무리를 챙기고, 꾸준한 리듬을 좋아해요.', rightDesc: '즉흥적으로 시작하고, 이것저것 유연하게 바꿔요.' }
  };
  function mbtiSplit(axis) {
    var l = Number(axis && axis.left_pct);
    if (!isFinite(l)) l = 50;
    l = Math.max(0, Math.min(100, Math.round(l)));
    return [l, 100 - l];
  }
  function mbtiClose(split) {
    return Math.abs(split[0] - 50) <= 3;
  }
  function mbtiFacts(text) {
    return String(text == null ? '' : text).split(' · ').map(function (s) { return s.trim(); }).filter(Boolean);
  }

  // ---- story card: AI portrait, daily rhythm, tone, moving topics
  function loadStory(d, params, seq, fresh) {
    var box = $('#kw-story');
    if (!d || !(Number(d.task_requests) > 0)) { box.hidden = true; return; }
    if (!d.llm) { renderStory(d, { status: 'off' }); return; }
    var key = JSON.stringify(params) + '|' + (d.labelled >= d.task_requests * 0.9);
    if (!fresh && state.kwStoryKey === key && state.kwStory) { renderStory(d, state.kwStory); return; }
    renderStory(d, { status: 'loading' });
    var q = Object.assign({}, params);
    if (fresh) q.fresh = '1';
    api('GET', '/keywords/story' + qs(q)).then(function (r) {
      state.kwStory = r && r.status === 'ready' ? r : null;
      state.kwStoryKey = key;
      if (seq === state.kwSeq) renderStory(d, r || {});
    }).catch(function (e) {
      if (seq === state.kwSeq && !isAuthError(e)) renderStory(d, { status: 'error' });
    });
  }
  function renderStory(d, r) {
    var box = clear($('#kw-story'));
    box.hidden = false;
    function again(label) {
      return h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { loadStory(state.kwData, metricParams(), state.kwSeq, true); } }, label);
    }
    var text = h('div', { class: 'kw-story-text' }, h('span', { class: 'body-sm muted' }, 'AI가 본 이 기간의 나'));
    if (r.status === 'ready') {
      text.appendChild(h('h2', { class: 'kw-story-title' }, r.title));
      if (r.line) text.appendChild(h('p', { class: 'kw-story-line' }, r.line));
      text.appendChild(h('p', { class: 'kw-story-body' }, r.story));
      if (r.next) text.appendChild(h('p', { class: 'kw-story-next' }, r.next));
      text.appendChild(h('div', { class: 'row wrap gap-sm' }, again('다시 쓰기'), h('span', { class: 'body-sm muted' }, '횟수 통계만 보고 쓴 글입니다.')));
    } else {
      text.appendChild(h('p', { class: 'kw-story-line', role: 'status' }, {
        loading: '소개 글을 쓰는 중…',
        off: 'AI 연결을 켜면 주제 지도와 소개 글이 만들어집니다.',
        few: '소개 글을 쓰기에는 이 기간의 요청이 적습니다.',
        preparing: 'AI가 요청을 다 읽으면 소개 글을 씁니다.',
        error: '소개 글을 받지 못했습니다.'
      }[r.status] || ''));
      if (r.status === 'error') text.appendChild(h('div', null, again('다시 시도')));
    }
    var byKey = {};
    asArray(d.topics).forEach(function (t) { byKey[t.key] = t; });
    function moving(title, keys) {
      var list = asArray(keys).map(function (k) { return byKey[k]; }).filter(Boolean);
      if (!list.length) return null;
      return h('div', null, h('h4', { class: 'body-sm muted' }, title),
        h('div', { class: 'row wrap gap-xs' }, list.map(function (t) {
          return h('button', { class: 'chip', type: 'button', onclick: function () { openTopic(t.key); } }, t.label + ' ' + fmtNum(t.count));
        })));
    }
    var hours = asArray(d.hours), top = Math.max.apply(null, hours.concat(1)), peak = hours.indexOf(top);
    var moods = asArray(d.moods), moodSum = moods.reduce(function (n, m) { return n + m.count; }, 0);
    var rhythm = hours.length === 24 ? h('div', null,
        h('h4', { class: 'body-sm muted' }, '하루 리듬: ' + peak + '시에 가장 많이 시작'),
        h('div', { class: 'kw-hours', role: 'img', 'aria-label': '시간대별 요청 수, ' + peak + '시가 ' + top + '회로 가장 많음' }, hours.map(function (n, i) {
          return h('i', { class: i === peak ? 'is-top' : '', title: i + '시 ' + fmtNum(n) + '회', style: { height: (n / top * 100).toFixed(1) + '%' } });
        })),
        h('div', { class: 'kw-hour-axis mono muted', 'aria-hidden': 'true' }, ['0', '6', '12', '18', '24시'].map(function (t) { return h('span', null, t); }))) : null;
    if (rhythm) text.appendChild(rhythm);
    var mbti = d.mbti && d.mbti.code && asArray(d.mbti.axes).length === 4 ? d.mbti : null;
    var side = h('div', { class: 'kw-story-side' },
      moving('요즘 뜨는 주제', d.rising), mbti ? mbtiCard(mbti) : null, moving('한동안 멈춘 주제', d.paused),
      moodSum ? h('div', null,
        h('h4', { class: 'body-sm muted' }, '요청할 때 말투'),
        h('div', { class: 'kw-moods', 'aria-hidden': 'true' }, moods.map(function (m) { return h('i', { class: 'kw-m-' + m.key, style: { flex: String(m.count) } }); })),
        h('div', { class: 'kw-legend', style: { 'margin-top': '8px' } }, moods.map(function (m) { return h('span', { class: 'kw-m-' + m.key }, m.label + ' ' + Math.round(m.count / moodSum * 100) + '%'); }))) : null);
    box.appendChild(text);
    box.appendChild(side);
  }
  function mbtiMiniRow(a) {
    var sp = mbtiSplit(a), leftWin = a.winner === a.left;
    return h('div', { class: 'mbti-mini-row', title: a.left + ' ' + sp[0] + '% · ' + a.right + ' ' + sp[1] + '%' },
      h('span', { class: 'mbti-mini-letter' + (leftWin ? ' is-win' : '') }, a.left),
      h('span', { class: 'mbti-mini-bar', 'aria-hidden': 'true' },
        h('span', { class: 'mbti-mini-fill ' + (leftWin ? 'is-win' : 'is-lose'), style: { width: sp[0] + '%' } }),
        h('span', { class: 'mbti-mini-fill ' + (!leftWin ? 'is-win' : 'is-lose'), style: { width: sp[1] + '%' } })),
      h('span', { class: 'mbti-mini-letter' + (!leftWin ? ' is-win' : '') }, a.right));
  }
  function mbtiCard(m) {
    return h('button', { class: 'mbti-card', type: 'button', 'aria-haspopup': 'dialog',
        'aria-label': 'AI 사용 MBTI 결과 보기: ' + m.code + ' ' + m.name, onclick: openMbti },
      h('span', { class: 'mbti-card-head' },
        h('span', { class: 'mbti-kicker' }, 'AI 사용 MBTI'),
        h('span', { class: 'mbti-arrow', 'aria-hidden': 'true' }, '결과 보기 →')),
      h('span', { class: 'mbti-card-main' },
        h('span', { class: 'mbti-card-code' }, m.code),
        h('span', { class: 'mbti-card-title' },
          h('strong', null, m.name),
          h('span', { class: 'body-sm muted' }, m.line))),
      h('span', { class: 'mbti-mini' }, asArray(m.axes).map(mbtiMiniRow)));
  }
  function openMbti() {
    var m = state.kwData && state.kwData.mbti;
    if (!m || !m.code || asArray(m.axes).length !== 4) return;
    renderMbtiModal(m);
    openOverlay('mbti-modal');
    var close = $('#mbti-modal .ghost-btn');
    if (close) close.focus();
  }
  function renderMbtiModal(m) {
    var body = clear($('#mbti-body'));
    var axes = asArray(m.axes);
    var hero = h('div', { class: 'mbti-hero' },
      h('div', { class: 'mbti-code-big', 'aria-hidden': 'true' }, m.code),
      h('div', { class: 'mbti-hero-text' },
        h('h3', { class: 'mbti-name' }, m.name),
        h('p', { class: 'mbti-line' }, m.line),
        h('span', { class: 'body-sm muted' }, '이 기간 첫 요청 ' + fmtNum(m.based_on) + '개 기준')));

    var chart = h('div', { class: 'mbti-chart', role: 'group', 'aria-label': '네 가지 선호 그래프' }, axes.map(function (a) {
      var info = MBTI_AXES[a.key] || {};
      var sp = mbtiSplit(a), leftWin = a.winner === a.left;
      return h('div', { class: 'mbti-axis' },
        h('div', { class: 'mbti-axis-head' },
          h('span', { class: 'mbti-pole' + (leftWin ? ' is-win' : '') },
            h('b', null, a.left),
            h('span', { class: 'mbti-pole-name' }, info.leftName || ''),
            h('span', { class: 'mbti-pct mono' }, sp[0] + '%')),
          h('span', { class: 'mbti-dim body-sm muted' }, (info.title || a.title || '') + (mbtiClose(sp) ? ' · 거의 반반' : '')),
          h('span', { class: 'mbti-pole is-right' + (!leftWin ? ' is-win' : '') },
            h('span', { class: 'mbti-pct mono' }, sp[1] + '%'),
            h('span', { class: 'mbti-pole-name' }, info.rightName || ''),
            h('b', null, a.right))),
        h('div', { class: 'mbti-bar', role: 'img', 'aria-label': a.left + ' ' + sp[0] + '%, ' + a.right + ' ' + sp[1] + '%' },
          h('span', { class: 'mbti-bar-fill is-left' + (leftWin ? ' is-win' : ''), style: { width: sp[0] + '%' } }),
          h('span', { class: 'mbti-bar-fill is-right' + (!leftWin ? ' is-win' : ''), style: { width: sp[1] + '%' } }),
          h('span', { class: 'mbti-bar-mid', 'aria-hidden': 'true' })));
    }));

    var evidence = h('div', { class: 'mbti-ev-grid' }, axes.map(function (a) {
      var info = MBTI_AXES[a.key] || {}, leftWin = a.winner === a.left;
      var facts = mbtiFacts(a.evidence).map(function (f) { return h('span', { class: 'mbti-fact' }, f); });
      return h('article', { class: 'mbti-ev' },
        h('div', { class: 'mbti-ev-head' },
          h('span', { class: 'mbti-badge' }, a.winner),
          h('div', null,
            h('strong', null, leftWin ? info.leftName : info.rightName),
            h('span', { class: 'body-sm muted' }, info.title || a.title || ''))),
        h('p', { class: 'mbti-ev-desc' }, leftWin ? info.leftDesc : info.rightDesc),
        facts.length ? h('div', { class: 'mbti-facts' }, facts) : null,
        a.hint ? h('p', { class: 'mbti-hint' }, a.hint) : null);
    }));

    body.appendChild(hero);
    body.appendChild(h('section', { class: 'mbti-section', 'aria-label': '네 가지 선호' },
      h('h3', { class: 'mbti-section-title' }, '네 가지 선호'), chart));
    body.appendChild(h('section', { class: 'mbti-section', 'aria-label': '이렇게 본 이유' },
      h('h3', { class: 'mbti-section-title' }, '왜 이렇게 봤나요'), evidence));
    body.appendChild(h('p', { class: 'mbti-note body-sm muted' },
      '심리 검사가 아니라, 이 기간의 AI 사용 기록으로 본 재미용 결과예요.'));
  }

  function openTopic(key) {
    if (state.kwView !== 'topics' || state.kwArea) setKwView('topics');
    if (state.kwSel !== key) selectKeyword(key);
  }

  function kwProgress(d) {
    var done = Number(d.labelled) || 0, all = Number(d.task_requests) || 0;
    if (!d.llm || (done >= all && !d.working)) return null;
    var pctDone = all ? Math.min(100, done / all * 100) : 0;
    return h('div', { class: 'stack-xs', role: 'status' },
      h('span', { class: 'body-sm muted' }, done < all ? 'AI가 요청을 읽는 중: ' + fmtNum(done) + ' / ' + fmtNum(all) + '개' : 'AI가 주제를 묶는 중…'),
      done < all ? h('div', { class: 'kw-progress' }, h('span', { style: { width: pctDone.toFixed(1) + '%' } })) : null);
  }
  function kwColor(it) { return state.kwView === 'tasks' ? it.key : it.area || ''; }
  function renderKeywords(d) {
    d = state.kwData = d || {};
    renderHeader();
    syncKwMode();
    var view = state.kwView, topics = view === 'topics';
    if (state.kwArea && !asArray(d.topics).some(function (t) { return t.area === state.kwArea; })) state.kwArea = '';
    var items = kwItems(d, view);
    var ex = d.excluded || {};
    var counted = view === 'words' ? (Number(d.requests) || 0) : (Number(d.task_requests) || 0);
    var skipped = [];
    if (ex.automated) skipped.push('자동 실행 ' + fmtNum(ex.automated) + '개');
    if (ex.child) skipped.push('하위 작업 ' + fmtNum(ex.child) + '개');
    if (ex.no_text) skipped.push('글이 없는 세션 ' + fmtNum(ex.no_text) + '개');
    $('#kw-note').textContent = '세션마다 저장된 첫 요청 ' + fmtNum(counted) + '개를 셌습니다. 이후 대화는 저장되지 않아 빠집니다.' +
      (skipped.length ? ' 제외: ' + skipped.join(', ') + '.' : '');
    var body = clear($('#kw-body'));
    body.setAttribute('aria-busy', 'false');
    var progress = kwProgress(d);
    if (progress) body.appendChild(progress);
    if (!items.length) {
      $('#kw-detail').hidden = true;
      body.appendChild(empty(topics
        ? (d.llm ? (progress ? '잠시 뒤 주제가 나타납니다.' : '이 기간에 묶을 주제가 없습니다.') : '주제는 AI 연결을 켜야 만들어집니다. 설정에서 LLM 요약을 켜 주세요. 단어와 작업 종류는 지금도 볼 수 있습니다.')
        : view === 'tasks' ? '이 기간에 분류할 요청이 없습니다.' : '이 기간에 셀 수 있는 단어가 없습니다.'));
      return;
    }
    if (state.kwSel && !items.some(function (it) { return it.key === state.kwSel; })) state.kwSel = '';
    var map = h('div', { class: 'kw-map', role: 'group', 'aria-label': { topics: '주제', words: '단어', tasks: '작업 종류' }[view] + ' 지도, 칸이 넓을수록 많이 나왔습니다' });
    var list = h('ol', { class: 'kw-list', 'aria-label': '순위' });
    // On narrow screens a long list would push the detail far below the map.
    var narrow = typeof window !== 'undefined' && window.matchMedia && window.matchMedia('(max-width: 1023px)').matches;
    var listMax = narrow && !state.kwListAll ? 10 : items.length;
    items.forEach(function (it, i) {
      if (i >= listMax && it.key !== state.kwSel) return;
      list.appendChild(h('li', null, h('button', {
        class: 'kw-row kw-c-' + kwColor(it), type: 'button', 'data-key': it.key, 'aria-pressed': String(it.key === state.kwSel),
        onclick: function () { selectKeyword(it.key); }
      },
        h('span', { class: 'kw-rank mono' }, String(i + 1)),
        h('span', { class: 'kw-name' }, it.label || it.key),
        h('span', { class: 'kw-count mono' }, fmtNum(it.count) + '회'),
        h('span', { class: 'kw-gap body-sm muted' }, (topics ? it.area_label + ' · ' : '') + gapPhrase(it)))));
    });
    var foot = null;
    if (topics) {
      foot = h('div', { class: 'row between wrap gap-sm' },
        state.kwArea ? h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { setKwArea(''); } }, '전체 분야로') : h('span', { class: 'body-sm muted' }, '분야 이름을 누르면 그 분야만 크게 봅니다. 막대는 기간 안의 흐름입니다.'),
        d.llm ? h('button', { class: 'btn btn-sm', type: 'button', disabled: d.working ? '' : null, onclick: regroupTopics }, '주제 다시 묶기') : null);
    } else if (view === 'words') {
      var seen = {};
      items.slice(0, kwTileLimit()).forEach(function (it) { if (it.area) seen[it.area] = true; });
      var areas = asArray(d.areas).filter(function (a) { return seen[a.key]; });
      foot = h('div', { class: 'stack-xs' },
        areas.length ? h('div', { class: 'kw-legend', 'aria-label': '색은 그 단어를 가장 많이 쓴 분야' }, areas.map(function (a) { return h('span', { class: 'kw-c-' + a.key }, a.label); })) : null,
        items.length > kwTileLimit() ? h('p', { class: 'body-sm muted' }, '지도에는 상위 ' + kwTileLimit() + '개만 그립니다. 나머지는 순위 목록에 있습니다.') : null);
    }
    body.appendChild(h('div', { class: 'kw-layout' },
      h('div', { class: 'kw-chart' }, map, foot),
      h('div', { class: 'kw-list-wrap' }, list,
        items.length > listMax ? h('button', { class: 'btn btn-sm kw-more', type: 'button', onclick: function () { state.kwListAll = true; renderKeywords(state.kwData); } },
          '전체 ' + items.length + '개 보기') : null)));
    state.kwWidth = 0;
    drawMap();
    watchMapWidth(map);
    renderKwDetail();
  }
  function regroupTopics() {
    if (!window.confirm('주제 이름과 묶음을 처음부터 다시 만들까요? 몇 분 걸립니다.')) return;
    api('POST', '/keywords/regroup').then(function () {
      toast('주제를 다시 묶는 중입니다');
      state.kwStory = null;
      state.kwSel = '';
      loadKeywords(true);
      state.kwPoll = setTimeout(function () { if (kwVisible()) loadKeywords(true, true); }, 5000);
    }).catch(function (e) { if (!isAuthError(e)) toast('다시 묶지 못했습니다: ' + e.message, true); });
  }
  /** Lays the map out for the current width (again when it changes). */
  function drawMap() {
    var box = $('#kw-body .kw-map');
    if (!box || !state.kwData) return;
    var width = Math.floor(box.clientWidth || 0);
    if (!width || width === state.kwWidth) return;
    state.kwWidth = width;
    var mobile = width < 560;
    clear(box);
    var items = kwItems(state.kwData, state.kwView);
    var height;
    if (state.kwView === 'topics' && !state.kwArea) {
      var areaCount = {}, total = items.reduce(function (n, t) { areaCount[t.area] = 1; return n + t.count; }, 0);
      height = mobile ? Math.round(width * 3 + Object.keys(areaCount).length * 28) : Math.round(Math.min(960, Math.max(560, width * 0.95)));
      // A topic gets its own tile when the tile is big enough to read.
      var perRequest = width * (height - Object.keys(areaCount).length * 28 / (mobile ? 1 : 2.5)) / total;
      var groups = topicSections(items, items.filter(function (t) { return !t.rest && t.count * perRequest >= 2300; }).length);
      packSections(groups, width, height, mobile ? 1 : width < 860 ? 2 : 3, 28).forEach(function (s) {
        var g = s.group;
        box.appendChild(h('button', {
          class: 'kw-section kw-c-' + g.key, type: 'button', title: g.label + '만 크게 보기',
          style: { left: s.x.toFixed(1) + 'px', top: (s.y - 28).toFixed(1) + 'px', width: Math.max(0, s.w - 4).toFixed(1) + 'px' },
          onclick: function () { setKwArea(g.key); }
        }, h('span', null, g.label), h('span', { class: 'mono' }, fmtNum(g.count))));
        var tiles = g.topics.slice();
        if (g.rest.length) {
          tiles.push({ key: '', label: '그 밖 ' + g.rest.length + '개', count: g.rest.reduce(function (n, t) { return n + t.count; }, 0), rest: true, area: g.key, more: true });
        }
        packTiles(tiles, s.x, s.y, s.w, s.h).forEach(function (t) { box.appendChild(mapTile(t)); });
      });
    } else {
      height = Math.round(mobile ? width * 1.25 : Math.min(620, Math.max(360, width * 0.62)));
      packTiles(items.slice(0, kwTileLimit()), 0, 0, width, height).forEach(function (t) { box.appendChild(mapTile(t)); });
    }
    box.style.setProperty('height', height + 'px');
  }
  function mapTile(t) {
    var it = t.item, name = it.label || it.key, countText = fmtNum(it.count) + '회';
    var w = Math.max(1, t.w - 4), hh = Math.max(1, t.h - 4);
    var fit = tileLabel(name, countText, w, hh);
    var desc = it.more ? name + ', ' + countText + ', 눌러서 펼치기' : name + ', ' + countText + ', ' + gapPhrase(it);
    var btn = h('button', {
      class: 'kw-tile kw-c-' + kwColor(it) + (it.rest ? ' is-rest' : '') + (fit.mode === 'row' ? ' is-row' : fit.mode === 'name' ? ' is-name' : ''), type: 'button',
      'aria-label': desc, title: desc,
      style: { left: t.x.toFixed(1) + 'px', top: t.y.toFixed(1) + 'px', width: w.toFixed(1) + 'px', height: hh.toFixed(1) + 'px' },
      onclick: function () { if (it.more) setKwArea(it.area); else selectKeyword(it.key); }
    });
    if (!it.more) { btn.dataset.key = it.key; btn.setAttribute('aria-pressed', String(it.key === state.kwSel)); }
    if (fit.mode === 'none') return btn;
    fit.lines.forEach(function (line) { btn.appendChild(h('span', { class: 'kw-t-name', 'aria-hidden': 'true', style: { 'font-size': fit.fs + 'px' } }, line)); });
    if (fit.mode !== 'name') btn.appendChild(h('span', { class: 'kw-t-count', 'aria-hidden': 'true', style: { 'font-size': fit.cfs + 'px' } }, countText));
    var trend = asArray(it.trend), used = fit.lines.length * fit.fs * 1.2 + (fit.cfs || 0) * 1.5 + 14, room = hh - used;
    if (fit.mode === 'full' && w >= 90 && room >= 22 && trend.length) {
      var top = Math.max.apply(null, trend.concat(1)), sh = Math.min(room - 6, hh * 0.35, 64);
      btn.appendChild(h('span', { class: 'kw-spark', 'aria-hidden': 'true', style: { height: sh.toFixed(0) + 'px' } },
        trend.map(function (n) { return h('i', { style: { height: (n / top * 100).toFixed(0) + '%' } }); })));
    }
    return btn;
  }
  function watchMapWidth(box) {
    if (typeof ResizeObserver === 'undefined') return;
    if (state.kwObserver) state.kwObserver.disconnect();
    var raf = 0;
    state.kwObserver = new ResizeObserver(function () {
      cancelAnimationFrame(raf);
      raf = requestAnimationFrame(drawMap);
    });
    state.kwObserver.observe(box);
  }
  function selectKeyword(key) {
    state.kwSel = state.kwSel === key ? '' : key;
    $all('#analytics-words [data-key]').forEach(function (el) { el.setAttribute('aria-pressed', String(el.dataset.key === state.kwSel)); });
    renderKwDetail();
    var detail = $('#kw-detail');
    if (state.kwSel && !detail.hidden && detail.scrollIntoView) detail.scrollIntoView({ block: 'nearest' });
  }
  function renderKwDetail() {
    var box = clear($('#kw-detail'));
    var d = state.kwData || {};
    var tasks = state.kwView !== 'words';
    var items = kwItems(d, state.kwView);
    var idx = -1;
    items.forEach(function (it, i) { if (it.key === state.kwSel) idx = i; });
    if (idx < 0) { box.hidden = true; return; }
    var it = items[idx];
    box.hidden = false;
    var name = it.label || it.key;
    function stat(label, value) { return h('div', { class: 'kw-stat' }, h('dt', { class: 'body-sm muted' }, label), h('dd', null, value)); }
    box.appendChild(h('div', { class: 'row between wrap gap-sm' },
      h('div', { class: 'stack-xs' },
        it.area_label ? h('span', { class: 'kw-tag kw-c-' + it.area }, it.area_label) : null,
        h('h3', { class: 'title-lg' }, (idx + 1) + '위 · ' + name)),
      h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { selectKeyword(it.key); } }, icon('close'), '닫기')));
    if (it.detail) box.appendChild(h('p', { class: 'kw-lead' }, it.detail));
    box.appendChild(h('dl', { class: 'kw-stats' },
      stat(tasks ? '요청 횟수' : '나온 횟수', fmtNum(it.count) + '회'),
      stat('나온 요청 수', fmtNum(it.requests) + '개'),
      stat('활동한 날', fmtNum(it.active_days) + '일'),
      stat('처음', it.first_ts ? dayOf(it.first_ts).replace(/-/g, '.') : '-'),
      stat('마지막', it.last_ts ? dayOf(it.last_ts).replace(/-/g, '.') : '-'),
      stat('평균 간격', gapPhrase(it)),
      stat('가장 긴 공백', longestGapText(it))));
    box.appendChild(gapStrip(it, d));
    var kinds = asArray(it.kinds);
    if (kinds.length) {
      box.appendChild(h('div', { class: 'stack-sm' },
        h('h4', { class: 'body-sm muted' }, '이 주제에서 주로 시킨 일'),
        h('div', { class: 'row wrap gap-xs' }, kinds.map(function (k) { return h('span', { class: 'chip' }, k.label + ' ' + fmtNum(k.count) + '회'); }))));
    }
    var words = asArray(it.top_words);
    if (tasks && words.length) {
      box.appendChild(h('div', { class: 'stack-sm' },
        h('h4', { class: 'body-sm muted' }, state.kwView === 'topics' ? '이 주제에서 많이 쓴 단어' : '이 작업에서 많이 쓴 단어'),
        h('div', { class: 'row wrap gap-xs' }, words.map(function (w) { return h('span', { class: 'chip' }, w); }))));
    }
    var examples = asArray(it.examples).slice(0, 5);
    box.appendChild(h('h4', { class: 'body-sm muted' }, '최근 요청' + (examples.length ? ' ' + examples.length + '개' : '')));
    if (!examples.length) box.appendChild(h('p', { class: 'body-sm muted' }, '보여 줄 예문이 없습니다.'));
    else box.appendChild(h('ul', { class: 'kw-examples' }, examples.map(function (ex) {
      var day = ex.ts ? dayOf(ex.ts) : '';
      return h('li', { class: 'kw-example' },
        h('div', { class: 'row between wrap gap-xs' },
          h('span', { class: 'mono muted' }, [day ? day.replace(/-/g, '.') + ' ' + fmtTime(ex.ts) : '', ex.agent ? agentLabel(ex.agent) : '', ex.project || ''].filter(Boolean).join(' · ')),
          day ? h('button', { class: 'btn btn-xs', type: 'button', onclick: function () { openJournal({ date: day, agent: ex.agent || '' }); } }, '일지로') : null),
        h('p', { class: 'kw-ex-text' }, ex.text || ''));
    })));
  }
  /** The selected period as a bar, with a dot at every mention. */
  function gapStrip(it, d) {
    var times = asArray(it.times).map(Number).filter(function (t) { return t > 0; });
    var from = Number(d.from_ts) || (times.length ? times[0] : 0);
    var to = Number(d.to_ts) || (times.length ? times[times.length - 1] + 1 : 0);
    var span = Math.max(1, to - from);
    var label = '선택 기간 안에서 언급한 때 ' + times.length + '번' + (times.length ? ', 처음 ' + dayOf(times[0]).replace(/-/g, '.') + ', 마지막 ' + dayOf(times[times.length - 1]).replace(/-/g, '.') : '');
    var bar = h('div', { class: 'kw-strip', role: 'img', 'aria-label': label, title: label });
    times.forEach(function (t) {
      var pos = Math.min(100, Math.max(0, (t - from) / span * 100));
      bar.appendChild(h('span', { class: 'kw-dot', style: { left: pos.toFixed(2) + '%' } }));
    });
    return h('div', { class: 'stack-xs' },
      h('h4', { class: 'body-sm muted' }, '언급한 때 (선 하나가 요청 하나)'),
      bar,
      h('div', { class: 'row between mono muted' },
        h('span', null, from ? dayOf(from).replace(/-/g, '.') : ''),
        h('span', null, to ? dayOf(Math.max(from, to - 1)).replace(/-/g, '.') : '')));
  }

  // ---------------------------------------------------------------- server LOG
  function fmtLogTime(iso) {
    if (!iso) return '-';
    var d = new Date(iso);
    if (isNaN(d.getTime())) return String(iso);
    return safeTZ(function (z) {
      return d.toLocaleString('sv-SE', { timeZone: z, month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
    });
  }
  function loadLogs() {
    clearInterval(state.logTimer);
    if ($('#log-auto').checked && state.tab === 'analytics' && logsVisible()) state.logTimer = setInterval(loadLogs, 5000);
    var seq = ++state.logSeq;
    return api('GET', '/logs' + qs({ level: state.logLevel, event: $('#log-event').value, q: $('#log-q').value.trim(), limit: 200 })).then(function (r) {
      if (seq !== state.logSeq) return;
      renderLogs(r || {});
    }).catch(function (e) { if (!isAuthError(e)) toast('로그 조회 실패: ' + e.message, true); });
  }
  function renderLogs(r) {
    var levels = clear($('#log-levels'));
    ['ALL', 'INFO', 'WARN', 'ERROR', 'DEBUG'].forEach(function (level) {
      var count = level === 'ALL' ? r.total_buffered : (r.counts || {})[level];
      levels.appendChild(h('button', { class: 'chip', type: 'button', 'aria-pressed': String((state.logLevel || 'ALL') === level), onclick: function () {
        state.logLevel = level === 'ALL' ? '' : level;
        loadLogs();
      } }, level + ' ' + (count || 0)));
    });
    var rows = [];
    asArray(r.entries).forEach(function (entry) {
      var attrs = entry.attrs || {};
      var key = String(entry.seq);
      var detail = h('tr', { hidden: !state.logOpen[key] }, h('td', { colspan: '5' }, h('pre', null, JSON.stringify(attrs, null, 2))));
      var toggle = function () {
        detail.hidden = !detail.hidden;
        state.logOpen[key] = !detail.hidden;
        row.setAttribute('aria-expanded', String(!detail.hidden));
      };
      var row = h('tr', { class: 'log-row', tabindex: '0', 'aria-expanded': String(!!state.logOpen[key]), onclick: toggle,
        onkeydown: function (e) { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); toggle(); } } },
        h('td', null, entry.seq),
        h('td', { title: entry.time }, fmtLogTime(entry.time)),
        h('td', { class: 'level-' + String(entry.level).replace(/[^A-Z]/g, '') }, entry.level),
        h('td', null, entry.msg),
        h('td', null, Object.keys(attrs).map(function (k) { return k + '=' + (typeof attrs[k] === 'object' ? JSON.stringify(attrs[k]) : String(attrs[k])); }).join(' · ')));
      rows.push(row, detail);
    });
    var box = clear($('#log-table'));
    if (!rows.length) { box.appendChild(empty('조건에 맞는 로그가 없습니다.')); return; }
    box.appendChild(h('table', { class: 'table' },
      h('thead', null, h('tr', null, ['#Seq', '시각', '레벨', '이벤트', '핵심 속성'].map(function (x) { return h('th', null, x); }))),
      h('tbody', null, rows)));
  }

  // ---------------------------------------------------------------- devices / pairing
  function loadDevices(background) {
    var seq = ++state.deviceSeq;
    return api('GET', '/dashboard').then(function (d) {
      if (seq !== state.deviceSeq) return;
      d = d || {};
      renderFleetStrip(d);
      renderFleetAlerts(d.alerts);
      setCollectors(asArray(d.collectors));
      renderDevices(background === true);
    }).catch(function (e) {
      if (!isAuthError(e)) clear($('#device-list')).appendChild(empty('기기 목록을 불러오지 못했습니다: ' + e.message));
    });
  }
  function renderFleetStrip(d) {
    var box = clear($('#device-status'));
    [['online', 'check_circle'], ['delayed', 'hourglass_top'], ['offline', 'cloud_off'], ['error', 'warning'], ['paused', 'pause_circle'], ['pending', 'pending']].forEach(function (x) {
      var n = d[x[0] + '_count'] || 0;
      box.appendChild(kpiCard(STATUS[x[0]].label, x[1], '', [kpiValue(String(n), x[0] === 'error' && n ? 'is-error' : '')]));
    });
    box.appendChild(kpiCard('오늘 총 토큰', 'token', '', [kpiValue(tokenSumLabel(d.today_tokens)), mono(totalTokens(d.today_tokens) ? '비캐시 ' + fmtNum(nonCache(d.today_tokens)) : '텔레메트리 없음')]));
  }

  function refreshAfterCollectorChange() {
    invalidateCache();
    loadCollectors().then(function () {
      if (state.tab !== 'settings') loadTab(state.tab);
    }).catch(function () {});
  }

  function buildCollectorEditor(c, onSaved) {
    var nameIn = h('input', { class: 'control', type: 'text', value: c.name || c.hostname || '', maxlength: '100', placeholder: '인프라 이름', 'aria-label': '인프라 이름' });
    var colorIn = h('input', { type: 'color', value: collectorColor(c.color), 'aria-label': '인프라 색상' });
    var saveBtn = h('button', { class: 'btn btn-primary btn-sm', type: 'button' }, '저장');
    var presets = h('div', { class: 'row wrap gap-xs' }, INFRA_PALETTE.map(function (hex) {
      return h('button', { class: 'color-swatch', type: 'button', title: hex, 'aria-label': '색상 ' + hex, style: { background: hex }, onclick: function () { colorIn.value = hex; } });
    }));
    function submit() {
      var name = nameIn.value.trim();
      if (!name) { toast('인프라 이름을 입력하세요', true); nameIn.focus(); return; }
      saveBtn.disabled = true;
      api('PATCH', '/collectors/' + encodeURIComponent(c.id), { name: name, color: colorIn.value }).then(function (updated) {
        invalidateCache();
        toast('인프라 정보를 저장했습니다');
        if (onSaved) onSaved(updated);
      }).catch(function (e) {
        toast('저장 실패: ' + e.message, true);
      }).then(function () { saveBtn.disabled = false; });
    }
    saveBtn.addEventListener('click', submit);
    nameIn.addEventListener('keydown', function (e) { if (e.key === 'Enter') { e.preventDefault(); submit(); } });
    return h('div', { class: 'editor' }, h('div', { class: 'row gap-sm' }, nameIn, colorIn, saveBtn), presets);
  }

  function collectorAction(method, path, done, fail) {
    api(method, path).then(function () { invalidateCache(); toast(done); loadDevices(); })
      .catch(function (e) { toast(fail + ': ' + e.message, true); });
  }
  function deleteBtn(c) {
    return h('button', { class: 'btn btn-sm btn-danger', type: 'button', onclick: function () {
      if (!confirm(collectorLabel(c) + '을(를) 삭제할까요? 되돌릴 수 없습니다.')) return;
      collectorAction('DELETE', '/collectors/' + encodeURIComponent(c.id), '삭제했습니다', '삭제 실패');
    } }, '삭제');
  }

  function deviceCard(c) {
    var tokenBox = h('div', { class: 'stack-sm', hidden: true });
    var editBox = h('div', { hidden: true }, buildCollectorEditor(c, function () {
      editBox.hidden = true;
      loadDevices();
    }));
    function rotate() {
      if (!confirm(collectorLabel(c) + '의 토큰을 재발급할까요? 기존 토큰은 즉시 무효화됩니다.')) return;
      api('POST', '/collectors/' + encodeURIComponent(c.id) + '/rotate').then(function (r) {
        append(clear(tokenBox), [
          h('p', { class: 'body-sm accent-error' }, '새 토큰은 지금 한 번만 표시됩니다. 엣지 설정에 반영하세요.'),
          h('div', { class: 'cmd' }, h('span', { class: 'secret' }, r.token), h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { copyText(r.token); } }, '토큰 복사'))
        ]);
        tokenBox.hidden = false;
      }).catch(function (e) { toast('재발급 실패: ' + e.message, true); });
    }
    function revoke() {
      if (!confirm(collectorLabel(c) + '을(를) 폐기할까요? 이 기기는 더 이상 수집 데이터를 보낼 수 없습니다.')) return;
      collectorAction('POST', '/collectors/' + encodeURIComponent(c.id) + '/revoke', '폐기했습니다', '폐기 실패');
    }
    var outboxLimit = outboxThreshold();
    var agents = asArray(c.active_agents);
    return h('article', { class: 'device-card', style: { '--infra': collectorColor(c.color) } },
      h('div', { class: 'row between wrap gap-sm' },
        h('div', { class: 'row gap-sm min0' },
          h('span', { class: 'dot', 'aria-hidden': 'true' }),
          h('strong', { class: 'title-md', title: deviceDisplayName(c) }, deviceDisplayName(c)),
          c.last_ip ? h('span', { class: 'badge-mono' }, c.last_ip) : null),
        c.revoked ? h('span', { class: 'status-badge', style: { '--badge': STATUS.error.color } }, '폐기됨') : statusBadge(c.status, c)),
      h('div', { class: 'mono muted' }, [c.hostname, c.os && osLabel(c.os) + '/' + c.arch, c.collector_version && 'v' + String(c.collector_version).replace(/^v/, '')].filter(Boolean).join(' · ')),
      h('dl', { class: 'kv' },
        h('dt', null, '하트비트'), h('dd', null, fmtAgo(c.last_heartbeat_at)),
        h('dt', null, '마지막 수집'), h('dd', null, fmtAgo(c.last_ingest_at)),
        h('dt', null, '오늘 토큰'), h('dd', null, fmtNum(totalTokens(c.today_tokens)) + ' (비캐시 ' + fmtNum(nonCache(c.today_tokens)) + ')'),
        h('dt', null, 'outbox'), h('dd', { class: outboxHot(c) ? 'accent-error' : null }, (c.outbox_pending || 0) + '건' + (outboxHot(c) ? ' · 경고' : ''))),
      c.last_error ? h('p', { class: 'error-text' }, c.last_error) : null,
      agents.length ? h('div', { class: 'row wrap gap-xs' }, agents.map(agentBadge)) : null,
      editBox,
      tokenBox,
      h('div', { class: 'row wrap gap-xs device-actions' },
        h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { editBox.hidden = !editBox.hidden; } }, '이름·색상 편집'),
        h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { openDrawer(c.id); } }, '런타임 상세'),
        c.revoked ? null : h('button', { class: 'btn btn-sm', type: 'button', onclick: rotate }, '토큰 재발급'),
        c.revoked ? null : h('button', { class: 'btn btn-sm btn-danger', type: 'button', onclick: revoke }, '폐기'),
        deleteBtn(c)));
  }

  function renderDevices(background) {
    var pending = state.collectors.filter(function (c) { return !c.approved && !c.revoked; });
    var registered = state.collectors.filter(function (c) { return c.approved || c.revoked; });

    var pl = $('#pending-list');
    // Keep what the user is typing across background refreshes.
    if (!(background && pl.contains(document.activeElement))) {
      clear(pl);
      if (!pending.length) pl.appendChild(h('p', { class: 'body-sm muted' }, '승인 대기 중인 기기가 없습니다.'));
      pending.forEach(function (c) {
        var nameIn = h('input', { class: 'control grow', type: 'text', value: c.name || c.hostname || '', 'aria-label': '기기 이름', maxlength: '100' });
        var colorIn = h('input', { type: 'color', value: c.color ? collectorColor(c.color) : INFRA_PALETTE[0], 'aria-label': '기기 색상' });
        pl.appendChild(h('div', { class: 'pending-row' },
          h('div', { class: 'row wrap gap-sm' }, h('strong', { class: 'title-md' }, c.hostname || c.id), c.last_ip ? h('span', { class: 'badge-mono' }, c.last_ip) : null),
          h('div', { class: 'mono muted' }, [osLabel(c.os), c.arch, c.collector_version, fmtAgo(c.created_at)].filter(Boolean).join(' · ')),
          h('div', { class: 'row wrap gap-sm' }, nameIn, colorIn,
            h('button', { class: 'btn btn-primary btn-sm', type: 'button', onclick: function () {
              api('POST', '/collectors/' + encodeURIComponent(c.id) + '/approve', { name: nameIn.value.trim(), color: colorIn.value })
                .then(function () { invalidateCache(); toast('승인했습니다'); loadDevices(); })
                .catch(function (e) { toast('승인 실패: ' + e.message, true); });
            } }, '승인'),
            deleteBtn(c))));
      });
    }

    var alerts = $('#fleet-alerts');
    var old = document.getElementById('pending-jump'); // created below, not in the markup
    if (old) old.remove();
    if (pending.length && alerts) {
      alerts.hidden = false;
      alerts.insertBefore(h('button', { id: 'pending-jump', class: 'alert-banner alert-action', type: 'button', onclick: function () {
        var target = $('#pending-list');
        target.scrollIntoView({ behavior: reducedMotion() ? 'auto' : 'smooth', block: 'center' });
        var first = $('input', target);
        if (first) first.focus({ preventScroll: true });
      } }, icon('pending'), '승인 대기 ' + pending.length + '대 — 눌러서 이름·색상을 정하고 승인하세요'), alerts.firstChild);
    }

    var dl = $('#device-list');
    // An open editor or one-time token must survive background polling.
    if (background && ($('.secret', dl) || $all('.editor', dl).some(function (e) { return !e.parentNode.hidden; }))) return;
    clear(dl);
    if (!registered.length) dl.appendChild(empty('등록된 기기가 없습니다. 아래에서 페어링 코드를 발급하세요.'));
    registered.forEach(function (c) { dl.appendChild(deviceCard(c)); });
  }

  function pairCommands(code) {
    var origin = location.origin;
    return [
      ['Linux / macOS', 'curl -fsSL ' + origin + '/install.sh | sh -s -- ' + code],
      ['Windows (PowerShell)', '$env:AGENTLOG_CODE="' + code + '"; irm ' + origin + '/install.ps1 | iex']
    ];
  }

  function issuePairCode(e) {
    if (e) e.preventDefault();
    api('POST', '/pairing/codes', { name: $('#pair-name').value.trim(), color: $('#pair-color').value, auto_approve: $('#pair-auto-approve').checked }).then(function (r) {
      $('#pair-result').hidden = false;
      var codeEl = $('#pair-code');
      codeEl.textContent = r.code;
      codeEl.classList.remove('expired');
      var cmds = clear($('#pair-cmds'));
      pairCommands(r.code).forEach(function (c) {
        cmds.appendChild(h('div', { class: 'cmd' },
          h('span', { class: 'label-md' }, c[0]),
          h('code', null, c[1]),
          h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { copyText(c[1]); } }, '복사')));
      });
      clearInterval(state.pairTimer);
      function poll() {
        if (state.tab === 'devices') loadDevices(true);
      }
      var tick = function () {
        var left = Math.floor(r.expires_at - Date.now() / 1000);
        var cd = $('#pair-countdown');
        if (left <= 0) {
          cd.textContent = '만료됨';
          codeEl.classList.add('expired');
          clearInterval(state.pairTimer);
          poll();
          return;
        }
        cd.textContent = Math.floor(left / 60) + ':' + pad2(left % 60);
        if (left % 10 === 0) poll(); // pick up new pending collectors
      };
      tick();
      state.pairTimer = setInterval(tick, 1000);
    }).catch(function (e) { toast('코드 발급 실패: ' + e.message, true); });
  }

  var drawerSeq = 0;
  function openDrawer(id) {
    var body = clear($('#drawer-body'));
    var seq = ++drawerSeq;
    body.appendChild(h('p', { class: 'muted' }, '불러오는 중…'));
    $('#drawer-title').textContent = '기기 상세';
    openOverlay('drawer');
    $('#drawer .ghost-btn').focus();
    api('GET', '/collectors/' + encodeURIComponent(id)).then(function (c) {
      if (seq !== drawerSeq) return;
      c = (c && c.collector) || c;
      $('#drawer-title').textContent = collectorLabel(c);
      var dot = $('#drawer-dot');
      dot.style.setProperty('--infra', collectorColor(c.color));
      clear(body);
      body.appendChild(h('div', { class: 'row wrap gap-sm' },
        infraTag(collectorLabel(c), c.color, c.last_ip),
        statusBadge(c.status, c),
        c.paused ? h('span', { class: 'status-badge', style: { '--badge': STATUS.paused.color } }, '일시중지') : null));
      body.appendChild(h('dl', { class: 'kv' },
        h('dt', null, 'ID'), h('dd', null, c.id),
        h('dt', null, '최근 IP'), h('dd', null, c.last_ip || '-'),
        h('dt', null, '호스트'), h('dd', null, c.hostname || '-'),
        h('dt', null, 'OS / Arch'), h('dd', null, (osLabel(c.os) || '-') + ' / ' + (c.arch || '-')),
        h('dt', null, '버전'), h('dd', null, c.collector_version || '-'),
        h('dt', null, '등록'), h('dd', null, fmtDateTime(c.created_at)),
        h('dt', null, '하트비트'), h('dd', null, fmtAgo(c.last_heartbeat_at))));
      if (c.last_error) body.appendChild(h('p', { class: 'error-text' }, c.last_error));
      body.appendChild(section('인프라 이름·색상 변경', buildCollectorEditor(c, function () {
        openDrawer(c.id);
        refreshAfterCollectorChange();
      })));
      var rts = c.runtimes || {};
      var names = RUNTIMES.slice();
      Object.keys(rts).forEach(function (k) { if (names.indexOf(k) < 0) names.push(k); });
      body.appendChild(section('런타임', names.map(function (n) {
        var r = rts[n];
        var badge = !r ? ['보고 없음', 'var(--outline)']
          : !r.installed ? ['미설치', STATUS.offline.color]
          : r.parse_errors > 0 || r.last_error ? ['파싱 오류 ' + (r.parse_errors || 0), STATUS.error.color]
          : ['정상', STATUS.online.color];
        return h('div', { class: 'runtime-card ' + agClass(n) },
          h('div', { class: 'row between gap-sm' }, h('strong', { class: 'title-md' }, n), h('span', { class: 'status-badge', style: { '--badge': badge[1] } }, badge[0])),
          r ? h('div', { class: 'mono muted' }, '세션 ' + (r.session_count || 0) + (r.mode ? ' · 모드 ' + r.mode : '')) : null,
          r && r.last_error ? h('div', { class: 'error-text' }, r.last_error) : null);
      })));
    }).catch(function (e) {
      if (seq === drawerSeq) clear(body).appendChild(h('p', { class: 'error-text' }, '불러오기 실패: ' + e.message));
    });
  }

  // ---------------------------------------------------------------- settings
  function loadSettings() {
    return api('GET', '/settings').then(function (s) { state.settings = s || {}; return state.settings; });
  }

  function loadSettingsForm() {
    var f = $('#settings-form');
    loadSettings().then(function (s) {
      var llm = s.llm || {};
      f.timezone.value = s.timezone || 'Asia/Seoul';
      f.idle_gap_minutes.value = s.idle_gap_minutes || 15;
      f.delayed_threshold_sec.value = s.delayed_threshold_sec || 120;
      f.offline_threshold_sec.value = s.offline_threshold_sec || 600;
      f.outbox_alert_threshold.value = s.outbox_alert_threshold == null ? 20 : s.outbox_alert_threshold;
      if (f.error_rate_alert_pct) f.error_rate_alert_pct.value = s.error_rate_alert_pct == null ? 10 : s.error_rate_alert_pct;
      f.llm_enabled.checked = !!llm.enabled;
      f.llm_base_url.value = llm.base_url || '';
      f.llm_api_key.value = '';
      $('#llm-key-hint').textContent = llm.has_api_key ? '저장된 키가 있습니다. 비워두면 기존 키를 유지합니다.' : '저장된 키가 없습니다.';
      f.llm_model.value = llm.model || '';
      f.llm_schedule.value = llm.schedule || 'hourly';
      f.llm_include_snippets.checked = llm.include_snippets !== false;
      f.llm_custom_prompt.value = llm.custom_prompt || '';
      renderLLMMeta(s);
    }).catch(function (e) { $('#settings-status').textContent = '설정을 불러오지 못했습니다: ' + e.message; });
  }
  function renderLLMMeta(s) {
    var box = $('#llm-meta');
    if (!box) return;
    var llm = (s && s.llm) || {};
    var usage = (s && s.llm_usage) || {};
    clear(box);
    box.appendChild(h('p', { class: 'body-sm' }, '모델 ' + (llm.model || '미설정') + (llm.base_url ? ' · ' + llm.base_url : '')));
    box.appendChild(h('p', { class: 'body-sm muted' }, 'LLM 사용량 ' + (usage.calls || 0) + '회 · 입력 ' + fmtCount(usage.prompt_tokens || 0) + ' · 출력 ' + fmtCount(usage.completion_tokens || 0) + (asArray(usage.models).length ? ' · ' + usage.models.join(', ') : '')));
    var preview = $('#llm-default-prompt');
    if (preview) {
      preview.value = s.default_prompt || '';
      preview.parentNode.hidden = !!(llm.custom_prompt && String(llm.custom_prompt).trim());
    }
  }
  function testLLM() {
    var out = $('#llm-test-result');
    var btn = $('#llm-test');
    if (btn) btn.disabled = true;
    if (out) out.textContent = '연결 확인 중…';
    api('POST', '/llm/test', {}).then(function (r) {
      if (btn) btn.disabled = false;
      if (out) out.textContent = (r && r.ok ? '성공' : '실패') + (r && r.message ? ': ' + r.message : '') + (r && r.model ? ' · ' + r.model : '') + (r && r.latency_ms != null ? ' · ' + r.latency_ms + 'ms' : '');
      loadSettingsForm();
    }).catch(function (e) {
      if (btn) btn.disabled = false;
      if (out) out.textContent = '실패: ' + e.message;
    });
  }

  function saveSettings(e) {
    e.preventDefault();
    var f = e.target;
    var body = {
      timezone: f.timezone.value.trim(),
      idle_gap_minutes: parseInt(f.idle_gap_minutes.value, 10),
      delayed_threshold_sec: parseInt(f.delayed_threshold_sec.value, 10),
      offline_threshold_sec: parseInt(f.offline_threshold_sec.value, 10),
      outbox_alert_threshold: parseInt(f.outbox_alert_threshold.value, 10),
      error_rate_alert_pct: f.error_rate_alert_pct ? parseFloat(f.error_rate_alert_pct.value) : 10,
      llm: {
        enabled: f.llm_enabled.checked,
        base_url: f.llm_base_url.value.trim(),
        has_api_key: !!(state.settings && state.settings.llm && state.settings.llm.has_api_key),
        model: f.llm_model.value.trim(),
        schedule: f.llm_schedule.value,
        custom_prompt: f.llm_custom_prompt.value,
        include_snippets: f.llm_include_snippets.checked
      }
    };
    var key = f.llm_api_key.value.trim();
    if (key) body.llm.api_key = key; // empty → server keeps the existing key
    if (body.offline_threshold_sec <= body.delayed_threshold_sec) {
      $('#settings-status').textContent = '오프라인 임계값은 지연 임계값보다 커야 합니다.';
      return;
    }
    $('#settings-status').textContent = '저장 중…';
    api('PUT', '/settings', body).then(function (s) {
      invalidateCache();
      if (s && typeof s === 'object' && s.timezone) state.settings = s;
      initGap();
      $('#settings-status').textContent = '저장했습니다.';
      toast('설정을 저장했습니다');
      loadSettingsForm();
    }).catch(function (err) { $('#settings-status').textContent = '저장 실패: ' + err.message; });
  }

  // ---------------------------------------------------------------- admin password
  function renderPasswordCard() {
    var a = state.auth || {};
    var form = $('#password-form'), off = $('#pw-disabled'), badge = $('#pw-source');
    if (a.mode !== 'password') {
      form.hidden = true;
      badge.hidden = true;
      off.hidden = false;
      off.textContent = a.mode === 'proxy_header'
        ? '현재 인증 모드는 리버스 프록시 헤더(proxy_header)입니다. 인증은 프록시/SSO에서 관리되므로 이 화면에서 비밀번호를 변경할 수 없습니다.'
        : '현재 인증 모드는 none(인증 없음)입니다. 비밀번호 변경이 비활성화되어 있습니다. 외부에 노출된다면 AGENTLOG_AUTH_MODE=password 사용을 권장합니다.';
      return;
    }
    off.hidden = true;
    form.hidden = false;
    var src = a.password_source;
    var info = src === 'db' ? { text: '웹 UI 설정 비밀번호 사용 중', color: STATUS.online.color }
      : src === 'env' ? { text: '초기 환경변수 비밀번호 사용 중 — 변경 권장', color: STATUS.delayed.color }
      : src === 'none' ? { text: '설정된 비밀번호 없음', color: STATUS.error.color }
      : null;
    badge.hidden = !info;
    if (info) {
      badge.textContent = info.text;
      badge.style.setProperty('--badge', info.color);
    }
  }

  function refreshAuthStatus() {
    return api('GET', '/auth/status').then(function (s) {
      if (s) state.auth = s;
      syncLogoutButton();
      renderPasswordCard();
    }).catch(function () { renderPasswordCard(); });
  }

  function changePassword(e) {
    e.preventDefault();
    var cur = $('#pw-current'), nw = $('#pw-new'), cf = $('#pw-confirm');
    var err = $('#pw-error'), ok = $('#pw-success'), btn = $('#pw-submit');
    err.hidden = true; ok.hidden = true;
    var fail = function (msg, el) { err.textContent = msg; err.hidden = false; if (el) el.focus(); };
    if (!cur.value) return fail('현재 비밀번호를 입력하세요.', cur);
    if (!nw.value) return fail('새 비밀번호를 입력하세요.', nw);
    if (nw.value.length < 8) return fail('새 비밀번호는 8자 이상이어야 합니다.', nw);
    if (!cf.value) return fail('새 비밀번호 확인을 입력하세요.', cf);
    if (nw.value !== cf.value) return fail('새 비밀번호와 확인이 일치하지 않습니다.', cf);
    if (nw.value === cur.value) return fail('새 비밀번호가 현재 비밀번호와 같습니다.', nw);
    btn.disabled = true;
    api('POST', '/auth/password', { current_password: cur.value, new_password: nw.value }).then(function () {
      cur.value = ''; nw.value = ''; cf.value = '';
      var msg = '비밀번호가 변경되었습니다. 다른 기기의 세션은 만료되었습니다.';
      ok.textContent = msg;
      ok.hidden = false;
      toast(msg);
      return refreshAuthStatus();
    }).catch(function (ex) {
      fail(ex.status === 401 ? (ex.message && ex.message.indexOf('HTTP') !== 0 ? ex.message : '현재 비밀번호가 올바르지 않습니다.')
        : (ex.message || '비밀번호 변경에 실패했습니다.'));
    }).then(function () { btn.disabled = false; });
  }

  // ---------------------------------------------------------------- refresh
  function refreshCurrent() {
    invalidateCache();
    loadCollectors().catch(function () {});
    if (state.tab === 'calendar') { loadCalendar(true); renderMiniCalendar(); }
    else if (state.tab === 'journal') { loadActivity(true); loadJournal(true); }
    else if (state.tab === 'timeline') { loadTimeline(true); renderMiniCalendar(); }
    else if (state.tab === 'projects') { loadProjects(true); renderMiniCalendar(); }
    else if (state.tab === 'analytics') loadAnalyticsPanel(true);
    else loadTab(state.tab);
  }

  // ---------------------------------------------------------------- wiring
  var debounceTimer = null;
  function debounced(fn, ms) { clearTimeout(debounceTimer); debounceTimer = setTimeout(fn, ms); }
  function initGap() {
    var gap = Math.min(60, Math.max(5, (state.settings && state.settings.idle_gap_minutes) || 15));
    $('#cal-gap').value = gap;
    $('#cal-gap-out').textContent = $('#cal-gap').value + '분';
  }

  function onAction(act, el) {
    if (act === 'refresh') refreshCurrent();
    else if (act === 'journal-copy') copyText(journalMarkdown());
    else if (act === 'journal-export') journalExport();
    else if (act === 'journal-export-csv') journalQuickExport('csv', el);
    else if (act === 'journal-export-xlsx') journalQuickExport('xlsx', el);
    else if (act === 'open-export') openExportModal({ preset: '7d' });
    else if (act === 'open-export-current') exportCurrent();
    else if (act === 'open-export-journal') exportCurrent('journal');
    else if (act === 'open-export-bi') exportCurrent('analytics');
  }

  function on(sel, ev, fn) { var el = $(sel); if (el) el.addEventListener(ev, fn); }

  /** Single-key shortcuts outside text fields and dialogs. */
  function shortcut(e) {
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    var t = e.target;
    if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) return;
    var dialogOpen = ['login-modal', 'export-modal', 'block-modal', 'drawer'].some(function (id) { return !$('#' + id).hidden; });
    if (dialogOpen) return;
    var k = e.key;
    if (k === 'ArrowLeft' || k === 'ArrowRight') {
      if (t && t.closest && t.closest('.segmented, .week-scroll, .gantt, .activity-strip, .scroll-x')) return;
      e.preventDefault();
      movePeriod(k === 'ArrowLeft' ? -1 : 1);
    } else if (k === 't' || k === 'T') {
      if (!$('#nav-today').hidden) { e.preventDefault(); goToday(); }
    } else if (k === '/') {
      e.preventDefault();
      $('#global-q').focus();
      $('#global-q').select();
    } else if (/^[1-7]$/.test(k)) {
      e.preventDefault();
      setTab(TABS[Number(k) - 1], true);
    } else if (k === 'r' || k === 'R') {
      e.preventDefault();
      refreshCurrent();
      toast('새로고침했습니다');
    }
  }

  function wire() {
    $all('.nav-item').forEach(function (a) {
      a.addEventListener('click', function (e) {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
        e.preventDefault();
        setTab(a.dataset.tab, true);
      });
    });
    window.addEventListener('popstate', function () {
      // Back/Forward restore the period, view and filters stored in the URL.
      try { state.pendingQuery = new URLSearchParams(location.search); } catch (e) { state.pendingQuery = null; }
      closeOverlay('block-modal'); closeOverlay('drawer'); closeOverlay('export-modal'); closeOverlay('mbti-modal');
      setTab(tabFromLocation(), false);
    });
    $('#mobile-menu').addEventListener('click', openSidebar);
    $('#sidebar-backdrop').addEventListener('click', closeSidebar);
    $('#theme-toggle-btn').addEventListener('click', toggleTheme);
    $('#mobile-theme-btn').addEventListener('click', toggleTheme);
    $('#logout-btn').addEventListener('click', onLogout);
    $('#login-form').addEventListener('submit', onLogin);

    $('#nav-prev').addEventListener('click', function () { movePeriod(-1); });
    $('#nav-next').addEventListener('click', function () { movePeriod(1); });
    $('#nav-today').addEventListener('click', goToday);
    $all('#view-switcher button').forEach(function (b) { b.addEventListener('click', function () { switchView(b.dataset.view); }); });
    on('#global-q', 'keydown', searchKeys);
    on('#global-results', 'keydown', searchKeys);
    document.addEventListener('click', function (e) {
      if (!e.target.closest('.global-search')) closeSearch();
    });
    $('#mini-prev').addEventListener('click', function () { state.miniMonth = shiftMonth(state.miniMonth + '-01', -1).slice(0, 7); renderMiniCalendar(); });
    $('#mini-next').addEventListener('click', function () { state.miniMonth = shiftMonth(state.miniMonth + '-01', 1).slice(0, 7); renderMiniCalendar(); });

    document.addEventListener('click', function (e) {
      var c = e.target.closest('[data-close]');
      if (c) closeOverlay(c.getAttribute('data-close'));
      var a = e.target.closest('[data-action]');
      if (a) onAction(a.getAttribute('data-action'), a);
      // Dropdown menus close after a choice or a click elsewhere.
      $all('details.menu[open]').forEach(function (d) { if (a || !d.contains(e.target)) d.open = false; });
    });
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape') { closeSearch(); closeOverlay('mbti-modal'); closeOverlay('export-modal'); closeOverlay('block-modal'); closeOverlay('drawer'); closeSidebar(); }
      else if (e.key === 'Tab') trapFocus(e);
      else if ((e.metaKey || e.ctrlKey) && e.shiftKey && (e.code === 'KeyL' || String(e.key).toLowerCase() === 'l')) { e.preventDefault(); toggleTheme(); }
      else shortcut(e);
    });

    // Calendar filters.
    var gap = $('#cal-gap');
    gap.addEventListener('input', function () {
      $('#cal-gap-out').textContent = gap.value + '분';
      debounced(loadCalendar, 200);
    });
    $('#cal-collector').addEventListener('change', function () { loadCalendar(); });
    $('#cal-agent').addEventListener('change', function () { setOnlyAgent($('#cal-agent').value); });
    $('#cal-project').addEventListener('input', function () { debounced(loadCalendar, 400); });

    // Journal filters.
    $('#journal-filters').addEventListener('submit', function (e) { e.preventDefault(); loadJournal(); });
    $('#j-date').addEventListener('change', function () {
      if (!parseISO($('#j-date').value) || $('#j-date').value < '2000-01-01') return; // half-typed year
      selectDate($('#j-date').value);
      loadTab('journal');
    });
    $('#j-collector').addEventListener('change', function () { loadJournal(); });
    $('#j-agent').addEventListener('change', function () { loadJournal(); });
    $('#j-q').addEventListener('input', function () { debounced(loadJournal, 300); });

    // Timeline (Gantt).
    $all('#tl-range-switcher button').forEach(function (b) {
      b.addEventListener('click', function () { state.tlRange = b.dataset.range; navStep(); loadTab('timeline'); });
    });
    $all('#tl-mode button').forEach(function (b) {
      b.addEventListener('click', function () { state.tlMode = b.dataset.tlMode; savePrefs(); writePageURL(false); renderHeader(); renderTimeline(); });
    });
    $all('#tl-color button').forEach(function (b) {
      b.addEventListener('click', function () { state.tlColor = b.dataset.color; savePrefs(); writePageURL(false); renderTimeline(); });
    });
    $('#tl-active-only').addEventListener('change', function () { writePageURL(false); renderTimeline(); });
    $('#tl-split').addEventListener('change', function () { loadTimeline(); });
    $('#tl-collector').addEventListener('change', function () { loadTimeline(); });
    $('#tl-agent').addEventListener('change', function () { loadTimeline(); });
    $('#tl-q').addEventListener('input', function () { debounced(loadTimeline, 300); });

    // Project & folder explorer.
    $all('#proj-period button').forEach(function (b) {
      b.addEventListener('click', function () { setProjSpan(b.dataset.span); });
    });
    $all('#proj-merge button').forEach(function (b) {
      b.addEventListener('click', function () {
        state.projMerge = b.dataset.merge === 'true';
        state.projSel = '';
        savePrefs();
        loadProjects();
      });
    });
    $('#proj-filter-chip').addEventListener('click', function () {
      state.projFilter = '';
      state.projSel = '';
      state.folderSel = '';
      loadProjects();
    });
    $('#folder-clear').addEventListener('click', function () { selectFolder(''); });
    $('#proj-collector').addEventListener('change', function () { loadProjects(); });
    $('#proj-agent').addEventListener('change', function () { loadProjects(); });
    $('#proj-q').addEventListener('input', function () { debounced(loadProjects, 300); });

    // Analytics.
    $all('.analytics-tab').forEach(function (b) {
      b.addEventListener('click', function () {
        if (b.dataset.panel === activePanel()) return;
        state.navPush = true; // the load inside records the panel as its own history step
        showAnalyticsPanel(b.dataset.panel);
        navStep();
      });
    });
    $all('#metric-period button').forEach(function (b) {
      b.addEventListener('click', function () {
        state.metricDays = b.dataset.days === 'all' ? 'all' : Number(b.dataset.days);
        state.metricOffset = 0;
        savePrefs();
        navStep();
        renderHeader();
        loadAnalyticsPanel();
      });
    });
    $('#metric-agent').addEventListener('change', function () { loadAnalyticsPanel(); });
    $('#metric-collector').addEventListener('change', function () { loadAnalyticsPanel(); });
    $all('#kw-mode button').forEach(function (b) {
      b.addEventListener('click', function () {
        if (b.dataset.kw === state.kwView) return;
        state.navPush = true;
        setKwView(b.dataset.kw);
        navStep();
      });
    });
    $('#metric-infra-toggle').addEventListener('click', function () {
      state.infraDetail = !state.infraDetail;
      renderInfraMatrix(state.metrics || {});
    });
    $('#log-event').addEventListener('change', loadLogs);
    $('#log-q').addEventListener('input', function () { debounced(loadLogs, 250); });
    $('#log-refresh').addEventListener('click', loadLogs);
    $('#log-auto').addEventListener('change', loadLogs);

    // Export modal.
    $all('#exp-presets .exp-preset').forEach(function (b) { b.addEventListener('click', function () { applyExportPreset(b.dataset.preset); }); });
    ['#exp-from', '#exp-to'].forEach(function (sel) {
      $(sel).addEventListener('change', function () { state.exportAll = false; markPreset(''); updateExportRangeInfo(); });
    });
    $('#exp-btn-xlsx').addEventListener('click', function (e) { submitExportModal('xlsx', e.currentTarget); });
    $('#exp-btn-csv').addEventListener('click', function (e) { submitExportModal('csv', e.currentTarget); });

    $('#pair-form').addEventListener('submit', issuePairCode);
    $('#settings-form').addEventListener('submit', saveSettings);
    $('#password-form').addEventListener('submit', changePassword);
    on('#global-q', 'input', function () { debounced(runGlobalSearch, 300); });
    on('#copy-link', 'click', copyShareLink);
    on('#llm-test', 'click', function (e) { e.preventDefault(); testLLM(); });
    on('#journal-batch', 'click', batchSummaries);
    on('#j-outcome', 'change', function () { loadJournal(true); renderFilterBanner(); });
    on('#ask-form', 'submit', function (e) {
      e.preventDefault();
      var q = $('#ask-q') ? $('#ask-q').value.trim() : '';
      var out = $('#ask-answer');
      var btn = $('#ask-submit');
      if (!q) return;
      if (btn) { btn.disabled = true; btn.textContent = '분석 중…'; }
      if (out) out.textContent = '분석 중…';
      var range = metricRange();
      api('POST', '/llm/ask', { question: q, from: range.from, to: range.to, agent: $('#metric-agent').value }).then(function (res) {
        if (btn) { btn.disabled = false; btn.textContent = '분석'; }
        if (out) out.textContent = (res && res.answer) || '답이 비어 있습니다.';
      }).catch(function (err) {
        if (btn) { btn.disabled = false; btn.textContent = '분석'; }
        if (out) out.textContent = '실패: ' + err.message;
      });
    });
  }

  function pageFields(tab) {
    function val(sel) { var el = $(sel); return el ? String(el.value || el.dataset.want || '').trim() : ''; }
    function checked(sel) { var el = $(sel); return el && el.checked ? '1' : ''; }
    var fields = {};
    if (state.date && (tab === 'calendar' || tab === 'journal' || tab === 'timeline')) fields.date = state.date;
    if (tab === 'calendar') {
      fields.cal = state.calView || 'month';
      fields.collector = val('#cal-collector');
      fields.project = val('#cal-project');
      var defGap = String(Math.min(60, Math.max(5, (state.settings && state.settings.idle_gap_minutes) || 15)));
      fields.gap = val('#cal-gap') === defGap ? '' : val('#cal-gap');
      fields.hide = Object.keys(state.agentsOff).filter(function (k) { return state.agentsOff[k]; }).join(',');
    } else if (tab === 'journal') {
      fields.collector = val('#j-collector');
      fields.agent = val('#j-agent');
      fields.q = val('#j-q');
      fields.outcome = val('#j-outcome');
    } else if (tab === 'timeline') {
      fields.range = state.tlRange || 'day';
      if (fields.range === 'all') delete fields.date;
      fields.mode = state.tlMode || 'infra';
      fields.color = state.tlColor === 'project' ? 'project' : '';
      fields.active = checked('#tl-active-only');
      fields.split = checked('#tl-split');
      fields.collector = val('#tl-collector');
      fields.agent = val('#tl-agent');
      fields.q = val('#tl-q');
    } else if (tab === 'projects') {
      fields.days = String(state.projDays || 30);
      fields.off = state.projOffset && !isAll(state.projDays) ? String(state.projOffset) : '';
      fields.merge = state.projMerge ? '' : 'split';
      fields.project = state.projFilter || '';
      fields.collector = val('#proj-collector');
      fields.agent = val('#proj-agent');
      fields.q = val('#proj-q');
    } else if (tab === 'analytics') {
      var af = analyticsFields({ panel: activePanel(), view: state.kwView });
      fields.panel = af.panel;
      fields.view = af.view;
      fields.days = String(state.metricDays || 14);
      fields.off = state.metricOffset && !isAll(state.metricDays) ? String(state.metricOffset) : '';
      fields.collector = val('#metric-collector');
      fields.agent = val('#metric-agent');
    }
    return fields;
  }
  /** Analytics panel + keyword view -> URL fields (defaults are left out). */
  function analyticsFields(v) {
    var panel = ANALYTICS_PANELS.indexOf(v && v.panel) >= 0 ? v.panel : 'bi';
    return { panel: panel === 'bi' ? '' : panel, view: panel === 'words' && (v.view === 'tasks' || v.view === 'words') ? v.view : '' };
  }
  function parseAnalyticsQuery(q) {
    var panel = q && q.get('panel');
    return { panel: ANALYTICS_PANELS.indexOf(panel) >= 0 ? panel : 'bi', view: kwViewOf(q && q.get('view')) };
  }
  function sharePath(tab, fields) {
    var keep = {
      calendar: ['date', 'cal', 'collector', 'project', 'gap', 'hide'],
      journal: ['date', 'collector', 'agent', 'q', 'outcome'],
      timeline: ['date', 'range', 'mode', 'color', 'active', 'split', 'collector', 'agent', 'q'],
      projects: ['days', 'off', 'merge', 'project', 'collector', 'agent', 'q'],
      analytics: ['panel', 'view', 'days', 'off', 'collector', 'agent']
    };
    var parts = [];
    (keep[tab] || []).forEach(function (k) {
      if (fields && fields[k]) parts.push(encodeURIComponent(k) + '=' + encodeURIComponent(fields[k]));
    });
    return '/' + tab + (parts.length ? '?' + parts.join('&') : '');
  }
  function writePageURL(push) {
    if (globalThis.__AGENTLOG_TEST__ || state.pendingQuery) return;
    renderFilterBanner();
    var path = sharePath(state.tab, pageFields(state.tab));
    if (location.pathname + location.search === path) return;
    if (state.navPush) { push = true; state.navPush = false; }
    history[push ? 'pushState' : 'replaceState']({ tab: state.tab }, '', path);
  }
  function applyPendingQuery() {
    var q = state.pendingQuery;
    if (!q) return;
    state.pendingQuery = null;
    var tab = state.tab;
    if (q.get('date') && parseISO(q.get('date'))) selectDate(q.get('date'));
    /** Selects keep the wanted value until their options (collectors) arrive. */
    function set(sel, key) {
      var el = $(sel);
      if (!el) return;
      var v = q.get(key) || '';
      el.value = v;
      if (el.tagName === 'SELECT') {
        if (el.value !== v) el.dataset.want = v; else delete el.dataset.want;
      }
    }
    function check(sel, key) { var el = $(sel); if (el) el.checked = q.get(key) === '1'; }
    function span(v, def) { return v === 'all' ? 'all' : validSpan(v) ? Number(v) : def; }
    function offset(v) { var n = parseInt(v, 10); return isFinite(n) && n < 0 ? n : 0; }
    if (tab === 'calendar') {
      if (q.get('cal') === 'week' || q.get('cal') === 'month') state.calView = q.get('cal');
      set('#cal-collector', 'collector');
      set('#cal-project', 'project');
      if (q.get('gap')) { $('#cal-gap').value = q.get('gap'); $('#cal-gap-out').textContent = $('#cal-gap').value + '분'; }
      state.agentsOff = {};
      String(q.get('hide') || '').split(',').forEach(function (id) { if (id) state.agentsOff[id] = true; });
      syncAgentFilter();
    } else if (tab === 'journal') {
      set('#j-collector', 'collector');
      set('#j-agent', 'agent');
      set('#j-q', 'q');
      set('#j-outcome', 'outcome');
    } else if (tab === 'timeline') {
      if (['day', 'week', 'month', 'all'].indexOf(q.get('range')) >= 0) state.tlRange = q.get('range');
      if (q.get('mode') === 'infra' || q.get('mode') === 'project') state.tlMode = q.get('mode');
      state.tlColor = q.get('color') === 'project' ? 'project' : 'agent';
      check('#tl-active-only', 'active');
      check('#tl-split', 'split');
      set('#tl-collector', 'collector');
      set('#tl-agent', 'agent');
      set('#tl-q', 'q');
    } else if (tab === 'projects') {
      if (q.get('days')) state.projDays = span(q.get('days'), state.projDays);
      state.projOffset = offset(q.get('off'));
      state.projMerge = q.get('merge') !== 'split';
      state.projFilter = q.get('project') || '';
      set('#proj-collector', 'collector');
      set('#proj-agent', 'agent');
      set('#proj-q', 'q');
    } else if (tab === 'analytics') {
      if (q.get('days') && q.get('days') !== '1') state.metricDays = span(q.get('days'), state.metricDays);
      state.metricOffset = offset(q.get('off'));
      var aq = parseAnalyticsQuery(q);
      state.kwView = aq.view;
      state.kwSel = '';
      showAnalyticsPanel(aq.panel, true);
      set('#metric-collector', 'collector');
      set('#metric-agent', 'agent');
    }
  }
  function renderFilterBanner() {
    var box = $('#filter-banner');
    if (!box) return;
    var chips = [];
    function add(label) { if (label) chips.push(label); }
    var tab = state.tab;
    if (tab === 'journal') {
      if ($('#j-q') && $('#j-q').value.trim()) add('검색 ' + $('#j-q').value.trim());
      if ($('#j-agent') && $('#j-agent').value) add('에이전트 ' + $('#j-agent').value);
      if ($('#j-collector') && $('#j-collector').value) add('기기 ' + $('#j-collector').selectedOptions[0].textContent);
      if ($('#j-outcome') && $('#j-outcome').value) add(OUTCOME_LABEL[$('#j-outcome').value] || $('#j-outcome').value);
    } else if (tab === 'timeline') {
      if ($('#tl-q') && $('#tl-q').value.trim()) add('검색 ' + $('#tl-q').value.trim());
      if ($('#tl-agent') && $('#tl-agent').value) add('에이전트 ' + $('#tl-agent').value);
    } else if (tab === 'projects') {
      if (state.projFilter) add('프로젝트 ' + state.projFilter);
      if ($('#proj-q') && $('#proj-q').value.trim()) add('검색 ' + $('#proj-q').value.trim());
    } else if (tab === 'calendar') {
      if ($('#cal-project') && $('#cal-project').value.trim()) add('프로젝트 ' + $('#cal-project').value.trim());
      if ($('#cal-collector') && $('#cal-collector').value) add('기기 ' + $('#cal-collector').selectedOptions[0].textContent);
      Object.keys(state.agentsOff).forEach(function (id) { if (state.agentsOff[id]) add(famLabel(id) + ' 숨김'); });
    } else if (tab === 'analytics' && activePanel() !== 'logs') {
      if ($('#metric-agent') && $('#metric-agent').value) add('에이전트 ' + $('#metric-agent').value);
    }
    clear(box);
    if (!chips.length) { box.hidden = true; return; }
    box.hidden = false;
    chips.forEach(function (label) { box.appendChild(h('span', { class: 'chip' }, label)); });
    box.appendChild(h('button', { class: 'btn btn-sm', type: 'button', id: 'filter-reset', onclick: resetFilters }, '필터 초기화'));
  }
  function resetFilters() {
    ['#j-q', '#j-agent', '#j-collector', '#j-outcome', '#tl-q', '#tl-agent', '#tl-collector', '#proj-q', '#proj-agent', '#proj-collector', '#cal-project', '#cal-collector', '#cal-agent', '#metric-agent', '#metric-collector'].forEach(function (sel) {
      var el = $(sel);
      if (el) el.value = '';
    });
    state.projFilter = '';
    state.agentsOff = {};
    state.folderSel = '';
    state.triageFilter = '';
    loadTab(state.tab);
    writePageURL(false);
    renderFilterBanner();
  }
  function runGlobalSearch() {
    var input = $('#global-q');
    var box = $('#global-results');
    if (!input || !box) return;
    var q = input.value.trim();
    if (!q) { closeSearch(); return; }
    var seq = state.searchSeq = (state.searchSeq || 0) + 1;
    clear(box).appendChild(h('p', { class: 'body-sm muted', role: 'status' }, '전체 기간에서 검색 중…'));
    box.hidden = false;
    input.setAttribute('aria-expanded', 'true');
    api('GET', '/search' + qs({ q: q, days: 'all' })).then(function (r) {
      if (seq !== state.searchSeq) return;
      clear(box);
      var hits = asArray(r && r.hits);
      if (!hits.length) box.appendChild(h('p', { class: 'body-sm muted' }, '‘' + q + '’ 결과 없음'));
      else box.appendChild(h('p', { class: 'body-sm muted search-meta' }, '최근 ' + hits.length + '건 · ↑↓ 이동 · Enter 열기 · Esc 닫기'));
      hits.forEach(function (hit) {
        var day = hit.start_ts ? dayOf(hit.start_ts) : state.date;
        box.appendChild(h('button', { class: 'search-hit', type: 'button', role: 'option', onclick: function () {
          closeSearch();
          openJournal({ date: day, q: '', agent: '' });
          state.pendingBlock = hit.block_id;
        } },
          h('span', { class: 'row gap-xs min0' }, h('span', { class: 'dot dot-sm ' + agClass(hit.agent), 'aria-hidden': 'true' }), h('span', { class: 'truncate' }, hit.title || '제목 없음')),
          h('span', { class: 'mono muted search-sub' }, [day.replace(/-/g, '.') + (hit.start_ts ? ' ' + fmtTime(hit.start_ts) : ''), agentLabel(hit.agent), hit.project || '(미지정)'].join(' · '))));
      });
    }).catch(function (e) {
      if (seq !== state.searchSeq || isAuthError(e)) return;
      clear(box).appendChild(errorBox('검색 실패: ' + e.message, runGlobalSearch));
    });
  }
  function closeSearch() {
    var box = $('#global-results');
    if (!box) return;
    box.hidden = true;
    $('#global-q').setAttribute('aria-expanded', 'false');
  }
  function searchKeys(e) {
    var box = $('#global-results');
    var hits = $all('.search-hit', box);
    var i = hits.indexOf(document.activeElement);
    if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); closeSearch(); $('#global-q').focus(); }
    else if (e.key === 'ArrowDown' && hits.length) { e.preventDefault(); hits[Math.min(hits.length - 1, i + 1)].focus(); }
    else if (e.key === 'ArrowUp' && hits.length) { e.preventDefault(); if (i <= 0) $('#global-q').focus(); else hits[i - 1].focus(); }
    else if (e.key === 'Enter' && e.target === $('#global-q')) {
      e.preventDefault();
      clearTimeout(debounceTimer);
      if (hits.length && !box.hidden) hits[0].click(); else runGlobalSearch();
    }
  }
  function copyShareLink() {
    writePageURL(false);
    var url = location.origin + sharePath(state.tab, pageFields(state.tab));
    copyText(url);
  }
  function batchSummaries() {
    var status = $('#journal-batch-status');
    var btn = $('#journal-batch');
    var date = ($('#j-date') && $('#j-date').value) || state.date;
    var done = 0, failed = 0;
    if (btn) btn.disabled = true;
    function step() {
      if (status) status.textContent = '요약 생성 중… 성공 ' + done + ' · 실패 ' + failed;
      return api('POST', '/llm/batch', { date: date, limit: 5 }).then(function (r) {
        done += (r && r.succeeded) || 0;
        failed += (r && r.failed) || 0;
        if (r && r.remaining > 0 && r.processed > 0) return step();
        if (status) status.textContent = '일괄 요약 완료 · 성공 ' + done + ' · 실패 ' + failed;
        if (btn) btn.disabled = false;
        loadJournal(true);
      });
    }
    step().catch(function (e) {
      if (btn) btn.disabled = false;
      if (status) status.textContent = '실패: ' + e.message;
    });
  }
  function renderFleetAlerts(alerts) {
    var box = $('#fleet-alerts');
    if (!box) return;
    clear(box);
    alerts = asArray(alerts);
    if (!alerts.length) { box.hidden = true; return; }
    box.hidden = false;
    alerts.forEach(function (a) {
      box.appendChild(h('p', { class: 'alert-banner', role: 'status' }, a.message || a.kind));
    });
  }

  function boot() {
    loadPrefs();
    try { state.pendingQuery = new URLSearchParams(location.search); } catch (e) { state.pendingQuery = null; }
    loadVersion();
    loadSettings().catch(function () {}).then(function () {
      // The configured timezone decides what "today" means.
      if (state.pendingQuery && state.pendingQuery.get('date')) selectDate(state.pendingQuery.get('date'));
      else selectDate(todayISO());
      initGap();
      renderLegend({}, '');
      loadCollectors().catch(function () {});
      var tab = tabFromLocation();
      if (location.pathname.indexOf('/dashboard') === 0) history.replaceState({ tab: tab }, '', '/devices');
      setTab(tab, false);
      clearInterval(state.fleetTimer);
      state.fleetTimer = setInterval(function () {
        if (document.hidden || (state.auth.mode === 'password' && !state.auth.authenticated)) return;
        if (state.tab === 'devices') loadDevices(true);
        else loadCollectors().catch(function () {});
      }, 30000);
    });
  }

  document.addEventListener('DOMContentLoaded', function () {
    fillAgentSelects();
    syncThemeControls();
    wire();
    checkAuth().then(function (ok) { if (ok) boot(); });
  });

  if (typeof globalThis !== 'undefined' && globalThis.__AGENTLOG_TEST__) {
    globalThis.__agentlogTest = {
      setTimezone: function (z) { state.settings = { timezone: z }; partsCache = {}; },
      tzParts: tzParts,
      normalizeZonedClock: normalizeZonedClock,
      safeTZ: safeTZ,
      fmtLogTime: fmtLogTime,
      activeSec: activeSec,
      clockSpanSec: clockSpanSec,
      totalTokens: totalTokens,
      nonCache: nonCache,
      cacheTokens: cacheTokens,
      dayLayout: dayLayout,
      fmtRange: fmtRange,
      FAMILIES: FAMILIES,
      AGENT_OPTIONS: AGENT_OPTIONS,
      RUNTIMES: RUNTIMES,
      famOf: famOf,
      agentLabel: agentLabel,
      tokenLabel: tokenLabel,
      tokenSumLabel: tokenSumLabel,
      fileCountOf: fileCountOf,
      activityBits: activityBits,
      pct: pct,
      projectName: projectName,
      deviceDisplayName: deviceDisplayName,
      sharePath: sharePath,
      setCollectors: function (list) { state.collectors = list; },
      fmtSpan: fmtSpan,
      nearestActiveDay: nearestActiveDay,
      setActiveDays: function (map) { state.activeDays = map; },
      validSpan: validSpan,
      allRangeLabel: allRangeLabel,
      packTiles: packTiles,
      packSections: packSections,
      tileLabel: tileLabel,
      topicSections: topicSections,
      textWidthEm: textWidthEm,
      gapPhrase: gapPhrase,
      longestGapText: longestGapText,
      durationText: durationText,
      analyticsFields: analyticsFields,
      parseAnalyticsQuery: parseAnalyticsQuery,
      mbtiSplit: mbtiSplit,
      mbtiClose: mbtiClose,
      mbtiFacts: mbtiFacts
    };
  }
})();
