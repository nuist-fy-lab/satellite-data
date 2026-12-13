import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';

const app = await readFile(new URL('./static/app.js', import.meta.url), 'utf8');
const html = await readFile(new URL('./static/index.html', import.meta.url), 'utf8');
const loginHTML = await readFile(new URL('./static/login.html', import.meta.url), 'utf8');
const withoutBoot = app.replace(/\nboot\(\);\s*$/, '\n');

function harness(product, schema) {
  const elements = new Map();
  const storage = new Map();
  const requests = [];
  const element = id => {
    if (!elements.has(id)) {
      let value = '';
      elements.set(id, {
        options: [], disabled: false, textContent: '',
        get value() { return value || this.options.find(option => option.selected)?.value || this.options[0]?.value || ''; },
        set value(next) { value = next; },
        get selectedOptions() { return this.options.filter(option => option.selected); },
        replaceChildren(...items) { this.options = items; this.innerHTML = ''; value = ''; },
        add(option) { this.options.push(option); },
        addEventListener(name, callback) { this[name + 'Listener'] = callback; },
        setAttribute(name, value) { this[name] = value; },
        focus() {},
        showModal() { this.open = true; },
        close(value) { this.open = false; this.returnValue = value; this.closeListener?.(); },
        classList: {add() {}, remove() {}, toggle() {}},
      });
    }
    return elements.get(id);
  };
  const context = vm.createContext({
    document: {querySelector: element, querySelectorAll: () => []},
    localStorage: {getItem: key => storage.get(key) || null, setItem: (key, value) => storage.set(key, value)},
    Option: function(text, value) { this.text = text; this.value = value; this.selected = false; },
    fetch: async (url, options = {}) => {
      requests.push({url, ...options});
      const payload = url.includes('/schema?') ? schema : url === '/api/v1/downloads' ?
        {task_id: 42, created: true} : {jobID: 'test-request-1', status: 'accepted'};
      return {ok: true, status: 200, json: async () => payload};
    },
    setTimeout, clearTimeout, console,
  });
  vm.runInContext(withoutBoot, context);
  vm.runInContext(`state.sources = [
    {id:'era5',access:{id:'era5',name:'ERA5 / ERA5-Land',credential_kinds:['cds']}},
    {id:'modis',access:{id:'modis',name:'MODIS',credential_kinds:['laads','earthdata']}},
  ];`, context);
  context.testProduct = product;
  vm.runInContext('state.selected = testProduct; state.era5.selected = testProduct; state.era5.seq = 1;', context);
  return {context, element, storage, requests};
}

function schema(monthly, pressure = false) {
  const inputs = {
    variable: {schema: {items: {enum: ['2m_temperature', 'total_precipitation']}}},
    year: {}, month: {}, area: {},
    product_type: {schema: {items: {enum: [monthly ? 'monthly_averaged_reanalysis' : 'reanalysis']}}},
    data_format: {schema: {enum: ['grib', 'netcdf'], default: 'grib'}},
    download_format: {schema: {enum: ['zip', 'unarchived'], default: 'unarchived'}},
    time: {schema: {items: {enum: ['00:00', '01:00', '02:00']}}},
  };
  if (!monthly) inputs.day = {};
  if (pressure) inputs.pressure_level = {schema: {items: {enum: ['850', '500']}}};
  return {id: 'reanalysis-era5-single-levels', inputs};
}

function product(monthly = false) {
  return {id: 'era5:reanalysis-era5-single-levels', cadence: monthly ? 'monthly' : '1h', resolution: '0.25 degrees',
    metadata: {temporal_start: '1940-01-01T00:00:00Z', temporal_end: '2026-09-21T00:00:00Z'}};
}

function selectInputs(h) {
  h.element('#era5-variables').options[0].selected = true;
  for (const [key, value] of [['north', '20'], ['west', '100'], ['south', '10'], ['east', '110']]) h.element('#era5-' + key).value = value;
}

test('hourly ERA5 web orders request the daily archive while retaining the selected UTC hours', async () => {
  const h = harness(product(), schema(false));
  vm.runInContext('state.era5.dailyProfile = {variables: [{id:"2m_temperature", code:"T2M", label:"2 米气温", pressure:false}],levels:[500,850]};', h.context);
  await h.context.prepareERA5(h.context.testProduct, 1);
  assert.match(h.element('#era5-variable-options').innerHTML, /T2M 2 米气温/);
  h.element('#era5-variables').options[0].selected = true;
  for (const option of h.element('#era5-time').options) option.selected = option.value === '01:00';
  h.element('#era5-date').value = '2024-02-29';
  h.element('#era5-end').value = '2024-02-29';
  const submitting = h.context.submitERA5({preventDefault() {}});
  h.element('#era5-confirm').close('submit');
  await submitting;
  const request = JSON.parse(h.requests.find(entry => entry.method === 'POST').body);
  assert.equal(request.start, '2024-02-29');
  assert.equal(request.end, '2024-03-01');
  assert.deepEqual(request.inputs, {archive_daily:true, variable:['2m_temperature'], time:['01:00'],
    product_type:['reanalysis'], data_format:'grib', download_format:'unarchived', area:[90,-180,-90,179.75]});
});

test('portal login precedes data loading and credentials have no second login form', () => {
  assert.equal(html.includes('access-login-form'), false);
  assert.equal(html.includes('access-password'), false);
  assert.match(html, /id="portal-logout"/);
  assert.match(html, /id="cli-panel"/);
  assert.equal(html.includes('id="cli-view"'),false);
  assert.match(html,/https:\/\/github\.com\/nuist-fy-lab\/satellite-data"/);
  assert.match(html,/data-view="calendar-view"[^\n]+数据日历/);
  assert.match(html,/data-view="access-view"[^\n]+数据访问/);
  assert.match(loginHTML, /name="username"/);
  assert.match(loginHTML, /name="password"[^>]+type="password"|type="password"[^>]+name="password"/);
  const boot = app.slice(app.lastIndexOf('async function boot()'));
  assert.ok(boot.indexOf('/api/v1/auth/session') < boot.indexOf('loadSources()'));
});

test('hourly subset submits exactly one day, explicit times and pressure levels', async () => {
  const h = harness(product(), schema(false, true));
  await h.context.prepareERA5(h.context.testProduct, 1);
  assert.equal(h.element('#era5-date').type, 'date');
  assert.equal(h.element('#era5-date').min, '1940-01-01');
  assert.equal(h.element('#era5-pressure').required, true);
  h.element('#era5-date').value = '2025-12-31';
  h.element('#era5-pressure').options.find(option => option.value === '850').selected = true;
  selectInputs(h);
  const submit = h.context.submitERA5({preventDefault() {}, submitter: {value: 'raw'}});
  assert.equal(h.element('#era5-confirm').open, true);
  assert.match(h.element('#era5-confirm-summary').innerHTML, /未压缩参考容量约 20.2 kB/);
  assert.equal(h.requests.filter(item => item.method === 'POST').length, 0);
  h.element('#era5-confirm').close('submit');
  await submit;
  const request = h.requests.find(item => item.method === 'POST');
  assert.deepEqual(JSON.parse(request.body).inputs, {
    variable: ['2m_temperature'], year: ['2025'], month: ['12'], day: ['31'],
    time: ['00:00', '01:00', '02:00'], pressure_level: ['850'], product_type: ['reanalysis'],
    data_format: 'grib', download_format: 'unarchived', area: [20, 100, 10, 110],
  });
  assert.equal(h.storage.get('satellite-data-era5-job'), 'test-request-1');
  assert.equal(h.element('#era5-submit').disabled, false);
});

test('monthly subset has no day field and defaults to midnight, not a time cross-product', async () => {
  const h = harness(product(true), schema(true));
  await h.context.prepareERA5(h.context.testProduct, 1);
  assert.equal(h.element('#era5-date').type, 'month');
  assert.equal(h.element('#era5-date').value, '2026-09');
  assert.equal(h.element('#era5-pressure').required, false);
  selectInputs(h);
  const cancelled = h.context.submitERA5({preventDefault() {}});
  h.element('#era5-confirm').close('cancel');
  await cancelled;
  assert.equal(h.requests.filter(item => item.method === 'POST').length, 0);
  const submission = h.context.submitERA5({preventDefault() {}});
  const duplicate = h.context.submitERA5({preventDefault() {}});
  h.element('#era5-confirm').close('submit');
  await Promise.all([submission, duplicate]);
  const submissions = h.requests.filter(item => item.method === 'POST');
  assert.equal(submissions.length, 1);
  const inputs = JSON.parse(submissions[0].body).inputs;
  assert.equal(Object.hasOwn(inputs, 'day'), false);
  assert.deepEqual(inputs.time, ['00:00']);
  assert.deepEqual(inputs.product_type, ['monthly_averaged_reanalysis']);
});

test('invalid bounding box never submits', async () => {
  const h = harness(product(), schema(false));
  await h.context.prepareERA5(h.context.testProduct, 1);
  selectInputs(h);
  h.element('#era5-north').value = '0';
  await h.context.submitERA5({preventDefault() {}});
  assert.equal(h.requests.filter(item => item.method === 'POST').length, 0);
});

test('stale process schema cannot replace the selected dataset form', async () => {
  const h = harness(product(), schema(false));
  await h.context.prepareERA5(h.context.testProduct, 0);
  assert.equal(h.element('#era5-variables').options.length, 0);
});

test('CAMS EAC4 switches variable lists by layer and submits an inclusive date range as an order', async () => {
  const selected = {id: 'cams:cams-global-reanalysis-eac4', cadence: '3h', resolution: '0.75 degrees',
    metadata: {temporal_start: '2003-01-01', temporal_end: '2025-12-31'}};
  const process = {
    inputs: {
      variable: {}, area: {}, date: {},
      pressure_level: {schema: {items: {enum: ['1', '1000', '850']}}},
      model_level: {schema: {items: {enum: ['1', '60']}}},
      data_format: {schema: {enum: ['grib', 'netcdf_zip'], default: 'grib'}},
      time: {schema: {items: {enum: ['00:00', '03:00', '06:00', '09:00', '12:00', '15:00', '18:00', '21:00']}}},
    },
    variables_by_level: {single: ['particulate_matter_10um'], pressure_level: ['dust_aerosol_0.03-0.55um_mixing_ratio'], model_level: ['ozone']},
  };
  const h = harness(selected, process);
  await h.context.prepareERA5(selected, 1);
  assert.match(h.requests[0].url, /^\/api\/v1\/reanalysis\/schema\?/);
  assert.equal(h.element('#era5-variables').options[0].value, 'particulate_matter_10um');
  assert.equal(h.element('#era5-pressure').disabled, true);
  h.element('#era5-vertical').value = 'pressure_level';
  h.context.setReanalysisLevel();
  for (const option of h.element('#era5-pressure').options) option.selected = true;
  h.element('#era5-date').value = '2020-02-01';
  h.element('#era5-end').value = '2020-02-29';
  selectInputs(h);
  const submit = h.context.submitERA5({preventDefault() {}});
  assert.equal(h.element('#era5-confirm').open, true);
  h.element('#era5-confirm').close('submit');
  await submit;
  const request = h.requests.find(item => item.method === 'POST');
  assert.equal(request.url, '/api/v1/downloads');
  assert.deepEqual(JSON.parse(request.body), {
    collection: selected.id, start: '2020-02-01', end: '2020-03-01',
    inputs: {
      variable: ['dust_aerosol_0.03-0.55um_mixing_ratio'],
      pressure_level: ['1', '850', '1000'], time: ['00:00', '03:00', '06:00', '09:00', '12:00', '15:00', '18:00', '21:00'],
      data_format: 'netcdf_zip', area: [20, 100, 10, 110],
    },
  });
  assert.equal(h.element('#era5-status').textContent, '已提交归档订单 #42');
});

test('web CLI Key creation is session-only and never persists the returned Key', async () => {
  const h = harness(product(), schema(false));
  const requests = [];
  const secret = 'satellite_v1_fixture-key';
  h.context.fetch = async (url, options = {}) => {
    requests.push({url, ...options});
    const payload = options.method === 'POST' ? {api_key: secret} : [{id:'fixture', name:'Laptop', prefix:'satellite_v1_fixture', created_at:'2026-09-27'}];
    return {ok:true, status:200, json:async () => payload};
  };
  h.element('#cli-key-name').value = 'Laptop';
  await Promise.all([h.context.createCLIKey({preventDefault() {}}), h.context.createCLIKey({preventDefault() {}})]);
  const created = requests.filter(item => item.method === 'POST');
  assert.equal(created.length, 1);
  assert.equal(created[0].url, '/api/v1/me/api-keys');
  assert.equal(created[0].headers['X-Satellite-Action'], '1');
  assert.equal(created[0].headers.Authorization, undefined);
  assert.equal(h.element('#cli-key-value').value, secret);
  assert.equal(h.storage.size, 0);
  assert.equal(h.element('#cli-key-list').innerHTML.includes(secret), false);
  h.context.clearCLIKey();
  assert.equal(h.element('#cli-key-value').value, '');
});

test('late CLI Key creation response cannot restore a dismissed Key', async () => {
  const h = harness(product(), schema(false));
  let resolve;
  h.context.fetch = () => new Promise(done => { resolve = done; });
  h.element('#cli-key-name').value = 'Laptop';
  const pending = h.context.createCLIKey({preventDefault() {}});
  h.context.clearCLIKey();
  resolve({ok:true, status:201, json:async () => ({api_key:'satellite_v1_fixture-key'})});
  await pending;
  assert.equal(h.element('#cli-key-value').value, '');
  assert.equal(h.storage.size, 0);
});

test('CDS credential saves separately and clears the token input', async () => {
  const h = harness(product(), schema(false));
  h.element('#credential-kind').value = 'cds';
  h.context.credentialFields();
  assert.match(h.element('#credential-secret-fields').innerHTML, /credential-token/);
  assert.match(h.element('#credential-secret-fields').innerHTML, /type="password"/);
  h.element('#credential-token').value = 'fixture-cds-token';
  h.element('#credential-alias').value = 'ERA5';
  h.element('#credential-enabled').checked = true;
  await h.context.saveCredential({preventDefault() {}});
  const request = h.requests.find(item => item.method === 'POST');
  assert.equal(request.url, '/api/v1/access/credentials');
  assert.deepEqual(JSON.parse(request.body).secret, {token: 'fixture-cds-token'});
  assert.equal(JSON.parse(request.body).kind, 'cds');
  assert.equal(h.storage.size, 0);
  assert.equal(h.element('#credential-secret-fields').innerHTML, '');
});

test('GEE credential uploads the key to the vault endpoint and clears the file control', async () => {
  const h = harness(product(), schema(false));
  h.element('#credential-kind').value = 'gee';
  h.context.credentialFields();
  assert.match(h.element('#credential-secret-fields').innerHTML, /type="file"[^>]+required/);
  const fixture = '{"type":"service_account","project_id":"fixture-project"}';
  h.element('#credential-service-account-json').files = [{size: fixture.length, text: async () => fixture}];
  h.element('#credential-project-id').value = ' runner-project ';
  h.element('#credential-alias').value = 'GEE';
  h.element('#credential-enabled').checked = true;
  await h.context.saveCredential({preventDefault() {}});
  const request = h.requests.find(item => item.method === 'POST');
  assert.equal(request.url, '/api/v1/access/credentials');
  const body = JSON.parse(request.body);
  assert.equal(body.kind, 'gee');
  assert.equal(body.project_id, 'runner-project');
  assert.deepEqual(body.secret, {service_account_json: fixture});
  assert.equal(h.storage.size, 0);
  assert.equal(h.element('#credential-secret-fields').innerHTML, '');

  h.element('#credential-id').value = '7';
  h.element('#credential-service-account-json').files = [];
  h.context.credentialFields();
  assert.doesNotMatch(h.element('#credential-secret-fields').innerHTML, /type="file"[^>]+required/);
  await h.context.saveCredential({preventDefault() {}});
  const edited = JSON.parse(h.requests.filter(item => item.method === 'POST').at(-1).body);
  assert.equal(edited.id, 7);
  assert.deepEqual(edited.secret, {});
});

test('ERA5 account selector offers only CDS credentials', () => {
  const h = harness(product(), schema(false));
  h.element('#account-source').value = 'era5';
  vm.runInContext(`state.access.credentials = [{id: 4, alias: 'CDS', kind: 'cds'}, {id: 5, alias: 'NASA', kind: 'laads'}];`, h.context);
  h.context.rebuildAccessSelects();
  assert.deepEqual(h.element('#account-credential').options.map(option => option.value), ['', '4']);
});

test('unified profile binds existing CDS token without sending it to the browser', async () => {
  const h = harness(product(), schema(false));
  vm.runInContext(`state.access.credentials = [{id: 7, alias: 'CDS', kind: 'cds'}];`, h.context);
  h.element('#account-source').value = 'era5';
  h.context.rebuildAccessSelects();
  h.element('#account-credential').value = '7';
  h.element('#account-alias').value = 'ERA5';
  h.element('#account-proxy-mode').value = 'direct';
  h.element('#account-enabled').checked = true;
  await h.context.saveAccount({preventDefault() {}});
  const request = h.requests.find(item => item.method === 'POST');
  assert.equal(request.url, '/api/v1/access/profiles');
  assert.equal(JSON.parse(request.body).credential_id, 7);
  assert.equal(Object.hasOwn(JSON.parse(request.body), 'secret'), false);
});

test('MODIS selector uses compatible credential kinds from the source route', () => {
  const h = harness(product(), schema(false));
  h.element('#account-source').value = 'modis';
  vm.runInContext(`state.access.credentials = [
    {id:1,alias:'native',kind:'laads'}, {id:2,alias:'cloud',kind:'earthdata'}, {id:3,alias:'CDS',kind:'cds'},
  ];`, h.context);
  h.context.rebuildAccessSelects();
  assert.deepEqual(h.element('#account-credential').options.map(option => option.value), ['', '1', '2']);
});

test('each satellite gets a timeline; only confirmed mission ends show END', () => {
  const h = harness(product(), schema(false));
  const rows = vm.runInContext(`satelliteTimelineData([
    {satellite:'CloudSat',metadata:{}},
    {satellite:'GOES-17',metadata:{time_end:'2023-01-04T00:00:00Z'}},
    {satellite:'Terra / Aqua',metadata:{time_start:'2000-01-01T00:00:00Z'}},
    {satellite:'ECMWF',metadata:{temporal_start:'1940-01-01T00:00:00Z'}}
  ])`, h.context);
  assert.equal(rows.length, 4);
  assert.deepEqual([...rows].map(row => row.name), ['Terra', 'Aqua', 'CloudSat', 'GOES-17']);
  assert.equal(rows.find(row => row.name === 'CloudSat').end, '2023-12-20');
  assert.equal(rows.find(row => row.name === 'GOES-17').end, null);
});

test('ERA5 calendar separates single-level, pressure and live coverage for each selection', () => {
  const code = app.slice(app.indexOf('function era5ArchiveStatus('), app.indexOf('function renderERA5ArchiveYear('));
  const {era5ArchiveCounts, era5DayStatus} = vm.runInNewContext(code + ';({era5ArchiveCounts,era5DayStatus})');
  const day = '2024-02-29';
  const q = {id: 'q', pressure: true, levels: [500, 850], expected: 48};
  const view = {variables: [q], days: new Map(), building: true};
  const status = () => era5DayStatus(era5ArchiveCounts(view, day), view.building);
  assert.equal(status(), 'unknown');
  view.building = false;
  assert.equal(status(), 'missing');
  const coverage = {hours: 23, levels: {500: 22, 850: 2}};
  view.days.set(day, {q: coverage});
  assert.equal(status(), 'partial');
  coverage.hours = 24;
  assert.equal(status(), 'partial');
  view.variables.push({id: 't', pressure: false, levels: [0], expected: 24});
  assert.equal(status(), 'partial');
  view.days.get(day).t = {hours: 24, levels: {0: 24}};
  assert.equal(status(), 'single_complete');
  const single = view.variables[1];
  view.variables = [single];
  assert.equal(status(), 'complete');
  view.variables = [q, single, {...single, id: 'sp'}];
  assert.equal(status(), 'partial');
  view.days.get(day).sp = {hours: 24, levels: {0: 24}};
  assert.equal(status(), 'single_complete');
  view.days.get(day).q = {hours: 24, levels: {500: 24, 850: 24}};
  assert.equal(status(), 'complete');
  delete view.days.get(day).q;
  assert.equal(status(), 'single_complete');
  view.days.get(day).q = coverage;
  const batch = {variable: 'q', status: 'processing', levels: ['850']};
  view.activity = {[day]: [batch, {...batch, variable: 'z', status: 'downloading'}]};
  assert.equal(status(), 'processing');
  view.activity[day].push({...batch, status: 'downloading'});
  assert.equal(status(), 'downloading');
  view.level = 500;
  view.variables = [{id: 'q', pressure: true, levels: [500], expected: 24}];
  assert.equal(status(), 'partial');
  view.level = 850;
  view.variables[0].levels = [850];
  assert.equal(status(), 'downloading');
  coverage.levels[850] = 24;
  assert.equal(status(), 'complete');
  assert.match(html, /id="era5-single-legend".*单层完整/);
  assert.doesNotMatch(html.slice(html.indexOf('id="era5-archive-status"'), html.indexOf('id="era5-archive-frame"')), /整点完整/);
});
