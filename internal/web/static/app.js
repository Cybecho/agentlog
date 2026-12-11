/* AgentLog Web UI — dependency-free vanilla JS.
 * FullCalendar v6 is lazily loaded from a CDN; if unavailable (offline / blocked),
 * the calendar tab renders a built-in weekly timeline list instead.
 * All user/server-provided text is inserted via textContent (no innerHTML of data).
 */
(function () {
  'use strict';

  // ---------------------------------------------------------------- constants
  var API = '/api/v1';
  var FC_SRC = 'https://cdn.jsdelivr.net/npm/fullcalendar@6.1.15/index.global.min.js';
  var FC_TIMEOUT_MS = 6000;
  var AGENTS = ['claude', 'codex', 'hermes', 'antigravity', 'pi', 'omp'];
  var RUNTIMES = ['claude', 'codex', 'hermes', 'antigravity', 'pi'];
  var AGENT_COLORS = {
    claude: '#d97757', codex: '#10a37f', hermes: '#8b6cf0',
    antigravity: '#4285f4', pi: '#e2477e', omp: '#e5a00d'
  };
  var STATUS = {
    online: { label: '온라인', color: 'var(--s-online)' },
    delayed: { label: '지연', color: 'var(--s-delayed)' },
    offline: { label: '오프라인', color: 'var(--s-offline)' },
    error: { label: '수집 이상', color: 'var(--s-error)' },
    paused: { label: '일시중지', color: 'var(--s-paused)' },
    pending: { label: '승인대기', color: 'var(--s-pending)' }
  };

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
    calSeq: 0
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
  function agentColor(a) { return AGENT_COLORS[a] || '#7a8494'; }
  function totalTokens(t) { t = t || {}; return (t.input || 0) + (t.output || 0) + (t.cache_read || 0) + (t.cache_write || 0) + (t.reasoning || 0); }
  function nonCache(t) { t = t || {}; return (t.input || 0) + (t.output || 0) + (t.reasoning || 0); }
  function asArray(v, key) {
    if (Array.isArray(v)) return v;
    if (v && key && Array.isArray(v[key])) return v[key];
    return [];
  }
  function collectorLabel(c) { return c.name || c.hostname || c.id; }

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
      state.auth.authenticated = false;
      $('#logout-btn').hidden = true;
      showLogin();
    });
  }

  // ---------------------------------------------------------------- tabs / routing
  var TABS = ['dashboard', 'calendar', 'journal', 'devices', 'settings'];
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
    TABS.forEach(function (t) { $('#view-' + t).hidden = t !== tab; });
    if (push) history.pushState({ tab: tab }, '', '/' + (tab === 'dashboard' ? '' : tab));
    loadTab(tab);
  }
  function loadTab(tab) {
    if (state.auth.mode === 'password' && !state.auth.authenticated) return;
    clearInterval(state.dashTimer);
    if (tab === 'dashboard') {
      loadDashboard();
      state.dashTimer = setInterval(loadDashboard, 30000);
    } else if (tab === 'calendar') {
      loadHistory('calendar');
      ensureCollectors().then(initCalendar);
    } else if (tab === 'journal') {
      loadHistory('journal');
      ensureCollectors().then(loadJournal);
    } else if (tab === 'devices') {
      loadDevices();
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
    ['#cal-collector', '#j-collector'].forEach(function (sel) {
      var s = $(sel), cur = s.value;
      clear(s).appendChild(h('option', { value: '' }, '전체'));
      state.collectors.filter(function (c) { return c.approved && !c.revoked; }).forEach(function (c) {
        s.appendChild(h('option', { value: c.id }, collectorLabel(c)));
      });
      s.value = cur;
    });
  }
  function fillAgentSelects() {
    ['#cal-agent', '#j-agent'].forEach(function (sel) {
      var s = $(sel);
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
      grid.appendChild(h('article', { class: 'card', style: { '--card-color': c.color || 'var(--border)' } },
        h('div', { class: 'card-head' },
          h('div', null,
            h('div', { class: 'card-title' }, collectorLabel(c)),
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
        h('div', { class: 'btn-row' }, h('button', { class: 'btn btn-ghost btn-sm', type: 'button', onclick: function () { openDrawer(c.id); } }, '런타임 상세'))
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
      body.appendChild(h('div', { class: 'btn-row' }, statusBadge(c.status, c), c.paused ? h('span', { class: 'badge', style: { '--badge': STATUS.paused.color } }, '일시중지') : null));
      body.appendChild(h('dl', { class: 'kv', style: { margin: '12px 0' } },
        h('dt', null, 'ID'), h('dd', { class: 'mono small' }, c.id),
        h('dt', null, '호스트'), h('dd', null, c.hostname || '-'),
        h('dt', null, 'OS'), h('dd', null, (c.os || '-') + ' / ' + (c.arch || '-')),
        h('dt', null, '버전'), h('dd', null, c.collector_version || '-'),
        h('dt', null, '등록'), h('dd', null, fmtDateTime(c.created_at))));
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
  function loadHistory(view) {
    var box = $('#' + (view === 'calendar' ? 'cal' : 'journal') + '-history');
    box.hidden = true;
    api('GET', '/activity-days?months=6').then(function (r) {
      var days = asArray(r && r.days).filter(function (d) { return /^\d{4}-\d{2}-\d{2}$/.test(d.date); }).sort(function (a, b) { return a.date.localeCompare(b.date); });
      if (!days.length) return;
      clear(box);
      var months = [];
      days.forEach(function (d) { var m = d.date.slice(0, 7); if (months.indexOf(m) < 0) months.push(m); });
      var select = h('select', { 'aria-label': '활동 월 선택' });
      months.slice().reverse().forEach(function (m) { select.appendChild(h('option', { value: m }, m)); });
      var heat = h('div', { class: 'history-heatmap', 'aria-label': '활동 일자' });
      function navigate(date) {
        if (view === 'journal') { $('#j-date').value = date; loadJournal(); }
        else if (state.calendar) { state.calendar.changeView('timeGridWeek', date); }
        else { state.calTarget = date; state.calRange = weekRange(new Date(date + 'T12:00:00')); fetchBlocks(); }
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
    }).catch(function () { box.hidden = true; });
  }

  // ---------------------------------------------------------------- calendar
  function loadFullCalendar() {
    if (window.FullCalendar) { state.fcStatus = 'ready'; return Promise.resolve(true); }
    if (state.fcPromise) return state.fcPromise;
    state.fcStatus = 'loading';
    state.fcPromise = new Promise(function (resolve) {
      if (navigator.onLine === false) { resolve(false); return; }
      var done = false;
      var s = document.createElement('script');
      s.src = FC_SRC;
      s.async = true;
      s.crossOrigin = 'anonymous';
      var timer = setTimeout(function () { if (!done) { done = true; resolve(false); } }, FC_TIMEOUT_MS);
      s.onload = function () { if (!done) { done = true; clearTimeout(timer); resolve(!!window.FullCalendar); } };
      s.onerror = function () { if (!done) { done = true; clearTimeout(timer); resolve(false); } };
      document.head.appendChild(s);
    }).then(function (ok) { state.fcStatus = ok ? 'ready' : 'failed'; return ok; });
    return state.fcPromise;
  }

  function weekRange(base) {
    var d = new Date(base || Date.now());
    var day = (d.getDay() + 6) % 7; // Monday = 0
    var start = new Date(d.getFullYear(), d.getMonth(), d.getDate() - day);
    var end = new Date(start.getFullYear(), start.getMonth(), start.getDate() + 7);
    return { start: start, end: end };
  }

  function initCalendar() {
    var gap = $('#cal-gap');
    if (!state.calInit) {
      state.calInit = true;
      var def = (state.settings && state.settings.idle_gap_minutes) || 15;
      gap.value = def;
      $('#cal-gap-out').textContent = def + '분';
    }
    loadFullCalendar().then(function (ok) {
      if (ok && !state.calendar) {
        $('#cal-mode').textContent = '';
        $('#timeline-fallback').hidden = true;
        $('#calendar').hidden = false;
        state.calendar = new window.FullCalendar.Calendar($('#calendar'), {
          initialView: 'timeGridWeek',
          initialDate: state.calTarget || undefined,
          locale: 'ko',
          firstDay: 1,
          nowIndicator: true,
          allDaySlot: false,
          height: 'auto',
          expandRows: true,
          slotMinTime: '00:00:00',
          scrollTime: '08:00:00',
          slotLabelFormat: { hour: '2-digit', minute: '2-digit', hour12: false },
          eventTimeFormat: { hour: '2-digit', minute: '2-digit', hour12: false },
          timeZone: 'local',
          headerToolbar: { left: 'prev,next today', center: 'title', right: 'timeGridWeek,timeGridDay,listWeek' },
          buttonText: { today: '오늘', week: '주', day: '일', list: '목록' },
          datesSet: function (info) {
            state.calRange = { start: info.start, end: info.end };
            fetchBlocks();
          },
          eventClick: function (info) {
            info.jsEvent.preventDefault();
            openBlock(info.event.id);
          }
        });
        state.calendar.render();
      } else if (!ok) {
        $('#cal-mode').textContent = 'FullCalendar를 불러올 수 없어 기본 주간 타임라인으로 표시합니다.';
        $('#calendar').hidden = true;
        $('#timeline-fallback').hidden = false;
        if (!state.calRange) state.calRange = weekRange();
        fetchBlocks();
      } else {
        state.calendar.updateSize();
        fetchBlocks();
      }
    });
  }

  function calFilters() {
    return {
      collector: $('#cal-collector').value,
      agent: $('#cal-agent').value,
      project: $('#cal-project').value.trim(),
      idle_gap: $('#cal-gap').value
    };
  }

  function fetchBlocks() {
    if (!state.calRange) state.calRange = weekRange();
    var f = calFilters();
    var seq = ++state.calSeq;
    var params = {
      from: Math.floor(state.calRange.start.getTime() / 1000),
      to: Math.floor(state.calRange.end.getTime() / 1000),
      idle_gap: f.idle_gap, collector: f.collector, agent: f.agent, project: f.project
    };
    return api('GET', '/blocks' + qs(params)).then(function (r) {
      if (seq !== state.calSeq) return; // stale response
      state.blocks = r || {};
      indexBlocks(asArray(state.blocks.blocks));
      renderCalendarData();
    }).catch(function (e) {
      if (seq === state.calSeq) toast('블록 조회 실패: ' + e.message, true);
    });
  }

  function indexBlocks(list) {
    list.forEach(function (b) { state.blockIndex[b.block_id] = b; });
  }

  function hasAnomaly(b) { return asArray(b.anomalies).length > 0; }

  function renderCalendarData() {
    var r = state.blocks, blocks = asArray(r.blocks);
    if (state.calendar) {
      state.calendar.removeAllEvents();
      blocks.forEach(function (b) {
        var color = agentColor(b.agent);
        state.calendar.addEvent({
          id: b.block_id,
          title: b.agent + ' @ ' + (b.collector_name || b.collector_id) + (b.title ? ' · ' + b.title : (b.project ? ' · ' + b.project : '')),
          start: new Date(b.start_ts * 1000),
          end: new Date(Math.max(b.end_ts, b.start_ts + 300) * 1000),
          backgroundColor: color + '33',
          borderColor: b.collector_color || color,
          textColor: 'var(--text)',
          classNames: hasAnomaly(b) ? ['has-anomaly'] : []
        });
      });
    } else {
      renderTimeline(blocks);
    }
    renderCalSide(r);
  }

  function renderTimeline(blocks) {
    var el = clear($('#timeline-fallback'));
    var range = state.calRange;
    el.appendChild(h('div', { class: 'btn-row' },
      h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { shiftWeek(-7); } }, '← 이전 주'),
      h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { state.calRange = weekRange(); fetchBlocks(); } }, '이번 주'),
      h('button', { class: 'btn btn-sm', type: 'button', onclick: function () { shiftWeek(7); } }, '다음 주 →'),
      h('strong', null, fmtDay(range.start) + ' – ' + fmtDay(new Date(range.end.getTime() - 1)))));
    var byDay = {};
    blocks.slice().sort(function (a, b) { return a.start_ts - b.start_ts; }).forEach(function (b) {
      var d = new Date(b.start_ts * 1000);
      var k = d.getFullYear() + '-' + d.getMonth() + '-' + d.getDate();
      (byDay[k] = byDay[k] || { date: d, items: [] }).items.push(b);
    });
    var keys = Object.keys(byDay);
    if (!keys.length) { el.appendChild(h('div', { class: 'empty' }, '이 주에는 작업 블록이 없습니다.')); return; }
    keys.forEach(function (k) {
      var day = byDay[k];
      el.appendChild(h('div', { class: 'tl-day' },
        h('h3', null, fmtDay(day.date)),
        day.items.map(function (b) {
          return h('button', { class: 'tl-item', type: 'button', style: { '--item': agentColor(b.agent) }, onclick: function () { openBlock(b.block_id); } },
            h('span', { class: 'tl-time' }, fmtTime(b.start_ts) + '–' + fmtTime(b.end_ts)),
            h('span', null, h('strong', null, b.agent), ' @ ', b.collector_name || b.collector_id,
              b.title ? ' · ' + b.title : '', ' · ', fmtNum(totalTokens(b.tokens)), ' tok',
              hasAnomaly(b) ? h('span', { class: 'error' }, ' ⚠') : null));
        })));
    });
  }
  function shiftWeek(days) {
    var s = new Date(state.calRange.start.getTime());
    s.setDate(s.getDate() + days);
    state.calRange = weekRange(s);
    fetchBlocks();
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

    var ul = clear($('#cal-anomalies'));
    var an = asArray(r.anomalies);
    if (!an.length) an = asArray(r.blocks).filter(hasAnomaly);
    indexBlocks(an);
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
    var parts = [b.agent + ' @ ' + (b.collector_name || b.collector_id), fmtTime(b.start_ts) + '~' + fmtTime(b.end_ts), fmtDur(b.duration_sec)];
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
    body.appendChild(h('div', { class: 'chips' },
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
  function loadJournal(e) {
    if (e && e.preventDefault) e.preventDefault();
    var dateEl = $('#j-date');
    if (!dateEl.value) dateEl.value = todayISO();
    var params = { date: dateEl.value, collector: $('#j-collector').value, agent: $('#j-agent').value, q: $('#j-q').value.trim() };
    var list = clear($('#journal-list'));
    list.appendChild(h('p', { class: 'muted' }, '불러오는 중…'));
    return api('GET', '/journal' + qs(params)).then(function (r) {
      state.journal = r || {};
      var blocks = asArray(state.journal.blocks).slice().sort(function (a, b) { return a.start_ts - b.start_ts; });
      indexBlocks(blocks);
      $('#journal-summary').textContent = blocks.length + '개 블록 · 총 ' + fmtNum(totalTokens(state.journal.total_tokens)) + ' 토큰 (비캐시 ' + fmtNum(nonCache(state.journal.total_tokens)) + ')';
      clear(list);
      if (!blocks.length) { list.appendChild(h('div', { class: 'empty' }, '해당 날짜의 일지가 없습니다.')); return; }
      blocks.forEach(function (b) {
        list.appendChild(h('article', { class: 'jcard', style: { '--item': agentColor(b.agent) } },
          h('div', { class: 'meta' }, fmtTime(b.start_ts) + ' – ' + fmtTime(b.end_ts) + ' · ' + fmtDur(b.duration_sec) + ' · ' + (b.collector_name || b.collector_id)),
          h('h3', null, b.agent + (b.title ? ' · ' + b.title : '') + (b.project ? ' [' + b.project + ']' : '')),
          h('p', null, b.llm_summary || b.rule_summary || ''),
          asArray(b.anomalies).length ? h('p', { class: 'small error' }, '⚠ ' + asArray(b.anomalies).map(function (a) { return a.label || a.code; }).join(', ')) : null,
          h('div', { class: 'btn-row', style: { 'margin-top': '8px' } },
            h('span', { class: 'small muted' }, fmtNum(totalTokens(b.tokens)) + ' tok · 파일 ' + asArray(b.files_touched).length),
            h('button', { class: 'btn btn-ghost btn-sm', type: 'button', onclick: function () { openBlock(b.block_id); } }, '상세'))));
      });
    }).catch(function (err) {
      clear(list).appendChild(h('div', { class: 'empty' }, '일지를 불러오지 못했습니다: ' + err.message));
    });
  }

  function journalMarkdown() {
    var r = state.journal || {};
    var blocks = asArray(r.blocks).slice().sort(function (a, b) { return a.start_ts - b.start_ts; });
    var date = $('#j-date').value || todayISO();
    var out = ['# AgentLog 작업일지 — ' + date, '',
      '- 블록 ' + blocks.length + '개 · 총 토큰 ' + totalTokens(r.total_tokens).toLocaleString('en-US') + ' (비캐시 ' + nonCache(r.total_tokens).toLocaleString('en-US') + ')', ''];
    blocks.forEach(function (b) {
      out.push('## ' + fmtTime(b.start_ts) + '–' + fmtTime(b.end_ts) + ' · ' + b.agent + ' @ ' + (b.collector_name || b.collector_id) + (b.title ? ' · ' + b.title : ''));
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
      var nameIn = h('input', { type: 'text', value: c.name || c.hostname || '', 'aria-label': '기기 이름', maxlength: '64' });
      var colorIn = h('input', { type: 'color', value: c.color || randomColor(), 'aria-label': '기기 색상' });
      pl.appendChild(h('div', { class: 'row' },
        h('div', null, h('strong', null, c.hostname || c.id), h('div', { class: 'small muted' }, [c.os, c.arch, c.collector_version && 'v' + c.collector_version, fmtAgo(c.created_at)].filter(Boolean).join(' · '))),
        h('div', { class: 'row-inputs' }, nameIn, colorIn,
          h('button', { class: 'btn btn-primary btn-sm', type: 'button', onclick: function () {
            api('POST', '/collectors/' + encodeURIComponent(c.id) + '/approve', { name: nameIn.value.trim(), color: colorIn.value })
              .then(function () { toast('승인했습니다'); loadDevices(); })
              .catch(function (e) { toast('승인 실패: ' + e.message, true); });
          } }, '승인'),
          deleteBtn(c))));
    });

    var dl = clear($('#device-list'));
    if (!approved.length) dl.appendChild(h('p', { class: 'muted small' }, '등록된 기기가 없습니다.'));
    approved.forEach(function (c) {
      var tokenBox = h('div', { hidden: true });
      dl.appendChild(h('div', { class: 'row', style: { 'border-left': '4px solid ' + (c.color || 'var(--border)') } },
        h('div', null,
          h('div', { class: 'btn-row' }, h('strong', null, collectorLabel(c)), c.revoked ? h('span', { class: 'badge', style: { '--badge': STATUS.error.color } }, '폐기됨') : statusBadge(c.status, c)),
          h('div', { class: 'small muted' }, [c.hostname, c.os && c.os + '/' + c.arch, '하트비트 ' + fmtAgo(c.last_heartbeat_at)].filter(Boolean).join(' · ')),
          tokenBox),
        h('div', { class: 'row-inputs' },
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
            api('POST', '/collectors/' + encodeURIComponent(c.id) + '/revoke').then(function () { toast('폐기했습니다'); loadDevices(); })
              .catch(function (e) { toast('폐기 실패: ' + e.message, true); });
          } }, '폐기'),
          deleteBtn(c))));
    });
  }

  function deleteBtn(c) {
    return h('button', { class: 'btn btn-danger btn-sm', type: 'button', onclick: function () {
      if (!confirm(collectorLabel(c) + '을(를) 삭제할까요? 되돌릴 수 없습니다.')) return;
      api('DELETE', '/collectors/' + encodeURIComponent(c.id)).then(function () { toast('삭제했습니다'); loadDevices(); })
        .catch(function (e) { toast('삭제 실패: ' + e.message, true); });
    } }, '삭제');
  }

  function randomColor() {
    var palette = ['#3b82f6', '#22a559', '#d97757', '#e5a00d', '#e2477e', '#0ea5a4', '#8b6cf0', '#64748b'];
    return palette[Math.floor(Math.random() * palette.length)];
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
    $('#logout-btn').addEventListener('click', onLogout);
    $('#login-form').addEventListener('submit', onLogin);

    document.addEventListener('click', function (e) {
      var c = e.target.closest('[data-close]');
      if (c) closeOverlay(c.getAttribute('data-close'));
      var a = e.target.closest('[data-action]');
      if (!a) return;
      var act = a.getAttribute('data-action');
      if (act === 'refresh-dashboard') loadDashboard();
      else if (act === 'pair-code') issuePairCode();
      else if (act === 'journal-copy') copyText(journalMarkdown());
      else if (act === 'journal-export') journalExport();
    });
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape') { closeOverlay('block-modal'); closeOverlay('drawer'); }
    });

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
