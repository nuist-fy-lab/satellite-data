import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';

const app = (await readFile(new URL('./static/app.js', import.meta.url), 'utf8')).replace(/\nboot\(\);\s*$/, '\n');

function harness(saved = {}) {
  const elements = new Map(), storage = new Map(Object.entries(saved)), streams = [], requests = [];
  function node(fragment = false) {
    let value = '';
    const result = {fragment, children: [], dataset: {}, attributes: {}, style: {setProperty() {}}, className: '', textContent: '',
      listeners: {}, replacements: 0, clientWidth: 1000,
      get value() { return value || this.children[0]?.value || ''; },
      set value(next) { value = next; },
      set selectedIndex(index) { value = this.children[index]?.value || ''; },
      get options() { return this.children; },
      append(...items) { for (const item of items) this.children.push(...(item.fragment ? item.children : [item])); },
      replaceChildren(...items) { this.replacements++; this.children = []; value = ''; this.append(...items); },
      add(option) { this.append(option); },
      setAttribute(name, val) { this.attributes[name] = String(val); },
      getAttribute(name) { return this.attributes[name] ?? null; },
      addEventListener(name, callback) { this.listeners[name] = callback; },
      querySelector(selector) { const day = selector.match(/data-day="([^"]+)"/)?.[1]; return this.children.find(child => child.dataset.day === day); },
    };
    result.classList = {
      contains(value) { return result.className.split(' ').includes(value); },
      toggle(value, enabled) {
        const classes = new Set(result.className.split(' ').filter(Boolean));
        if (enabled ?? !classes.has(value)) classes.add(value); else classes.delete(value);
        result.className = [...classes].join(' ');
      },
      add(...values) { values.forEach(value => this.toggle(value, true)); },
      remove(...values) { values.forEach(value => this.toggle(value, false)); },
    };
    return result;
  }
  const element = selector => { if (!elements.has(selector)) elements.set(selector, node()); return elements.get(selector); };
  class Stream {
    constructor(url) { this.url = url; this.listeners = {}; this.closed = false; streams.push(this); }
    addEventListener(name, callback) { this.listeners[name] = callback; }
    close() { this.closed = true; }
    emit(name, payload, lastEventId = '') { this.listeners[name]?.({data: JSON.stringify(payload), lastEventId}); }
  }
  const context = vm.createContext({
    document: {querySelector: element, querySelectorAll: () => [], createElement: () => node(), createDocumentFragment: () => node(true)},
    window: {addEventListener() {}}, EventSource: Stream,
    Option: function(text, value) { this.text = text; this.value = value; },
    localStorage: {getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value)},
    setTimeout, clearTimeout, console, URLSearchParams, AbortController, TextDecoder,
    fetch: async (url, options = {}) => { requests.push({url, ...options}); return {ok: true, json: async () => context.payload}; },
  });
  vm.runInContext(app, context);
  const run = code => vm.runInContext(code, context);
  element('#calendar-view').className = 'active';
  element('#year').replaceChildren(...[2023,2025,2026].map(year => ({text: String(year), value: String(year)})));
  element('#year').value = '2025';
  run(`state.selected = {id:'goes18:ABI-L1b-RadC',source_id:'goes18',product:'ABI-L1b-RadC',cadence:'5m',metadata:{}};
    state.coverage.supported = true; state.coverage.bands = [2,7];`);
  return {context, run, element, streams, requests};
}

function fixedDay(h) {
  h.run(`const times = Array.from({length:288},(_,index)=>index*5).filter(minute=>minute!==905)
    .map(minute=>['2025-06-09T'+String(Math.floor(minute/60)).padStart(2,'0')+':'+String(minute%60).padStart(2,'0')+':21Z',minute]);
    const cells = times.flatMap((_,index)=>[2,7].map(band=>[index,band,1,1,0,0]));
    state.coverage.dayData = {v:1,mode:'grid',cadence:5,official_state:2,times,cells};
    state.coverage.cells = new Map(cells.map(cell=>[cell[0]+':'+cell[1],cell]));`);
}

test('calendar distinguishes absent, partial, completed and indexing days', async () => {
  const h = harness();
  const cases = [
    [[2, 12, 0, 0, 0, 0, 0, 0, 0, 0, 0], 'missing'],
    [[2, 12, 3, 0, 0, 0, 0, 0, 0, 0, 0], 'partial'],
    [[2, 12, 12, 0, 0, 0, 0, 0, 0, 0, 0], 'complete'],
  ];
  for (const [row, expected] of cases) {
    assert.equal(h.context.coverageStatus(row, 2, 0, false, 'grid'), expected);
  }
  const [full, partial, missing] = [
    ['2025-01-01', 'complete', 12, 12, false],
    ['2025-01-02', 'partial', 12, 3, false],
    ['2025-01-03', 'missing', 12, 0, true],
  ].map(([day, status, official_count, local_ok_count, indexing]) => ({day, status, official_count, local_ok_count, indexing}));
  h.run('state.coverage.supported = false;');
  h.run('state.dayState = new Map();');
  for (const item of [full, partial, missing]) h.run(`state.dayState.set(${JSON.stringify(item.day)}, ${JSON.stringify(item)});`);
  h.context.renderCalendar();
  assert.equal(h.element('#year-grid').querySelector('[data-day="2025-01-01"]').className, 'c complete');
  assert.equal(h.element('#year-grid').querySelector('[data-day="2025-01-02"]').className, 'c partial');
  assert.equal(h.element('#year-grid').querySelector('[data-day="2025-01-03"]').className, 'c missing indexing');
  const css = await readFile(new URL('./static/styles.css', import.meta.url), 'utf8');
  assert.match(css, /\.c\.missing\{background:#fff\}/);
  assert.match(css, /\.c\.partial\{background:var\(--orange\)\}/);
  assert.match(css, /\.coverage-year \.c i\.missing[^\n]*background:#fff/);
  assert.match(css, /\.coverage-year \.c i\.processing[^\n]*var\(--yellow\)/);
});

test('year capacity keeps the reserved total visible while archive statistics load', async () => {
  const h = harness();
  const metrics = h.element('#year-product-metrics');
  metrics.isConnected = true;
  metrics.getBoundingClientRect = () => ({height: 20, top: 50, bottom: 70});
  h.context.window.innerHeight = 600;
  const scheduled = [];
  h.context.setTimeout = (callback, delay) => {
    if (delay === 3000) scheduled.push(callback);
  };
  h.context.payload = {archived_bytes: null, archive_pending: true, in_flight_bytes: 2000, in_flight_scope:'product_year_tasks', in_flight_files:2};
  h.context.prepareYearMetrics(metrics, {id: 'modis:capacity'}, 2025);
  await new Promise(setImmediate);
  assert.equal(metrics.children[1].textContent, '已归档 统计中… · 在途 约 2 kB');
  assert.equal(scheduled.length, 1);
  h.context.payload = {archived_bytes: 3000, in_flight_bytes: 2000, in_flight_scope:'product_year_tasks', in_flight_files:2};
  scheduled[0]();
  await new Promise(setImmediate);
  assert.equal(metrics.children[1].textContent, '已归档 3 kB · 在途 约 2 kB');
  assert.match(metrics.children[1].title, /当前产品和观测年下载任务，2 个文件/);
  assert.equal(h.requests.length, 2);
});

test('multiband days are white only if every band is locally absent', () => {
  const h = harness();
  const makeRow = (ordinal, totals) => [ordinal, 'partial', 12, 0, 2, 0, 0, 12, 0, 0, 0, '', totals, 2, 'grid'];
  const partlySaved = makeRow(0, [
    [2, 12, 0, 2, 0, 1, 0, 0, 0, 0, 0], // One valid file, no completely covered slots.
    [7, 12, 0, 2, 0, 0, 0, 0, 0, 0, 0],
  ]);
  const fullyAbsent = makeRow(1, [
    [2, 12, 0, 2, 0, 0, 0, 0, 0, 0, 0],
    [7, 12, 0, 2, 0, 0, 0, 0, 0, 0, 0],
  ]);
  h.run(`applyCoverageYearRows(2025, ${JSON.stringify([partlySaved, fullyAbsent])})`);
  h.context.renderCoverageYear();
  const grid = h.element('#year-grid');
  const partialDay = grid.querySelector('[data-day="2025-01-01"]');
  const emptyDay = grid.querySelector('[data-day="2025-01-02"]');
  assert.deepEqual(partialDay.children.map(cell => cell.className), ['partial', 'partial']);
  assert.deepEqual(emptyDay.children.map(cell => cell.className), ['missing', 'missing']);
  assert.equal(h.context.coverageStatus(partlySaved[12][1], 2, 5, true, 'grid', true), 'partial',
    'a missing band remains orange when viewing hourly coverage');
  assert.match(h.context.dayTip('2025-01-01'), /部分完成/);
  h.run('state.coverage.band=7');
  assert.match(h.context.dayTip('2025-01-01'), /C07.*部分完成/);
});

test('cold yearly materialization paints fast summary then streams precise band colors', () => {
  const h = harness();
  const placeholder = [0, 'partial', 1, 0, 1, 0, 0, 1, 0, 0, 0, 'rev', [], 2, 'grid', false];
  h.run(`applyCoverageYearRows(2025, ${JSON.stringify([placeholder])})`);
  h.context.renderCoverageYear();
  const cell = h.element('#year-grid').querySelector('[data-day="2025-01-01"]');
  assert.ok(cell.children.every(band => band.className === 'partial'), 'fast initial summary should not be white');
  const hydrated = [0, 'partial', 1, 0, 1, 0, 0, 1, 0, 0, 0, 'rev',
    [[2, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0], [7, 1, 0, 1, 0, 0, 0, 0, 0, 0, 0]], 2, 'grid', true];
  h.run(`applyCoverageYearRows(2025, ${JSON.stringify([hydrated])})`);
  h.context.updateCell('2025-01-01');
  assert.equal(cell.children[0].className, 'complete_official_gap');
  assert.equal(cell.children[1].className, 'partial', 'missing band orange because another band has local data');
});

test('two startup year loaders share one network request', async () => {
  const h = harness();
  h.run("payload={v:1,year:2025,bands:[2,7],days:[]};");
  const first = h.context.loadCoverageYear(false);
  const second = h.context.loadCoverageYear(false);
  await Promise.all([first, second]);
  const requests = h.requests.filter(request => request.url.startsWith('/api/coverage/year?'));
  assert.equal(requests.length, 1);
});

test('MODIS year requests are deduplicated while in flight', async () => {
  const h = harness();
  h.run("payload={product:'modis:C1443536017-LAADS',year:2023,days:[]};");
  const a = h.context.requestYear('modis:C1443536017-LAADS', 2023);
  const b = h.context.requestYear('modis:C1443536017-LAADS', 2023);
  assert.equal(a, b);
  await Promise.all([a, b]);
  assert.equal(h.requests.filter(item => item.url.startsWith('/api/year?')).length, 1);
});

test('month bands and missing time slots use orange if another band has local data', () => {
  const h = harness();
  h.element('#month').value = '5';
  const part = [2, 12, 0, 2, 0, 1, 0, 0, 0, 0, 0];
  const absent = [7, 12, 0, 2, 0, 0, 0, 0, 0, 0, 0];
  const hours = Array.from({length: 24}, (_, hour) => [hour, 2, 0, 0, 0, 0]);
  h.run(`state.coverage.month = {days: [
    [1, 2, 0, 'grid', ${JSON.stringify([part, absent])}, ${JSON.stringify(hours)}],
    [2, 2, 0, 'grid', ${JSON.stringify([[2,12,0,2,0,0,0,0,0,0,0], absent])}, ${JSON.stringify(hours)}]
  ]}`);
  h.context.renderCoverageMonth();
  const grid = h.element('#month-grid');
  const withData = grid.children[0], withoutData = grid.children[1];
  assert.match(withData.children[0].style.background, /var\(--orange\)/);
  assert.doesNotMatch(withData.children[0].style.background, /missing/);
  assert.equal(withData.children[2].children[0].className, 'month-hour partial');
  assert.equal(withoutData.children[2].children[0].className, 'month-hour missing');
});

test('daily missing slots are orange when any band has data that day', () => {
  const h = harness();
  h.run(`state.coverage.dayData={mode:'grid',cadence:60,official_state:2,
    times:[['2025-06-09T00:00:00Z',0],['2025-06-09T01:00:00Z',60]],
    cells:[[0,2,2,1,0,0],[0,7,1,0,0,0],[1,2,1,0,0,0],[1,7,1,0,0,0]]};
    state.coverage.cells=new Map(state.coverage.dayData.cells.map(cell=>[cell[0]+':'+cell[1],cell]));`);
  const day = h.run('state.coverage.dayData');
  assert.equal(h.context.coverageCellState(day, [0], 7).status, 'partial');
  assert.equal(h.context.coverageCellState(day, [1], 7).status, 'partial');
  h.run('state.coverage.dayData.cells[0][3]=0; state.coverage.cells.get("0:2")[3]=0');
  assert.equal(h.context.coverageCellState(day, [0], 7).status, 'missing');
  assert.equal(h.context.coverageCellState(day, [1], 7).status, 'missing');
});

test('daily band overview does not hide file errors behind missing official slots', () => {
  const h = harness();
  h.run(`state.coverage.bands=[2,7]; state.coverage.time='all';
    state.coverage.dayData={mode:'grid',cadence:60,official_state:2,times:[['2025-06-09T00:00:00Z',0]]};
    state.coverage.cells=new Map([['0:2',[0,2,1,0,1,0]]]);`);
  assert.equal(h.context.coverageDayHours(h.run('state.coverage.dayData'))[0].slots[0].status, 'error');
  h.run(`state.coverage.cells.set('0:2',[0,2,1,0,0,1]);`);
  assert.equal(h.context.coverageDayHours(h.run('state.coverage.dayData'))[0].slots[0].status, 'processing');
});

test('daily coverage defaults to the entire day and preserves a chosen hour during incremental refresh', async () => {
  const h = harness(); fixedDay(h);
  assert.equal(h.run('state.coverage.hour'), -1);
  h.context.payload = h.run('state.coverage.dayData');
  h.run('renderCoverageShell = () => {};');
  await h.context.openCoverageDay('2025-06-09');
  assert.equal(h.element('#coverage-hour').value, '-1');
  assert.equal(h.element('#coverage-matrix').children[3].children.length, 288);
  assert.equal(h.element('#coverage-matrix').children[3].style.gridTemplateColumns, 'repeat(288,minmax(3px,1fr))');
  assert.equal(h.element('#coverage-matrix').style.minWidth, '1247px');
  assert.equal(h.element('#coverage-day-overview').children.length, 24);
  const grid = h.element('#year-grid'), replacements = grid.replacements;
  const selected = grid.querySelector('[data-day="2025-06-09"]');
  h.run('state.coverage.hour = 15');
  await h.context.openCoverageDay('2025-06-09');
  assert.equal(h.element('#coverage-hour').value, '15');
  assert.equal(grid.replacements, replacements, 'same-day refresh rebuilt the year');
  assert.equal(grid.querySelector('[data-day="2025-06-09"]'), selected);
  await h.context.openCoverageDay('2025-06-10');
  assert.equal(h.element('#coverage-hour').value, '-1');
});

test('fixed timelines distinguish official gaps, band-specific gaps, local absence and unknown indexing', () => {
  const h = harness(); fixedDay(h);
  const columns = h.context.coverageDayColumns(h.run('state.coverage.dayData'));
  assert.equal(columns.length, 288);
  const gap = columns.find(column => column.label === '15:05');
  assert.equal(h.context.coverageCellState(h.run('state.coverage.dayData'), gap.indices, 2).status, 'official_missing');
  h.run('state.coverage.cells.delete("0:7"); state.coverage.cells.get("0:2")[3] = 0;');
  assert.equal(h.context.coverageCellState(h.run('state.coverage.dayData'), [0], 7).status, 'official_missing');
  assert.equal(h.context.coverageCellState(h.run('state.coverage.dayData'), [0], 2).status, 'partial');
  h.context.renderCoverageDay();
  assert.equal(h.element('#coverage-matrix').children[3].children[181].className, 'matrix-cell band-slot official_missing');
  assert.match(h.element('#coverage-day-summary').textContent, /全天官方缺时次/);
  h.run('state.coverage.dayData.official_state = 0');
  assert.equal(h.context.coverageCellState(h.run('state.coverage.dayData'), [], 2).status, 'unknown');
  h.run('state.coverage.time = "hourly"');
  assert.equal(h.context.coverageDayColumns(h.run('state.coverage.dayData')).length, 24);
  h.run('state.coverage.hour = 15');
  h.context.renderCoverageDay();
  assert.equal(h.element('#coverage-hour').value, '-1');
  assert.equal(h.element('#coverage-matrix').children[3].children.length, 24);
});

test('event timelines use actual timestamps including seconds and never invent fixed-period gaps', () => {
  const h = harness(); fixedDay(h); h.context.renderCoverageDay();
  assert.match(h.element('#coverage-hour').options[16].text, /官方缺/);
  h.run(`state.coverage.bands = [1]; state.coverage.dayData = {mode:'events',official_state:2,
    times:[['2025-06-09T00:01:02.500Z',-1],['2025-06-09T22:30:40Z',-1]],cells:[[0,1,1,1,0,0],[1,1,1,0,0,0]]};
    state.coverage.cells = new Map(state.coverage.dayData.cells.map(cell=>[cell[0]+':'+cell[1],cell]));`);
  h.context.renderCoverageDay();
  assert.equal(h.element('#coverage-hour').options[16].text, '15:00');
  const track = h.element('#coverage-matrix').children[3];
  assert.equal(track.className, 'band-track events');
  assert.equal(track.children.length, 2);
  assert.ok(Math.abs(parseFloat(track.children[0].style.left) - 62.5/864) < 1e-8);
  assert.ok(Math.abs(parseFloat(track.children[1].style.left) - 81040/864) < 1e-8);
  assert.equal(track.children[1].className, 'matrix-cell band-slot partial');
});

test('index SSE stays attached while idle and mutates only changed day cells, including removals', () => {
  const h = harness();
  h.context.renderCoverageYear();
  const grid = h.element('#year-grid'), initialReplacements = grid.replacements;
  const first = grid.querySelector('[data-day="2025-01-01"]'), second = grid.querySelector('[data-day="2025-01-02"]');
  const untouched = second.children[0];
  h.context.ensureIndexStream('goes18:ABI-L1b-RadC', 2025);
  const stream = h.streams[0];
  assert.match(stream.url, /watch=1$/);
  const row = [0,'complete',2,2,2,2,0,0,0,0,false,'',[[2,288,288,24,24,0,0,0,0,0,0]],2,'grid'];
  stream.emit('index', {coverage:true,bands:[2,7],days:[row],active:false});
  assert.equal(first.children[0].className, 'complete');
  assert.equal(grid.replacements, initialReplacements);
  assert.equal(grid.querySelector('[data-day="2025-01-01"]'), first);
  assert.equal(second.children[0], untouched);
  assert.equal(stream.closed, false);
  stream.emit('index', {coverage:true,days:[],removed:['2025-01-01'],active:false});
  assert.equal(first.children.length, 0);
  stream.emit('error');
  assert.match(h.element('#archive-scan-state').textContent, /重连中/);
  stream.emit('open');
  assert.doesNotMatch(h.element('#archive-scan-state').textContent, /重连中/);
  h.element('#year').value = '2026';
  h.context.ensureIndexStream('goes18:ABI-L1b-RadC', 2026);
  stream.emit('index', {coverage:true,days:[row],active:false});
  assert.equal(first.children.length, 0);
  assert.equal(stream.closed, true);
});

test('all products render pending downloads as processing and unindexed work as breathing grey', () => {
  const h = harness();
  h.run(`state.coverage.supported = false;
    state.dayState = new Map([
      ['2025-01-01',{status:'missing',indexing:1,official_count:0}],
      ['2025-01-02',{status:'processing',indexing:0,official_count:3,download_count:2}],
      ['2025-01-03',{status:'error',indexing:0,official_count:3,error_count:1}],
      ['2025-01-04',{status:'complete',indexing:0,official_count:3,local_ok_count:3}]
    ]);`);
  h.context.renderCalendar();
  const grid = h.element('#year-grid');
  assert.equal(grid.querySelector('[data-day="2025-01-01"]').className, 'c unknown indexing');
  assert.equal(grid.querySelector('[data-day="2025-01-02"]').className, 'c processing');
  assert.equal(grid.querySelector('[data-day="2025-01-03"]').className, 'c error');
  assert.equal(grid.querySelector('[data-day="2025-01-04"]').className, 'c complete');
  assert.match(h.context.dayTip('2025-01-02'), /已选待下载时次 2/);
  h.run(`state.coverage.supported = true;
    state.coverage.yearDays = new Map([['2025-01-01',[0,'unknown',0,0,0,0,0,0,0,0,1,'',[],0,'grid']]]);`);
  h.context.renderCoverageYear();
  assert.match(grid.querySelector('[data-day="2025-01-01"]').className, /indexing/);
});

test('all calendar granularities share yellow stripe and grey animation styling', async () => {
  const css = await readFile(new URL('./static/styles.css', import.meta.url), 'utf8');
  for (const selector of ['.c.processing', '.month-hour.processing', '.matrix-cell.processing', '.day-hour-slot.processing']) {
    assert.ok(css.includes(selector), `missing status styling for ${selector}`);
  }
  assert.match(css, /\.c\.indexing\{[^}]*animation:index-breath/);
  assert.match(css, /prefers-reduced-motion:reduce/);
});

test('archive SSE shows status and available years, without overriding a remembered product year', () => {
  const h = harness({'satellite-data-calendar-years-v1': '{"goes18:ABI-L1b-RadC":"2025"}'});
  h.run('changeCalendarYear = () => { throw new Error("remembered year was overridden"); };');
  h.context.ensureIndexStream('goes18:ABI-L1b-RadC', 2025);
  h.streams[0].emit('archive', {product:'goes18:ABI-L1b-RadC',year:2025,files:287,year_files:287,
    first_day:'2023-06-01',last_day:'2026-06-09',years:[{year:2025,files:287}],official_days:2,
    queued_days:3,running_days:1,retry_days:4,scan:{state:'running',observed_files:128}});
  assert.match(h.element('#archive-scan-state').textContent, /已扫描 128/);
  assert.match(h.element('#archive-product-state').textContent, /2025 年 287/);
  assert.match(h.element('#archive-product-state').textContent, /退避重试 4/);
  assert.equal(h.element('#year').options[1].text, '2025 · 本地 287');
  assert.equal(h.element('#year').value, '2025');
  const fresh = harness();
  fresh.run('changeCalendarYear = () => {};');
  fresh.context.ensureIndexStream('goes18:ABI-L1b-RadC', 2025);
  fresh.streams[0].emit('archive', {product:'goes18:ABI-L1b-RadC',year:2025,last_day:'2023-06-01'});
  assert.equal(fresh.element('#year').value, '2023');
});

function family(h) {
  h.run(`state.collections = ['goes16','goes18','goes19'].map(source => ({id:source+':ABI-L1b-RadF',source_id:source,
    satellite:source.replace('goes','GOES-'),instrument:'ABI',level:'L1b',product:'ABI-L1b-RadF',metadata:{}}));
    state.selected = state.collections[1]; state.coverage.supported = false; satelliteEl.value = '';
    instrumentEl.value = ''; levelEl.value = '';`);
}

test('single-satellite families select their satellite and omit the all-satellites option', () => {
  const h = harness();
  for (const satellite of ['CALIPSO', 'CloudSat', 'EarthCARE', 'MTG', 'ECMWF']) {
    h.context.satellite = satellite;
    h.run(`state.collections = [{id:'fixture',satellite,instrument:'sensor',level:'L2',product:'product',metadata:{}}];
      rebuildFilters('source', false);`);
    assert.equal(h.element('#satellite').value, satellite);
    assert.deepEqual(h.element('#satellite').options.map(option => option.value), [satellite]);
  }
});

test('joint MODIS data never create a third satellite and remain selectable from either platform', () => {
  const h = harness();
  h.run(`state.collections = [{id:'terra',source_id:'modis',satellite:'Terra',instrument:'MODIS',level:'L2',product:'MOD04'},
    {id:'aqua',source_id:'modis',satellite:'Aqua',instrument:'MODIS',level:'L2',product:'MYD04'},
    {id:'joint',source_id:'modis',satellite:'Terra / Aqua',instrument:'MODIS',level:'L3',product:'MCD19'}];
    rebuildFilters('source', false);`);
  assert.deepEqual(h.element('#satellite').options.map(option => option.value), ['', 'Aqua', 'Terra']);
  assert.match(h.element('#product').options.find(option => option.value === 'joint').text, /Terra \+ Aqua 联合产品/);
  h.element('#satellite').value = 'Aqua';
  assert.deepEqual(Array.from(h.run('filteredCollections(1)'), product => product.id), ['aqua', 'joint']);
  assert.match(h.context.calendarProductLabel(h.run('state.collections[2]')), /联合产品/);
  assert.deepEqual(Array.from(h.context.satelliteTimelineData(h.run('state.collections')), row => row.filter), ['Terra', 'Aqua']);
});

test('CALIPSO levels from an older stored catalog have an L prefix without duplicate prefixes', () => {
  const h = harness();
  for (const [input, expected] of [['1', 'L1'], ['1B', 'L1B'], ['2', 'L2'], ['L2', 'L2'], ['', '']]) {
    assert.equal(h.context.catalogLevel('calipso', input), expected);
  }
  assert.equal(h.context.catalogLevel('goes18', 'L1b'), 'L1B');
});

test('MTG level-one options include the precise product type and precede other products', () => {
  const h = harness();
  h.run(`sourceEl.value = 'mtg'; state.collections = [
    {id:'l2',satellite:'MTG',instrument:'FCI',level:'L2',product:'EO:EUM:DAT:0678',metadata:{}},
    {id:'normal',satellite:'MTG',instrument:'FCI',level:'L1c',product:'EO:EUM:DAT:0662',metadata:{product_type:'FCI-1C-RRAD-FDHSI-FD'}},
    {id:'high',satellite:'MTG',instrument:'FCI',level:'L1c',product:'EO:EUM:DAT:0665',metadata:{product_type:'FCI-1C-RRAD-HRFI-FD'}}];
    rebuildFilters('source', false);`);
  assert.deepEqual(h.element('#product').options.map(option => option.value), [':all-archived:', 'normal', 'high', 'l2']);
  assert.equal(h.element('#product').value, 'normal');
  assert.equal(h.element('#product').options[0].text, '全部');
  assert.match(h.element('#product').options[1].text, /L1c.*FDHSI.*0662/);
  assert.match(h.element('#product').options[2].text, /L1c.*HRFI.*0665/);
  h.run(`rebuildFilters('source', false, {product: ':all-archived:'});`);
  assert.equal(h.element('#product').value, ':all-archived:');
});

test('all satellites use the same scientific product and version, including MODIS and VIIRS counterparts', () => {
  const h = harness(); family(h);
  assert.deepEqual(Array.from(h.context.selectedCalendarProducts(), product => product.satellite), ['GOES-18', 'GOES-16', 'GOES-19']);
  h.element('#satellite').value = 'GOES-18';
  assert.equal(h.context.selectedCalendarProducts().length, 1);
  h.run(`satelliteEl.value = ''; state.collections = [
    {id:'terra',source_id:'modis',satellite:'Terra',instrument:'MODIS',level:'L1B',product:'MOD021KM',metadata:{version:'61'}},
    {id:'aqua',source_id:'modis',satellite:'Aqua',instrument:'MODIS',level:'L1B',product:'MYD021KM',metadata:{version:'61'}},
    {id:'old',source_id:'modis',satellite:'Aqua',instrument:'MODIS',level:'L1B',product:'MYD021KM',metadata:{version:'6'}},
    {id:'other',source_id:'modis',satellite:'Aqua',instrument:'MODIS',level:'L1B',product:'MYD02HKM',metadata:{version:'61'}}];
    state.selected = state.collections[0];`);
  assert.deepEqual(Array.from(h.context.selectedCalendarProducts(), product => product.id), ['terra', 'aqua']);
  assert.equal(h.context.calendarProductType({source_id:'viirs',product:'VNP02MOD'}), h.context.calendarProductType({source_id:'viirs',product:'VJ202MOD'}));
});

test('calendar version options follow upstream filters and restore the selected family version', () => {
  const h = harness();
  h.run(`sourceEl.value = 'modis';
    updateSelectedProduct = ({year} = {}) => { state.selected = selectedCollection(); globalThis.selectedYear = year; };
    const catalog = [
      {product_key:'different',data_type:'MYD03',version:'61',resolution:'1 km'},
      {product_key:'old',data_type:'MYD04',version:'6',resolution:'1 km'},
      {product_key:'current',data_type:'MYD04',resolution:'1 km',metadata:{version:'61'}},
      {product_key:'unspecified',data_type:'MYD05',resolution:'5 km'},
    ].map(row => ({source_id:'modis',satellite:'Aqua',instrument:'MODIS',level:'L2',...row}));
    applyCatalog(catalog, 'modis', {family:'modis',version:'6',product:'old'});`);
  const version = h.element('#version'), products = h.element('#product');
  assert.deepEqual(version.options.map(option => option.value), ['', '6', '61']);
  assert.equal(version.value, '6');
  assert.deepEqual(products.options.map(option => option.value), [':all-archived:', 'old']);
  version.value = '61';
  h.context.rebuildFilters('version');
  assert.equal(products.value, 'current');
  assert.equal(h.context.selectedYear, '2025');
  assert.match(h.context.calendarProductLabel(h.run('state.selected')), /版本 61/);
  h.context.persistFilters();
  assert.equal(h.context.readFamilyFilters('modis').version, '61');
  h.element('#resolution').value = '5 km';
  h.context.rebuildFilters('resolution');
  assert.equal(version.disabled, true);
  assert.equal(version.value, '');
  assert.deepEqual(products.options.map(option => option.value), [':all-archived:', 'unspecified']);
});

test('EarthCARE calendar keeps the highest collection version and renders processing baselines', () => {
  const h = harness();
  h.run(`sourceEl.value = 'earthcare';
    const catalog = [
      {product_key:'earthcare:EarthCAREL2Products_MAAP:ACM_CAP_2B', source_id:'earthcare', satellite:'EarthCARE', instrument:'Synergy', level:'L2B', data_type:'ACM_CAP_2B', version:'2.0', archived_revisions:{2025:['BA']}},
      {product_key:'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B', source_id:'earthcare', satellite:'EarthCARE', instrument:'Synergy', level:'L2B', data_type:'ACM_CAP_2B', version:'4.0', archived_revisions:{2025:['BD']}},
    ];
    applyCatalog(catalog, 'earthcare', {family:'earthcare', product:ALL_PRODUCTS});`);
  assert.deepEqual(Array.from(h.run('calendarVisibleCollections().map(item => item.id)')), ['earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B']);
  assert.doesNotMatch(h.context.calendarProductLabel(h.run('state.collections[1]')), /基线/);
  h.element('#version').value = '2.0';
  h.context.rebuildFilters('version', false);
  assert.deepEqual(Array.from(h.run('calendarVisibleCollections().map(item => item.id)')), ['earthcare:EarthCAREL2Products_MAAP:ACM_CAP_2B']);
});

test('EarthCARE calendar greys out JAXA while the channel is offline', () => {
  const h = harness();
  h.run(`sourceEl.value='earthcare'; applyCatalog([
    {product_key:'earthcare:GPortal:CPR_FMR_2A', source_id:'earthcare', satellite:'EarthCARE', instrument:'CPR', level:'L2A', data_type:'CPR_FMR_2A'},
    {product_key:'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B', source_id:'earthcare', satellite:'EarthCARE', instrument:'Synergy', level:'L2B', data_type:'ACM_CAP_2B'}
  ], 'earthcare', {family:'earthcare', distributor:'JAXA', product:'earthcare:GPortal:CPR_FMR_2A'});`);
  const select = h.element('#distributor');
  assert.deepEqual(select.options.map(option => [option.value, Boolean(option.disabled)]), [['', false], ['MAAP', false], ['JAXA', true]]);
  assert.equal(select.value, 'MAAP');
  select.value = '';
  h.context.rebuildFilters('distributor', false);
  assert.deepEqual(Array.from(h.run('filteredCollections().map(item => item.id)')), ['earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B']);
});

test('EarthCARE calendar exposes JAXA and MAAP as an upper distributor filter', () => {
  const h = harness();
  h.run(`offlineDistributors.clear(); state.collections = [
    {id:'earthcare:GPortal:CPR_FMR_2A', source_id:'earthcare', satellite:'EarthCARE', instrument:'CPR', level:'L2A', product:'CPR_FMR_2A', metadata:{distributor:'JAXA G-Portal'}},
    {id:'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B', source_id:'earthcare', satellite:'EarthCARE', instrument:'Synergy', level:'L2B', product:'ACM_CAP_2B', metadata:{distributor:'ESA MAAP'}}
  ]; sourceEl.value='earthcare'; rebuildFilters('source', false);`);
  assert.deepEqual(h.element('#distributor').options.map(option => option.value), ['', 'JAXA', 'MAAP']);
  assert.equal(h.element('#distributor').value, 'MAAP');
  const restored = saved => {
    h.element('#distributor').value = '';
    h.run(`rebuildFilters('source', false, ${JSON.stringify(saved)})`);
    return h.element('#distributor').value;
  };
  assert.equal(restored({distributor:'all'}), '');
  assert.equal(restored({distributor:'JAXA'}), 'JAXA');
  assert.equal(restored({distributor:''}), 'MAAP');
  assert.equal(restored({distributor:'', product:'earthcare:GPortal:CPR_FMR_2A'}), '');
  h.element('#distributor').value = 'JAXA';
  h.context.rebuildFilters('distributor', false);
  assert.deepEqual(Array.from(h.run('filteredCollections().map(item => item.id)')), ['earthcare:GPortal:CPR_FMR_2A']);
});

test('EarthCARE baseline control is local to the product calendar and changes the selected baseline', () => {
  const h = harness();
  const product = {id:'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B', source_id:'earthcare', product:'ACM_CAP_2B', data_type:'ACM_CAP_2B', archived_revisions:{2025:['BC', 'BD']}};
  const control = h.context.calendarRevisionControl(product, h.context.updateCalendarRevision);
  assert.equal(control.className, 'year-revision');
  assert.equal(control.children[0].textContent, '基线');
  assert.deepEqual(control.children[1].options.map(option => option.value), ['BD,BC', 'BD', 'BC']);
  assert.equal(control.children[1].value, 'BD,BC');
  h.run(`state.collections = [${JSON.stringify(product)}]; state.selected = ${JSON.stringify(product)}; productEl.value = 'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B';`);
  control.children[1].value = 'BC';
  control.children[1].listeners.change();
  assert.equal(h.run('selectedCalendarRevision(state.selected)'), 'BC');
  assert.equal(h.run('calendarProductLabel(state.selected)').includes('基线 BC'), false);
});

test('all-products EarthCARE calendars keep baseline controls independent per product', async () => {
  const h = harness();
  const products = [
    {id:'earthcare:EarthCAREL2Products_MAAP:ACM_CAP_2B', source_id:'earthcare', product:'ACM_CAP_2B', data_type:'ACM_CAP_2B', version:'2.0', archived_revisions:{2025:['BA', 'BB']}},
    {id:'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B', source_id:'earthcare', product:'ACM_CAP_2B', data_type:'ACM_CAP_2B', version:'4.0', archived_revisions:{2025:['BC', 'BD']}},
  ];
  h.run(`productEl.value = ALL_PRODUCTS; state.calendarOverview.products = new Map(${JSON.stringify(products)}.map(product => [product.id, product]));
    state.calendarOverview.panels.clear(); state.calendarOverview.shown.clear();`);
  h.context.payload = {days:[]};
  h.context.renderOverviewBatch(products.map(product => ({product: product.id, spans:[[0, 1, 1]]})), 2025);
  await new Promise(setImmediate);
  const panels = h.element('#satellite-year-calendars').children;
  const firstControl = h.element('#year-product-baseline').children[0].children[1];
  const secondControl = panels[0].children[0].children[2].children[1];
  assert.deepEqual(firstControl.options.map(option => option.value), ['BB,BA', 'BB', 'BA']);
  assert.deepEqual(secondControl.options.map(option => option.value), ['BD,BC', 'BD', 'BC']);
  h.requests.length = 0;
  firstControl.value = 'BA';
  firstControl.listeners.change();
  await new Promise(setImmediate);
  const request = h.requests.at(-1);
  assert.equal(new URL(request.url, 'https://fixture.invalid').searchParams.get('product'), products[0].id);
  assert.equal(new URL(request.url, 'https://fixture.invalid').searchParams.get('baseline'), 'BA');
  assert.equal(new URL(request.url, 'https://fixture.invalid').searchParams.get('enqueue'), '0');
  assert.equal(h.run(`selectedCalendarRevision(state.calendarOverview.products.get(${JSON.stringify(products[1].id)}))`), 'BD,BC');
});

test('all satellite calendars stream once and patch only the matching calendar', async () => {
  const h = harness(); family(h);
  await h.context.loadYear(true);
  assert.equal(h.requests.length, 0);
  assert.equal(h.streams.length, 3);
  for (const stream of h.streams) {
    assert.match(stream.url, /summary=1/);
    const status = stream.url.includes('goes18') ? 'complete' : 'missing';
    stream.emit('year', {days:[{day:'2025-01-01',status,official_count:144}],reset:true,ready:true}, 'rev1');
  }
  assert.equal(h.element('#satellite-year-calendars').children.length, 2);
  assert.equal(h.element('#year-grid').querySelector('[data-day="2025-01-01"]').className, 'c complete');
  const grid = h.run('state.satelliteYears.get("goes16:ABI-L1b-RadF").grid');
  const cell = grid.querySelector('[data-day="2025-01-01"]'), second = grid.children[grid.children.indexOf(cell) + 1];
  const original = grid.replacements;
  const stream = h.streams.find(stream => stream.url.includes('goes16'));
  stream.emit('index', {days:[{day:'2025-01-01',status:'partial',official_count:144,local_ok_count:10}]}, 'rev2');
  assert.equal(cell.className, 'c partial');
  assert.equal(grid.querySelector('[data-day="2025-01-01"]'), cell);
  assert.equal(grid.replacements, original);
  assert.equal(second.className, 'c unknown');
  assert.equal(h.element('#year-grid').querySelector('[data-day="2025-01-01"]').className, 'c complete');
  stream.emit('index', {days:[],removed:['2025-01-01']});
  assert.equal(cell.className, 'c unknown');
  h.context.stopIndexStream();
  assert.ok(h.streams.every(stream => stream.closed));
});

test('stale all-satellite reads cannot overwrite a newly selected year', async () => {
  const h = harness(); family(h);
  await h.context.loadYear(true);
  const before = [...h.streams];
  h.element('#year').value = '2026';
  await h.context.loadYear(true);
  for (const stream of before) stream.emit('year', {reset:true,ready:true,days:[{day:'2025-01-01',status:'complete'}]}, 'rev1');
  assert.equal(h.run('state.dayState.size'), 0);
  assert.ok(before.every(stream => stream.closed));
  assert.equal(h.streams.length, 6);
});

test('year snapshots paint progressively and an unchanged revision resumes without rebuilding', () => {
  const h = harness();
  h.context.loadYear(true);
  assert.equal(h.requests.length, 0);
  const stream = h.streams[0];
  const row = [0,'complete',288,288,24,24,0,0,0,0,0,'',[[2,288,288,24,24,0,0,0,0,0,0]],2,'grid'];
  stream.emit('year', {coverage:true,bands:[2],reset:true,days:[row]}, 'pending');
  const grid = h.element('#year-grid');
  const first = grid.querySelector('[data-day="2025-01-01"]');
  assert.equal(first.children[0].className, 'complete');
  assert.equal(h.run('state.mainYear.revision'), '');
  stream.emit('year', {coverage:true,ready:true,days:[]}, 'latest');
  h.context.stopIndexStream();
  h.context.loadYear(true);
  assert.match(h.streams[1].url, /revision=latest/);
  h.streams[1].emit('sync', {coverage:true}, 'latest');
  assert.equal(h.requests.length, 0);
  assert.equal(grid.querySelector('[data-day="2025-01-01"]'), first);
});

test('all products show recorded statuses in the appropriate year grid and skip products without dated records', async () => {
  const h = harness(); family(h);
  h.run(`state.sources = ['goes16','goes18','goes19'].map(id=>({id}));
    state.collections.find(item=>item.id==='goes19:ABI-L1b-RadF').metadata.version='2';
    state.collections.push({id:'goes18:GLM-L2-LCFA',source_id:'goes18',satellite:'GOES-18',
      instrument:'GLM',level:'L2',product:'GLM-L2-LCFA',metadata:{}});
    sourceEl.value='goes';state.selected=null;
    rebuildFilters('source',false,{product:ALL_PRODUCTS});`);
  assert.ok(h.element('#product').options.some(option => option.value === 'goes16:ABI-L1b-RadF'));
  const goes19 = {product:'goes19:ABI-L1b-RadF',spans:[[59,60,5]]};
  const rows = [
    {product:'goes18:ABI-L1b-RadF',spans:[[3,5,1], [5,6,10], [6,7,6], [7,8,25]]},
    {product:'missing-catalog',spans:[[0,1,0]]}, goes19,
    {product:'goes18:GLM-L2-LCFA',spans:[[0,1,10]]}, {done:true},
  ];
  h.context.fetch = async (url, options) => {
    h.requests.push({url,...options});
    return {ok:true,json:async () => rows};
  };
  const overview = h.context.loadYear(true);
  const frame = h.element('#year-calendar');
  assert.equal(frame.hidden, true);
  await overview;
  assert.equal(h.requests.length, 1);
  assert.match(h.requests[0].url, /^\/api\/calendar\/overview\?/);
  const main = h.element('#year-grid');
  assert.equal(main.children.length, 5);
  assert.equal(main.children[0].dataset.day, '2025-01-04');
  assert.equal(main.children[0].className, 'c complete');
  assert.match(h.element('#year-product-metrics').children[0].innerHTML, /覆盖 <b>50%<\/b>/);
  assert.deepEqual(main.children.slice(2).map(child => child.className), ['c downloading', 'c processing', 'c unknown indexing']);
  assert.equal(frame.hidden, false);
  assert.equal(frame.classList.contains('year-calendar-compact'), false);
  const panels = h.element('#satellite-year-calendars').children;
  assert.equal(panels.length, 2);
  assert.equal(panels[0].children[1].classList.contains('year-calendar-compact'), false);
  assert.equal(panels[1].children[1].classList.contains('year-calendar-compact'), true);
  assert.match(panels[0].children[0].children[1].children[0].innerHTML, /覆盖 <b>0%<\/b>/);
  assert.equal(h.element('#coverage-status').textContent, '');
  h.run(`instrumentEl.value='GLM';`);
  await h.context.loadYear(true);
  assert.equal(frame.classList.contains('year-calendar-compact'), true);
  assert.equal(main.children[0].className, 'c downloading');
  assert.equal(h.element('#calendar-months').children[1].style.gridColumn, '5');
  h.run(`instrumentEl.value='';`);
  h.run(`satelliteEl.value='GOES-16';`);
  await h.context.loadYear(true);
  assert.equal(h.requests.length, 1);
  assert.equal(main.children.length, 0);
  assert.equal(h.element('#satellite-year-calendars').children.length, 0);
  assert.equal(frame.hidden, true);
  assert.equal(h.element('#coverage-status').textContent, '所选年份暂无日历记录');
  h.run(`satelliteEl.value='GOES-19';`);
  await h.context.loadYear(true);
  assert.equal(h.requests.length, 1);
  assert.equal(main.children.length, 1);
  assert.equal(main.children[0].dataset.day, '2025-03-01');
  assert.equal(main.children[0].className, 'c missing');
  assert.equal(h.element('#satellite-year-calendars').children.length, 0);
  assert.equal(h.element('#coverage-status').textContent, '');
  h.run(`state.calendarOverview.cache.get('goes|2025').loadedAt -= 31_000;`);
  goes19.spans = [[59,60,10]];
  await h.context.loadYear(true);
  assert.equal(h.requests.length, 2);
  assert.equal(main.children[0].className, 'c downloading');
  h.run(`satelliteEl.value=''; rebuildFilters('satellite',false,{product:ALL_PRODUCTS});`);
  await h.context.loadYear(true);
  assert.equal(h.element('#satellite-year-calendars').children.length, 2);
  h.run(`versionEl.value='2'; rebuildFilters('version',false);`);
  await h.context.loadYear(true);
  assert.equal(h.requests.length, 2, 'version filter reuses the family snapshot');
  assert.equal(h.element('#satellite-year-calendars').children.length, 0);
  assert.match(h.element('#year-product-heading').textContent, /GOES-19.*版本 2/);
});

test('month index priority applies to every displayed satellite, not only the first', async () => {
  const h = harness(); family(h);
  h.element('#month').value = '5';
  h.context.payload = {days:[]};
  await h.context.queryMonth();
  const posts = h.requests.filter(request => request.method === 'POST');
  assert.equal(posts.length, 3);
  for (const post of posts) {
    const params = new URL(post.url, 'https://fixture.invalid').searchParams;
    assert.equal(params.get('start'), '2025-06-01');
    assert.equal(params.get('end'), '2025-07-01');
  }
  h.context.stopIndexStream();
});

test('homepage has no visible month filter and month indexing uses the internal month view', async () => {
  const {readFileSync} = await import('node:fs');
  const html = readFileSync(new URL('./static/index.html', import.meta.url), 'utf8');
  assert.doesNotMatch(html, /<label>\s*<span>月<\/span>/);
  assert.match(html, /<input[^>]*id="month"[^>]*type="hidden"/);
  const h = harness();
  h.run('state.coverage.supported = true; state.coverage.view = "year";');
  h.context.renderCoverageShell();
  assert.equal(h.element('#query-month').classList.contains('hidden'), true);
  h.run('state.coverage.view = "month";');
  h.context.renderCoverageShell();
  assert.equal(h.element('#query-month').classList.contains('hidden'), false);
  h.element('#month').value = '5';
  h.context.moveCoverageMonth(1);
  assert.equal(h.element('#month').value, '6');
});

test('explicit all-satellite filters survive catalog reloads while legacy single-source filters still migrate', () => {
  const h = harness();
  h.run(`state.sources = [{id:'goes18',name:'GOES-18'},{id:'goes19',name:'GOES-19'}];
    sourceEl.value = 'goes'; updateSelectedProduct = () => {};
    const catalog = state.sources.map(source => ({product_key:source.id+':ABI-L1b-RadF',source_id:source.id,
      satellite:source.name,instrument:'ABI',level:'L1b',data_type:'ABI-L1b-RadF',metadata:{}}));
    applyCatalog(catalog, 'goes', {family:'goes',source:'goes18',satellite:''});`);
  assert.equal(h.element('#satellite').value, '');
  h.run(`applyCatalog(catalog, 'goes', {source:'goes18'});`);
  assert.equal(h.element('#satellite').value, 'GOES-18');
});

test('all-satellite view defaults to the latest data year across all displayed products', () => {
  const h = harness(); family(h);
  h.run(`state.selected.metadata.last_day = '2023-12-31'; state.collections[2].metadata.last_day = '2026-10-01';
    selectCalendarYear(state.selected);`);
  assert.equal(h.element('#year').value, '2026');
  h.run(`localStorage.setItem(CALENDAR_YEARS_KEY, JSON.stringify({[state.selected.id]:'2025'})); selectCalendarYear(state.selected);`);
  assert.equal(h.element('#year').value, '2025');
});

test('EarthCARE calendar uses only this UTC year’s archived revisions and keeps channels separate', () => {
  const h = harness();
  const product = {id:'earthcare:EarthCAREL1Validated_MAAP:CPR_NOM_1B', source_id:'earthcare', product:'CPR_NOM_1B',
    processing_baselines:['EA'], archived_revisions:{2025:['CB','DA'],2026:['DB']}};
  const jaxa = {...product, id:'earthcare:GPortal:CPR_NOM_1B', archived_revisions:{2025:['vCb','CB']}};
  const commissioning = {...product, id:'earthcare:EarthCAREL0L1Products_MAAP:CPR_NOM_1B', metadata:{access_class:'commissioning'}};
  product.metadata = {access_class:'open'};
  assert.deepEqual(Array.from(h.context.calendarVisibleCollections([commissioning, product, jaxa]), p => p.id), [product.id,jaxa.id]);
  assert.equal(h.context.selectedCalendarRevision(product), 'DA,CB');
  assert.equal(h.context.selectedCalendarRevision(jaxa), 'vCb');
  assert.deepEqual(Array.from(h.context.calendarRevisionOptions(product)), ['DA','CB']);
  assert.equal(h.context.hasCalendarRevision({...product, archived_revisions:{}}), false);
  h.element('#year').value = '2026';
  assert.equal(h.context.selectedCalendarRevision(product), 'DB');
  assert.equal(h.context.calendarRevisionControl(product).children[0].textContent, '2026 年仅归档');
  assert.equal(h.context.calendarRevisionControl(product).children[1].textContent, 'DB');
  assert.equal(h.context.hasCalendarRevision(jaxa), false);
  assert.equal(h.context.dayTip('2026-01-01', new Map([['2026-01-01',{status:'no_revision'}]]),product).includes('待索引'), false);
});

test('EarthCARE capacity follows the selected archived baseline, keeping in-flight scope explicit', async () => {
  const h = harness();
  const metrics = h.element('#year-product-metrics');
  metrics.isConnected = true;
  const product = {id:'earthcare:EarthCAREL1Validated_MAAP:CPR_NOM_1B', source_id:'earthcare', archived_revisions:{2025:['CB','DA']}};
  h.context.payload = {archived_bytes:5000, revision_bytes:{DA:3000,CB:2000}, in_flight_bytes:0};
  h.context.prepareYearMetrics(metrics,product,2025);
  await new Promise(setImmediate);
  assert.equal(metrics.children[1].textContent,'已归档 5 kB · 全年在途 0 B');
  h.run(`state.calendarRevisions.set('${product.id}|2025','CB')`);
  h.context.prepareYearMetrics(metrics,product,2025);
  await new Promise(setImmediate);
  assert.equal(metrics.children[1].textContent,'已归档 2 kB · 全年在途 0 B');
});

test('pending MAAP inventory remains visible outside verified dates without inflating coverage', async () => {
  const h = harness();
  const product = {id:'earthcare:JAXAL2Validated_MAAP:AC__CLP_2B', source_id:'earthcare', product:'AC__CLP_2B',
    metadata:{local_covered:false}, pending_maap_files:{'2025-02-01':{BB:3,CB:7},'2026-02-01':{CB:50}}};
  assert.equal(h.context.hasCalendarRevision(product), false);
  assert.match(h.context.dayTip('2025-02-01', new Map(), product), /待校验.*BB 3 个、CB 7 个/);
  const metrics = h.element('#year-product-metrics');
  h.context.prepareYearMetrics(metrics,product,2025);
  assert.equal(metrics.children[2].textContent,'全年待校验 10 个');
  assert.equal(metrics.children[0].textContent,'完整日占比 —');
});

test('returning to EarthCARE reuses pending and mounted year panels even after the snapshot TTL', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B';
  const metrics=h.element('#year-product-metrics');
  metrics.isConnected=true;
  let release;
  const pending = new Promise(resolve => { release = resolve; });
  h.context.fetch = async (url, opts) => {
    h.requests.push({url,...opts});
    if (url.startsWith('/api/calendar/overview')) {
      await pending;
      return {ok:true,json:async()=>[{product:key,spans:[[0,1,1]]},{done:true}]};
    }
    if (url.startsWith('/api/year/capacity?')) return {ok:true,json:async()=>({revision_bytes:{BA:20,BC:15},in_flight_bytes:0})};
    return {ok:true,json:async()=>({days:[{day:'2025-01-01',status:'complete'}]})};
  };
  h.run(`state.sources=[{id:'earthcare'}]; sourceEl.value='earthcare'; yearEl.value='2025';
    applyCatalog([{product_key:'${key}',source_id:'earthcare',satellite:'EarthCARE',instrument:'Synergy',
      level:'L2B',data_type:'ACM_CAP_2B',version:'4.0',archived_revisions:{2025:['BA','BC']}}],
      'earthcare',{family:'earthcare',product:ALL_PRODUCTS,year:'2025'});`);
  const task=h.context.loadYear(true);
  h.context.setView('downloads-view');
  assert.equal(h.requests[0].signal.aborted,false);
  h.context.setView('calendar-view');
  assert.equal(h.context.loadViewContent('calendar-view'),task);
  release();
  await task;
  await new Promise(setImmediate);
  const grid=h.element('#year-grid'), cell=grid.children[0];
  assert.ok(cell);
  assert.equal(h.requests.length,3);
  h.run("state.calendarOverview.cache.get('earthcare|2025').loadedAt -= 120000");
  h.context.document.hidden=true;
  h.context.resumeCalendar();
  h.context.document.hidden=false;
  await h.context.resumeCalendar();
  await h.context.loadViewContent('calendar-view');
  assert.equal(h.requests.length,3);
  assert.equal(grid.children[0],cell);
  await h.context.loadYear(true,true);
  await new Promise(setImmediate);
  assert.equal(h.requests.length,6);
  assert.equal(h.requests.filter(r=>r.url.startsWith('/api/year/capacity?')).length,2);
});

test('calendar stream multiplexes satellites, resumes one cursor and ignores stale years', async () => {
  const h = harness(); family(h);
  h.element('#year-grid').dataset.stream='/api/calendar/stream';
  h.element('#year-product-metrics').isConnected = true;
  h.context.loadYear();
  const stream=h.streams[0];
  assert.equal(h.streams.length,1);
  const products=new URLSearchParams(stream.url.split('?')[1]).getAll('product');
  assert.equal(products.length,3);
  const day='2025-01-01';
  stream.emit('calendar',{reset:true,panels:products.map(product=>({
    product,
    days:{[day]:{day,status:'complete'}},
    capacity:{archived_bytes:5000,in_flight_bytes:1000,in_flight_scope:'product_year_tasks',in_flight_files:1},
  }))},'a');
  await new Promise(setImmediate);
  assert.equal(h.requests.filter(r=>r.url.startsWith('/api/year/capacity?')).length,0);
  assert.equal(h.element('#year-product-metrics').children[1].textContent,'已归档 5 kB · 在途 约 1 kB');
  const grid=h.element('#year-grid'), cell=grid.querySelector('[data-day="2025-01-01"]');
  assert.equal(cell.className,'c complete');
  h.context.stopIndexStream();
  h.context.loadYear();
  assert.match(h.streams[1].url,/cursor=a/);
  h.streams[1].emit('calendar',{panels:[{product:products[0],removed:[day]}]},'b');
  assert.equal(cell.className,'c unknown');
  assert.equal(h.run('[...state.satelliteYears.values()][0].days.size'),1);
  h.element('#year').value='2026';
  h.context.loadYear();
  assert.doesNotMatch(h.streams[2].url,/cursor=/);
  h.streams[1].emit('calendar',{panels:[{product:products[0],days:{[day]:{day,status:'complete'}}}]},'late');
  assert.equal(h.run('state.dayState.size'),0);
});

test('all-product overview keeps cells on resume, patches capacity in place, keeps stream on sub-filter, and caches years', () => {
  const h=harness(); family(h);
  const grid=h.element('#year-grid');
  grid.dataset.stream='/api/calendar/stream';
  h.run(`state.sources=['goes16','goes18','goes19'].map(id=>({id}));
    sourceEl.value='goes';state.selected=null;
    rebuildFilters('source',false,{product:ALL_PRODUCTS});`);
  h.context.loadYear();
  const product='goes18:ABI-L1b-RadF';
  const stream0=h.streams[0];
  stream0.emit('calendar',{reset:true,panels:[{product,spans:[[0,2,1]],capacity:{archived_bytes:2000,in_flight_bytes:0}}]},'one');
  const cell=grid.children[0], count=grid.replacements;
  assert.equal(h.element('#year-product-metrics').children[1].textContent,'已归档 2 kB · 在途 0 B');
  // Capacity-only delta does not rebuild grid cells.
  stream0.emit('calendar',{panels:[{product,capacity:{archived_bytes:4000,in_flight_bytes:500}}]},'one-cap');
  assert.equal(grid.children[0],cell);
  assert.equal(grid.replacements,count);
  assert.equal(h.element('#year-product-metrics').children[1].textContent,'已归档 4 kB · 在途 约 500 B');
  // Local sub-filter keeps the exact same open stream and cursor (0 reconnects).
  h.run(`satelliteEl.value='GOES-19';`);
  h.context.loadYear();
  assert.equal(h.streams.length,1);
  assert.equal(stream0.closed,false);
  assert.equal(h.element('#year-calendar').hidden,true);
  h.run(`satelliteEl.value='';`);
  h.context.loadYear();
  assert.equal(h.streams.length,1);
  assert.equal(grid.children[0].className,'c complete');
  // Leave and return resumes with cursor.
  h.context.stopIndexStream();
  h.context.loadYear();
  assert.equal(h.streams.length,2);
  assert.match(h.streams[1].url,/cursor=one-cap/);
  const resumedCell=grid.children[0], resumedCount=grid.replacements;
  h.streams[1].emit('calendar',{},'one-cap');
  h.streams[1].emit('calendar',{panels:[{product,spans:[[0,1,5],[1,2,1]]}]},'two');
  assert.equal(grid.children[0],resumedCell);
  assert.equal(resumedCell.className,'c missing');
  assert.equal(grid.replacements,resumedCount);
  assert.equal(h.requests.length,0);
  // Year switch caches cursor and resumes on return.
  h.element('#year').value='2026';
  h.context.loadYear();
  assert.equal(h.streams.length,3);
  assert.doesNotMatch(h.streams[2].url,/cursor=/);
  h.streams[2].emit('calendar',{reset:true,panels:[]},'y26');
  h.element('#year').value='2025';
  h.context.loadYear();
  assert.equal(h.streams.length,4);
  assert.match(h.streams[3].url,/cursor=two/);
  assert.equal(grid.children[0].className,'c missing');
  h.streams[3].emit('calendar',{removed:[product]},'three');
  assert.equal(h.element('#year-calendar').hidden,true);
});

test('EarthCARE all-products detail stream renders without /api/year or capacity HTTP requests and overrides one product baseline', async () => {
  const h=harness();
  const grid=h.element('#year-grid');
  grid.dataset.stream='/api/calendar/stream';
  const metrics=h.element('#year-product-metrics');
  metrics.isConnected=true;
  const p1='earthcare:EarthCAREL2Products_MAAP:ACM_CAP_2B';
  const p2='earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B';
  const p2Old='earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const pGP='earthcare:GPortal:AC__TC__2B';
  h.run(`offlineDistributors.clear(); state.sources=[{id:'earthcare'}]; sourceEl.value='earthcare'; yearEl.value='2025';
    applyCatalog([
      {product_key:'${p1}',source_id:'earthcare',satellite:'EarthCARE',instrument:'Synergy',level:'L2B',data_type:'ACM_CAP_2B',version:'2.0',local_covered:true,archived_revisions:{2025:['BA','BB']}},
      {product_key:'${p2}',source_id:'earthcare',satellite:'EarthCARE',instrument:'Synergy',level:'L2B',data_type:'AC__TC__2B',version:'4.0',local_covered:true,archived_revisions:{2025:['BC','BD']}},
      {product_key:'${p2Old}',source_id:'earthcare',satellite:'EarthCARE',instrument:'Synergy',level:'L2B',data_type:'AC__TC__2B',version:'2.0',local_covered:true,archived_revisions:{2025:['BA']}},
      {product_key:'${pGP}',source_id:'earthcare',satellite:'EarthCARE',instrument:'Synergy',level:'L2B',data_type:'AC__TC__2B',version:'1.0',metadata:{local_covered:false}},
    ],'earthcare',{family:'earthcare',distributor:'all',product:ALL_PRODUCTS,year:'2025'});`);
  await new Promise(setImmediate);
  assert.equal(h.requests.length,0);
  assert.equal(h.streams.length,1);
  assert.match(h.streams[0].url,/detail=1/);
  const streamParams=new URL('https://example.test'+h.streams[0].url).searchParams;
  assert.deepEqual(streamParams.getAll('only').sort(),[p1,p2].sort());
  assert.equal(streamParams.getAll('only').includes(p2Old),false);
  // First paint accepts a fast overview placeholder (spans + pending + capacity, no days) with zero HTTP calls.
  // Non-revision EarthCARE product with local_covered:false renders spans as outside.
  h.streams[0].emit('calendar',{reset:true,panels:[
    {product:p1,revisions:['BB','BA'],spans:[[0,1,1]],pending:1,capacity:{revision_bytes:{BB:3000,BA:2000},in_flight_bytes:0}},
    {product:p2,revisions:['BD','BC'],days:{'2025-01-01':{day:'2025-01-01',status:'complete'}},capacity:{revision_bytes:{BD:5000,BC:1000},in_flight_bytes:0}},
    {product:pGP,spans:[[0,1,1]]},
  ]},'ec-0');
  await new Promise(setImmediate);
  assert.equal(h.requests.length,0);
  assert.equal(grid.classList.contains('calendar-overview-grid'),true);
  assert.equal(grid.querySelector('[data-day="2025-01-01"]').className,'c complete');
  assert.equal(metrics.children[1].textContent,'已归档 5 kB · 全年在途 0 B');
  const p2Panel=h.element('#satellite-year-calendars').children[0];
  const p2Day1=p2Panel.children[1].children[0].children[1].querySelector('[data-day="2025-01-01"]');
  const gpPanel=h.element('#satellite-year-calendars').children[1];
  assert.equal(gpPanel.children[1].children[0].children[1].querySelector('[data-day="2025-01-01"]').className,'c outside');
  // Upgrade p1 placeholder to full detailed panel in place without recreating p2.
  h.streams[0].emit('calendar',{panels:[
    {product:p1,revisions:['BB','BA'],days:{'2025-01-01':{day:'2025-01-01',status:'complete'},'2025-01-02':{day:'2025-01-02',status:'missing'}},capacity:{revision_bytes:{BB:3000,BA:2000},in_flight_bytes:0}},
  ]},'ec-1');
  await new Promise(setImmediate);
  assert.equal(h.requests.length,0);
  assert.equal(grid.classList.contains('calendar-overview-grid'),false);
  const day1=grid.querySelector('[data-day="2025-01-01"]'), day2=grid.querySelector('[data-day="2025-01-02"]');
  assert.match(h.element('#year-product-heading').textContent,/ACM_CAP_2B/);
  assert.equal(day1.className,'c complete');
  assert.equal(day2.className,'c missing');
  assert.equal(metrics.children[1].textContent,'已归档 5 kB · 全年在途 0 B');
  assert.equal(p2Panel.children[1].children[0].children[1].querySelector('[data-day="2025-01-01"]'),p2Day1);
  // Leave and return resumes with cursor without HTTP fetches.
  h.context.stopIndexStream();
  h.context.loadYear();
  assert.match(h.streams[1].url,/cursor=ec-1/);
  // Single-day delta updates only one cell.
  h.streams[1].emit('calendar',{panels:[{product:p1,days:{'2025-01-02':{day:'2025-01-02',status:'partial'}}}]},'ec-2');
  assert.equal(grid.querySelector('[data-day="2025-01-01"]'),day1);
  assert.equal(grid.querySelector('[data-day="2025-01-02"]'),day2);
  assert.equal(day2.className,'c partial');
  // Baseline override on p1 reconnects with rev= and marks grid busy without overwriting with unfiltered spans.
  const select=h.element('#year-product-baseline').children[0].children[1];
  select.value='BA';
  select.listeners.change();
  assert.equal(grid.getAttribute('aria-busy'),'true');
  assert.equal(metrics.children[1].textContent,'已归档 2 kB · 全年在途 0 B');
  assert.equal(h.streams.length,3);
  assert.match(h.streams[2].url,new RegExp('rev='+encodeURIComponent(p1+'=BA')));
  assert.doesNotMatch(h.streams[2].url,/cursor=/);
  assert.equal(grid.style.visibility,'hidden');
  assert.equal(metrics.children[0].textContent,'正在加载基线 BA…');
  // Intermediate pending placeholder (no spans) keeps aria-busy and drops previous baseline daysMap.
  h.streams[2].emit('calendar',{reset:true,panels:[
    {product:p1,revisions:['BB','BA'],pending:1,capacity:{revision_bytes:{BB:3000,BA:2000},in_flight_bytes:0}},
    {product:p2,revisions:['BD','BC'],days:{'2025-01-01':{day:'2025-01-01',status:'complete'}},capacity:{revision_bytes:{BD:5000,BC:1000},in_flight_bytes:0}},
    {product:pGP,spans:[[0,1,1]]},
  ]},'ec-3a');
  assert.equal(grid.getAttribute('aria-busy'),'true');
  assert.equal(grid.classList.contains('calendar-overview-grid'),false);
  assert.equal(grid.style.visibility,'hidden');
  // Ready BA payload replaces daysMap cleanly (day3 absent -> unknown) and clears aria-busy.
  h.streams[2].emit('calendar',{panels:[
    {product:p1,revisions:['BB','BA'],days:{'2025-01-01':{day:'2025-01-01',status:'no_revision'}},capacity:{revision_bytes:{BB:3000,BA:2000},in_flight_bytes:0}},
  ]},'ec-3');
  assert.equal(grid.style.visibility,'');
  assert.equal(day1.className,'c no_revision');
  assert.equal(day2.className,'c unknown');
  assert.equal(grid.getAttribute('aria-busy'),'false');
  assert.equal(p2Panel.children[1].children[0].children[1].querySelector('[data-day="2025-01-01"]'),p2Day1);
  // Switching back to 全部归档 restores from overview.cache immediately and resumes cursor=ec-2.
  select.value='BB,BA';
  select.listeners.change();
  assert.equal(day1.className,'c complete');
  assert.equal(day2.className,'c partial');
  assert.equal(grid.getAttribute('aria-busy'),'false');
  assert.equal(h.streams.length,4);
  assert.match(h.streams[3].url,/cursor=ec-2/);
  assert.doesNotMatch(h.streams[3].url,/rev=/);
  // Single-product baseline switch via SSE must not force refresh=1.
  h.run(`productEl.value='${p1}'; state.selected=state.collections.find(item=>item.id==='${p1}');`);
  h.context.updateCalendarRevision(h.run('state.selected'),'BA');
  assert.doesNotMatch(h.streams[4].url,/refresh=1/);
  assert.match(h.streams[4].url,/processing_baseline=BA/);
  assert.equal(h.requests.length,0);
});

test('band calendar resumes, caches year cursors, removes stale hourly data, and keeps SSE enabled after transient error', () => {
  const h=harness();
  const grid=h.element('#year-grid');
  grid.dataset.stream='/api/calendar/stream';
  h.context.loadYear();
  const product=h.run('state.selected.id'), day='2025-01-01';
  assert.match(h.streams[0].url,/bands=1/);
  const row=[0,'complete',288,288,24,24,0,0,0,0,0,'',[[2,288,288,24,24,0,0,0,0,0,0]],2,'grid'];
  h.streams[0].emit('calendar',{reset:true,panels:[{product,coverage:true,bands:[2],days:{[day]:row}}]},'one');
  assert.equal(h.run('state.coverage.yearDays.size'),1);
  h.context.stopIndexStream();
  h.context.loadYear();
  assert.match(h.streams[1].url,/cursor=one/);
  h.streams[1].emit('calendar',{panels:[{product,coverage:true,removed:[day]}]},'two');
  assert.equal(h.run('state.coverage.yearDays.size'),0);
  // Year switch caches cursor and restores it on return.
  h.element('#year').value='2026';
  h.context.loadYear();
  assert.doesNotMatch(h.streams[2].url,/cursor=/);
  h.streams[2].emit('calendar',{reset:true,panels:[{product,coverage:true,bands:[2],days:{}}]},'y26');
  h.element('#year').value='2025';
  h.context.loadYear();
  assert.match(h.streams[3].url,/cursor=two/);
  // Transient error with readyState=2 after stream verified must not permanently delete dataset.stream.
  h.streams[3].readyState=2;
  h.streams[3].listeners.error();
  assert.equal(grid.dataset.stream,'/api/calendar/stream');
  assert.equal(h.requests.length,0);
});
