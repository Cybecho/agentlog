'use strict';

const fs = require('fs');
const path = require('path');
const vm = require('vm');

const document = {
  addEventListener() {},
  querySelector() { return null; },
  querySelectorAll() { return []; },
  documentElement: { setAttribute() {}, getAttribute() { return ''; } },
  hidden: false
};

const context = {
  console,
  setTimeout,
  clearTimeout,
  setInterval,
  clearInterval,
  document,
  location: { pathname: '/', origin: 'http://localhost', search: '' },
  history: { replaceState() {}, pushState() {} },
  localStorage: { getItem() { return null; }, setItem() {} },
  navigator: { language: 'ko-KR' },
  Intl,
  Date,
  Math,
  JSON,
  Object,
  Array,
  String,
  Number,
  isFinite,
  URLSearchParams,
  __AGENTLOG_TEST__: true
};
context.window = context;
context.globalThis = context;
context.self = context;
vm.createContext(context);
vm.runInContext(fs.readFileSync(path.join(__dirname, 'static', 'app.js'), 'utf8'), context, { filename: 'app.js' });

const api = context.__agentlogTest;
if (!api) throw new Error('app.js did not expose __agentlogTest');

function assert(cond, msg) {
  if (!cond) throw new Error(msg);
}

api.setTimezone('Asia/Seoul');

const dec8_0018 = Date.UTC(2026, 11, 7, 15, 18, 0) / 1000;
const dec8_0558 = Date.UTC(2026, 11, 7, 20, 58, 0) / 1000;
const parts = api.tzParts(dec8_0018);
assert(parts.date === '2026-12-08' && parts.hour === 0 && parts.minute === 18,
  '00:18 KST must stay on Dec 8, got ' + JSON.stringify(parts));

const norm = api.normalizeZonedClock('2026-12-08', 24, 18);
assert(norm.date === '2026-12-08' && norm.hour === 0 && norm.minute === 18,
  'hour 24 must become 00:00 on the date-only day, got ' + JSON.stringify(norm));

const block = { start_ts: dec8_0018, end_ts: dec8_0558, duration_sec: dec8_0558 - dec8_0018, agent: 'grokbot', tokens: { input: 1 }, block_id: 'b1', title: 'poll' };
assert(api.dayLayout([block], '2026-12-07').length === 0, 'post-midnight block was drawn on the previous day');
const placed = api.dayLayout([block], '2026-12-08');
assert(placed.length === 1 && placed[0].start === 18, 'Dec 8 column start=' + (placed[0] && placed[0].start));

const dec7_2053 = Date.UTC(2026, 11, 7, 11, 53, 0) / 1000;
const dec8_1310 = Date.UTC(2026, 11, 8, 4, 10, 0) / 1000;
assert(api.fmtRange(dec7_2053, dec8_1310) === '12/07 20:53–12/08 13:10',
  'cross-midnight range=' + api.fmtRange(dec7_2053, dec8_1310));

const t1002 = Date.UTC(2026, 11, 9, 1, 2, 50) / 1000; // 2026-12-09 10:02:50 KST
const t1141 = Date.UTC(2026, 11, 9, 2, 41, 10) / 1000;
assert(api.clockSpanSec(t1002, t1141) === 99 * 60, 'clock span=' + api.clockSpanSec(t1002, t1141));

assert(api.activeSec({ duration_sec: 0 }) === 60, 'zero-length block');
assert(api.activeSec({ duration_sec: 59 }) === 60, 'sub-minute block');
assert(api.activeSec({ duration_sec: 5900 }) === 5900, 'long block');

const tokens = { input: 1, output: 2, cache_read: 4, cache_write: 8, reasoning: 16 };
assert(api.nonCache(tokens) + api.cacheTokens(tokens) === api.totalTokens(tokens), 'token parts do not add up');
assert(api.cacheTokens(tokens) === 12 && api.nonCache(tokens) === 19, 'cache write or reasoning dropped');

assert(api.famOf('grokbot') === 'grokbot', 'famOf grokbot');
assert(api.agentLabel('grokbot') === 'Grokbot', 'label');
assert(api.FAMILIES.some(function (f) { return f.id === 'grokbot'; }), 'FAMILIES');
assert(api.AGENT_OPTIONS.some(function (a) { return a[0] === 'grokbot' && a[1] === 'Grokbot'; }), 'AGENT_OPTIONS');
assert(api.RUNTIMES.indexOf('grokbot') >= 0, 'RUNTIMES');
assert(api.famOf('copilot') === 'copilot' && api.agentLabel('copilot') === 'Copilot', 'copilot label');
assert(api.RUNTIMES.indexOf('copilot') >= 0, 'copilot runtime');

let log = api.fmtLogTime('2026-12-07T15:18:00.000Z');
assert(typeof log === 'string' && log.indexOf('00:18:00') >= 0, 'Seoul log time=' + log);

api.setTimezone('Mars/Base');
log = api.fmtLogTime('2026-12-07T15:18:00.000Z');
assert(typeof log === 'string' && log.length > 0 && log.indexOf('15:18:00') >= 0, 'invalid zone must not throw, got ' + log);

let threw = false;
try { api.safeTZ(function () { throw new Error('nope'); }); } catch (e) { threw = true; }
assert(!threw, 'safeTZ leaked an exception');

assert(api.tokenLabel({ tokens_known: false, tokens: { input: 0 } }) === '토큰 미집계', 'zero token label');
assert(api.tokenLabel({ tokens_known: true, tokens: { input: 1200 } }) === '1.2K tokens', 'known tokens');
assert(api.tokenSumLabel({ input: 0 }) === '토큰 미집계', 'sum label');
assert(api.activityBits({ project: 'grokbot/빌더 봇', tokens_known: false, file_count: 0 }, { project: true }) === 'grokbot/빌더 봇 · 토큰 미집계',
  'identity + unmetered ' + api.activityBits({ project: 'grokbot/빌더 봇', tokens_known: false, file_count: 0 }, { project: true }));
assert(api.activityBits({ tokens_known: false, file_count: 0 }, {}).indexOf('0파일') < 0, 'no 0파일');
assert(api.activityBits({ tokens_known: false, file_count: 26 }, {}).indexOf('26파일') === 0, 'file count kept');
assert(api.projectName('grokbot/빌더 봇') === 'grokbot/빌더 봇', 'project label keeps prefix');
assert(api.pct(-1) === '-', 'unknown rate');
assert(api.pct(0) === '0.0%', 'real zero rate');
assert(api.sharePath('timeline', { date: '2026-12-10' }).indexOf('q=') < 0, 'timeline link drops a journal search');
assert(api.sharePath('journal', { date: '2026-12-10', q: 'CMMC' }).indexOf('q=CMMC') >= 0, 'journal keeps its own search');
assert(decodeURIComponent(api.sharePath('projects', { project: 'grokbot/빌더 봇' })).indexOf('grokbot/빌더 봇') >= 0, 'share link keeps bot identity');

api.setCollectors([
  { id: 'abc12345', hostname: 'localhost.localdomain' },
  { id: 'def67890', hostname: 'localhost.localdomain', last_ip: '203.0.113.10' }
]);
var left = api.deviceDisplayName({ id: 'abc12345', hostname: 'localhost.localdomain' });
var right = api.deviceDisplayName({ id: 'def67890', hostname: 'localhost.localdomain', last_ip: '203.0.113.10' });
assert(left !== right && left.indexOf('abc123') >= 0 && right.indexOf('203.0.113.10') >= 0, 'device names ' + left + ' / ' + right);

// All-time ranges and remembered state travel in the URL.
assert(api.sharePath('projects', { days: 'all' }) === '/projects?days=all', 'projects all link ' + api.sharePath('projects', { days: 'all' }));
assert(api.sharePath('analytics', { days: 'all', panel: 'logs' }) === '/analytics?panel=logs&days=all', 'analytics link ' + api.sharePath('analytics', { days: 'all', panel: 'logs' }));
assert(api.sharePath('timeline', { range: 'all', mode: 'project' }).indexOf('range=all') >= 0, 'timeline all link');
assert(api.sharePath('calendar', { date: '2026-12-10', cal: 'week', hide: 'codex' }).indexOf('hide=codex') >= 0, 'hidden agents kept');
assert(api.sharePath('projects', { days: '30', off: '-2' }).indexOf('off=-2') >= 0, 'period offset kept');
assert(api.validSpan('all') && api.validSpan(90) && !api.validSpan(45), 'valid spans');
api.setTimezone('Asia/Seoul');
assert(api.allRangeLabel(null) === '전체 기간', 'all label before data');
assert(api.allRangeLabel({ from_ts: Date.UTC(2026, 6, 26, 15, 0, 0) / 1000, to_ts: Date.UTC(2026, 11, 23, 15, 0, 0) / 1000 }) === '전체 기간 (2026.07.27 – 2026.12.23)',
  'all label ' + api.allRangeLabel({ from_ts: Date.UTC(2026, 6, 26, 15, 0, 0) / 1000, to_ts: Date.UTC(2026, 11, 23, 15, 0, 0) / 1000 }));

// Multi-day lists always show the date, even for same-day blocks.
const span = api.fmtSpan(t1002, t1141);
assert(span === '12/09 10:02–11:41', 'dated span ' + span);
assert(api.fmtSpan(dec7_2053, dec8_1310) === '12/07 20:53–12/08 13:10', 'cross-day span');

// Empty days offer the nearest recorded days.
api.setActiveDays({ '2026-12-01': {}, '2026-12-05': {}, '2026-12-20': {} });
assert(api.nearestActiveDay('2026-12-10', -1) === '2026-12-05', 'previous active day');
assert(api.nearestActiveDay('2026-12-10', 1) === '2026-12-20', 'next active day');
assert(api.nearestActiveDay('2026-12-01', -1) === '', 'no earlier day');

// Keyword map: tiles fill the box, never overlap, area ∝ count, deterministic.
function checkTiles(tiles, box, name) {
  const eps = 1e-6;
  tiles.forEach(function (t, i) {
    assert(t.w > 0 && t.h > 0 && [t.x, t.y, t.w, t.h].every(isFinite), name + ': bad tile ' + JSON.stringify(t));
    assert(t.x >= box.x - eps && t.y >= box.y - eps && t.x + t.w <= box.x + box.w + eps && t.y + t.h <= box.y + box.h + eps, name + ': out of bounds ' + t.key);
    for (let j = 0; j < i; j++) {
      const o = tiles[j];
      const ox = Math.min(t.x + t.w, o.x + o.w) - Math.max(t.x, o.x), oy = Math.min(t.y + t.h, o.y + o.h) - Math.max(t.y, o.y);
      assert(ox <= eps || oy <= eps, name + ': overlap ' + o.key + '/' + t.key);
    }
  });
}
function checkPack(items, w, hgt, name) {
  const out = api.packTiles(items, 10, 20, w, hgt);
  const shown = items.filter(function (x) { return x.count > 0; });
  assert(out.length === shown.length, name + ': placed ' + out.length + ' of ' + shown.length);
  checkTiles(out, { x: 10, y: 20, w: w, h: hgt }, name);
  const total = shown.reduce(function (n, x) { return n + x.count; }, 0);
  out.forEach(function (t, i) {
    assert(Math.abs(t.w * t.h / (w * hgt) - t.item.count / total) < 1e-6, name + ': area not proportional for ' + t.key);
    assert(t.rank === i + 1 && (!i || out[i - 1].item.count >= t.item.count), name + ': rank order');
  });
  assert(JSON.stringify(api.packTiles(items, 10, 20, w, hgt)) === JSON.stringify(out), name + ': not deterministic');
  return out;
}
assert(api.packTiles([], 0, 0, 400, 300).length === 0, 'empty map');
assert(api.packTiles([{ key: 'a', count: 3 }], 0, 0, 0, 300).length === 0, 'zero width');
const one = checkPack([{ key: 'a', count: 7 }], 400, 300, 'one');
assert(Math.abs(one[0].w - 400) < 1e-6 && Math.abs(one[0].h - 300) < 1e-6, 'single tile fills the box');
checkPack([{ key: 'a', count: 5 }, { key: 'b', count: 5 }, { key: 'c', count: 5 }, { key: 'd', count: 5 }], 400, 300, 'equal');
const shuffled = checkPack([{ key: 's', count: 1 }, { key: 'b', count: 40 }, { key: 'm', count: 9 }, { key: 'z', count: 0 }], 360, 342, 'unsorted+zero');
assert(shuffled[0].key === 'b' && shuffled.length === 3, 'largest first, zero skipped');
const eighty = [];
for (let i = 0; i < 80; i++) eighty.push({ key: 'w' + i, count: Math.max(1, Math.round(120 / (i + 1))) });
checkPack(eighty, 820, 540, 'eighty');
const phone = checkPack(eighty.slice(0, 24), 358, 340, 'mobile');
assert(phone.every(function (t) { return Math.max(t.w / t.h, t.h / t.w) < 6; }), 'no sliver tiles');

// Sections: one scale across the whole map, title strips kept free.
[[1, 358, 900], [2, 700, 560], [3, 1100, 700], [3, 1100, 520]].forEach(function (c) {
  const groups = [254, 246, 199, 141, 118, 69, 58, 56, 39, 28, 3].map(function (n, i) { return { key: 'g' + i, count: n }; });
  const out = api.packSections(groups, c[1], c[2], c[0], 28);
  assert(out.length === groups.length, 'all sections placed');
  checkTiles(out.map(function (s) { return { key: s.group.key, x: s.x, y: s.y - 28, w: s.w, h: s.h + 28 }; }), { x: 0, y: 0, w: c[1], h: c[2] }, 'sections ' + c);
  const k = out[0].w * out[0].h / out[0].group.count;
  out.forEach(function (s) { assert(Math.abs(s.w * s.h / s.group.count - k) < k * 1e-9, 'one scale for all sections'); });
});
assert(api.packSections([], 300, 300, 3, 28).length === 0 && api.packSections([{ key: 'a', count: 2 }], 300, 300, 3, 28).length === 1, 'fewer groups than columns');

// Topics beyond the limit are folded per area, never lost.
const topics = [];
for (let i = 0; i < 30; i++) topics.push({ key: 't' + i, area: i % 3 ? 'dev' : 'life', area_label: 'x', count: 40 - i });
topics.push({ key: 'solo', area: 'study', area_label: 'y', count: 1 }, { key: 'r', area: 'dev', area_label: 'x', count: 90, rest: true }, { key: 'o', area: 'other', area_label: 'z', count: 500, rest: true });
const sec = api.topicSections(topics, 6);
const sum = function (l) { return l.reduce(function (n, t) { return n + t.count; }, 0); };
assert(sum(sec) === sum(topics) && sec.every(function (g) { return sum(g.topics) + sum(g.rest) === g.count; }), 'section totals match');
assert(sec[sec.length - 1].key === 'other' && sec[0].key === 'dev', 'unclassified last, biggest first');
assert(sec.every(function (g) { return g.topics.length > 0 && g.rest.length !== 1; }), 'every area shows a topic');

// Labels never claim more room than the tile has.
const big = api.tileLabel('블로그', '31회', 160, 90);
assert(big.mode === 'full', 'big tile shows name and count: ' + JSON.stringify(big));
assert(api.tileLabel('블로그', '31회', 110, 24).mode === 'row', 'flat tile uses one line');
assert(api.tileLabel('블로그', '31회', 48, 24).mode === 'name', 'small tile name only');
assert(api.tileLabel('블로그', '31회', 14, 12).mode === 'none', 'tiny tile has no text');
const cut = api.tileLabel('아주아주아주긴한국어단어이름입니다', '3회', 60, 40);
assert(cut.mode === 'name' && /…$/.test(cut.lines[cut.lines.length - 1]) && cut.lines.every(function (l) { return api.textWidthEm(l) * cut.fs <= 60; }), 'long word broken and cut: ' + JSON.stringify(cut));
assert(api.tileLabel('Proxmox 가상머신 관리', '35회', 110, 110).lines.length > 1, 'long name wraps at spaces');
[[60, 40], [90, 30], [120, 90], [300, 200]].forEach(function (b) {
  const f = api.tileLabel('kubernetes 배포', '12회', b[0], b[1]);
  if (f.mode === 'none') return;
  f.lines.forEach(function (l) { assert(api.textWidthEm(l) * f.fs <= b[0], 'label wider than tile ' + b); });
  assert(f.lines.length * f.fs * 1.2 <= b[1], 'label taller than tile ' + b);
});

// Plain-language spacing.
assert(api.gapPhrase({ requests: 1, avg_gap_sec: 0 }) === '한 번만 언급', 'single mention');
assert(api.gapPhrase({ requests: 4, avg_gap_sec: 3 * 86400 }) === '약 3일마다', 'gap days ' + api.gapPhrase({ requests: 4, avg_gap_sec: 3 * 86400 }));
assert(api.gapPhrase({ requests: 2, avg_gap_sec: 5 * 3600 }) === '약 5시간마다', 'gap hours');
assert(api.gapPhrase({ requests: 2, avg_gap_sec: 20 * 60 }) === '약 20분마다', 'gap minutes');
assert(api.gapPhrase({ requests: 2, avg_gap_sec: 21 * 86400 }) === '약 3주마다', 'gap weeks');
assert(api.gapPhrase({ requests: 2, avg_gap_sec: 90 * 86400 }) === '약 3개월마다', 'gap months');
assert(api.longestGapText({ requests: 1, max_gap_sec: 0 }) === '없음', 'no longest gap for one mention');
assert(api.longestGapText({ requests: 3, max_gap_sec: 10 * 86400 }) === '10일', 'longest gap');

// Keyword panel links round-trip through the URL.
assert(api.sharePath('analytics', { panel: 'words', days: '30' }) === '/analytics?panel=words&days=30', 'words link ' + api.sharePath('analytics', { panel: 'words', days: '30' }));
assert(api.sharePath('analytics', { panel: 'words', view: 'tasks', days: 'all', agent: 'codex' }) === '/analytics?panel=words&view=tasks&days=all&agent=codex',
  'tasks link ' + api.sharePath('analytics', { panel: 'words', view: 'tasks', days: 'all', agent: 'codex' }));
const back = new URLSearchParams(api.sharePath('analytics', { panel: 'words', view: 'tasks', days: '7', off: '-1', collector: 'abc12345' }).split('?')[1]);
assert(back.get('panel') === 'words' && back.get('view') === 'tasks' && back.get('days') === '7' && back.get('off') === '-1' && back.get('collector') === 'abc12345', 'URL round trip ' + back.toString());
assert(api.parseAnalyticsQuery(back).panel === 'words' && api.parseAnalyticsQuery(back).view === 'tasks', 'query parse');
assert(api.parseAnalyticsQuery(new URLSearchParams('panel=nope&view=x')).panel === 'bi' && api.parseAnalyticsQuery(new URLSearchParams('view=x')).view === 'topics', 'bad query falls back');
assert(api.analyticsFields({ panel: 'words', view: 'tasks' }).view === 'tasks' && api.analyticsFields({ panel: 'bi', view: 'tasks' }).view === '', 'view only with words');
assert(api.analyticsFields({ panel: 'words', view: 'topics' }).view === '' && api.analyticsFields({ panel: 'words', view: 'words' }).view === 'words', 'topics is the default view');
assert(api.analyticsFields({ panel: 'bi', view: 'words' }).panel === '', 'bi panel is the default');

// MBTI chart values are clamped and always add up to 100.
const mbtiSplit = api.mbtiSplit({ left_pct: 62 });
assert(mbtiSplit[0] === 62 && mbtiSplit[1] === 38, 'MBTI split: ' + JSON.stringify(mbtiSplit));
assert(api.mbtiSplit({ left_pct: 140 }).join(',') === '100,0', 'MBTI split clamps high');
assert(api.mbtiSplit({ left_pct: -3 }).join(',') === '0,100', 'MBTI split clamps low');
assert(api.mbtiSplit({}).join(',') === '50,50', 'MBTI split falls back to half');
assert(api.mbtiSplit({ left_pct: 'abc' }).join(',') === '50,50', 'MBTI split ignores junk');
assert(api.mbtiClose([50, 50]) && api.mbtiClose([47, 53]) && !api.mbtiClose([54, 46]), 'MBTI near tie');
const mbtiFacts = api.mbtiFacts('직접 실행형 작업 12회 · 탐색·설계형 작업 8회');
assert(mbtiFacts.length === 2 && mbtiFacts[1] === '탐색·설계형 작업 8회', 'MBTI facts keep inner dot: ' + JSON.stringify(mbtiFacts));
assert(api.mbtiFacts('').length === 0 && api.mbtiFacts(null).length === 0, 'MBTI facts empty');

console.log('ui logic ok');
