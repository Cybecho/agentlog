/* AgentLog Web UI — dependency-free vanilla JS.
 * All user/server-provided text is inserted via textContent (no innerHTML of data).
 */
(function () {
  'use strict';

  // ---------------------------------------------------------------- constants
  var API = '/api/v1';
  var AGENTS = ['claude', 'codex', 'hermes', 'antigravity', 'pi', 'omp'];
  var RUNTIMES = ['claude', 'codex', 'hermes', 'antigravity', 'pi'];
  var AGENT_COLORS = {
    claude: '#f59e0b', codex: '#10b981', hermes: '#6366f1',
    antigravity: '#06b6d4', pi: '#a855f7', omp: '#a855f7'
  };
  var STATUS = {
    online: { label: '온라인', color: 'var(--s-online)' },
    delayed: { label: '지연', color: 'var(--s-delayed)' },
    offline: { label: '오프라인', color: 'var(--s-offline)' },
    error: { label: '수집 이상', color: 'var(--s-error)' },
    paused: { label: '일시중지', color: 'var(--s-paused)' },
    pending: { label: '승인대기', color: 'var(--s-pending)' }
  };

  var CACHE_TTL_HISTORY = 60000;
  var CACHE_TTL_DATA = 30000;
  var CACHE_MAX_ENTRIES = 80;

  var state = {
    tab: 'dashboard',
    auth: { mode: 'none', authenticated: true },
    settings: null,
    collectors: [],
    dashboard: null,
    blocks: null,
    blockIndex: {},
    journal: null,
    calendar: null,
    fcStatus: 'idle', // idle | loading | ready | failed
    calRange: null,
    pairTimer: null,
    dashTimer: null,
    calSeq: 0,
    journalSeq: 0,
    metricSeq: 0,
    apiCache: {},
    apiInflight: {},
    historyRendered: {},
    exportIdleGap: ''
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

  function fmtNum(n) {
    n = Number(n) || 0;
    if (n >= 1e9) return (n / 1e9).toFixed(2) + 'B';
    if (n >= 1e6) return (n / 1e6).toFixed(2) + 'M';
    if (n >= 1e4) return (n / 1e3).toFixed(1) + 'k';
    return n.toLocaleString('ko-KR');
  }
  function tz() { return (state.settings && state.settings.timezone) || 'Asia/Seoul'; }
  function safeTZ(fn) {
    try { return fn(tz()); } catch (e) { return fn(undefined); }
  }
  function fmtTime(ts) {
    if (!ts) return '-';
    return safeTZ(function (z) { return new Date(ts * 1000).toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hour12: false, timeZone: z }); });
  }
  function fmtDateTime(ts) {
    if (!ts) return '-';
    return safeTZ(function (z) { return new Date(ts * 1000).toLocaleString('ko-KR', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false, timeZone: z }); });
  }
  function fmtDay(d) {
    return d.toLocaleDateString('ko-KR', { month: 'long', day: 'numeric', weekday: 'short' });
  }
  function fmtAgo(ts) {
    if (!ts) return '기록 없음';
    var s = Math.max(0, Math.floor(Date.now() / 1000 - ts));
    if (s < 60) return s + '초 전';
    if (s < 3600) return Math.floor(s / 60) + '분 전';
    if (s < 86400) return Math.floor(s / 3600) + '시간 전';
    return fmtDateTime(ts);
  }
  function fmtDur(sec) {
    sec = Number(sec) || 0;
    var m = Math.round(sec / 60);
    if (m < 60) return m + '분';
    return Math.floor(m / 60) + '시간 ' + (m % 60) + '분';
  }
  function todayISO() {
    // YYYY-MM-DD in the configured timezone.
    return safeTZ(function (z) { return new Intl.DateTimeFormat('en-CA', { timeZone: z, year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date()); });
  }
  function parseISO(iso) {
    var p = String(iso || '').split('-');
    if (p.length !== 3) return null;
    var y = Number(p[0]), m = Number(p[1]), d = Number(p[2]);
    if (!y || !m || !d) return null;
    return new Date(Date.UTC(y, m - 1, d, 12, 0, 0));
  }
  function formatUTCISO(d) {
    return d.getUTCFullYear() + '-' + String(d.getUTCMonth() + 1).padStart(2, '0') + '-' + String(d.getUTCDate()).padStart(2, '0');
  }
  function shiftISO(iso, days) {
    var d = parseISO(iso);
    if (!d) return iso;
    d.setUTCDate(d.getUTCDate() + days);
    return formatUTCISO(d);
  }
  function isoDiffDays(fromISO, toISO) {
    var a = parseISO(fromISO), b = parseISO(toISO);
    if (!a || !b) return NaN;
    return Math.round((b.getTime() - a.getTime()) / 86400000);
  }
  function agentColor(a) { return AGENT_COLORS[a] || '#7a8494'; }
  function totalTokens(t) { t = t || {}; return (t.input || 0) + (t.output || 0) + (t.cache_read || 0) + (t.cache_write || 0) + (t.reasoning || 0); }
  function nonCache(t) { t = t || {}; return (t.input || 0) + (t.output || 0) + (t.reasoning || 0); }
  function asArray(v, key) {
    if (Array.isArray(v)) return v;
    if (v && key && Array.isArray(v[key])) return v[key];
    return [];
  }
  var INFRA_PALETTE = ['#3b82f6', '#10b981', '#f59e0b', '#6366f1', '#ec4899', '#06b6d4', '#a855f7', '#ef4444'];
  function collectorLabel(c) { return c.name || c.hostname || c.id; }
  function collectorOptionLabel(c) {
    var base = collectorLabel(c);
    return c.last_ip ? base + ' (' + c.last_ip + ')' : base;
  }
  function collectorColor(color) { return color && /^#[0-9a-fA-F]{6}$/.test(color) ? color : '#6b7280'; }
  function infraPill(name, color, ip, opts) {
    opts = opts || {};
    var tag = opts.onclick ? 'button' : 'span';
    var attrs = { class: 'infra-pill', style: { '--infra': collectorColor(color) } };
    if (opts.onclick) { attrs.type = 'button'; attrs.onclick = opts.onclick; }
    if (opts.title) attrs.title = opts.title;
    return h(tag, attrs,
      h('span', { class: 'infra-dot', 'aria-hidden': 'true' }),
      h('span', { class: 'infra-name' }, name || '-'),
      ip ? h('span', { class: 'ip-tag' }, ip) : null,
      opts.extra ? h('span', { class: 'small muted' }, opts.extra) : null);
  }
  function buildCollectorEditor(c, onSaved) {
    var nameIn = h('input', { type: 'text', value: c.name || c.hostname || '', maxlength: '100', placeholder: '인프라 이름 (예: mac-mini, rocky10)', 'aria-label': '인프라 이름' });
    var colorIn = h('input', { type: 'color', value: collectorColor(c.color), 'aria-label': '인프라 색상' });
    var saveBtn = h('button', { class: 'btn btn-primary btn-sm', type: 'button' }, '저장');
    var presets = h('div', { class: 'color-presets' }, INFRA_PALETTE.map(function (hex) {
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
    return h('div', { class: 'infra-edit-box' },
      h('div', { class: 'infra-edit-row' }, nameIn, colorIn, saveBtn),
      presets);
  }

  var toastTimer = null;
  function toast(msg, isError) {
    var t = $('#toast');
    t.textContent = msg;
    t.style.background = isError ? 'var(--s-error)' : '';
    t.style.color = isError ? '#fff' : '';
    t.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { t.hidden = true; }, 3200);
  }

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

  // ---------------------------------------------------------------- API
  function api(method, path, body) {
    var opts = { method: method, credentials: 'same-origin', headers: { 'Accept': 'application/json' } };
    if (body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    }
    return fetch(API + path, opts).then(function (res) {
      if (res.status === 401 && path.indexOf('/auth/') !== 0) {
        showLogin();
        throw new Error('로그인이 필요합니다');
      }
      return res.text().then(function (txt) {
        var data = null;
        if (txt) { try { data = JSON.parse(txt); } catch (e) { data = txt; } }
        if (!res.ok) {
          var msg = (data && (data.error || data.message)) || ('HTTP ' + res.status);
          var err = new Error(msg);
          err.status = res.status;
          throw err;
        }
        return data;
      });
    });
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

  // Short-lived in-memory client cache for instant navigation.
  function cacheGet(key, ttlMs) {
    var entry = state.apiCache[key];
    if (!entry) return null;
    if (Date.now() - entry.ts > ttlMs) {
      delete state.apiCache[key];
      return null;
    }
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
    if (!prefix) {
      state.apiCache = {};
      state.historyRendered = {};
      return;
    }
    Object.keys(state.apiCache).forEach(function (k) {
      if (k.indexOf(prefix) === 0) delete state.apiCache[k];
    });
    if (prefix === '/activity-days') state.historyRendered = {};
  }
  function cachedGet(path, ttlMs, opts) {
    opts = opts || {};
    var force = opts.force === true;
    if (!force) {
      var hit = cacheGet(path, ttlMs);
      if (hit) {
        if (opts.onRefresh && (Date.now() - hit.ts) > ttlMs * 0.6 && !state.apiInflight[path]) {
          state.apiInflight[path] = api('GET', path).then(function (fresh) {
            delete state.apiInflight[path];
            cacheSet(path, fresh);
            opts.onRefresh(fresh);
            return fresh;
          }).catch(function () { delete state.apiInflight[path]; });
        }
        return Promise.resolve(hit.data);
      }
    }
    if (!force && state.apiInflight[path]) return state.apiInflight[path];
    var p = api('GET', path).then(function (data) {
      delete state.apiInflight[path];
      cacheSet(path, data);
      return data;
    }).catch(function (err) {
      delete state.apiInflight[path];
      throw err;
    });
    state.apiInflight[path] = p;
    return p;
  }

  // ---------------------------------------------------------------- auth
  function checkAuth() {
    return api('GET', '/auth/status').then(function (s) {
      state.auth = s || { mode: 'none', authenticated: true };
      var needLogin = state.auth.mode === 'password' && !state.auth.authenticated;
      $('#logout-btn').hidden = !(state.auth.mode === 'password' && state.auth.authenticated);
      if (needLogin) { showLogin(); return false; }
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
    var pw = $('#login-password').value;
    api('POST', '/auth/login', { password: pw }).then(function () {
      $('#login-password').value = '';
      return checkAuth();
    }).then(function (ok) {
      if (ok) { hideLogin(); boot(); }
    }).catch(function (ex) {
      err.textContent = ex.status === 429 ? '시도가 너무 많습니다. 잠시 후 다시 시도하세요.' : '비밀번호가 올바르지 않습니다.';
      err.hidden = false;
    });
  }
  function onLogout() {
    api('POST', '/auth/logout').catch(function () {}).then(function () {
      invalidateCache();
      state.auth.authenticated = false;
      $('#logout-btn').hidden = true;
      showLogin();
    });
  }

  // ---------------------------------------------------------------- tabs / routing
  var TABS = ['dashboard', 'calendar', 'journal', 'analytics', 'devices', 'settings'];
  function tabFromLocation() {
    var p = location.pathname.replace(/^\/+/, '').split('/')[0];
    var hsh = location.hash.replace(/^#\/?/, '');
    if (TABS.indexOf(hsh) >= 0) return hsh;
    if (TABS.indexOf(p) >= 0) return p;
    return 'dashboard';
  }
  function setTab(tab, push) {
    if (TABS.indexOf(tab) < 0) tab = 'dashboard';
    state.tab = tab;
    $all('.tab').forEach(function (b) { b.setAttribute('aria-selected', String(b.dataset.tab === tab)); });
    $('#sidebar').classList.remove('open');
    TABS.forEach(function (t) { $('#view-' + t).hidden = t !== tab; });
    if (push) history.pushState({ tab: tab }, '', '/' + (tab === 'dashboard' ? '' : tab));
    loadTab(tab);
  }
  function loadTab(tab) {
    if (state.auth.mode === 'password' && !state.auth.authenticated) return;
    clearInterval(state.dashTimer);
    clearInterval(state.logTimer);
    if (tab === 'dashboard') {
      loadDashboard();
      state.dashTimer = setInterval(loadDashboard, 30000);
    } else if (tab === 'calendar') {
      loadHistory('calendar');
      ensureCollectors().then(initCalendar);
    } else if (tab === 'journal') {
      loadHistory('journal');
      ensureCollectors().then(loadJournal);
    } else if (tab === 'analytics') {
      ensureCollectors().then(function () { loadMetrics(); if (!$('#analytics-logs').hidden) loadLogs(); });
    } else if (tab === 'devices') {
      loadDevices();
      api('GET', '/dashboard').then(function (d) { var x = clear($('#device-status')); ['online','delayed','offline','error','paused','pending'].forEach(function(k) { x.appendChild(h('span', {class:'badge'}, STATUS[k].label + ' ' + (d[k + '_count'] || 0))); }); x.appendChild(h('span', null, '오늘 토큰 ' + fmtNum(totalTokens(d.today_tokens)))); }).catch(function() {});
    } else if (tab === 'settings') {
      loadSettingsForm();
      refreshAuthStatus();
    }
  }

  // ---------------------------------------------------------------- collectors / filters
  function loadCollectors() {
    return api('GET', '/collectors').then(function (r) {
      state.collectors = asArray(r, 'collectors');
      fillCollectorSelects();
      return state.collectors;
    });
  }
  function ensureCollectors() {
    if (state.collectors.length) return Promise.resolve(state.collectors);
    return loadCollectors().catch(function () { return []; });
  }
  function fillCollectorSelects() {
    ['#cal-collector', '#j-collector', '#metric-collector', '#exp-collector'].forEach(function (sel) {
      var s = $(sel);
      if (!s) return;
      var cur = s.value;
      clear(s).appendChild(h('option', { value: '' }, '전체'));
      state.collectors.filter(function (c) { return c.approved && !c.revoked; }).forEach(function (c) {
        s.appendChild(h('option', { value: c.id }, collectorOptionLabel(c)));
      });
      s.value = cur;
    });
  }
  function fillAgentSelects() {
    ['#cal-agent', '#j-agent', '#metric-agent', '#exp-agent'].forEach(function (sel) {
      var s = $(sel);
      if (!s) return;
      clear(s).appendChild(h('option', { value: '' }, '전체'));
      AGENTS.forEach(function (a) { s.appendChild(h('option', { value: a }, a)); });
    });
  }

  // ---------------------------------------------------------------- dashboard
  function statusBadge(status, c) {
    var s = STATUS[status] || { label: status || '알 수 없음', color: 'var(--muted)' };
    var label = s.label;
    if (c && status === 'delayed' && c.last_heartbeat_at) {
      label += ' ' + Math.max(1, Math.floor((Date.now() / 1000 - c.last_heartbeat_at) / 60)) + '분';
    }
    if (c && status === 'offline' && c.last_heartbeat_at) label += ' · ' + fmtDateTime(c.last_heartbeat_at);
    return h('span', { class: 'badge', style: { '--badge': s.color } }, label);
  }

  function loadDashboard() {
    return api('GET', '/dashboard').then(function (d) {
      state.dashboard = d || {};
      renderDashboard();
    }).catch(function (e) {
      if (e.message !== '로그인이 필요합니다') {
        clear($('#collector-grid')).appendChild(h('div', { class: 'empty' }, '대시보드를 불러오지 못했습니다: ' + e.message));
      }
    });
  }

  function renderDashboard() {
    var d = state.dashboard;
    var bar = clear($('#status-bar'));
    [
      ['온라인', d.online_count, STATUS.online.color],
      ['지연', d.delayed_count, STATUS.delayed.color],
      ['오프라인', d.offline_count, STATUS.offline.color],
      ['이상', d.error_count, STATUS.error.color],
      ['승인대기', d.pending_count, STATUS.pending.color]
    ].forEach(function (x) {
      bar.appendChild(h('div', { class: 'stat' }, h('span', { class: 'dot', style: { background: x[2] } }), x[0], ' ', h('strong', null, String(x[1] || 0))));
    });
    bar.appendChild(h('div', { class: 'stat' }, '오늘 총 토큰 ', h('strong', null, fmtNum(totalTokens(d.today_tokens)))));
    bar.appendChild(h('div', { class: 'stat' }, '비캐시 ', h('strong', null, fmtNum(nonCache(d.today_tokens)))));

    var grid = clear($('#collector-grid'));
    var cols = asArray(d.collectors);
    state.collectors = cols.length ? cols : state.collectors;
    fillCollectorSelects();
    if (!cols.length) {
      grid.appendChild(h('div', { class: 'empty' }, '등록된 기기가 없습니다. [페어링·기기] 탭에서 코드를 발급하세요.'));
      return;
    }
    var outboxLimit = (state.settings && state.settings.outbox_alert_threshold) || 100;
    cols.forEach(function (c) {
      var agents = asArray(c.active_agents);
      grid.appendChild(h('article', { class: 'card', style: { '--card-color': collectorColor(c.color) } },
        h('div', { class: 'card-head' },
          h('div', null,
            h('div', { class: 'btn-row', style: { gap: '6px' } },
              h('span', { class: 'infra-dot', style: { '--infra': collectorColor(c.color) } }),
              h('div', { class: 'card-title' }, collectorLabel(c)),
              c.last_ip ? h('span', { class: 'ip-tag' }, c.last_ip) : null),
            h('div', { class: 'card-sub' }, [c.hostname, c.os && (c.os + '/' + c.arch), c.collector_version && ('v' + c.collector_version)].filter(Boolean).join(' · '))),
          statusBadge(c.status, c)),
        h('dl', { class: 'kv' },
          h('dt', null, '하트비트'), h('dd', null, fmtAgo(c.last_heartbeat_at)),
          h('dt', null, '마지막 수집'), h('dd', null, fmtAgo(c.last_ingest_at)),
          h('dt', null, '오늘 토큰'), h('dd', null, fmtNum(totalTokens(c.today_tokens)) + ' (비캐시 ' + fmtNum(nonCache(c.today_tokens)) + ')'),
          h('dt', null, 'outbox'), h('dd', { style: c.outbox_pending >= outboxLimit ? { color: 'var(--s-error)', 'font-weight': '600' } : null }, (c.outbox_pending || 0) + '건')),
        c.last_error ? h('div', { class: 'small error' }, c.last_error) : null,
        h('div', { class: 'chips' }, agents.length ? agents.map(function (a) {
          return h('span', { class: 'chip', style: { '--chip': agentColor(a) } }, a);
        }) : h('span', { class: 'muted small' }, '활성 에이전트 없음')),
        h('div', { class: 'btn-row' }, h('button', { class: 'btn btn-ghost btn-sm', type: 'button', onclick: function () { openDrawer(c.id); } }, '상세 · 이름 편집'))
      ));
    });
  }

  function openDrawer(id) {
    var dr = $('#drawer'), body = clear($('#drawer-body'));
    body.appendChild(h('p', { class: 'muted' }, '불러오는 중…'));
    dr.hidden = false;
    api('GET', '/collectors/' + encodeURIComponent(id)).then(function (c) {
      c = (c && c.collector) || c;
      $('#drawer-title').textContent = collectorLabel(c);
      clear(body);
      body.appendChild(h('div', { class: 'btn-row' },
        infraPill(collectorLabel(c), c.color, c.last_ip),
        statusBadge(c.status, c),
        c.paused ? h('span', { class: 'badge', style: { '--badge': STATUS.paused.color } }, '일시중지') : null));
      body.appendChild(h('dl', { class: 'kv', style: { margin: '12px 0' } },
        h('dt', null, 'ID'), h('dd', { class: 'mono small' }, c.id),
        h('dt', null, '최근 IP'), h('dd', { class: 'mono' }, c.last_ip || '-'),
        h('dt', null, '호스트'), h('dd', null, c.hostname || '-'),
        h('dt', null, 'OS'), h('dd', null, (c.os || '-') + ' / ' + (c.arch || '-')),
        h('dt', null, '버전'), h('dd', null, c.collector_version || '-'),
        h('dt', null, '등록'), h('dd', null, fmtDateTime(c.created_at))));
      body.appendChild(h('div', { class: 'section', style: { 'margin-bottom': '12px' } },
        h('h3', null, '인프라 이름 · 색상 변경'),
        buildCollectorEditor(c, function () {
          openDrawer(c.id);
          loadCollectors().then(function () {
            if (state.tab === 'dashboard') loadDashboard();
            else if (state.tab === 'devices') renderDevices();
            else if (state.tab === 'calendar') fetchBlocks();
            else if (state.tab === 'journal') loadJournal();
            else if (state.tab === 'analytics') loadMetrics();
          }).catch(function () {});
        })));
      var rts = c.runtimes || {};
      var names = RUNTIMES.slice();
      Object.keys(rts).forEach(function (k) { if (names.indexOf(k) < 0) names.push(k); });
      var g = h('div', { class: 'rt-grid' });
      names.forEach(function (n) {
        var r = rts[n];
        var badge = !r ? h('span', { class: 'badge' }, '보고 없음')
          : !r.installed ? h('span', { class: 'badge', style: { '--badge': STATUS.offline.color } }, '미설치')
          : r.parse_errors > 0 || r.last_error ? h('span', { class: 'badge', style: { '--badge': STATUS.error.color } }, '파싱 오류 ' + (r.parse_errors || 0))
          : h('span', { class: 'badge', style: { '--badge': STATUS.online.color } }, '정상');
        g.appendChild(h('div', { class: 'rt', style: { 'border-left': '4px solid ' + agentColor(n) } },
          h('div', { class: 'rt-head' }, h('strong', null, n), badge),
          r ? h('div', { class: 'small muted' }, '세션 ' + (r.session_count || 0) + (r.mode ? ' · 모드 ' + r.mode : '')) : null,
          r && r.last_error ? h('div', { class: 'small error' }, r.last_error) : null));
      });
      body.appendChild(h('h3', { class: 'small muted' }, '런타임'));
      body.appendChild(g);
    }).catch(function (e) {
      clear(body).appendChild(h('p', { class: 'error' }, '불러오기 실패: ' + e.message));
    });
  }

  // Historical navigation is optional: older servers may not provide this endpoint.
  function loadHistory(view, force) {
    var forceRefresh = force === true;
    var box = $('#' + (view === 'calendar' ? 'cal' : 'journal') + '-history');
    var path = view === 'calendar' ? '/activity-days?months=12' : '/activity-days?months=6';
    if (!forceRefresh && state.historyRendered[view] === path && cacheGet(path, CACHE_TTL_HISTORY)) {
      return;
    }
    if (!state.historyRendered[view]) box.hidden = true;
    cachedGet(path, CACHE_TTL_HISTORY, { force: forceRefresh }).then(function (r) {
      var days = asArray(r && r.days).filter(function (d) { return /^\d{4}-\d{2}-\d{2}$/.test(d.date); }).sort(function (a, b) { return a.date.localeCompare(b.date); });
      if (!days.length) { box.hidden = true; return; }
      clear(box);
      var months = [];
      days.forEach(function (d) { var m = d.date.slice(0, 7); if (months.indexOf(m) < 0) months.push(m); });
      var select = h('select', { 'aria-label': '활동 월 선택' });
      months.slice().reverse().forEach(function (m) { select.appendChild(h('option', { value: m }, m)); });
      var heat = h('div', { class: 'history-heatmap', 'aria-label': '활동 일자' });
      function navigate(date) {
        if (view === 'journal') { $('#j-date').value = date; loadJournal(); }
        else { state.calDate = new Date(date + 'T12:00:00'); updateRange(); fetchBlocks(); }
      }
      function renderDays() {
        clear(heat);
        days.filter(function (d) { return d.date.slice(0, 7) === select.value; }).forEach(function (d) {
          var level = Math.min(4, Math.max(1, Math.ceil(Math.log2((d.events || 0) + 1))));
          heat.appendChild(h('button', { class: 'history-day level-' + level, type: 'button', title: d.date + ' · ' + d.events + '개 이벤트', 'aria-label': d.date + ' 활동 보기', onclick: function () { navigate(d.date); } }, d.date.slice(8)));
        });
      }
      select.addEventListener('change', function () { renderDays(); var first = days.filter(function (d) { return d.date.slice(0, 7) === select.value; })[0]; if (first) navigate(first.date); });
      box.appendChild(h('span', { class: 'small' }, '기록 기간: ' + days[0].date + ' ~ ' + days[days.length - 1].date + ' · 총 ' + days.length + '일 활동'));
      box.appendChild(select); box.appendChild(heat); renderDays(); box.hidden = false;
      state.historyRendered[view] = path;
    }).catch(function () { box.hidden = true; });
  }

  // ---------------------------------------------------------------- calendar
  function weekRange(base) {
    var d = new Date(base || Date.now()), day = (d.getDay() + 6) % 7;
    var start = new Date(d.getFullYear(), d.getMonth(), d.getDate() - day);
    return {start:start, end:new Date(start.getFullYear(), start.getMonth(), start.getDate()+7)};
  }
  function updateRange() {
    var d = state.calDate || (state.calDate = new Date());
    state.calRange = state.calView === 'month' ? {start:new Date(d.getFullYear(),d.getMonth(),1),end:new Date(d.getFullYear(),d.getMonth()+1,1)} : weekRange(d);
    $('#cal-mode').textContent = state.calView === 'month' ? d.getFullYear() + '. ' + (d.getMonth()+1) : fmtDay(state.calRange.start) + ' – ' + fmtDay(new Date(state.calRange.end-1));
    $all('.cal-view').forEach(function(b) { b.setAttribute('aria-pressed', String(b.dataset.view === state.calView)); });
    $('.cal-side').hidden = state.calView === 'month';
  }
  function initCalendar() {
    if (!state.calInit) { state.calInit = true; $('#cal-gap').value = (state.settings && state.settings.idle_gap_minutes) || 15; $('#cal-gap-out').textContent = $('#cal-gap').value + '분'; }
    state.calView = state.calView || 'month'; updateRange(); fetchBlocks();
  }

  function calFilters() {
    return {
      collector: $('#cal-collector').value,
      agent: $('#cal-agent').value,
      project: $('#cal-project').value.trim(),
      idle_gap: $('#cal-gap').value
    };
  }

  function applyBlocks(r, isSummary) {
    state.blocks = r || {};
    indexBlocks(asArray(state.blocks.blocks), isSummary);
    renderCalendarData();
  }

  function fetchBlocks(force) {
    var forceRefresh = force === true;
    if (!state.calRange) state.calRange = weekRange();
    var f = calFilters();
    var seq = ++state.calSeq;
    var isSummary = state.calView === 'month';
    var params = {
      from: Math.floor(state.calRange.start.getTime() / 1000),
      to: Math.floor(state.calRange.end.getTime() / 1000),
      idle_gap: f.idle_gap, collector: f.collector, agent: f.agent, project: f.project
    };
    if (isSummary) params.summary_only = 1;
    var path = '/blocks' + qs(params);
    return cachedGet(path, CACHE_TTL_DATA, {
      force: forceRefresh,
      onRefresh: function (fresh) {
        if (seq === state.calSeq && state.tab === 'calendar') applyBlocks(fresh, isSummary);
      }
    }).then(function (r) {
      if (seq !== state.calSeq) return; // stale response
      applyBlocks(r, isSummary);
    }).catch(function (e) {
      if (seq === state.calSeq) toast('블록 조회 실패: ' + e.message, true);
    });
  }

  function indexBlocks(list, isSummary) {
    list.forEach(function (b) {
      if (isSummary && state.blockIndex[b.block_id] && !state.blockIndex[b.block_id]._summaryOnly) return;
      if (isSummary) b._summaryOnly = true;
      state.blockIndex[b.block_id] = b;
    });
  }

  function hasAnomaly(b) { return asArray(b.anomalies).length > 0; }

  function renderCalendarData() {
    var blocks = asArray(state.blocks.blocks), root = clear($('#calendar')); $('#calendar').hidden = false; $('#timeline-fallback').hidden = true;
    var summary = clear($('#month-summary')); summary.hidden = state.calView !== 'month';
    if (state.calView === 'month') {
      var total = blocks.reduce(function(n,b){return n+(b.duration_sec||0);},0), projects = {};
      blocks.forEach(function(b){if(b.project) projects[b.project]=(projects[b.project]||0)+1;});
      var counts = {}, infraMap = {};
      blocks.forEach(function (b) {
        counts[b.agent] = (counts[b.agent] || 0) + 1;
        var cid = b.collector_id || b.collector_name || 'unknown';
        if (!infraMap[cid]) infraMap[cid] = { id: b.collector_id, name: b.collector_name || b.collector_id, color: b.collector_color, ip: b.collector_ip, blocks: 0, sec: 0 };
        infraMap[cid].blocks++;
        infraMap[cid].sec += (b.duration_sec || 0);
      });
      var kpis = [['총 활성 시간', fmtDur(total)], ['작업 블록', blocks.length], ['일반 / 캐시 토큰', fmtNum(nonCache(state.blocks.total_tokens)) + ' / ' + fmtNum((state.blocks.total_tokens || {}).cache_read)], ['이상 징후', blocks.filter(hasAnomaly).length], ['에이전트 비중', Object.keys(counts).map(function (k) { return k + ' ' + counts[k]; }).join(' · ') || '—']];
      summary.appendChild(h('div', { class: 'metric-kpis' }, kpis.map(function (x) { return h('div', { class: 'panel kpi' }, h('span', { class: 'muted' }, x[0]), h('strong', null, x[1])); })));
      var share = h('div', { class: 'share-bar' });
      Object.keys(counts).forEach(function (a) { share.appendChild(h('span', { title: a + ' ' + counts[a], style: { width: (blocks.length ? (100 * counts[a] / blocks.length) : 0) + '%', background: agentColor(a) } })); });
      summary.firstChild.lastChild.appendChild(share);
      var infraKeys = Object.keys(infraMap).sort(function (a, b) { return infraMap[b].sec - infraMap[a].sec; });
      summary.appendChild(h('div', { class: 'panel' },
        h('h2', null, '이번 달 에이전트 작업 요약'),
        h('p', { class: 'small muted', style: { margin: '0 0 8px' } }, blocks.length + '개 블록 · 주요 프로젝트: ' + (Object.keys(projects).sort(function (a, b) { return projects[b] - projects[a]; }).slice(0, 5).join(', ') || '없음')),
        infraKeys.length ? h('div', { class: 'infra-summary-list' }, infraKeys.map(function (k) {
          var m = infraMap[k];
          return infraPill(m.name, m.color, m.ip, {
            extra: m.blocks + '블록 · ' + fmtDur(m.sec),
            title: '클릭하여 ' + m.name + ' 필터',
            onclick: function () { $('#cal-collector').value = $('#cal-collector').value === m.id ? '' : (m.id || ''); fetchBlocks(); }
          });
        })) : null));
      var grid = h('div', { class: 'month-grid' }); ['월', '화', '수', '목', '금', '토', '일'].forEach(function (x) { grid.appendChild(h('div', { class: 'month-head' }, x)); });
      var first = state.calRange.start, offset = (first.getDay() + 6) % 7; for (var i = 0; i < offset; i++) grid.appendChild(h('div', { class: 'month-empty' }));
      var daysInMonth = new Date(first.getFullYear(), first.getMonth() + 1, 0).getDate();
      var todayStr = todayISO();
      for (var day = 1; day <= daysInMonth; day++) {
        (function (n) {
          var start = new Date(first.getFullYear(), first.getMonth(), n), end = new Date(first.getFullYear(), first.getMonth(), n + 1);
          var items = blocks.filter(function (b) { return b.start_ts * 1000 >= start && b.start_ts * 1000 < end; });
          var agents = Array.from(new Set(items.map(function (b) { return b.agent; })));
          var dayInfras = {};
          items.forEach(function (b) {
            var k = b.collector_id || b.collector_name;
            if (!dayInfras[k]) dayInfras[k] = { name: b.collector_name || b.collector_id, color: b.collector_color, ip: b.collector_ip };
          });
          var iso = localISO(start);
          grid.appendChild(h('button', { class: 'month-day' + (iso === todayStr ? ' is-today' : ''), type: 'button', onclick: function () { $('#j-date').value = iso; setTab('journal', true); } },
            h('div', { class: 'month-day-head' }, h('strong', null, n), items.length ? h('span', { class: 'small muted mono' }, items.length + '건') : null),
            h('div', { class: 'dots' }, agents.map(function (a) { return h('span', { class: 'dot', style: { background: agentColor(a) }, title: a }); })),
            Object.keys(dayInfras).length ? h('div', { class: 'infra-mini-list' }, Object.keys(dayInfras).slice(0, 2).map(function (k) {
              var inf = dayInfras[k];
              return h('span', { class: 'infra-mini', style: { '--infra': collectorColor(inf.color) }, title: inf.name + (inf.ip ? ' (' + inf.ip + ')' : '') },
                h('span', { class: 'infra-dot' }), inf.name);
            }).concat(Object.keys(dayInfras).length > 2 ? [h('span', { class: 'infra-mini' }, '+' + (Object.keys(dayInfras).length - 2))] : [])) : null,
            h('span', { class: 'small muted' }, items.length ? fmtDur(items.reduce(function (v, b) { return v + (b.duration_sec || 0); }, 0)) + ' · ' + fmtNum(items.reduce(function (v, b) { return v + totalTokens(b.tokens); }, 0)) + ' tok' : ' ')));
        })(day);
      }
      root.appendChild(grid);
    } else renderWeek(root,blocks);
    renderCalSide(state.blocks);
  }
  function localISO(d){return d.getFullYear()+'-'+String(d.getMonth()+1).padStart(2,'0')+'-'+String(d.getDate()).padStart(2,'0');}
  function renderWeek(root,blocks){
    var wrap=h('div',{class:'week-scroll'}), grid=h('div',{class:'week-grid'}); grid.appendChild(h('div',{class:'week-header'},'시간'));
    for(var d=0;d<7;d++){var date=new Date(state.calRange.start); date.setDate(date.getDate()+d); grid.appendChild(h('div',{class:'week-header'},fmtDay(date)));}
    var hours=h('div',{class:'week-hours'}); for(var n=0;n<24;n++)hours.appendChild(h('div',null,String(n).padStart(2,'0')+':00')); grid.appendChild(hours);
    for(var col=0;col<7;col++){(function(c){var day=new Date(state.calRange.start);day.setDate(day.getDate()+c);var end=new Date(day);end.setDate(end.getDate()+1);var lane=h('div',{class:'week-lane'});var items=blocks.filter(function(b){return b.start_ts*1000<end && b.end_ts*1000>=day;}).sort(function(a,b){return a.start_ts-b.start_ts;}); var groups=[]; items.forEach(function(b){var last=groups[groups.length-1];if(!last || b.start_ts>=last.end){last={end:b.end_ts,items:[]};groups.push(last);}last.end=Math.max(last.end,b.end_ts);last.items.push(b);}); groups.forEach(function(g){var ends=[]; g.items.forEach(function(b){var slot=ends.findIndex(function(e){return e<=b.start_ts;});if(slot<0)slot=ends.length;ends[slot]=b.end_ts;b._slot=slot;});g.items.forEach(function(b){var start=Math.max(b.start_ts*1000,day.getTime()),stop=Math.min(Math.max(b.end_ts*1000,start+300000),end.getTime());lane.appendChild(h('button',{class:'week-block',type:'button',style:{top:((start-day)/86400000*100)+'%',height:Math.max((stop-start)/86400000*100,0.4)+'%',left:(b._slot/ends.length*100)+'%',width:(100/ends.length)+'%','--item':agentColor(b.agent)},onclick:function(){openBlock(b.block_id);},title:(b.title||b.project||b.agent)+' · '+(b.collector_name||b.collector_id)+(b.collector_ip?' ('+b.collector_ip+')':'')+' · '+fmtTime(b.start_ts)},h('div',{class:'week-block-head'},h('span',{class:'infra-dot',style:{'--infra':collectorColor(b.collector_color)}}),h('strong',null,b.agent+' · '+(b.collector_name||b.collector_id))),b.collector_ip?h('span',{class:'mono muted'},b.collector_ip):null,h('span',null,b.project||''),h('span',null,b.title||''),h('span',null,fmtTime(b.start_ts)+'–'+fmtTime(b.end_ts))));});});grid.appendChild(lane);})(col);} wrap.appendChild(grid);root.appendChild(wrap);
  }

  function renderCalSide(r) {
    var box = clear($('#cal-token-summary'));
    var by = r.tokens_by_agent || {};
    var keys = Object.keys(by).sort(function (a, b) { return totalTokens(by[b]) - totalTokens(by[a]); });
    var max = keys.length ? totalTokens(by[keys[0]]) : 0;
    if (!keys.length) box.appendChild(h('p', { class: 'muted small' }, '데이터 없음'));
    keys.forEach(function (a) {
      var t = totalTokens(by[a]);
      box.appendChild(h('div', { class: 'token-row' },
        h('span', { class: 'chip', style: { '--chip': agentColor(a) } }, a),
        h('div', { class: 'token-bar' }, h('span', { style: { width: (max ? (t / max * 100) : 0) + '%', '--bar': agentColor(a) } })),
        h('span', { class: 'small', title: '비캐시 ' + fmtNum(nonCache(by[a])) }, fmtNum(t))));
    });
    if (r.total_tokens) box.appendChild(h('p', { class: 'small muted' }, '합계 ' + fmtNum(totalTokens(r.total_tokens)) + ' · 비캐시 ' + fmtNum(nonCache(r.total_tokens))));

    var weekBlocks = asArray(r.blocks), machines = {};
    weekBlocks.forEach(function (b) {
      var k = b.collector_id || b.collector_name || 'unknown';
      if (!machines[k]) machines[k] = { id: b.collector_id, name: b.collector_name || b.collector_id, color: b.collector_color, ip: b.collector_ip, count: 0, sec: 0 };
      machines[k].count++;
      machines[k].sec += (b.duration_sec || 0);
    });
    box.appendChild(h('h2', { style: { 'margin-top': '14px' } }, '이번 주 작업 요약'));
    box.appendChild(h('p', { class: 'small muted' }, weekBlocks.length + '개 블록 · 활성 ' + fmtDur(weekBlocks.reduce(function (n, b) { return n + (b.duration_sec || 0); }, 0))));
    box.appendChild(h('h2', { style: { 'margin-top': '14px' } }, '인프라별 실행 내역'));
    var mKeys = Object.keys(machines).sort(function (a, b) { return machines[b].sec - machines[a].sec; });
    if (!mKeys.length) {
      box.appendChild(h('p', { class: 'small muted' }, '데이터 없음'));
    } else {
      box.appendChild(h('div', { class: 'infra-summary-list' }, mKeys.map(function (k) {
        var m = machines[k];
        return infraPill(m.name, m.color, m.ip, {
          extra: m.count + '건 · ' + fmtDur(m.sec),
          onclick: function () { $('#cal-collector').value = $('#cal-collector').value === m.id ? '' : (m.id || ''); fetchBlocks(); }
        });
      })));
    }
    var ul = clear($('#cal-anomalies'));
    var an = asArray(r.anomalies);
    if (!an.length) an = asArray(r.blocks).filter(hasAnomaly);
    indexBlocks(an, state.calView === 'month');
    if (!an.length) { ul.appendChild(h('li', { class: 'muted', style: { background: 'none', cursor: 'default' } }, '특이사항 없음')); return; }
    an.forEach(function (b) {
      ul.appendChild(h('li', { tabindex: '0', role: 'button', onclick: function () { openBlock(b.block_id); },
        onkeydown: function (e) { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); openBlock(b.block_id); } } },
        h('strong', null, fmtDateTime(b.start_ts) + ' ' + b.agent), h('br'),
        asArray(b.anomalies).map(function (a) { return a.label || a.code; }).join(', ')));
    });
  }

  // ---------------------------------------------------------------- block modal
  function oneLine(b) {
    var host = (b.collector_name || b.collector_id) + (b.collector_ip ? ' (' + b.collector_ip + ')' : '');
    var parts = [b.agent + ' @ ' + host, fmtTime(b.start_ts) + '~' + fmtTime(b.end_ts), fmtDur(b.duration_sec)];
    if (b.project) parts.push(b.project);
    parts.push(fmtNum(totalTokens(b.tokens)) + ' tok');
    return parts.join(' · ');
  }

  function openBlock(id) {
    var b = state.blockIndex[id];
    if (!b) return;
    renderBlock(b);
    $('#block-modal').hidden = false;
    $('#block-modal .icon-btn').focus();
  }

  function renderBlock(b) {
    $('#block-title').textContent = b.title || b.project || '작업 블록';
    var body = clear($('#block-body'));
    var t = b.tokens || {};
    var tools = b.tools || {};
    var toolKeys = Object.keys(tools).sort(function (x, y) { return tools[y] - tools[x]; });
    var files = asArray(b.files_touched);
    var anomalies = asArray(b.anomalies);
    var llmLabel = { none: '없음', pending: '요약 대기', done: '완료', failed: '실패' }[b.llm_status] || b.llm_status || '없음';

    body.appendChild(h('div', { class: 'oneline' }, oneLine(b)));
    body.appendChild(h('div', { class: 'chips', style: { 'margin-top': '8px' } },
      infraPill(b.collector_name || b.collector_id, b.collector_color, b.collector_ip),
      h('span', { class: 'chip', style: { '--chip': agentColor(b.agent) } }, b.agent),
      h('span', { class: 'chip' }, '스레드 ' + (1 + asArray(b.child_thread_ids).length) + ' (부모 1 + 자식 ' + asArray(b.child_thread_ids).length + ')'),
      asArray(b.gateways).map(function (g) { return h('span', { class: 'chip', style: { '--chip': 'var(--accent)' } }, 'gw:' + g); }),
      asArray(b.models).map(function (m) { return h('span', { class: 'chip' }, m); }),
      b.git_branch ? h('span', { class: 'chip' }, '⎇ ' + b.git_branch) : null,
      b.errors ? h('span', { class: 'chip', style: { '--chip': 'var(--s-error)' } }, '오류 ' + b.errors) : null,
      h('span', { class: 'chip' }, '이벤트 ' + (b.event_count || 0))));

    if (anomalies.length) {
      body.appendChild(h('div', { class: 'section' }, h('h3', null, '특이사항'),
        h('ul', { class: 'anomaly-list' }, anomalies.map(function (a) {
          return h('li', { style: { cursor: 'default' } }, h('strong', null, a.label || a.code), a.details ? ' — ' + a.details : '');
        }))));
    }

    body.appendChild(h('div', { class: 'section' }, h('h3', null, '토큰'),
      h('table', { class: 'token-table' },
        h('thead', null, h('tr', null, ['input', 'output', 'cache_read', 'cache_write', 'reasoning', '합계'].map(function (k) { return h('th', null, k); }))),
        h('tbody', null, h('tr', null,
          [t.input, t.output, t.cache_read, t.cache_write, t.reasoning, totalTokens(t)].map(function (v) { return h('td', null, fmtNum(v)); }))))));

    body.appendChild(h('div', { class: 'section' }, h('h3', null, '도구 사용'),
      toolKeys.length ? h('div', { class: 'chips' }, toolKeys.map(function (k) { return h('span', { class: 'chip' }, k + ' ×' + tools[k]); }))
        : h('p', { class: 'muted small' }, '기록 없음')));

    body.appendChild(h('div', { class: 'section' }, h('h3', null, '변경 파일 (' + files.length + ')'),
      files.length ? h('ul', { class: 'files' }, files.map(function (f) { return h('li', null, f); })) : h('p', { class: 'muted small' }, '기록 없음')));

    body.appendChild(h('div', { class: 'section' }, h('h3', null, '규칙 요약'), h('p', { class: 'summary-text' }, b.rule_summary || '-')));

    var resBtn = h('button', { class: 'btn btn-sm', type: 'button' }, '재요약');
    resBtn.addEventListener('click', function () {
      resBtn.disabled = true;
      api('POST', '/blocks/' + encodeURIComponent(b.block_id) + '/resummarize').then(function (res) {
        invalidateCache('/blocks');
        invalidateCache('/journal');
        var nb = res && (res.block || (res.block_id ? res : null));
        if (nb) { state.blockIndex[nb.block_id] = nb; renderBlock(nb); }
        else { b.llm_status = 'pending'; renderBlock(b); }
        toast('재요약을 요청했습니다');
      }).catch(function (e) {
        resBtn.disabled = false;
        toast('재요약 실패: ' + e.message, true);
      });
    });
    body.appendChild(h('div', { class: 'section' },
      h('div', { class: 'modal-head' }, h('h3', null, 'LLM 요약 · ' + llmLabel), resBtn),
      b.llm_summary ? h('p', { class: 'summary-text' }, b.llm_summary) : h('p', { class: 'muted small' }, 'LLM 요약이 없습니다. 설정에서 LLM을 활성화하거나 [재요약]을 누르세요.'),
      b.llm_notes ? h('p', { class: 'summary-text small muted' }, b.llm_notes) : null));

    body.appendChild(h('div', { class: 'section small muted mono' }, b.block_id + ' · root ' + b.root_thread_id));
  }

  // ---------------------------------------------------------------- journal
  function renderJournal(r) {
    var list = clear($('#journal-list'));
    state.journal = r || {};
    var blocks = asArray(state.journal.blocks).slice().sort(function (a, b) { return a.start_ts - b.start_ts; });
    indexBlocks(blocks, false);
    var infra = {};
    blocks.forEach(function (b) {
      var k = b.collector_id || b.collector_name || 'unknown';
      if (!infra[k]) infra[k] = { id: b.collector_id, name: b.collector_name || b.collector_id, color: b.collector_color, ip: b.collector_ip, sec: 0, count: 0 };
      infra[k].sec += (b.duration_sec || 0);
      infra[k].count++;
    });
    var jInfraKeys = Object.keys(infra).sort(function (a, b) { return infra[b].sec - infra[a].sec; });
    clear($('#journal-summary')).appendChild(h('div', { class: 'panel' },
      h('h2', null, '오늘의 에이전트 작업 요약'),
      h('p', { style: { margin: '0 0 10px' } }, blocks.length + '개 블록 · 총 ' + fmtNum(totalTokens(state.journal.total_tokens)) + ' 토큰 (비캐시 ' + fmtNum(nonCache(state.journal.total_tokens)) + ')'),
      h('h2', null, '오늘의 인프라 분포'),
      jInfraKeys.length ? h('div', { class: 'infra-summary-list' }, jInfraKeys.map(function (k) {
        var inf = infra[k];
        return infraPill(inf.name, inf.color, inf.ip, {
          extra: inf.count + '블록 · ' + fmtDur(inf.sec),
          title: '클릭하여 ' + inf.name + ' 필터',
          onclick: function () { $('#j-collector').value = $('#j-collector').value === inf.id ? '' : (inf.id || ''); loadJournal(); }
        });
      })) : h('p', { class: 'small muted' }, '데이터 없음')));
    if (!blocks.length) { list.appendChild(h('div', { class: 'empty' }, '해당 날짜의 일지가 없습니다.')); return; }
    var lastGroup = ''; blocks.forEach(function (b) {
      var hour = Number(safeTZ(function (z) { return new Intl.DateTimeFormat('en-GB', { hour: '2-digit', hour12: false, timeZone: z }).format(new Date(b.start_ts * 1000)); })); var group = hour >= 6 && hour < 12 ? '오전 (06:00–12:00)' : hour >= 12 && hour < 18 ? '오후 (12:00–18:00)' : '밤 / 심야 (18:00–06:00)'; if (group !== lastGroup) { list.appendChild(h('h2', { class: 'timeline-heading' }, group)); lastGroup = group; }
      list.appendChild(h('article', { class: 'jcard', tabindex: '0', onclick: function (e) { if (!e.target.closest('button')) openBlock(b.block_id); }, onkeydown: function (e) { if (e.key === 'Enter') openBlock(b.block_id); }, style: { '--item': agentColor(b.agent) } },
        h('div', { class: 'jcard-meta-row' },
          h('span', { class: 'meta' }, fmtTime(b.start_ts) + ' – ' + fmtTime(b.end_ts) + ' · ' + fmtDur(b.duration_sec)),
          infraPill(b.collector_name || b.collector_id, b.collector_color, b.collector_ip)),
        h('h3', null, b.agent + (b.title ? ' · ' + b.title : '') + (b.project ? ' [' + b.project + ']' : '')),
        h('p', null, b.llm_summary || b.rule_summary || ''),
        asArray(b.anomalies).length ? h('p', { class: 'small error' }, '⚠ ' + asArray(b.anomalies).map(function (a) { return a.label || a.code; }).join(', ')) : null,
        h('div', { class: 'btn-row', style: { 'margin-top': '8px' } },
          h('span', { class: 'small muted' }, fmtNum(totalTokens(b.tokens)) + ' tok · 파일 ' + asArray(b.files_touched).length),
          h('button', { class: 'btn btn-ghost btn-sm', type: 'button', onclick: function () { openBlock(b.block_id); } }, '상세'))));
    });
  }

  function loadJournal(e, force) {
    if (e && e.preventDefault) e.preventDefault();
    var forceRefresh = force === true;
    var dateEl = $('#j-date');
    if (!dateEl.value) dateEl.value = todayISO();
    var params = { date: dateEl.value, collector: $('#j-collector').value, agent: $('#j-agent').value, q: $('#j-q').value.trim() };
    var path = '/journal' + qs(params);
    var seq = ++state.journalSeq;
    var list = $('#journal-list');
    if (forceRefresh || !cacheGet(path, CACHE_TTL_DATA)) {
      clear(list).appendChild(h('p', { class: 'muted' }, '불러오는 중…'));
    }
    return cachedGet(path, CACHE_TTL_DATA, {
      force: forceRefresh,
      onRefresh: function (fresh) {
        if (seq === state.journalSeq && state.tab === 'journal') renderJournal(fresh);
      }
    }).then(function (r) {
      if (seq !== state.journalSeq) return;
      renderJournal(r);
    }).catch(function (err) {
      if (seq === state.journalSeq) clear(list).appendChild(h('div', { class: 'empty' }, '일지를 불러오지 못했습니다: ' + err.message));
    });
  }

  function journalMarkdown() {
    var r = state.journal || {};
    var blocks = asArray(r.blocks).slice().sort(function (a, b) { return a.start_ts - b.start_ts; });
    var date = $('#j-date').value || todayISO();
    var out = ['# AgentLog 작업일지 — ' + date, '',
      '- 블록 ' + blocks.length + '개 · 총 토큰 ' + totalTokens(r.total_tokens).toLocaleString('en-US') + ' (비캐시 ' + nonCache(r.total_tokens).toLocaleString('en-US') + ')', ''];
    blocks.forEach(function (b) {
      out.push('## ' + fmtTime(b.start_ts) + '–' + fmtTime(b.end_ts) + ' · ' + b.agent + ' @ ' + (b.collector_name || b.collector_id) + (b.collector_ip ? ' (' + b.collector_ip + ')' : '') + (b.title ? ' · ' + b.title : ''));
      if (b.project) out.push('- 프로젝트: ' + b.project);
      out.push('- 토큰: ' + totalTokens(b.tokens).toLocaleString('en-US') + ' (in ' + (b.tokens.input || 0) + ' / out ' + (b.tokens.output || 0) + ' / cache_r ' + (b.tokens.cache_read || 0) + ' / cache_w ' + (b.tokens.cache_write || 0) + ' / reasoning ' + (b.tokens.reasoning || 0) + ')');
      if (asArray(b.files_touched).length) out.push('- 변경 파일: ' + asArray(b.files_touched).map(function (f) { return '`' + f + '`'; }).join(', '));
      if (asArray(b.anomalies).length) out.push('- 특이사항: ' + asArray(b.anomalies).map(function (a) { return a.label || a.code; }).join(', '));
      out.push('');
      out.push(b.llm_summary || b.rule_summary || '');
      out.push('');
    });
    return out.join('\n');
  }
  function journalExport() {
    var blob = new Blob([journalMarkdown()], { type: 'text/markdown;charset=utf-8' });
    var a = h('a', { href: URL.createObjectURL(blob), download: 'agentlog-' + ($('#j-date').value || todayISO()) + '.md' });
    document.body.appendChild(a);
    a.click();
    setTimeout(function () { URL.revokeObjectURL(a.href); a.remove(); }, 0);
  }

  // ---------------------------------------------------------------- batch CSV / Excel export
  function parseContentDispositionFilename(header) {
    if (!header) return '';
    var mStar = /filename\*\s*=\s*(?:UTF-8''|utf-8'')([^;\r\n]+)/i.exec(header);
    if (mStar && mStar[1]) {
      try { return decodeURIComponent(mStar[1].trim().replace(/^"|"$/g, '')); } catch (e) { return mStar[1].trim(); }
    }
    var m = /filename\s*=\s*"([^"]+)"|filename\s*=\s*([^;\r\n]+)/i.exec(header);
    if (m) return (m[1] || m[2] || '').trim();
    return '';
  }

  function setBtnBusy(btn, busy, busyLabel) {
    if (!btn) return;
    var titleEl = $('.exp-btn-title', btn);
    if (busy) {
      btn.dataset.origLabel = titleEl ? titleEl.textContent : btn.textContent;
      btn.disabled = true;
      if (titleEl) titleEl.textContent = busyLabel || '생성 중…';
      else btn.textContent = busyLabel || '생성 중…';
    } else {
      btn.disabled = false;
      if (btn.dataset.origLabel !== undefined) {
        if (titleEl) titleEl.textContent = btn.dataset.origLabel;
        else btn.textContent = btn.dataset.origLabel;
        delete btn.dataset.origLabel;
      }
    }
  }

  function downloadExport(params, triggerBtn) {
    var modalBtns = $all('#export-modal .exp-submit');
    modalBtns.forEach(function (b) { b.disabled = true; });
    setBtnBusy(triggerBtn, true, '파일 생성 중…');
    return fetch(API + '/export' + qs(params), {
      method: 'GET',
      credentials: 'same-origin',
      headers: { 'Accept': '*/*' }
    }).then(function (res) {
      if (res.status === 401) {
        showLogin();
        throw new Error('로그인이 필요합니다');
      }
      if (!res.ok) {
        return res.text().then(function (txt) {
          var data = null;
          if (txt) { try { data = JSON.parse(txt); } catch (e) {} }
          var msg = (data && (data.error || data.message)) || txt || ('HTTP ' + res.status);
          throw new Error(msg);
        });
      }
      var ext = params.format === 'csv' ? 'csv' : 'xlsx';
      var fallback = params.date
        ? 'agentlog-' + params.date + '.' + ext
        : 'agentlog-' + (params.from || todayISO()) + '-' + (params.to || todayISO()) + '.' + ext;
      var filename = parseContentDispositionFilename(res.headers.get('Content-Disposition')) || fallback;
      return res.blob().then(function (blob) {
        var url = URL.createObjectURL(blob);
        var a = h('a', { href: url, download: filename });
        document.body.appendChild(a);
        a.click();
        setTimeout(function () { URL.revokeObjectURL(url); a.remove(); }, 100);
        toast('다운로드를 시작했습니다: ' + filename);
      });
    }).catch(function (err) {
      if (err && err.message !== '로그인이 필요합니다') {
        toast('추출 실패: ' + err.message, true);
      }
    }).then(function () {
      setBtnBusy(triggerBtn, false);
      modalBtns.forEach(function (b) { b.disabled = false; });
    });
  }

  function journalQuickExport(fmt, triggerBtn) {
    var date = $('#j-date').value || todayISO();
    var params = fmt === 'csv'
      ? { format: 'csv', date: date, collector: $('#j-collector').value, agent: $('#j-agent').value, q: $('#j-q').value.trim() }
      : { format: 'xlsx', date: date, collector: $('#j-collector').value, agent: $('#j-agent').value, q: $('#j-q').value.trim() };
    return downloadExport(params, triggerBtn);
  }

  function applyExportPreset(preset) {
    var today = todayISO();
    var d = parseISO(today);
    var from = today, to = today;
    if (preset === 'today') {
      from = today; to = today;
    } else if (preset === '7d') {
      from = shiftISO(today, -6); to = today;
    } else if (preset === 'this-month' && d) {
      from = formatUTCISO(new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), 1, 12)));
      to = today;
    } else if (preset === 'last-month' && d) {
      from = formatUTCISO(new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth() - 1, 1, 12)));
      to = formatUTCISO(new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), 0, 12)));
    } else if (preset === '30d') {
      from = shiftISO(today, -29); to = today;
    } else if (preset === '90d') {
      from = shiftISO(today, -89); to = today;
    }
    $('#exp-from').value = from;
    $('#exp-to').value = to;
    $all('#exp-presets .exp-preset').forEach(function (b) {
      b.setAttribute('aria-pressed', String(b.dataset.preset === preset));
    });
    updateExportRangeInfo();
  }

  function updateExportRangeInfo() {
    var from = $('#exp-from').value;
    var to = $('#exp-to').value;
    var info = $('#exp-range-info');
    var err = $('#exp-error');
    err.hidden = true;
    if (!from || !to) {
      info.textContent = '시작일과 종료일을 선택하세요 (최대 366일).';
      return false;
    }
    var diff = isoDiffDays(from, to);
    if (isNaN(diff) || diff < 0) {
      info.textContent = '선택 기간: ' + from + ' ~ ' + to;
      err.textContent = '종료일은 시작일과 같거나 이후여야 합니다.';
      err.hidden = false;
      return false;
    }
    var days = diff + 1;
    info.textContent = '선택 기간: ' + from + ' ~ ' + to + ' (' + days + '일 · 최대 366일)';
    if (days > 366) {
      err.textContent = '한 번에 최대 366일까지만 추출할 수 있습니다.';
      err.hidden = false;
      return false;
    }
    return true;
  }

  function openExportModal(prefill) {
    prefill = prefill || {};
    state.exportIdleGap = prefill.idle_gap || '';
    $('#exp-project').value = prefill.project || '';
    $('#exp-q').value = prefill.q || '';
    $('#exp-agent').value = prefill.agent || '';
    if (prefill.preset) {
      applyExportPreset(prefill.preset);
    } else {
      var today = todayISO();
      $('#exp-from').value = prefill.from || today;
      $('#exp-to').value = prefill.to || prefill.from || today;
      $all('#exp-presets .exp-preset').forEach(function (b) { b.setAttribute('aria-pressed', 'false'); });
      updateExportRangeInfo();
    }
    $('#export-modal').hidden = false;
    ensureCollectors().then(function () {
      $('#exp-collector').value = prefill.collector || '';
    });
    setTimeout(function () { $('#exp-from').focus(); }, 0);
  }

  function submitExportModal(fmt, triggerBtn) {
    if (!updateExportRangeInfo()) {
      toast($('#exp-error').textContent || '추출 기간을 확인하세요', true);
      return;
    }
    var base = {
      from: $('#exp-from').value,
      to: $('#exp-to').value,
      collector: $('#exp-collector').value,
      agent: $('#exp-agent').value,
      project: $('#exp-project').value.trim(),
      q: $('#exp-q').value.trim(),
      idle_gap: state.exportIdleGap || ''
    };
    var params = fmt === 'csv'
      ? Object.assign({ format: 'csv' }, base)
      : Object.assign({ format: 'xlsx' }, base);
    return downloadExport(params, triggerBtn);
  }

  // ---------------------------------------------------------------- devices / pairing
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
      var box = $('#pair-result');
      box.hidden = false;
      $('#pair-code').textContent = r.code;
      var cmds = clear($('#pair-cmds'));
      pairCommands(r.code).forEach(function (c) {
        cmds.appendChild(h('div', { class: 'cmd' },
          h('span', { class: 'cmd-label' }, c[0]),
          h('code', null, c[1]),
          h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { copyText(c[1]); } }, '복사')));
      });
      clearInterval(state.pairTimer);
      var tick = function () {
        var left = Math.floor(r.expires_at - Date.now() / 1000);
        var cd = $('#pair-countdown');
        if (left <= 0) {
          cd.textContent = '만료됨';
          $('#pair-code').style.opacity = '.4';
          clearInterval(state.pairTimer);
          loadDevices();
          return;
        }
        $('#pair-code').style.opacity = '';
        cd.textContent = Math.floor(left / 60) + ':' + String(left % 60).padStart(2, '0');
        if (left % 10 === 0) loadDevices(); // pick up new pending collectors
      };
      tick();
      state.pairTimer = setInterval(tick, 1000);
    }).catch(function (e) { toast('코드 발급 실패: ' + e.message, true); });
  }

  function loadDevices() {
    return loadCollectors().then(renderDevices).catch(function (e) {
      clear($('#device-list')).appendChild(h('div', { class: 'empty' }, '기기 목록을 불러오지 못했습니다: ' + e.message));
    });
  }

  function renderDevices() {
    var pending = state.collectors.filter(function (c) { return !c.approved && !c.revoked; });
    var approved = state.collectors.filter(function (c) { return c.approved || c.revoked; });

    var pl = clear($('#pending-list'));
    if (!pending.length) pl.appendChild(h('p', { class: 'muted small' }, '승인 대기 중인 기기가 없습니다.'));
    pending.forEach(function (c) {
      var nameIn = h('input', { type: 'text', value: c.name || c.hostname || '', 'aria-label': '기기 이름', maxlength: '100' });
      var colorIn = h('input', { type: 'color', value: collectorColor(c.color || randomColor()), 'aria-label': '기기 색상' });
      pl.appendChild(h('div', { class: 'row' },
        h('div', null,
          h('div', { class: 'btn-row', style: { gap: '6px' } }, h('strong', null, c.hostname || c.id), c.last_ip ? h('span', { class: 'ip-tag' }, c.last_ip) : null),
          h('div', { class: 'small muted' }, [c.os, c.arch, c.collector_version && 'v' + c.collector_version, fmtAgo(c.created_at)].filter(Boolean).join(' · '))),
        h('div', { class: 'row-inputs' }, nameIn, colorIn,
          h('button', { class: 'btn btn-primary btn-sm', type: 'button', onclick: function () {
            api('POST', '/collectors/' + encodeURIComponent(c.id) + '/approve', { name: nameIn.value.trim(), color: colorIn.value })
              .then(function () { invalidateCache(); toast('승인했습니다'); loadDevices(); })
              .catch(function (e) { toast('승인 실패: ' + e.message, true); });
          } }, '승인'),
          deleteBtn(c))));
    });

    var dl = clear($('#device-list'));
    if (!approved.length) dl.appendChild(h('p', { class: 'muted small' }, '등록된 기기가 없습니다.'));
    approved.forEach(function (c) {
      var tokenBox = h('div', { hidden: true });
      var editBox = h('div', { hidden: true });
      editBox.appendChild(buildCollectorEditor(c, function () { loadDevices(); }));
      dl.appendChild(h('div', { class: 'row', style: { 'border-left': '4px solid ' + collectorColor(c.color) } },
        h('div', null,
          h('div', { class: 'btn-row' },
            infraPill(collectorLabel(c), c.color, c.last_ip),
            c.revoked ? h('span', { class: 'badge', style: { '--badge': STATUS.error.color } }, '폐기됨') : statusBadge(c.status, c)),
          h('div', { class: 'small muted', style: { margin: '6px 0' } }, [c.hostname && ('호스트 ' + c.hostname), c.os && c.os + '/' + c.arch, '하트비트 ' + fmtAgo(c.last_heartbeat_at), '수집 ' + fmtAgo(c.last_ingest_at), '오늘 토큰 ' + fmtNum(totalTokens(c.today_tokens)), 'outbox ' + (c.outbox_pending || 0), asArray(c.active_agents).length && ('에이전트 ' + asArray(c.active_agents).join(', '))].filter(Boolean).join(' · ')),
          editBox,
          tokenBox),
        h('div', { class: 'row-inputs' },
          h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { editBox.hidden = !editBox.hidden; } }, '이름·색상 편집'),
          h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { openDrawer(c.id); } }, '런타임 상세'),
          c.revoked ? null : h('button', { class: 'btn btn-sm', type: 'button', onclick: function () {
            if (!confirm(collectorLabel(c) + '의 토큰을 재발급할까요? 기존 토큰은 즉시 무효화됩니다.')) return;
            api('POST', '/collectors/' + encodeURIComponent(c.id) + '/rotate').then(function (r) {
              clear(tokenBox).appendChild(h('div', null,
                h('p', { class: 'small', style: { color: 'var(--s-delayed)', margin: '8px 0 4px' } }, '새 토큰은 지금 한 번만 표시됩니다. 엣지 설정에 반영하세요.'),
                h('div', { class: 'token-once' }, r.token),
                h('button', { class: 'btn btn-sm', type: 'button', style: { 'margin-top': '6px' }, onclick: function () { copyText(r.token); } }, '토큰 복사')));
              tokenBox.hidden = false;
            }).catch(function (e) { toast('재발급 실패: ' + e.message, true); });
          } }, '토큰 재발급'),
          c.revoked ? null : h('button', { class: 'btn btn-danger btn-sm', type: 'button', onclick: function () {
            if (!confirm(collectorLabel(c) + '을(를) 폐기할까요? 이 기기는 더 이상 수집 데이터를 보낼 수 없습니다.')) return;
            api('POST', '/collectors/' + encodeURIComponent(c.id) + '/revoke').then(function () { invalidateCache(); toast('폐기했습니다'); loadDevices(); })
              .catch(function (e) { toast('폐기 실패: ' + e.message, true); });
          } }, '폐기'),
          deleteBtn(c))));
    });
  }

  function deleteBtn(c) {
    return h('button', { class: 'btn btn-danger btn-sm', type: 'button', onclick: function () {
      if (!confirm(collectorLabel(c) + '을(를) 삭제할까요? 되돌릴 수 없습니다.')) return;
      api('DELETE', '/collectors/' + encodeURIComponent(c.id)).then(function () { invalidateCache(); toast('삭제했습니다'); loadDevices(); })
        .catch(function (e) { toast('삭제 실패: ' + e.message, true); });
    } }, '삭제');
  }

  function randomColor() {
    var palette = ['#3b82f6', '#22a559', '#d97757', '#e5a00d', '#e2477e', '#0ea5a4', '#8b6cf0', '#64748b'];
    return palette[Math.floor(Math.random() * palette.length)];
  }

  // BI and server logs are built exclusively with DOM text nodes.
  function table(headers, rows) { return h('table',{class:'data-table'},h('thead',null,h('tr',null,headers.map(function(x){return h('th',null,x);}))),h('tbody',null,rows)); }
  function pct(n){return (Number(n)||0).toFixed(1)+'%';}
  function renderMetrics(m) {
    m = m || {};
    var k = clear($('#metric-kpis')); [['캐시 적중률 및 절감', pct(m.cache_hit_rate), fmtNum(m.cache_saved_tokens) + ' 토큰 절감'], ['평균 작업 블록 길이', fmtDur(m.avg_block_duration_sec), fmtNum(m.total_blocks) + ' 블록'], ['도구 호출 성공률', pct(m.tool_success_rate), fmtNum(m.total_tool_calls) + '회 호출 · 오류 ' + fmtNum(m.total_errors)], ['멀티 인프라 병렬도', fmtNum(m.parallelism_peak), fmtNum(m.active_collectors) + '개 기기']].forEach(function (v) { k.appendChild(h('div', { class: 'panel kpi' }, h('span', { class: 'muted' }, v[0]), h('strong', null, v[1]), h('small', { class: 'muted' }, v[2]))); });
    var trend = clear($('#metric-trend')), days = asArray(m.daily_trend), max = Math.max.apply(null, [1].concat(days.map(function (x) { return (x.non_cache_tokens || 0) + (x.cache_read_tokens || 0); }))); days.forEach(function (x) { var bar = h('div', { class: 'trend-item', title: x.date + ' · 일반 ' + fmtNum(x.non_cache_tokens) + ' · 캐시 읽기 ' + fmtNum(x.cache_read_tokens) }); bar.appendChild(h('div', { class: 'trend-bars' }, h('div', { class: 'trend-normal', style: { height: ((x.non_cache_tokens || 0) / max * 100) + '%' } }), h('div', { class: 'trend-cache', style: { height: ((x.cache_read_tokens || 0) / max * 100) + '%' } }))); bar.appendChild(h('small', null, x.date.slice(5))); trend.appendChild(bar); });
    var agents = clear($('#metric-agents')); asArray(m.agent_efficiency).forEach(function (a) { agents.appendChild(h('div', { class: 'metric-agent' }, h('div', { class: 'row-between' }, h('strong', null, a.agent), h('span', { class: 'mono' }, pct(a.share_pct))), h('div', { class: 'token-bar' }, h('span', { style: { width: Math.max(0, Math.min(100, a.share_pct || 0)) + '%', '--bar': agentColor(a.agent) } })), h('small', { class: 'muted' }, a.blocks + ' 블록 · ' + fmtDur(a.active_sec) + ' · 일반 ' + fmtNum(nonCache(a.tokens)) + ' · 캐시 ' + fmtNum((a.tokens || {}).cache_read) + ' · 적중 ' + pct(a.cache_hit_rate)))); });
    var infra = clear($('#metric-infra')); infra.appendChild(table(['인프라 (IP)'].concat(Array.from({ length: 24 }, function (_, i) { return String(i).padStart(2, '0'); })).concat(['활성 시간', '토큰']), asArray(m.infra_hourly).map(function (x) { var maxHour = Math.max.apply(null, [1].concat(x.hourly_minutes || [])); return h('tr', null, h('td', null, infraPill(x.collector_name || x.collector_id, x.collector_color, x.collector_ip)), (x.hourly_minutes || []).map(function (v, i) { return h('td', { class: 'heat-cell', title: String(i) + '시 · ' + v + '분', style: { background: 'rgba(16,185,129,' + (v ? (0.15 + 0.75 * v / maxHour) : 0) + ')' } }, ' '); }), h('td', null, fmtDur(x.active_sec)), h('td', null, fmtNum(totalTokens(x.tokens)))); })));
    var proj = clear($('#metric-projects')); proj.appendChild(table(['프로젝트', '에이전트', '블록', '활성 시간', '토큰', '도구 호출', '오류'], asArray(m.project_metrics).map(function (x) { return h('tr', null, [x.project, asArray(x.agents).join(', '), x.blocks, fmtDur(x.active_sec), fmtNum(totalTokens(x.tokens)), x.tool_calls, x.errors].map(function (v) { return h('td', null, v); })); })));
  }

  function loadMetrics(force) {
    var forceRefresh = force === true;
    var params = { days: state.metricDays || 14, collector: $('#metric-collector').value, agent: $('#metric-agent').value };
    $all('#metric-period button').forEach(function (b) { b.setAttribute('aria-pressed', String(Number(b.dataset.days) === params.days)); });
    var seq = ++state.metricSeq;
    var path = '/metrics' + qs(params);
    return cachedGet(path, CACHE_TTL_DATA, {
      force: forceRefresh,
      onRefresh: function (fresh) {
        if (seq === state.metricSeq && state.tab === 'analytics' && !$('#analytics-bi').hidden) renderMetrics(fresh);
      }
    }).then(function (m) {
      if (seq !== state.metricSeq) return;
      renderMetrics(m);
    }).catch(function (e) { if (seq === state.metricSeq) toast('메트릭 조회 실패: ' + e.message, true); });
  }
  function loadLogs(){
    clearInterval(state.logTimer); if($('#log-auto').checked && state.tab==='analytics' && !$('#analytics-logs').hidden)state.logTimer=setInterval(loadLogs,5000);
    return api('GET','/logs'+qs({level:state.logLevel||'',event:$('#log-event').value,q:$('#log-q').value.trim(),limit:200})).then(function(r){
      var levels=clear($('#log-levels'));['ALL','INFO','WARN','ERROR','DEBUG'].forEach(function(level){var count=level==='ALL'?r.total_buffered:(r.counts||{})[level]||0;levels.appendChild(h('button',{class:'btn',type:'button','aria-pressed':String((state.logLevel||'ALL')===level),onclick:function(){state.logLevel=level==='ALL'?'':level;loadLogs();}},level+' '+count));});
      var rows=[];asArray(r.entries).forEach(function(entry){var detail=h('tr',{hidden:true},h('td',{colspan:5},h('pre',null,JSON.stringify(entry.attrs||{},null,2))));var row=h('tr',{class:'log-row',tabindex:'0',onclick:function(){detail.hidden=!detail.hidden;},onkeydown:function(e){if(e.key==='Enter'||e.key===' '){e.preventDefault();detail.hidden=!detail.hidden;}}},h('td',null,entry.seq),h('td',null,entry.time),h('td',null,h('span',{class:'badge'},entry.level)),h('td',null,entry.msg),h('td',null,Object.entries(entry.attrs||{}).map(function(v){return v[0]+'='+String(v[1]);}).join(' · ')));rows.push(row,detail);});clear($('#log-table')).appendChild(table(['#Seq','시각','레벨','이벤트','핵심 속성'],rows));
    }).catch(function(e){toast('로그 조회 실패: '+e.message,true);});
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
      f.outbox_alert_threshold.value = s.outbox_alert_threshold || 100;
      f.llm_enabled.checked = !!llm.enabled;
      f.llm_base_url.value = llm.base_url || '';
      f.llm_api_key.value = '';
      $('#llm-key-hint').textContent = llm.has_api_key ? '저장된 키가 있습니다. 비워두면 기존 키를 유지합니다.' : '저장된 키가 없습니다.';
      f.llm_model.value = llm.model || '';
      f.llm_schedule.value = llm.schedule || 'hourly';
      f.llm_include_snippets.checked = llm.include_snippets !== false;
      f.llm_custom_prompt.value = llm.custom_prompt || '';
    }).catch(function (e) { $('#settings-status').textContent = '설정을 불러오지 못했습니다: ' + e.message; });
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
    var info = src === 'db' ? { text: '웹 UI 설정 비밀번호 사용 중', color: 'var(--s-online)' }
      : src === 'env' ? { text: '초기 환경변수 비밀번호 사용 중 — 변경 권장', color: 'var(--s-delayed)' }
      : src === 'none' ? { text: '설정된 비밀번호 없음', color: 'var(--s-error)' }
      : null;
    if (info) {
      badge.textContent = info.text;
      badge.style.setProperty('--badge', info.color);
      badge.hidden = false;
    } else {
      badge.hidden = true;
    }
  }

  function refreshAuthStatus() {
    return api('GET', '/auth/status').then(function (s) {
      if (s) state.auth = s;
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

  // ---------------------------------------------------------------- theme / modals
  function toggleTheme() {
    var cur = document.documentElement.getAttribute('data-theme') === 'light' ? 'dark' : 'light';
    document.documentElement.setAttribute('data-theme', cur);
    try { localStorage.setItem('agentlog.theme', cur); } catch (e) {}
  }
  function closeOverlay(id) { $('#' + id).hidden = true; }

  // ---------------------------------------------------------------- wiring
  var debounceTimer = null;
  function debounced(fn, ms) { clearTimeout(debounceTimer); debounceTimer = setTimeout(fn, ms); }

  function wire() {
    $all('.tab').forEach(function (b) { b.addEventListener('click', function () { setTab(b.dataset.tab, true); }); });
    window.addEventListener('popstate', function () { setTab(tabFromLocation(), false); });
    $('#theme-toggle').addEventListener('click', toggleTheme);
    $('#mobile-menu').addEventListener('click',function(){ $('#sidebar').classList.toggle('open'); });
    $('#sidebar-collapse').addEventListener('click',function(){document.body.classList.toggle('sidebar-collapsed');});
    $all('.journal-calendar-view').forEach(function(b){b.addEventListener('click',function(){state.calDate=new Date(($('#j-date').value || todayISO())+'T12:00:00');state.calView=b.dataset.view;setTab('calendar',true);});});
    $all('.cal-view').forEach(function(b){b.addEventListener('click',function(){if(b.dataset.view==='day'){ $('#j-date').value=localISO(state.calDate || new Date());setTab('journal',true);return;}state.calView=b.dataset.view;updateRange();fetchBlocks();});});
    function moveCalendar(n){var d=state.calDate || new Date();state.calDate=state.calView==='month'?new Date(d.getFullYear(),d.getMonth()+n,1):new Date(d.getFullYear(),d.getMonth(),d.getDate()+n*7);updateRange();fetchBlocks();}
    $('#cal-prev').addEventListener('click',function(){moveCalendar(-1);}); $('#cal-next').addEventListener('click',function(){moveCalendar(1);}); $('#cal-today').addEventListener('click',function(){state.calDate=new Date();updateRange();fetchBlocks();});
    $all('.analytics-tab').forEach(function (b) {
      b.addEventListener('click', function () {
        var logs = b.dataset.panel === 'logs';
        $all('.analytics-tab').forEach(function (x) { x.setAttribute('aria-pressed', String(x === b)); });
        $('#analytics-bi').hidden = logs;
        $('#analytics-logs').hidden = !logs;
        clearInterval(state.logTimer);
        if (logs) loadLogs();
        else loadMetrics();
      });
    });
    $all('#metric-period button').forEach(function(b){b.addEventListener('click',function(){state.metricDays=Number(b.dataset.days);loadMetrics();});});
    $('#metric-agent').addEventListener('change',loadMetrics);$('#metric-collector').addEventListener('change',loadMetrics);
    $('#log-event').addEventListener('change',loadLogs);$('#log-q').addEventListener('input',function(){debounced(loadLogs,250);});$('#log-refresh').addEventListener('click',loadLogs);$('#log-auto').addEventListener('change',loadLogs);
    $('#logout-btn').addEventListener('click', onLogout);
    $('#login-form').addEventListener('submit', onLogin);

    document.addEventListener('click', function (e) {
      var c = e.target.closest('[data-close]');
      if (c) closeOverlay(c.getAttribute('data-close'));
      var a = e.target.closest('[data-action]');
      if (!a) return;
      var act = a.getAttribute('data-action');
      if (act === 'refresh-dashboard') { invalidateCache(); loadDashboard(); }
      else if (act === 'refresh-calendar') { invalidateCache('/blocks'); invalidateCache('/activity-days'); loadHistory('calendar', true); fetchBlocks(true); }
      else if (act === 'refresh-journal') { invalidateCache('/journal'); invalidateCache('/activity-days'); loadHistory('journal', true); loadJournal(null, true); }
      else if (act === 'refresh-analytics') {
        if (!$('#analytics-logs').hidden) loadLogs();
        else { invalidateCache('/metrics'); loadMetrics(true); }
      }
      else if (act === 'pair-code') issuePairCode();
      else if (act === 'journal-copy') copyText(journalMarkdown());
      else if (act === 'journal-export') journalExport();
      else if (act === 'journal-export-csv') journalQuickExport('csv', a);
      else if (act === 'journal-export-xlsx') journalQuickExport('xlsx', a);
      else if (act === 'open-export') openExportModal({ preset: '7d' });
      else if (act === 'open-export-cal') {
        if (!state.calRange) updateRange();
        var endIncl = new Date(state.calRange.end.getFullYear(), state.calRange.end.getMonth(), state.calRange.end.getDate() - 1);
        openExportModal({
          from: localISO(state.calRange.start),
          to: localISO(endIncl),
          collector: $('#cal-collector').value,
          agent: $('#cal-agent').value,
          project: $('#cal-project').value.trim(),
          idle_gap: $('#cal-gap').value
        });
      } else if (act === 'open-export-journal') {
        var jDate = $('#j-date').value || todayISO();
        openExportModal({
          from: jDate,
          to: jDate,
          collector: $('#j-collector').value,
          agent: $('#j-agent').value,
          q: $('#j-q').value.trim()
        });
      } else if (act === 'open-export-bi') {
        var biDays = state.metricDays || 14;
        var biTo = todayISO();
        openExportModal({
          from: shiftISO(biTo, -(biDays - 1)),
          to: biTo,
          collector: $('#metric-collector').value,
          agent: $('#metric-agent').value
        });
      }
    });
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape') { closeOverlay('export-modal'); closeOverlay('block-modal'); closeOverlay('drawer'); }
    });

    $all('#exp-presets .exp-preset').forEach(function (b) {
      b.addEventListener('click', function () { applyExportPreset(b.dataset.preset); });
    });
    ['#exp-from', '#exp-to'].forEach(function (sel) {
      var el = $(sel);
      if (!el) return;
      el.addEventListener('change', function () {
        $all('#exp-presets .exp-preset').forEach(function (b) { b.setAttribute('aria-pressed', 'false'); });
        updateExportRangeInfo();
      });
    });
    $('#exp-btn-xlsx').addEventListener('click', function (e) { submitExportModal('xlsx', e.currentTarget); });
    $('#exp-btn-csv').addEventListener('click', function (e) { submitExportModal('csv', e.currentTarget); });

    // Calendar filters: idle gap slider refetches immediately on change.
    var gap = $('#cal-gap');
    gap.addEventListener('input', function () {
      $('#cal-gap-out').textContent = gap.value + '분';
      debounced(fetchBlocks, 150);
    });
    gap.addEventListener('change', fetchBlocks);
    $('#cal-collector').addEventListener('change', fetchBlocks);
    $('#cal-agent').addEventListener('change', fetchBlocks);
    $('#cal-project').addEventListener('input', function () { debounced(fetchBlocks, 400); });

    $('#journal-filters').addEventListener('submit', loadJournal);
    $('#j-date').addEventListener('change', loadJournal);
    $('#j-collector').addEventListener('change', loadJournal);
    $('#j-agent').addEventListener('change', loadJournal);

    $('#pair-form').addEventListener('submit', issuePairCode);
    $('#settings-form').addEventListener('submit', saveSettings);
    $('#password-form').addEventListener('submit', changePassword);
  }

  function boot() {
    loadSettings().catch(function () {}).then(function () {
      setTab(tabFromLocation(), false);
    });
  }

  document.addEventListener('DOMContentLoaded', function () {
    fillAgentSelects();
    wire();
    checkAuth().then(function (ok) { if (ok) boot(); });
  });
})();
