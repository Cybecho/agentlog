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

let log = api.fmtLogTime('2026-12-07T15:18:00.000Z');
assert(typeof log === 'string' && log.indexOf('00:18:00') >= 0, 'Seoul log time=' + log);

api.setTimezone('Mars/Base');
log = api.fmtLogTime('2026-12-07T15:18:00.000Z');
assert(typeof log === 'string' && log.length > 0 && log.indexOf('15:18:00') >= 0, 'invalid zone must not throw, got ' + log);

let threw = false;
try { api.safeTZ(function () { throw new Error('nope'); }); } catch (e) { threw = true; }
assert(!threw, 'safeTZ leaked an exception');

console.log('ui logic ok');
