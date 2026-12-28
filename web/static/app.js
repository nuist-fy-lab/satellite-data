const $ = selector => document.querySelector(selector);
const sourceEl = $('#source');
const satelliteEl = $('#satellite');
const instrumentEl = $('#instrument');
const levelEl = $('#level');
const areaEl = $('#area');
const resolutionEl = $('#resolution');
const versionEl = $('#version');
const distributorEl = $('#distributor');
const productEl = $('#product');
const yearEl = $('#year');
const monthEl = $('#month');
const timezoneEl = $('#timezone');
const gridEl = $('#year-grid');
const yearFrameEl = $('#year-calendar');
const yearMonthsEl = $('#calendar-months');
const yearMetricsEl = $('#year-product-metrics');
const yearBaselineEl = $('#year-product-baseline');
const tipEl = $('#tip');
const detailEl = $('#day-detail');
const state = {
  sources: [],
  collections: [],
  catalogFamily: '',
  catalogRequest: null,
  selected: null,
  mainYear: null,
  calendarYearKey: '',
  calendarRevisions: new Map(),
  yearSnapshots: new Map(),
  calendarOverview: {key: '', filter: '', rows: [], cache: new Map(), request: null, observer: null, products: new Map(), panels: new Map(), shown: new Set()},
  dayState: new Map(),
  coverage: {
    supported: false, bands: [], yearDays: new Map(), month: null, dayData: null,
    view: 'year', time: 'all', band: 0, day: '', hour: -1,
    requestSeq: 0, fileSeq: 0, poll: 0,
  },
  indexStream: null,
  indexStreamKey: '',
  satelliteYears: new Map(),
  calendarHydrated: false,
  archiveIndex: null,
  indexConnection: 'connecting',
  dayPoll: 0,
  detailSeq: 0,
  era5: {catalog: [], selected: null, schema: null, seq: 0, catalogSeq: 0, submitting: false, checking: false, inventory: null, inventorySeq: 0, tab: 'inventory', archiveGroup: 'all', monitorRequest: null, monitorTimer: null, orderPage: 1},
  encyclopedia: {catalog: [], loading: 0, module: null},
  monitor: {
    window: localStorage.getItem('satellite-data-monitor-window') || '1h',
    selected: localStorage.getItem('satellite-data-monitor-source') || 'earthcare',
    payload: null,
    poll: 0,
    stream: null,
    cursor: '',
    connection: 'connecting',
  },
  downloads: {
    displayZone: storedDisplayZone('satellite-data-download-zone', 'UTC'),
    poll: 0, pollSeq: 0, catalog: [], catalogReady: false, loading: 0,
    selectedProducts: new Set(), productOptions: {}, filters: {}, confirmation: null, submitting: false,
    tasks: [], page: 1, total: 0, pages: 1, taskLimit: 30, nextCursor: '', hasMore: false, syncCursor: '',
    providers: [], stream: null, tasksStream: null, historyStream: null,
    history: {
      displayZone: storedDisplayZone('satellite-data-download-monitor-zone', 'BJT'),
      window: localStorage.getItem('satellite-data-download-window') || '1h',
      selected: localStorage.getItem('satellite-data-download-provider') || 'all',
      payload: null, loadedAt: 0, chartKey: '', cursor: '',
    },
  },
  access: {user: null, credentials: [], proxies: [], accounts: [], section: 'account', credentialForAccount: false, egressStream: null, egressCursor: ''},
  displayZone: localStorage.getItem('satellite-data-zone') === 'BJT' ? 'BJT' : 'UTC',
};

const SIDEBAR_KEY = 'satellite-data-sidebar-expanded';
const FILTER_KEY = 'satellite-data-filters-v1';
const FAMILY_FILTER_KEY = 'satellite-data-family-filters-v1';
const CALENDAR_YEARS_KEY = 'satellite-data-calendar-years-v1';
const ALL_PRODUCTS = ':all-archived:'; // Also used by saved calendar filters.
const ALL_ERA5_VARIABLES = ':all:';
const overviewDayStatuses = ['partial', 'complete', 'complete_official_gap', 'hourly_complete', 'hourly_complete_official_gap',
  'missing', 'processing', 'official_missing', 'error', 'unknown', 'downloading'];
const OVERVIEW_INDEXING = 16;
const yearGrids = new WeakMap();
function storedDisplayZone(key, fallback) {
  const zone = localStorage.getItem(key);
  return zone === 'UTC' || zone === 'BJT' ? zone : fallback;
}
const tierLabels = {anonymous: '公开', token: '需凭据', special: '需凭据'};
const statusLabels = {
  complete: '全部时次完整',
  complete_official_gap: '全部时次完整 · 官方有缺时次',
  hourly_complete: '整点完整',
  hourly_complete_official_gap: '整点完整 · 官方有缺时次',
  missing: '本地缺失',
  partial: '部分完成',
  error: '错误',
  processing: '处理中',
  downloading: '下载任务进行中',
  indexing: '索引中',
  official_missing: '官方缺失',
  unknown: '待索引',
  outside: '归档范围外',
  no_revision: '已索引，当日无所选基线或版本',
};

async function json(url, options = {}) {
  const response = await fetch(url, {
    ...options,
    headers: {'Accept': 'application/json', ...(options.headers || {})},
  });
  let payload = {};
  try { payload = await response.json(); } catch {}
  if (!response.ok) {
    if (response.status === 401 && typeof window !== 'undefined') {
      clearCLIKey();
      window.location.replace('/login');
    }
    const error = new Error(payload.error || `HTTP ${response.status}`);
    error.status = response.status;
    throw error;
  }
  return payload;
}

function yieldToMain() {
  if (typeof globalThis.scheduler?.yield === 'function') return globalThis.scheduler.yield();
  return new Promise(resolve => setTimeout(resolve, 0));
}

async function streamNDJSON(url, onChunk, {batchSize = 24, flushOnRead = false, ...options} = {}) {
  const response = await fetch(url, {
    ...options,
    headers: {'Accept': 'application/x-ndjson, application/json', ...(options.headers || {})},
  });
  if (!response.ok) {
    let payload = {};
    try { payload = await response.json(); } catch {}
    if (response.status === 401 && typeof window !== 'undefined') {
      clearCLIKey();
      window.location.replace('/login');
    }
    const error = new Error(payload.error || `HTTP ${response.status}`);
    error.status = response.status;
    throw error;
  }
  const type = String(response.headers?.get?.('content-type') || '').toLowerCase();
  if (!type.includes('ndjson') || !response.body?.getReader) {
    const payload = await response.json();
    const list = Array.isArray(payload) ? payload : (payload?.products || []);
    if (list.length) await onChunk?.(list, true);
    return list;
  }
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  const all = [];
  let buffer = '';
  let pending = [];
  const flushChunk = async (done = false) => {
    if (!pending.length) return;
    const chunk = pending;
    pending = [];
    await onChunk(chunk, done);
    if (!done && !flushOnRead) await yieldToMain();
  };
  try {
    while (true) {
      const {value, done} = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, {stream: true});
      let nl;
      while ((nl = buffer.indexOf('\n')) >= 0) {
        const line = buffer.slice(0, nl).trim();
        buffer = buffer.slice(nl + 1);
        if (!line) continue;
        const item = JSON.parse(line);
        all.push(item);
        if (onChunk) {
          pending.push(item);
          if (pending.length >= batchSize) await flushChunk(false);
        }
      }
      if (onChunk && flushOnRead) await flushChunk(false);
    }
    const tail = (buffer + decoder.decode()).trim();
    if (tail) {
      const item = JSON.parse(tail);
      all.push(item);
      if (onChunk) pending.push(item);
    }
    if (onChunk) await flushChunk(true);
    return all;
  } catch (error) {
    await reader.cancel?.().catch(() => {});
    throw error;
  } finally {
    reader.releaseLock?.();
  }
}

function setLiveBadge(pillID, textID, status, label) {
  const pill = document.getElementById(pillID);
  if (pill) {
    pill.classList.toggle('reconnecting', status === 'reconnecting');
    pill.classList.toggle('paused', status === 'paused');
  }
  const text = textID && document.getElementById(textID);
  if (text && label) text.textContent = label;
}

function closeTopLayerDialog(dialog) {
  if (!dialog || !dialog.open) return;
  const reducedMotion = typeof window !== 'undefined' && typeof window.matchMedia === 'function' &&
    window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  const supportsAllowDiscrete = typeof CSS !== 'undefined' && typeof CSS.supports === 'function' &&
    CSS.supports('transition-behavior', 'allow-discrete') && CSS.supports('selector(:popover-open)');
  if (!supportsAllowDiscrete && !reducedMotion && typeof dialog.getAnimations === 'function') {
    const running = dialog.getAnimations({subtree: false});
    if (running.length) {
      dialog.dataset.closing = '1';
      Promise.allSettled(running.map(a => a.finished)).finally(() => {
        delete dialog.dataset.closing;
        if (dialog.open) dialog.close();
      });
      return;
    }
  }
  dialog.close();
}

function esc(value) {
  return String(value ?? '')
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;');
}

function setSidebar(expanded, persist = false) {
  document.body.classList.toggle('sidebar-collapsed', !expanded);
  const button = $('.sidebar-toggle');
  button.setAttribute('aria-expanded', String(expanded));
  button.setAttribute('aria-label', expanded ? '折叠功能导航' : '展开功能导航');
  if (persist) localStorage.setItem(SIDEBAR_KEY, expanded ? '1' : '0');
}

function setView(id) {
  if (document.documentElement?.dataset) document.documentElement.dataset.view = id;
  $('main').classList.toggle('calendar-wide', id === 'calendar-view');
  if (id !== 'access-view') {
    clearCLIKey();
    clearTimeout(accessEgressTimer);
    accessEgressRequest?.abort();
    stopAccessEgressStream();
  }
  if (id !== 'monitor-view') {
    clearTimeout(state.monitor.poll);
    stopMonitorStream();
  }
  // Keep a finite overview request alive across navigation. Changing the
  // source, year or product still cancels it. Live streams pause off-screen.
  if (id !== 'calendar-view') stopIndexStream();
  if (id !== 'downloads-view') {
    clearTimeout(state.downloads.poll);
    stopDownloadsStreams();
  }
  if (id !== 'era5-view') {
    state.era5.archiveRequest?.abort();
    state.era5.archiveDetailRequest?.abort();
    stopERA5Monitor();
  }
  document.querySelectorAll('.view').forEach(node => node.classList.toggle('active', node.id === id));
  document.querySelectorAll('.nav-item').forEach(node => node.classList.toggle('active', node.dataset.view === id));
}

const viewPaths = Object.freeze({
  'calendar-view': '/calendar',
  'downloads-view': '/downloads',
  'era5-view': '/era5',
  'catalog-view': '/catalog',
  'monitor-view': '/monitor',
  'access-view': '/access',
});
const pathViews = new Map(Object.entries(viewPaths).map(([view, path]) => [path, view]));

function viewFromPath(pathname = location.pathname) {
  let normalized = pathname || '/';
  while (normalized.length > 1 && normalized.endsWith('/')) normalized = normalized.slice(0, -1);
  if (normalized === '/' || normalized === '/index.html') return 'calendar-view';
  if (normalized === '/sources') return 'catalog-view';
  if (normalized === '/sync') return 'downloads-view';
  if (normalized === '/cli') return 'access-view';
  return pathViews.get(normalized) || 'calendar-view';
}

function loadViewContent(id) {
  if (id === 'calendar-view') return resumeCalendar();
  if (id === 'access-view') { if (state.access.user?.role === 'admin') loadAccess(); loadCLIKeys().catch(error => { $('#cli-key-error').textContent = error.message; }); }
  if (id === 'monitor-view') loadMonitor(true);
  if (id === 'downloads-view') { initializeDownloadSubmit(); loadDownloads(true); }
  if (id === 'era5-view') {
    const tab = new URLSearchParams(location.search).get('tab');
    selectERA5Tab(['inventory', 'download', 'monitor'].includes(tab) ? tab : state.era5.tab);
  }
  if (id === 'catalog-view') { renderSources(); loadEncyclopedia(); }
}

function navigateView(id, historyMode = 'none') {
  if (!viewPaths[id]) id = 'calendar-view';
  setView(id);
  const path = viewPaths[id];
  if (historyMode === 'push' && location.pathname !== path) history.pushState({view: id}, '', path);
  else if (historyMode === 'replace' && location.pathname !== path) history.replaceState({view: id}, '', path);
  loadViewContent(id);
}

function selectedSource() {
  const product = selectedCollection();
  if (product?.source_id) return state.sources.find(item => item.id === product.source_id);
  return familySources(sourceEl.value)[0] || null;
}

function selectedCollection() {
  return state.collections.find(item => item.id === productEl.value) || null;
}

function allCalendarProducts() {
  return productEl.value === ALL_PRODUCTS;
}

function uniqueSorted(values) {
  return [...new Set(values.filter(Boolean))].sort((a, b) => String(a).localeCompare(String(b), undefined, {numeric: true}));
}

function collectionSatellites(product) {
  return String(product?.satellite || '').split(/\s*(?:\/|\+)\s*/).filter(Boolean);
}

function catalogLevel(source, value) {
  const level = String(value || '').trim();
  const parts = level.split('/').map(part => part.trim().match(/^(?:L|LEVEL\s*)?([0-4](?:\.[0-9]+)?[A-Z]*)$/i));
  if (parts.every(Boolean)) return parts.map(part => 'L' + part[1].toUpperCase()).join('/');
  return /^(aux|orbit)$/i.test(level) ? level.toUpperCase() : level;
}

function normalizeCatalogProduct(product) {
  const metadata = {...(product.metadata || {})};
  let instrument = String(product.instrument || '').trim();
  let level = catalogLevel(product.source_id, product.level);
  if (/^goes\d+$/.test(product.source_id) && instrument === 'SEIS') instrument = 'SEISS';
  if (product.source_id === 'calipso' && /^CAL_LID_L15[-_]/.test(product.data_type)) level = 'L1.5';
  if (product.source_id === 'earthcare') {
    if (product.data_type?.startsWith('AUX_')) { instrument = 'Auxiliary'; level ||= 'AUX'; }
    if (product.data_type === 'MPL_ORBSCT') { instrument = 'Orbit'; level ||= 'ORBIT'; }
  }
  return {...product, satellite: String(product.satellite || '').trim(), instrument, level, metadata};
}

function productOptionLabel(product) {
  const type = product.metadata?.product_type;
  const parts = [product.level, type, product.product];
  if (product.source_id === 'earthcare') parts.push(calendarDistributor(product), calendarIsJAXA(product) ? '' : earthcareCollectionLabel(product));
  const version = productVersion(product);
  if (version && !product.product.endsWith(version)) parts.push(version);
  if (product.metadata?.spatial_resolution) parts.push(product.metadata.spatial_resolution);
  const satellites = collectionSatellites(product);
  if (satellites.length > 1) parts.push(satellites.join(' + ') + ' 联合产品');
  else if (!satelliteEl.value) parts.push(product.satellite);
  return [...new Set(parts.filter(Boolean))].join(' · ');
}

// Channels listed here stay visible but greyed out in the download page and calendar.
// Remove an entry to bring the channel back.
const offlineDistributors = new Set(['JAXA G-Portal']);

function distributorOnline(product) {
  return !offlineDistributors.has(earthcareDistributor(product));
}

function calendarDistributorOnline(value) {
  return !(value === 'JAXA' && offlineDistributors.has('JAXA G-Portal'));
}

function calendarDistributor(product) {
  const value = earthcareDistributor(product);
  if (value === 'JAXA G-Portal') return 'JAXA';
  if (value === 'ESA MAAP') return 'MAAP';
  return value;
}

const areaLabels = {DISK:'全圆盘', CONUS:'CONUS', MESO:'中尺度', SWATH:'条带', GLOBAL:'全球', GRID:'格点', SUBSET:'子集', JAPAN:'日本', TARGET:'目标区', SOLAR_DISK:'太阳圆盘', ORBIT:'轨道产品', AUX:'辅助资料'};
function resolutionValues(value) {
  const parts = String(value || '').split(/\s*[/,;]\s*/).filter(Boolean);
  const unit = parts.at(-1)?.match(/(?:km|m|degrees?|deg\.?|arc[- ]seconds?)$/i)?.[0];
  return uniqueSorted(parts.map(part => {
    if (/^\d+(?:\.\d+)?$/.test(part) && unit) part += unit;
    const match = part.match(/^(\d+(?:\.\d+)?(?:\s*[x×]\s*\d+(?:\.\d+)?)?)\s*(km|m|degrees?|deg\.?|arc[- ]seconds?)$/i);
    if (!match) return part;
    return match[1].replace(/\s+/g, '') + ' ' + match[2].toLowerCase().replace(/^degrees?$|^deg\.?$/, 'deg').replace(/^arc[- ]seconds?$/, 'arcsec');
  }));
}

function metadataFilterValues(product, field) {
  if (field === 'version') {
    const version = productVersion(product);
    return version ? [version] : [];
  }
  const value = field === 'level' ? product.level : field === 'area_type' ? product.metadata?.area_type : product.metadata?.spatial_resolution;
  if (field === 'level' && ['AUX','ORBIT'].includes(value)) return [];
  if (value) return field === 'resolution' ? resolutionValues(value) : [value];
  return [];
}

function fillMetadataSelect(node, products, field) {
  const values = uniqueSorted(products.flatMap(product => metadataFilterValues(product, field)));
  const previous = node.value;
  node.replaceChildren();
  node.add(new Option('全部', ''));
  for (const value of values) {
    const label = field === 'area_type' ? areaLabels[value] || value : value;
    const option = new Option(label, value);
    option.title = value;
    node.add(option);
  }
  if ([...node.options].some(option => option.value === previous)) node.value = previous;
  node.disabled = values.length === 0;
}

function calendarProductLabel(product) {
  const satellites = collectionSatellites(product);
  const satellite = satellites.length > 1 ? `${satellites.join(' + ')}（联合产品）` : product.satellite;
  const type = product.metadata?.product_type || product.product;
  const version = productVersion(product);
  if (product.source_id === 'earthcare') {
    return [type, product.instrument, product.level, calendarDistributor(product),
      calendarIsJAXA(product) ? '' : earthcareCollectionLabel(product),
      version ? '集合版本 ' + version : ''].filter(Boolean).join(' · ');
  }
  const includesVersion = type === version || type?.endsWith('-' + version) || type?.endsWith('_' + version);
  return [satellite, product.instrument, product.level, type,
    version && !includesVersion ? '版本 ' + version : ''].filter(Boolean).join(' · ');
}

function calendarIsJAXA(product) {
  return product?.source_id === 'earthcare' && earthcareDistributor(product) === 'JAXA G-Portal';
}

function calendarRevisionOptions(product) {
  if (product?.source_id !== 'earthcare') return [];
  const codes = product.archived_revisions?.[yearEl.value || defaultYear()] || [];
  const valid = calendarIsJAXA(product) ? /^v[A-Z][a-z]$/ : /^[A-Z]{2}$/;
  return [...new Set(codes.filter(code => valid.test(code)))].sort().reverse();
}

function selectedCalendarRevision(product) {
  const options = calendarRevisionOptions(product);
  if (!options.length) return '';
  const saved = state.calendarRevisions.get(product.id + '|' + yearEl.value);
  return options.includes(saved) ? saved : options.join(',');
}

function calendarRevisionLabel(product) {
  return calendarIsJAXA(product) ? '产品版本' : '基线';
}

function hasCalendarRevision(product) {
  return calendarRevisionOptions(product).length > 0;
}

function calendarRevisionControl(product, onChange) {
  const options = calendarRevisionOptions(product);
  const wrap = document.createElement('label');
  wrap.className = 'year-revision';
  wrap.title = `默认合并当年归档的全部选项。显示所选${calendarRevisionLabel(product)}的官方记录与本地归档`;
  const label = document.createElement('span');
  label.textContent = calendarRevisionLabel(product);
  wrap.append(label);
  if (options.length > 1) {
    const select = document.createElement('select');
    select.className = 'calendar-baseline-select';
    select.setAttribute('aria-label', `${product.data_type || product.product} ${calendarRevisionLabel(product)}`);
    select.add(new Option('全部归档', options.join(',')));
    for (const option of options) select.add(new Option(option, option));
    select.value = selectedCalendarRevision(product);
    select.addEventListener('change', () => onChange(product, select.value));
    wrap.append(select);
  } else {
    const value = document.createElement('b');
    if (options.length === 1) {
      label.textContent = yearEl.value + ' 年仅归档';
      wrap.title = yearEl.value + ' 年只归档了一个' + calendarRevisionLabel(product) + '，可切换年份查看其他归档记录';
    }
    value.textContent = options[0] || '待识别';
    wrap.append(value);
  }
  return wrap;
}

function updateCalendarRevision(product, revision) {
  const codes = calendarRevisionOptions(product);
  if (!codes.includes(revision) && revision !== codes.join(',')) return;
  state.calendarRevisions.set(product.id + '|' + yearEl.value, revision);
  const panel = state.calendarOverview.panels.get(product.id);
  if (allCalendarProducts() && panel) {
    if (calendarStreamURL()) {
      panel.grid.setAttribute('aria-busy', 'true');
      panel.grid.style.visibility = 'hidden';
      prepareYearMetrics(panel.metrics, product, Number(yearEl.value || defaultYear()));
      const progress = panel.metrics.children[0];
      progress.setAttribute('role', 'status');
      progress.textContent = '正在加载' + (revision.includes(',') ? '全部归档' : calendarRevisionLabel(product) + ' ' + revision) + '…';
      loadCalendarOverview(false, false);
    } else {
      loadOverviewProductCalendar(panel, product, Number(yearEl.value || defaultYear()));
    }
  } else loadYear(true, !calendarStreamURL());
}

function appendCalendarRevisionParams(params, product) {
  const revision = selectedCalendarRevision(product);
  if (!revision) return;
  if (calendarIsJAXA(product)) params.set('processing_version', revision);
  else {
    params.set('processing_baseline', revision);
    params.set('baseline', revision);
  }
}

function calendarProductType(product, version = productVersion(product)) {
  let type = product.product;
  if (product.source_id === 'modis') type = type.replace(/^(MOD|MYD)/, 'MODIS');
  if (product.source_id === 'viirs') type = type.replace(/^(VNP|VJ1|VJ2)/, 'VIIRS');
  if (product.source_id === 'modis') type = type.replace(/_MODIS_(Terra|Aqua)$/, '_MODIS');
  if (product.source_id === 'viirs') type = type.replace(/_VIIRS_(NOAA20|NOAA21|SNPP)$/, '_VIIRS');
  const revision = selectedCalendarRevision(product);
  return JSON.stringify([type, product.instrument, catalogLevel(product.source_id, product.level), version, revision, product.metadata?.area_type || '', resolutionValues(product.metadata?.spatial_resolution).join('|')]);
}

function selectedCalendarProducts() {
  const selected = state.selected;
  if (!selected || satelliteEl.value || collectionSatellites(selected).length > 1) return selected ? [selected] : [];
  const type = calendarProductType(selected);
  const bySatellite = new Map();
  for (const product of filteredCollections()) {
    if (collectionSatellites(product).length !== 1 || calendarProductType(product) !== type) continue;
    if (!bySatellite.has(product.satellite)) bySatellite.set(product.satellite, product);
  }
  bySatellite.delete(selected.satellite);
  return [selected, ...bySatellite.values()];
}

const onDemandSource = source => source === 'era5' || source === 'cams';

const sourceFamilyLabels = Object.freeze({
  goes: 'GOES',
  himawari: 'Himawari',
  modis: 'MODIS',
  viirs: 'VIIRS',
  gpm: 'GPM',
  sentinel: 'Copernicus Sentinel',
  earthcare: 'EarthCARE',
  cloudsat: 'CloudSat',
  calipso: 'CALIPSO',
  iasi: 'IASI / Metop',
  'iasi-ng': 'IASI-NG / Metop-SG',
  mtg: 'MTG',
  era5: 'ERA5',
  cams: 'CAMS EAC4',
});
const sourceFamilyOrder = Object.keys(sourceFamilyLabels);
function sourceFamilyID(sourceID) {
  const id = String(sourceID || '').toLowerCase();
  if (/^goes\d+$/.test(id)) return 'goes';
  if (/^himawari\d+$/.test(id)) return 'himawari';
  return id;
}

function familySources(familyID) {
  return state.sources.filter(source => sourceFamilyID(source.id) === familyID);
}

function sourceFamilies() {
  const grouped = new Map();
  for (const source of state.sources) {
    if (onDemandSource(source.id)) continue;
    const id = sourceFamilyID(source.id);
    if (!grouped.has(id)) grouped.set(id, []);
    grouped.get(id).push(source);
  }
  return [...grouped.entries()].map(([id, sources]) => ({
    id,
    sources,
    label: sourceFamilyLabels[id] || sources[0]?.name || id,
  })).sort((a, b) => {
    const ai = sourceFamilyOrder.indexOf(a.id);
    const bi = sourceFamilyOrder.indexOf(b.id);
    if (ai >= 0 || bi >= 0) return (ai < 0 ? 999 : ai) - (bi < 0 ? 999 : bi);
    return a.label.localeCompare(b.label, undefined, {numeric: true});
  });
}

function savedFamily(saved = readFilters()) {
  return saved.family || sourceFamilyID(saved.source);
}

// Mission periods are not file-coverage intervals. An end is shown only for
// missions with a confirmed end of science observations.
const missionPeriods = {
  'CloudSat': {start: 2006, end: '2023-12-20'},
  'CALIPSO': {start: 2006, end: '2023-08-01'},
  'Terra': {start: 2000}, 'Aqua': {start: 2002},
  'Suomi-NPP': {start: 2011}, 'NOAA-20': {start: 2017}, 'NOAA-21': {start: 2022},
  'GOES-16': {start: 2017, status: '备用'}, 'GOES-17': {start: 2018, status: '在轨存储'},
  'GOES-18': {start: 2022}, 'GOES-19': {start: 2024},
  'Himawari-8': {start: 2015, status: '备用'}, 'Himawari-9': {start: 2022},
  'Metop': {start: 2006}, 'Metop-A': {start: 2006, end: '2021-11-30'},
  'Metop-B': {start: 2012}, 'Metop-C': {start: 2018}, 'Metop-SG': {start: 2025},
  'EarthCARE': {start: 2024}, 'MTG': {start: 2022},
};

function satelliteTimelineData(collections) {
  const bySatellite = new Map();
  for (const product of collections) {
    if (!product.satellite || product.satellite === 'ECMWF') continue;
    for (const name of collectionSatellites(product)) {
      const year = Number(String(product.metadata?.time_start || '').slice(0, 4));
      const found = bySatellite.get(name) || {name, filter: name, dataStart: null};
      if (year >= 1990 && year <= new Date().getUTCFullYear() && (!found.dataStart || year < found.dataStart)) found.dataStart = year;
      bySatellite.set(name, found);
    }
  }
  return [...bySatellite.values()].map(row => ({
    ...row, start: missionPeriods[row.name]?.start || row.dataStart,
    end: missionPeriods[row.name]?.end || null,
    status: missionPeriods[row.name]?.status || '',
  })).sort((a, b) => (a.start || 9999) - (b.start || 9999) || a.name.localeCompare(b.name));
}

function renderSatelliteTimelines() {
  const node = $('#satellite-timeline-rows');
  const rows = satelliteTimelineData(state.collections);
  $('#satellite-timelines').classList.toggle('hidden', rows.length === 0);
  node.replaceChildren();
  const origin = Date.UTC(1999, 0, 1);
  const now = Date.now();
  const horizon = Date.UTC(new Date().getUTCFullYear() + 1, 0, 1);
  const percent = timestamp => Math.max(0, Math.min(100, (timestamp - origin) / (horizon - origin) * 100));
  for (const row of rows) {
    const start = row.start ? Date.UTC(row.start, 0, 1) : null;
    const end = row.end ? Date.parse(row.end + 'T23:59:59Z') : now;
    const from = start === null ? 0 : percent(start);
    const to = percent(end);
    const status = row.end ? '历史归档 · END' : (row.status || '终点未确认');
    const button = document.createElement('button');
    button.type = 'button';
    button.className = `satellite-timeline${row.end ? ' ended' : ''}${row.filter === satelliteEl.value ? ' selected' : ''}`;
    button.dataset.satellite = row.filter;
    button.setAttribute('aria-label', `${row.name}，${row.start || '起点待核实'} 至 ${row.end || status}，${status}`);
    button.innerHTML = `<span class="timeline-name">${esc(row.name)}</span><span class="timeline-dates"><span>${esc(row.start || '起点待核实')}</span><span>${esc(row.end || '至今')}</span></span>
      <span class="timeline-track"><i class="timeline-fill" style="--timeline-start:${from}%;--timeline-end:${to}%"></i>${row.end ? `<i class="timeline-end" style="left:${to}%"></i>` : ''}</span>
      <span class="timeline-status">${esc(status)}</span>`;
    node.append(button);
  }
}

function fillSelect(node, values, allLabel = '') {
  const previous = node.value;
  node.replaceChildren();
  if (allLabel) {
    const option = new Option(allLabel, '');
    node.add(option);
  }
  for (const value of values) node.add(new Option(value, value));
  if ([...node.options].some(option => option.value === previous)) node.value = previous;
}

function filteredCollections(stage = 7) {
  return state.collections.filter(item => {
    if (stage > 0 && satelliteEl.value && !collectionSatellites(item).includes(satelliteEl.value)) return false;
    if (stage > 1 && instrumentEl.value && item.instrument !== instrumentEl.value) return false;
    if (stage > 2 && levelEl.value && !metadataFilterValues(item, 'level').includes(levelEl.value)) return false;
    if (stage > 3 && areaEl.value && !metadataFilterValues(item, 'area_type').includes(areaEl.value)) return false;
    if (stage > 4 && resolutionEl.value && !metadataFilterValues(item, 'resolution').includes(resolutionEl.value)) return false;
    if (stage > 5 && versionEl.value && productVersion(item) !== versionEl.value) return false;
    if (stage > 6 && sourceEl.value === 'earthcare' && distributorEl.value && calendarDistributor(item) !== distributorEl.value) return false;
    return true;
  });
}

function compareProductVersions(left, right) {
  const rank = product => ({open: 3, calval: 2, commissioning: 1}[product.metadata?.access_class] || 0);
  const priority = Number(hasCalendarRevision(left)) - Number(hasCalendarRevision(right)) || rank(left) - rank(right);
  if (priority) return priority;
  const a = productVersion(left).split('.').map(Number);
  const b = productVersion(right).split('.').map(Number);
  for (let i = 0; i < Math.max(a.length, b.length); i++) {
    const delta = (a[i] || 0) - (b[i] || 0);
    if (delta) return delta;
  }
  return String(left.id).localeCompare(String(right.id));
}

function calendarVisibleCollections(products = filteredCollections()) {
  const visible = [];
  const preferred = new Map();
  for (const product of products) {
    const series = calendarDistributor(product);
    if (!series) {
      visible.push(product);
      continue;
    }
    const key = [series, product.product, product.instrument, product.level].join('|');
    const previous = preferred.get(key);
    if (!previous || compareProductVersions(product, previous) > 0) preferred.set(key, product);
  }
  visible.push(...preferred.values());
  return visible;
}

// EarthCARE opens on MAAP. An explicit "all" is stored as such, so an empty value
// from older records also gets the default unless it would hide the saved product.
function initialCalendarDistributor(saved, previous) {
  if (saved.distributor === 'all') return '';
  const wanted = saved.distributor || previous;
  if (wanted && calendarDistributorOnline(wanted)) return wanted;
  return saved.product?.startsWith('earthcare:GPortal:') && calendarDistributorOnline('JAXA') ? '' : 'MAAP';
}

function rebuildFilters(changed = 'source', update = true, saved = {}) {
  const counterpart = state.selected && calendarProductType(state.selected);
  if (changed === 'source') {
    const satellites = uniqueSorted(state.collections.flatMap(collectionSatellites));
    fillSelect(satelliteEl, satellites, satellites.length > 1 ? '全部卫星' : '');
    if (satellites.length === 1) satelliteEl.value = satellites[0];
    restoreSelect(satelliteEl, saved.satellite);
  }
  if (changed === 'source' || changed === 'satellite') {
    fillSelect(instrumentEl, uniqueSorted(filteredCollections(1).map(item => item.instrument)), '全部');
    restoreSelect(instrumentEl, saved.instrument);
  }
  if (changed === 'source' || changed === 'satellite' || changed === 'instrument') {
    fillMetadataSelect(levelEl, filteredCollections(2), 'level');
    restoreSelect(levelEl, saved.level);
  }
  if (['source','satellite','instrument','level'].includes(changed)) {
    fillMetadataSelect(areaEl, filteredCollections(3), 'area_type');
    restoreSelect(areaEl, saved.area);
  }
  if (['source','satellite','instrument','level','area'].includes(changed)) {
    fillMetadataSelect(resolutionEl, filteredCollections(4), 'resolution');
    restoreSelect(resolutionEl, saved.resolution);
  }
  if (['source','satellite','instrument','level','area','resolution'].includes(changed)) {
    fillMetadataSelect(versionEl, filteredCollections(5), 'version');
    restoreSelect(versionEl, saved.version);
  }
  const distributorField = $('#distributor-filter');
  const earthcare = sourceEl.value === 'earthcare';
  const distributors = earthcare ? uniqueSorted(filteredCollections(6).map(calendarDistributor)) : [];
  const previousDistributor = distributorEl.value;
  distributorEl.replaceChildren(new Option('全部', ''));
  if (earthcare && !calendarDistributorOnline('JAXA') && !distributors.includes('JAXA')) distributors.push('JAXA');
  for (const value of distributors) {
    const online = calendarDistributorOnline(value);
    const option = new Option(value + (online ? '' : '（暂时下线）'), value);
    option.disabled = !online;
    distributorEl.add(option);
  }
  distributorEl.disabled = !earthcare || distributors.length === 0;
  distributorField.hidden = !earthcare;
  $('#earthcare-pending-help').hidden = $('#earthcare-revision-help').hidden = $('#earthcare-range-help').hidden = !earthcare;
  restoreSelect(distributorEl, !earthcare ? '' : changed === 'source' ? initialCalendarDistributor(saved, previousDistributor) : previousDistributor);
  const products = filteredCollections().sort((a, b) => {
    if (sourceEl.value !== 'mtg' && sourceEl.value !== 'iasi' && sourceEl.value !== 'iasi-ng') return 0;
    return Number(!/^L1/i.test(a.level)) - Number(!/^L1/i.test(b.level));
  });
  const previous = saved.product ?? (changed === 'source' ? '' : productEl.value);
  productEl.replaceChildren();
  if (state.collections.length) productEl.add(new Option('全部', ALL_PRODUCTS));
  for (const item of products) {
    const option = new Option(productOptionLabel(item), item.id);
    option.title = item.metadata?.title || item.product;
    productEl.add(option);
  }
  if ([...productEl.options].some(option => option.value === previous)) productEl.value = previous;
  else if (changed === 'version' && state.selected) {
    const type = calendarProductType(state.selected, '');
    const variants = products.filter(item => calendarProductType(item, '') === type);
    const variant = variants.find(item => item.satellite === state.selected.satellite) || variants[0];
    productEl.value = variant?.id || ALL_PRODUCTS;
  } else if (counterpart && products.some(item => calendarProductType(item) === counterpart)) productEl.value = products.find(item => calendarProductType(item) === counterpart).id;
  else if (products.length) productEl.value = products[0].id;
  const reanalysis = onDemandSource(sourceEl.value);
  $('#satellite-filter-label').textContent = reanalysis ? '机构' : '卫星';
  $('#instrument-filter-label').textContent = reanalysis ? '数据集' : '仪器';
  $('#level-filter-label').textContent = reanalysis ? '类型' : '级别';
  if (update) updateSelectedProduct({year: changed === 'version' ? yearEl.value : undefined});
}

function defaultYear() {
  return new Date().getUTCFullYear();
}

function fillYears() {
  const now = defaultYear();
  const years = [];
  for (let value = now; value >= 2000; value--) years.push(String(value));
  fillSelect(yearEl, years);
  const saved = readFilters();
  if (saved.year && years.includes(saved.year)) yearEl.value = saved.year;
  else yearEl.value = String(now);
}

function fillMonths() {
  // Month is internal month-view navigation state, no longer a header filter.
  const saved = readFilters();
  const current = String(new Date().getUTCMonth());
  monthEl.value = /^(?:[0-9]|1[01])$/.test(String(saved.month)) ? String(saved.month) : current;
}

function updateSelectedProduct({year} = {}) {
  const previous = state.selected;
  const product = selectedCollection();
  const all = allCalendarProducts();
  state.selected = product;
  renderSatelliteTimelines();
  if (!all) {
    stopCalendarOverviewRequest();
    state.calendarOverview.observer?.disconnect();
    state.calendarOverview.observer = null;
    state.calendarOverview.defer = null;
  }
  if (year) restoreSelect(yearEl, year);
  else if (product && product.id !== previous?.id) selectCalendarYear(product);
  if (all || !product) resetCalendarYear();
  fitYearCalendar();
  const onDemand = product?.metadata?.availability_mode === 'on-demand';
  $('#query-month').disabled = onDemand;
  $('#clear-calendar').disabled = Boolean(onDemand || (!product && !all));
  for (const node of [yearEl, monthEl, timezoneEl]) node.disabled = onDemand;
  $('#calendar-help').classList.add('hidden');
  $('#year-layout').classList.toggle('hidden', onDemand);
  if (all) {
    $('#product-title').textContent = '全部产品';
    $('#product-meta').textContent = '';
    $('#product-details').classList.add('hidden');
    persistFilters();
    loadCalendarOverview();
    return;
  }
  if (!product) {
    $('#product-title').textContent = state.collections.length ? '当前筛选无产品' : '读取产品目录…';
    $('#product-meta').textContent = '';
    $('#product-details').classList.add('hidden');
    $('#coverage-status').textContent = '';
    $('#year-product-heading').textContent = '';
    $('#satellite-year-calendars').replaceChildren();
    yearFrameEl.hidden = state.calendarHydrated;
    showYearSkeleton(gridEl);
    if (state.calendarHydrated) finishYearFrame(gridEl);
    return;
  }
  const products = selectedCalendarProducts();
  $('#product-title').textContent = products.length > 1
    ? `全部卫星 · ${product.instrument} · ${product.level} · ${product.product}`
    : calendarProductLabel(product);
  const source = selectedSource();
  const metadata = [];
  if (product.cadence && product.cadence !== 'event') metadata.push(`时次 ${product.cadence}`);
  if (product.metadata?.spatial_resolution) metadata.push(product.metadata.spatial_resolution);
  if (products.length > 1 && productVersion(product)) metadata.push(`版本 ${productVersion(product)}`);
  if (source) metadata.push(tierLabels[source.tier] || source.tier);
  metadata.push(product.metadata?.local_covered ? '本地已覆盖' : '本地未覆盖');
  $('#product-meta').title = $('#product-meta').textContent = metadata.join(' · ');
  renderProductDetails(product);
  persistFilters();
  if (onDemand) {
    resetCalendarYear();
    clearTimeout(state.dayPoll);
    $('#product-title').textContent = product.metadata.title || product.product;
    $('#product-meta').textContent = [product.metadata.temporal_start?.slice(0, 10), product.metadata.temporal_end?.slice(0, 10)].filter(Boolean).join(' 至 ') + ' · 按需生成';
    return;
  }
  loadYear();
}

function resetCalendarYear() {
  stopIndexStream();
  clearYearMetrics(yearMetricsEl);
  state.calendarYearKey = '';
  state.mainYear = null;
  state.satelliteYears.clear();
  state.archiveIndex = null;
  state.dayState = new Map();
  const coverage = state.coverage;
  coverage.requestSeq++;
  coverage.fileSeq++;
  coverage.supported = false;
  coverage.yearDays = new Map();
  coverage.month = null;
  coverage.dayData = null;
  coverage.day = '';
  coverage.view = 'year';
  clearTimeout(coverage.poll);
  hideTip();
  closeDetail();
  renderCoverageShell();
  renderArchiveIndex();
}

function renderProductDetails(product) {
  const metadata = product.metadata || {};
  const rows = [
    ['名称', metadata.title || product.product], ['标识', metadata.official_id || product.id],
    ['级别', ['AUX','ORBIT'].includes(product.level) ? '' : product.level],
    ['分辨率', metadata.spatial_resolution],
    ['版本', metadata.version],
    ['平台', metadata.platforms],
    ['范围', areaLabels[metadata.area_type] || metadata.area_type],
    ['目录', metadata.catalog_source || sourceFamilyLabels[sourceFamilyID(product.source_id)] || product.source_id],
  ].filter(([,value]) => value);
  $('#product-details').classList.remove('hidden');
  $('#product-official-title').innerHTML = rows.map(([label, value]) => `<dt>${esc(label)}</dt><dd>${esc(value)}</dd>`).join('');
  productEl.title = rows.map(([label, value]) => `${label}: ${value}`).join('\n');
}

function reanalysisEnums(schema, key) {
  const definition = schema.inputs[key]?.schema || {};
  return definition.enum || definition.items?.enum || [];
}

function reanalysisOptions(node, values, labels = {}) {
  node.replaceChildren(...values.map(value => new Option(labels[value] || String(value).replaceAll('_', ' '), value)));
  node.disabled = !values.length;
}

function reanalysisDaily(product) {
  return Boolean(state.era5.dailyProfile?.variables?.length && product && !product.id.includes('monthly') &&
    ['era5:reanalysis-era5-single-levels', 'era5:reanalysis-era5-pressure-levels'].includes(product.id));
}

function reanalysisVariableText(value) {
  const field = state.era5.dailyProfile?.variables?.find(item => item.id === value);
  return field ? `${field.code} ${field.label}` : String(value).replaceAll('_', ' ');
}

function matchesReanalysisVariable(value, query) {
  return `${value.replaceAll('_', ' ')} ${reanalysisVariableText(value)}`.toLowerCase().includes(query);
}

function updateERA5Choices(kind) {
  const select = $('#era5-' + kind);
  const box = $(kind === 'variables' ? '#era5-variable-options' : '#era5-' + kind + '-options');
  const text = kind === 'variables' ? reanalysisVariableText : value => value;
  const query = kind === 'variables' ? $('#era5-variable-search').value.toLowerCase().trim().replaceAll('_', ' ') : '';
  const options = [...select.options];
  select.hidden = true;
  // The visible native checkboxes own the interaction and validation.
  select.required = false;
  box.innerHTML = options.filter(option => !query || matchesReanalysisVariable(option.value, query)).map(option =>
    `<label><input type="checkbox" value="${esc(option.value)}"${option.selected ? ' checked' : ''}><span>${esc(text(option.value))}</span></label>`).join('');
  if (options.length && !box.innerHTML) box.textContent = '没有匹配的变量';
  updateERA5ChoiceCount(kind);
}

function updateERA5ChoiceCount(kind) {
  const select = $('#era5-' + kind);
  $('#era5-' + kind + '-count').textContent = `已选 ${selectedValues(select).length} / ${select.options.length}`;
}

function toggleERA5Choices(kind) {
  const options = [...$('#era5-' + kind).options];
  const allSelected = options.every(option => option.selected);
  for (const option of options) option.selected = !allSelected;
  updateERA5Choices(kind);
}

function reanalysisLevelKey(schema) {
  if (schema.variables_by_level) return $('#era5-vertical').value;
  return schema.inputs.pressure_level ? 'pressure_level' : 'single';
}

function setReanalysisLevel() {
  const schema = state.era5.schema;
  if (!schema) return;
  const key = reanalysisLevelKey(schema);
  const daily = reanalysisDaily(state.era5.selected);
  const profile = state.era5.dailyProfile;
  const variables = schema.variables_by_level?.[key] || reanalysisEnums(schema, 'variable');
  const choices = daily ? profile.variables.filter(v => v.pressure === (key === 'pressure_level') && variables.includes(v.id)).map(v => v.id) : variables;
  reanalysisOptions($('#era5-variables'), choices);
  const levels = key === 'single' ? [] : [...reanalysisEnums(schema, key)].filter(level => !daily || profile.levels.includes(Number(level))).sort((a, b) => Number(a) - Number(b));
  const list = $('#era5-pressure');
  reanalysisOptions(list, levels);
  list.required = levels.length > 0;
  if (daily) for (const option of list.options) option.selected = true;
  $('#era5-pressure-field').classList.toggle('hidden', !levels.length);
  $('#era5-pressure-label').textContent = key === 'model_level' ? '模式层' : '气压层 (hPa)';
  if (state.era5.dailyProfile?.variables) {
    $('#era5-variable-search').value = '';
    updateERA5Choices('variables');
    updateERA5Choices('pressure');
  }
}

function setReanalysisSubmitState() {
  const {schema, selected, submitting} = state.era5;
  $('#era5-submit').disabled = !schema || submitting;
  $('#era5-raw-submit').disabled = !schema || submitting || !selected || isCAMS(selected);
}

function isCAMS(product) { return product.id.startsWith('cams:'); }

async function prepareERA5(product, seq) {
  const cams = isCAMS(product);
  const store = cams ? 'ADS' : 'CDS';
  $('#era5-status').textContent = `读取 ${store} 参数…`;
  try {
    const endpoint = cams ? '/api/v1/reanalysis/schema' : '/api/v1/era5/schema';
    const schema = await json(endpoint + '?collection=' + encodeURIComponent(product.id));
    if (seq !== state.era5.seq) return;
    state.era5.schema = schema;
    const vertical = $('#era5-vertical');
    vertical.value = 'single';
    vertical.disabled = !schema.variables_by_level;
    $('#era5-vertical-field').classList.toggle('hidden', vertical.disabled);
    setReanalysisLevel();
    for (const [id, key] of [['type', 'product_type'], ['format', 'data_format'], ['time', 'time']]) {
      const node = $('#era5-' + id);
      const values = reanalysisEnums(schema, key);
      reanalysisOptions(node, values, {netcdf: 'NetCDF', netcdf_zip: 'NetCDF（ZIP）', grib: 'GRIB'});
      const defaultValue = schema.inputs[key]?.schema?.default;
      if (defaultValue && !node.multiple) node.value = defaultValue;
      if (cams && key === 'data_format' && values.includes('netcdf_zip')) node.value = 'netcdf_zip';
      if (key === 'time') for (const option of node.options) option.selected = product.cadence !== 'monthly' || option.value === '00:00';
    }
    const monthly = product.cadence === 'monthly';
    for (const id of ['#era5-date', '#era5-end']) {
      const date = $(id);
      date.type = monthly ? 'month' : 'date';
      date.placeholder = monthly ? 'YYYY-MM' : 'YYYY-MM-DD';
      date.min = (product.metadata.temporal_start || '').slice(0, monthly ? 7 : 10);
      date.max = (product.metadata.temporal_end || '').slice(0, monthly ? 7 : 10);
      date.value = date.max;
    }
    $('#era5-type-field').classList.toggle('hidden', !schema.inputs.product_type);
    $('#era5-time-field').classList.toggle('hidden', !schema.inputs.time);
    $('#era5-time').required = Boolean(schema.inputs.time);
    $('#era5-area').disabled = !schema.inputs.area;
    $('#era5-job-panel').classList.toggle('hidden', cams);
    if (state.era5.dailyProfile?.variables) {
      const daily = reanalysisDaily(product);
      $('#era5-advanced').classList.toggle('hidden', daily);
      $('#era5-job-panel').classList.toggle('hidden', cams || daily);
      const date = $('#era5-date');
      const years = [];
      for (let year = Number(date.max.slice(0, 4)); year >= Math.max(1940, Number(date.min.slice(0, 4))); year--) {
        years.push(new Option(String(year), String(year)));
      }
      $('#era5-order-year').replaceChildren(new Option('自选日期', ''), ...years);
      updateERA5Choices('time');
    }
    $('#era5-status').textContent = '';
    setReanalysisSubmitState();
    if (!cams) $('#era5-job-id').value ||= localStorage.getItem('satellite-data-era5-job') || '';
  } catch (error) {
    if (seq === state.era5.seq) $('#era5-status').textContent = error.message;
  }
}

function selectedValues(node) { return [...node.selectedOptions].map(option => option.value); }

function reanalysisDate(value, monthly) {
  if (!(monthly ? /^\d{4}-\d{2}$/ : /^\d{4}-\d{2}-\d{2}$/).test(value)) return null;
  const [year, month, day = 1] = value.split('-').map(Number);
  const date = new Date(Date.UTC(year, month - 1, day));
  if (!Number.isFinite(date.getTime()) || date.toISOString().slice(0, monthly ? 7 : 10) !== value) return null;
  return date;
}

async function submitERA5(event) {
  event.preventDefault();
  const {selected: product, schema, seq, submitting} = state.era5;
  if (!product || !schema || submitting) return;
  const raw = event.submitter?.value === 'raw' && !isCAMS(product);
  const daily = !raw && reanalysisDaily(product);
  const monthly = product.cadence === 'monthly';
  const startField = $('#era5-date');
  const endField = raw ? startField : $('#era5-end');
  const first = reanalysisDate(startField.value, monthly);
  const last = reanalysisDate(endField.value, monthly);
  for (const [field, date] of [[startField, first], [endField, last]]) {
    const invalid = !date || (field.min && field.value < field.min) || (field.max && field.value > field.max);
    if (!invalid) continue;
    field.setAttribute('aria-invalid', 'true');
    field.focus();
    $('#era5-status').textContent = monthly ? '请选择可用月份，格式为 YYYY-MM' : '请选择可用数据日期';
    return;
  }
  if (last < first) {
    endField.setAttribute('aria-invalid', 'true');
    endField.focus();
    $('#era5-status').textContent = '末日期须等于或晚于起始日期';
    return;
  }
  const end = new Date(last);
  if (monthly) end.setUTCMonth(end.getUTCMonth() + 1);
  else end.setUTCDate(end.getUTCDate() + 1);
  const count = monthly ? (last.getUTCFullYear() - first.getUTCFullYear()) * 12 + last.getUTCMonth() - first.getUTCMonth() + 1 :
    (end - first) / 86400000;
  const inputs = {variable: selectedValues($('#era5-variables'))};
  if (schema.inputs.time) inputs.time = selectedValues($('#era5-time'));
  const vertical = reanalysisLevelKey(schema);
  if (vertical !== 'single') inputs[vertical] = selectedValues($('#era5-pressure'));
  if (schema.inputs.product_type) inputs.product_type = [$('#era5-type').value];
  if (schema.inputs.data_format) inputs.data_format = $('#era5-format').value;
  if (schema.inputs.download_format) inputs.download_format = 'unarchived';
  if (schema.inputs.area && !daily) {
    inputs.area = ['north', 'west', 'south', 'east'].map(key => Number($('#era5-' + key).value));
    if (inputs.area[0] < inputs.area[2] || inputs.area[1] > inputs.area[3]) {
      $('#era5-status').textContent = '区域边界无效';
      return;
    }
  }
  if (daily) {
    inputs.archive_daily = true;
    inputs.area = [90, -180, -90, 179.75];
    inputs.data_format = 'grib';
    inputs.product_type = ['reanalysis'];
  }
  if (!inputs.variable.length || (schema.inputs.time && !inputs.time.length) || (vertical !== 'single' && !inputs[vertical].length)) {
    $('#era5-status').textContent = '请选择变量、时次和所需层次';
    $('#era5-variable-search').focus();
    return;
  }
  const from = first.toISOString().slice(0, 10);
  if (raw) {
    const values = from.split('-');
    for (const [i, key] of ['year', 'month', 'day'].entries()) {
      if (schema.inputs[key]) inputs[key] = schema.inputs[key]?.schema?.type === 'string' ? values[i] : [values[i]];
    }
  }

  state.era5.submitting = true;
  setReanalysisSubmitState();
  try {
    const dates = startField.value === endField.value ? startField.value : `${startField.value} 至 ${endField.value}`;
    if (!await confirmERA5Order(product, inputs, dates, count, raw) || seq !== state.era5.seq) return;
    $('#era5-status').textContent = '提交中…';
    const endpoint = raw ? '/api/v1/era5/requests' : '/api/v1/downloads';
    const body = raw ? {collection: product.id, inputs} :
      {collection: product.id, start: from, end: end.toISOString().slice(0, 10), inputs};
    const result = await json(endpoint, {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body)});
    if (raw) localStorage.setItem('satellite-data-era5-job', result.jobID);
    if (seq !== state.era5.seq) return;
    if (raw) {
      $('#era5-result').classList.add('hidden');
      $('#era5-job-id').value = result.jobID;
      $('#era5-status').textContent = `CDS ${result.status} · ${result.jobID}`;
    } else {
      const id = result.download?.id ?? result.task_id;
      $('#era5-status').textContent = result.created ? `已提交归档订单 #${id}` : `已有归档订单 #${id}`;
    }
    $('#era5-order-link').classList.remove('hidden');
  } catch (error) {
    if (seq !== state.era5.seq) return;
    $('#era5-status').textContent = raw && error.status === 401 ? '需要管理员登录' : error.message;
  } finally {
    state.era5.submitting = false;
    setReanalysisSubmitState();
  }
}

function confirmERA5Order(product, inputs, dates, count, raw) {
  const resolution = Number.parseFloat(product.resolution || product.metadata?.spatial_resolution);
  const [north, west, south, east] = inputs.area || [90, -180, -90, 180];
  const gridPoints = (Math.floor((north - south) / resolution + 1e-8) + 1) *
    Math.min(Math.round(360 / resolution), Math.floor((east - west) / resolution + 1e-8) + 1);
  const levels = inputs.pressure_level || inputs.model_level;
  const members = inputs.product_type?.[0]?.includes('ensemble_members') ? 10 : 1;
  const bytes = gridPoints * inputs.variable.length * (levels?.length || 1) * (inputs.time?.length || 1) * members * count * 4;
  const fields = [
    ['数据集', product.metadata?.title || product.id],
    ['数据日期', dates + ' UTC'],
    ['变量', inputs.variable.join('、')],
    ['气压层', inputs.pressure_level?.join('、')],
    ['模式层', inputs.model_level?.join('、')],
    ['时次', inputs.time?.join('、')],
    ['区域 N/W/S/E', inputs.area?.join(' / ')],
    ['产品类型', inputs.product_type?.join('、')],
    ['格式', inputs.data_format === 'netcdf_zip' ? 'NetCDF（ZIP）' : inputs.data_format],
  ];
  $('#era5-confirm-title').textContent = raw ? '确认 CDS 作业' : '确认归档订单';
  $('#era5-confirm-summary').innerHTML =
    '<p class="download-confirm-estimate">' + (Number.isFinite(bytes) && bytes > 0 ?
      '未压缩参考容量约 ' + formatCapacity(bytes) : '容量暂不可估算') + '</p>' +
    (inputs.archive_daily ? '<p>全球 0.25°，按缺口补齐。GEE 直接写入，CDS 下载 GRIB 后归档为每日 NetCDF。</p>' : '') +
    '<dl class="download-task-summary">' + fields.filter(([, value]) => value)
      .map(([label, value]) => '<div><dt>' + esc(label) + '</dt><dd>' + esc(value) + '</dd></div>').join('') + '</dl>';
  const dialog = $('#era5-confirm');
  dialog.returnValue = '';
  return new Promise(resolve => {
    dialog.addEventListener('close', () => resolve(dialog.returnValue === 'submit'), {once: true});
    dialog.showModal();
  });
}

async function refreshERA5() {
  const id = $('#era5-job-id').value.trim();
  if (!id || state.era5.checking) return;
  const status = $('#era5-job-status');
  const current = () => $('#era5-job-id').value.trim() === id;
  state.era5.checking = true;
  $('#era5-refresh').disabled = true;
  $('#era5-result').classList.add('hidden');
  status.textContent = '读取作业…';
  try {
    const job = await json('/api/v1/era5/requests/' + encodeURIComponent(id));
    if (!current()) return;
    const stage = {accepted: '排队', queued: '排队', running: '处理中', successful: '已生成', failed: '失败'}[job.status] || job.status;
    status.textContent = `CDS ${stage} · ${job.jobID}`;
    localStorage.setItem('satellite-data-era5-job', job.jobID);
    if (job.status === 'successful') {
      const asset = await json('/api/v1/era5/requests/' + encodeURIComponent(id) + '/result');
      if (!current()) return;
      const node = $('#era5-result');
      node.href = asset.url;
      node.textContent = `下载结果 · ${(asset.size / 1048576).toFixed(1)} MiB`;
      node.classList.remove('hidden');
    }
  } catch (error) {
    if (current()) status.textContent = [401, 403].includes(error.status) ? '需要管理员登录' : error.message;
  } finally {
    state.era5.checking = false;
    $('#era5-refresh').disabled = false;
  }
}

async function loadERA5Catalog() {
  const ticket = ++state.era5.catalogSeq;
  $('#era5-status').textContent = '读取目录…';
  try {
    const [catalogs] = await Promise.all([
      Promise.all(['era5', 'cams'].map(source => json('/api/products?source=' + source))),
      loadERA5Profile(),
    ]);
    if (ticket !== state.era5.catalogSeq) return;
    state.era5.catalog = catalogs.flatMap(products => products || []).map(normalizeCatalogProduct);
    const node = $('#era5-dataset');
    const previous = node.value || localStorage.getItem('satellite-data-era5-dataset');
    node.replaceChildren();
    for (const product of state.era5.catalog) {
      const short = {'era5:reanalysis-era5-single-levels': 'ERA5 单层', 'era5:reanalysis-era5-pressure-levels': 'ERA5 等压层'};
      const option = new Option(short[product.product_key] || product.display_name || product.data_type, product.product_key);
      option.title = product.data_type;
      node.add(option);
    }
    restoreSelect(node, previous);
    await selectERA5Dataset();
  } catch (error) { if (ticket === state.era5.catalogSeq) $('#era5-status').textContent = error.message; }
}

async function selectERA5Dataset() {
  const product = state.era5.catalog.find(item => item.product_key === $('#era5-dataset').value);
  const seq = ++state.era5.seq;
  state.era5.schema = null;
  state.era5.selected = product ? {id: product.product_key, cadence: product.cadence, resolution: product.resolution, metadata: product.metadata} : null;
  setReanalysisSubmitState();
  $('#era5-job-panel').classList.toggle('hidden', !product || isCAMS(state.era5.selected));
  $('#era5-order-link').classList.add('hidden');
  $('#era5-result').classList.add('hidden');
  if (!product) { $('#era5-status').textContent = '目录无数据集'; return; }
  localStorage.setItem('satellite-data-era5-dataset', product.product_key);
  await prepareERA5(state.era5.selected, seq);
}

async function loadERA5Profile() {
  state.era5.dailyProfile ||= await json('/api/v1/era5/daily');
  return state.era5.dailyProfile;
}

function era5ArchiveFields() {
  const group = state.era5.archiveGroup;
  return state.era5.dailyProfile.variables.filter(field => group === 'all' || field.pressure === (group === 'pressure'));
}

function renderERA5ArchiveVariables(preferred = $('#era5-archive-variable').value) {
  const node = $('#era5-archive-variable');
  const query = $('#era5-archive-search').value.toLowerCase().trim().replaceAll('_', ' ');
  const matches = era5ArchiveFields().filter(item => matchesReanalysisVariable(item.id, query));
  node.disabled = !matches.length;
  if (!matches.length) {
    node.replaceChildren(new Option('没有匹配的变量', ''));
    return;
  }
  node.replaceChildren(new Option('全部变量', ALL_ERA5_VARIABLES), ...matches.map(item => new Option(reanalysisVariableText(item.id), item.id)));
  if (matches.some(item => item.id === preferred)) node.value = preferred;
  else if (query) node.value = matches[0].id;
}

function era5ArchiveView() {
  const group = state.era5.archiveGroup;
  const id = $('#era5-archive-variable').value;
  const all = id === ALL_ERA5_VARIABLES;
  const fields = era5ArchiveFields().filter(field => all || field.id === id);
  const hasPressureFilter = group === 'pressure' || (!all && fields[0]?.pressure);
  const select = $('#era5-archive-level');
  const {levels} = state.era5.dailyProfile;
  $('#era5-archive-level-field').hidden = !hasPressureFilter;
  if (hasPressureFilter && !select.options.length) {
    select.replaceChildren(new Option(`全部 ${levels.length} 层`, ''), ...levels.map(level => new Option(`${level} hPa`, String(level))));
  }
  const level = hasPressureFilter ? Number(select.value) : 0;
  const variables = fields.map(field => {
    const selected = !field.pressure ? [0] : level ? [level] : levels;
    return {id: field.id, pressure: field.pressure, levels: selected, expected: 24 * selected.length};
  });
  const label = all ? {all: '全部变量', single: '单层', pressure: '气压层'}[group] : reanalysisVariableText(id);
  const query = all ? 'group=' + group : 'variable=' + encodeURIComponent(id);
  return {id, all, level, variables, label: label + (level ? ` · ${level} hPa` : ''), query};
}

async function loadERA5Archive(day) {
  clearTimeout(state.era5.indexRetry);
  const ticket = state.era5.archiveSeq = (state.era5.archiveSeq || 0) + 1;
  const status = $('#era5-archive-status');
  const frame = $('#era5-archive-frame');
  const variable = $('#era5-archive-variable');
  const year = $('#era5-archive-year');
  const search = $('#era5-archive-search');
  state.era5.archiveRequest?.abort();
  state.era5.archiveDetailRequest?.abort();
  state.era5.archiveHourly = null;
  $('#era5-archive-detail').replaceChildren();
  if (variable.disabled) {
    frame.hidden = true;
    year.disabled = true;
    status.textContent = '没有匹配的变量';
    return;
  }
  status.textContent = '读取归档…';
  search.disabled = !state.era5.dailyProfile;
  const request = new AbortController();
  state.era5.archiveRequest = request;
  const id = variable.value || ALL_ERA5_VARIABLES;
  const preferred = Number(day?.slice(0, 4) || state.era5.archiveYearChoice);
  const params = new URLSearchParams({view: 'summary'});
  if (id === ALL_ERA5_VARIABLES) params.set('group', state.era5.archiveGroup);
  else params.set('variable', id);
  if (preferred) params.set('year', preferred);
  const current = new Date().getUTCFullYear();
  const skeletonYear = preferred || Number(year.value) || current - 1;
  frame.style.setProperty('--year-columns', String(yearGridColumns(skeletonYear)));
  configureYearFrame(frame, $('#era5-archive-months'), skeletonYear, false);
  showYearSkeleton($('#era5-archive-days'));
  try {
    const result = await json('/api/v1/era5/daily?' + params, {signal: request.signal});
    if (ticket !== state.era5.archiveSeq || request.signal.aborted) return;
    state.era5.dailyProfile = {variables: result.variables, levels: result.levels};
    search.disabled = false;
    if (!variable.options.length) renderERA5ArchiveVariables();
    const choices = [...new Set([...(result.years || []), current - 1, current - 2, result.year])].sort((a, b) => b - a);
    year.replaceChildren(...choices.map(value => new Option(String(value), String(value))));
    year.value = String(result.year);
    year.disabled = false;
    const days = new Map(Object.entries(result.days));
    renderERA5ArchiveYear({...era5ArchiveView(), year: result.year, days, activity: result.activity, building: result.building}, day);
    if (result.building || result.activity) {
      params.set('year', result.year);
      const active = () => !request.signal.aborted && ticket === state.era5.archiveSeq &&
        location.pathname === '/era5' && state.era5.tab === 'inventory';
      const busy = () => document.hidden || frame.contains(document.activeElement) ||
        $('#era5-archive-detail').contains(document.activeElement);
      const retry = async () => {
        if (!active()) return;
        if (!busy()) {
          try {
            const next = await json('/api/v1/era5/daily?' + params, {signal: request.signal});
            if (!active()) return;
            if (!busy()) {
              const view = state.era5.archiveView;
              state.era5.archiveHourly = null;
              renderERA5ArchiveYear({...view, days: new Map(Object.entries(next.days)),
                activity: next.activity, building: next.building}, view.day);
              if (!next.building && !next.activity) return;
            }
          } catch {
            if (!active()) return;
            status.textContent = '更新失败，保留上次归档状态，稍后重试';
          }
        }
        state.era5.indexRetry = setTimeout(retry, 30000);
      };
      state.era5.indexRetry = setTimeout(retry, 30000);
    }
  } catch (error) {
    if (ticket === state.era5.archiveSeq && !request.signal.aborted) {
      frame.hidden = true;
      status.textContent = error.message;
    }
  }
}

function selectERA5ArchiveGroup(group) {
  if (state.era5.archiveGroup === group) return;
  state.era5.archiveGroup = group;
  for (const button of $('#era5-archive-group').querySelectorAll('button')) {
    const selected = button.dataset.era5ArchiveGroup === group;
    button.classList.toggle('active', selected);
    button.setAttribute('aria-pressed', String(selected));
  }
  $('#era5-archive-search').value = '';
  if (state.era5.dailyProfile) renderERA5ArchiveVariables(ALL_ERA5_VARIABLES);
  $('#era5-archive-level-field').hidden = group !== 'pressure';
  return loadERA5Archive();
}

function selectERA5ArchiveLevel() {
  const archive = state.era5.archiveView;
  if (!archive || $('#era5-archive-days').getAttribute('aria-busy') === 'true') return;
  const view = era5ArchiveView();
  if (view.query !== archive.query) return;
  renderERA5ArchiveYear({...view, year: archive.year, days: archive.days, activity: archive.activity, building: archive.building}, archive.day);
}

function era5ArchiveStatus(present, expected) {
  if (present === expected) return 'complete';
  return present ? 'partial' : 'missing';
}

function era5ArchiveHourCoverage(variable, row, hour) {
  const available = row?.hours[String(hour)] || [];
  return variable.levels.filter(level => available.includes(level));
}

const era5ArchiveLabels = {
  complete: '完整', single_complete: '单层完整', partial: '部分', missing: '无数据',
  processing: '处理中', downloading: '下载中', unknown: '待索引',
};

function era5DayStatus(counts, building) {
  if (counts.every(item => item.present === item.expected)) return 'complete';
  for (const status of ['downloading', 'processing']) {
    if (counts.some(item => item.status === status)) return status;
  }
  const singles = counts.filter(item => !item.pressure);
  if (singles.length && singles.length < counts.length &&
      singles.every(item => item.present === item.expected)) return 'single_complete';
  if (counts.some(item => item.present)) return 'partial';
  return building ? 'unknown' : 'missing';
}

function era5ArchiveCounts(view, day) {
  const entries = view.days.get(day);
  return view.variables.map(variable => {
    const coverage = entries?.[variable.id];
    const present = variable.levels.reduce((sum, level) => sum + (coverage?.levels[level] || 0), 0);
    const hours = variable.levels.length === 1 ? present : coverage?.hours || 0;
    const work = (view.activity?.[day] || []).filter(batch => batch.variable === variable.id &&
      (!view.level || batch.levels?.includes(String(view.level))));
    const status = work.some(batch => batch.status === 'downloading') ? 'downloading' : work[0]?.status;
    const item = {...variable, present, hours, status};
    item.status = era5DayStatus([item], view.building);
    return item;
  });
}

function renderERA5ArchiveYear(view, selectedDay) {
  const grid = $('#era5-archive-days');
  const frame = $('#era5-archive-frame');
  const {year} = view;
  state.era5.archiveView = view;
  $('#era5-single-legend').hidden = !(view.all && state.era5.archiveGroup === 'all');
  frame.style.setProperty('--year-columns', String(yearGridColumns(year)));
  configureYearFrame(frame, $('#era5-archive-months'), year, false);
  const rows = Array.from({length: 7}, () => {
    const row = document.createElement('div');
    row.className = 'era5-archive-row';
    row.setAttribute('role', 'row');
    return row;
  });
  const start = Date.UTC(year, 0, 1);
  const firstWeekday = new Date(start).getUTCDay();
  const dayCount = (Date.UTC(year + 1, 0, 1) - start) / 86400000;
  let firstArchivedDay;
  let archivedDays = 0;
  for (let offset = 0; offset < dayCount; offset++) {
    const day = new Date(start + offset * 86400000).toISOString().slice(0, 10);
    const counts = era5ArchiveCounts(view, day);
    const covered = counts.filter(item => item.present).length;
    const complete = counts.filter(item => item.status === 'complete').length;
    const status = era5DayStatus(counts, view.building);
    if (covered) {
      firstArchivedDay ||= day;
      archivedDays++;
    }
    const coverage = view.all ? `${complete} / ${counts.length} 个变量完整 · ${covered} 个有归档` :
      `${counts[0].hours} / 24 时次` + (counts[0].levels.length > 1 ? ` · ${counts[0].present} / ${counts[0].expected} 时次 × 层` : '');
    const cell = document.createElement('div');
    cell.setAttribute('role', 'gridcell');
    cell.style.gridColumn = String(Math.floor((offset + firstWeekday) / 7) + 1);
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'c ' + status;
    button.dataset.era5Day = day;
    button.tabIndex = -1;
    button.title = `${day} · ${era5ArchiveLabels[status]} · ${coverage}`;
    button.setAttribute('aria-label', button.title);
    button.setAttribute('aria-pressed', 'false');
    cell.append(button);
    rows[(offset + firstWeekday) % 7].append(cell);
  }
  grid.replaceChildren(...rows);
  grid.setAttribute('aria-label', `${year} 年 ERA5 归档 · ${view.label}`);
  finishYearFrame(grid);
  $('#era5-archive-status').textContent = view.building
    ? `正在核对全球归档 · 已确认 ${archivedDays} 天 · UTC`
    : `${archivedDays} / ${dayCount} 天有归档 · UTC`;
  const focusDay = (selectedDay?.startsWith(year + '-') && selectedDay) || firstArchivedDay || `${year}-01-01`;
  grid.querySelector(`[data-era5-day="${focusDay}"]`).tabIndex = 0;
  if ((view.all && firstArchivedDay) || selectedDay) renderERA5ArchiveDay(focusDay);
}

async function renderERA5ArchiveDay(day) {
  const view = state.era5.archiveView;
  view.day = day;
  const detail = $('#era5-archive-detail');
  state.era5.archiveDetailRequest?.abort();
  for (const button of $('#era5-archive-days').querySelectorAll('[data-era5-day]')) {
    const selected = button.dataset.era5Day === day;
    button.setAttribute('aria-pressed', String(selected));
    button.tabIndex = selected ? 0 : -1;
  }
  const counts = era5ArchiveCounts(view, day);
  const title = `${day} · UTC${view.level ? ` · ${view.level} hPa` : ''} · ${era5ArchiveLabels[era5DayStatus(counts, view.building)]}`;
  if (view.all) {
    const unit = counts.some(item => item.levels.length > 1) ? '时次 × 层' : '时次';
    detail.innerHTML = `<header><h2>${esc(title)}</h2></header><table class="era5-archive-variables" aria-label="各变量归档覆盖"><thead><tr><th scope="col">变量</th><th scope="col">归档覆盖（${unit}）</th></tr></thead><tbody>${counts.map(item =>
      `<tr><th scope="row"><button type="button" data-era5-archive-variable="${esc(item.id)}" data-era5-day="${esc(day)}"><i class="c ${item.status}" aria-hidden="true"></i>${esc(reanalysisVariableText(item.id))}</button></th><td>${era5ArchiveLabels[item.status]} · ${item.present} / ${item.expected}</td></tr>`).join('')}</tbody></table>`;
    return;
  }
  const variable = counts[0];
  const cached = state.era5.archiveHourly;
  let row = cached?.id === variable.id && cached.day === day ? cached.row : null;
  if (!row && view.days.get(day)?.[variable.id]) {
    const request = new AbortController();
    state.era5.archiveDetailRequest = request;
    detail.textContent = '读取逐小时明细…';
    try {
      row = await json('/api/v1/era5/daily?' + view.query + '&day=' + day, {signal: request.signal});
      if (request.signal.aborted) return;
      state.era5.archiveHourly = {id: variable.id, day, row};
    } catch (error) {
      if (!request.signal.aborted) detail.textContent = error.message;
      return;
    }
  }
  const levelCount = variable.levels.length;
  const hours = Array.from({length: 24}, (_, hour) => era5ArchiveHourCoverage(variable, row, hour));
  const complete = hours.every(levels => levels.length === levelCount);
  detail.innerHTML = `<header><h2>${esc(title)}</h2>${complete || variable.status === 'unknown' ? '' : `<button type="button" data-era5-extend="${esc(day)}">补齐本日</button>`}</header>` +
    '<div class="era5-archive-hours" role="list" aria-label="逐小时归档时次">' + hours.map((available, hour) => {
      const time = `${String(hour).padStart(2, '0')}:00`;
      const status = !available.length && view.building ? 'unknown' : era5ArchiveStatus(available.length, levelCount);
      const coverage = variable.pressure && available.length ? available.join('、') + ' hPa' : available.length ? '已归档' : era5ArchiveLabels[status];
      const levelLabel = levelCount > 1 ? `<span>${available.length}/${levelCount}</span>` : '';
      return `<div class="era5-archive-hour" role="listitem" aria-label="${time} · ${esc(coverage)}" title="${esc(coverage)}"><i class="day-hour-slot ${status}" aria-hidden="true"></i><span>${time}</span>${levelLabel}</div>`;
    }).join('') + '</div>' + (row?.file ? `<code class="era5-file-path">${esc(row.file)}</code>` : '');
}

async function extendERA5ArchiveDay(day) {
  const {id, level} = state.era5.archiveView;
  const field = state.era5.dailyProfile.variables.find(item => item.id === id);
  if (!field) return;
  const collection = field.pressure ? 'era5:reanalysis-era5-pressure-levels' : 'era5:reanalysis-era5-single-levels';
  await selectERA5Tab('download');
  if ($('#era5-dataset').value !== collection) {
    $('#era5-dataset').value = collection;
    await selectERA5Dataset();
  }
  for (const option of $('#era5-variables').options) option.selected = option.value === id;
  if (level) {
    for (const option of $('#era5-pressure').options) option.selected = Number(option.value) === level;
    updateERA5Choices('pressure');
  }
  for (const id of ['#era5-date', '#era5-end']) $(id).value = day;
  updateERA5Choices('variables');
  $('#era5-submit').focus();
}

async function loadERA5Inventory() {
  const ticket = ++state.era5.inventorySeq;
  $('#era5-inventory-status').textContent = '读取库存…';
  try {
    const [payload, module] = await Promise.all([json('/api/v1/reanalysis/inventory?view=summary'), import('/era5-inventory.js?v=4')]);
    if (ticket !== state.era5.inventorySeq) return;
    state.era5.inventory = payload;
    module.initialize(payload, json);
  } catch (error) { if (ticket === state.era5.inventorySeq) $('#era5-inventory-status').textContent = error.message; }
}

function selectERA5Tab(tab) {
  state.era5.tab = tab;
  stopERA5Monitor();
  if (tab !== 'inventory') {
    state.era5.archiveRequest?.abort();
    state.era5.archiveDetailRequest?.abort();
  }
  const params = new URLSearchParams(location.search);
  if (location.pathname === '/era5') {
    if (tab === 'inventory') params.delete('tab');
    else params.set('tab', tab);
    const search = params.size ? '?' + params.toString() : '';
    if (search !== (location.search || '')) history.replaceState(history.state, '', location.pathname + search + (location.hash || ''));
  }
  document.querySelectorAll('[data-era5-tab]').forEach(node => {
    const selected = node.dataset.era5Tab === tab;
    node.classList.toggle('active', selected);
    node.setAttribute('aria-selected', String(selected));
    node.tabIndex = selected ? 0 : -1;
    $('#' + node.getAttribute('aria-controls')).classList.toggle('hidden', !selected);
  });
  if (tab === 'inventory') return loadERA5Archive();
  if (tab === 'download') return loadERA5Catalog();
  const input = $('#era5-job-id');
  const job = params.get('job');
  if (job && /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(job)) {
    const lookup = $('#era5-job-lookup');
    if (input.value !== job || !lookup.open) {
      input.value = job;
      lookup.open = true;
      refreshERA5();
    }
  } else if (!input.value) {
    input.value = localStorage.getItem('satellite-data-era5-job') || '';
  }
  return loadERA5Activity();
}

function stopERA5Monitor() {
  clearTimeout(state.era5.monitorTimer);
  state.era5.monitorRequest?.abort();
  state.era5.monitorRequest = null;
}

async function loadERA5Activity() {
  const request = new AbortController();
  state.era5.monitorRequest = request;
  try {
    const payload = await json('/api/v1/reanalysis/activity?page=' + state.era5.orderPage, {signal: request.signal});
    if (request.signal.aborted) return;
    if (state.era5.orderPage > Math.max(1, payload.pages)) {
      state.era5.orderPage = Math.max(1, payload.pages);
      return loadERA5Activity();
    }
    renderERA5Activity(payload);
    $('#era5-monitor-status').textContent = '';
  } catch (error) {
    if (request.signal.aborted) return;
    $('#era5-monitor-status').textContent = error.message;
  } finally {
    if (!request.signal.aborted && state.era5.monitorRequest === request) {
      state.era5.monitorTimer = setTimeout(loadERA5Activity, 4000);
    }
  }
}

function changeReanalysisOrderPage(page) {
  stopERA5Monitor();
  state.era5.orderPage = page;
  return loadERA5Activity();
}

const era5Stages = {
  pending: '等待调度', gee_pending: '等待 GEE', cds_wait: '等待 CDS 名额', discovering: '检查归档', retry_wait: '等待重试',
  submitting: '提交 CDS', submitted: '已提交 CDS', upstream_queued: 'CDS 排队',
  upstream_running: 'CDS 处理中', result_ready: '准备下载', transfer_queued: '下载排队',
  waiting_auth: '等待授权', downloading: '下载中', transferring: '等待传输完成',
  verifying: '校验中', archiving: '写入归档', done: '已完成', failed: '失败',
  cancelled: '已取消', canceled: '已取消',
};

const reanalysisProductLabels = {
  'era5:reanalysis-era5-single-levels': 'ERA5 单层',
  'era5:reanalysis-era5-pressure-levels': 'ERA5 气压层',
  'era5:reanalysis-era5-single-levels-monthly-means': 'ERA5 单层月平均',
  'era5:reanalysis-era5-pressure-levels-monthly-means': 'ERA5 气压层月平均',
  'era5:reanalysis-era5-land': 'ERA5-Land 逐小时',
  'era5:reanalysis-era5-land-monthly-means': 'ERA5-Land 月平均',
  'cams:cams-global-reanalysis-eac4': 'CAMS EAC4',
};

function era5OrderRange(startAt, endAt, shortYear = false) {
  const start = (startAt || '').slice(0, 10);
  const endTime = Date.parse(endAt);
  const end = Number.isFinite(endTime) ? new Date(endTime - 86400000).toISOString().slice(0, 10) : start;
  if (shortYear && start.endsWith('-01-01') && end === start.slice(0, 4) + '-12-31') return start.slice(0, 4) + ' 年';
  return start === end ? start : start + ' 至 ' + end;
}

function reanalysisTransferStatus(provider) {
  if (!provider?.enabled) return provider ? '下载已停用' : '下载状态暂不可用';
  const states = provider.states || {};
  const queued = (states.queued || 0) + (states.retry_wait || 0);
  const verifying = (states.verifying || 0) + (states.verify_wait || 0) + (states.promoting || 0);
  return `<p><strong>${downloadRate(provider.bytes_per_second)}</strong> · ${provider.active_transfers} 个文件下载中</p>
    <p>${queued} 个传输排队 · ${verifying} 个待校验或校验中</p>`;
}

async function saveERA5CDSQueueLimit(event) {
  event.preventDefault();
  const form = event.currentTarget;
  const input = $('#era5-cds-queue-limit');
  const status = $('#era5-cds-limit-status');
  const submit = form.querySelector('button');
  if (submit.disabled) return;
  submit.disabled = input.disabled = true;
  status.textContent = '保存中…';
  try {
    const limits = await json('/api/v1/era5/cds-limits', {
      method: 'PUT',
      headers: {'Content-Type': 'application/json'},
      body: JSON.stringify({queue_limit: input.valueAsNumber}),
    });
    input.value = input.defaultValue = limits.queue_limit;
    status.textContent = `已生效 · 官方在途上限 ${limits.upstream_limit} 批`;
    if (state.era5.monitorRequest) {
      stopERA5Monitor();
      loadERA5Activity();
    }
  } catch (error) {
    status.textContent = error.message;
  } finally {
    submit.disabled = input.disabled = false;
  }
}

function renderERA5Activity({orders = [], gee = [], cds, ads, pipeline, page = 1, pages = 1}) {
  const now = Date.now();
  const earthEngine = gee.map(batch => {
    const rate = batch.bytes / Math.max(1, (now - Date.parse(batch.started_at)) / 1000);
    const activity = batch.stage === 'archiving' ? '写入归档' : `${batch.active} 个请求进行中 · 本批平均 ${downloadRate(rate)}`;
    const failed = batch.failed ? ` · ${batch.failed} 个待回退` : '';
    return `<p><strong>${esc(batch.variable)} · ${esc(batch.day)}</strong></p><p>${esc(activity)} · 已取回 ${batch.received} / ${batch.hours} 时次${failed}</p>`;
  }).join('');
  const stages = pipeline ? [
    ['待查重', pipeline.dedup, '单'], ['待提交', pipeline.submit, '批'], ['CDS 准备', pipeline.preparing, '批'],
    ['已就绪', pipeline.ready, '批'], ['待下载', pipeline.transfer + pipeline.gee, '批'],
    ['下载与归档', pipeline.downloading + pipeline.archiving, '批'],
  ] : [];
  const queueLimit = pipeline?.cds_queue_limit;
  const pipelineSummary = pipeline ? `<p>GEE <strong>${pipeline.gee_in_flight} / ${pipeline.gee_limit}</strong> 批在途 · CDS <strong>${pipeline.cds_in_flight} / ${pipeline.cds_limit}</strong> 批在途${queueLimit ? ` · 官方排队 <strong>${pipeline.cds_queued} / ${queueLimit}</strong> 批` : ''}</p>
    <p>${stages.map(([label, count, unit]) => `${label} ${count} ${unit}`).join(' · ')}${pipeline.cds_waiting ? ` · 等待 CDS 名额 ${pipeline.cds_waiting} 批` : ''}</p>` : '';
  if (queueLimit && state.access.user?.role === 'admin') {
    const input = $('#era5-cds-queue-limit');
    if (!input.disabled && document.activeElement !== input && input.value === input.defaultValue) {
      input.value = input.defaultValue = queueLimit;
    }
    if (!input.disabled) $('#era5-cds-limits button').disabled = false;
  }
  $('#reanalysis-ads-provider').hidden = !ads;
  const queue = orders.map(order => {
    const batch = gee.find(item => item.order_id === order.id);
    const stage = batch?.stage || order.stage;
    const service = order.collection?.startsWith('cams:') ? 'ADS' : 'CDS';
    const label = batch && stage === 'downloading' ? 'GEE 取数中' : (era5Stages[stage] || '处理中').replace('CDS', service);
    const variableName = id => state.era5.dailyProfile?.variables?.find(item => item.id === id)?.code || id.replaceAll('_', ' ');
    const variables = batch?.variable || (order.variables || []).slice(0, 3).map(variableName).join('、');
    const more = !batch && order.variables?.length > 3 ? ` 等 ${order.variables.length} 个` : '';
    const day = batch?.day || (order.part_start || order.cursor || '').slice(0, 10);
    const range = era5OrderRange(order.start || day, order.end, true);
    const coverage = order.files_done ? ` · 已归档 ${order.files_done} 个${order.daily ? '日' : ''}文件` : '';
    const position = order.daily && ['discovering', 'upstream_queued', 'upstream_running', 'downloading', 'archiving'].includes(stage) && day !== range ? ` · ${day}` : '';
    const name = order.collection ? reanalysisProductLabels[order.collection] || order.collection : '';
    return `<li><button type="button" class="era5-queue-order" data-era5-order="${order.id}" aria-haspopup="dialog">
      <span><span class="era5-order-chevron" aria-hidden="true">›</span><strong>#${order.id}</strong> ${esc([name, variables + more].filter(Boolean).join(' · '))}</span>
      <span class="era5-queue-progress">${esc(range + position + coverage)}</span>
      <span class="era5-queue-stage" data-stage="${esc(stage)}">${label}</span></button></li>`;
  }).join('');
  for (const [id, content] of [
    ['era5-pipeline', pipelineSummary],
    ['era5-gee-transfer', earthEngine || '暂无活动传输'],
    ['era5-cds-transfer', reanalysisTransferStatus(cds)],
    ['reanalysis-ads-transfer', ads ? reanalysisTransferStatus(ads) : ''],
    ['era5-queue', queue || '<li class="era5-queue-empty">暂无再分析下载任务</li>'],
  ]) {
    const node = $('#' + id);
    if (id === 'era5-queue' && ($('#era5-order-dialog').open || node.contains(document.activeElement))) continue;
    if (node.innerHTML !== content) node.innerHTML = content;
  }
  $('#reanalysis-pages').hidden = pages <= 1;
  $('#reanalysis-page-current').textContent = `第 ${page} / ${pages} 页`;
  $('#reanalysis-page-prev').disabled = page <= 1;
  $('#reanalysis-page-next').disabled = page >= pages;
}

async function openERA5Order(id, stage) {
  const dialog = $('#era5-order-dialog');
  const status = $('#era5-order-detail-status');
  const panel = $('#era5-order-detail');
  $('#era5-order-title').textContent = `订单 #${id}`;
  panel.replaceChildren();
  $('#era5-order-batches').replaceChildren();
  status.textContent = '读取订单…';
  dialog.showModal();
  const request = new AbortController();
  dialog.addEventListener('close', () => request.abort(), {once: true});
  try {
    const {download, inputs, part, parts = [], batch_summary: summary} = await json('/api/v1/downloads/' + encodeURIComponent(id) + '?details=1', {signal: request.signal});
    if (request.signal.aborted) return;
    const service = download.collection_id.startsWith('cams:') ? 'ADS' : 'CDS';
    const times = [].concat(inputs?.time || []);
    const fields = [
      ['数据集', reanalysisProductLabels[download.collection_id] || download.collection_id],
      [summary ? '归档范围' : '日期', era5OrderRange(download.start, download.end) + ' UTC'],
      ['变量', inputs?.variable?.map(reanalysisVariableText).join('、')],
      ['时次', times.length ? (times.length === 24 ? '00:00 至 23:00（逐小时）' : times.join('、')) + ' UTC' : ''],
      ['压力层', inputs?.pressure_level?.length ? inputs.pressure_level.join('、') + ' hPa' : ''],
      ['模式层', inputs?.model_level?.join('、')],
      ['提交时间', downloadTimestamp(download.requested_at, 'UTC')],
      ['状态', stage || (era5Stages[part?.stage || download.state] || '处理中').replace('CDS', service)],
      [inputs?.archive_daily ? '日文件' : '文件', `已完成 ${download.files_done} 个`],
      [service + ' 批次', part ? [part.variable?.map(reanalysisVariableText).join('、'), era5OrderRange(part.start, part.end)].filter(Boolean).join(' · ') : ''],
      [service + ' 编号', part?.job_id],
      ['最近错误', download.last_error],
    ];
    panel.innerHTML = fields.filter(([, value]) => value).map(([label, value]) =>
      '<div><dt>' + esc(label) + '</dt><dd>' + esc(value) + '</dd></div>').join('');
    if (summary) {
      const section = document.createElement('section');
      section.className = 'era5-batch-detail';
      const title = document.createElement('h3');
      title.textContent = '拆分批次';
      const counts = document.createElement('p');
      const pendingRange = Date.parse(summary.planned_until) < Date.parse(download.end) ?
        ' · 待规划 ' + era5OrderRange(summary.planned_until, download.end) : ' · 规划完成';
      const waiting = summary.waiting ? ` · ${summary.waiting} 批等待 CDS 名额` : '';
      counts.textContent = `${summary.active} 批在途 · ${summary.done} 批已归档 · ${summary.failed} 批失败${waiting}${pendingRange}`;
      section.append(title, counts);
      if (parts.length) {
        const list = document.createElement('ul');
        for (const batch of parts) {
          const item = document.createElement('li');
          const name = document.createElement('strong');
          name.textContent = [batch.variable?.map(reanalysisVariableText).join('、'), era5OrderRange(batch.start, batch.end)].filter(Boolean).join(' · ');
          const scope = document.createElement('span');
          const hours = [].concat(batch.time || []);
          const levels = [].concat(batch.pressure_level || []);
          const hourLabel = hours.length === 24 ? '24 个 UTC 时次' : hours.length ? `${hours.length} 个 UTC 时次（${hours.join('、')}）` : '';
          scope.textContent = [hourLabel, levels.length ? `${levels.length} 层` : '',
            era5Stages[batch.stage] || '处理中'].filter(Boolean).join(' · ');
          item.append(name, scope);
          if (batch.job_id || batch.last_error) {
            const detail = document.createElement('span');
            detail.textContent = [batch.job_id && 'CDS ' + batch.job_id, batch.last_error].filter(Boolean).join(' · ');
            item.append(detail);
          }
          list.append(item);
        }
        section.append(list);
      }
      const batchPanel = $('#era5-order-batches');
      batchPanel.append(section);
    }
    status.textContent = '';
  } catch (error) {
    if (!request.signal.aborted) status.textContent = error.message;
  }
}

async function loadEncyclopedia() {
  const ticket = ++state.encyclopedia.loading;
  $('#catalog-status').textContent = '读取目录…';
  try {
    const modulePromise = state.encyclopedia.module || (state.encyclopedia.module = import('/catalog.js?v=46'));
    const [products, module] = await Promise.all([
      streamNDJSON('/api/products?stream=1'),
      modulePromise,
    ]);
    if (ticket !== state.encyclopedia.loading) return;
    state.encyclopedia.catalog = (products || []).filter(product => !onDemandSource(product.source_id)).map(normalizeCatalogProduct);
    module.initialize(state.encyclopedia.catalog);
    $('#catalog-status').textContent = '';
  } catch (error) { if (ticket === state.encyclopedia.loading) $('#catalog-status').textContent = error.message; }
}

function yearGridColumns(year) {
  const start = new Date(Date.UTC(year, 0, 1));
  const days = (Date.UTC(year + 1, 0, 1) - start.getTime()) / 86400000;
  return Math.ceil((start.getUTCDay() + days) / 7);
}

function fitYearCalendar() {
  const columns = yearGridColumns(Number(yearEl.value || defaultYear()));
  const layout = $('#year-layout');
  layout.style.setProperty('--year-columns', String(columns));
  if (globalThis.CSS?.supports('width', '1cqi')) return;
  const width = $('.calendar-wrap').clientWidth;
  if (!(width > 0)) return;
  // Keep square cells and the original 4:1 cell/gap ratio. Narrow screens scroll.
  const cell = Math.max(12, width / (columns + (columns - 1) / 4));
  layout.style.setProperty('--cell', cell.toFixed(4) + 'px');
  layout.style.setProperty('--gap', (cell / 4).toFixed(4) + 'px');
}

function configureYearFrame(frame, months, year, banded) {
  frame.hidden = false;
  frame.classList.toggle('year-calendar-compact', !banded);
  if (banded || months.dataset.year === String(year)) return;

  const start = Date.UTC(year, 0, 1);
  const firstWeekday = new Date(start).getUTCDay();
  const labels = document.createDocumentFragment();
  for (let month = 0; month < 12; month++) {
    const days = (Date.UTC(year, month, 1) - start) / 86400000;
    const label = document.createElement('span');
    label.style.gridColumn = String(Math.floor((firstWeekday + days) / 7) + 1);
    label.textContent = `${month + 1}月`;
    labels.append(label);
  }
  months.replaceChildren(labels);
  months.dataset.year = String(year);
}

function renderCalendar(waiting = false) {
  const products = selectedCalendarProducts();
  const multiple = products.length > 1;
  const year = Number(yearEl.value || defaultYear());
  const heading = $('#year-product-heading');
  heading.textContent = multiple ? calendarProductLabel(state.selected) : '';
  yearBaselineEl?.replaceChildren(...(state.selected && hasCalendarRevision(state.selected)
    ? [calendarRevisionControl(state.selected, updateCalendarRevision)] : []));
  if (state.selected) prepareYearMetrics(yearMetricsEl, state.selected, year);
  const calendars = $('#satellite-year-calendars');
  calendars.replaceChildren();
  fitYearCalendar();
  const banded = state.coverage.supported || bandCoverageSupported(state.selected);
  configureYearFrame(yearFrameEl, yearMonthsEl, year, banded);
  if (waiting) showYearSkeleton(gridEl);
  if (state.coverage.supported) {
    if (!waiting) renderCoverageYear();
    return;
  }
  gridEl.classList.remove('coverage-year');
  if (!waiting) renderYearGrid(gridEl, state.dayState, year, day => queryCalendarDay(state.selected, day), false, state.selected);
  for (const product of products.slice(1)) {
    const entry = state.satelliteYears.get(product.id);
    const {section, title, grid, metrics} = createCalendarPanel(product, year);
    if (waiting) showYearSkeleton(grid);
    else renderYearGrid(grid, entry?.days || new Map(), year, day => queryCalendarDay(product, day), false, product);
    if (entry) {
      Object.assign(entry, {grid, heading: title, metrics});
      if (entry.ready) renderYearCoverage(metrics, entry.days);
    }
    calendars.append(section);
  }
  if (!waiting) renderProductCoverageViz();
}

function createCalendarPanel(product, year, interactive = false) {
  const section = document.createElement('section');
  section.className = 'satellite-year-calendar';
  section.dataset.product = product.id;
  const title = document.createElement(interactive ? 'button' : 'div');
  title.className = 'year-product-heading';
  if (interactive) {
    title.type = 'button';
    title.addEventListener('click', () => selectCalendarProduct(product));
  }
  title.title = title.textContent = calendarProductLabel(product);
  const header = document.createElement('div');
  header.className = 'year-product-header';
  const metrics = document.createElement('div');
  metrics.className = 'year-product-metrics';
  prepareYearMetrics(metrics, product, year);
  header.append(title, metrics);
  if (hasCalendarRevision(product)) header.append(calendarRevisionControl(product, updateCalendarRevision));
  const frame = document.createElement('div');
  frame.className = 'year-calendar';
  const banded = bandCoverageSupported(product);
  const wrap = document.createElement('div');
  wrap.className = 'calendar-wrap';
  let months;
  if (banded) {
    const axis = document.createElement('div');
    axis.className = 'calendar-axis';
    axis.setAttribute('aria-hidden', 'true');
    for (const text of ['日', '一', '二', '三', '四', '五', '六']) {
      const label = document.createElement('span');
      label.textContent = text;
      axis.append(label);
    }
    frame.append(axis);
  } else {
    months = document.createElement('div');
    months.className = 'calendar-months';
    months.setAttribute('aria-hidden', 'true');
    wrap.append(months);
  }
  const grid = document.createElement('div');
  grid.className = 'year-grid';
  grid.setAttribute('aria-label', title.textContent + ' 年度数据日历');
  wrap.append(grid);
  frame.append(wrap);
  configureYearFrame(frame, months, year, banded);
  section.append(header, frame);
  return {section, title, grid, metrics};
}

function calendarBaseStatus(item) {
  const status = item?.status || 'unknown';
  return item?.indexing && status === 'missing' && !item.official_count ? 'unknown' : status;
}

function archiveRangeStatus(product, day) {
  if (product?.source_id !== 'earthcare') return '';
  const metadata = product.metadata || {};
  if (metadata.local_covered === false) return 'outside';
  if ((metadata.first_day && day < metadata.first_day) || (metadata.last_day && day > metadata.last_day)) return 'outside';
  return '';
}

function showYearSkeleton(grid) {
  grid.style.visibility = '';
  yearGrids.delete(grid);
  delete grid.dataset.overviewKey;
  grid.classList.remove('calendar-overview-grid', 'calendar-ready', 'coverage-year');
  grid.classList.add('placeholder-grid');
  grid.replaceChildren();
  grid.setAttribute('aria-busy', 'true');
}

function finishYearFrame(grid) {
  grid.style.visibility = '';
  if (grid.classList.contains('placeholder-grid')) {
    grid.classList.remove('placeholder-grid');
    grid.classList.add('calendar-ready');
  }
  grid.setAttribute('aria-busy', 'false');
}

function createCalendarCell(day) {
  const cell = document.createElement('i');
  cell.dataset.day = day;
  cell.tabIndex = 0;
  cell.setAttribute('role', 'button');
  return cell;
}

function stopCalendarOverviewRequest() {
  const overview = state.calendarOverview;
  overview.request?.controller.abort();
  overview.request = null;
}

function resumeCalendar() {
  if (document.hidden || !$('#calendar-view').classList.contains('active') || state.catalogRequest) return;
  if (!state.calendarHydrated && state.sources.length) return loadCatalog();
  if (allCalendarProducts()) return loadCalendarOverview(false, true);
  if (state.selected) return loadYear(true);
}

let calendarStreamVerified = false;
function calendarStreamURL() {
  return typeof EventSource !== 'undefined' && gridEl.dataset.stream;
}

// A cursor belongs to the exact mounted selection. Advance it only after
// applying the entire event, including removals from every satellite.
function watchCalendar(params, owner, refresh, apply) {
  if (document.hidden || !$('#calendar-view').classList.contains('active')) return;
  const query = new URLSearchParams(params);
  const key = query.toString();
  if (!refresh && state.indexStream && state.indexStreamKey === key) return;
  stopIndexStream();
  if (refresh) query.set('refresh', '1');
  else if (owner.liveKey === key && owner.cursor) query.set('cursor', owner.cursor);
  const stream = new EventSource(calendarStreamURL() + '?' + query);
  state.indexStream = stream;
  state.indexStreamKey = key;
  const current = () => state.indexStream === stream;
  const unavailable = () => {
    if (!current()) return;
    stopIndexStream();
    renderCalendarFailure('年历服务暂时不可用', () => loadYear(true, false));
  };
  const fallback = () => {
    if (!current()) return;
    stopIndexStream();
    if (!calendarStreamVerified && !owner.cursor) {
      delete gridEl.dataset.stream;
      loadYear(true, true);
      return;
    }
    renderCalendarFailure('实时年历连接已断开', () => loadYear(true, false));
  };
  stream.addEventListener('calendar', event => {
    if (!current()) return;
    try {
      calendarStreamVerified = true;
      apply(JSON.parse(event.data), event.lastEventId);
      owner.liveKey = key;
      if (event.lastEventId) owner.cursor = event.lastEventId;
    } catch { fallback(); }
  });
  stream.addEventListener('unavailable', unavailable);
  stream.addEventListener('error', () => {
    if (!current()) return;
    if (owner === state.mainYear) {
      state.indexConnection = 'reconnecting';
      renderArchiveIndex();
    }
    if (stream.readyState === 2) fallback();
  });
  if (owner === state.mainYear) attachArchiveStream(stream, current, owner.product.id, Number(yearEl.value), true);
}

function overviewStreamParams(sources, year, earthcare) {
  const params = new URLSearchParams({sources: sources.join(','), year});
  if (!earthcare) return params;
  params.set('detail', '1');
  const versionScoped = versionEl.value
    ? state.collections.filter(item => productVersion(item) === versionEl.value)
    : state.collections;
  const only = calendarVisibleCollections(versionScoped)
    .filter(hasCalendarRevision)
    .map(item => item.id)
    .sort()
    .slice(0, 32);
  for (const id of only) params.append('only', id);
  const revEntries = [];
  for (const product of state.collections) {
    const codes = calendarRevisionOptions(product);
    const saved = state.calendarRevisions.get(product.id + '|' + year);
    if (saved && codes.includes(saved) && saved !== codes.join(',')) revEntries.push([product.id, saved]);
  }
  revEntries.sort(([a], [b]) => a.localeCompare(b));
  for (const [id, rev] of revEntries) params.append('rev', id + '=' + rev);
  return params;
}

function watchOverview(key, filter, year, candidates, refresh) {
  const overview = state.calendarOverview;
  const sources = familySources(sourceEl.value).map(item => item.id);
  if (!sources.length) { stopIndexStream(); return finishCalendarOverview(); }
  const earthcare = sourceEl.value === 'earthcare';
  const params = overviewStreamParams(sources, year, earthcare);
  const streamKey = params.toString();
  const productsMap = new Map(candidates.map(p => [p.id, p]));
  const mounted = overview.key === key && overview.filter === filter && gridEl.dataset.overviewKey === key;
  if (!refresh && mounted && overview.liveKey === streamKey) {
    overview.products = productsMap;
  } else if (!refresh && mounted && overview.liveKey !== streamKey) {
    overview.products = productsMap;
    if (overview.cache.has(streamKey)) {
      const cached = overview.cache.get(streamKey);
      overview.liveKey = streamKey;
      overview.cursor = cached.cursor;
      overview.rows = cached.rows;
      for (const row of cached.rows) {
        const panel = overview.panels.get(row.product);
        const product = productsMap.get(row.product);
        if (!panel || !product) continue;
        panel.row = row;
        if (earthcare) {
          if (row.daysMap) {
            renderYearGrid(panel.grid, row.daysMap, year, day => queryCalendarDay(product, day), false, product);
            renderYearCoverage(panel.metrics, row.daysMap);
            panel.grid.setAttribute('aria-busy', 'false');
          } else if (row.spans?.length) {
            renderYearCoverage(panel.metrics, row.spans);
            renderOverviewGrid(panel.grid, year, row.spans, product);
          }
        } else if (row.spans) {
          renderYearCoverage(panel.metrics, row.spans);
          if (!panel.grid.classList.contains('placeholder-grid')) renderOverviewGrid(panel.grid, year, row.spans, product);
        }
        if (row.capacity) applyYearCapacity(panel.metrics, row.capacity);
      }
      finishCalendarOverview();
    } else {
      overview.liveKey = '';
      overview.cursor = '';
    }
  } else if (!refresh && overview.key === key && overview.liveKey === streamKey && overview.cursor) {
    overview.filter = filter;
    overview.products = productsMap;
    resetOverviewFrames(key, year);
    renderOverviewBatch(overview.rows, year);
    finishCalendarOverview();
  } else if (!refresh && overview.cache.has(streamKey)) {
    const cached = overview.cache.get(streamKey);
    stopCalendarOverviewRequest();
    Object.assign(overview, {key, filter, liveKey: streamKey, cursor: cached.cursor, rows: cached.rows, products: productsMap});
    resetOverviewFrames(key, year);
    renderOverviewBatch(overview.rows, year);
    finishCalendarOverview();
  } else {
    stopIndexStream();
    stopCalendarOverviewRequest();
    if (refresh) overview.cache.delete(streamKey);
    Object.assign(overview, {key, filter, liveKey: '', cursor: '', rows: [], products: productsMap});
    resetOverviewFrames(key, year);
    $('#coverage-status').textContent = '读取产品年历…';
  }
  watchCalendar(params, overview, refresh, (patch, cursor) => {
    const rowsByProduct = new Map(overview.rows.map(row => [row.product, row]));
    const changedInfo = new Map();
    for (const panel of patch.panels || []) {
      const oldRow = rowsByProduct.get(panel.product);
      if (earthcare) {
        if (!panel.days && (panel.spans !== undefined || panel.pending)) {
          const product = overview.products.get(panel.product) || state.collections.find(item => item.id === panel.product);
          if (panel.revisions !== undefined && product) {
            product.archived_revisions = {...(product.archived_revisions || {}), [year]: panel.revisions};
          }
          if (panel.pending_maap !== undefined && product) {
            const oldPending = product.pending_maap_files || {};
            const nextPending = {};
            for (const [day, counts] of Object.entries(oldPending)) {
              if (!day.startsWith(year + '-')) nextPending[day] = counts;
            }
            Object.assign(nextPending, panel.pending_maap);
            product.pending_maap_files = nextPending;
          }
          const keepDays = !(patch.reset && panel.pending) && oldRow?.daysMap;
          const merged = {
            product: panel.product,
            spans: panel.spans ?? (patch.reset ? undefined : oldRow?.spans),
            pending: Boolean(panel.pending || !keepDays),
            ...(keepDays ? {daysMap: keepDays} : {}),
            capacity: panel.capacity ?? oldRow?.capacity,
          };
          rowsByProduct.set(panel.product, merged);
          changedInfo.set(panel.product, {row: merged, spansChanged: panel.spans !== undefined, capacityChanged: Boolean(panel.capacity)});
          continue;
        }
        const changedDays = new Set();
        let daysChanged = false;
        let daysMap;
        if (patch.reset || !oldRow?.daysMap) {
          daysMap = new Map(Object.entries(panel.days || {}));
          if (oldRow?.daysMap) {
            for (const day of oldRow.daysMap.keys()) if (!daysMap.has(day)) changedDays.add(day);
            for (const [day, val] of daysMap) {
              if (JSON.stringify(oldRow.daysMap.get(day)) !== JSON.stringify(val)) changedDays.add(day);
            }
            daysChanged = changedDays.size > 0;
          } else {
            daysChanged = true;
          }
        } else {
          daysMap = new Map(oldRow.daysMap);
          for (const day of panel.removed || []) {
            if (daysMap.delete(day)) { changedDays.add(day); daysChanged = true; }
          }
          for (const [day, val] of Object.entries(panel.days || {})) {
            daysMap.set(day, val);
            changedDays.add(day);
            daysChanged = true;
          }
        }
        const product = overview.products.get(panel.product) || state.collections.find(item => item.id === panel.product);
        if (panel.revisions !== undefined && product) {
          product.archived_revisions = {...(product.archived_revisions || {}), [year]: panel.revisions};
        }
        if (panel.pending_maap !== undefined && product) {
          const oldPending = product.pending_maap_files || {};
          const nextPending = {};
          for (const [day, counts] of Object.entries(oldPending)) {
            if (!day.startsWith(year + '-')) nextPending[day] = counts;
            else changedDays.add(day);
          }
          Object.assign(nextPending, panel.pending_maap);
          for (const day of Object.keys(panel.pending_maap)) changedDays.add(day);
          product.pending_maap_files = nextPending;
          daysChanged = true;
        }
        const hadOldDays = Boolean(oldRow?.daysMap);
        const merged = {product: panel.product, daysMap, capacity: panel.capacity ?? oldRow?.capacity};
        rowsByProduct.set(panel.product, merged);
        changedInfo.set(panel.product, {row: merged, changedDays, daysChanged, fullReplace: !hadOldDays, capacityChanged: Boolean(panel.capacity)});
      } else {
        const merged = {
          product: panel.product,
          spans: panel.spans ?? oldRow?.spans,
          capacity: panel.capacity ?? oldRow?.capacity,
        };
        rowsByProduct.set(panel.product, merged);
        changedInfo.set(panel.product, {row: merged, spansChanged: panel.spans !== undefined, capacityChanged: Boolean(panel.capacity)});
      }
    }
    const removed = patch.reset ? [...rowsByProduct.keys()].filter(id => !changedInfo.has(id)) : patch.removed || [];
    for (const id of removed) rowsByProduct.delete(id);
    overview.rows = [...rowsByProduct.values()];
    if (cursor) {
      overview.cache.delete(streamKey);
      overview.cache.set(streamKey, {cursor, rows: overview.rows});
      if (overview.cache.size > 8) overview.cache.delete(overview.cache.keys().next().value);
    }
    if (removed.some(id => overview.shown.has(id))) {
      resetOverviewFrames(key, year);
      renderOverviewBatch(overview.rows, year);
    } else {
      for (const [id, panel] of overview.panels) {
        const info = changedInfo.get(id);
        if (!info) continue;
        const product = overview.products.get(id);
        panel.row = info.row;
        if (earthcare) {
          if (info.row.daysMap && info.daysChanged) {
            if (!yearGrids.has(panel.grid) || yearGrids.get(panel.grid).overview || info.fullReplace) {
              renderYearGrid(panel.grid, info.row.daysMap, year, day => queryCalendarDay(product, day), false, product);
            } else {
              yearGrids.get(panel.grid).days = info.row.daysMap;
              for (const day of info.changedDays) updateCell(day, panel.grid);
            }
            renderYearCoverage(panel.metrics, info.row.daysMap);
            finishYearFrame(panel.grid);
          } else if (info.row.daysMap && !info.row.pending) {
            if (panel.grid.style.visibility === 'hidden') renderYearCoverage(panel.metrics, info.row.daysMap);
            finishYearFrame(panel.grid);
          } else if (info.row.pending) {
            if (info.spansChanged && info.row.spans?.length) {
              renderYearCoverage(panel.metrics, info.row.spans);
              renderOverviewGrid(panel.grid, year, info.row.spans, product);
            } else if (!info.row.spans?.length) {
              panel.grid.setAttribute('aria-busy', 'true');
            }
          }
          if (info.capacityChanged) applyYearCapacity(panel.metrics, info.row.capacity);
        } else {
          if (info.spansChanged && info.row.spans) {
            renderYearCoverage(panel.metrics, info.row.spans);
            if (!panel.grid.classList.contains('placeholder-grid')) renderOverviewGrid(panel.grid, year, info.row.spans, product);
          }
          if (info.capacityChanged) applyYearCapacity(panel.metrics, info.row.capacity);
        }
      }
      const addedRows = [...changedInfo.values()].map(info => info.row).filter(row => !overview.shown.has(row.product));
      if (addedRows.length) renderOverviewBatch(addedRows, year);
    }
    finishCalendarOverview();
  });
}

function watchSelectedCalendar(year, refresh) {
  state.mainYear.metrics = yearMetricsEl;
  const entries = new Map([state.mainYear, ...state.satelliteYears.values()].map(entry => [entry.product.id, entry]));
  const params = new URLSearchParams({year});
  for (const key of entries.keys()) params.append('product', key);
  if (state.coverage.supported) params.set('bands', '1');
  if (entries.size === 1) appendCalendarRevisionParams(params, state.selected);
  const streamKey = params.toString();
  if (!refresh && !state.mainYear.cursor) {
    const snapshots = [...entries.values()].map(entry => state.yearSnapshots.get(entry.cacheKey));
    if (snapshots.length && snapshots.every(snap => snap?.liveKey === streamKey && snap.cursor)) {
      state.mainYear.liveKey = streamKey;
      state.mainYear.cursor = snapshots[0].cursor;
      for (const entry of entries.values()) {
        const snap = state.yearSnapshots.get(entry.cacheKey);
        if (snap?.capacity) {
          entry.capacity = snap.capacity;
          applyYearCapacity(entry.metrics, snap.capacity);
        }
      }
    }
  }
  watchCalendar(params, state.mainYear, refresh, (patch, cursor) => {
    for (const panel of patch.panels || []) {
      const entry = entries.get(panel.product);
      if (!entry) continue;
      const hasDays = Boolean(patch.reset || panel.days || panel.removed?.length || panel.bands || panel.pending !== undefined);
      if (hasDays) {
        const payload = {...panel, reset: patch.reset, ready: true, days: Object.values(panel.days || {})};
        applyCalendarUpdate(entry, year, entry === state.mainYear, payload, Boolean(patch.reset), cursor || '');
      } else if (cursor) {
        entry.revision = cursor;
      }
      if (panel.capacity) {
        entry.capacity = panel.capacity;
        applyYearCapacity(entry.metrics, panel.capacity);
      }
      if (cursor && entry.cacheKey) {
        const existing = state.yearSnapshots.get(entry.cacheKey) || {days: entry.days};
        state.yearSnapshots.set(entry.cacheKey, {
          ...existing,
          liveKey: streamKey,
          cursor,
          ...(entry.capacity ? {capacity: entry.capacity} : {}),
        });
      }
    }
    for (const id of patch.removed || []) {
      const entry = entries.get(id);
      if (!entry) continue;
      const payload = {coverage: entry === state.mainYear && state.coverage.supported, reset: true, ready: true, days: []};
      applyCalendarUpdate(entry, year, entry === state.mainYear, payload, true, cursor || '');
    }
    if (!patch.panels?.length && cursor) {
      for (const entry of entries.values()) {
        const existing = entry.cacheKey && state.yearSnapshots.get(entry.cacheKey);
        if (existing) state.yearSnapshots.set(entry.cacheKey, {...existing, liveKey: streamKey, cursor});
      }
    }
  });
}

function loadCalendarOverview(refresh = false, resume = false) {
  if (!$('#calendar-view').classList.contains('active')) return;
  const overview = state.calendarOverview;
  const family = sourceEl.value;
  const year = Number(yearEl.value);
  const candidates = calendarVisibleCollections();
  const key = family + '|' + year;
  const filter = candidates.map(item => item.id).join('|');
  if (calendarStreamURL()) return watchOverview(key, filter, year, candidates, refresh);
  const cached = overview.cache.get(key);
  // Resuming the mounted grid is not a new query. Keep the selected
  // revisions, scroll position and capacity observers until an explicit refresh.
  if (resume && key === overview.key && key === gridEl.dataset.overviewKey && filter === overview.filter) {
    if (overview.request) return overview.request.promise;
    if (cached) {
      for (const [id, panel] of overview.panels) {
        if (panel.failed && !panel.request) loadOverviewProductCalendar(panel, overview.products.get(id), year);
      }
      return;
    }
  }
  if (cached && Date.now() - cached.loadedAt >= 30_000) refresh = true;
  if (key !== overview.key || refresh) {
    stopCalendarOverviewRequest();
    overview.key = key;
    overview.rows = [];
    if (refresh) overview.cache.delete(key);
  }
  const snapshot = overview.cache.get(key);
  if (refresh || filter !== overview.filter || key !== gridEl.dataset.overviewKey) {
    overview.filter = filter;
    overview.products = new Map(candidates.map(item => [item.id, item]));
    resetOverviewFrames(key, year);
    renderOverviewBatch(snapshot?.rows || overview.rows, year);
  }
  if (snapshot || !candidates.length) {
    finishCalendarOverview();
    return;
  }
  if (overview.request) return overview.request.promise;

  const sources = familySources(family).map(item => item.id);
  if (!sources.length) { finishCalendarOverview(); return; }
  const param = new URLSearchParams({sources: sources.join(','), year, stream: '1'});
  const request = {controller: new AbortController()};
  overview.request = request;
  if (overview.rows.length) {
    overview.rows = [];
    resetOverviewFrames(key, year);
  }
  $('#coverage-status').textContent = '读取产品年历…';
  request.promise = (async () => {
    let done = false;
    try {
      await streamNDJSON('/api/calendar/overview?' + param, batch => {
        if (overview.request !== request) return;
        const rows = [];
        for (const row of batch) {
          if (row.error) throw new Error(row.error);
          if (row.done) done = true;
          else if (row.product && row.spans?.length) rows.push(row);
        }
        overview.rows.push(...rows);
        renderOverviewBatch(rows, year);
      }, {signal: request.controller.signal, batchSize: 8, flushOnRead: true});
      if (overview.request !== request) return;
      if (!done) throw new Error('连接中断');
      overview.cache.set(key, {rows: overview.rows, loadedAt: Date.now()});
      if (overview.cache.size > 8) overview.cache.delete(overview.cache.keys().next().value);
      finishCalendarOverview();
    } catch (error) {
      if (overview.request !== request) return;
      finishYearFrame(gridEl);
      renderCalendarFailure('产品年历读取失败 · ' + error.message);
    } finally {
      if (overview.request === request) overview.request = null;
    }
  })();
  return request.promise;
}

function resetOverviewFrames(key, year) {
  const overview = state.calendarOverview;
  overview.shown.clear();
  overview.observer?.disconnect();
  overview.observer = null;
  overview.defer = null;
  for (const panel of overview.panels.values()) panel.request?.abort();
  overview.panels.clear();
  const products = [...overview.products.values()];
  const banded = bandCoverageSupported(products[0]);
  configureYearFrame(yearFrameEl, yearMonthsEl, year, banded);
  // Mixed families have no known first layout until a product has dated records.
  yearFrameEl.hidden = products.some(product => bandCoverageSupported(product) !== banded);
  showYearSkeleton(gridEl);
  gridEl.dataset.overviewKey = key;
  const heading = $('#year-product-heading');
  heading.title = heading.textContent = '';
  yearBaselineEl?.replaceChildren();
  clearYearMetrics(yearMetricsEl);
  $('#satellite-year-calendars').replaceChildren();
  if (typeof IntersectionObserver === 'undefined') return;
  const panels = new WeakMap();
  const observer = new IntersectionObserver(entries => {
    if (overview.observer !== observer) return;
    for (const entry of entries) {
      if (!entry.isIntersecting) continue;
      observer.unobserve(entry.target);
      const paint = panels.get(entry.target);
      paint?.();
      panels.delete(entry.target);
    }
  }, {rootMargin: '260px 0px'});
  overview.observer = observer;
  overview.defer = (section, paint) => { panels.set(section, paint); observer.observe(section); };
}

function loadOverviewProductCalendar(panel, product, year, background = false) {
  panel.failed = false;
  panel.request?.abort();
  const controller = new AbortController();
  panel.request = controller;
  panel.title.title = panel.title.textContent = calendarProductLabel(product);
  prepareYearMetrics(panel.metrics, product, year);
  if (!background) showYearSkeleton(panel.grid);
  if (panel.grid === gridEl) gridEl.dataset.overviewKey = state.calendarOverview.key;
  const params = new URLSearchParams({product: product.id, year, enqueue: '0'});
  appendCalendarRevisionParams(params, product);
  json('/api/year?' + params, {signal: controller.signal}).then(payload => {
    if (panel.request !== controller) return;
    const days = new Map((payload.days || []).map(day => [day.day, day]));
    renderYearGrid(panel.grid, days, year, day => queryCalendarDay(product, day), false, product);
    renderYearCoverage(panel.metrics, days);
  }).catch(error => {
    if (panel.request !== controller || error.name === 'AbortError') return;
    panel.failed = true;
    finishYearFrame(panel.grid);
    panel.title.textContent = calendarProductLabel(product) + ' · 年历读取失败';
  }).finally(() => {
    if (panel.request === controller) panel.request = null;
  });
}

function renderOverviewBatch(rows, year) {
  const overview = state.calendarOverview;
  const fragment = document.createDocumentFragment();
  for (const row of rows) {
    const product = overview.products.get(row.product);
    if (!product || overview.shown.has(product.id)) continue;
    const first = overview.shown.size === 0;
    overview.shown.add(product.id);
    if (product.source_id === 'earthcare') {
      const panel = first ? {
        grid: gridEl, metrics: yearMetricsEl, title: $('#year-product-heading'), section: null,
      } : (() => {
        const created = createCalendarPanel(product, year, true);
        fragment.append(created.section);
        return {...created, section: created.section};
      })();
      overview.panels.set(product.id, panel);
      if (first) {
        panel.title.title = panel.title.textContent = calendarProductLabel(product);
        configureYearFrame(yearFrameEl, yearMonthsEl, year, bandCoverageSupported(product));
        yearBaselineEl?.replaceChildren();
        if (hasCalendarRevision(product)) yearBaselineEl.append(calendarRevisionControl(product, updateCalendarRevision));
        clearYearMetrics(yearMetricsEl);
        prepareYearMetrics(yearMetricsEl, product, year);
        showYearSkeleton(gridEl);
        gridEl.dataset.overviewKey = overview.key;
      } else {
        showYearSkeleton(panel.grid);
      }
      if (row.daysMap) {
        renderYearGrid(panel.grid, row.daysMap, year, day => queryCalendarDay(product, day), false, product);
        renderYearCoverage(panel.metrics, row.daysMap);
        if (row.capacity) applyYearCapacity(panel.metrics, row.capacity);
      } else if (row.pending) {
        if (row.spans?.length) {
          renderYearCoverage(panel.metrics, row.spans);
          renderOverviewGrid(panel.grid, year, row.spans, product);
        }
        if (row.capacity) applyYearCapacity(panel.metrics, row.capacity);
      } else {
        loadOverviewProductCalendar(panel, product, year);
      }
      continue;
    }
    if (first) {
      configureYearFrame(yearFrameEl, yearMonthsEl, year, bandCoverageSupported(product));
      const heading = $('#year-product-heading');
      heading.title = heading.textContent = calendarProductLabel(product);
      yearBaselineEl?.replaceChildren();
      prepareYearMetrics(yearMetricsEl, product, year);
      overview.panels.set(product.id, {grid:gridEl, metrics:yearMetricsEl, row});
      if (row.spans) {
        renderYearCoverage(yearMetricsEl, row.spans);
        renderOverviewGrid(gridEl, year, row.spans, product);
      }
      if (row.capacity) applyYearCapacity(yearMetricsEl, row.capacity);
      continue;
    }
    const {section, title, grid, metrics} = createCalendarPanel(product, year, true);
    const panel = {grid, metrics, row};
    overview.panels.set(product.id, panel);
    if (row.spans) renderYearCoverage(metrics, row.spans);
    if (row.capacity) applyYearCapacity(metrics, row.capacity);
    showYearSkeleton(grid);
    fragment.append(section);
    const paint = () => {
      if (grid.classList.contains('placeholder-grid') && panel.row.spans) renderOverviewGrid(grid, year, panel.row.spans, product);
    };
    title.addEventListener('focus', paint, {once:true});
    if (overview.observer) overview.defer(section, paint);
    else paint();
  }
  if (fragment.children.length) $('#satellite-year-calendars').append(fragment);
}

function renderOverviewGrid(grid, year, spans, product) {
  const start = new Date(Date.UTC(year, 0, 1));
  const offset = start.getUTCDay();
  const previous = yearGrids.get(grid)?.overview ? yearGrids.get(grid).cells : null;
  const cells = new Map();
  const fragment = document.createDocumentFragment();
  for (const [first, end, code] of spans) {
    const rawIndexing = Boolean(code & OVERVIEW_INDEXING);
    const rawStatus = overviewDayStatuses[code & (OVERVIEW_INDEXING - 1)] || 'unknown';
    for (let index = first; index < end; index++) {
      const position = index + offset;
      const day = new Date(Date.UTC(year, 0, index + 1)).toISOString().slice(0, 10);
      const outside = archiveRangeStatus(product, day);
      const status = outside || rawStatus;
      const indexing = !outside && rawIndexing;
      const cellCode = outside || String(code);
      const existing = previous?.get(day);
      const cell = existing || createCalendarCell(day);
      cells.set(day, cell);
      if (existing && cell.dataset.code === cellCode) continue;
      cell.dataset.code = cellCode;
      cell.className = 'c ' + status + (indexing ? ' indexing' : '');
      cell.dataset.status = status;
      cell.style.gridArea = (position % 7 + 1) + '/' + (Math.floor(position / 7) + 1);
      cell.setAttribute('aria-label', day + ' · ' + statusLabels[status] + (indexing ? ' · 索引中' : ''));
      if (!existing) fragment.append(cell);
    }
  }
  if (previous) {
    for (const [day, cell] of previous) if (!cells.has(day)) cell.remove();
    if (fragment.children.length) grid.append(fragment);
  } else grid.replaceChildren(fragment);
  grid.classList.add('calendar-overview-grid');
  yearGrids.set(grid, {overview: true, cells, open: day => queryCalendarDay(product, day)});
  finishYearFrame(grid);
}

function finishCalendarOverview() {
  const overview = state.calendarOverview;
  const firstPending = [...overview.panels.values()].some(panel => panel.grid === gridEl && panel.row?.pending && !panel.row?.spans?.length);
  if (firstPending) gridEl.setAttribute('aria-busy', 'true');
  else finishYearFrame(gridEl);
  if (sourceEl.value === 'earthcare') {
    const year = Number(yearEl.value);
    const pending = [...overview.products.values()].filter(p => !overview.shown.has(p.id) &&
      Object.keys(p.pending_maap_files || {}).some(day => day.startsWith(year + '-')));
    if (pending.length) renderOverviewBatch(pending.map(p => ({product:p.id})), year);
  }
  yearFrameEl.hidden = !overview.shown.size;
  const emptyMessage = overview.products.size ? '所选年份暂无日历记录' : '当前筛选暂无产品';
  $('#coverage-status').textContent = overview.shown.size ? '' : emptyMessage;
}

function renderYearGrid(grid, days, year, open, coverage = false, product = null) {
  let layout = yearGrids.get(grid);
  if (layout?.year !== year || layout.coverage !== coverage || layout.overview) {
    layout = {year, coverage, product, cells: new Map()};
    yearGrids.set(grid, layout);
    grid.classList.remove('calendar-overview-grid');
    const fragment = document.createDocumentFragment();
    const start = new Date(Date.UTC(year, 0, 1));
    for (let i = 0; i < start.getUTCDay(); i++) {
      const spacer = document.createElement('i');
      spacer.className = 'c spacer';
      fragment.append(spacer);
    }
    for (let date = new Date(start); date.getUTCFullYear() === year; date.setUTCDate(date.getUTCDate() + 1)) {
      const day = date.toISOString().slice(0, 10);
      const cell = createCalendarCell(day);
      layout.cells.set(day, cell);
      fragment.append(cell);
    }
    grid.replaceChildren(fragment);
  }
  Object.assign(layout, {days, open, product});
  grid.classList.toggle('coverage-year', coverage);
  for (const day of layout.cells.keys()) updateCell(day, grid);
  finishYearFrame(grid);
}

async function queryCalendarDay(product, day) {
  if (!product) return;
  if (allCalendarProducts() || selectedCalendarProducts().length > 1) selectCalendarProduct(product);
  await queryDay(day);
}

function selectCalendarProduct(product) {
  const year = yearEl.value;
  satelliteEl.value = collectionSatellites(product)[0];
  rebuildFilters('satellite', false);
  restoreSelect(productEl, product.id);
  updateSelectedProduct({year});
}

function bandCoverageSupported(product) {
  return Boolean(product && (
    (/^goes\d+$/.test(product.source_id) && /^ABI-L1b-Rad[FMC]$/.test(product.product)) ||
    (/^himawari[89]$/.test(product.source_id) && product.product === 'AHI-L1b-FLDK')
  ));
}

function coverageBandName(band) {
  return `C${String(band).padStart(2, '0')}`;
}

// A missing band/slot is orange whenever any band has valid local data
// that day. White is reserved for a day with no valid local data at all.
// BandTotals[2] counts complete slots, while [5] counts partially covered
// slots (including days with no fully complete slot).
function coverageTotalsHaveLocal(totals) {
  return (totals || []).some(row => row[2] > 0 || row[5] > 0);
}

function coverageDayHasLocal(day) {
  return (day?.cells || []).some(cell => cell[3] > 0);
}

function coverageStatus(row, officialState, cadence, hourly = false, mode = 'grid', dayHasLocal = false) {
  if (officialState === 0 || officialState === 3) return 'unknown';
  if (officialState === 1) return 'official_missing';
  if (hourly && mode !== 'grid') return 'unknown';
  const count = row?.[hourly ? 3 : 1] || 0;
  const complete = row?.[hourly ? 4 : 2] || 0;
  if (!count) return 'official_missing';
  if (row[hourly ? 8 : 7]) return 'error';
  if (row[hourly ? 10 : 9]) return 'processing';
  if (complete === count) {
    const expected = hourly ? 24 : (cadence > 0 ? 1440 / cadence : 0);
    return expected && count < expected ? 'complete_official_gap' : 'complete';
  }
  return complete || row[hourly ? 6 : 5] || dayHasLocal ? 'partial' : 'missing';
}

const yearCapacityQueue = new Set();
const yearCapacityLoads = new WeakMap();
const yearCapacityData = new WeakMap();
let yearCapacityObserver;
let yearCapacityRunning = 0;

function applyYearCapacity(node, data, stamp = true) {
  if (!node || !data || !node.dataset.product) return false;
  const {revision} = node.dataset;
  const capacity = node.children[1];
  if (!capacity) return false;
  yearCapacityData.set(node, {product: node.dataset.product, year: node.dataset.year, data});
  const bytes = revision ? revision.split(',').reduce((sum, code) => sum + data.revision_bytes?.[code], 0) : data.archived_bytes;
  const archivedKnown = Number.isFinite(bytes);
  const archivePending = !archivedKnown && data.archive_pending === true;
  const archived = archivedKnown ? formatCapacity(bytes) : archivePending ? '统计中…' : '暂不可用';
  let inFlight = Number.isFinite(data.in_flight_bytes) ? (data.in_flight_bytes > 0 ? '约 ' : '') + formatCapacity(data.in_flight_bytes) : '暂不可用';
  if (data.unestimated_files > 0) {
    inFlight = Number.isFinite(data.in_flight_bytes) ? '至少 ' + formatCapacity(data.in_flight_bytes) : '待估算';
    inFlight += '（' + data.unestimated_files + ' 个文件待估）';
  }
  const scope = data.in_flight_scope === 'product_year_tasks' ? '当前产品和观测年下载任务' : '下载任务';
  const fileCount = Number.isFinite(data.in_flight_files) ? '，' + data.in_flight_files + ' 个文件' : '';
  capacity.title = '按 UTC 观测年份统计。已归档为索引文件容量，在途为' + scope + fileCount + '。';
  if (revision) capacity.title = `已归档为 ${revision} 的文件容量。全年在途包含本产品各版本的下载任务${fileCount}。`;
  capacity.textContent = '已归档 ' + archived + (revision ? ' · 全年在途 ' : ' · 在途 ') + inFlight;
  if (stamp) node.dataset.capacityAt = String(Date.now());
  return archivePending;
}

function clearYearMetrics(node) {
  yearCapacityObserver?.unobserve(node);
  yearCapacityQueue.delete(node);
  yearCapacityLoads.get(node)?.controller.abort();
  yearCapacityLoads.delete(node);
  delete node.dataset.product;
  delete node.dataset.year;
  delete node.dataset.capacityAt;
  delete node.dataset.revision;
  node.hidden = true;
  node.replaceChildren();
}

function prepareYearMetrics(node, product, year) {
  const revision = selectedCalendarRevision(product);
  if (node.dataset.product === product.id && node.dataset.year === String(year) && node.dataset.revision === revision) return;
  clearYearMetrics(node);
  node.dataset.product = product.id;
  node.dataset.revision = revision;
  node.dataset.year = String(year);
  const progress = document.createElement('span');
  progress.className = 'year-coverage-progress';
  progress.textContent = product.source_id === 'earthcare' ? '完整日占比 —' : '覆盖 —';
  const capacity = document.createElement('span');
  capacity.className = 'year-capacity';
  capacity.title = '按 UTC 观测年份统计。已归档为索引文件容量，在途为当前产品和观测年份的下载任务容量。';
  capacity.textContent = '已归档 — · 在途 —';
  node.append(progress, capacity);
  const cachedCap = yearCapacityData.get(node);
  if (cachedCap && cachedCap.product === product.id && cachedCap.year === String(year)) {
    applyYearCapacity(node, cachedCap.data, false);
  }
  if (product.pending_maap_files) {
    const total = Object.entries(product.pending_maap_files).filter(([day]) => day.startsWith(year + '-'))
      .reduce((n, [,codes]) => n + Object.values(codes).reduce((a,b) => a+b, 0), 0);
    if (total) {
      const pending = document.createElement('span');
      pending.textContent = '全年待校验 ' + total.toLocaleString('zh-CN') + ' 个';
      pending.title = '该产品所有基线的待校验文件，不计入已归档容量或完整日';
      node.append(pending);
    }
  }
  node.hidden = false;
  if (typeof IntersectionObserver !== 'undefined') {
    yearCapacityObserver ||= new IntersectionObserver(entries => {
      for (const {target, isIntersecting} of entries) {
        if (isIntersecting) queueYearCapacity(target);
        else yearCapacityQueue.delete(target);
      }
    }, {rootMargin: '200px 0px'});
    yearCapacityObserver.observe(node);
  } else {
    Promise.resolve().then(() => queueYearCapacity(node));
  }
}

function queueYearCapacity(node) {
  if (state.indexStream && calendarStreamURL()) return;
  if (!node.isConnected || node.hidden || !node.dataset.product || yearCapacityLoads.has(node) ||
      Date.now() - Number(node.dataset.capacityAt || 0) < 60000) return;
  yearCapacityQueue.add(node);
  loadVisibleYearCapacity();
}

function loadVisibleYearCapacity() {
  while (yearCapacityRunning < 2 && yearCapacityQueue.size) {
    const node = yearCapacityQueue.values().next().value;
    yearCapacityQueue.delete(node);
    if (!node.isConnected || node.hidden) continue;
    const controller = new AbortController();
    const {product, year, revision} = node.dataset;
    const capacity = node.children[1];
    const current = () => node.isConnected && !node.hidden && node.dataset.product === product && node.dataset.year === year && node.dataset.revision === revision;
    const timer = setTimeout(() => controller.abort(), 5500);
    let archivePending = false;
    yearCapacityRunning++;
    yearCapacityLoads.set(node, {controller});
    json('/api/year/capacity?' + new URLSearchParams({product, year}), {signal: controller.signal})
      .then(data => {
        if (!current() || controller.signal.aborted) return;
        archivePending = applyYearCapacity(node, data);
      }).catch(() => {
        if (current() && yearCapacityLoads.get(node)?.controller === controller) capacity.textContent = '容量暂不可用';
      }).finally(() => {
        clearTimeout(timer);
        if (yearCapacityLoads.get(node)?.controller === controller) {
          yearCapacityLoads.delete(node);
          if (archivePending) {
            delete node.dataset.capacityAt;
            setTimeout(() => {
              if (current() && yearCapacityVisible(node)) queueYearCapacity(node);
            }, 3000);
          } else {
            node.dataset.capacityAt = String(Date.now());
          }
        }
        yearCapacityRunning--;
        loadVisibleYearCapacity();
      });
  }
}

function yearCapacityVisible(node) {
  if (document.hidden || !$('#calendar-view').classList.contains('active')) return false;
  const bounds = node.getBoundingClientRect();
  return bounds.height > 0 && bounds.bottom >= 0 && bounds.top <= window.innerHeight;
}

function refreshVisibleYearCapacity() {
  if (document.hidden || !$('#calendar-view').classList.contains('active')) return;
  for (const node of document.querySelectorAll('.year-product-metrics[data-product]')) {
    if (yearCapacityVisible(node)) queueYearCapacity(node);
  }
}

function renderYearCoverage(metrics, days, bandRows) {
  const progress = metrics?.children[0];
  if (!progress) return;
  const statusGroups = {complete_official_gap: 'complete', hourly_complete_official_gap: 'hourly_complete'};
  const order = [['complete', '完整'], ['hourly_complete', '整点'], ['partial', '部分覆盖'],
    ['downloading', '下载中'], ['processing', '处理中'], ['error', '错误'], ['missing', '本地缺失']];
  const counts = new Map(order.map(([status]) => [status, 0]));
  const count = (status, days = 1) => {
    const key = statusGroups[status] || status;
    if (counts.has(key)) counts.set(key, counts.get(key) + days);
  };
  if (Array.isArray(days)) {
    const product = state.collections.find(item => item.id === metrics.dataset.product);
    const year = Number(metrics.dataset.year || yearEl.value);
    if (product?.source_id === 'earthcare' && (product.metadata?.local_covered === false || product.metadata?.first_day || product.metadata?.last_day)) {
      for (const [first, end, code] of days) {
        const status = overviewDayStatuses[code & (OVERVIEW_INDEXING - 1)];
        for (let index = first; index < end; index++) {
          const day = new Date(Date.UTC(year, 0, index + 1)).toISOString().slice(0, 10);
          if (!archiveRangeStatus(product, day)) count(status);
        }
      }
    } else {
      for (const [first, end, code] of days) count(overviewDayStatuses[code & (OVERVIEW_INDEXING - 1)], end - first);
    }
  } else if (bandRows) {
    const {band, time} = state.coverage;
    const hourly = time === 'hourly';
    const cadence = Number.parseInt(state.selected?.cadence, 10) || 0;
    for (const row of bandRows.values()) {
      if (band && row[15] !== false) {
        const entry = row[12]?.find(item => item[0] === band);
        count(coverageStatus(entry, row[13] || 0, cadence, hourly, row[14], coverageTotalsHaveLocal(row[12])));
      } else if (hourly && row[4]) {
        const partial = row[5] > 0 || row[12]?.some(total => total[6] > 0);
        const pending = ['downloading', 'processing', 'error'].includes(row[1]);
        count(row[5] === row[4] ? 'hourly_complete' : pending ? row[1] : partial ? 'partial' : 'missing');
      } else if (!hourly) {
        count(row[1]);
      }
    }
  } else {
    const product = state.collections.find(item => item.id === metrics.dataset.product);
    for (const day of days.values()) if (!archiveRangeStatus(product, day.day)) count(calendarBaseStatus(day));
  }
  const total = [...counts.values()].reduce((sum, value) => sum + value, 0);
  if (!total) {
    progress.textContent = metrics.dataset.product?.startsWith('earthcare:') ? '完整日占比 —' : '覆盖 —';
    progress.title = '暂无有效日';
    progress.setAttribute('aria-label', '覆盖 · 暂无有效日');
    return;
  }
  const covered = counts.get('complete') + counts.get('hourly_complete');
  const pct = covered === total ? 100 : Math.min(99, Math.round(covered / total * 100));
  const scope = metrics.dataset.product?.startsWith('earthcare:') ? '完整日占比 ' : '覆盖 ';
  const partial = metrics.dataset.product?.startsWith('earthcare:') && counts.get('partial') ? ' · 部分 ' + counts.get('partial') + ' 天' : '';
  const label = scope + pct + '% · ' + order.filter(([key]) => counts.get(key) > 0)
    .map(([key, name]) => name + ' ' + counts.get(key) + ' 天').join(' · ') + ' · 共 ' + total + ' 个有效日';
  const segments = order.filter(([key]) => counts.get(key) > 0).map(([key]) =>
    '<i class="viz-seg ' + key + '" style="flex-grow:' + counts.get(key) + '"></i>').join('');
  progress.innerHTML = '<span class="viz-bar" aria-hidden="true">' + segments + '</span>' +
    '<span>' + scope + '<b>' + pct + '%</b>' + partial + '</span>';
  progress.title = label;
  progress.setAttribute('aria-label', label);
  progress.setAttribute('role', 'img');
}

function renderProductCoverageViz() {
  if (!state.selected || state.selected.metadata?.availability_mode === 'on-demand') return;
  prepareYearMetrics(yearMetricsEl, state.selected, Number(yearEl.value || defaultYear()));
  renderYearCoverage(yearMetricsEl, state.dayState, state.coverage.supported ? state.coverage.yearDays : null);
}

function renderCoverageShell() {
  const coverage = state.coverage;
  const visible = coverage.supported;
  const onDemand = state.selected?.metadata?.availability_mode === 'on-demand';
  const tools = $('#coverage-tools');
  tools.classList.toggle('hidden', onDemand);
  $('#query-month').classList.toggle('hidden', onDemand || !visible || coverage.view !== 'month');
  tools.classList.toggle('coverage-tools-limited', !visible && !onDemand);
  tools.title = !visible && !onDemand ? '当前产品仅支持年视图' : '';
  const band = $('#coverage-band');
  band.disabled = !visible || !coverage.bands.length;
  if (!visible) {
    band.replaceChildren(new Option(allCalendarProducts() ? '全部波段' : '无波段维度', '0'));
    coverage.band = 0;
    coverage.view = 'year';
    coverage.time = 'all';
  }
  if (visible && !coverage.bands.length) band.replaceChildren(new Option('全部波段', '0'));
  document.querySelectorAll('[data-coverage-view]').forEach(button => {
    button.disabled = !visible && button.dataset.coverageView !== 'year';
  });
  document.querySelectorAll('[data-coverage-time]').forEach(button => {
    button.disabled = !visible;
  });
  $('.legend').classList.toggle('hidden', onDemand);
  $('#year-layout').classList.toggle('hidden', onDemand || (visible && coverage.view !== 'year'));
  $('#month-coverage').classList.toggle('hidden', !visible || coverage.view !== 'month');
  $('#day-coverage').classList.toggle('hidden', !visible || coverage.view !== 'day');
  const help = $('#calendar-help');
  help.hidden = true;
  help.classList.add('hidden');
  help.textContent = '';
  document.querySelectorAll('[data-coverage-view]').forEach(button => {
    const active = button.dataset.coverageView === coverage.view;
    button.classList.toggle('active', active);
    button.setAttribute('aria-pressed', String(active));
  });
  document.querySelectorAll('[data-coverage-time]').forEach(button => {
    const active = button.dataset.coverageTime === coverage.time;
    button.classList.toggle('active', active);
    button.setAttribute('aria-pressed', String(active));
  });
}

function applyCoverageYearRows(year, rows) {
  const changed = [];
  for (const row of rows || []) {
    const day = new Date(Date.UTC(year, 0, row[0] + 1)).toISOString().slice(0, 10);
    state.coverage.yearDays.set(day, row);
    state.dayState.set(day, {
      day, status: row[1], official_count: row[2], local_ok_count: row[3],
      hourly_official_count: row[4], hourly_local_ok_count: row[5],
      official_gap_count: row[6], missing_count: row[7], error_count: row[8],
      processing_count: row[9], indexing: row[10], updated_at: row[11],
    });
    changed.push(day);
  }
  return changed;
}

function stopIndexStream() {
  if (state.indexStream) state.indexStream.close();
  for (const entry of state.satelliteYears.values()) { entry.stream?.close(); entry.stream = null; }
  state.indexStream = null;
  state.indexStreamKey = '';
  if (state.mainYear) state.mainYear.stream = null;
}

function ensureIndexStream(product, year, refresh = false) {
  if (typeof EventSource === 'undefined' || document.hidden || !$('#calendar-view').classList.contains('active')) return;
  if (calendarStreamURL() && state.mainYear) return watchSelectedCalendar(year, refresh);
  const key = product + '|' + year;
  if (state.indexStream && state.indexStreamKey === key && !refresh) return;
  state.indexStream?.close();
  state.mainYear ||= {product: state.selected, days: state.dayState, grid: gridEl};
  state.indexStream = connectCalendarYear(state.mainYear, product, year, true);
  state.indexStreamKey = key;
}

function connectCalendarYear(entry, product, year, main) {
  const param = new URLSearchParams({product, year, progressive: '1'});
  appendCalendarRevisionParams(param, entry.product);
  if (!main) param.set('archive', '0');
  if (!main || !state.coverage.supported) param.set('summary', '1');
  if (entry.revision) param.set('revision', entry.revision);
  param.set('watch', '1');
  const stream = new EventSource('/api/v1/index/stream?' + param);
  entry.stream = stream;
  const current = () => entry.stream === stream && Number(yearEl.value) === year &&
    (main ? state.selected?.id === product : state.satelliteYears.get(product) === entry);
  stream.addEventListener('error', () => {
    if (!current() || document.hidden || stream.readyState !== 2) return;
    entry.stream = null;
    if (main) state.indexStream = null;
    if (!entry.ready) fetchCalendarYear(entry, year, main);
    else if (main) renderCalendarFailure('实时索引连接已断开');
  });
  const receive = (event, snapshot = false) => {
    if (!current()) return;
    let payload;
    try { payload = JSON.parse(event.data); } catch { return; }
    applyCalendarUpdate(entry, year, main, payload, snapshot, event.lastEventId);
  };
  stream.addEventListener('year', event => receive(event, true));
  stream.addEventListener('index', receive);
  stream.addEventListener('sync', receive);
  if (main) attachArchiveStream(stream, current, product, year);
  return stream;
}

function attachArchiveStream(stream, current, product, year, skipError = false) {
  state.indexConnection = 'connecting';
  renderArchiveIndex();
  stream.addEventListener('open', () => {
    if (!current()) return;
    state.indexConnection = 'connected';
    renderArchiveIndex();
  });
  if (!skipError) {
    stream.addEventListener('error', () => {
      if (!current()) return;
      state.indexConnection = 'reconnecting';
      renderArchiveIndex();
    });
  }
  stream.addEventListener('archive', event => {
    if (!current()) return;
    let status;
    try { status = JSON.parse(event.data); } catch { return; }
    if (status.product !== product || status.year !== year) return;
    const first = !state.archiveIndex;
    state.archiveIndex = status;
    const counts = new Map((status.years || []).map(item => [String(item.year), item.files]));
    for (const option of yearEl.options) option.text = counts.has(option.value) ? `${option.value} · 本地 ${counts.get(option.value)}` : option.value;
    if (first && selectedCalendarProducts().length === 1 && !rememberedCalendarYear(product) && status.last_day && !state.selected.metadata?.last_day) {
      const preferred = status.last_day.slice(0, 4);
      if (preferred !== yearEl.value && [...yearEl.options].some(option => option.value === preferred)) {
        yearEl.value = preferred;
        changeCalendarYear(false);
        return;
      }
    }
    renderArchiveIndex();
  });
}

function setCoverageBands(bands) {
  const coverage = state.coverage;
  const bandEl = $('#coverage-band');
  bandEl.disabled = bands.length === 0;
  coverage.bands = bands;
  if (bandEl.options.length !== bands.length + 1 || bands.some((band, i) => Number(bandEl.options[i + 1]?.value) !== band)) {
    bandEl.replaceChildren(new Option('全部波段', '0'));
    for (const band of bands) bandEl.add(new Option(coverageBandName(band), String(band)));
  }
  if (!bands.includes(coverage.band)) coverage.band = 0;
  bandEl.value = String(coverage.band);
}

function applyCalendarUpdate(entry, year, main, payload, snapshot, revision) {
  const changed = new Set(payload.removed || []);
  if (payload.reset) {
    entry.changed = new Set();
    entry.revision = '';
    state.yearSnapshots.delete(entry.cacheKey);
    for (const day of entry.days.keys()) changed.add(day);
    entry.days.clear();
    if (main) state.coverage.yearDays.clear();
  }
  for (const day of payload.removed || []) {
    entry.days.delete(day);
    if (main) state.coverage.yearDays.delete(day);
  }
  if (main && payload.coverage) {
    if (payload.bands?.length) setCoverageBands(payload.bands);
    for (const day of applyCoverageYearRows(year, payload.days || [])) changed.add(day);
  } else {
    for (const row of payload.days || []) {
      entry.days.set(row.day, row);
      changed.add(row.day);
    }
  }
  const coverage = main && state.coverage.supported;
  const grid = entry.grid;
  if (!yearGrids.has(grid)) {
    renderYearGrid(grid, entry.days, year, day => queryCalendarDay(entry.product, day), coverage, entry.product);
  } else {
    for (const day of changed) updateCell(day, grid);
  }
  if (snapshot) {
    entry.changed ||= new Set();
    for (const day of changed) entry.changed.add(day);
    grid.setAttribute('aria-busy', String(!payload.ready));
    if (!payload.ready) return;
  }
  if (revision) entry.revision = revision;
  const first = !entry.ready;
  entry.ready = true;
  if (revision && entry.cacheKey) {
    const cache = state.yearSnapshots;
    cache.delete(entry.cacheKey);
    cache.set(entry.cacheKey, {days:entry.days, revision, pending:payload.pending,
      ...(coverage ? {bandDays:state.coverage.yearDays, bands:state.coverage.bands} : {})});
    if (cache.size > 6) cache.delete(cache.keys().next().value);
  }
  if (entry.heading) entry.heading.textContent = calendarProductLabel(entry.product);
  if (!main) {
    if (first || (entry.changed || changed).size) renderYearCoverage(entry.metrics, entry.days);
    entry.changed = null;
    return;
  }
  if (state.coverage.view === 'year') $('#coverage-status').textContent = calendarPendingText(payload.pending);
  const allChanged = entry.changed || changed;
  entry.changed = null;
  if (!first && !allChanged.size) return;
  renderProductCoverageViz();
  if (coverage && state.coverage.view === 'month') {
    const monthPrefix = year + '-' + String(Number(monthEl.value) + 1).padStart(2, '0') + '-';
    if (first || [...allChanged].some(day => day.startsWith(monthPrefix))) loadCoverageMonth();
  }
  if (!first && coverage && state.coverage.view === 'day' && allChanged.has(state.coverage.day) && state.coverage.dayData) {
    openCoverageDay(state.coverage.day);
  } else if (!first && !coverage && detailEl.dataset.day && allChanged.has(detailEl.dataset.day)) {
    openDay(detailEl.dataset.day, false);
  }
}

function loadCoverageYear() {
  state.mainYear ||= {product: state.selected, days: state.dayState, grid: gridEl};
  return fetchCalendarYear(state.mainYear, Number(yearEl.value), true);
}

function renderCoverageYear() {
  const year = Number(yearEl.value || defaultYear());
  configureYearFrame(yearFrameEl, yearMonthsEl, year, true);
  renderYearGrid(gridEl, state.dayState, year, queryDay, true, state.selected);
  fitYearCalendar();
  renderProductCoverageViz();
}

function paintCoverageCell(cell, day) {
  const coverage = state.coverage;
  const row = coverage.yearDays.get(day);
  cell.className = `c coverage-day${row?.[10] ? ' indexing' : ''}${day === coverage.day ? ' selected-day' : ''}`;
  cell.setAttribute('aria-label', dayTip(day));
  if (!row || (!row[12]?.length && !row[13])) {
    if (cell.children.length) cell.replaceChildren();
    return;
  }
  const byBand = new Map((row[12] || []).map(total => [total[0], total]));
  const hasLocal = coverageTotalsHaveLocal(row[12]);
  const cadence = Number.parseInt(state.selected?.cadence, 10) || 0;
  if (cell.children.length !== coverage.bands.length) {
    cell.replaceChildren(...coverage.bands.map(() => document.createElement('i')));
  }
  coverage.bands.forEach((band, index) => {
    // Cold legacy rows are shown immediately from day_summary, then replaced
    // with accurate per-band colors as the durable cache is warmed via SSE.
    const status = row?.[15] === false && row?.[13] === 2
      ? row[1] : coverageStatus(byBand.get(band), row?.[13] || 0, cadence, coverage.time === 'hourly', row?.[14], hasLocal);
    cell.children[index].className = `${status}${coverage.band && band !== coverage.band ? ' muted' : ''}`;
  });
}

// Pending files are product-wide inventory, independent of verified coverage.
function pendingMAAPLabel(product, day) {
  const counts = product?.pending_maap_files?.[day];
  return counts ? '待校验（全部基线）' + Object.entries(counts).sort().map(([code,n]) => code + ' ' + n + ' 个').join('、') : '';
}

function updateCell(day, grid = gridEl) {
  const layout = yearGrids.get(grid);
  const cell = layout?.cells.get(day);
  if (!cell) return;
  if (layout.coverage) {
    paintCoverageCell(cell, day);
    return;
  }
  const item = layout.days.get(day);
  const status = archiveRangeStatus(layout.product, day) || calendarBaseStatus(item);
  cell.className = 'c ' + status + (item?.indexing ? ' indexing' : '');
  if (layout.product?.pending_maap_files?.[day]) cell.className += ' pending-maap';
  cell.dataset.status = status;
  cell.setAttribute('aria-label', dayTip(day, layout.days, layout.product));
}

function dayTip(day, days = state.dayState, product = state.selected) {
  const item = days.get(day);
  const outside = archiveRangeStatus(product, day);
  const pending = pendingMAAPLabel(product, day);
  if (outside || !item) return day + '\n' + (pending || statusLabels[outside] || '待索引');
  const band = days === state.dayState && state.coverage.supported ? state.coverage.band : 0;
  const row = band ? state.coverage.yearDays.get(day)?.[12]?.find(entry => entry[0] === band) : null;
  const officialState = state.coverage.supported ? state.coverage.yearDays.get(day)?.[13] || 0 :
    item.status === 'official_missing' ? 1 : item.official_count > 0 ? 2 : 0;
  const cadence = Number.parseInt(state.selected?.cadence, 10) || 0;
  const status = band ? coverageStatus(row, officialState, cadence, state.coverage.time === 'hourly', state.coverage.yearDays.get(day)?.[14],
    coverageTotalsHaveLocal(state.coverage.yearDays.get(day)?.[12])) : item.status;
  const lines = [`${day} · ${band ? coverageBandName(band) + ' · ' : ''}${statusLabels[status] || status} · ${state.displayZone}`];
  if (pending) lines.push(pending);
  if (item.status === 'no_revision') return lines.join('\n');
  if (item.indexing) lines.push('官方索引中');
  if (item.download_count) lines.push(`已选待下载时次 ${item.download_count}`);
  if (product?.source_id === 'earthcare' && item.official_file_count != null) lines.push(`已归档文件 ${item.local_ok_count || 0} / ${item.official_file_count}`);
  else lines.push(`全产品官方时次 ${item.local_ok_count || 0} / ${item.official_count || 0}`);
  if (item.hourly_official_count) lines.push(`整点官方时次 ${item.hourly_local_ok_count || 0} / ${item.hourly_official_count}`);
  if (item.missing_count) lines.push(`本地缺失 ${item.missing_count}`);
  if (item.processing_count) lines.push(`处理中 ${item.processing_count}`);
  if (item.error_count) lines.push(`错误 ${item.error_count}`);
  if (item.official_gap_count) lines.push(`固定时序官方缺时次 ${item.official_gap_count}`);
  if (item.updated_at) lines.push(`索引更新 ${String(item.updated_at).replace('T',' ').slice(0,19)} UTC`);
  if (band) {
    const hourly = state.coverage.time === 'hourly';
    lines.push(`所选波段${hourly ? '整点' : '全部时次'} ${row ? row[hourly ? 4 : 2] : 0} / ${row ? row[hourly ? 3 : 1] : 0}`);
  }
  return lines.join('\n');
}

// Startup navigation and product selection can request the same year at once.
// Single-flight avoids duplicate work and duplicate 502 errors.
const yearFlights = new Map();
function requestYear(product, year) {
  const selected = state.collections.find(item => item.id === product);
  const key = product + '|' + year + '|' + selectedCalendarRevision(selected);
  let flight = yearFlights.get(key);
  if (!flight) {
    const params = new URLSearchParams({product, year});
    appendCalendarRevisionParams(params, selected);
    flight = json('/api/year?' + params)
      .finally(() => yearFlights.delete(key));
    yearFlights.set(key, flight);
  }
  return flight;
}

function loadYear(watch = true, refresh = false) {
  if (allCalendarProducts()) return loadCalendarOverview(refresh);
  if (!state.selected || state.selected.metadata?.availability_mode === 'on-demand') return;

  const products = selectedCalendarProducts();
  const year = Number(yearEl.value || defaultYear());
  const key = [year, ...products.map(item => item.id + '@' + selectedCalendarRevision(item))].join('|');
  if (state.calendarYearKey !== key) {
    const sameProduct = state.mainYear?.product === state.selected;
    const view = state.coverage.view;
    const time = state.coverage.time;
    const band = state.coverage.band;
    resetCalendarYear();
    state.calendarYearKey = key;
    state.coverage.supported = products.length === 1 && bandCoverageSupported(state.selected);
    state.coverage.bands = [];
    if (sameProduct && state.coverage.supported) {
      if (view === 'month') state.coverage.view = view;
      state.coverage.time = time;
      state.coverage.band = band;
    }
    const coverage = state.coverage.supported;
    state.mainYear = calendarYearEntry(state.selected, year, coverage);
    state.mainYear.grid = gridEl;
    state.dayState = state.mainYear.days;
    const cached = state.yearSnapshots.get(state.mainYear.cacheKey);
    if (coverage && cached) {
      state.coverage.yearDays = cached.bandDays;
      setCoverageBands(cached.bands);
    }
    for (const item of products.slice(1)) state.satelliteYears.set(item.id, calendarYearEntry(item, year, false));
    renderCoverageShell();
    renderCalendar(true);
    for (const entry of [state.mainYear, ...state.satelliteYears.values()]) {
      if (!entry.ready) continue;
      renderYearGrid(entry.grid, entry.days, year, day => queryCalendarDay(entry.product, day), entry === state.mainYear && coverage, entry.product);
    }
    if (cached) {
      $('#coverage-status').textContent = calendarPendingText(cached.pending);
      renderProductCoverageViz();
      if (state.coverage.view === 'month') loadCoverageMonth();
    } else {
      $('#coverage-status').textContent = '读取年历…';
    }
  }

  if (watch && typeof EventSource !== 'undefined') {
    if (document.hidden || !$('#calendar-view').classList.contains('active')) return;
    if (calendarStreamURL()) return watchSelectedCalendar(year, refresh);
    ensureIndexStream(state.selected.id, year, refresh);
    for (const entry of state.satelliteYears.values()) {
      if (!entry.stream || refresh) {
        entry.stream?.close();
        connectCalendarYear(entry, entry.product.id, year, false);
      }
    }
    return;
  }
  return Promise.all([
    state.coverage.supported ? loadCoverageYear() : fetchCalendarYear(state.mainYear, year, true),
    ...Array.from(state.satelliteYears.values(), entry => fetchCalendarYear(entry, year, false)),
  ]);
}

function calendarYearEntry(product, year, coverage) {
  const cacheKey = [product.id, year, selectedCalendarRevision(product), coverage ? 'bands' : 'summary'].join('|');
  const cached = state.yearSnapshots.get(cacheKey);
  return {product, cacheKey, days: cached?.days || new Map(), revision: cached?.revision || '', ready:Boolean(cached)};
}

function calendarPendingText(pending) {
  return pending ? `正在补全 ${pending} 天的波段明细…` : '';
}

async function fetchCalendarYear(entry, year, main) {
  if (entry.flight) return entry.flight;
  const product = entry.product.id;
  const coverage = main && state.coverage.supported;
  const current = () => Number(yearEl.value) === year &&
    (main ? state.mainYear === entry && state.selected?.id === product : state.satelliteYears.get(product) === entry);
  entry.flight = (async () => {
    try {
      const payload = coverage
        ? await json('/api/coverage/year?product=' + encodeURIComponent(product) + '&year=' + year)
        : await requestYear(product, year);
      if (!current()) return;
      if (coverage && payload.v !== 1) throw new Error('不支持的年历数据版本');
      applyCalendarUpdate(entry, year, main, {...payload, coverage, reset: true, ready: true}, true, '');
    } catch (error) {
      if (!current()) return;
      finishYearFrame(entry.grid);
      if (main) renderCalendarFailure('年历读取失败 · ' + error.message);
      else entry.heading.textContent = calendarProductLabel(entry.product) + ' · 年历读取失败';
    } finally {
      entry.flight = null;
    }
  })();
  return entry.flight;
}

function renderCalendarFailure(message, reload = () => loadYear(true, true)) {
  const status = $('#coverage-status');
  status.textContent = message;
  const retry = document.createElement('button');
  retry.className = 'calendar-retry';
  retry.type = 'button';
  retry.textContent = '重试';
  retry.addEventListener('click', () => reload());
  status.append(retry);
}

async function queryDay(day) {
  if (state.selected?.metadata?.availability_mode === 'on-demand') return;
  if (state.coverage.supported) {
    await openCoverageDay(day);
    return;
  }
  await openDay(day, true);
}

async function queryMonth() {
  if (!state.selected || state.selected.metadata?.availability_mode === 'on-demand') return;
  const year = Number(yearEl.value);
  const month = Number(monthEl.value || 0);
  const start = new Date(Date.UTC(year, month, 1));
  const end = new Date(Date.UTC(year, month + 1, 1));
  const results = await Promise.allSettled(selectedCalendarProducts().map(product => {
    const params = new URLSearchParams({product: product.id,
      start: start.toISOString().slice(0, 10), end: end.toISOString().slice(0, 10)});
    return json('/api/index?' + params, {method: 'POST'});
  }));
  await loadYear(true);
  const failed = results.filter(result => result.status === 'rejected');
  if (failed.length) $('#product-meta').textContent = `本月索引请求失败 ${failed.length} 个产品 · ${failed[0].reason.message}`;
}

async function loadCoverageMonth() {
  const coverage = state.coverage;
  if (!coverage.supported) return;
  const product = state.selected.id;
  const year = Number(yearEl.value);
  const month = Number(monthEl.value) + 1;
  const band = coverage.band;
  const mode = coverage.time;
  const params = new URLSearchParams({product, year, month, band, time:mode});
  const key = params.toString();
  if (coverage.monthRequest?.key === key && coverage.monthRequest.seq === coverage.requestSeq) return;
  const seq = ++coverage.requestSeq;
  coverage.monthRequest = {key, seq};
  coverage.month = null;
  $('#coverage-status').textContent = '读取月度覆盖…';
  try {
    const payload = await json('/api/coverage/month?' + params);
    if (seq !== coverage.requestSeq || state.selected?.id !== product ||
        Number(yearEl.value) !== year || Number(monthEl.value) + 1 !== month || coverage.band !== band || coverage.time !== mode) return;
    if (payload.v !== 1) throw new Error('不支持的月度数据版本');
    if (!coverage.bands.length && payload.bands?.length) setCoverageBands(payload.bands);
    coverage.month = payload;
    $('#coverage-status').textContent = '';
    renderCoverageMonth();
  } catch (error) {
    if (seq === coverage.requestSeq) $('#coverage-status').textContent = `月度覆盖读取失败 · ${error.message}`;
  } finally {
    if (coverage.monthRequest?.seq === seq) coverage.monthRequest = null;
  }
}

function renderCoverageMonth() {
  const coverage = state.coverage;
  const payload = coverage.month;
  const year = Number(yearEl.value);
  const month = Number(monthEl.value) + 1;
  $('#coverage-month-title').textContent = `${year} 年 ${month} 月`;
  const grid = $('#month-grid');
  if (!payload) { grid.replaceChildren(); return; }
  const fragment = document.createDocumentFragment();
  const start = new Date(Date.UTC(year, month - 1, 1));
  for (let i = 0; i < start.getUTCDay(); i++) {
    const spacer = document.createElement('div');
    spacer.className = 'month-spacer';
    fragment.append(spacer);
  }
  const cadence = Number.parseInt(state.selected?.cadence, 10) || 0;
  for (const [dayNumber, officialState, indexing, mode, totals, hours] of payload.days) {
    const byBand = new Map(totals.map(row => [row[0], row]));
    const hasLocal = coverageTotalsHaveLocal(totals);
    const date = `${year}-${String(month).padStart(2, '0')}-${String(dayNumber).padStart(2, '0')}`;
    const button = document.createElement('button');
    button.type = 'button';
    button.className = `month-day${indexing ? ' indexing' : ''}`;
    button.dataset.day = date;
    const descriptions = coverage.bands.filter(band => !coverage.band || band === coverage.band).map(band => {
      const row = byBand.get(band);
      const status = coverageStatus(row, officialState, cadence, coverage.time === 'hourly', mode, hasLocal);
      return `${coverageBandName(band)} ${statusLabels[status] || status} ${row?.[coverage.time === 'hourly' ? 4 : 2] || 0}/${row?.[coverage.time === 'hourly' ? 3 : 1] || 0}`;
    });
    button.title = `${date} · UTC${indexing ? ' · 官方索引中' : ''}\n${descriptions.join(' · ')}`;
    button.setAttribute('aria-label', button.title);
    const ring = document.createElement('span');
    ring.className = 'month-ring';
    const segment = 360 / coverage.bands.length;
    const colors = [];
    for (const [index, band] of coverage.bands.entries()) {
      const row = byBand.get(band);
      const status = coverageStatus(row, officialState, cadence, coverage.time === 'hourly', mode, hasLocal);
      const begin = index * segment;
      const end = begin + segment - 0.6;
      if (coverage.band && coverage.band !== band) {
        colors.push(`#e4e8eb ${begin}deg ${end}deg`);
      } else {
        const color = {complete:'var(--green)', complete_official_gap:'var(--green)', partial:'var(--orange)',
          error:'var(--red)', processing:'var(--yellow)', missing:'#fff',
          official_missing:'#b5bec4', unknown:'var(--empty)'}[status] || 'var(--empty)';
        colors.push(`${color} ${begin}deg ${end}deg`);
      }
      colors.push(`#fff ${end}deg ${(index + 1) * segment}deg`);
    }
    ring.style.background = `conic-gradient(${colors.join(',')})`;
    const label = document.createElement('span');
    label.textContent = String(dayNumber);
    ring.append(label);
    button.append(ring);
    const count = document.createElement('small');
    count.className = 'month-band-count';
    if (coverage.band) {
      const selected = byBand.get(coverage.band);
      count.textContent = `${coverageBandName(coverage.band)} ${selected?.[coverage.time === 'hourly' ? 4 : 2] || 0}/${selected?.[coverage.time === 'hourly' ? 3 : 1] || 0}`;
    } else {
      const covered = totals.filter(row => row[2] > 0 || row[5] > 0).length;
      count.textContent = `${covered}/${coverage.bands.length} 波段`;
    }
    button.append(count);
    const bar = document.createElement('span');
    bar.className = 'month-hours';
    for (const [, expected, ok, partial, errors, processing] of hours) {
      const slot = document.createElement('i');
      const status = indexing && (officialState === 0 || officialState === 3) ? 'indexing' : officialState === 0 || officialState === 3 || (coverage.time === 'hourly' && mode !== 'grid') ? 'unknown' : officialState === 1 ? 'official_missing' :
        errors ? 'error' : processing ? 'processing' : !expected ? 'official_missing' :
        ok >= expected ? 'complete' : ok || partial || hasLocal ? 'partial' : 'missing';
      slot.className = `month-hour ${status}`;
      bar.append(slot);
    }
    button.append(bar);
    fragment.append(button);
  }
  grid.replaceChildren(fragment);
}

function moveCoverageMonth(delta) {
  const year = Number(yearEl.value);
  const month = Number(monthEl.value);
  const next = new Date(Date.UTC(year, month + delta, 1));
  if (![...yearEl.options].some(option => Number(option.value) === next.getUTCFullYear())) return;
  yearEl.value = String(next.getUTCFullYear());
  monthEl.value = String(next.getUTCMonth());
  if (next.getUTCFullYear() !== year) {
    persistFilters();
    loadYear(true);
  } else {
    loadCoverageMonth();
  }
}

async function openCoverageDay(day) {
  const coverage = state.coverage;
  const year = Number(yearEl.value);
  const parsed = new Date(`${day}T00:00:00Z`);
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day) || Number(day.slice(0, 4)) !== year ||
      !Number.isFinite(parsed.getTime()) || parsed.toISOString().slice(0, 10) !== day) return;
  const refreshing = coverage.day === day && coverage.view === 'day';
  const previous = coverage.day;
  if (!refreshing) coverage.hour = -1;
  coverage.day = day;
  coverage.dayData = null;
  coverage.view = 'day';
  coverage.fileSeq++;
  clearTimeout(coverage.poll);
  monthEl.value = String(Number(day.slice(5, 7)) - 1);
  closeDetail();
  renderCoverageShell();
  if (!refreshing) {
    updateCell(previous);
    updateCell(day);
  }
  $('#coverage-day-picker').value = day;
  $('#coverage-day-picker').min = `${year}-01-01`;
  $('#coverage-day-picker').max = `${year}-12-31`;
  $('#coverage-day-title').textContent = day;
  $('#coverage-files').replaceChildren();
  $('#coverage-day-summary').textContent = '读取覆盖率…';
  const product = state.selected.id;
  const seq = ++coverage.requestSeq;
  try {
    const payload = await json(`/api/coverage/day?product=${encodeURIComponent(product)}&day=${day}`);
    if (seq !== coverage.requestSeq || state.selected?.id !== product || coverage.day !== day) return;
    if (payload.v !== 1) throw new Error('不支持的日度数据版本');
    if (!coverage.bands.length && payload.bands?.length) setCoverageBands(payload.bands);
    coverage.dayData = payload;
    coverage.cells = new Map(payload.cells.map(cell => [`${cell[0]}:${cell[1]}`, cell]));
    renderCoverageDay();
  } catch (error) {
    if (seq === coverage.requestSeq) $('#coverage-day-summary').textContent = `日度覆盖读取失败 · ${error.message}`;
  }
}

function coverageDayColumns(day) {
  const hourly = state.coverage.time === 'hourly';
  if (day.mode === 'grid' && day.cadence > 0) {
    const minutes = hourly
      ? Array.from({length: 24}, (_, hour) => hour * 60)
      : Array.from({length: (state.coverage.hour < 0 ? 1440 : 60) / day.cadence}, (_, index) => Math.max(0, state.coverage.hour) * 60 + index * day.cadence);
    const byMinute = new Map();
    day.times.forEach(([ts, minute], index) => {
      if (minute < 0) return;
      if (!byMinute.has(minute)) byMinute.set(minute, []);
      byMinute.get(minute).push(index);
    });
    return minutes.map(minute => ({
      label: `${String(Math.floor(minute / 60)).padStart(2, '0')}:${String(minute % 60).padStart(2, '0')}`,
      indices: byMinute.get(minute) || [],
    }));
  }
  return day.times.map(([ts], index) => ({
    label: ts.slice(11, 16), indices: [index],
  })).filter(column => hourly ? column.label.endsWith(':00') : state.coverage.hour < 0 || Number(column.label.slice(0, 2)) === state.coverage.hour);
}

function coverageCellState(day, indices, band, hasLocal = coverageDayHasLocal(day)) {
  const cells = indices.map(index => state.coverage.cells.get(`${index}:${band}`)).filter(Boolean);
  const total = position => cells.reduce((sum, cell) => sum + cell[position], 0);
  const official = total(2), ok = total(3), errors = total(4), processing = total(5);
  const status = day.official_state !== 2 ? day.official_state === 1 ? 'official_missing' : 'unknown' :
    !official ? 'official_missing' : errors ? 'error' : processing ? 'processing' :
    ok >= official ? 'complete' : ok || hasLocal ? 'partial' : 'missing';
  return {status, official, ok, indices: cells.map(cell => cell[0])};
}

function coverageDayHours(day) {
  if (day.mode !== 'grid' || !(day.cadence > 0) || 60 % day.cadence !== 0) return [];
  const bands = state.coverage.band ? [state.coverage.band] : state.coverage.bands;
  const hasLocal = coverageDayHasLocal(day);
  const byMinute = new Map();
  day.times.forEach(([, minute], index) => {
    if (!byMinute.has(minute)) byMinute.set(minute, []);
    byMinute.get(minute).push(index);
  });
  return Array.from({length:24}, (_, hour) => {
    const slots = Array.from({length:state.coverage.time === 'hourly' ? 1 : 60 / day.cadence}, (_, step) => {
      const minute = hour * 60 + step * day.cadence;
      const states = bands.map(band => coverageCellState(day, byMinute.get(minute) || [], band, hasLocal).status);
      const status = ['error','processing','unknown','official_missing'].find(value => states.includes(value)) ||
        (states.every(value => value === 'complete') ? 'complete' : states.some(value => value === 'complete' || value === 'partial') ? 'partial' : 'missing');
      return {minute, status};
    });
    return {hour, slots, gaps:slots.filter(slot => slot.status === 'official_missing').length};
  });
}

function renderCoverageDayOverview(day) {
  const hours = coverageDayHours(day);
  const node = $('#coverage-day-overview');
  node.classList.toggle('hidden', !hours.length);
  const hourEl = $('#coverage-hour');
  for (let hour = 0; hour < 24; hour++) hourEl.options[hour + 1].text = `${String(hour).padStart(2, '0')}:00`;
  const fragment = document.createDocumentFragment();
  for (const {hour, slots, gaps} of hours) {
    const label = String(hour).padStart(2, '0');
    if (hourEl.options[hour + 1]) hourEl.options[hour + 1].text = `${label}:00${gaps ? ` · 官方缺 ${gaps}` : ''}`;
    const button = document.createElement('button');
    button.type = 'button';
    button.className = `day-hour${state.coverage.time !== 'hourly' && hour === state.coverage.hour ? ' selected' : ''}`;
    button.dataset.hour = String(hour);
    button.disabled = state.coverage.time === 'hourly';
    const missing = slots.filter(slot => slot.status === 'official_missing').map(slot => `${label}:${String(slot.minute % 60).padStart(2, '0')}`);
    button.title = `${label}:00 UTC${missing.length ? ' · 官方缺时次 ' + missing.join(', ') : ''}`;
    button.setAttribute('aria-label', button.title);
    const title = document.createElement('span');
    title.textContent = label;
    const strip = document.createElement('span');
    strip.className = 'day-hour-slots';
    strip.style.gridTemplateColumns = `repeat(${slots.length},1fr)`;
    for (const slot of slots) {
      const cell = document.createElement('i');
      cell.className = `day-hour-slot ${slot.status}`;
      cell.title = `${label}:${String(slot.minute % 60).padStart(2, '0')} UTC · ${statusLabels[slot.status] || slot.status}`;
      strip.append(cell);
    }
    button.append(title, strip);
    button.addEventListener('click', () => {
      state.coverage.hour = hour;
      $('#coverage-files').replaceChildren();
      renderCoverageDay();
    });
    fragment.append(button);
  }
  node.replaceChildren(fragment);
  return hours.reduce((sum, hour) => sum + hour.gaps, 0);
}

function renderCoverageDay() {
  const coverage = state.coverage;
  const day = coverage.dayData;
  if (!day) return;
  const summary = $('#coverage-day-summary');
  summary.textContent = day.official_state === 0 ? (day.indexing ? '官方索引中' : '待官方索引') :
    day.official_state === 1 ? '官方未发布 · UTC 时次' :
    day.official_state === 3 ? '波段文件名无法识别 · 待核查' :
    `${day.times.length} 个实际时次 · ${day.cells.length} 个波段时次 · 时间轴为 UTC`;
  const hourEl = $('#coverage-hour');
  if (!hourEl.options.length) {
    hourEl.add(new Option('全天', '-1'));
    for (let hour = 0; hour < 24; hour++) hourEl.add(new Option(`${String(hour).padStart(2, '0')}:00`, String(hour)));
  }
  hourEl.value = String(coverage.time === 'hourly' ? -1 : coverage.hour);
  hourEl.disabled = coverage.time === 'hourly';
  const gaps = renderCoverageDayOverview(day);
  if (gaps && day.official_state === 2) summary.textContent += ` · 全天官方缺时次 ${gaps}`;
  const columns = coverageDayColumns(day);
  const matrix = $('#coverage-matrix');
  const fullDay = coverage.hour < 0 || coverage.time === 'hourly';
  matrix.classList.toggle('full-day', fullDay);
  if (fullDay) {
    renderCoverageTimelines(day, columns);
    return;
  }
  matrix.style.minWidth = '';
  matrix.style.gridTemplateColumns = `70px repeat(${Math.max(1, columns.length)},20px)`;
  const fragment = document.createDocumentFragment();
  const first = document.createElement('span');
  first.className = 'matrix-label';
  first.textContent = '波段 / UTC';
  fragment.append(first);
  for (const column of columns) {
    const header = document.createElement('span');
    header.className = 'matrix-header';
    header.textContent = column.label.slice(-2);
    header.title = `${column.label} UTC`;
    fragment.append(header);
  }
  const bands = coverage.band ? [coverage.band] : coverage.bands;
  const hasLocal = coverageDayHasLocal(day);
  for (const band of bands) {
    const label = document.createElement('span');
    label.className = 'matrix-label';
    label.textContent = coverageBandName(band);
    fragment.append(label);
    for (const column of columns) {
      const {status, official, ok, indices} = coverageCellState(day, column.indices, band, hasLocal);
      const cell = document.createElement('button');
      cell.type = 'button';
      cell.className = `matrix-cell ${status}`;
      cell.title = `${coverageBandName(band)} · ${column.label} UTC · ${statusLabels[status] || status} · ${ok}/${official} 文件`;
      cell.dataset.band = String(band);
      cell.dataset.indices = indices.join(',');
      fragment.append(cell);
    }
  }
  matrix.replaceChildren(fragment);
}

function renderCoverageTimelines(day, columns) {
  const matrix = $('#coverage-matrix');
  const labelWidth = 96, slotWidth = 3, slotGap = 1;
  matrix.style.gridTemplateColumns = `${labelWidth}px minmax(744px,1fr)`;
  const fragment = document.createDocumentFragment();
  const heading = document.createElement('span');
  heading.className = 'matrix-label';
  heading.textContent = '波段 / UTC';
  const axis = document.createElement('span');
  axis.className = 'coverage-time-axis';
  for (const hour of [0,4,8,12,16,20,24]) {
    const label = document.createElement('span');
    label.textContent = String(hour).padStart(2,'0') + ':00';
    axis.append(label);
  }
  fragment.append(heading, axis);
  const bands = state.coverage.band ? [state.coverage.band] : state.coverage.bands;
  const hasLocal = coverageDayHasLocal(day);
  const fixed = day.mode === 'grid' && day.cadence > 0 && 1440 % day.cadence === 0;
  matrix.style.minWidth = `${labelWidth + Math.max(744, fixed ? columns.length * (slotWidth + slotGap) - slotGap : 0)}px`;
  for (const band of bands) {
    const label = document.createElement('span');
    label.className = 'matrix-label';
    label.textContent = coverageBandName(band);
    const track = document.createElement('div');
    track.className = `band-track ${fixed ? 'fixed' : 'events'}${day.official_state === 1 ? ' official_missing' : day.official_state !== 2 ? ' unknown' : ''}`;
    track.dataset.band = String(band);
    if (fixed) track.style.gridTemplateColumns = `repeat(${Math.max(1, columns.length)},minmax(${slotWidth}px,1fr))`;
    for (const column of columns) {
      const {status, official, ok, indices} = coverageCellState(day, column.indices, band, hasLocal);
      const cell = document.createElement('button');
      cell.type = 'button';
      cell.className = `matrix-cell band-slot ${status}`;
      cell.dataset.band = String(band);
      cell.dataset.indices = indices.join(',');
      cell.title = `${coverageBandName(band)} · ${column.label} UTC · ${statusLabels[status] || status} · ${ok}/${official} 文件`;
      cell.setAttribute('aria-label', cell.title);
      if (fixed) {
        cell.dataset.minute = String(Number(column.label.slice(0,2)) * 60 + Number(column.label.slice(3,5)));
      } else {
        // Sparse products have markers at actual times, never synthetic gaps.
        if (!official) continue;
        const timestamp = day.times[column.indices[0]]?.[0];
        const instant = new Date(timestamp);
        const seconds = instant.getUTCHours() * 3600 + instant.getUTCMinutes() * 60 + instant.getUTCSeconds() + instant.getUTCMilliseconds() / 1000;
        cell.style.left = `${seconds / 864}%`;
        cell.dataset.timestamp = timestamp;
        cell.title = `${coverageBandName(band)} · ${timestamp} · ${statusLabels[status] || status} · ${ok}/${official} 文件`;
        cell.setAttribute('aria-label', cell.title);
      }
      track.append(cell);
    }
    fragment.append(label, track);
  }
  matrix.replaceChildren(fragment);
}

async function showCoverageFiles(indices, band) {
  const coverage = state.coverage;
  const day = coverage.dayData;
  const node = $('#coverage-files');
  const seq = ++coverage.fileSeq;
  node.replaceChildren();
  if (!day || !indices.length) {
    node.textContent = '该波段与时次没有官方文件';
    return;
  }
  const heading = document.createElement('strong');
  heading.textContent = `${coverageBandName(band)} · ${day.day}`;
  node.append(heading);
  let selector;
  if (indices.length > 1) {
    selector = document.createElement('select');
    selector.setAttribute('aria-label', '实际采集时间');
    for (const index of indices) selector.add(new Option(displayTime(day.times[index][0]), String(index)));
    node.append(selector);
  }
  const list = document.createElement('div');
  node.append(list);
  async function load(index) {
    const current = ++coverage.fileSeq;
    list.textContent = '读取文件…';
    const slot = day.times[index]?.[0];
    if (!slot) { list.textContent = '时次无效'; return; }
    try {
      const params = new URLSearchParams({product:state.selected.id, slot, band});
      const payload = await json('/api/coverage/files?' + params);
      if (current !== coverage.fileSeq || coverage.dayData !== day) return;
      const fragment = document.createDocumentFragment();
      for (const file of payload.files || []) {
        const row = document.createElement('div');
        row.className = 'coverage-file';
        const name = document.createElement('code');
        name.textContent = file.filename;
        const size = document.createElement('span');
        size.textContent = `${(file.size / 1048576).toFixed(1)} MiB`;
        const status = document.createElement('span');
        status.textContent = {ok:'齐全', error:'错误', processing:'处理', missing:'缺失'}[file.state] || file.state;
        row.append(name, size, status);
        fragment.append(row);
      }
      list.replaceChildren(fragment);
      if (!payload.files?.length) list.textContent = '该时次没有官方文件';
    } catch (error) {
      if (current === coverage.fileSeq) list.textContent = `文件读取失败 · ${error.message}`;
    }
  }
  if (selector) selector.addEventListener('change', () => load(Number(selector.value)));
  if (seq === coverage.fileSeq) load(indices[0]);
}

function displayDay(timestamp) {
  const value = new Date(timestamp);
  if (state.displayZone === 'BJT') value.setUTCHours(value.getUTCHours() + 8);
  return value.toISOString().slice(0, 10);
}

function displayTime(timestamp) {
  const value = new Date(timestamp);
  if (state.displayZone === 'BJT') value.setUTCHours(value.getUTCHours() + 8);
  return value.toISOString().slice(11, 19);
}

async function openDay(day, schedulePoll = false) {
  clearTimeout(state.dayPoll);
  if (!state.selected) return;
  const product = state.selected.id;
  const seq = ++state.detailSeq;
  const current = () => seq === state.detailSeq && state.selected?.id === product && day.startsWith(yearEl.value + '-');
  let item;
  try {
    const params = new URLSearchParams({product, day});
    appendCalendarRevisionParams(params, state.selected);
    item = await json('/api/day?' + params);
  } catch (error) {
    if (!current()) return;
    detailEl.classList.remove('hidden');
    $('#detail-day').textContent = `${day} · ${state.displayZone}`;
    $('#detail-summary').textContent = `读取失败 · ${error.message}`;
    $('#timeline').replaceChildren();
    $('#granule-list').replaceChildren();
    return;
  }
  if (!current()) return;
  detailEl.classList.remove('hidden');
  detailEl.dataset.day = day;
  $('#detail-day').textContent = `${day} · ${state.displayZone}`;
  const official = item.official_day;
  const status = archiveRangeStatus(state.selected, day) || state.dayState.get(day)?.status;
  const localFiles = (item.slots || []).reduce((sum, slot) => sum + (slot.local?.length || 0), 0);
  $('#detail-summary').textContent = official
    ? `${item.slots.length} 个时次 · 官方资产 ${official.asset_count} · 本地文件 ${localFiles}${item.official_gap_count ? ` · 官方缺时次 ${item.official_gap_count}` : ''}`
    : (['outside', 'official_missing', 'no_revision'].includes(status) ? statusLabels[status]
      : item.indexing ? '官方索引中…' : '尚未生成官方索引');
  const pending = pendingMAAPLabel(state.selected, day);
  if (pending) $('#detail-summary').textContent += ' · ' + pending;
  renderTimeline(item);
  renderGranules(item.slots || []);
  if (schedulePoll && item.indexing && !official) ensureIndexStream(product, Number(yearEl.value || defaultYear()));
}

function renderTimeline(day) {
  const timeline = $('#timeline');
  timeline.replaceChildren();
  const interval = Number(day.cadence_minutes || 0);
  const slots = day.slots || [];
  if (day.timeline_mode === 'grid' && interval > 0 && 1440 % interval === 0) {
    const total = 1440 / interval;
    const by = new Map();
    for (const slot of slots) {
	  if (!slot.nominal_slot) continue;
      const date = new Date(slot.nominal_slot);
      const minute = date.getUTCHours() * 60 + date.getUTCMinutes();
	  const index = Math.round(minute / interval) % total;
	  if (!by.has(index)) by.set(index, []);
	  by.get(index).push(slot);
    }
    const grid = document.createElement('div');
    grid.className = 'slots';
    grid.style.gridTemplateColumns = `repeat(${total},minmax(4px,1fr))`;
    for (let i = 0; i < total; i++) {
	  const group = by.get(i) || [];
      const cell = document.createElement('i');
      const hourly = i % (60 / interval) === 0;
	  const status = ['error','processing','partial','missing','official_missing','unknown','complete'].find(value => group.some(slot => slot.status === value))
	    || (day.indexing && !day.official_day ? 'indexing' : day.official_day ? 'official_missing' : 'unknown');
      cell.className = `slot c ${status}${hourly ? ' hourly' : ''}`;
      const minute = i * interval;
	  cell.title = `${String(Math.floor(minute / 60)).padStart(2,'0')}:${String(minute % 60).padStart(2,'0')} · ${statusLabels[status] || status}` +
	    (group.length ? ` · 实际 ${group.map(slot => displayTime(slot.slot)).join(', ')}` : '');
      grid.append(cell);
    }
    timeline.append(grid);
    return;
  }
  for (const slot of slots) {
    const [hour, minute, second] = displayTime(slot.slot).split(':').map(Number);
    const pos = (hour * 3600 + minute * 60 + second) / 86400 * 100;
    const marker = document.createElement('i');
	marker.className = `event-slot c ${slot.status}`;
    marker.style.left = `${Math.max(0, Math.min(100, pos)).toFixed(4)}%`;
    marker.title = `${displayTime(slot.slot)} · ${statusLabels[slot.status] || slot.status}`;
    timeline.append(marker);
  }
}

function renderGranules(slots) {
  const list = $('#granule-list');
  list.replaceChildren();
  for (const slot of slots.slice(0, 80)) {
    const first = slot.official?.[0];
    const local = slot.local?.length || 0;
    const officialAssets = (slot.official || []).reduce((sum, row) => sum + (row.asset_count || 0), 0);
    const row = document.createElement('div');
    row.className = 'granule-row';
	const nominal = slot.nominal_slot && slot.nominal_slot !== slot.slot ? ` → ${displayTime(slot.nominal_slot).slice(0, 5)}` : '';
	row.innerHTML = `<time>${esc(displayTime(slot.slot) + nominal)}</time><span>${local} / ${officialAssets} 文件</span><code title="${esc(first?.filename || '')}">${esc(first?.filename || statusLabels[slot.status] || slot.status)}</code>`;
    list.append(row);
  }
  if (slots.length > 80) {
    const row = document.createElement('div');
    row.className = 'granule-row';
    row.textContent = `另有 ${slots.length - 80} 个时次未展开显示`;
    list.append(row);
  }
}

function closeDetail() {
  state.detailSeq++;
  clearTimeout(state.dayPoll);
  detailEl.classList.add('hidden');
  delete detailEl.dataset.day;
}

function showTip(event, cell, layout) {
  tipEl.textContent = layout.overview ? cell.getAttribute('aria-label') : dayTip(cell.dataset.day, layout.days, layout.product);
  tipEl.classList.remove('hidden');
  moveTip(event);
}

function moveTip(event) {
  tipEl.style.transform = `translate(${event.clientX + 12}px, ${event.clientY + 12}px)`;
}

function hideTip() {
  tipEl.classList.add('hidden');
}

function downloadSources() {
  const routes = new Map();
  for (const source of state.sources) {
    if (source.access) routes.set(source.access.id, source.access);
  }
  return [...routes.values()];
}

function accessSource(id) {
  return state.sources.find(source => source.access?.id === id)?.access;
}

function accessSourceName(id) {
  return accessSource(id)?.name || state.sources.find(source => source.id === id)?.name || sourceFamilyLabels[id] || id;
}

function renderSources() {
  const rows = downloadSources().map(source => {
    const endpoints = source.downloads.map((endpoint, index) => {
      const preference = source.downloads.length > 1 && index === 0 ? '<span class="source-preference">优先</span>' : '';
      return `<div class="source-endpoint"><span title="${esc(endpoint.host)}">${esc(endpoint.name)}</span>${preference}<span class="source-auth">${esc(credentialTypeName(endpoint.credential_kind))}</span></div>`;
    }).join('');
    return `<tr><th scope="row">${esc(source.name)}</th><td>${esc(source.catalog)}</td><td>${endpoints}</td></tr>`;
  });
  $('#sources').innerHTML = rows.join('') || '<tr><td colspan="3">暂无数据源</td></tr>';
}

const familyCatalogCache = new Map();

function applyCatalog(payload, family, saved = readFamilyFilters(family)) {
  const changed = state.catalogFamily !== family;
  state.catalogFamily = family;
  state.calendarHydrated = true;
  if (family === 'earthcare' && payload) {
    familyCatalogCache.delete(family);
    state.calendarOverview.filter = null;
  }
  if (!familyCatalogCache.has(family)) {
    familyCatalogCache.set(family, (payload || []).map(row => {
      const product = normalizeCatalogProduct(row);
      return {
        id: product.product_key,
        source_id: product.source_id,
        satellite: product.satellite,
        instrument: product.instrument,
        level: catalogLevel(product.source_id, product.level),
        product: product.data_type,
        cadence: product.cadence,
        metadata: {
          ...(product.metadata || {}),
          official_id: product.official_id || '',
          title: product.display_name || product.data_type,
          spatial_resolution: product.resolution || '',
          version: productVersion(product),
          area_type: product.area_type || '',
          catalog_source: product.catalog_source || '',
          product_count: product.product_count ? String(product.product_count) : '',
          local_covered: Boolean(product.local_covered),
          first_day: product.first_day || '',
          last_day: product.last_day || '',
        },
        archived_revisions: product.archived_revisions || {},
        pending_maap_files: product.pending_maap_files,
      };
    }));
  }
  state.collections = familyCatalogCache.get(family).filter(distributorOnline);
  if (changed) for (const select of [satelliteEl, instrumentEl, levelEl, areaEl, resolutionEl, versionEl, distributorEl, productEl]) select.value = '';
  const restored = savedFamily(saved) === family ? {...saved, level: catalogLevel(family, saved.level)} : {};
  if (!Object.hasOwn(restored, 'satellite') && restored.source) {
    restored.satellite = state.sources.find(item => item.id === restored.source)?.name || '';
  }
  setCatalogLoading(false);
  rebuildFilters('source', false, restored);
  const year = (restored.version || restored.product === ALL_PRODUCTS) && restored.product === productEl.value ? restored.year : undefined;
  updateSelectedProduct({year});
}

function applySources(sources, preferred) {
  state.sources = sources;
  const families = sourceFamilies();
  sourceEl.replaceChildren();
  for (const family of families) sourceEl.add(new Option(family.label, family.id));
  if (families.some(item => item.id === preferred)) sourceEl.value = preferred;
  else if (families.some(item => item.id === 'goes')) sourceEl.value = 'goes';
  sourceEl.disabled = !families.length;
  if ($('#catalog-view').classList.contains('active')) renderSources();
  if ($('#downloads-view').classList.contains('active')) initializeDownloadSubmit();
}

async function loadSources(hydrateCalendar = ($('#calendar-view')?.classList?.contains('active') ?? true), requestedFamily) {
  const preferred = requestedFamily || savedFamily() || 'goes';
  if (!hydrateCalendar) {
    const payload = await json('/api/v1/sources');
    applySources(payload.sources || [], sourceEl.value || preferred);
    if ($('#calendar-view').classList.contains('active') && !state.catalogRequest) loadCatalog();
    return;
  }

  const request = beginCatalogLoad(preferred);
  const products = [];
  let family, done = false;
  try {
    await streamNDJSON('/api/products?bootstrap=1&stream=1&family=' + encodeURIComponent(preferred), batch => {
      if (state.catalogRequest !== request) return;
      for (const row of batch) {
        if (row.error) throw new Error(row.error);
        if (Array.isArray(row.sources)) {
          family = row.family;
          applySources(row.sources, family);
        } else if (row.done) {
          done = true;
        } else if (row.product_key) {
          products.push(row);
        }
      }
    }, {signal: request.signal, flushOnRead: true});
    if (state.catalogRequest !== request) return;
    if (family === undefined || !done) throw new Error('目录连接中断');
    applyCatalog(products, family);
  } catch (error) {
    if (state.catalogRequest === request) showCatalogError(error, () => family ? loadCatalog() : loadSources());
  } finally {
    if (state.catalogRequest === request) state.catalogRequest = null;
  }
}

function beginCatalogLoad(family) {
  state.catalogRequest?.abort();
  const request = new AbortController();
  state.catalogRequest = request;
  stopCalendarOverviewRequest();
  state.selected = null;
  state.collections = [];
  state.calendarHydrated = false;
  resetCalendarYear();
  $('#year-product-heading').textContent = '';
  $('#satellite-year-calendars').replaceChildren();
  const saved = readFamilyFilters(family);
  const [source_id, product] = String(saved.product || '').split(':', 2);
  const banded = source_id && product ? bandCoverageSupported({source_id, product}) : family === 'goes' || family === 'himawari';
  configureYearFrame(yearFrameEl, yearMonthsEl, Number(yearEl.value || defaultYear()), banded);
  yearFrameEl.hidden = saved.product === ALL_PRODUCTS && banded;
  showYearSkeleton(gridEl);
  $('#year-layout').classList.remove('hidden');
  setCatalogLoading(true);
  $('#product-title').textContent = '读取产品目录…';
  $('#product-meta').textContent = '';
  $('#product-details').classList.add('hidden');
  $('#coverage-status').textContent = '';
  return request;
}

async function loadCatalog() {
  const family = sourceEl.value;
  if (family === 'earthcare') return loadSources(true, family);
  const request = beginCatalogLoad(family);
  try {
    if (familyCatalogCache.has(family)) {
      applyCatalog(null, family);
      return;
    }
    const sources = familySources(family).map(item => item.id);
    const products = sources.length
      ? await streamNDJSON('/api/products?stream=1&sources=' + encodeURIComponent(sources.join(',')), null, {signal: request.signal})
      : [];
    if (state.catalogRequest === request && family === sourceEl.value) applyCatalog(products, family);
  } catch (error) {
    if (state.catalogRequest === request) showCatalogError(error, loadCatalog);
  } finally {
    if (state.catalogRequest === request) state.catalogRequest = null;
  }
}

function showCatalogError(error, retry) {
  setCatalogLoading(false);
  finishYearFrame(gridEl);
  $('#product-title').textContent = '产品目录读取失败';
  renderCalendarFailure(error.message, retry);
}

function setCatalogLoading(loading) {
  $('.controls').setAttribute('aria-busy', String(loading));
  for (const node of [satelliteEl, instrumentEl, levelEl, areaEl, resolutionEl, versionEl, distributorEl, productEl, yearEl, monthEl, timezoneEl]) node.disabled = loading || (node === distributorEl && sourceEl.value !== 'earthcare');
  $('#query-month').disabled = loading;
  $('#clear-calendar').disabled = loading;
}

function restoreSelect(node, value) {
  if (value !== undefined && value !== null && [...node.options].some(option => option.value === value)) node.value = value;
}

function readFilters() {
  try { return JSON.parse(localStorage.getItem(FILTER_KEY) || '{}'); } catch { return {}; }
}

function readFamilyFilters(family) {
  try {
    const saved = JSON.parse(localStorage.getItem(FAMILY_FILTER_KEY) || '{}');
    if (saved?.[family] && typeof saved[family] === 'object') return saved[family];
  } catch {}
  const legacy = readFilters();
  return savedFamily(legacy) === family ? legacy : {};
}

function rememberedCalendarYear(product) {
  try {
    const saved = JSON.parse(localStorage.getItem(CALENDAR_YEARS_KEY) || '{}');
    const value = String(saved?.[product] || '');
    return [...yearEl.options].some(option => option.value === value) ? value : '';
  } catch { return ''; }
}

function selectCalendarYear(product) {
  for (const option of yearEl.options) option.text = option.value;
  const latest = selectedCalendarProducts().map(item => item.metadata?.last_day || '').sort().at(-1);
  const year = rememberedCalendarYear(product?.id) || latest?.slice(0, 4) || String(defaultYear());
  restoreSelect(yearEl, year);
}

function renderArchiveIndex() {
  const status = state.archiveIndex;
  const node = $('#archive-index-status');
  node.classList.toggle('hidden', !state.selected || state.selected.metadata?.availability_mode === 'on-demand');
  const connection = state.indexConnection === 'reconnecting' ? ' · 实时状态重连中' : '';
  if (!status) {
    $('#archive-scan-state').textContent = '读取索引状态…' + connection;
    $('#archive-product-state').textContent = '';
    return;
  }
  const scan = status.scan || {};
  const text = scan.state === 'running' ? `归档扫描中 · 已扫描 ${scan.observed_files || 0} 个文件` :
    scan.state === 'error' ? `归档扫描失败 · ${scan.last_error || '等待重试'}` :
    scan.state === 'ready' ? `归档扫描完成 · ${downloadTimestamp(scan.scanned_at, 'BJT')}` : '归档等待扫描';
  $('#archive-scan-state').textContent = text + connection;
  const details = [`本地已索引 ${status.files || 0} 个文件`, `${status.year} 年 ${status.year_files || 0} 个文件`, `官方已索引 ${status.official_days || 0} 天`];
  if (selectedCalendarProducts().length > 1) details.unshift(calendarProductLabel(state.selected));
  if (status.first_day) details.push(`数据日期 ${status.first_day} 至 ${status.last_day} UTC`);
  if (status.running_days) details.push(`官方索引中 ${status.running_days} 天`);
  if (status.queued_days) details.push(`排队 ${status.queued_days} 天`);
  if (status.retry_days) details.push(`退避重试 ${status.retry_days} 天`);
  if (scan.skipped_paths?.length) details.push(`跳过 ${scan.skipped_paths.length} 个不可读目录`);
  $('#archive-product-state').textContent = details.join(' · ');
}

function changeCalendarYear(manual = true) {
  if (manual && state.selected) {
    let saved = {};
    try { saved = JSON.parse(localStorage.getItem(CALENDAR_YEARS_KEY) || '{}') || {}; } catch {}
    if (typeof saved !== 'object' || Array.isArray(saved)) saved = {};
    saved[state.selected.id] = yearEl.value;
    localStorage.setItem(CALENDAR_YEARS_KEY, JSON.stringify(saved));
  }
  fitYearCalendar();
  persistFilters();
  loadYear(true);
}

function persistFilters() {
  if (!state.selected && !allCalendarProducts()) return;
  const family = state.catalogFamily || sourceEl.value;
  const record = {
    family,
    source: state.selected?.source_id || '',
    satellite: satelliteEl.value,
    instrument: instrumentEl.value,
    level: levelEl.value,
    area: areaEl.value,
    resolution: resolutionEl.value,
    version: versionEl.value,
    distributor: distributorEl.value || (family === 'earthcare' ? 'all' : ''),
    product: productEl.value,
    year: yearEl.value,
    month: monthEl.value,
    timezone: state.displayZone,
  };
  let families = {};
  try { families = JSON.parse(localStorage.getItem(FAMILY_FILTER_KEY) || '{}') || {}; } catch {}
  if (typeof families !== 'object' || Array.isArray(families)) families = {};
  families[family] = record;
  localStorage.setItem(FAMILY_FILTER_KEY, JSON.stringify(families));
  localStorage.setItem(FILTER_KEY, JSON.stringify(record));
}

function resetFilters() {
  localStorage.removeItem(FILTER_KEY);
  localStorage.removeItem(FAMILY_FILTER_KEY);
  localStorage.removeItem(CALENDAR_YEARS_KEY);
  if ([...sourceEl.options].some(item => item.value === 'goes')) sourceEl.value = 'goes';
  else sourceEl.selectedIndex = 0;
  yearEl.value = String(defaultYear());
  monthEl.value = String(new Date().getUTCMonth());
  versionEl.value = '';
  distributorEl.value = '';
  loadCatalog();
}

function monitorNumber(object, key) {
  const value = object?.[key];
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function monitorValue(value, unit = '', digits = 0) {
  if (!Number.isFinite(value)) return '—';
  return value.toFixed(digits) + unit;
}

function monitorMean(values) {
  const valid = values.filter(Number.isFinite);
  if (!valid.length) return null;
  return valid.reduce((sum, value) => sum + value, 0) / valid.length;
}

function monitorMedian(values) {
  const valid = values.filter(Number.isFinite).sort((a, b) => a - b);
  if (!valid.length) return null;
  const middle = Math.floor(valid.length / 2);
  return valid.length % 2 ? valid[middle] : (valid[middle - 1] + valid[middle]) / 2;
}

function monitorTone(link) {
  const latest = link?.latest;
  if (!latest?.sampled_at) return 'stale';
  const age = Date.now() - new Date(latest.sampled_at).getTime();
  if (!Number.isFinite(age) || age > 90_000) return 'stale';
  const loss = monitorNumber(latest, 'loss_pct');
  const latency = monitorNumber(latest, 'latency_ms');
  const jitter = monitorNumber(latest, 'jitter_ms');
  if ((loss != null && loss >= 25) || (latency != null && latency >= 900)) return 'bad';
  if ((loss != null && loss > 0) || (latency != null && latency >= 450) || (jitter != null && jitter >= 100)) return 'warn';
  return 'ok';
}

function monitorToneLabel(tone) {
  return {ok: '正常', warn: '波动', bad: '异常', stale: '待采样'}[tone] || tone;
}

function monitorClock(value) {
  if (!value) return '—';
  const date = new Date(value);
  if (!Number.isFinite(date.getTime())) return '—';
  date.setUTCHours(date.getUTCHours() + 8);
  return date.toISOString().slice(11, 16) + ' BJT';
}

function monitorSpark(points = []) {
  const values = points.map(point => monitorNumber(point, 'latency_ms')).filter(Number.isFinite);
  if (values.length < 2) {
    return '<svg viewBox="0 0 240 36" preserveAspectRatio="none"><line class="spark-base" x1="0" y1="30" x2="240" y2="30"/></svg>';
  }
  const width = 240;
  const height = 36;
  const min = Math.min(...values);
  const max = Math.max(...values);
  const span = Math.max(1, max - min);
  const coords = values.map((value, index) => {
    const x = index * width / Math.max(1, values.length - 1);
    const y = 29 - ((value - min) / span) * 23;
    return [x, y];
  });
  const line = coords.map(([x, y], index) => (index ? 'L' : 'M') + x.toFixed(1) + ',' + y.toFixed(1)).join(' ');
  const area = line + ' L' + width + ',32 L0,32 Z';
  const last = coords[coords.length - 1];
  return '<svg viewBox="0 0 ' + width + ' ' + height + '" preserveAspectRatio="none">' +
    '<line class="spark-base" x1="0" y1="30" x2="' + width + '" y2="30"/>' +
    '<path class="spark-area" d="' + area + '"/>' +
    '<path class="spark-line" d="' + line + '"/>' +
    '<circle class="spark-last" cx="' + last[0].toFixed(1) + '" cy="' + last[1].toFixed(1) + '" r="2.3"/>' +
    '</svg>';
}

function monitorChart(points, key, fixedMax = null) {
  const entries = (points || []).map(point => ({
    time: new Date(point.sampled_at).getTime(),
    value: monitorNumber(point, key),
  })).filter(item => Number.isFinite(item.time) && Number.isFinite(item.value));
  if (!entries.length) return '<div class="pool-empty">等待历史样本</div>';
  const width = 600;
  const height = 148;
  const left = 32;
  const right = 8;
  const top = 8;
  const bottom = 8;
  const plotWidth = width - left - right;
  const plotHeight = height - top - bottom;
  const t0 = entries[0].time;
  const t1 = Math.max(t0 + 1, entries[entries.length - 1].time);
  const observedMax = Math.max(...entries.map(item => item.value));
  const maxValue = fixedMax ?? Math.max(1, observedMax * 1.15);
  const bucketMS = Math.max(1, Number(state.monitor.payload?.bucket_seconds || 15) * 1000);
  let path = '';
  let previousTime = null;
  let lastCoord = null;
  for (const item of entries) {
    const x = left + ((item.time - t0) / (t1 - t0)) * plotWidth;
    const y = top + (1 - Math.min(maxValue, Math.max(0, item.value)) / maxValue) * plotHeight;
    const command = previousTime != null && item.time - previousTime <= bucketMS * 2.5 ? 'L' : 'M';
    path += command + x.toFixed(1) + ',' + y.toFixed(1) + ' ';
    previousTime = item.time;
    lastCoord = [x, y];
  }
  const grids = [0, .25, .5, .75, 1].map(ratio => {
    const y = top + ratio * plotHeight;
    return '<line class="chart-grid" x1="' + left + '" y1="' + y.toFixed(1) + '" x2="' + (width-right) + '" y2="' + y.toFixed(1) + '"/>';
  }).join('');
  const topLabel = fixedMax === 100 ? '100%' : Math.round(maxValue) + ' ms';
  const startLabel = monitorClock(new Date(t0).toISOString());
  const endLabel = monitorClock(new Date(t1).toISOString());
  const dot = lastCoord
    ? '<circle class="chart-dot" cx="' + lastCoord[0].toFixed(1) + '" cy="' + lastCoord[1].toFixed(1) + '" r="3"/>'
    : '';
  return '<div class="monitor-chart-plot">' +
    '<svg viewBox="0 0 ' + width + ' ' + height + '" preserveAspectRatio="none">' +
    grids +
    '<line class="chart-cursor" x1="0" y1="' + top + '" x2="0" y2="' + (top + plotHeight) + '" visibility="hidden" stroke="#57606a" stroke-width="1" stroke-dasharray="2 2" vector-effect="non-scaling-stroke"/>' +
    '<path class="chart-line" d="' + path.trim() + '"/>' + dot + '</svg>' +
    '<span class="monitor-chart-max">' + esc(topLabel) + '</span>' +
    '<span class="monitor-chart-tip hidden" style="position:absolute;right:6px;top:2px;background:#fff;border:1px solid #d0d7de;border-radius:4px;padding:1px 6px;font-size:11px;color:#24292f;pointer-events:none;font-variant-numeric:tabular-nums"></span>' +
    '</div>' +
    '<div class="monitor-chart-time"><span>' + esc(startLabel) + '</span><span>' + esc(endLabel) + '</span></div>';
}

function bindMonitorChartHover(container, points, key, fixedMax = null) {
  const svg = container?.querySelector?.('svg');
  const cursor = container?.querySelector?.('.chart-cursor');
  const tip = container?.querySelector?.('.monitor-chart-tip');
  if (!svg || !cursor || !tip || typeof svg.addEventListener !== 'function') return;
  const entries = (points || []).map(point => ({
    time: new Date(point.sampled_at).getTime(),
    value: monitorNumber(point, key),
  })).filter(item => Number.isFinite(item.time) && Number.isFinite(item.value));
  if (!entries.length) return;
  const width = 600, left = 32, right = 8, plotWidth = width - left - right;
  const t0 = entries[0].time;
  const t1 = Math.max(t0 + 1, entries[entries.length - 1].time);
  const unit = fixedMax === 100 ? '%' : ' ms';
  const digits = fixedMax === 100 ? 0 : 1;
  svg.addEventListener('pointermove', event => {
    const bounds = svg.getBoundingClientRect();
    if (!(bounds.width > 0)) return;
    const ratio = Math.max(0, Math.min(1, ((event.clientX - bounds.left) / bounds.width * width - left) / plotWidth));
    const target = t0 + ratio * (t1 - t0);
    let nearest = entries[0];
    for (const item of entries) if (Math.abs(item.time - target) < Math.abs(nearest.time - target)) nearest = item;
    const xx = left + ((nearest.time - t0) / (t1 - t0)) * plotWidth;
    cursor.setAttribute('x1', xx.toFixed(1));
    cursor.setAttribute('x2', xx.toFixed(1));
    cursor.setAttribute('visibility', 'visible');
    tip.textContent = `${monitorClock(new Date(nearest.time).toISOString())} · ${monitorValue(nearest.value, unit, digits)}`;
    tip.classList.remove('hidden');
  });
  svg.addEventListener('pointerleave', () => {
    cursor.setAttribute('visibility', 'hidden');
    tip.classList.add('hidden');
  });
}

function renderMonitorDetail(link) {
  const node = $('#monitor-detail');
  if (!link) {
    node.classList.add('hidden');
    return;
  }
  const tone = monitorTone(link);
  const latest = link.latest || {};
  node.classList.remove('hidden');
  $('#monitor-detail-title').textContent = link.name;
  $('#monitor-detail-target').textContent = '服务节点 → ' + link.target + ':' + link.port + (latest.resolved_ip ? ' · ' + latest.resolved_ip : '');
  const stateNode = $('#monitor-detail-state');
  stateNode.className = 'monitor-state-pill ' + tone;
  stateNode.textContent = monitorToneLabel(tone);
  const latencyValue = monitorNumber(latest, 'latency_ms');
  const jitterValue = monitorNumber(latest, 'jitter_ms');
  const lossValue = monitorNumber(latest, 'loss_pct');
  $('#monitor-detail-latency').textContent = monitorValue(latencyValue, ' ms', 1);
  $('#monitor-detail-jitter').textContent = monitorValue(jitterValue, ' ms', 1);
  $('#monitor-detail-loss').textContent = monitorValue(lossValue, '%', lossValue != null && lossValue % 1 ? 1 : 0);
  const latency = $('#monitor-latency-chart');
  const jitter = $('#monitor-jitter-chart');
  const loss = $('#monitor-loss-chart');
  latency.className = 'monitor-chart latency';
  jitter.className = 'monitor-chart jitter';
  loss.className = 'monitor-chart loss';
  latency.innerHTML = monitorChart(link.points, 'latency_ms');
  jitter.innerHTML = monitorChart(link.points, 'jitter_ms');
  loss.innerHTML = monitorChart(link.points, 'loss_pct', 100);
  bindMonitorChartHover(latency, link.points, 'latency_ms');
  bindMonitorChartHover(jitter, link.points, 'jitter_ms');
  bindMonitorChartHover(loss, link.points, 'loss_pct', 100);
}

function renderGoogleServices(samples) {
  const labels = {ok: '连通', unreachable: '无法连接', timeout: '超时', unexpected_response: '响应异常', configuration_error: '出口配置异常'};
  for (const row of document.querySelectorAll('#monitor-google-services [data-google-service]')) {
    const sample = samples.find(item => item.service_id === row.dataset.googleService);
    const status = row.querySelector('[role="status"]');
    let label = labels[sample?.state] || '待检查';
    if (sample?.state === 'unexpected_response' && sample.http_status) label += ' · HTTP ' + sample.http_status;
    status.className = 'monitor-state-pill' + (sample ? (sample.state === 'ok' ? ' ok' : ' bad') : '');
    if (status.textContent !== label) status.textContent = label;
    row.querySelector('[data-service-latency]').textContent = sample?.state === 'configuration_error' ? '—' : monitorValue(monitorNumber(sample, 'latency_ms'), ' ms');
    const checked = row.querySelector('time');
    if (sample?.checked_at) checked.dateTime = sample.checked_at;
    else checked.removeAttribute('datetime');
    checked.textContent = downloadTimestamp(sample?.checked_at, state.displayZone, false, true);
  }
}

function renderMonitor() {
  const payload = state.monitor.payload;
  if (!payload) return;
  renderGoogleServices(payload.google_services || []);
  $('#monitor-origin-name').textContent = payload.origin || '服务节点';
  const grouped = new Map();
  for (const link of payload.links || []) {
    const key = link.target + ':' + link.port;
    if (!grouped.has(key)) grouped.set(key, {...link, group_id: key, source_ids: [], source_names: []});
    grouped.get(key).source_ids.push(link.source_id);
    grouped.get(key).source_names.push(link.name);
  }
  const links = [...grouped.values()].map(link => ({
    ...link,
    name: link.source_names.length > 2 && link.source_names.every(name => name.startsWith('GOES-'))
      ? 'GOES' : link.source_names.join(' / '),
  }));
  if (!links.some(link => link.group_id === state.monitor.selected)) {
    state.monitor.selected = links.find(link => link.source_ids.includes(state.monitor.selected))?.group_id ||
      links.find(link => link.source_ids.includes('earthcare'))?.group_id || links[0]?.group_id || '';
  }
  localStorage.setItem('satellite-data-monitor-source', state.monitor.selected);
  const tones = links.map(monitorTone);
  const healthy = tones.filter(tone => tone === 'ok').length;
  const latest = links.map(link => link.latest).filter(Boolean);
  const medianLatency = monitorMedian(latest.map(item => monitorNumber(item, 'latency_ms')));
  const meanJitter = monitorMean(latest.map(item => monitorNumber(item, 'jitter_ms')));
  const meanLoss = monitorMean(latest.map(item => monitorNumber(item, 'loss_pct')));
  $('#monitor-healthy').textContent = healthy + '/' + links.length;
  $('#monitor-link-count').textContent = latest.length ? latest.length + ' 个域名已有样本' : '等待首轮采样';
  $('#monitor-latency').textContent = monitorValue(medianLatency, ' ms', 0);
  $('#monitor-jitter').textContent = monitorValue(meanJitter, ' ms', 1);
  $('#monitor-loss').textContent = monitorValue(meanLoss, '%', meanLoss != null && meanLoss > 0 && meanLoss < 10 ? 1 : 0);

  const grid = $('#monitor-links');
  grid.innerHTML = links.map(link => {
    const tone = monitorTone(link);
    const current = link.latest || {};
    const latencyValue = monitorNumber(current, 'latency_ms');
    const jitterValue = monitorNumber(current, 'jitter_ms');
    const lossValue = monitorNumber(current, 'loss_pct');
    const latency = monitorValue(latencyValue, ' ms', 0);
    const jitter = monitorValue(jitterValue, ' ms', 1);
    const loss = monitorValue(lossValue, '%', lossValue != null && lossValue % 1 ? 1 : 0);
    const target = link.target + (current.resolved_ip ? ' · ' + current.resolved_ip : '');
    return '<button type="button" class="monitor-link-card' + (state.monitor.selected === link.group_id ? ' selected' : '') +
      '" data-monitor-source="' + esc(link.group_id) + '" data-tone="' + tone + '">' +
      '<div class="monitor-link-head">' +
      '<div class="monitor-link-title"><strong><i></i>' + esc(link.name) + '</strong><small>' + esc(target) + '</small></div>' +
      '<div class="monitor-link-primary"><strong>' + esc(latency) + '</strong><small>' + esc(monitorToneLabel(tone)) + '</small></div>' +
      '</div><div class="monitor-link-meta">' +
      '<span>Jitter <b>' + esc(jitter) + '</b></span><span>Loss <b>' + esc(loss) + '</b></span>' +
      '</div><div class="monitor-spark">' + monitorSpark(link.points) + '</div></button>';
  }).join('');
  renderMonitorDetail(links.find(link => link.group_id === state.monitor.selected));
}

const downloadStates = {
  pending: '等待查询', discovering: '正在查询', retry_wait: '等待重试', transferring: '传输中',
  verifying: '待校验', verify_wait: '校验重试', promoting: '校验/归档中',
  waiting_auth: '等待授权', done: '已完成', failed: '失败',
};

const dlStages = [
  ['source', '数据源', p => sourceFamilyID(p.source_id)],
  ['satellite', '卫星', p => p.satellite],
  ['instrument', '传感器', p => p.instrument],
  ['level', '级别', p => p.level],
  ['product', '产品', p => p.data_type || p.display_name || p.product_key],
  ['distributor', '分发渠道', earthcareDistributor],
  ['collection', '访问集合', earthcareCollection],
  ['version', '版本', productVersion],
  ['area', '区域', p => p.area_type || p.metadata?.area_type || ''],
  ['resolution', '标称分辨率', p => p.resolution || ''],
  ['temporal', '时间组织形式', p => downloadSelectionLabel(p)],
  ['time_semantic', '产品类别', p => downloadProductCategoryLabel(p)],
  ['processing_baseline', '可用基线', downloadProcessingBaselines],
  ['processing_version', '处理版本', downloadProcessingVersions],
];

function downloadProductName(product) {
  return product.product_name || product.display_name || product.product_code || product.data_type ||
    (product.product_key || product.collection_id || '').split(':').at(-1);
}

function selectedDownloadProducts() {
  return state.downloads.catalog.filter(product => state.downloads.selectedProducts.has(product.product_key));
}

function downloadFilterValues(id, product, field) {
  if (id === 'processing_baseline' || id === 'processing_version') return field(product);
  if (id === 'satellite') return collectionSatellites(product);
  if (id === 'resolution') return downloadResolutions(product);
  if ((id === 'level' && ['AUX', 'ORBIT'].includes(product.level)) ||
      (id === 'instrument' && ['Auxiliary', 'Derived', 'Orbit'].includes(product.instrument))) return [];
  const value = field(product);
  return value ? [value] : [];
}

function downloadResolutions(product) {
  const bands = product.bands?.map(band=>band.resolution).filter(Boolean) || [];
  const value = bands.length ? bands.join(' / ') : product.resolution || product.metadata?.spatial_resolution || '';
  if (!value) return [];
  // A slash before a number separates resolutions; a slash in arcsec/pixel is a unit.
  const parts = value.split(/\s*(?:[,;]|\/(?=\s*\d))\s*/).filter(Boolean);
  const units = '(km|m|degrees?|deg\\.?|arc[- ]seconds?|arcsec)(/pixel)?';
  const inherited = parts.at(-1)?.match(new RegExp(units + '$', 'i'));
  return uniqueSorted(parts.map(part => {
    if (/^\d+(?:\.\d+)?$/.test(part) && inherited) part += ' ' + inherited[0];
    const match = part.match(new RegExp('^(\\d+(?:\\.\\d+)?(?:\\s*[x×]\\s*\\d+(?:\\.\\d+)?)?)\\s*' + units + '$', 'i'));
    if (!match) return part.trim();
    let dimensions = match[1].split(/\s*[x×]\s*/).map(Number);
    let unit = match[2].toLowerCase();
    if (unit === 'm') { dimensions = dimensions.map(n => n / 1000); unit = 'km'; }
    if (/^deg/.test(unit)) unit = 'deg';
    if (/^arc/.test(unit)) unit = 'arcsec';
    return dimensions.join(' × ') + ' ' + unit + (match[3] || '');
  }));
}

function downloadFieldLabel(value) {
  return value ? areaLabels[value] || value : '';
}

function downloadResolutionLabel(product, band = 0) {
  const selected = band && product.bands?.find(value => value.number === band);
  const values = downloadResolutions(selected ? {...product,bands:[selected]} : product);
  return values.map(downloadFieldLabel).join(' / ');
}

function productVersion(product) {
  return String(product.version ?? '').trim() || String(product.metadata?.version ?? '').trim();
}

function downloadProcessingBaselines(product) {
  return product.source_id === 'earthcare' && earthcareDistributor(product) !== 'JAXA G-Portal' ? product.processing_baselines || [] : [];
}

function downloadProcessingVersions(product) {
  return product.source_id === 'earthcare' && earthcareDistributor(product) === 'JAXA G-Portal' ? product.processing_versions || [] : [];
}

const MAAP_BASELINE_MODES = {
  latest: {
    label: '最新基线',
    badge: '默认',
    desc: '同一观测只下载可用的最新基线。不同日期可能采用不同版本。',
  },
  uniform: {
    label: '统一基线',
    badge: '精确控制',
    desc: '可多选。整个时段只下载所选基线，预览会标出缺失日期。',
  },
  stable: {
    label: '稳定业务',
    badge: '人工审核推荐',
    desc: '按人工审核的科学质量建议分段下载，缺失时由你决定。',
  },
};

function isEarthCAREMAAP(product) {
  return product?.source_id === 'earthcare' &&
    earthcareDistributor(product) !== 'JAXA G-Portal' &&
    (Boolean(product.product_key?.includes('_MAAP:')) || downloadProcessingBaselines(product).length > 0);
}

function maapProductType(product) {
  return product?.product_key?.split(':').at(-1) || product?.data_type || '';
}

function uniqueUpperCodes(values) {
  return [...new Set((Array.isArray(values) ? values : [])
    .map(value => String(value || '').trim().toUpperCase())
    .filter(Boolean))];
}

function maapFeedRevisions(product, feed = maapFeed) {
  const type = maapProductType(product);
  const raw = feed?.products?.[type] ?? downloadProcessingBaselines(product).map(code => ({code}));
  const byCode = new Map();
  for (const item of raw) {
    const code = String(item?.code || '').trim().toUpperCase();
    if (!code) continue;
    const prev = byCode.get(code);
    if (!prev || String(item.deployment || '') >= String(prev.deployment || '')) {
      byCode.set(code, {...item, code});
    }
  }
  return [...byCode.values()];
}

function applyMAAPFeed(feed) {
  if (!feed?.products) return false;
  maapFeed = feed;
  let changed = false;
  for (const product of state.downloads.catalog) {
    if (!product.product_key?.includes('_MAAP:')) continue;
    const choices = maapFeedRevisions(product, feed);
    if (!feed.products[maapProductType(product)]) continue;
    const codes = choices.map(r => r.code);
    if (codes.join() !== downloadProcessingBaselines(product).join()) {
      product.processing_baselines = codes;
      changed = true;
    }
  }
  return changed;
}

function maapBaselineConfig(product, saved = state.downloads.productOptions[product?.product_key]) {
  if (!isEarthCAREMAAP(product)) return null;
  const available = uniqueUpperCodes(maapFeedRevisions(product).map(r => r.code));
  const rawMode = saved?.baselineMode;
  const hasExplicitMode = rawMode === 'latest' || rawMode === 'uniform' || rawMode === 'stable';
  const legacyCode = !hasExplicitMode && saved?.processingBaseline ? String(saved.processingBaseline).trim().toUpperCase() : '';
  const mode = hasExplicitMode ? rawMode : legacyCode ? 'uniform' : 'latest';
  const baselines = mode === 'uniform'
    ? uniqueUpperCodes(hasExplicitMode ? saved?.processingBaselines : [legacyCode]).sort()
    : [];
  const validBaselines = mode === 'uniform' ? baselines.filter(code => available.includes(code)) : [];
  const invalidBaselines = mode === 'uniform' ? baselines.filter(code => !available.includes(code)) : [];
  return {mode, baselines, validBaselines, invalidBaselines, available, legacy: Boolean(legacyCode)};
}

function maapPreviewSignature(productKey, start, end, mode, baselines = [], relatedCollections = false) {
  const sorted = mode === 'uniform' ? uniqueUpperCodes(baselines).sort() : [];
  return JSON.stringify([productKey, start, end, mode, sorted, Boolean(relatedCollections)]);
}

function maapConfigValidationError(config) {
  if (!config) return '';
  if (!config.available.length) return '尚无可确认的官方可用基线，暂不能下单。请换一个产品或稍后刷新目录。';
  if (config.mode === 'uniform') {
    if (!config.baselines.length) return '统一基线模式至少需勾选 1 个基线。';
    if (config.invalidBaselines.length) return '所选基线 ' + config.invalidBaselines.join('、') + ' 已不在官方可用范围，请重新勾选。';
  }
  return '';
}

const maapPreviewRequests = new Map();
const maapIndexTimers = new Map();

// The server looks up unindexed days in the official catalogue on demand.
function maapIndexing(preview) {
  return Number(preview?.indexing?.pending) || 0;
}

// Failed days wait for a server-side retry, so they only need slow refreshes.
function maapIndexDelay(preview) {
  return maapIndexing(preview) ? 4000 : Number(preview?.indexing?.failed) ? 30000 : 0;
}

// Refresh the card until those days settle. One timer per product.
function pollMAAPIndex(key, delay = maapIndexDelay(state.downloads.productOptions[key]?.baselinePreview)) {
  if (!delay || maapIndexTimers.has(key)) return;
  maapIndexTimers.set(key, setTimeout(() => {
    maapIndexTimers.delete(key);
    if (!state.downloads.selectedProducts.has(key)) return;
    if (maapIndexDelay(state.downloads.productOptions[key]?.baselinePreview)) syncMAAPPreviews(new Set([key]));
  }, delay));
}

// Results change while indexing runs. Latest and uniform orders query the
// official catalogue themselves, so they do not pin an unfinished preview.
function maapOrderRevision(preview) {
  return preview?.baseline_mode !== 'stable' && maapIndexing(preview) ? '' : preview?.revision || '';
}

function clearMAAPGapConfirm(key) {
  const saved = state.downloads.productOptions[key];
  if (saved) delete saved.baselineGapConfirm;
}

function discardMAAPPreview(key) {
  const pending = maapPreviewRequests.get(key);
  if (pending) {
    pending.controller.abort();
    maapPreviewRequests.delete(key);
  }
  const saved = state.downloads.productOptions[key];
  if (saved) {
    delete saved.baselinePreview;
    delete saved.baselinePreviewState;
    delete saved.baselineGapConfirm;
  }
}

function clearAllMAAPPreviews() {
  for (const pending of maapPreviewRequests.values()) pending.controller.abort();
  maapPreviewRequests.clear();
  for (const saved of Object.values(state.downloads.productOptions)) {
    delete saved.baselinePreview;
    delete saved.baselinePreviewState;
    delete saved.baselineGapConfirm;
  }
}

function safeMAAPInterval(product, settings) {
  if (!settings?.start || !settings?.end) return null;
  try { return downloadProductInterval(product, settings); } catch { return null; }
}

function hasConfirmedMAAPGapSkip(key, preview) {
  if (!preview || preview.baseline_mode !== 'stable' || preview.blocked || !preview.requires_choice || !preview.revision || maapIndexing(preview)) return false;
  const confirm = state.downloads.productOptions[key]?.baselineGapConfirm;
  return Boolean(confirm && confirm.action === 'skip' && confirm.signature === preview.signature && confirm.revision === preview.revision);
}

function setMAAPGapSkip(key, checked) {
  const product = state.downloads.catalog.find(p => p.product_key === key);
  if (!product || !isEarthCAREMAAP(product) || !state.downloads.selectedProducts.has(key)) return;
  const settings = downloadSettings(product);
  const config = maapBaselineConfig(product);
  const interval = safeMAAPInterval(product, settings);
  const preview = getMatchingMAAPPreview(product, interval, config, Boolean(settings.relatedCollections));
  const saved = {...(state.downloads.productOptions[key] || {})};
  if (checked && preview && preview.baseline_mode === 'stable' && preview.requires_choice && !preview.blocked && preview.revision) {
    saved.baselineGapConfirm = {action: 'skip', signature: preview.signature, revision: preview.revision};
  } else {
    delete saved.baselineGapConfirm;
  }
  state.downloads.productOptions[key] = saved;
  updateMAAPCardInPlace(key);
}

function discardAllStaleMAAPPreviews() {
  for (const product of selectedDownloadProducts()) {
    if (!isEarthCAREMAAP(product)) continue;
    const key = product.product_key;
    const saved = state.downloads.productOptions[key];
    const settings = downloadSettings(product);
    const config = maapBaselineConfig(product, saved);
    const interval = safeMAAPInterval(product, settings);
    if (!interval || maapConfigValidationError(config)) {
      discardMAAPPreview(key);
      continue;
    }
    const sig = maapPreviewSignature(key, interval.start, interval.end, config.mode, config.validBaselines, Boolean(settings.relatedCollections));
    const pending = maapPreviewRequests.get(key);
    if (pending && pending.signature !== sig) {
      pending.controller.abort();
      maapPreviewRequests.delete(key);
    }
    if (saved?.baselinePreview && saved.baselinePreview.signature !== sig) {
      delete saved.baselinePreview;
      delete saved.baselineGapConfirm;
    }
    if (saved?.baselinePreviewState && saved.baselinePreviewState.signature !== sig) delete saved.baselinePreviewState;
    if (saved?.baselineGapConfirm && saved.baselineGapConfirm.signature !== sig) delete saved.baselineGapConfirm;
  }
}

function getMatchingMAAPPreview(product, interval, config, relatedCollections = null) {
  if (!interval || !config || maapConfigValidationError(config)) return null;
  const related = relatedCollections == null ? Boolean(downloadSettings(product).relatedCollections) : Boolean(relatedCollections);
  const saved = state.downloads.productOptions[product.product_key];
  const sig = maapPreviewSignature(product.product_key, interval.start, interval.end, config.mode, config.validBaselines, related);
  return saved?.baselinePreview?.signature === sig ? saved.baselinePreview : null;
}

function normalizeMAAPPreview(raw, expectedMode, expectedBaselines, signature) {
  if (!raw || !Array.isArray(raw.segments)) return null;
  const segments = raw.segments.map(seg => ({
    start: String(seg?.start || ''),
    end: String(seg?.end || ''),
    baselines: uniqueUpperCodes(seg?.baselines),
    missing: uniqueUpperCodes(seg?.missing),
    unknown: Boolean(seg?.unknown),
  }));
  const mode = raw.baseline_mode === 'latest' || raw.baseline_mode === 'uniform' || raw.baseline_mode === 'stable'
    ? raw.baseline_mode
    : expectedMode;
  // Preserve server-defined order (crucial for human-reviewed stable recommendations).
  const baselines = Array.isArray(raw.processing_baselines)
    ? uniqueUpperCodes(raw.processing_baselines)
    : (mode === 'uniform' ? uniqueUpperCodes(expectedBaselines) : []);
  const warnings = Array.isArray(raw.warnings)
    ? [...new Set(raw.warnings.map(item => String(item || '').trim()).filter(Boolean))]
    : [];
  return {
    baseline_mode: mode,
    processing_baselines: baselines,
    segments,
    warnings,
    indexing: {pending: Number(raw.indexing?.pending) || 0, failed: Number(raw.indexing?.failed) || 0},
    revision: String(raw.revision || raw.baseline_revision || ''),
    reason: String(raw.reason || ''),
    requires_choice: Boolean(raw.requires_choice),
    blocked: Boolean(raw.blocked),
    reviewed_on: String(raw.reviewed_on || ''),
    signature,
  };
}

async function requestMAAPPreview(product, interval, config, {signal, relatedCollections = null} = {}) {
  const related = relatedCollections == null ? Boolean(downloadSettings(product).relatedCollections) : Boolean(relatedCollections);
  const baselines = config.mode === 'uniform' ? uniqueUpperCodes(config.validBaselines).sort() : [];
  const sig = maapPreviewSignature(product.product_key, interval.start, interval.end, config.mode, baselines, related);
  const body = {
    product_key: product.product_key,
    start: interval.start,
    end: interval.end,
    baseline_mode: config.mode,
    ...(config.mode === 'uniform' ? {processing_baselines: baselines} : {}),
    related_collections: related,
  };
  const raw = await json('/api/v1/downloads/maap-baselines/preview', {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify(body),
    signal,
  });
  const preview = normalizeMAAPPreview(raw, config.mode, baselines, sig);
  if (!preview) throw new TypeError('基线预览响应不完整');
  return preview;
}

function updateMAAPCardInPlace(key) {
  const container = $('#dl-selected-products');
  const cards = [...(container?.querySelectorAll?.('[data-maap-card]') || [])];
  const node = cards.find(el => el.dataset?.maapCard === key);
  const product = state.downloads.catalog.find(p => p.product_key === key);
  if (node && product) {
    const active = document.activeElement;
    const hadFocus = Boolean(node.contains?.(active));
    const focusRetry = hadFocus && active?.dataset?.maapRetry != null;
    const focusTrigger = hadFocus && active?.dataset?.maapKey != null;
    if (typeof node.outerHTML === 'string') {
      node.outerHTML = maapProductGuide(product, downloadSettings(product));
      if (hadFocus) {
        const refreshed = [...(container?.querySelectorAll?.('[data-maap-card]') || [])].find(el => el.dataset?.maapCard === key);
        const target = focusRetry ? refreshed?.querySelector?.('[data-maap-retry]')
          : focusTrigger ? refreshed?.querySelector?.('[data-maap-key]') : null;
        (target || refreshed?.querySelector?.('[data-maap-key]'))?.focus?.({preventScroll: true});
      }
    }
  } else if (!cards.length && product && container && typeof container.innerHTML === 'string' && !container.contains?.(document.activeElement)) {
    const selectedNow = selectedDownloadProducts();
    container.innerHTML = selectedNow.map(item => downloadProductRow(item, true)).join('');
  }
  const selected = selectedDownloadProducts();
  renderMAAPBatchBar(selected);
  guideDownload(selected, downloadProductGroups(filteredDownloadProducts()).length);
}

function syncMAAPPreviews(forceKeys = null) {
  if (typeof fetch !== 'function' || typeof AbortController !== 'function') return;
  for (const product of selectedDownloadProducts()) {
    if (!isEarthCAREMAAP(product)) continue;
    const key = product.product_key;
    const force = forceKeys?.has?.(key) || false;
    const settings = downloadSettings(product);
    const config = maapBaselineConfig(product);
    const interval = safeMAAPInterval(product, settings);
    if (!interval || maapConfigValidationError(config)) {
      discardMAAPPreview(key);
      continue;
    }
    const related = Boolean(settings.relatedCollections);
    const sig = maapPreviewSignature(key, interval.start, interval.end, config.mode, config.validBaselines, related);
    const saved = state.downloads.productOptions[key] || {};
    if (saved.baselinePreview && saved.baselinePreview.signature !== sig) {
      delete saved.baselinePreview;
      delete saved.baselineGapConfirm;
    }
    if (saved.baselinePreviewState && saved.baselinePreviewState.signature !== sig) delete saved.baselinePreviewState;
    if (saved.baselineGapConfirm && saved.baselineGapConfirm.signature !== sig) delete saved.baselineGapConfirm;
    if (!force && saved.baselinePreview?.signature === sig) {
      pollMAAPIndex(key);
      continue;
    }
    if (!force && maapPreviewRequests.get(key)?.signature === sig) continue;
    if (!force && saved.baselinePreviewState?.signature === sig && saved.baselinePreviewState.status === 'error') continue;
    maapPreviewRequests.get(key)?.controller.abort();
    const controller = new AbortController();
    maapPreviewRequests.set(key, {controller, signature: sig});
    state.downloads.productOptions[key] = {...saved, baselinePreviewState: {signature: sig, status: 'loading'}};
    requestMAAPPreview(product, interval, config, {signal: controller.signal, relatedCollections: related}).then(preview => {
      if (controller.signal.aborted || maapPreviewRequests.get(key)?.controller !== controller) return;
      maapPreviewRequests.delete(key);
      if (!state.downloads.selectedProducts.has(key)) return;
      const latestProduct = state.downloads.catalog.find(p => p.product_key === key);
      const latestSettings = latestProduct && downloadSettings(latestProduct);
      const latestInterval = latestProduct && safeMAAPInterval(latestProduct, latestSettings);
      const latestConfig = latestProduct && maapBaselineConfig(latestProduct);
      const latestSig = latestInterval && latestConfig && !maapConfigValidationError(latestConfig)
        ? maapPreviewSignature(key, latestInterval.start, latestInterval.end, latestConfig.mode, latestConfig.validBaselines, Boolean(latestSettings.relatedCollections)) : '';
      if (latestSig !== sig) return;
      const nextSaved = {
        ...(state.downloads.productOptions[key] || {}),
        baselinePreview: preview,
        baselinePreviewState: {signature: sig, status: 'ready'},
      };
      const prevConfirm = nextSaved.baselineGapConfirm;
      if (!prevConfirm || prevConfirm.signature !== preview.signature || prevConfirm.revision !== preview.revision ||
          preview.baseline_mode !== 'stable' || !preview.requires_choice || preview.blocked) {
        delete nextSaved.baselineGapConfirm;
      }
      state.downloads.productOptions[key] = nextSaved;
      updateMAAPCardInPlace(key);
      pollMAAPIndex(key);
    }).catch(error => {
      if (error?.name === 'AbortError' || controller.signal.aborted || maapPreviewRequests.get(key)?.controller !== controller) return;
      maapPreviewRequests.delete(key);
      if (!state.downloads.selectedProducts.has(key)) return;
      const nextSaved = {
        ...(state.downloads.productOptions[key] || {}),
        baselinePreviewState: {signature: sig, status: 'error', error: error?.message || '预览失败'},
      };
      delete nextSaved.baselineGapConfirm;
      state.downloads.productOptions[key] = nextSaved;
      updateMAAPCardInPlace(key);
      if (maapIndexDelay(nextSaved.baselinePreview)) pollMAAPIndex(key, 10000);
    });
  }
}

function maapSegmentKind(seg) {
  if (seg.unknown) return seg.baselines.length ? 'unknown_inferred' : 'unknown';
  if (!seg.baselines.length) return 'empty';
  if (seg.missing.length) return 'partial';
  return 'covered';
}

function maapFormatSegmentRange(startISO, endISO) {
  const s = Date.parse(startISO), e = Date.parse(endISO);
  if (!Number.isFinite(s) || !Number.isFinite(e)) return [startISO, endISO].filter(Boolean).join(' ~ ');
  const wholeUTC = value => /T00:00:00(?:\.000)?Z$/.test(String(value));
  if (wholeUTC(startISO) && wholeUTC(endISO) && e > s) {
    const startDay = new Date(s).toISOString().slice(0, 10);
    const endDay = new Date(e - 1).toISOString().slice(0, 10);
    return startDay === endDay ? startDay + ' UTC' : startDay + ' ~ ' + endDay + ' UTC';
  }
  const fmt = ms => new Date(ms).toISOString().slice(0, 16).replace('T', ' ');
  return fmt(s) + ' ~ ' + fmt(e) + ' UTC';
}

function maapEffectiveWarnings(preview, config) {
  const pending = maapIndexing(preview), failed = Number(preview?.indexing?.failed) || 0;
  const out = (preview?.warnings || []).filter(text => !pending || !/未完整索引/.test(text));
  const segments = preview?.segments || [];
  if (pending) out.unshift('正在向官方目录补查 ' + pending + ' 天，未收录日期查到后会自动更新。');
  if (failed) out.unshift('有 ' + failed + ' 天暂时无法从官方目录查到，系统会自动重试，查到后页面会更新。');
  if (config?.mode === 'uniform' && segments.some(seg => !seg.unknown && (!seg.baselines.length || seg.missing.length))) {
    if (!out.some(text => /绝不|不会自动补|不自动补/.test(text))) {
      out.push('统一基线缺失时段仅提醒，绝不自动补其他基线。');
    }
  }
  if (config?.mode === 'stable' && preview?.requires_choice && !preview?.blocked && !pending) {
    if (!out.some(text => /绝不自动换版|不会自动换/.test(text))) {
      out.push('稳定业务绝不自动换版，请主动确认“仅下载推荐基线，缺失跳过”或改选其他模式。');
    }
  }
  if (!pending && segments.some(seg => seg.unknown) && !out.some(text => /未收录|未完整索引|unknown/i.test(text))) {
    out.push('部分日期未收录（unknown），实际供数请以目录为准。');
  }
  return [...new Set(out)];
}

function maapBaselineSummaryText(config, preview) {
  if (!config) return '';
  if (!config.available.length) return '暂无官方可用基线';
  if (config.mode === 'uniform') {
    if (!config.baselines.length) return '未勾选基线';
    if (config.invalidBaselines.length) {
      return [...config.validBaselines, ...config.invalidBaselines.map(code => code + '(已失效)')].join('、');
    }
    return config.validBaselines.join('、');
  }
  if (config.mode === 'stable' && preview) {
    if (preview.blocked) return '当前时段不可用（需改选模式）';
    if (preview.processing_baselines?.length) return '推荐 ' + preview.processing_baselines.join(' → ');
  }
  if (preview?.segments?.length) {
    const labels = [];
    for (const seg of preview.segments) {
      const label = seg.unknown
        ? (seg.baselines.length ? seg.baselines.join('/') + '（推测）' : '未收录')
        : seg.baselines.length ? seg.baselines.join('/') : '无文件';
      if (labels.at(-1) !== label) labels.push(label);
    }
    if (labels.length === 1) return labels[0];
    if (labels.length > 4) return labels.slice(0, 2).join(' → ') + ' → … → ' + labels.slice(-1)[0] + '（共 ' + preview.segments.length + ' 段）';
    return labels.join(' → ');
  }
  return config.mode === 'latest' ? '按观测时间取当时最新基线' : '科学质量优先 · 人工审核推荐';
}

function maapSegmentDetailText(seg) {
  const range = maapFormatSegmentRange(seg.start, seg.end);
  const kind = maapSegmentKind(seg);
  const parts = [range];
  if (kind === 'unknown_inferred') parts.push('未收录日期（推测 ' + seg.baselines.join('、') + '，实际以目录为准）');
  else if (kind === 'unknown') parts.push('目录尚未收录');
  else if (kind === 'empty') parts.push('无文件（空基线）');
  else parts.push('基线 ' + seg.baselines.join('、'));
  if (seg.missing.length) parts.push('缺失 ' + seg.missing.join('、') + '（绝不补其他基线）');
  return parts.join(' · ');
}

function renderMAAPSegmentedTimeline(preview, config, {compact = false, interactive = false} = {}) {
  const segments = preview?.segments || [];
  if (!segments.length) return '';
  const times = segments.map(seg => ({s: Date.parse(seg.start), e: Date.parse(seg.end)}));
  const validBounds = times.every(t => Number.isFinite(t.s) && Number.isFinite(t.e) && t.e > t.s);
  const min = validBounds ? Math.min(...times.map(t => t.s)) : 0;
  const max = validBounds ? Math.max(...times.map(t => t.e)) : segments.length;
  const total = Math.max(1, max - min);
  const palette = new Map();
  const colorClass = seg => {
    const key = seg.baselines.join('/');
    if (!palette.has(key)) palette.set(key, 'seg-c' + (palette.size % 6));
    return palette.get(key);
  };
  const segVisual = seg => {
    const kind = maapSegmentKind(seg);
    const tone = kind === 'unknown' ? 'seg-unknown'
      : kind === 'unknown_inferred' ? 'seg-unknown-inferred'
      : kind === 'empty' ? 'seg-empty'
      : colorClass(seg);
    const barText = kind === 'unknown' ? '未收录'
      : kind === 'unknown_inferred' ? seg.baselines.join('/') + '?'
      : kind === 'empty' ? '空'
      : seg.baselines.join('/');
    const codeText = kind === 'unknown' ? '未收录'
      : kind === 'unknown_inferred' ? seg.baselines.join('/') + '（推测）'
      : kind === 'empty' ? '无文件'
      : seg.baselines.join('/');
    return {kind, tone, barText, codeText};
  };
  const summaryLabel = segments.map(maapSegmentDetailText).join('；');
  const meta = segments.map((seg, i) => {
    const pct = validBounds ? ((times[i].e - times[i].s) / total * 100) : (100 / segments.length);
    const visual = segVisual(seg);
    const isShort = pct < Math.max(14, visual.barText.length * 4.5);
    const range = maapFormatSegmentRange(seg.start, seg.end);
    const detail = maapSegmentDetailText(seg);
    return {seg, i, pct, isShort, range, detail, ...visual};
  });
  const bars = meta.map(m => {
    const cls = ['maap-seg', m.tone, m.kind === 'partial' ? 'seg-partial' : '', m.isShort ? 'short' : ''].filter(Boolean).join(' ');
    // Strict proportional width — never distort short segments with flex-grow.
    const style = 'style="width:' + m.pct.toFixed(4) + '%"';
    if (interactive) {
      return '<button type="button" class="' + cls + '" data-maap-seg="' + m.i + '" aria-label="' + esc(m.detail) + '" title="' + esc(m.detail) + '" ' + style + '>' +
        (m.isShort ? '' : esc(m.barText)) + '</button>';
    }
    return '<span class="' + cls + '" title="' + esc(m.detail) + '" ' + style + '>' + (!compact && !m.isShort ? esc(m.barText) : '') + '</span>';
  }).join('');
  if (compact) {
    const pills = '<div class="maap-seg-pills" aria-label="分段基线明细">' + meta.map(m =>
      '<span class="maap-seg-pill ' + m.tone + (m.kind === 'partial' ? ' seg-partial' : '') + '"' + (m.isShort ? ' data-short-seg="1"' : '') + '>' +
      '<i aria-hidden="true"></i><b>' + esc(m.codeText) + '</b><span>' + esc(m.range) + (m.seg.missing.length ? ' · 缺' + esc(m.seg.missing.join('/')) : '') + '</span></span>'
    ).join('') + '</div>';
    return '<div class="maap-seg-timeline"><div class="maap-seg-bar compact" role="img" aria-label="' + esc('基线分段：' + summaryLabel) + '">' + bars + '</div>' + pills + '</div>';
  }
  const axis = validBounds ? '<div class="maap-seg-axis"><span>' + esc(new Date(min).toISOString().slice(0, 10) + ' UTC') + '</span><span>' +
    esc(new Date(max - 1).toISOString().slice(0, 10) + ' UTC') + '</span></div>' : '';
  const rows = '<ul class="maap-seg-rows">' + meta.map(m => {
    const chip = m.kind === 'unknown' ? '<span class="maap-seg-chip unknown">未收录</span>'
      : m.kind === 'unknown_inferred' ? m.seg.baselines.map(code => '<span class="maap-seg-chip unknown">' + esc(code) + '（推测）</span>').join('')
      : m.kind === 'empty' ? '<span class="maap-seg-chip empty">无文件</span>'
      : m.seg.baselines.map(code => '<span class="maap-seg-chip ' + m.tone + '">' + esc(code) + '</span>').join('');
    const note = m.kind === 'unknown' ? '未收录日期，供数以目录为准'
      : m.kind === 'unknown_inferred' ? '未收录日期，实际以目录为准'
      : m.kind === 'empty' ? (m.seg.missing.length ? '缺失 ' + m.seg.missing.join('、') + ' · 绝不补其他基线' : '无可用文件')
      : m.seg.missing.length ? '缺失 ' + m.seg.missing.join('、') + '（绝不补其他基线）' : '';
    return '<li class="maap-seg-row kind-' + m.kind + '"><span class="maap-seg-range">' + esc(m.range) + '</span>' +
      chip + (note ? '<span class="maap-seg-note">' + esc(note) + '</span>' : '') + '</li>';
  }).join('') + '</ul>';
  return '<div class="maap-seg-timeline"><div class="maap-seg-bar"' + (interactive ? ' role="group" aria-label="分段预览时间轴"' : ' role="img" aria-label="' + esc(summaryLabel) + '"') + '>' +
    bars + '</div>' + axis + (interactive ? '<div class="maap-seg-inspect" role="status"></div>' : '') + rows + '</div>';
}

function maapProductGuide(product, settings) {
  if (!isEarthCAREMAAP(product)) return '';
  const key = product.product_key;
  const config = maapBaselineConfig(product);
  const validationError = maapConfigValidationError(config);
  const modeMeta = MAAP_BASELINE_MODES[config.mode];
  const interval = safeMAAPInterval(product, settings);
  const related = Boolean(settings.relatedCollections);
  const preview = getMatchingMAAPPreview(product, interval, config, related);
  const saved = state.downloads.productOptions[key] || {};
  const sig = interval && !validationError ? maapPreviewSignature(key, interval.start, interval.end, config.mode, config.validBaselines, related) : '';
  const previewState = saved.baselinePreviewState?.signature === sig ? saved.baselinePreviewState : null;
  const warnings = maapEffectiveWarnings(preview, config);
  const gapConfirmed = hasConfirmedMAAPGapSkip(key, preview);
  const stableBlocked = Boolean(config.mode === 'stable' && preview?.blocked);
  const stableNeedsChoice = Boolean(config.mode === 'stable' && preview?.requires_choice && !preview?.blocked && !maapIndexing(preview));
  const hasGap = Boolean(preview?.segments?.some(seg => maapSegmentKind(seg) !== 'covered'));
  const hasError = Boolean(validationError) || stableBlocked;
  const hasWarning = warnings.length > 0 || hasGap || stableNeedsChoice || previewState?.status === 'error';
  const cls = 'dl-revision maap-card-control' + (hasError ? ' has-error' : hasWarning ? ' has-warning' : '');
  const summary = maapBaselineSummaryText(config, preview);
  const action = config.available.length ? maapTrigger(key, '配置基线', true) : '';
  const parts = [
    '<div class="maap-card-head">',
    '<span class="maap-mode-pill ' + (hasError ? 'mode-error' : 'mode-' + config.mode) + '">' + esc(modeMeta.label) + (config.mode === 'stable' ? ' · 人工审核推荐' : '') + '</span>',
    '<span class="maap-card-summary">' + esc(summary) + '</span>',
    action,
    '</div>',
  ];
  if (config.legacy) {
    parts.push('<div class="maap-card-meta">已按旧单选迁移为统一基线，下单时仅发送新基线策略。</div>');
  }
  if (validationError) {
    parts.push('<div class="maap-alert danger" role="alert"><span class="maap-alert-text">' + esc(validationError) + '</span></div>');
  } else if (!interval) {
    if (config.mode === 'stable') {
      parts.push('<div class="maap-card-meta">科学质量优先 · 推荐表人工审核 · 绝不自动换版</div>');
    }
    parts.push('<div class="maap-card-meta">设置有效起止日期后，将自动预览分段基线覆盖。</div>');
  } else if (preview) {
    parts.push(renderMAAPSegmentedTimeline(preview, config, {compact: true}));
    const metaParts = [];
    if (preview.segments.length) metaParts.push('共 ' + preview.segments.length + ' 段');
    if (config.mode === 'stable') {
      metaParts.push('科学质量优先 · 推荐表人工审核 · 绝不自动换版');
      if (preview.reviewed_on) metaParts.push('审核日期 ' + preview.reviewed_on);
    }
    if (preview.reason) metaParts.push(preview.reason);
    parts.push('<div class="maap-card-meta">' + esc(metaParts.join(' · ')) + '</div>');
    if (stableBlocked) {
      parts.push('<div class="maap-alert danger" role="alert"><span class="maap-alert-text">稳定业务当前不可下单：' +
        esc(preview.reason || '该时段没有经审核可用的推荐基线') + '</span>' +
        '<div class="maap-quick-switches">' +
        '<button type="button" class="maap-quick-btn" data-maap-switch="uniform" data-maap-switch-key="' + esc(key) + '">改选统一基线</button>' +
        '<button type="button" class="maap-quick-btn" data-maap-switch="latest" data-maap-switch-key="' + esc(key) + '">改为最新基线</button>' +
        '</div></div>');
    } else if (stableNeedsChoice) {
      parts.push('<div class="maap-choice-panel"><span>当前时段存在缺失或未收录日期，稳定业务绝不自动换版。请主动确认跳过缺失，或改选其他模式：</span>' +
        '<label class="maap-gap-confirm"><input type="checkbox" data-maap-gap-skip="' + esc(key) + '"' + (gapConfirmed ? ' checked' : '') + '><span>仅下载推荐基线，缺失跳过</span></label>' +
        '<div class="maap-quick-switches">' +
        '<button type="button" class="maap-quick-btn" data-maap-switch="uniform" data-maap-switch-key="' + esc(key) + '">改选统一基线</button>' +
        '<button type="button" class="maap-quick-btn" data-maap-switch="latest" data-maap-switch-key="' + esc(key) + '">改为最新基线</button>' +
        '</div></div>');
    }
    for (const warning of warnings) {
      parts.push('<div class="maap-alert warn"><span class="maap-alert-text">' + esc(warning) + '</span></div>');
    }
  } else if (previewState?.status === 'error') {
    parts.push('<div class="maap-alert warn"><span class="maap-alert-text">分段预览暂不可用：' + esc(previewState.error || '请求失败') + '</span><button type="button" data-maap-retry="' + esc(key) + '">重试预览</button></div>');
  } else if (previewState?.status === 'loading') {
    parts.push('<div class="maap-card-meta">正在预览所选时段的基线分段…</div>');
  } else {
    parts.push('<div class="maap-card-meta">' + esc(modeMeta.desc) + '</div>');
  }
  return '<div class="' + cls + '" data-maap-card="' + esc(key) + '">' + parts.join('') + '</div>';
}

function maapTrigger(key, label, isCard = false) {
  if (isCard) {
    return '<button type="button" class="maap-trigger maap-card-btn" aria-haspopup="dialog" aria-controls="maap-picker" data-maap-key="' +
      esc(key) + '" aria-label="' + esc(maapProductType({product_key: key}) + ' ' + label) + '"><span>' + esc(label) + '</span></button>';
  }
  return '<button type="button" class="maap-trigger" aria-haspopup="dialog" aria-controls="maap-picker" data-maap-key="' +
    esc(key) + '" aria-label="' + esc((key ? maapProductType({product_key: key}) + ' ' : '目录可用基线筛选 ') + label) + '"' +
    (key ? '' : ' id="dl-earthcare-processing_baseline" data-download-filter="processing_baseline"') +
    '><span>筛选</span><b>' + esc(label) + '</b></button>';
}

function maapBatchConsensus(products) {
  if (!products.length) return {uniform: true, mode: 'latest', baselines: [], label: ''};
  const configs = products.map(p => maapBaselineConfig(p));
  const first = configs[0];
  const sameMode = configs.every(c => c.mode === first.mode);
  const firstKey = first.validBaselines.join(',');
  const sameCodes = first.mode !== 'uniform' || configs.every(c => c.validBaselines.join(',') === firstKey && !c.invalidBaselines.length);
  if (!sameMode || !sameCodes) return {uniform: false, mode: 'latest', baselines: [], label: '各产品设置不同'};
  if (first.mode === 'uniform') {
    return {uniform: true, mode: 'uniform', baselines: [...first.validBaselines], label: '统一基线：' + (first.validBaselines.join('、') || '未勾选')};
  }
  return {uniform: true, mode: first.mode, baselines: [], label: MAAP_BASELINE_MODES[first.mode].label + (first.mode === 'stable' ? '（人工审核推荐）' : '')};
}

function renderMAAPBatchBar(selected) {
  const bar = $('#dl-maap-batch');
  if (!bar) return;
  const maapProducts = selected.filter(p => isEarthCAREMAAP(p) && maapFeedRevisions(p).length > 0);
  if (maapProducts.length < 2) {
    bar.hidden = true;
    bar.innerHTML = '';
    return;
  }
  const consensus = maapBatchConsensus(maapProducts);
  bar.hidden = false;
  bar.innerHTML = '<div class="maap-batch-info"><strong>MAAP 基线 · ' + maapProducts.length + ' 个产品</strong>' +
    '<span class="maap-batch-consensus">当前：' + esc(consensus.label) + '</span></div>' +
    '<button type="button" class="maap-batch-btn" aria-haspopup="dialog" aria-controls="maap-picker" data-maap-batch="1">批量配置基线</button>';
}

function maapChoiceList(products, feed, value, query = '', interval = null) {
  const types = new Map(products.map(p => [maapProductType(p), p]));
  const matches = new Map();
  const search = query.trim().toUpperCase();
  for (const [type, product] of types) {
    const choices = maapFeedRevisions(product, feed);
    for (const choice of choices) {
      if (search && !type.includes(search) && !choice.code.includes(search)) continue;
      if (!matches.has(choice.code)) matches.set(choice.code, []);
      matches.get(choice.code).push({...choice, type});
    }
  }
  const row = (code, title, detail, tag = '', warn = false) =>
    '<button type="button" class="maap-choice" data-maap-code="' + esc(code) + '" aria-pressed="' + (code === value) +
    '"><span class="maap-code">' + esc(title) + '</span><span class="maap-copy">' + esc(detail) + '</span>' +
    (tag ? '<small' + (warn ? ' class="risk"' : '') + '>' + esc(tag) + '</small>' : '') + '<i aria-hidden="true"></i></button>';
  if (!matches.size) return '<p class="maap-empty">' + (search ? '没有匹配的产品或基线' : '此产品暂无官方可用基线') + '</p>';
  const entries = [...matches].reverse();
  if (types.size > 1) entries.sort(([a], [b]) => b.localeCompare(a));
  const all = query ? '' : row('', '全部', '仅清除目录筛选条件；已选产品的下载基线模式不受影响。');
  return all + entries.map(([code, group], i) => {
    const item = group[0];
    const single = types.size === 1;
    const dates = item.deployment ? '部署 ' + item.deployment + ' · 官方观测起始日 ' + item.valid_from : '';
    const begin = Date.parse(item.valid_from);
    const risk = interval && single && Number.isFinite(begin) && Date.parse(interval.start) < begin ?
      (Date.parse(interval.end) <= begin ? '早于起始日' : '可能缺前段') : '';
    const names = group.map(r => r.type).sort();
    const detail = single ? dates || item.type : group.length === 1 ? [item.type, dates].filter(Boolean).join(' · ') :
      names.slice(0, 4).join('、') + (names.length > 4 ? ' 等' : '');
    return row(code, code, detail, risk || (single ? (!i && !search ? '最新' : '') : group.length + ' 种'), !!risk);
  }).join('');
}

// One proportional time axis that always fits the given width. Withdrawn
// versions collapse into one bar and the axis starts near the first usable one.
// Colours: the reviewed stable baselines, those reviewed on weak evidence, the
// newest one when it is not among them, and every other version ESA still offers.
const MAAP_TONES = {stable: '稳定推荐', weak: '依据偏弱', frontier: '前沿', older: '旧版'};
function maapTimeline(types, feed, query = '', width = 600) {
  const search = query.trim().toUpperCase();
  const names = [...types].sort().filter(type => {
    const periods = feed?.history?.[type];
    return periods?.length && (type.includes(search) || periods.some(r => r.code.includes(search)));
  });
  if (!names.length) return '';
  const rows = names.map(type => {
    const bars = [];
    for (const r of [...feed.history[type]].sort((a,b) => a.deployment.localeCompare(b.deployment))) {
      const last = bars.at(-1);
      if (!r.available && last && !last.available) Object.assign(last, {to: r.code, end: r.end});
      else bars.push({...r, to: r.code});
    }
    const policy = feed.recommendations?.[type];
    const stable = new Set(policy?.periods?.map(p => p.code));
    const recommended = policy?.evidence === 'weak' ? 'weak' : 'stable';
    const newest = bars.findLast(r => r.available);
    for (const r of bars) r.tone = !r.available ? 'off' : stable.has(r.code) ? recommended : r === newest ? 'frontier' : 'older';
    return {type, bars};
  });
  const all = rows.flatMap(row => row.bars);
  const end = Math.max(...all.map(r => Date.parse(r.end)));
  const usable = all.filter(r => r.available);
  const first = Math.min(...(usable.length ? usable : all).map(r => Date.parse(r.deployment)));
  const start = Math.max(Math.min(...all.map(r => Date.parse(r.deployment))), first - (end - first) * .08);
  const pos = date => Math.max(0, (date - start) / (end - start) * 100);
  const least = 24 / width * 100;
  const tick = new Date(start);
  const step = width < 420 ? 6 : 3;
  tick.setUTCDate(1);
  tick.setUTCHours(0, 0, 0, 0);
  tick.setUTCMonth(Math.floor(tick.getUTCMonth() / step) * step + step);
  let labels = '', lines = '';
  for (; tick < end; tick.setUTCMonth(tick.getUTCMonth() + step)) {
    const month = tick.getUTCMonth();
    const label = !labels || !month ? tick.getUTCFullYear() + (month ? '.' + (month + 1) : '') : month + 1 + '月';
    if (pos(tick) < 100 - 48 / width * 100) labels += '<span style="left:' + pos(tick) + '%">' + label + '</span>';
    lines += '<u style="left:' + pos(tick) + '%"></u>';
  }
  return '<div class="maap-axis" aria-hidden="true">' + labels + '</div>' + rows.map(({type, bars}) => {
    // Very short periods get just enough room for their code; neighbours yield.
    const edges = bars.map(r => pos(Date.parse(r.deployment)));
    edges.push(100);
    for (let i = 1; i < bars.length; i++) edges[i] = Math.max(edges[i], edges[i - 1] + least);
    for (let i = bars.length - 1; i > 0; i--) edges[i] = Math.min(edges[i], edges[i + 1] - least);
    return (names.length > 1 ? '<b>' + esc(type) + '</b>' : '') + '<div class="maap-track">' + lines + bars.map((r, i) => {
      const code = r.to === r.code ? r.code : r.code + '–' + r.to;
      const range = Date.parse(r.end) === end ? r.deployment + ' 起' : r.deployment + ' 至 ' + r.end;
      const detail = (names.length > 1 ? type + '　' : '') + code + '　' + range + '　' + (MAAP_TONES[r.tone] || '已停用');
      return '<button type="button" class="' + r.tone + '" aria-label="' + esc(detail) +
        '" style="left:' + edges[i] + '%;width:' + (edges[i + 1] - edges[i]) + '%">' + (r.available ? esc(r.code) : '') + '</button>';
    }).join('') + '</div>';
  }).join('');
}

function setMAAPProductBaseline(key, {mode, baselines = [], preview = null, gapSkip = false}) {
  const product = state.downloads.catalog.find(p => p.product_key === key);
  if (!product || !isEarthCAREMAAP(product) || !state.downloads.selectedProducts.has(key)) return;
  if (!MAAP_BASELINE_MODES[mode]) return;
  const available = uniqueUpperCodes(maapFeedRevisions(product).map(r => r.code));
  const cleanBaselines = mode === 'uniform' ? uniqueUpperCodes(baselines).filter(code => available.includes(code)).sort() : [];
  discardMAAPPreview(key);
  const next = {...(state.downloads.productOptions[key] || {})};
  delete next.processingBaseline;
  delete next.baselineGapConfirm;
  next.baselineMode = mode;
  next.processingBaselines = cleanBaselines;
  state.downloads.productOptions[key] = next;
  if (preview) {
    const settings = downloadSettings(product);
    const interval = safeMAAPInterval(product, settings);
    const sig = interval ? maapPreviewSignature(key, interval.start, interval.end, mode, cleanBaselines, Boolean(settings.relatedCollections)) : '';
    if (sig && preview.signature === sig) {
      next.baselinePreview = preview;
      next.baselinePreviewState = {signature: preview.signature, status: 'ready'};
      if (gapSkip && mode === 'stable' && preview.requires_choice && !preview.blocked && preview.revision) {
        next.baselineGapConfirm = {action: 'skip', signature: preview.signature, revision: preview.revision};
      }
    }
  }
  state.downloads.productOptions[key] = next;
  renderDownloadSelection();
}

function setMAAPBatchBaseline(keys, {mode, baselines = [], previews = null, gapSkips = null}) {
  if (!MAAP_BASELINE_MODES[mode]) return;
  const requested = uniqueUpperCodes(baselines);
  for (const key of keys) {
    const product = state.downloads.catalog.find(p => p.product_key === key);
    if (!product || !isEarthCAREMAAP(product) || !state.downloads.selectedProducts.has(key)) continue;
    const available = uniqueUpperCodes(maapFeedRevisions(product).map(r => r.code));
    const cleanBaselines = mode === 'uniform' ? requested.filter(code => available.includes(code)).sort() : [];
    discardMAAPPreview(key);
    const next = {...(state.downloads.productOptions[key] || {})};
    delete next.processingBaseline;
    delete next.baselineGapConfirm;
    next.baselineMode = mode;
    next.processingBaselines = cleanBaselines;
    state.downloads.productOptions[key] = next;
    const preview = previews?.get?.(key);
    if (preview) {
      const settings = downloadSettings(product);
      const interval = safeMAAPInterval(product, settings);
      const sig = interval ? maapPreviewSignature(key, interval.start, interval.end, mode, cleanBaselines, Boolean(settings.relatedCollections)) : '';
      if (sig && preview.signature === sig) {
        next.baselinePreview = preview;
        next.baselinePreviewState = {signature: preview.signature, status: 'ready'};
        if (gapSkips?.has?.(key) && mode === 'stable' && preview.requires_choice && !preview.blocked && preview.revision) {
          next.baselineGapConfirm = {action: 'skip', signature: preview.signature, revision: preview.revision};
        }
      }
    }
    state.downloads.productOptions[key] = next;
  }
  renderDownloadSelection();
}

function maapRationaleHTML(types, feed) {
  if (!feed) return '<p>正在读取推荐依据…</p>';
  return [...types].map(type => {
    const policy = feed.recommendations?.[type];
    const name = '<strong>' + esc(type) + '</strong>';
    if (!policy?.reviewed_on || !policy.periods?.length) {
      return '<article>' + name + '<p>暂无经人工审核的推荐，可选择最新基线或统一基线。</p></article>';
    }
    const periods = policy.periods.map(({from, code}) => {
      const unavailable = feed.products?.[type] && !feed.products[type].some(r => r.code === code);
      return '<li><b>' + esc(code) + '</b><time>' + esc(from) + ' 起</time>' +
        (unavailable ? '（已不可用）' : '') + '</li>';
    }).join('');
    return '<article><div class="maap-rationale-head">' + name +
      (policy.evidence === 'weak' ? '<em class="maap-weak">依据偏弱</em>' : '') + '<span>人工审核于 ' +
      esc(policy.reviewed_on) + '</span></div><p>' + esc(policy.reason) +
      '</p><ol class="maap-rationale-periods">' + periods + '</ol></article>';
  }).join('');
}

let maapFeed, maapRequest, maapDraftController;
function openMAAPPicker(trigger, initialModeOverride = '') {
  const dialog = $('#maap-picker');
  const list = $('#maap-choices');
  const input = $('#maap-search');
  const orderPanel = $('#maap-order-panel');
  const modeCards = $('#maap-mode-cards');
  const uniformGroup = $('#maap-uniform-group');
  const uniformList = $('#maap-uniform-list');
  const uniformCount = $('#maap-uniform-count');
  const uniformClear = $('#maap-uniform-clear');
  const uniformError = $('#maap-uniform-error');
  const previewStatus = $('#maap-preview-status');
  const previewBody = $('#maap-preview-body');
  const history = $('#maap-history');
  const chart = $('#maap-chart');
  const detail = $('#maap-period');
  const advice = $('#maap-advice');
  const actions = $('#maap-actions');
  const applyBtn = $('#maap-apply');
  const cancelBtn = $('#maap-cancel');
  const closeBtn = $('#maap-close');

  const isBatch = trigger.dataset?.maapBatch === '1';
  const key = isBatch ? '' : (trigger.dataset?.maapKey || '');
  const scope = isBatch ? 'batch' : key ? 'product' : 'filter';
  const products = (isBatch
    ? selectedDownloadProducts()
    : key ? state.downloads.catalog.filter(p => p.product_key === key) : filteredDownloadProducts(true))
    .filter(p => isEarthCAREMAAP(p));
  const types = new Set(products.map(maapProductType));
  const rationaleToggle = $('#maap-rationale-toggle');
  const rationale = $('#maap-rationale');
  let rationaleUnavailable = false;
  const renderRationale = () => {
    $('#maap-rationale-products').innerHTML = rationaleUnavailable
      ? '<p role="status">推荐依据暂时无法加载，请重新打开基线选择器重试。</p>'
      : maapRationaleHTML(types, maapFeed);
  };
  rationale.hidden = true;
  rationaleToggle.setAttribute('aria-expanded', 'false');
  rationaleToggle.onclick = () => {
    rationale.hidden = !rationale.hidden;
    rationaleToggle.setAttribute('aria-expanded', String(!rationale.hidden));
    if (!rationale.hidden) renderRationale();
  };

  const inspectHistory = event => {
    const bar = event.target.closest?.('button');
    if (bar && detail) detail.textContent = bar.getAttribute('aria-label');
  };
  chart.onpointerover = chart.onfocusin = chart.onclick = inspectHistory;

  const returnFocus = () => {
    const target = isBatch ? document.querySelector('[data-maap-batch]')
      : key ? [...document.querySelectorAll('[data-maap-key]')].find(node => node.dataset.maapKey === key)
      : document.querySelector('#dl-earthcare-processing_baseline');
    target?.focus?.({preventScroll: true});
  };

  const renderSyncStatus = () => {
    if (!rationale.hidden) renderRationale();
    const synced = maapFeed?.checked_at;
    const official = [...types].filter(t => maapFeed?.products?.[t]).length;
    $('#maap-sync').textContent = synced && official ? (maapFeed.stale ? '上次同步 ' : '已同步 ') +
      new Date(synced).toLocaleString('zh-CN', {hour12: false}) + (official < types.size ? ' · 含索引补充' : '') : '使用目录快照';
  };

  let historyQuery = '';
  const renderHistory = (query = historyQuery) => {
    historyQuery = query;
    const html = maapTimeline(types, maapFeed, query, chart.clientWidth || undefined);
    history.hidden = !html;
    chart.innerHTML = html;
    detail.textContent = '';
    $('#maap-legend').innerHTML = Object.entries(MAAP_TONES).filter(([tone]) => html.includes('class="' + tone + '"'))
      .map(([tone, label]) => '<span class="' + tone + '">' + label + '</span>').join('');
  };
  // The panel only has a width once it is open.
  history.ontoggle = () => { if (history.open) renderHistory(); };

  const controller = new AbortController();
  maapRequest?.abort();
  maapDraftController?.abort();
  maapDraftController = null;
  maapRequest = controller;

  const closeDialog = (restore = true) => {
    controller.abort();
    maapDraftController?.abort();
    maapDraftController = null;
    if (dialog.open) dialog.close();
    if (restore) returnFocus();
  };

  dialog.onclose = () => {
    if (!dialog.open) {
      controller.abort();
      maapDraftController?.abort();
      maapDraftController = null;
    }
  };
  closeBtn.onclick = () => closeDialog(true);
  if (cancelBtn) cancelBtn.onclick = () => closeDialog(true);
  dialog.onclick = event => {
    if (event.target !== dialog || typeof dialog.getBoundingClientRect !== 'function') return;
    const rect = dialog.getBoundingClientRect();
    if (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom) closeDialog(true);
  };

  let draftRefreshFeedRef = null;
  if (scope === 'filter') {
    const value = selectedDownloadBaseline();
    $('#maap-kicker').textContent = '目录筛选 · EARTHCARE ESA MAAP';
    $('#maap-title').textContent = '按可用基线筛选目录';
    $('#maap-context').textContent = types.size + ' 种产品 · 仅过滤筛选结果，不改变已选产品的下单基线策略';
    orderPanel.hidden = true;
    actions.hidden = true;
    list.hidden = false;
    input.hidden = types.size <= 1;
    input.value = '';
    advice.hidden = false;
    advice.className = 'dl-advice';
    advice.textContent = '这里列出全部官方可用基线，仅用于缩小目录范围。勾选产品后默认使用“最新基线”模式。';
    history.open = true;

    const renderFilter = () => {
      const focused = document.activeElement?.dataset?.maapCode;
      renderHistory(input.value);
      list.innerHTML = maapChoiceList(products, maapFeed, value, input.value);
      if (focused != null) (list.querySelector('[data-maap-code="' + focused + '"]') || closeBtn)?.focus?.({preventScroll: true});
      renderSyncStatus();
    };
    input.oninput = () => { renderFilter(); list.scrollTop = 0; };
    list.onclick = event => {
      const option = event.target.closest?.('[data-maap-code]');
      if (!option) return;
      const code = option.dataset.maapCode;
      closeDialog(false);
      changeDownloadBaseline(code);
      returnFocus();
    };
    renderFilter();
    list.scrollTop = 0;
    dialog.showModal();
    renderHistory(); // The dialog now has its real width.
    const selected = list.querySelector('[aria-pressed="true"]');
    (selected || closeBtn)?.focus?.({preventScroll: true});
    selected?.scrollIntoView?.({block: 'nearest'});
  } else {
    const orderProducts = products.filter(p => maapFeedRevisions(p).length > 0);
    const initial = isBatch ? maapBatchConsensus(orderProducts) : (() => {
      const cfg = maapBaselineConfig(orderProducts[0]);
      return {uniform: true, mode: cfg?.mode || 'latest', baselines: [...(cfg?.validBaselines || [])], label: ''};
    })();
    const draft = {
      mode: MAAP_BASELINE_MODES[initialModeOverride] ? initialModeOverride : initial.mode,
      baselines: new Set(initial.baselines),
      previews: new Map(),
      gapSkips: new Set(),
      seq: 0,
    };

    $('#maap-kicker').textContent = isBatch ? '批量下载策略 · EARTHCARE ESA MAAP' : '下载基线策略 · EARTHCARE ESA MAAP';
    $('#maap-title').textContent = isBatch ? '批量配置 MAAP 处理基线' : '配置 ' + (types.size === 1 ? [...types][0] : '产品') + ' 处理基线';
    $('#maap-context').textContent = isBatch
      ? orderProducts.length + ' 个已选产品' + (initial.uniform ? ' · 将应用同一基线策略' : ' · 当前各产品设置不一致，应用后统一覆盖')
      : [...types][0] + ' · 预览来自官方目录，实际文件以检索结果为准';
    advice.hidden = true;
    input.hidden = true;
    list.hidden = true;
    orderPanel.hidden = false;
    actions.hidden = false;
    const anyMissingDate = orderProducts.some(p => !safeMAAPInterval(p, downloadSettings(p)));
    history.open = anyMissingDate;

    const availableMap = () => {
      const map = new Map();
      for (const product of orderProducts) {
        for (const rev of maapFeedRevisions(product)) {
          const entry = map.get(rev.code) || {code: rev.code, deployment: rev.deployment, valid_from: rev.valid_from, products: []};
          if (!entry.deployment && rev.deployment) entry.deployment = rev.deployment;
          if (!entry.valid_from && rev.valid_from) entry.valid_from = rev.valid_from;
          entry.products.push(product.product_key);
          map.set(rev.code, entry);
        }
      }
      return [...map.values()].sort((a, b) => {
        const da = String(a.deployment || ''), db = String(b.deployment || '');
        if (da !== db) return db.localeCompare(da);
        return b.code.localeCompare(a.code);
      });
    };

    const draftCompatibilityIssue = () => {
      if (!orderProducts.length) return '暂无可选基线，请先刷新目录。';
      if (draft.mode !== 'uniform') return '';
      if (!draft.baselines.size) return '统一基线模式请至少勾选 1 个基线（绝不自动补其他基线）。';
      const unsupported = orderProducts.filter(p => {
        const codes = new Set(maapFeedRevisions(p).map(r => r.code));
        return ![...draft.baselines].some(code => codes.has(code));
      });
      if (unsupported.length) {
        return unsupported.map(maapProductType).join('、') + ' 不支持当前勾选的任何基线，请补充兼容基线。';
      }
      return '';
    };

    const renderModeCards = () => {
      modeCards.innerHTML = ['latest', 'uniform', 'stable'].map(mode => {
        const meta = MAAP_BASELINE_MODES[mode];
        const checked = draft.mode === mode;
        return '<label class="maap-mode-card mode-' + mode + (checked ? ' active' : '') + '">' +
          '<span class="maap-mode-card-head"><input type="radio" name="maap-mode" value="' + mode + '"' + (checked ? ' checked' : '') + '>' +
          '<strong>' + esc(meta.label) + '</strong><span class="maap-mode-badge">' + esc(meta.badge) + '</span></span>' +
          '<span class="maap-mode-card-desc">' + esc(meta.desc) + '</span></label>';
      }).join('');
    };

    const renderUniformCheckboxes = () => {
      const show = draft.mode === 'uniform';
      uniformGroup.hidden = !show;
      if (!show) return;
      const items = availableMap();
      for (const code of [...draft.baselines]) {
        if (!items.some(item => item.code === code)) draft.baselines.delete(code);
      }
      const singleInterval = !isBatch && orderProducts[0] ? safeMAAPInterval(orderProducts[0], downloadSettings(orderProducts[0])) : null;
      uniformCount.textContent = '已选 ' + draft.baselines.size + ' / ' + items.length + ' 个官方可用基线';
      uniformList.innerHTML = items.map((item, idx) => {
        const checked = draft.baselines.has(item.code);
        const dates = item.deployment ? '部署 ' + item.deployment + ' · 起始 ' + item.valid_from : '官方可用基线';
        const begin = Date.parse(item.valid_from);
        const risk = singleInterval && Number.isFinite(begin) && Date.parse(singleInterval.start) < begin
          ? (Date.parse(singleInterval.end) <= begin ? '早于起始日' : '可能缺前段') : '';
        const tags = [];
        if (idx === 0 && !isBatch) tags.push('<span class="maap-check-tag good">最新</span>');
        if (isBatch) tags.push('<span class="maap-check-tag' + (item.products.length < orderProducts.length ? ' risk' : ' good') + '">' + item.products.length + '/' + orderProducts.length + ' 产品支持</span>');
        if (risk) tags.push('<span class="maap-check-tag risk">' + esc(risk) + '</span>');
        return '<label class="maap-check-row' + (checked ? ' checked' : '') + '">' +
          '<input type="checkbox" name="maap-uniform-code" value="' + esc(item.code) + '"' + (checked ? ' checked' : '') + '>' +
          '<span class="maap-code">' + esc(item.code) + '</span>' +
          '<span class="maap-check-copy"><span>' + esc(dates) + '</span>' + (tags.length ? '<span class="maap-check-tags">' + tags.join('') + '</span>' : '') + '</span></label>';
      }).join('');
      const err = draftCompatibilityIssue();
      uniformError.hidden = !err;
      uniformError.textContent = err;
      applyBtn.disabled = Boolean(err);
    };

    const bindInspect = container => {
      const inspectSeg = event => {
        const btn = event.target.closest?.('[data-maap-seg]');
        if (!btn) return;
        const tip = btn.closest?.('.maap-seg-timeline')?.querySelector?.('.maap-seg-inspect');
        if (tip) tip.textContent = btn.getAttribute('aria-label');
      };
      container.onpointerover = container.onfocusin = container.onclick = inspectSeg;
    };
    bindInspect(previewBody);

    const syncDraftApplyState = () => {
      const compatErr = draftCompatibilityIssue();
      const anyBlocked = draft.mode === 'stable' && [...draft.previews.values()].some(p => p.blocked);
      applyBtn.disabled = Boolean(compatErr) || anyBlocked;
    };

    // Background refreshes keep the visible result and any confirmed gaps.
    const refreshDraftPreview = (background = false) => {
      const seq = ++draft.seq;
      maapDraftController?.abort();
      maapDraftController = null;
      const refreshLater = delay => setTimeout(() => {
        if (seq === draft.seq && dialog.open && !draftCtrl.signal.aborted) refreshDraftPreview(true);
      }, delay);
      if (!background) {
        draft.previews.clear();
        draft.gapSkips.clear();
      }
      const err = draftCompatibilityIssue();
      syncDraftApplyState();
      if (err) {
        previewStatus.textContent = '待修正';
        previewBody.innerHTML = '<div class="maap-preview-empty">' + esc(err) + '</div>';
        return;
      }
      const readyProducts = orderProducts.map(product => {
        const settings = downloadSettings(product);
        return {product, settings, interval: safeMAAPInterval(product, settings)};
      }).filter(item => item.interval);
      if (!readyProducts.length) {
        previewStatus.textContent = '未设置日期';
        previewBody.innerHTML = '<div class="maap-preview-empty">设置起止日期后即可查看分段预览。你也可以先保存基线选择。</div>';
        return;
      }
      const draftCtrl = new AbortController();
      maapDraftController = draftCtrl;
      if (!background) {
        previewStatus.textContent = '正在加载分段预览…';
        previewBody.innerHTML = '<div class="maap-preview-empty">正在生成分段预览…</div>';
      }

      const requested = [...draft.baselines].sort();
      const mode = draft.mode;
      Promise.allSettled(readyProducts.map(async ({product, settings, interval}) => {
        const avail = new Set(maapFeedRevisions(product).map(r => r.code));
        const codes = mode === 'uniform' ? requested.filter(c => avail.has(c)) : [];
        const preview = await requestMAAPPreview(product, interval, {mode, validBaselines: codes}, {signal: draftCtrl.signal, relatedCollections: Boolean(settings.relatedCollections)});
        return {product, preview};
      })).then(results => {
        if (draftCtrl.signal.aborted || seq !== draft.seq || !dialog.open) return;
        if (background && !results.some(result => result.status === 'fulfilled')) {
          refreshLater(10000);
          return;
        }
        const okItems = [];
        const failItems = [];
        const kept = new Map([...draft.gapSkips].map(key => [key, draft.previews.get(key)?.revision]));
        draft.previews.clear();
        draft.gapSkips.clear();
        results.forEach((result, i) => {
          if (result.status === 'fulfilled') {
            draft.previews.set(result.value.product.product_key, result.value.preview);
            if (hasConfirmedMAAPGapSkip(result.value.product.product_key, result.value.preview) ||
                kept.get(result.value.product.product_key) === result.value.preview.revision) {
              draft.gapSkips.add(result.value.product.product_key);
            }
            okItems.push(result.value);
          } else if (result.reason?.name !== 'AbortError') {
            failItems.push({product: readyProducts[i].product, error: result.reason?.message || '预览失败'});
          }
        });
        syncDraftApplyState();
        if (!okItems.length && failItems.length) {
          previewStatus.textContent = '预览失败';
          previewBody.innerHTML = '<div class="maap-alert danger" role="alert"><span class="maap-alert-text">预览暂不可用：' + esc(failItems[0].error) + '</span></div>';
          return;
        }
        const anyBlocked = mode === 'stable' && okItems.some(({preview}) => preview.blocked);
        const indexing = okItems.some(({preview}) => maapIndexing(preview));
        const delays = okItems.map(({preview}) => maapIndexDelay(preview)).filter(Boolean);
        if (delays.length) refreshLater(Math.min(...delays));
        previewStatus.textContent = indexing ? '正在补查官方目录…' : anyBlocked ? '不可下单' : failItems.length ? '部分预览完成' : '已实时预览';
        const html = [];
        if (mode === 'stable') {
          html.push('<div class="maap-alert info"><span class="maap-alert-text">稳定业务：科学质量优先 · 推荐表人工审核 · 绝不自动换版。' +
            (okItems[0]?.preview?.reviewed_on ? '审核日期 ' + esc(okItems[0].preview.reviewed_on) + '。' : '') + '</span></div>');
        }
        const quickSwitches = '<div class="maap-quick-switches">' +
          '<button type="button" class="maap-quick-btn" data-maap-draft-switch="uniform">改选统一基线</button>' +
          '<button type="button" class="maap-quick-btn" data-maap-draft-switch="latest">改为最新基线</button>' +
          '</div>';
        if (isBatch) {
          html.push('<div class="maap-batch-previews">' + okItems.map(({product, preview}) => {
            const pKey = product.product_key;
            const warnings = maapEffectiveWarnings(preview, {mode});
            const blockHtml = mode === 'stable' && preview.blocked
              ? '<div class="maap-alert danger" role="alert"><span class="maap-alert-text">当前时段禁止使用稳定业务下单：' + esc(preview.reason || '无可用推荐基线') + '</span></div>' : '';
            const choiceHtml = mode === 'stable' && preview.requires_choice && !preview.blocked && !maapIndexing(preview)
              ? '<div class="maap-choice-panel"><span>存在缺失或未收录日期，稳定业务绝不自动换版：</span>' +
                '<label class="maap-gap-confirm"><input type="checkbox" data-maap-draft-gap-skip="' + esc(pKey) + '"' + (draft.gapSkips.has(pKey) ? ' checked' : '') + '><span>仅下载推荐基线，缺失跳过</span></label></div>' : '';
            return '<div class="maap-batch-preview-item"><header><strong>' + esc(maapProductType(product)) + '</strong><span>' + esc(preview.segments.length + ' 段') + '</span></header>' +
              renderMAAPSegmentedTimeline(preview, {mode}, {compact: true}) +
              (preview.reason ? '<div class="maap-preview-reason">' + esc(preview.reason) + '</div>' : '') +
              blockHtml + choiceHtml +
              (warnings.length ? '<ul class="maap-warning-list">' + warnings.map(w => '<li>' + esc(w) + '</li>').join('') + '</ul>' : '') +
              '</div>';
          }).join('') + '</div>' + (anyBlocked ? quickSwitches : ''));
        } else {
          const {product, preview} = okItems[0];
          const warnings = maapEffectiveWarnings(preview, {mode});
          html.push(renderMAAPSegmentedTimeline(preview, {mode}, {interactive: true}));
          if (preview.reason) html.push('<div class="maap-preview-reason"><strong>策略说明：</strong>' + esc(preview.reason) + '</div>');
          if (mode === 'stable' && preview.blocked) {
            html.push('<div class="maap-alert danger" role="alert"><span class="maap-alert-text">稳定业务当前禁止下单，请改选统一基线或最新基线。</span>' + quickSwitches + '</div>');
          } else if (mode === 'stable' && preview.requires_choice && !maapIndexing(preview)) {
            html.push('<div class="maap-choice-panel"><span>当前时段存在缺失或未收录日期，稳定业务绝不自动换版。请确认跳过缺失或改选模式：</span>' +
              '<label class="maap-gap-confirm"><input type="checkbox" data-maap-draft-gap-skip="' + esc(product.product_key) + '"' + (draft.gapSkips.has(product.product_key) ? ' checked' : '') + '><span>仅下载推荐基线，缺失跳过</span></label>' +
              quickSwitches + '</div>');
          }
          if (warnings.length) html.push('<ul class="maap-warning-list">' + warnings.map(w => '<li>' + esc(w) + '</li>').join('') + '</ul>');
        }
        if (failItems.length) {
          html.push('<div class="maap-alert warn"><span class="maap-alert-text">' + esc(failItems.map(f => maapProductType(f.product) + ' 预览失败：' + f.error).join('；')) + '</span></div>');
        }
        previewBody.innerHTML = html.join('');
      });
    };

    const switchDraftMode = nextMode => {
      if (!MAAP_BASELINE_MODES[nextMode]) return;
      draft.mode = nextMode;
      const cards = [...(modeCards.querySelectorAll?.('.maap-mode-card') || [])];
      if (cards.length) {
        for (const card of cards) {
          const inputEl = card.querySelector?.('input[name="maap-mode"]');
          const active = inputEl?.value === draft.mode;
          card.classList?.toggle?.('active', active);
          if (inputEl) inputEl.checked = active;
        }
      } else {
        renderModeCards();
      }
      renderUniformCheckboxes();
      refreshDraftPreview();
    };

    previewBody.onchange = event => {
      const skipKey = event.target?.dataset?.maapDraftGapSkip;
      if (!skipKey) return;
      if (event.target.checked) draft.gapSkips.add(skipKey);
      else draft.gapSkips.delete(skipKey);
    };
    const origBindInspect = previewBody.onclick;
    previewBody.onclick = event => {
      const sw = event.target?.closest?.('[data-maap-draft-switch]');
      if (sw) {
        switchDraftMode(sw.dataset.maapDraftSwitch);
        return;
      }
      origBindInspect?.(event);
    };

    const renderOrderDialog = () => {
      renderModeCards();
      renderUniformCheckboxes();
      renderHistory();
      renderSyncStatus();
    };

    modeCards.onchange = event => {
      if (event.target?.name !== 'maap-mode') return;
      switchDraftMode(event.target.value);
    };
    uniformList.onchange = event => {
      if (event.target?.name !== 'maap-uniform-code') return;
      const code = event.target.value;
      if (event.target.checked) draft.baselines.add(code);
      else draft.baselines.delete(code);
      event.target.closest?.('.maap-check-row')?.classList?.toggle?.('checked', event.target.checked);
      const items = availableMap();
      uniformCount.textContent = '已选 ' + draft.baselines.size + ' / ' + items.length + ' 个官方可用基线';
      const err = draftCompatibilityIssue();
      uniformError.hidden = !err;
      uniformError.textContent = err;
      syncDraftApplyState();
      refreshDraftPreview();
    };
    uniformClear.onclick = () => {
      draft.baselines.clear();
      renderUniformCheckboxes();
      refreshDraftPreview();
    };
    applyBtn.onclick = () => {
      const err = draftCompatibilityIssue();
      if (err) {
        uniformError.hidden = false;
        uniformError.textContent = err;
        return;
      }
      if (draft.mode === 'stable' && [...draft.previews.values()].some(p => p.blocked)) return;
      const mode = draft.mode;
      const baselines = mode === 'uniform' ? [...draft.baselines].sort() : [];
      const previews = new Map(draft.previews);
      const gapSkips = new Set(draft.gapSkips);
      closeDialog(false);
      if (isBatch) setMAAPBatchBaseline(orderProducts.map(p => p.product_key), {mode, baselines, previews, gapSkips});
      else if (orderProducts[0]) {
        const pk = orderProducts[0].product_key;
        setMAAPProductBaseline(pk, {mode, baselines, preview: previews.get(pk) || null, gapSkip: gapSkips.has(pk)});
      }
      returnFocus();
    };

    draftRefreshFeedRef = () => {
      renderOrderDialog();
      refreshDraftPreview();
    };
    renderOrderDialog();
    dialog.showModal();
    renderHistory(); // The dialog now has its real width.
    const checkedRadio = modeCards.querySelector('input[type="radio"]:checked');
    (checkedRadio || closeBtn)?.focus?.({preventScroll: true});
    refreshDraftPreview();
  }

  json('/api/v1/downloads/maap-baselines', {signal: controller.signal}).then(feed => {
    if (!dialog.open || controller.signal.aborted || !feed?.products) return;
    const changed = applyMAAPFeed(feed);
    if (changed) refreshDownloadFilters();
    else if (key) renderDownloadSelection();
    renderHistory(scope === 'filter' ? input.value : '');
    renderSyncStatus();
    if (scope === 'filter') {
      const focused = document.activeElement?.dataset?.maapCode;
      list.innerHTML = maapChoiceList(products, maapFeed, selectedDownloadBaseline(), input.value);
      if (focused != null) (list.querySelector('[data-maap-code="' + focused + '"]') || closeBtn)?.focus?.({preventScroll: true});
    } else if (changed && !orderPanel.hidden && draftRefreshFeedRef) {
      draftRefreshFeedRef();
    }
  }).catch(() => {
    if (controller.signal.aborted) return;
    $('#maap-sync').textContent = '同步暂不可用 · 使用缓存';
    rationaleUnavailable = !maapFeed?.recommendations;
    if (!rationale.hidden) renderRationale();
  });
}

function selectedDownloadBaseline() {
  return state.downloads.filters.processing_baseline?.values().next().value || '';
}

function changeDownloadBaseline(value) {
  // Catalog baseline filter only filters search results and never alters selected order modes.
  state.downloads.filters.processing_baseline = new Set(value ? [value] : []);
  refreshDownloadFilters();
}

function selectedDownloadVersion() {
  return state.downloads.filters.processing_version?.values().next().value || '';
}

function changeDownloadVersion(value) {
  state.downloads.filters.processing_version = new Set(value ? [value] : []);
  if (value) for (const product of filteredDownloadProducts()) {
    const key = product.product_key;
    if (state.downloads.selectedProducts.has(key)) {
      state.downloads.productOptions[key] = {...state.downloads.productOptions[key], processingVersion: value};
    }
  }
  refreshDownloadFilters();
}

function downloadVersionAlternativesLabel(product) {
  const versions = new Set((product.version_alternatives || []).map(other => other.version).filter(Boolean));
  versions.delete(productVersion(product));
  return versions.size ? '另有版本 ' + [...versions].join(' / ') : '';
}

function downloadScanEvidenceLabel(product) {
  const samples = downloadTimeProfile(product).observed_scan_modes || [];
  // These are actual observed file modes on the specified dates, not
  // extrapolated operational periods or exact transition timestamps.
  return samples.map(item => item.date + ' ' + item.mode).join(' / ');
}

function closeDownloadFilters(except = null) {
  for (const filter of document.querySelectorAll('.download-filter[open]')) if (filter !== except) filter.open = false;
}

function filteredDownloadProducts(ignoreBaseline = false) {
  const search = ($('#dl-search').value || '').trim().toLowerCase();
  return state.downloads.catalog.filter(product => distributorOnline(product) && dlStages.every(([id, , field]) => {
    if (ignoreBaseline && id === 'processing_baseline') return true;
    const selected = state.downloads.filters[id];
    return !selected?.size || downloadFilterValues(id, product, field).some(value => selected.has(value));
  }) && (!search || [product.satellite, product.instrument, product.data_type, product.display_name,
    product.product_name, product.product_code, earthcareDistributor(product), earthcareCollection(product),
    product.version, product.official_id, product.product_key].join(' ').toLowerCase().includes(search)));
}

let defaultDownloadDistributor = null;

// Preselect MAAP while only EarthCARE is listed. Any choice made by the user,
// including "all", replaces this set and is left alone.
function applyDefaultDownloadDistributor(items) {
  const current = state.downloads.filters.distributor;
  if (current && current !== defaultDownloadDistributor) return;
  const maapOnly = items.length > 0 && items.every(product => product.source_id === 'earthcare') &&
    items.some(product => earthcareDistributor(product) === 'ESA MAAP');
  defaultDownloadDistributor = new Set(maapOnly ? ['ESA MAAP'] : []);
  state.downloads.filters.distributor = defaultDownloadDistributor;
}

function changeDownloadDistributor(value) {
  state.downloads.filters.distributor = new Set(value ? [value] : []);
  // Collections belong to one channel, so drop those the new choice cannot match.
  const collections = new Set(state.downloads.catalog.filter(product => !value || earthcareDistributor(product) === value).map(earthcareCollection));
  state.downloads.filters.collection = new Set([...(state.downloads.filters.collection || [])].filter(item => collections.has(item)));
  refreshDownloadFilters();
}

function refreshDownloadFilters() {
  const holder = $('#dl-filters');
  const focus = holder.contains?.(document.activeElement) ? document.activeElement : null;
  const opened = new Set([...(holder.querySelectorAll?.('details[open]') || [])].map(node => node.dataset.filter));
  let items = state.downloads.catalog.filter(distributorOnline);
  const controls = [];
  let primaryCount = 0;
  const explanations = {
    temporal: '时间组织形式：固定时次、时间覆盖区间或周期产品。时间覆盖区间指单个文件对应的起止时间。',
    time_semantic: '产品类别：按观测、反演、合成、累计、统计等科学数据处理性质分类。',
  };
  for (const [id, name, field] of dlStages) {
    if (id === 'distributor') {
      primaryCount = controls.length;
      applyDefaultDownloadDistributor(items);
    }
    const earthcareOnly = items.length > 0 && items.every(product => product.source_id === 'earthcare');
    const label = id === 'version' && earthcareOnly ? '目录版本' : name;
    const values = uniqueSorted(items.flatMap(product => downloadFilterValues(id, product, field)));
    const keepUnmatched = state.downloads.catalogLoading || id === 'distributor' || id === 'collection';
    const selected = new Set([...(state.downloads.filters[id] || [])].filter(value => keepUnmatched || values.includes(value)));
    if (id !== 'distributor') state.downloads.filters[id] = selected;
    if (id === 'processing_baseline' || id === 'processing_version') {
      // MAAP uses baselines and G-Portal uses processing versions.
      const jaxa = id === 'processing_version';
      if (!items.some(product => product.source_id === 'earthcare' && (earthcareDistributor(product) === 'JAXA G-Portal') === jaxa)) continue;
      if (id === 'processing_baseline' && values.length) {
        controls.push('<div class="download-filter-field"><span>可用基线</span>' + maapTrigger('', selectedDownloadBaseline() || '全部') + '</div>');
        continue;
      }
      controls.push('<label class="download-filter-field">' + name +
        '<select id="dl-earthcare-' + id + '" data-download-filter="' + id + '"' + (values.length ? '' : ' disabled') + '>' +
        '<option value="">' + (values.length ? '全部' : '暂无已索引版本') + '</option>' +
        values.map(value => '<option value="' + esc(value) + '"' + (selected.has(value) ? ' selected' : '') + '>' +
          esc(value) + '</option>').join('') + '</select></label>');
      continue;
    }
    if (!values.length && !selected.size) continue;
    const collectionLabels = id === 'collection' ? new Map(items.map(product => [earthcareCollection(product), earthcareCollectionOption(product)])) : null;
    const optionName = value => id === 'source' ? sourceFamilyLabels[value] || value :
      collectionLabels?.get(value) || downloadFieldLabel(value);
    const summary = selected.size ? [...selected].map(optionName).join('、') : '全部';
    controls.push('<div class="download-filter-field"><span' + (explanations[id] ? ' title="' + esc(explanations[id]) + '"' : '') + '>' + esc(label) + '</span><details class="download-filter" data-filter="' + id + '"' + (opened.has(id) ? ' open' : '') + '>' +
      '<summary aria-label="' + esc(label + '：' + summary) + '"><span>' + esc(summary) + '</span></summary><div class="download-filter-options">' +
      '<button type="button" data-download-filter-clear="' + id + '">全部' + esc(label) + '</button>' +
      uniqueSorted([...values, ...selected]).map(value => '<label><input type="' + (id === 'distributor' ? 'radio" name="dl-distributor' : 'checkbox') + '" data-download-filter="' + id + '" value="' + esc(value) + '"' +
        (selected.has(value) ? ' checked' : '') + '><span>' + esc(optionName(value)) +
        (id === 'temporal' ? '<small class="download-filter-hint">' + esc(downloadTemporalOptionHint(value)) + '</small>' : '') +
        '</span></label>').join('') +
      (id === 'distributor' ? [...offlineDistributors].map(name => '<label class="offline"><input type="radio" name="dl-distributor" disabled><span>' +
        esc(name) + '（暂时下线）</span></label>').join('') : '') +
      '</div></details></div>');
    if (selected.size) items = items.filter(product => downloadFilterValues(id, product, field).some(value => selected.has(value)));
  }
  const extra = controls.splice(primaryCount);
  const active = dlStages.slice(dlStages.findIndex(([id]) => id === 'distributor')).filter(([id]) => state.downloads.filters[id]?.size).map(([id,label]) =>
    label + ' ' + [...state.downloads.filters[id]].join('、'));
  const expanded = holder.querySelector?.('.dl-extra')?.open;
  holder.innerHTML = controls.join('') + (extra.length ?
    '<details class="dl-extra"' + (expanded ? ' open' : '') + '><summary>更多筛选<span>' +
    esc(active.join(' · ') || (items.some(p => p.source_id === 'earthcare') ? '渠道、集合、基线与版本' : '版本、区域、分辨率与时间')) +
    '</span></summary><div class="download-product-filters">' + extra.join('') + '</div></details>' : '');
  if (focus) {
    const {downloadFilter, downloadFilterClear} = focus.dataset;
    if (downloadFilter === 'processing_baseline' || downloadFilter === 'processing_version') {
      holder.querySelector('#dl-earthcare-' + downloadFilter)?.focus();
    } else {
      const filter = downloadFilter || downloadFilterClear || focus.parentElement?.dataset.filter;
      const details = [...holder.querySelectorAll('details')].find(node => node.dataset.filter === filter);
      const option = downloadFilter && [...(details?.querySelectorAll('input') || [])].find(input => input.value === focus.value);
      (option || details?.querySelector('summary'))?.focus();
    }
  }
  renderDownloadSelection();
}

const earthcareCollectionLabels = {open: '公开集合', calval: 'Cal/Val', commissioning: 'Commissioning'};

function earthcareDistributor(product) {
  if (product.source_id !== 'earthcare') return '';
  const key = product.product_key || product.collection_id || product.id;
  return product.metadata?.distributor || (key?.startsWith('earthcare:GPortal:') ? 'JAXA G-Portal' : 'ESA MAAP');
}

function earthcareCollection(product) {
  const distributor = earthcareDistributor(product);
  if (!distributor) return '';
  const key = product.product_key || product.collection_id || product.id || '';
  if (distributor === 'JAXA G-Portal') return product.metadata?.official_id || product.official_id || key;
  return product.metadata?.stac_collection || key.split(':')[1] || '';
}

function earthcareCollectionLabel(product) {
  return earthcareCollectionLabels[product.metadata?.access_class] || earthcareCollection(product);
}

function earthcareCollectionOption(product) {
  const collection = earthcareCollection(product);
  const label = earthcareDistributor(product) === 'JAXA G-Portal' ? product.data_type : earthcareCollectionLabel(product);
  return [...new Set([label, collection].filter(Boolean))].join(' · ');
}

function downloadCollectionIsExplicit(product) {
  return product.source_id === 'earthcare' && (
    state.downloads.filters.collection?.has(earthcareCollection(product)) ||
    state.downloads.filters.version?.has(productVersion(product)) || false);
}

function downloadProductFields(product, band = 0, grouped = false) {
  const code = product.data_type || product.product_code || '';
  const version = productVersion(product);
  let collection = '';
  if (product.source_id === 'earthcare') collection = earthcareCollectionLabel(product);
  else if (grouped && (!version || product.version_alternatives?.some(alternative => alternative.version === version))) {
    collection = product.official_id || product.product_key;
  }
  return [['卫星', product.satellite],
    ['传感器', downloadFieldLabel(downloadFilterValues('instrument', product, p => p.instrument)[0])],
    ['级别', downloadFieldLabel(downloadFilterValues('level', product, p => p.level)[0])],
    ['产品', code], [product.source_id === 'earthcare' ? '目录版本' : '版本', version],
    ['集合', collection],
    ['分发渠道', earthcareDistributor(product)],
    ['其他版本', grouped || product.source_id === 'earthcare' ? '' : downloadVersionAlternativesLabel(product)],
    ['区域', downloadFieldLabel(downloadFilterValues('area', product, p => p.area_type)[0])],
    ['标称分辨率', downloadResolutionLabel(product, band)],
    ['时间组织形式', downloadSelectionLabel(product)],
    ['产品类别', downloadProductCategoryLabel(product)],
    ['时间特征', downloadScientificTimeLabel(product)],
    ['更新周期', downloadNominalUpdateLabel(product)],
    ['时间依据', downloadCoverageBasisLabel(product)],
    ['核验日扫描模式（非切换日期）', downloadScanEvidenceLabel(product)]]
    .filter(([,value]) => value);
}

function downloadProductCopy(fields, name, title = name) {
  return '<span class="download-product-copy"><span class="download-product-line">' +
    fields.map(([label, value]) => '<span class="download-product-tag" title="' + esc(label + '：' + value) + '">' +
      (label === '版本' || label === '目录版本' ? label + ' ' : '') + esc(value) + '</span>').join('') + '</span>' +
    (name ? '<span class="download-product-name" title="' + esc(title) + '">' + esc(name) + '</span>' : '') + '</span>';
}

function downloadProductRow(product, selected = false, grouped = false) {
  const settings = selected ? downloadSettings(product) : null;
  const shared = product.shared_asset_family && !(settings ? settings.exactCollection : downloadCollectionIsExplicit(product));
  const name = shared ? downloadCommonProductName(product) : downloadProductName(product);
  const heading = [...new Set([product.satellite, product.data_type || product.product_code].filter(Boolean))].join(' · ') || name;
  const fields = downloadProductFields(product, settings?.band || 0, grouped)
    .filter(([label]) => !shared || (label !== '集合' && label !== '目录版本'));
  const description = downloadProductCopy(fields, name, earthcareCollection(product) || product.official_id || name);
  if (selected) return '<div class="download-selected-item"><div class="download-selected-product">' + description +
    '<button type="button" data-download-remove="' + esc(product.product_key) + '" aria-label="移除 ' + esc(heading) + '">×</button></div>' +
    maapProductGuide(product, settings) +
    downloadProductOptions(product) + '</div>';
  return '<label class="download-product-row"><input type="checkbox" data-download-product="' + esc(product.product_key) + '"' +
    (state.downloads.selectedProducts.has(product.product_key) ? ' checked' : '') + '>' + description + '</label>';
}

function downloadProductGroups(products) {
  const groups = new Map();
  for (const product of products) {
    const variants = product.version_alternatives || [];
    const key = product.collection_family || (product.source_id !== 'earthcare' && variants.length ?
      [product.product_key, ...variants.map(variant => variant.product_key)].sort()[0] : product.product_key);
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(product);
  }
  return [...groups.entries()];
}

const earthcareAccessOrder = ['open', 'calval', 'commissioning'];

function downloadPreferredCollection(products) {
  return earthcareAccessOrder.map(access => products.find(product => product.metadata?.access_class === access)).find(Boolean) || products[0];
}

function downloadCommonProductName(product) {
  const name = downloadProductName(product);
  if (product.source_id === 'earthcare') {
    return name.replace(/ for (?:Cal\/Val Users|the Commissioning Team)(?= · |$)/, '');
  }
  const release = /^Rel(.+)$/i.exec(productVersion(product));
  const suffix = release && ' Release ' + release[1];
  return suffix && name.endsWith(suffix) ? name.slice(0, -suffix.length) : name;
}

function downloadProductGroupRow(key, products, opened) {
  const choices = downloadDistinctAccessProducts(products);
  if (choices.length === 1) return downloadProductRow(choices[0]);
  const fieldsByProduct = choices.map(product => new Map(downloadProductFields(product, 0, true)));
  const fields = [...fieldsByProduct[0]].filter(([label, value]) => fieldsByProduct.every(fields => fields.get(label) === value));
  const selected = products.filter(product => state.downloads.selectedProducts.has(product.product_key)).length;
  const versions = new Set(choices.map(productVersion).filter(Boolean));
  if (products[0].collection_family) fields.push(['集合数', choices.length + ' 个集合']);
  else if (versions.size > 1) fields.push(['版本数', versions.size + ' 个版本']);
  else fields.push(['集合数', choices.length + ' 个集合']);
  if (selected) fields.push(['已选', '已选 ' + selected + ' 个']);
  const names = choices.map(downloadCommonProductName);
  const name = names.every(value => value === names[0]) ? names[0] : '';
  const options = choices.map(product => downloadProductRow(product, false, true)).join('');
  return '<details class="download-product-family" data-download-family="' + esc(key) + '"' +
    (opened.has(key) ? ' open' : '') + '><summary class="download-product-family-summary">' +
    downloadProductCopy(fields, name) +
    '</summary><div class="download-product-family-options">' + options + '</div></details>';
}

function downloadDistinctAccessProducts(products) {
  if (!products.some(product => product.shared_asset_family)) return products;
  const variants = new Map();
  for (const product of products) {
    const key = product.shared_asset_family || product.product_key;
    if (!variants.has(key)) variants.set(key, []);
    variants.get(key).push(product);
  }
  return [...variants.values()].map(items => {
    const family = items[0].shared_asset_family;
    if (!family) return items[0];
    const candidates = selectedDownloadBaseline() || items.some(downloadCollectionIsExplicit) ? items : state.downloads.catalog;
    const selected = candidates.find(product => product.shared_asset_family === family &&
      state.downloads.selectedProducts.has(product.product_key));
    return selected || downloadPreferredCollection(items);
  });
}

function downloadResultChoices(groups) {
  return groups.flatMap(([, products]) => {
    if (!products[0].collection_family || products[0].shared_asset_family) return downloadDistinctAccessProducts(products);
    const chosen = products.filter(product => state.downloads.selectedProducts.has(product.product_key));
    if (chosen.length) return chosen;
    return [downloadPreferredCollection(products)];
  });
}

function guideDownload(selected, matches) {
  let issue = '';
  for (const product of selected) {
    const settings = downloadSettings(product);
    if (!settings.start || !settings.end) {
      issue = settings.customTime ? '展开该产品的时间设置，补齐单独日期。' : '设置统一起止日期，结束日也会包含在内。';
      break;
    }
    try { downloadProductInterval(product,settings); }
    catch (error) { issue = downloadProductName(product) + ' · ' + error.message; break; }
    if (isEarthCAREMAAP(product)) {
      const maapCfg = maapBaselineConfig(product);
      const maapErr = maapConfigValidationError(maapCfg);
      if (maapErr) { issue = maapProductType(product) + ' · ' + maapErr; break; }
      if (maapCfg.mode === 'stable') {
        const mp = getMatchingMAAPPreview(product, safeMAAPInterval(product, settings), maapCfg, Boolean(settings.relatedCollections));
        if (mp?.blocked) { issue = maapProductType(product) + ' · 稳定业务不可下单，请改选统一基线或最新基线。'; break; }
        if (mp?.requires_choice && !hasConfirmedMAAPGapSkip(product.product_key, mp)) {
          issue = maapProductType(product) + ' · 请勾选“仅下载推荐基线，缺失跳过”或改选其他基线。';
          break;
        }
      }
    }
  }
  const step = !selected.length ? 0 : issue ? 1 : 2;
  for (const button of document.querySelectorAll('[data-guide]')) {
    const index = Number(button.dataset.guide);
    button.disabled = index > step;
    button.setAttribute('aria-current', index === step ? 'step' : 'false');
    button.querySelector('b').textContent = index < step ? '✓' : index + 1;
  }
  const hint = !selected.length ? (matches || state.downloads.catalogLoading ?
    '输入产品代码直接搜索，或按卫星、传感器逐步缩小范围。' : '没有匹配结果。清空筛选后，可尝试只输入产品代码。') :
    issue || (selected.some(isEarthCAREMAAP) ?
      '新订单默认“最新基线”模式。可在已选产品卡片中配置策略并核对分段预览，确认后再提交。' :
      '预览中可核对产品、日期和预计容量。确认后才会提交。');
  const next = $('#dl-next');
  if (next.textContent !== hint) next.textContent = hint;
}

let dlRenderSeq = 0;
function renderDownloadSelection() {
  const seq = ++dlRenderSeq;
  const filtered = filteredDownloadProducts();
  const groups = downloadProductGroups(filtered);
  const choices = downloadResultChoices(groups);
  const selected = selectedDownloadProducts();
  $('#dl-filtered-count').textContent = String(groups.length);
  $('#dl-selected-count').textContent = '已选 ' + selected.length + ' 个';
  $('#dl-basket-count').textContent = String(selected.length);
  guideDownload(selected,groups.length);
  const resultsEl = $('#dl-product-results');
  const openedGroups = new Set([...(resultsEl.querySelectorAll?.('[data-download-family][open]') || [])]
    .map(node => node.dataset.downloadFamily));
  const focusedProduct = resultsEl.contains?.(document.activeElement) ? document.activeElement.dataset.downloadProduct : '';
  const renderGroups = entries => entries.map(([key, products]) => downloadProductGroupRow(key, products, openedGroups)).join('');
  const restoreProductFocus = () => {
    if (!focusedProduct || document.activeElement !== document.body) return;
    const input = [...(resultsEl.querySelectorAll?.('[data-download-product]') || [])]
      .find(element => element.dataset.downloadProduct === focusedProduct);
    input?.focus();
  };
  const chunkSize = 60;
  if (!groups.length) {
    resultsEl.innerHTML = '<div class="download-picker-empty">' + (state.downloads.catalogLoading ? '正在读取产品目录…' : '没有匹配的产品') + '</div>';
  } else {
    resultsEl.innerHTML = renderGroups(groups.slice(0, chunkSize));
    restoreProductFocus();
    if (groups.length > chunkSize && typeof resultsEl.insertAdjacentHTML === 'function') {
      (async () => {
        for (let offset = chunkSize; offset < groups.length; offset += chunkSize) {
          await yieldToMain();
          if (seq !== dlRenderSeq) return;
          resultsEl.insertAdjacentHTML('beforeend', renderGroups(groups.slice(offset, offset + chunkSize)));
          restoreProductFocus();
        }
      })();
    }
  }
  const opened = new Set([...($('#dl-selected-products').querySelectorAll?.('details[open]') || [])].map(node => node.dataset.downloadOptions));
  $('#dl-selected-products').innerHTML = selected.map(product => downloadProductRow(product, true)).join('') ||
    '<div class="download-picker-empty">勾选产品后，可在这里统一设置日期，或单独调整每个产品。</div>';
  for (const editor of $('#dl-selected-products').querySelectorAll?.('details') || []) if (opened.has(editor.dataset.downloadOptions)) editor.open = true;
  const checked = choices.filter(product => state.downloads.selectedProducts.has(product.product_key)).length;
  $('#dl-select-results').checked = choices.length > 0 && checked === choices.length;
  $('#dl-select-results').indeterminate = checked > 0 && checked < choices.length;
  $('#dl-select-results').disabled = choices.length === 0;
  $('#dl-clear-selection').disabled = selected.length === 0;
  $('#dl-submit').disabled = state.downloads.submitting || selected.length === 0;
  renderSharedDownloadOptions(selected);
  renderMAAPBatchBar(selected);
  syncMAAPPreviews();
}

function sharedDownloadCapabilities(products = selectedDownloadProducts()) {
  const first = products[0], profile = first && downloadTimeProfile(first);
  const sameInstrument = !!first?.instrument && products.every(product => product.instrument === first.instrument);
  const time = sameInstrument && profile.kind === 'scan' && profile.cadence_minutes > 0 && products.every(product => {
    const other = downloadTimeProfile(product);
    return other.kind === profile.kind && other.cadence_minutes === profile.cadence_minutes &&
      (other.selection_minutes || other.cadence_minutes) === (profile.selection_minutes || profile.cadence_minutes) &&
      (other.selection_basis || '') === (profile.selection_basis || '');
  });
  const bandKey = product => JSON.stringify([...(product.bands || [])].sort((a,b) => a.number-b.number)
    .map(band => [band.number, band.wavelength, band.resolution]));
  const band = sameInstrument && !!first.bands?.length && first.bands.every(band => band.wavelength && band.resolution) &&
    products.every(product => bandKey(product) === bandKey(first));
  return {time, band};
}

function renderSharedDownloadOptions(products) {
  const capabilities = sharedDownloadCapabilities(products), first = products[0];
  const settings = products.map(downloadSettings);
  const commonMode = settings.length && settings.every(value => value.mode === settings[0].mode && (value.mode !== 'custom' || value.custom === settings[0].custom)) ? settings[0].mode : '';
  const commonBand = settings.length && settings.every(value => value.band === settings[0].band) ? String(settings[0].band) : '';
  $('#dl-shared-options').innerHTML = '<label>统一时次<select data-shared-option="mode" aria-label="统一时次"' + (capabilities.time ? '' : ' disabled') + '>' +
    (capabilities.time ? '<option value="" disabled' + (!commonMode ? ' selected' : '') + '>分别设置</option>' + downloadTimeModes(commonMode, first) : '<option>不可统一</option>') + '</select></label>' +
    (capabilities.time && commonMode === 'custom' ? downloadTimePicker(first, settings[0], true) : '') +
    '<label>统一波段<select data-shared-option="band" aria-label="统一波段"' + (capabilities.band ? '' : ' disabled') + '>' +
    (capabilities.band ? '<option value="" disabled' + (commonBand === '' ? ' selected' : '') + '>分别设置</option><option value="0"' + (commonBand === '0' ? ' selected' : '') + '>全部波段</option>' +
      first.bands.map(band => '<option value="' + band.number + '"' + (commonBand === String(band.number) ? ' selected' : '') + '>' + esc(downloadBandLabel(first,band.number)) + '</option>').join('') : '<option>不可统一</option>') + '</select></label>';
}

function changeSharedDownloadOption(field, value) {
  const products = selectedDownloadProducts(), capabilities = sharedDownloadCapabilities(products);
  if ((field === 'band' && !capabilities.band) || (['mode','custom'].includes(field) && !capabilities.time)) return;
  if (value === '' && field !== 'custom') return;
  if (field === 'band' && value !== '0' && !products[0]?.bands.some(band => band.number === Number(value))) return;
  if (field === 'mode' && !['all','hourly','synoptic','custom'].includes(value)) return;
  const profile = downloadTimeProfile(products[0]);
  if (field === 'mode' && ['hourly','synoptic'].includes(value) && 60 % (profile.selection_minutes || profile.cadence_minutes) !== 0) return;
  if (!['band','mode','custom'].includes(field)) return;
  for (const product of products) {
    const key = product.product_key;
    const saved = {...(state.downloads.productOptions[key] || {})};
    if (field === 'band') saved.band = Number(value);
    else {
      saved[field] = value;
      if (saved.granules) saved.granules = {...saved.granules, selected:[]};
      if (field === 'custom') saved.mode = 'custom';
      if (field === 'mode' && value === 'custom') saved.custom = downloadSettings(products[0]).custom;
    }
    state.downloads.productOptions[key] = saved;
  }
  renderDownloadSelection();
}

function commonDownloadSettings() {
  return {start: $('#dl-start').value, end: $('#dl-end').value};
}

function downloadTimeProfile(product) {
  return product.time_profile || {kind: 'observation', label: '数据时间'};
}

// Time selection, scientific meaning and evidence are independent facets.
// Keep the original kind as the server-side scheduling contract.
function downloadSelectionLabel(product) {
  const {kind, label} = downloadTimeProfile(product);
  if (kind === 'scan') return label || '扫描时次';
  if (['daily', 'composite', 'monthly', 'annual'].includes(kind)) return '周期产品';
  return '时间覆盖区间';
}

function downloadTemporalOptionHint(value) {
  if (value === '扫描时次') return '按具体扫描时刻检索，历史模式可能变化';
  if (value === '半小时时次') return '按 UTC 整点与半点选择 IMERG 降水合成';
  if (value === '时间覆盖区间') return '按单个文件的观测或有效时间起止范围检索';
  if (value === '周期产品') return '按日、月、年或多日周期检索';
  return '';
}

function downloadProductCategoryLabel(product) {
  const semantic = downloadTimeProfile(product).semantic;
  const labels = {
    observation: '观测产品',
    scanning: '扫描观测',
    sounding: '探测产品',
    sensor: '仪器观测',
    derived: '反演及派生产品',
    event: '事件探测',
    accumulation: '累计产品',
    composite: '合成产品',
    statistics: '统计产品',
    reanalysis: '再分析产品',
    ancillary: '辅助数据',
  };
  return labels[semantic] || '';
}

function downloadScientificTimeLabel(product) {
  const profile = downloadTimeProfile(product);
  if (['event', 'accumulation', 'reanalysis', 'composite', 'statistics', 'ancillary', 'scanning', 'sounding'].includes(profile.semantic)) {
    return profile.semantic_label || downloadTimeLabel(product);
  }
  if (profile.semantic === 'observation' && profile.subtype === 'swath') return '沿轨观测';
  return '';
}

function downloadNominalUpdateLabel(product) {
  const minutes = downloadTimeProfile(product).nominal_update_minutes;
  if (minutes === 60) return '标称每小时更新';
  if (minutes === 1440) return '标称每日更新';
  return minutes > 0 ? '标称每 ' + minutes + ' 分钟更新' : '';
}

function downloadCoverageBasisLabel(product) {
  const profile = downloadTimeProfile(product);
  if (profile.selection_basis === 'file_start') return '按文件起始时间检索';
  if (profile.coverage_basis === 'filename_period') return '按文件标注统计区间检索';
  if (profile.coverage_basis === 'file_coverage') return '按实际文件覆盖区间检索';
  return '';
}

function downloadTimeLabel(product) {
  const profile = downloadTimeProfile(product);
  if (profile.selection_basis === 'file_start') return '文件起始时间';
  const period = {daily:profile.subtype === 'daily_flood' ? '每日更新合成' : profile.semantic === 'composite' ? '日合成' : '日产品', monthly:'月产品', annual:'年产品', composite:profile.label || '多日合成'};
  if (period[profile.kind]) return period[profile.kind];
  if (profile.kind === 'scan') return profile.label || '扫描时次';
  if (profile.semantic === 'event') return '事件时间';
  if (profile.semantic === 'accumulation') return '累计时段';
  if (profile.semantic === 'reanalysis') return '有效时间';
  if (profile.subtype === 'hourly_flood') return '逐小时更新合成';
  if (profile.semantic === 'composite') return profile.window_minutes === 30 ? '半小时合成' : profile.window_minutes === 60 ? '小时合成' : '合成时段';
  if (profile.semantic === 'statistics') return '统计时段';
  if (profile.semantic === 'ancillary') return '资料时间';
  if (profile.semantic === 'scanning') return '扫描时间范围';
  if (profile.kind === 'orbit' || ['observation','sensor','derived','sounding'].includes(profile.semantic)) return '观测时间范围';
  return '时间范围';
}

function downloadRangeLabel(product) {
  const profile = downloadTimeProfile(product);
  if (profile.selection_basis === 'file_start') return '文件起始时间';
  if (profile.coverage_basis === 'file_coverage') return '文件覆盖时间';
  if (profile.semantic === 'event') return '事件时间';
  if (profile.semantic === 'accumulation') return '累计时间';
  if (profile.semantic === 'composite') return '合成时间';
  if (profile.semantic === 'reanalysis') return '有效时间';
  // Auxiliary item validity is not established for every collection.
  if (profile.semantic === 'ancillary') return '资料时间';
  if (profile.semantic === 'statistics') return '统计时间';
  if (profile.semantic === 'derived') return '产品时间';
  if (profile.semantic === 'scanning') return '扫描时间';
  if (profile.kind === 'scan') return '扫描时间';
  return profile.kind === 'orbit' || ['observation','sensor','sounding'].includes(profile.semantic) ? '观测时间' : '数据时间';
}

function downloadPeriodProduct(product) {
  return ['daily', 'composite', 'monthly', 'annual'].includes(downloadTimeProfile(product).kind);
}

function downloadNextDay(day) {
  const at = new Date(day + 'T00:00:00Z');
  if (!Number.isFinite(at.getTime())) return '';
  at.setUTCDate(at.getUTCDate() + 1);
  return at.toISOString().slice(0, 10);
}

function downloadSettings(product) {
  const saved = state.downloads.productOptions[product.product_key] || {};
  const exactCollection = !!saved.exactCollection || downloadCollectionIsExplicit(product);
  const profile = downloadTimeProfile(product), common = commonDownloadSettings();
  const adapt = (day, end) => {
    if (!day) return '';
    if (profile.kind === 'monthly') return day.slice(0, 7);
    if (profile.kind === 'annual') return day.slice(0, 4);
    if (['observation', 'orbit'].includes(profile.kind)) return (end ? downloadNextDay(day) : day) + 'T00:00';
    return day;
  };
  const exactScan = (value,end) => profile.kind === 'scan' && saved.customTime && /^\d{4}-\d{2}-\d{2}$/.test(value || '') ? (end ? downloadNextDay(value) : value) + 'T00:00' : value;
  return {start: saved.customTime ? exactScan(saved.start,false) : adapt(common.start, false),
    end: saved.customTime ? exactScan(saved.end,true) : adapt(common.end, true),
    mode: saved.mode || 'all', custom: saved.custom || '', band: saved.band || 0, customTime: !!saved.customTime,
    ...(product.source_id === 'earthcare' ? (() => {
      const maap = isEarthCAREMAAP(product) ? maapBaselineConfig(product, saved) : null;
      return {
        exactCollection,
        relatedCollections: !exactCollection && (!!product.shared_asset_family || (!!product.collection_family && !!saved.relatedCollections)),
        baselineMode: maap ? maap.mode : '',
        processingBaselines: maap ? maap.validBaselines : [],
        processingVersion: earthcareDistributor(product) === 'JAXA G-Portal' ? saved.processingVersion || '' : '',
      };
    })() : {})};
}

function downloadBandLabel(product, number) {
  if (!number) return '全部波段';
  const band = product.bands?.find(b => b.number === Number(number));
  return ['C' + String(number).padStart(2, '0'), band?.wavelength, band?.resolution].filter(Boolean).join(' · ');
}

function downloadAllTimesLabel(profile) {
  return profile.semantic === 'composite' ? '全部时次' : '全部扫描';
}

function downloadTimeModes(mode, product) {
  const profile = downloadTimeProfile(product), minutes = profile.selection_minutes || profile.cadence_minutes;
  const options = [['all', downloadAllTimesLabel(profile)]];
  if (minutes && 60 % minutes === 0) options.push(['hourly', '每小时整点'], ['synoptic', '00 / 06 / 12 / 18']);
  options.push(['custom', '指定时次']);
  return options
    .map(([value, label]) => '<option value="' + value + '"' + (value === mode ? ' selected' : '') + '>' + label + '</option>').join('');
}

function downloadTimePicker(product, settings, shared = false) {
  const profile = downloadTimeProfile(product), step = (profile.selection_minutes || profile.cadence_minutes || 1) * 60;
  const key = shared ? '' : product.product_key;
  const times = [...new Set(settings.custom.split(/[\s,，;；]+/).filter(Boolean))].sort();
  return '<div class="download-time-picker"' + (shared ? ' data-shared-times' : '') + '>' +
    '<div class="download-time-entry"><input type="time" step="' + step + '" data-download-slot aria-label="' + (shared ? '统一添加时次' : '添加时次') + '">' +
    '<button type="button" data-download-time-add="' + esc(key) + '"' + (shared ? ' data-shared-time' : '') + '>添加时次</button></div>' +
    (times.length ? '<div class="download-time-chips">' + times.map(time => '<button type="button" data-download-time-remove="' + esc(key) + '" data-time="' + esc(time) + '"' +
      (shared ? ' data-shared-time' : '') + ' aria-label="移除时次 ' + esc(time) + '">' + esc(time) + ' ×</button>').join('') + '</div>' : '') + '</div>';
}

function changeDownloadTimeSelection(key, value, remove = false, shared = false) {
  const products = shared ? selectedDownloadProducts() : selectedDownloadProducts().filter(product => product.product_key === key);
  if (!products.length || (shared && !sharedDownloadCapabilities(products).time) || products.some(product => downloadTimeProfile(product).kind !== 'scan')) return;
  try {
    const settings = downloadSettings(products[0]);
    const selected = new Set(settings.custom.split(/[\s,，;；]+/).filter(Boolean));
    if (remove) selected.delete(value);
    else {
      if (!value) throw new Error('请选择时刻');
      selected.add(value);
    }
    const custom = [...selected].sort().join(', ');
    if (custom) {
      const times = downloadTimes({mode: 'custom', custom});
      for (const product of products) validateDownloadScanTimes(downloadTimeProfile(product), times);
    }
    for (const product of products) state.downloads.productOptions[product.product_key] = {
      ...(state.downloads.productOptions[product.product_key] || {}), mode: 'custom', custom,
      granules: state.downloads.productOptions[product.product_key]?.granules ? {...state.downloads.productOptions[product.product_key].granules, selected:[]} : undefined,
    };
    $('#dl-submit-status').textContent = '';
    renderDownloadSelection();
  } catch (error) { $('#dl-submit-status').textContent = error.message; }
}

function downloadProductOptions(product) {
  const settings = downloadSettings(product), common = !settings.customTime;
  const profile = downloadTimeProfile(product), zone = downloadPeriodProduct(product) ? 'UTC' : downloadInputZone();
  const granuleCount = state.downloads.productOptions[product.product_key]?.granules?.selected?.length || 0;
  const disabled = common ? ' disabled' : '';
  const summary = [settings.start && settings.end ? downloadEntryPeriod({product, settings, zone}) : '待选日期',
    granuleCount ? granuleCount + ' 个实际可用场景' : profile.kind === 'scan' ? (settings.mode === 'custom' ? settings.custom || '指定时次' : ({all: downloadAllTimesLabel(profile), hourly: '每小时整点', synoptic: '00 / 06 / 12 / 18'})[settings.mode]) : '',
    product.bands?.length ? downloadBandLabel(product, settings.band) : '',
    settings.processingVersion ? '处理版本 ' + settings.processingVersion : '',
    settings.relatedCollections && !product.shared_asset_family ? '查询同产品各集合' : ''].filter(Boolean).join(' · ');
  const type = ['observation', 'orbit'].includes(profile.kind) || (profile.kind === 'scan' && settings.customTime) ? 'datetime-local' : profile.kind === 'monthly' ? 'month' : profile.kind === 'annual' ? 'number' : 'date';
  const coverage = profile.kind === 'composite';
  const rangeLabel = downloadRangeLabel(product);
  const startLabel = profile.selection_basis === 'file_start' ? '文件起始时间从' : coverage ? '覆盖开始日期' : profile.kind === 'monthly' ? '开始月份' : profile.kind === 'annual' ? '开始年份' : type === 'datetime-local' ? rangeLabel + '从' : '开始日期';
  const endLabel = profile.selection_basis === 'file_start' ? '文件起始时间至（不含）' : coverage ? '覆盖结束日期' : profile.kind === 'monthly' ? '结束月份' : profile.kind === 'annual' ? '结束年份' : type === 'datetime-local' ? rangeLabel + '至（不含）' : '结束日期（含当天）';
  const dateField = (field, label) => {
    if (profile.kind === 'monthly') {
      const prefix = field === 'start' ? '开始' : '结束';
      return '<label>' + prefix + '月份（UTC）<span class="download-period-fields">' +
        '<input type="number" min="1900" max="9998" step="1" aria-label="' + prefix + '年份" data-option-field="' + field + '-year" value="' + esc(settings[field].slice(0, 4)) + '"' + disabled + '>' +
        '<select aria-label="' + prefix + '月份" data-option-field="' + field + '-month"' + disabled + '>' +
        '<option value="">月份</option>' + Array.from({length:12},(_,i) => { const value=String(i+1).padStart(2,'0'); return '<option value="' + value + '"' + (settings[field].slice(5,7) === value ? ' selected' : '') + '>' + (i+1) + ' 月</option>'; }).join('') + '</select></span></label>';
    }
    return '<label>' + label + '（' + zone + '）<input type="' + type + '" data-option-field="' + field + '" value="' + esc(settings[field]) + '"' +
      (type === 'number' ? ' min="1900" max="9998" step="1"' : type === 'datetime-local' ? ' step="1"' : '') + disabled + '></label>';
  };
  return '<details class="download-product-options" data-download-options="' + esc(product.product_key) + '">' +
    '<summary><span class="download-options-heading">' + (product.bands?.length ? '时间与波段' : downloadProcessingVersions(product).length ? '时间与处理版本' : '时间设置') + '</span><span class="download-options-summary">' + esc(summary) + '</span>' +
    '<span class="download-options-toggle"><span class="download-options-expand">展开设置⌄</span><span class="download-options-collapse">收起设置⌃</span></span></summary><div class="download-option-fields">' +
    '<label class="download-option-inherit"><input type="checkbox" data-option-field="inherit"' + (common ? ' checked' : '') + '>使用统一日期</label>' +
    (!common ? dateField('start', startLabel) + dateField('end', endLabel) : '') +
    (profile.kind === 'scan' ? '<label>时次（' + zone + '）<select data-option-field="mode">' + downloadTimeModes(settings.mode, product) + '</select></label>' +
      (settings.mode === 'custom' ? '<div class="download-custom-times"><span>指定时次（' + zone + '）</span>' + downloadTimePicker(product, settings) + '</div>' : '') : '') +
    (isEarthCAREMAAP(product) && !maapFeedRevisions(product).length ? '<span>暂无可确认的官方可用基线，暂不能下单</span>' : '') +
    (downloadProcessingVersions(product).length ? '<label>处理版本<select data-option-field="processing-version">' +
      '<option value="">全部版本</option>' + downloadProcessingVersions(product).map(value =>
        '<option value="' + esc(value) + '"' + (state.downloads.productOptions[product.product_key]?.processingVersion === value ? ' selected' : '') +
        '>' + esc(value) + '</option>').join('') + '</select></label>' : '') +
    (product.collection_family && !product.shared_asset_family && !settings.exactCollection ? '<label class="download-option-inherit"><input type="checkbox" data-option-field="related-collections"' +
      (settings.relatedCollections ? ' checked' : '') + '>同时查找同产品的其他集合</label>' : '') +
    (product.available_granules ? downloadGranulePicker(product) : '') +
    (product.bands?.length ? '<label>波段<select data-option-field="band"><option value="0"' + (!settings.band ? ' selected' : '') + '>全部波段</option>' +
      product.bands.map(band => '<option value="' + band.number + '"' + (band.number === settings.band ? ' selected' : '') + '>' +
        esc(downloadBandLabel(product, band.number)) + '</option>').join('') + '</select></label>' : '') + '</div></details>';
}

const downloadGranuleRequests = new Map();
function downloadGranuleTime(value, zone = downloadInputZone()) {
  const at = new Date(Date.parse(value) + (zone === 'BJT' ? 8 * 3600000 : 0));
  const fraction = /\.(\d+)(?:Z|[+-]\d\d:\d\d)$/.exec(value)?.[1]?.replace(/0+$/, '') || '';
  return Number.isFinite(at.getTime()) ? at.toISOString().slice(0,19).replace('T', ' ') + (fraction ? '.' + fraction : '') + ' ' + zone : value;
}
function downloadGranulePicker(product) {
  const saved = state.downloads.productOptions[product.product_key] || {}, picker = saved.granules || {};
  const selected = new Set((picker.selected || []).map(item => item.id));
  const items = picker.items || [], counts = new Map(), positions = new Map();
  for (const item of items) counts.set(item.start, (counts.get(item.start) || 0) + 1);
  return '<fieldset class="download-granules"><legend>实际可用场景</legend><div class="download-granule-tools">' +
    '<label>查询日期（UTC）<input type="date" data-granule-date aria-label="场景日期 UTC" value="' + esc(picker.date || commonDownloadSettings().start || '') + '"></label>' +
    (product.available_granules_window === '10m' ? '<label>时段（UTC）<input type="time" step="600" data-granule-time aria-label="查询时段 UTC" value="' + esc(picker.time || '') + '"></label>' : '') +
    '<button type="button" data-granule-load="' + esc(product.product_key) + '">查询</button>' +
    (picker.loading ? '<button type="button" data-granule-cancel="' + esc(product.product_key) + '">取消查询</button>' : '') +
    '<button type="button" data-granule-clear="' + esc(product.product_key) + '">清除选择</button></div>' +
    '<div role="status">' + esc(picker.status || (selected.size ? '已选 ' + selected.size + ' 个场景' : '未选择场景')) +
    (items.some(item => /^M[346]$/.test(item.scan_mode || '')) ? ' · ' + esc([...new Set(items.map(item => item.scan_mode).filter(mode => /^M[346]$/.test(mode || '')))].sort().join(' / ') + '（实际文件扫描模式）') : '') + '</div>' +
    '<div class="download-granule-list">' + items.map((item, i) => {
      const full = downloadGranuleTime(item.start), label = full.startsWith(picker.date + ' ') ? full.slice(11) : full;
      const position = (positions.get(item.start) || 0) + 1; positions.set(item.start, position);
      return '<label><input type="checkbox" data-granule-index="' + i + '"' + (selected.has(item.id) ? ' checked' : '') + '><span>' + esc(label) + (counts.get(item.start) > 1 ? ' · ' + position : '') +
        (/^M[346]$/.test(item.scan_mode || '') ? ' · ' + esc(item.scan_mode) : '') + '</span></label>';
    }).join('') + '</div></fieldset>';
}
async function loadDownloadGranules(key, date, time = '') {
  const product = state.downloads.catalog.find(p => p.product_key === key);
  if (!product?.available_granules) return;
  if (!date) { $('#dl-submit-status').textContent = '请选择查询日期（UTC）'; return; }
  if (product.available_granules_window === '10m' && (!/^(?:[01]\d|2[0-3]):[0-5]\d$/.test(time) || Number(time.slice(3)) % 10 !== 0)) { $('#dl-submit-status').textContent = '请选择十分钟对齐的查询时段（UTC）'; return; }
  downloadGranuleRequests.get(key)?.abort();
  const controller = new AbortController(); downloadGranuleRequests.set(key, controller);
  const saved = state.downloads.productOptions[key] || {};
  saved.granules = {...saved.granules, date, time, items: [], loading:true, status: '正在查询'};
  state.downloads.productOptions[key] = saved; renderDownloadSelection();
  try {
    const query = {product:key, date}; if (product.available_granules_window === '10m') query.time = time;
    const response = await fetch('/api/v1/downloads/available-times?' + new URLSearchParams(query), {signal:controller.signal});
    if (!response.ok) throw new Error(response.status === 429 ? '查询繁忙，请稍后重试' : '查询失败，请重试');
    const data = await response.json();
    if (downloadGranuleRequests.get(key) !== controller || !state.downloads.selectedProducts.has(key)) return;
    const current = state.downloads.productOptions[key];
    current.granules = {...current.granules, loading:false, items:data.granules, status:data.granules.length ? '选择场景' : '该时段无可用场景'};
  } catch (error) {
    if (error.name === 'AbortError' || downloadGranuleRequests.get(key) !== controller) return;
    const current = state.downloads.productOptions[key];
    if (!current) return;
    current.granules = {...current.granules, loading:false, items:[], status:(error.message || '查询失败，请重试') + ((current.granules.selected || []).length ? '，已选场景来自先前查询' : '')};
  }
  renderDownloadSelection();
}

function changeDownloadProductOption(key, field, value, checked) {
  const product = state.downloads.catalog.find(product => product.product_key === key);
  if (!product || !state.downloads.selectedProducts.has(key)) return;
  const {start, end, mode, custom, band, customTime} = downloadSettings(product);
  const current = {start, end, mode, custom, band, customTime};
  let settings = {...(state.downloads.productOptions[key] || {})};
  if (field === 'inherit') {
    settings = {...settings, ...current, customTime: !checked};
    if (isEarthCAREMAAP(product)) { delete settings.baselinePreview; delete settings.baselinePreviewState; delete settings.baselineGapConfirm; discardMAAPPreview(key); }
  } else if (field === 'band') {
    const number = Number(value);
    if (number && !product.bands?.some(band => band.number === number)) return;
    settings.band = number;
  } else if (/^(start|end)-(year|month)$/.test(field)) {
    const [part, unit] = field.split('-');
    const values = [current[part]?.slice(0,4) || '', current[part]?.slice(5,7) || ''];
    values[unit === 'year' ? 0 : 1] = value;
    settings = {...settings, ...current, customTime: true, [part]: values.join('-')};
    if (isEarthCAREMAAP(product)) { delete settings.baselinePreview; delete settings.baselinePreviewState; delete settings.baselineGapConfirm; discardMAAPPreview(key); }
  } else if (['start', 'end'].includes(field)) {
    settings = {...settings, ...current, customTime: true, [field]: value};
    if (isEarthCAREMAAP(product)) { delete settings.baselinePreview; delete settings.baselinePreviewState; delete settings.baselineGapConfirm; discardMAAPPreview(key); }
  } else if (field === 'processing-baseline' && product.source_id === 'earthcare') {
    const code = String(value || '').trim().toUpperCase();
    if (code && !maapFeedRevisions(product).some(r => r.code === code)) return;
    setMAAPProductBaseline(key, code ? {mode: 'uniform', baselines: [code]} : {mode: 'latest', baselines: []});
    return;
  } else if (field === 'processing-version' && product.source_id === 'earthcare') {
    if (value && !downloadProcessingVersions(product).includes(value)) return;
    settings.processingVersion = value || undefined;
  } else if (field === 'related-collections' && product.collection_family) {
    settings.relatedCollections = checked;
    if (isEarthCAREMAAP(product)) {
      delete settings.baselinePreview;
      delete settings.baselinePreviewState;
      delete settings.baselineGapConfirm;
      discardMAAPPreview(key);
    }
  }
  else if (['mode', 'custom'].includes(field)) {
    settings = {...settings, ...current, [field]: value};
    if (settings.granules) settings.granules = {...settings.granules, selected:[]};
  }
  state.downloads.productOptions[key] = settings;
  renderDownloadSelection();
}

function updateDownloadSelection(products, selected) {
  const keys = new Set(state.downloads.selectedProducts);
  const updated = new Map();
  const baseline = selectedDownloadBaseline();
  const processingVersion = selectedDownloadVersion();
  for (const product of products) {
    const key = product.product_key;
    if (!selected) {
      keys.delete(key);
      continue;
    }
    const exactCollection = downloadCollectionIsExplicit(product);
    if (exactCollection || (baseline && product.shared_asset_family)) {
      const alias = product.shared_asset_family && state.downloads.catalog.find(other =>
        other.product_key !== key && other.shared_asset_family === product.shared_asset_family && keys.has(other.product_key));
      if (alias) {
        discardMAAPPreview(alias.product_key);
        keys.delete(alias.product_key);
      }
      const aliasSaved = alias ? {...state.downloads.productOptions[alias.product_key]} : {};
      delete aliasSaved.baselinePreview;
      delete aliasSaved.baselinePreviewState;
      delete aliasSaved.baselineGapConfirm;
      updated.set(key, {...aliasSaved, ...state.downloads.productOptions[key],
        ...(exactCollection ? {exactCollection: true} : {})});
    }
    if (processingVersion && downloadProcessingVersions(product).includes(processingVersion)) {
      updated.set(key, {...state.downloads.productOptions[key], ...updated.get(key), processingVersion});
    }
    keys.add(key);
  }
  if (keys.size > 32) {
    $('#dl-submit-status').textContent = '每个任务最多选择 32 个产品';
  } else {
    state.downloads.selectedProducts = keys;
    for (const [key, options] of updated) state.downloads.productOptions[key] = options;
    for (const key of Object.keys(state.downloads.productOptions)) if (!keys.has(key)) { downloadGranuleRequests.get(key)?.abort(); downloadGranuleRequests.delete(key); discardMAAPPreview(key); delete state.downloads.productOptions[key]; }
    $('#dl-submit-status').textContent = '';
  }
  renderDownloadSelection();
}

function selectDownloadProduct(key, selected) {
  const product = state.downloads.catalog.find(product => product.product_key === key);
  if (product) updateDownloadSelection([product], selected);
}

function selectDownloadResults(selected) {
  const filtered = filteredDownloadProducts();
  const choices = downloadResultChoices(downloadProductGroups(filtered));
  updateDownloadSelection(selected ? choices : [...filtered, ...choices], selected);
}

async function readDownloadPageJSON(url, field) {
  const read = async () => {
    const payload = await json(url);
    if (!Array.isArray(payload?.[field])) throw new TypeError('响应不完整');
    return payload;
  };
  try {
    return await read();
  } catch (error) {
    if (error.name !== 'TypeError') throw error;
    await new Promise(resolve => setTimeout(resolve, 250));
    return read();
  }
}

async function loadDownloadCatalog() {
  syncDownloadTimezones();
  const ticket = ++state.downloads.loading;
  state.downloads.catalogLoading = true;
  $('#dl-submit-status').textContent = '';
  refreshDownloadFilters();
  try {
    const allowed = new Set(state.sources.filter(source => source.capabilities?.includes('download')).map(source => source.id));
    let started = false;
    await streamNDJSON('/api/v1/downloads/catalog?stream=1', chunk => {
      if (ticket !== state.downloads.loading) return;
      if (!started) {
        state.downloads.catalog = [];
        started = true;
      }
      const next = chunk.filter(product => !onDemandSource(product.source_id) && (!allowed.size || allowed.has(product.source_id)))
        .map(normalizeCatalogProduct);
      if (next.length) {
        state.downloads.catalog.push(...next);
        refreshDownloadFilters();
      }
    });
    if (ticket !== state.downloads.loading) return;
    if (!started) state.downloads.catalog = [];
    state.downloads.catalogReady = true;
    if (state.downloads.catalog.some(p => downloadProcessingBaselines(p).length)) {
      const current = maapFeed;
      json('/api/v1/downloads/maap-baselines').then(feed => {
        if (ticket !== state.downloads.loading || current !== maapFeed || !feed?.products) return;
        applyMAAPFeed(feed);
        renderDownloadSelection();
      }).catch(() => {}); // Catalogue codes remain usable without the timeline.
    }
  } catch (error) {
    if (ticket === state.downloads.loading) $('#dl-submit-status').textContent = '产品目录读取失败：' + error.message;
  } finally {
    if (ticket === state.downloads.loading) {
      state.downloads.catalogLoading = false;
      refreshDownloadFilters();
    }
  }
}

function initializeDownloadSubmit() {
  syncDownloadTimezones();
  if (!state.downloads.catalogReady && !state.downloads.catalogLoading) loadDownloadCatalog();
}

function downloadInputZone() {
  // CDS orders require whole UTC dates, regardless of the list display zone.
  return selectedDownloadProducts().some(product => onDemandSource(product.source_id)) ? 'UTC' : state.downloads.displayZone;
}

function downloadTimes(settings = {mode: 'all'}, zone = downloadInputZone()) {
  const mode = settings.mode;
  if (mode === 'all') return [];
  const times = mode === 'hourly' ? Array.from({length: 24}, (_, hour) => `${String(hour).padStart(2, '0')}:00`)
    : mode === 'synoptic' ? ['00:00', '06:00', '12:00', '18:00']
    : settings.custom.split(/[\s,，;；]+/).filter(Boolean);
  if (!times.length || times.some(value => !/^(?:[01]\d|2[0-3]):[0-5]\d$/.test(value))) throw new Error('自定义时次须为 HH:MM，至少填一个');
  return [...new Set(times.map(value => {
    if (zone !== 'BJT') return value;
    const hour = (Number(value.slice(0, 2)) + 16) % 24;
    return String(hour).padStart(2, '0') + value.slice(2);
  }))].sort();
}

function downloadProductInterval(product, settings, zone = downloadInputZone()) {
  const profile = downloadTimeProfile(product), kind = profile.kind;
  let start = settings.start, end = settings.end;
  if (kind === 'monthly') {
    if (!/^\d{4}-(0[1-9]|1[0-2])$/.test(start) || !/^\d{4}-(0[1-9]|1[0-2])$/.test(end)) throw new Error('请选择开始和结束月份');
    const until = new Date(end + '-01T00:00:00Z'); until.setUTCMonth(until.getUTCMonth() + 1);
    start += '-01'; end = until.toISOString().slice(0, 10);
  } else if (kind === 'annual') {
    if (![start, end].every(value => /^\d{4}$/.test(value) && Number(value) >= 1900 && Number(value) <= 9998)) throw new Error('请选择有效年份');
    start += '-01-01'; end = String(Number(end) + 1) + '-01-01';
  } else if (['observation', 'orbit'].includes(kind) || (kind === 'scan' && start.includes('T'))) {
    const parse = value => {
      if (!/^\d{4}-\d{2}-\d{2}T(?:[01]\d|2[0-3]):[0-5]\d(?::[0-5]\d)?$/.test(value)) throw new Error('请选择完整的数据起止时间');
      downloadRange(value.slice(0, 10), value.slice(0, 10), 'UTC');
      return new Date(value + (value.length === 16 ? ':00' : '') + (zone === 'BJT' ? '+08:00' : 'Z')).toISOString();
    };
    const range = {start: parse(start), end: parse(end)};
    if (range.end <= range.start) throw new Error('数据结束时间必须晚于开始时间');
    const times = kind === 'scan' ? downloadTimes(settings,zone) : [];
    validateDownloadScanTimes(profile,times);
    return {...range, zone, times};
  } else {
    const range = downloadRange(start, end, downloadPeriodProduct(product) ? 'UTC' : zone);
    const times = kind === 'scan' ? downloadTimes(settings, zone) : [];
    validateDownloadScanTimes(profile,times);
    return {...range, zone: downloadPeriodProduct(product) ? 'UTC' : zone, times};
  }
  if (end <= start) throw new Error('结束周期不能早于开始周期');
  return {start: start + 'T00:00:00.000Z', end: end + 'T00:00:00.000Z', zone: 'UTC', times: []};
}

function validateDownloadScanTimes(profile,times) {
  const step = profile.selection_minutes || profile.cadence_minutes;
  if (step && times.some(value => (Number(value.slice(0,2))*60 + Number(value.slice(3))) % step !== 0)) {
    throw new Error('时次需按 ' + step + ' 分钟间隔选择');
  }
}

function downloadEntryPeriod(entry) {
  const {settings, zone} = entry;
  const format = value => value.replace('T', ' ');
  const exclusive = settings.end.includes('T') ? '（不含）' : '';
  return format(settings.start) + ' 至 ' + format(settings.end) + exclusive + ' · ' + zone;
}

function downloadRange(start, end, zone = downloadInputZone()) {
  const validDay = day => /^\d{4}-\d{2}-\d{2}$/.test(day) &&
    Number.isFinite(Date.parse(day + 'T00:00:00Z')) && new Date(day + 'T00:00:00Z').toISOString().slice(0, 10) === day;
  if (!validDay(start) || !validDay(end)) throw new Error('请选择有效的开始和结束日期');
  if (end < start) throw new Error('结束日期不能早于开始日期');
  const offset = zone === 'BJT' ? '+08:00' : 'Z';
  const nextDay = new Date(end + 'T00:00:00' + offset);
  nextDay.setUTCDate(nextDay.getUTCDate() + 1);
  return {start: new Date(start + 'T00:00:00' + offset).toISOString(), end: nextDay.toISOString()};
}

function syncDownloadTimezones() {
  const zone = downloadInputZone();
  $('#download-timezone').value = state.downloads.displayZone;
  $('#dl-timezone').value = state.downloads.displayZone;
  $('#download-monitor-timezone').value = state.downloads.history.displayZone;
  $('#dl-start-label').textContent = `统一开始日期（${zone}）`;
  $('#dl-end-label').textContent = `统一结束日期（${zone}，含当天）`;
}

function setDownloadTimezone(zone) {
  if (zone !== 'UTC' && zone !== 'BJT') return;
  const previous = downloadInputZone();
  if (zone !== previous) {
    const asWall = (instant, precision) => new Date(Date.parse(instant)+(zone === 'BJT' ? 8*3600000 : 0)).toISOString().slice(0,precision);
    const convertBound = value => {
      if (!/^\d{4}-\d{2}-\d{2}T(?:[01]\d|2[0-3]):[0-5]\d(?::[0-5]\d)?$/.test(value || '')) return value;
      try {
        downloadRange(value.slice(0,10),value.slice(0,10),'UTC');
        return asWall(new Date(value + (value.length === 16 ? ':00' : '') + (previous === 'BJT' ? '+08:00' : 'Z')).toISOString(), value.length);
      } catch { return value; }
    };
    for (const product of selectedDownloadProducts()) {
      if (downloadPeriodProduct(product)) continue;
      const key = product.product_key, saved = state.downloads.productOptions[key];
      if (!saved) continue;
      const settings = downloadSettings(product);
      const next = {...saved};
      // Each valid field keeps its instant even while another field is incomplete.
      if (saved.customTime) { next.start=convertBound(settings.start); next.end=convertBound(settings.end); }
      if (downloadTimeProfile(product).kind === 'scan' && settings.mode !== 'all') {
        const times = settings.mode === 'custom' ? settings.custom.split(/[\s,，;；]+/).filter(Boolean) :
          settings.mode === 'hourly' ? Array.from({length:24},(_,hour)=>String(hour).padStart(2,'0')+':00') : ['00:00','06:00','12:00','18:00'];
        next.mode=settings.mode === 'hourly' ? 'hourly' : 'custom';
        next.custom=[...new Set(times.map(value => /^(?:[01]\d|2[0-3]):[0-5]\d$/.test(value) ?
          String((Number(value.slice(0,2))+(zone === 'BJT' ? 8 : 16))%24).padStart(2,'0')+value.slice(2) : value))].sort().join(', ');
      }
      state.downloads.productOptions[key]=next;
    }
  }
  state.downloads.displayZone = zone;
  localStorage.setItem('satellite-data-download-zone', zone);
  syncDownloadTimezones();
  discardAllStaleMAAPPreviews();
  renderDownloadSelection();
  renderDownloadTasks(state.downloads.tasks);
}

function setDownloadMonitorTimezone(zone) {
  if (zone !== 'UTC' && zone !== 'BJT') return;
  state.downloads.history.displayZone = zone;
  localStorage.setItem('satellite-data-download-monitor-zone', zone);
  state.downloads.history.chartKey = '';
  syncDownloadTimezones();
  renderDownloadMonitor(state.downloads.providers, state.downloads.providers.length > 0 && !state.downloads.providerError);
}

async function submitDownload(event) {
  event.preventDefault();
  const dialog = $('#download-confirm');
  if (state.downloads.submitting || dialog.open) return;
  const status = $('#dl-submit-status');
  try {
    if ([...document.querySelectorAll('[data-download-slot]')].some(input => input.value && !state.downloads.productOptions[input.closest?.('[data-download-options]')?.dataset.downloadOptions]?.granules?.selected?.length)) throw new Error('请先添加已输入的时次，或清空时刻');
    const products = selectedDownloadProducts();
    if (!products.length) throw new Error('请选择至少一个产品');
    if (products.length > 32) throw new Error('每个任务最多选择 32 个产品');
    const zone = downloadInputZone();
    const entries = products.map(product => {
      const settings = downloadSettings(product);
      try {
        if (settings.band && !product.bands?.some(band => band.number === settings.band)) throw new Error('波段不可用');
        const maapConfig = isEarthCAREMAAP(product) ? maapBaselineConfig(product) : null;
        if (maapConfig) {
          const maapErr = maapConfigValidationError(maapConfig);
          if (maapErr) throw new Error(maapErr);
        }
        if (settings.processingVersion && !/^v[A-Z][a-z]$/.test(settings.processingVersion)) throw new Error('处理版本须为 vAb 格式，例如 vCb');
        const granules = [...(state.downloads.productOptions[product.product_key]?.granules?.selected || [])];
        const interval = downloadProductInterval(product, granules.length ? {...settings, mode:'all'} : settings, zone);
        if (granules.some(item => Date.parse(item.start) >= Date.parse(interval.end) || (item.end ? Date.parse(item.end) <= Date.parse(interval.start) : Date.parse(item.start) < Date.parse(interval.start)))) throw new Error('所选场景不在时间范围内');
        const maapPreview = maapConfig ? getMatchingMAAPPreview(product, interval, maapConfig, Boolean(settings.relatedCollections)) : null;
        if (maapConfig?.mode === 'stable' && maapPreview) {
          if (maapPreview.blocked) throw new Error('稳定业务当前不可下单（' + (maapPreview.reason || '无可用推荐基线') + '），请改选统一基线或最新基线。');
          if (maapPreview.requires_choice && maapIndexing(maapPreview)) throw new Error('正在向官方目录补查日期，完成后请核对缺失时段再提交。');
          if (maapPreview.requires_choice && !hasConfirmedMAAPGapSkip(product.product_key, maapPreview)) {
            throw new Error('稳定业务存在缺失或未收录时段，请勾选“仅下载推荐基线，缺失跳过”，或改选统一基线/最新基线。');
          }
        }
        const gapSkip = Boolean(maapConfig?.mode === 'stable' && maapPreview?.requires_choice && hasConfirmedMAAPGapSkip(product.product_key, maapPreview));
        return {product, settings, ...interval, band: settings.band, granules, maapConfig, maapPreview, gapSkip};
      } catch (error) { throw new Error([product.satellite, product.data_type].filter(Boolean).join(' · ') + '：' + error.message); }
    });
    const payload = {products: entries.map(entry => entry.product.product_key),
      start: entries.map(entry => entry.start).sort()[0], end: entries.map(entry => entry.end).sort().at(-1),
      options: Object.fromEntries(entries.map(({product, settings, start, end, band, times, granules, maapConfig, maapPreview, gapSkip}) => [product.product_key, {
        start, end, band, times: granules.length ? [] : times,
        ...(granules.length ? {granule_ids: granules.map(item => item.id)} : {}),
        ...(maapConfig ? {
          baseline_mode: maapConfig.mode,
          ...(maapConfig.mode === 'uniform' ? {processing_baselines: [...maapConfig.validBaselines]} : {}),
          ...(maapOrderRevision(maapPreview) ? {baseline_revision: maapOrderRevision(maapPreview)} : {}),
          ...(gapSkip ? {baseline_gap_action: 'skip'} : {}),
        } : {}),
        ...(settings.processingVersion ? {processing_version: settings.processingVersion} : {}),
        ...(settings.relatedCollections ? {related_collections: true} : {}),
      }]))};
    const snapshot = JSON.parse(JSON.stringify({payload, products, entries, zone}));
    state.downloads.confirmation = snapshot;
    $('#dl-confirm-summary').innerHTML = downloadSubmissionSummary(snapshot);
    $('#dl-confirm-error').textContent = '';
    $('#dl-confirm-estimate').textContent = '正在估算容量…';
    $('#dl-confirm-submit').disabled = true;
    $('#dl-confirm-submit').textContent = '确认提交';
    status.textContent = '';
    dialog.showModal();
    await loadDownloadEstimate(snapshot);
  } catch (error) { status.textContent = error.message; return; }
}

function formatCapacity(bytes) {
  const units = ['B', 'kB', 'MB', 'GB', 'TB', 'PB', 'EB'];
  let i = 0;
  while (bytes >= 1000 && i < units.length - 1) {
    bytes /= 1000;
    i++;
  }
  return (i ? Number(bytes.toFixed(bytes >= 10 ? 1 : 2)) : Math.round(bytes)) + ' ' + units[i];
}

function confirmationBlockingIssue(snapshot) {
  if (snapshot?.baselineStale) return '基线或覆盖范围已更新，请返回重新预览后再提交。';
  for (const entry of snapshot?.entries || []) {
    if (entry.maapConfig?.mode !== 'stable') continue;
    const opt = snapshot.payload.options[entry.product.product_key] || {};
    const name = maapProductType(entry.product);
    if (!entry.maapPreview?.revision) return name + '：稳定业务预览未完成，请返回重新预览后再提交。';
    if (entry.maapPreview.blocked) return name + '：稳定业务当前不可下单，请返回改选统一基线或最新基线。';
    if (entry.maapPreview.requires_choice && maapIndexing(entry.maapPreview)) return name + '：正在向官方目录补查日期，请返回等待完成后再提交。';
    if (entry.maapPreview.requires_choice && opt.baseline_gap_action !== 'skip') {
      return name + '：存在缺失或未收录日期，请勾选“仅下载推荐基线，缺失跳过”，或返回改选统一基线/最新基线。';
    }
  }
  return '';
}

function updateConfirmSubmitState(snapshot) {
  const button = $('#dl-confirm-submit');
  const errorEl = $('#dl-confirm-error');
  const issue = confirmationBlockingIssue(snapshot);
  if (issue) {
    errorEl.textContent = issue;
    button.disabled = true;
    return false;
  }
  if (errorEl.textContent && !errorEl.textContent.startsWith('提交失败：') && !errorEl.textContent.startsWith('请返回修改：')) {
    errorEl.textContent = '';
  }
  if (snapshot.estimateReady) button.disabled = false;
  return true;
}

async function loadDownloadEstimate(snapshot) {
  const controller = new AbortController();
  state.downloads.estimateRequest = controller;
  const timer = setTimeout(() => controller.abort(), 2800);
  const current = () => state.downloads.confirmation === snapshot && $('#download-confirm').open;
  const total = $('#dl-confirm-estimate');
  const button = $('#dl-confirm-submit');
  const basisLabels = {official_samples: '官方样本', archive_samples: '归档样本', related_samples: '同类产品粗估', catalog_samples: '目录样本粗估'};
  try {
    const missingPreviews = snapshot.entries.filter(entry => entry.maapConfig && !entry.maapPreview);
    if (missingPreviews.length) {
      let summaryChanged = false;
      const previewResults = await Promise.all(missingPreviews.map(async entry => {
        const preview = await requestMAAPPreview(entry.product, {start: entry.start, end: entry.end}, entry.maapConfig, {signal: controller.signal, relatedCollections: Boolean(entry.settings?.relatedCollections)});
        return {entry, preview};
      }));
      if (!current()) return;
      for (const {entry, preview} of previewResults) {
        entry.maapPreview = preview;
        const opt = snapshot.payload.options[entry.product.product_key];
        if (opt && maapOrderRevision(preview)) opt.baseline_revision = maapOrderRevision(preview);
        if (opt && (preview.baseline_mode !== 'stable' || !preview.requires_choice || preview.blocked)) {
          delete opt.baseline_gap_action;
        }
        const savedProduct = state.downloads.catalog.find(p => p.product_key === entry.product.product_key);
        const liveSettings = savedProduct && downloadSettings(savedProduct);
        const liveInterval = savedProduct && safeMAAPInterval(savedProduct, liveSettings);
        const liveConfig = savedProduct && maapBaselineConfig(savedProduct);
        if (liveInterval && liveConfig && !maapConfigValidationError(liveConfig) &&
            maapPreviewSignature(entry.product.product_key, liveInterval.start, liveInterval.end, liveConfig.mode, liveConfig.validBaselines, Boolean(liveSettings.relatedCollections)) === preview.signature) {
          const nextSaved = {
            ...(state.downloads.productOptions[entry.product.product_key] || {}),
            baselinePreview: preview,
            baselinePreviewState: {signature: preview.signature, status: 'ready'},
          };
          const prevConfirm = nextSaved.baselineGapConfirm;
          if (!prevConfirm || prevConfirm.signature !== preview.signature || prevConfirm.revision !== preview.revision ||
              preview.baseline_mode !== 'stable' || !preview.requires_choice || preview.blocked) {
            delete nextSaved.baselineGapConfirm;
          }
          state.downloads.productOptions[entry.product.product_key] = nextSaved;
          updateMAAPCardInPlace(entry.product.product_key);
        }
        summaryChanged = true;
      }
      if (summaryChanged) $('#dl-confirm-summary').innerHTML = downloadSubmissionSummary(snapshot);
    }
    const data = await json('/api/v1/download-tasks/estimate', {
      method: 'POST', headers: {'Content-Type': 'application/json'},
      body: JSON.stringify(snapshot.payload), signal: controller.signal,
    });
    if (!current()) return;
    if (!Array.isArray(data.products) || !Number.isFinite(data.estimated_bytes)) throw new Error('容量响应不完整');
    const byProduct = new Map(data.products.map(item => [item.product, item]));
    let summaryChanged = false;
    for (const entry of snapshot.entries) {
      if (!entry.maapConfig) continue;
      const item = byProduct.get(entry.product.product_key);
      const rawPreview = item?.baseline_preview || (Array.isArray(item?.segments) ? item : null);
      if (rawPreview) {
        const sig = maapPreviewSignature(entry.product.product_key, entry.start, entry.end, entry.maapConfig.mode, entry.maapConfig.validBaselines, Boolean(entry.settings?.relatedCollections));
        const normalized = normalizeMAAPPreview(rawPreview, entry.maapConfig.mode, entry.maapConfig.validBaselines, sig);
        if (normalized) {
          const prevRev = entry.maapPreview?.revision || '';
          entry.maapPreview = normalized;
          if (normalized.revision) snapshot.payload.options[entry.product.product_key].baseline_revision = normalized.revision;
          if (prevRev && prevRev !== normalized.revision) {
            delete snapshot.payload.options[entry.product.product_key].baseline_gap_action;
            clearMAAPGapConfirm(entry.product.product_key);
          }
          summaryChanged = true;
        }
      }
    }
    if (summaryChanged) $('#dl-confirm-summary').innerHTML = downloadSubmissionSummary(snapshot);
    let known = 0;
    const rows = snapshot.entries.map(({product}) => {
      const estimate = byProduct.get(product.product_key);
      if (!Number.isFinite(estimate?.bytes) || estimate.bytes < 0) return '容量暂不可估算';
      known++;
      return '约 ' + formatCapacity(estimate.bytes) + ' · ' + (basisLabels[estimate.basis] || '样本估算');
    });
    for (const [index, row] of [...document.querySelectorAll('#dl-confirm-summary .download-confirm-product-capacity')].entries()) {
      row.textContent = rows[index];
    }
    const missing = rows.length - known;
    total.textContent = known === 0 ? '容量暂不可估算' : missing ?
      '已估算部分约 ' + formatCapacity(data.estimated_bytes) + ' · ' + missing + ' 个产品待估' :
      '所选数据约 ' + formatCapacity(data.estimated_bytes);
    total.title = '按所选数据估算，实际新增下载量会随归档复用而减少。';
    button.textContent = missing ? '仍然提交' : '确认提交';
    snapshot.estimateReady = true;
    updateConfirmSubmitState(snapshot);
  } catch (error) {
    if (!current()) return;
    total.textContent = controller.signal.aborted ? '容量估算超时' : '容量估算暂不可用';
    for (const row of document.querySelectorAll('#dl-confirm-summary .download-confirm-product-capacity')) row.textContent = '容量暂不可估算';
    if ([400, 404, 422].includes(error.status)) {
      $('#dl-confirm-error').textContent = '请返回修改：' + error.message;
    } else {
      button.textContent = '仍然提交';
      snapshot.estimateReady = true;
      updateConfirmSubmitState(snapshot);
    }
  } finally {
    clearTimeout(timer);
    if (state.downloads.estimateRequest === controller) state.downloads.estimateRequest = null;
  }
}

function downloadSubmissionSummary(snapshot) {
  const {products, entries} = snapshot;
  const satellites = [...new Set(products.map(product => product.satellite || product.source_id))].join('、');
  return '<dl class="download-task-summary"><div><dt>卫星</dt><dd>' + esc(satellites) + '</dd></div>' +
    '<div><dt>时间基准</dt><dd>' + esc([...new Set(entries.map(entry => entry.zone))].join(' / ')) + '</dd></div></dl>' +
    '<h3>产品清单 · ' + products.length + ' 个</h3><ul class="download-confirm-products">' +
    entries.map(entry => { const {product, band, times, settings, maapConfig, maapPreview} = entry; const version=productVersion(product);
      const shared = product.shared_asset_family && !settings?.exactCollection;
      const channel = earthcareDistributor(product);
      const opt = snapshot.payload.options[product.product_key] || {};
      const maapWarnings = maapConfig ? maapEffectiveWarnings(maapPreview, maapConfig) : [];
      const maapHasGap = Boolean(maapPreview?.segments?.some(seg => maapSegmentKind(seg) !== 'covered'));
      const stableBlocked = Boolean(maapConfig?.mode === 'stable' && maapPreview?.blocked);
      const stableNeedsChoice = Boolean(maapConfig?.mode === 'stable' && maapPreview?.requires_choice && !maapPreview?.blocked && !maapIndexing(maapPreview));
      const confirmedSkip = opt.baseline_gap_action === 'skip';
      const maapPlan = maapConfig ? '<div class="maap-confirm-plan' + (maapWarnings.length || maapHasGap || stableBlocked || stableNeedsChoice ? ' has-warning' : '') + '">' +
        '<div class="maap-confirm-plan-head"><span class="maap-mode-pill ' + (stableBlocked ? 'mode-error' : 'mode-' + esc(maapConfig.mode)) + '">' + esc(MAAP_BASELINE_MODES[maapConfig.mode].label) + (maapConfig.mode === 'stable' ? ' · 人工审核推荐' : '') + '</span>' +
        '<b>' + esc(maapBaselineSummaryText(maapConfig, maapPreview)) + '</b></div>' +
        (maapPreview ? renderMAAPSegmentedTimeline(maapPreview, maapConfig, {compact: true}) : '<div class="maap-card-meta">正在核对基线分段预览…</div>') +
        (maapConfig.mode === 'stable' ? '<div class="maap-card-meta">科学质量优先 · 推荐表人工审核 · 绝不自动换版' + (maapPreview?.reviewed_on ? ' · 审核日期 ' + esc(maapPreview.reviewed_on) : '') + '</div>' : '') +
        (maapPreview?.reason ? '<div class="maap-preview-reason">' + esc(maapPreview.reason) + '</div>' : '') +
        (stableBlocked ? '<div class="maap-alert danger" role="alert"><span class="maap-alert-text">当前时段稳定业务禁止下单，请返回改选统一基线或最新基线。</span></div>' : '') +
        (stableNeedsChoice ? '<div class="maap-choice-panel"><span>缺失或未收录日期不会自动换版。' + (confirmedSkip ? '已确认仅下载推荐基线，缺失跳过：' : '请确认跳过缺失，或返回改选模式：') + '</span>' +
          '<label class="maap-gap-confirm"><input type="checkbox" data-maap-confirm-gap-skip="' + esc(product.product_key) + '"' + (confirmedSkip ? ' checked' : '') + '><span>仅下载推荐基线，缺失跳过</span></label></div>' : '') +
        (maapWarnings.length ? '<ul class="maap-warning-list">' + maapWarnings.map(w => '<li>' + esc(w) + '</li>').join('') + '</ul>' : '') +
        '</div>' : '';
      return '<li><strong>' + esc([product.satellite, product.data_type, version && !shared ? (product.source_id === 'earthcare' ? '目录版本 ' : '版本 ') + version : ''].filter(Boolean).join(' · ')) +
      '</strong><span>' + esc(shared ? downloadCommonProductName(product) : downloadProductName(product)) + '</span><span>' + esc(downloadEntryPeriod(entry)) + '</span>' +
      (channel ? '<span>' + esc([channel, settings?.relatedCollections ? '同产品各集合' : earthcareCollectionOption(product)].filter(Boolean).join(' · ')) + '</span>' : '') +
      '<span>' + esc(entry.granules?.length ? entry.granules.length + ' 个实际可用场景' : downloadQueueTimeSelection({selection: {times}, time_profile: downloadTimeProfile(product)}, entry.zone)) +
      (product.bands?.length ? ' · ' + esc(downloadBandLabel(product, band)) : '') +
      (settings?.processingVersion ? ' · 处理版本 ' + esc(settings.processingVersion) : '') +
      '</span>' + maapPlan +
      '<span class="download-confirm-product-capacity">正在估算容量…</span>' +
      (entry.granules?.length ? '<details><summary>场景明细</summary><div class="download-confirm-granules">' + entry.granules.map(item => '<div>' + esc(downloadGranuleTime(item.start, entry.zone)) + '</div>').join('') + '</div></details>' : '') + '</li>'; }).join('') + '</ul>';
}

function closeDownloadConfirmation() {
  if (state.downloads.submitting) return;
  clearDownloadConfirmation();
  closeTopLayerDialog($('#download-confirm'));
}

function clearDownloadConfirmation() {
  state.downloads.estimateRequest?.abort();
  state.downloads.confirmation = null;
}

async function confirmDownloadSubmission() {
  const snapshot = state.downloads.confirmation;
  const button = $('#dl-confirm-submit');
  if (!snapshot || state.downloads.submitting || button.disabled || !$('#download-confirm').open) return;
  if (!updateConfirmSubmitState(snapshot)) return;
  const confirmLabel = button.textContent;
  state.downloads.submitting = true;
  for (const id of ['dl-confirm-submit', 'dl-confirm-cancel', 'dl-confirm-close', 'dl-submit']) $('#' + id).disabled = true;
  $('#dl-confirm-submit').textContent = '正在提交…';
  $('#dl-confirm-error').textContent = '';
  try {
    const payload = await json('/api/v1/download-tasks', {
      method: 'POST', headers: {'Content-Type': 'application/json'},
      body: JSON.stringify(snapshot.payload),
    });
    const task = payload.task;
    if (!task?.id) throw new Error('提交结果缺少任务信息，请重试');
    const title = payload.created ? '下载任务 #' + task.id + ' 已提交' : '已复用下载任务 #' + task.id;
    $('#dl-submit-status').textContent = title;
    $('#dl-submit-result').innerHTML = '<h3>' + esc(title) + '</h3>' + downloadTaskDetails(task);
    $('#dl-submit-result').classList.remove('hidden');
    $('#download-confirm').close();
    clearDownloadConfirmation();
    state.downloads.page = 1;
    loadDownloads(true);
  } catch (error) {
    if (error.status === 409) {
      snapshot.baselineStale = true;
      for (const entry of snapshot.entries) {
        if (entry.maapConfig) {
          discardMAAPPreview(entry.product.product_key);
          entry.maapPreview = null;
          delete snapshot.payload.options[entry.product.product_key]?.baseline_revision;
          delete snapshot.payload.options[entry.product.product_key]?.baseline_gap_action;
        }
      }
      renderDownloadSelection();
    }
    $('#dl-confirm-error').textContent = '提交失败：' + error.message;
  } finally {
    state.downloads.submitting = false;
    for (const id of ['dl-confirm-submit', 'dl-confirm-cancel', 'dl-confirm-close']) $('#' + id).disabled = false;
    button.textContent = confirmLabel;
    if (state.downloads.confirmation === snapshot) updateConfirmSubmitState(snapshot);
    $('#dl-submit').disabled = selectedDownloadProducts().length === 0;
  }
}

function downloadRate(value) {
  const rate = Math.max(0, Number(value) || 0);
  if (rate < 1024) return Math.round(rate) + ' B/s';
  if (rate < 1048576) return (rate / 1024).toFixed(1) + ' KiB/s';
  return (rate / 1048576).toFixed(1) + ' MiB/s';
}

// Match the compact, expandable task queue on the NSMC downloads page.
// Expansion is retained across the regular three-second refresh.
const expandedDownloadTasks = new Set();
function downloadQueueStage(value) {
  if (value === 'running') return ['执行中', 'active'];
  if (value === 'waiting_auth') return ['等待授权', 'wait'];
  if (value === 'done') return ['已完成', 'done'];
  if (value === 'failed') return ['失败', 'bad'];
  if (value === 'retry_wait' || value === 'verify_wait') return [downloadStates[value], 'wait'];
  return [downloadStates[value] || value || '未知', value === 'pending' ? '' : 'active'];
}

function downloadQueueCounts(item) {
  const parts = [
    '已发现 ' + (Number(item.assets_queued) || 0),
    '已完成 ' + (Number(item.files_done) || 0),
  ];
  if (Number(item.files_failed) > 0) parts.push('失败 ' + item.files_failed);
  if (Number(item.files_waiting_auth) > 0) parts.push('待认证 ' + item.files_waiting_auth);
  return parts.join(' · ');
}

function downloadQueueTimeSelection(item, zone = state.downloads.displayZone) {
  if (item.selection?.granule_ids?.length) return item.selection.granule_ids.length + ' 个实际可用场景';
  const days = Object.keys(item.selection?.scenes || {});
  if (days.length) {
    const slots = days.reduce((count, day) => count + (item.selection.scenes[day]?.length || 0), 0);
    return days.length + ' 天 · ' + slots + ' 个指定时次';
  }
  if (item.selection?.times?.length) {
    const times = item.selection.times.map(time => zone === 'BJT' ?
      String((Number(time.slice(0, 2)) + 8) % 24).padStart(2, '0') + time.slice(2) : time).sort();
    if (times.length === 24 && times.every(time => time.endsWith(':00'))) return '每小时整点 · ' + zone;
    return times.join(' / ') + ' · ' + zone;
  }
  const profile = item.time_profile;
  return profile?.kind === 'scan' ? downloadAllTimesLabel(profile) : profile?.semantic_label ||
    (profile?.kind === 'orbit' ? '沿轨观测' : profile?.kind === 'observation' ? '按时间范围查询' : profile?.label || '按时间范围查询');
}

function downloadQueueCard(key, stage, title, overview, content, expanded) {
  return '<div class="download-queue-card' + (expanded ? ' expanded' : '') + '" data-queue-key="' + esc(key) + '">' +
    '<button class="download-queue-toggle" type="button" aria-expanded="' + expanded + '">' +
    '<span class="download-queue-chevron" aria-hidden="true">›</span>' +
    '<span class="download-queue-stage ' + esc(stage[1]) + '">' + esc(stage[0]) + '</span>' +
    '<span class="download-queue-title" title="' + esc(title) + '">' + esc(title) + '</span>' +
    '<span class="download-task-overview">' + overview + '</span></button>' +
    '<div class="download-queue-details">' + content + '</div></div>';
}

function bindDownloadQueue(holder, expandedIDs) {
  holder.onclick = event => {
    const toggle = event.target.closest('.download-queue-toggle');
    if (!toggle || !holder.contains(toggle)) return;
    const card = toggle.closest('.download-queue-card');
    const key = card?.dataset.queueKey;
    if (!key) return;
    const expanded = !card.classList.contains('expanded');
    card.classList.toggle('expanded', expanded);
    toggle.setAttribute('aria-expanded', String(expanded));
    if (expanded) expandedIDs.add(key);
    else expandedIDs.delete(key);
  };
}

function downloadTaskPeriod(task) {
  const items = task.downloads || [];
  if (!items.length) return '—';
  const start = items.map(item => item.start).sort()[0], end = items.map(item => item.end).sort().at(-1);
  return downloadTimestamp(start, state.downloads.displayZone, true, true) + ' → ' + downloadTimestamp(end, state.downloads.displayZone, true, true);
}

function downloadTaskDetails(task) {
  const doneCount = Number(task.files_done || 0);
  const totalCount = Number(task.assets_queued || 0);
  const progressBar = totalCount > 0
    ? '<progress class="download-task-progress" aria-label="文件归档进度" value="' + Math.min(doneCount, totalCount) + '" max="' + totalCount + '"></progress>'
    : '';
  return '<dl class="download-task-summary"><div><dt>时间范围</dt><dd>' + esc(downloadTaskPeriod(task)) + '</dd></div>' +
    '<div><dt>提交时间</dt><dd>' + esc(downloadTimestamp(task.created_at, state.downloads.displayZone)) + '</dd></div>' +
    '<div><dt>文件</dt><dd>' + esc(downloadQueueCounts(task)) + progressBar + '</dd></div></dl>' +
    '<div class="download-queue-children">' + (task.downloads || []).map(item => {
      const stage = downloadQueueStage(item.state);
      const catalogProduct = item.source_id === 'earthcare' &&
        state.downloads.catalog.find(product => product.product_key === item.collection_id);
      const product = catalogProduct || item;
      const channel = earthcareDistributor(product);
      const name = [item.satellite, item.product_code, item.version ? (channel ? '目录版本 ' : '版本 ') + item.version : ''].filter(Boolean).join(' · ') || downloadProductName(item);
      const zone = ['daily','composite','monthly','annual'].includes(item.time_profile?.kind) ? 'UTC' : state.downloads.displayZone;
      const scenes = Object.entries(item.selection?.scenes || {}).map(([day, times]) =>
        times.map(time => downloadTimestamp(day + 'T' + time + ':00Z', state.downloads.displayZone)).join(' / ')).join('；');
      const baselineLabel = item.selection?.baseline_mode === 'latest' ? '最新基线'
        : item.selection?.baseline_mode === 'uniform' ? '统一基线' + (item.selection.processing_baselines?.length ? ' ' + item.selection.processing_baselines.join('、') : '')
        : item.selection?.baseline_mode === 'stable' ? '稳定业务' + (item.selection.processing_baselines?.length ? ' ' + item.selection.processing_baselines.join(' → ') : '') + (item.selection.baseline_gap_action === 'skip' ? '（缺失跳过）' : '')
        : item.selection?.processing_baseline ? '处理基线 ' + item.selection.processing_baseline
        : item.selection?.allowed_baselines?.length ? '处理基线 ' + item.selection.allowed_baselines.join('、') : '';
      const earthcareDetails = [channel, item.selection?.related_collections ? '同产品各集合' : earthcareCollectionLabel(product),
        baselineLabel,
        item.selection?.processing_version ? '处理版本 ' + item.selection.processing_version : ''].filter(Boolean);
      return '<div class="download-queue-child"><div class="download-task-product"><strong>' + esc(name) + '</strong>' +
        (item.product_name && item.product_name !== name ? '<span>' + esc(item.product_name) + '</span>' : '') +
        (channel ? '<span>' + esc(earthcareDetails.join(' · ')) + '</span>' : '') +
        '<span>' + esc(downloadTimestamp(item.start, zone, true, true) + ' → ' + downloadTimestamp(item.end, zone, true, true)) + '</span>' +
        '<span>' + esc(scenes || downloadQueueTimeSelection(item, zone)) +
        (item.selection?.band ? ' · C' + esc(String(item.selection.band).padStart(2, '0')) : '') + '</span></div>' +
        '<span class="download-queue-stage ' + esc(stage[1]) + '">' + esc(stage[0]) + '</span>' +
        '<span class="download-queue-child-count">' + esc(downloadQueueCounts(item)) + '</span>' +
        (item.last_error ? '<div class="download-queue-error">' + esc(item.last_error) + '</div>' : '') + '</div>';
    }).join('') + '</div>';
}

const downloadWindowSeconds = {realtime: 300, '1h': 3600, '3h': 10800, '6h': 21600, '12h': 43200, '1d': 86400, '2d': 172800, '1w': 604800};

const satelliteDownloadProviders = items => (items || []).filter(item => !onDemandSource(item.source_id));

const satelliteTransferRate = item => (Number(item.bytes_per_second) || 0) + (Number(item.archive_check_bytes_per_second) || 0);
const satelliteActiveTransfers = item => (Number(item.active_transfers) || 0) + (Number(item.states?.archive_checking) || 0);
const satelliteQueuedTransfers = item => (Number(item.states?.queued) || 0) + (Number(item.states?.retry_wait) || 0) + (Number(item.states?.archive_check) || 0);

function downloadHistoryPoints(providers, source) {
  const sources = providers.filter(item => source === 'all' || item.source_id === source);
  const buckets = new Map();
  for (const provider of sources) for (const point of provider.points || []) {
    const key = point.sampled_at;
    if (!buckets.has(key)) buckets.set(key, {sampled_at: key, bytes_per_second: 0, active_transfers: 0, adaptive_concurrency: 0});
    const bucket = buckets.get(key);
    bucket.bytes_per_second += Number(point.transfer_bytes_per_second ?? point.bytes_per_second) || 0;
    bucket.active_transfers += Number(point.active_transfer_tasks ?? point.active_transfers) || 0;
    bucket.adaptive_concurrency += Number(point.adaptive_concurrency) || 0;
  }
  return [...buckets.values()].sort((a, b) => a.sampled_at.localeCompare(b.sampled_at));
}

function downloadTimestamp(timestamp, zone, includeYear = true, precise = false) {
  if (timestamp == null || timestamp === '') return '—';
  const date = new Date(timestamp);
  if (!Number.isFinite(date.getTime())) return '—';
  if (zone === 'BJT') date.setUTCHours(date.getUTCHours() + 8);
  const precision = precise ? (date.getUTCMilliseconds() ? 23 : date.getUTCSeconds() ? 19 : 16) : 16;
  return date.toISOString().slice(includeYear ? 0 : 5, precision).replace('T', ' ') + ' ' + zone;
}

function downloadMonitorTime(timestamp) {
  return downloadTimestamp(timestamp, state.downloads.history.displayZone, false);
}

function drawDownloadChart(id, points, metric, bucketSeconds, windowName) {
  const node = $('#' + id);
  const width = 620, height = 150, left = 12, right = 12, top = 20, bottom = 10;
  const chartWidth = width - left - right, chartHeight = height - top - bottom;
  const now = Date.now(), start = now - (downloadWindowSeconds[windowName] || 3600) * 1000;
  const entries = points.map(point => ({
    at: new Date(point.sampled_at).getTime(),
    rate: Math.max(0, Number(point.bytes_per_second) || 0),
    active: Math.max(0, Number(point.active_transfers) || 0),
    limit: Math.max(0, Number(point.adaptive_concurrency) || 0),
  })).filter(point => Number.isFinite(point.at) && point.at >= start && point.at <= now);
  if (!entries.length) {
    node.innerHTML = '<div class="download-plot-empty">等待历史样本</div>';
    return;
  }
  const maxValue = metric === 'rate'
    ? Math.max(1024, ...entries.map(point => point.rate * 1.15))
    : Math.max(1, ...entries.map(point => Math.max(point.active, point.limit) * 1.15));
  const x = at => left + (at - start) / (now - start) * chartWidth;
  const y = value => top + (1 - Math.min(1, value / maxValue)) * chartHeight;
  const path = key => entries.map((point, index) => {
    const joined = index > 0 && point.at - entries[index - 1].at <= bucketSeconds * 2500;
    return (joined ? 'L' : 'M') + x(point.at).toFixed(1) + ',' + y(point[key]).toFixed(1);
  }).join(' ');
  const grid = [0, .5, 1].map(fraction => {
    const yy = top + fraction * chartHeight;
    return `<line class="plot-grid" x1="${left}" x2="${width - right}" y1="${yy}" y2="${yy}"/>`;
  }).join('');
  const label = metric === 'rate' ? downloadRate(maxValue) : String(Math.ceil(maxValue));
  const line = `<path class="plot-line" d="${path(metric === 'rate' ? 'rate' : 'active')}"/>`;
  const limit = metric === 'active' ? `<path class="plot-limit" d="${path('limit')}"/>` : '';
  const chartTitle = metric === 'rate' ? '传输速度历史趋势' : '活动传输与动态上限历史趋势';
  node.innerHTML = `<svg viewBox="0 0 ${width} ${height}" preserveAspectRatio="none" role="img" aria-label="${chartTitle}">
    <title>${chartTitle}</title>${grid}${limit}${line}
    <line class="plot-cursor" x1="0" x2="0" y1="${top}" y2="${top + chartHeight}" visibility="hidden"/>
    </svg><span class="plot-max">${esc(label)}</span><div class="plot-time"><span>${esc(downloadMonitorTime(start))}</span><span>${esc(downloadMonitorTime(now))}</span></div><div class="plot-tip hidden"></div>`;
  const svg = node.querySelector('svg'), cursor = node.querySelector('.plot-cursor'), tip = node.querySelector('.plot-tip');
  svg.addEventListener('pointermove', event => {
    const bounds = svg.getBoundingClientRect();
    const target = start + Math.max(0, Math.min(1, ((event.clientX - bounds.left) / bounds.width * width - left) / chartWidth)) * (now - start);
    let nearest = entries[0];
    for (const point of entries) if (Math.abs(point.at - target) < Math.abs(nearest.at - target)) nearest = point;
    const xx = x(nearest.at);
    cursor.setAttribute('x1', xx.toFixed(1));
    cursor.setAttribute('x2', xx.toFixed(1));
    cursor.setAttribute('visibility', 'visible');
    tip.textContent = downloadMonitorTime(nearest.at) + ' · ' + (metric === 'rate'
      ? downloadRate(nearest.rate) : `${nearest.active} 活动 / ${nearest.limit} 上限`);
    tip.classList.remove('hidden');
    tip.style.left = Math.max(4, Math.min(bounds.width - tip.offsetWidth - 4, xx / width * bounds.width + 8)) + 'px';
    tip.style.top = '22px';
  });
  svg.addEventListener('pointerleave', () => { cursor.setAttribute('visibility', 'hidden'); tip.classList.add('hidden'); });
}

function renderDownloadMonitor(statuses, liveAvailable) {
  const history = state.downloads.history;
  const live = satelliteDownloadProviders(statuses);
  const historical = satelliteDownloadProviders(history.payload?.providers);
  const selector = $('#download-monitor-provider');
  const available = uniqueSorted([...live, ...historical].map(item => item.source_id));
  selector.replaceChildren(new Option('全部数据源', 'all'));
  for (const source of available) selector.add(new Option(accessSourceName(source), source));
  if (history.selected !== 'all' && !available.includes(history.selected)) history.selected = 'all';
  selector.value = history.selected;
  document.querySelectorAll('[data-download-window]').forEach(button => button.classList.toggle('active', button.dataset.downloadWindow === history.window));
  const selected = history.selected === 'all' ? live.filter(item => item.enabled) : live.filter(item => item.source_id === history.selected);
  const active = selected.reduce((sum, item) => sum + satelliteActiveTransfers(item), 0);
  const allowed = selected.reduce((sum, item) => sum + (Number(item.adaptive_concurrency ?? item.transfer_concurrency) || 0), 0);
  const rate = selected.reduce((sum, item) => sum + satelliteTransferRate(item), 0);
  const queued = selected.reduce((sum, item) => sum + satelliteQueuedTransfers(item), 0);
  const hasLive = liveAvailable && selected.length > 0;
  $('#download-kpi-rate').textContent = hasLive ? downloadRate(rate) : '—';
  $('#download-kpi-active').textContent = hasLive ? `${active} / ${allowed}` : '—';
  $('#download-kpi-queued').textContent = hasLive ? String(queued) : '—';
  $('#download-chart-rate-now').textContent = hasLive ? downloadRate(rate) : '—';
  $('#download-chart-active-now').textContent = hasLive ? `${active} / ${allowed}` : '—';
  const samples = history.selected === 'all' ? historical : historical.filter(item => item.source_id === history.selected);
  const last = Math.max(0, ...samples.map(item => new Date(item.latest?.sampled_at).getTime() || 0));
  const age = Date.now() - last;
  $('#download-kpi-sampled').textContent = !last ? '等待样本' : age > 45_000 ? '采样中断' : downloadMonitorTime(last);
  const chartKey = `${history.window}|${history.selected}|${history.displayZone}|${history.payload?.generated_at || ''}`;
  if (history.chartKey !== chartKey) {
    const points = downloadHistoryPoints(historical, history.selected);
    drawDownloadChart('download-chart-rate', points, 'rate', Number(history.payload?.bucket_seconds) || 15, history.window);
    drawDownloadChart('download-chart-active', points, 'active', Number(history.payload?.bucket_seconds) || 15, history.window);
    history.chartKey = chartKey;
  }
}

function incrementalSeriesSince(payload, collection) {
  const latestPerSeries = [];
  for (const item of payload?.[collection] || []) {
    let latest = 0;
    for (const point of item.points || []) latest = Math.max(latest, new Date(point.sampled_at).getTime() || 0);
    if (latest) latestPerSeries.push(latest);
  }
  if (!latestPerSeries.length) return '';
  return new Date(Math.min(...latestPerSeries)).toISOString();
}

function mergePointSeries(previous = [], incoming = [], cutoff = 0) {
  const points = new Map();
  for (const point of previous) {
    const at = new Date(point.sampled_at).getTime() || 0;
    if (!cutoff || at >= cutoff) points.set(point.sampled_at, point);
  }
  for (const point of incoming) points.set(point.sampled_at, point);
  return [...points.values()].sort((a, b) => new Date(a.sampled_at) - new Date(b.sampled_at));
}

function mergeDownloadHistory(previous, incoming, windowName) {
  if (!previous || previous.window !== incoming.window) return incoming;
  const cutoff = Date.now() - (downloadWindowSeconds[windowName] || 3600) * 1000;
  const bySource = new Map((previous.providers || []).map(item => [item.source_id, {...item, points: [...(item.points || [])]}]));
  for (const item of incoming.providers || []) {
    const old = bySource.get(item.source_id) || {source_id:item.source_id, points:[]};
    bySource.set(item.source_id, {
      ...old, ...item,
      latest: item.latest || old.latest,
      points: mergePointSeries(old.points, item.points || [], cutoff),
    });
  }
  return {...previous, ...incoming, providers:[...bySource.values()]};
}

function mergeLinkHistory(previous, incoming, windowName) {
  if (!previous || previous.window !== incoming.window) return incoming;
  const cutoff = Date.now() - (downloadWindowSeconds[windowName] || 3600) * 1000;
  const bySource = new Map((previous.links || []).map(item => [item.source_id, {...item, points:[...(item.points || [])]}]));
  for (const item of incoming.links || []) {
    const old = bySource.get(item.source_id) || {source_id:item.source_id, points:[]};
    bySource.set(item.source_id, {
      ...old, ...item,
      latest: item.latest || old.latest,
      points: mergePointSeries(old.points, item.points || [], cutoff),
    });
  }
  return {...previous, ...incoming, links:[...bySource.values()]};
}

function renderDownloadProviders(statuses, liveAvailable = true) {
  renderDownloadMonitor(statuses, liveAvailable);
  const providers = satelliteDownloadProviders(statuses);
  const list = $('#download-providers');
  const html = providers.map(item => {
    const states = item.states || {};
    const transferLimit = item.adaptive_concurrency || item.transfer_concurrency || 0;
    const rate = satelliteTransferRate(item);
    const active = satelliteActiveTransfers(item);
    const verifying = states.promoting || 0;
    const waiting = satelliteQueuedTransfers(item);
    const verifyPending = (states.verifying || 0) + (states.verify_wait || 0);
    const archiveChecks = (states.archive_check || 0) + (states.archive_checking || 0);
    const archiveReview = states.archive_review || 0;
    const chip = (label, value, tone = '') =>
      '<span class="download-provider-chip ' + tone + '"><b>' + esc(label) + '</b><span>' + esc(value) + '</span></span>';
    return '<div class="download-provider satellite-provider"><strong class="download-provider-name">' + esc(accessSourceName(item.source_id)) + '</strong>' +
      chip('速度', downloadRate(rate), rate > 0 ? 'info' : '') +
      chip('传输', active + ' / ' + transferLimit, active > 0 ? 'info' : '') +
      chip('校验', verifying + ' / ' + (item.verify_concurrency || 0), verifying > 0 ? 'info' : '') +
      chip('排队', waiting, waiting > 0 ? 'wait' : '') +
      chip('待校验', verifyPending, verifyPending > 0 ? 'wait' : '') +
      chip('归档核销', archiveChecks, archiveChecks > 0 ? 'info' : '') +
      chip('待复核', archiveReview, archiveReview > 0 ? 'bad' : '') +
      chip('完成', states.done || 0, states.done > 0 ? 'good' : '') +
      chip('失败', states.failed || 0, states.failed > 0 ? 'bad' : '') +
      chip('待授权', states.waiting_auth || 0, states.waiting_auth > 0 ? 'bad' : '') + '</div>';
  }).join('') || '<div class="pool-empty">暂无数据源状态</div>';
  if (list.innerHTML !== html) {
    const offset = list.scrollLeft;
    list.innerHTML = html;
    list.scrollLeft = offset;
  }
}

function renderDownloadTasks(items) {
  const holder = $('#download-tasks');
  const limit = Math.max(30, state.downloads.taskLimit || 30);
  holder.innerHTML = items.slice(0, limit).map(task => {
    const products = task.downloads || [];
    const satellites = [...new Set(products.map(item => item.satellite ||
      state.sources.find(source => source.id === item.source_id)?.name || item.source_id).filter(Boolean))];
    const names = [...new Set(products.map(item => item.product_code || downloadProductName(item)).filter(Boolean))];
    const title = [satellites.join(' / '), names.slice(0, 3).join('、')].filter(Boolean).join(' · ') +
      (names.length > 3 ? ' 等 ' + names.length + ' 个产品' : '');
    const overview = esc(downloadQueueCounts(task));
    const legacy = task.kind === 'legacy', id = legacy ? task.request_id : task.id;
    const key = task.key || 'task-' + task.id;
    const label = legacy ? '历史请求 #' + id : '任务 #' + id;
    const details = '<div class="download-queue-detail-title">' + esc(label) + ' · ' + products.length + ' 个产品</div>' + downloadTaskDetails(task);
    return downloadQueueCard(key, downloadQueueStage(task.state), (legacy ? label : '#' + id) + ' · ' + title,
      overview, details, expandedDownloadTasks.has(key));
  }).join('') || '<div class="pool-empty">暂无下载任务</div>';
  bindDownloadQueue(holder, expandedDownloadTasks);
  const {page, pages, total, hasMore, nextCursor} = state.downloads;
  const pager = $('#download-pages');
  pager.classList.toggle('hidden', total <= 30 && !hasMore);
  $('#download-page-summary').textContent = `共 ${total} 个任务，每页最多 ${limit} 项`;
  $('#download-page-current').textContent = `第 ${page} / ${Math.max(1, pages)} 页`;
  $('#download-page-prev').disabled = page <= 1;
  $('#download-page-next').disabled = page >= pages;
  const moreBtn = $('#download-load-more');
  if (moreBtn) {
    const canLoadMore = page === 1 && Boolean(hasMore && nextCursor);
    moreBtn.classList.toggle('hidden', !canLoadMore);
    moreBtn.disabled = false;
  }
}

function applyDownloadPage(payload, append = false) {
  const incoming = payload.tasks || [];
  if (append) {
    const byKey = new Map(state.downloads.tasks.map(item => [item.key || ('task-' + item.id), item]));
    const next = [...state.downloads.tasks];
    for (const item of incoming) {
      const k = item.key || ('task-' + item.id);
      if (byKey.has(k)) {
        const idx = next.findIndex(x => (x.key || ('task-' + x.id)) === k);
        if (idx >= 0) next[idx] = item;
      } else {
        byKey.set(k, item);
        next.push(item);
      }
    }
    state.downloads.tasks = next;
  } else {
    const limit = Math.max(30, state.downloads.taskLimit || 30);
    state.downloads.tasks = incoming.slice(0, limit);
  }
  state.downloads.page = payload.page || state.downloads.page;
  state.downloads.total = payload.total ?? state.downloads.total ?? 0;
  state.downloads.pages = Math.max(1, payload.pages || 1);
  if (Object.hasOwn(payload, 'has_more')) state.downloads.hasMore = Boolean(payload.has_more);
  if (Object.hasOwn(payload, 'next_cursor')) state.downloads.nextCursor = payload.next_cursor || '';
  if (payload.cursor) state.downloads.syncCursor = payload.cursor;
  renderDownloadTasks(state.downloads.tasks);
}

function changeDownloadPage(direction) {
  const next = Math.max(1, Math.min(state.downloads.pages, state.downloads.page + direction));
  if (next === state.downloads.page) return;
  state.downloads.page = next;
  state.downloads.taskLimit = 30;
  ensureDownloadTasksStream(true);
  loadDownloads(true);
}

async function loadMoreDownloadTasks() {
  const cursor = state.downloads.nextCursor;
  if (!cursor) return;
  const moreBtn = $('#download-load-more');
  if (moreBtn) moreBtn.disabled = true;
  try {
    const params = new URLSearchParams({scope: 'satellite', cursor, limit: '30'});
    const payload = await json('/api/v1/download-tasks?' + params);
    state.downloads.taskLimit = Math.min(200, Math.max(30, state.downloads.tasks.length + (payload.tasks || []).length));
    applyDownloadPage(payload, true);
    ensureDownloadTasksStream(true);
  } catch (error) {
    $('#downloads-error').textContent = '加载更多失败 · ' + error.message;
  } finally {
    if (moreBtn) moreBtn.disabled = false;
  }
}

function stopDownloadsStreams() {
  if (state.downloads.stream) { state.downloads.stream.close(); state.downloads.stream = null; }
  if (state.downloads.tasksStream) { state.downloads.tasksStream.close(); state.downloads.tasksStream = null; }
  if (state.downloads.historyStream) { state.downloads.historyStream.close(); state.downloads.historyStream = null; }
}

function ensureDownloadProviderStream() {
  if (typeof EventSource === 'undefined' || state.downloads.stream || !$('#downloads-view').classList.contains('active')) return;
  const stream = new EventSource('/api/v1/downloader/providers/stream');
  state.downloads.stream = stream;
  stream.addEventListener('providers', event => {
    if (state.downloads.stream !== stream) return;
    try {
      const payload = JSON.parse(event.data);
      state.downloads.providers = payload.providers || [];
      state.downloads.providerError = payload.error || '';
      renderDownloadProviders(state.downloads.providers, !payload.error);
      $('#downloads-error').textContent = [state.downloads.requestError, state.downloads.providerError].filter(Boolean).join(' · ');
    } catch (error) {
      state.downloads.providerError = error.message;
    }
  });
  stream.addEventListener('provider', event => {
    if (state.downloads.stream !== stream) return;
    try {
      const item = JSON.parse(event.data);
      const bySource = new Map(state.downloads.providers.map(provider => [provider.source_id, provider]));
      bySource.set(item.source_id, item);
      state.downloads.providers = [...bySource.values()].sort((a, b) => a.source_id.localeCompare(b.source_id));
      renderDownloadProviders(state.downloads.providers, !state.downloads.providerError);
    } catch (error) {
      state.downloads.providerError = error.message;
    }
  });
  stream.addEventListener('provider_error', event => {
    if (state.downloads.stream !== stream) return;
    try {
      const payload = JSON.parse(event.data);
      state.downloads.providerError = payload.error || '';
      $('#downloads-error').textContent = [state.downloads.requestError, state.downloads.providerError].filter(Boolean).join(' · ');
    } catch {}
  });
  stream.onerror = () => {
    state.downloads.providerError = '下载状态重新连接中';
    $('#downloads-error').textContent = [state.downloads.requestError, state.downloads.providerError].filter(Boolean).join(' · ');
    setLiveBadge('downloads-live-pill', 'downloads-live-text', 'reconnecting', '重连中');
  };
  stream.onopen = () => {
    state.downloads.providerError = '';
    $('#downloads-error').textContent = state.downloads.requestError || '';
    setLiveBadge('downloads-live-pill', 'downloads-live-text', 'connected', '实时同步');
  };
}

function ensureDownloadTasksStream(restart = false) {
  if (typeof EventSource === 'undefined' || !$('#downloads-view').classList.contains('active')) return;
  if (restart && state.downloads.tasksStream) {
    state.downloads.tasksStream.close();
    state.downloads.tasksStream = null;
  }
  if (state.downloads.tasksStream) return;
  const params = new URLSearchParams({
    scope: 'satellite',
    page: String(state.downloads.page || 1),
    limit: String(Math.max(30, state.downloads.taskLimit || 30)),
  });
  if (state.downloads.syncCursor) params.set('since', state.downloads.syncCursor);
  const stream = new EventSource('/api/v1/download-tasks/stream?' + params.toString());
  state.downloads.tasksStream = stream;
  stream.addEventListener('open', () => {
    if (state.downloads.tasksStream !== stream) return;
    setLiveBadge('downloads-live-pill', 'downloads-live-text', 'connected', '实时同步');
  });
  stream.addEventListener('error', () => {
    if (state.downloads.tasksStream !== stream) return;
    setLiveBadge('downloads-live-pill', 'downloads-live-text', 'reconnecting', '重连中');
  });
  stream.addEventListener('tasks', event => {
    if (state.downloads.tasksStream !== stream) return;
    let payload;
    try { payload = JSON.parse(event.data); } catch { return; }
    state.downloads.requestError = '';
    applyDownloadPage(payload);
    setLiveBadge('downloads-live-pill', 'downloads-live-text', 'connected', '实时同步');
  });
  stream.addEventListener('sync', event => {
    if (state.downloads.tasksStream !== stream) return;
    let payload;
    try { payload = JSON.parse(event.data); } catch { return; }
    if (payload.cursor) state.downloads.syncCursor = payload.cursor;
    if (Object.hasOwn(payload, 'total')) state.downloads.total = payload.total;
    if (Object.hasOwn(payload, 'pages')) state.downloads.pages = Math.max(1, payload.pages || 1);
    if (Object.hasOwn(payload, 'has_more')) state.downloads.hasMore = Boolean(payload.has_more);
    if (Object.hasOwn(payload, 'next_cursor')) state.downloads.nextCursor = payload.next_cursor || '';
    setLiveBadge('downloads-live-pill', 'downloads-live-text', 'connected', '实时同步');
  });
  stream.addEventListener('task', event => {
    if (state.downloads.tasksStream !== stream) return;
    let payload;
    try { payload = JSON.parse(event.data); } catch { return; }
    const updated = payload?.task;
    if (!updated) return;
    const key = updated.key || ('task-' + updated.id);
    const idx = state.downloads.tasks.findIndex(t => (t.key || ('task-' + t.id)) === key);
    if (idx >= 0) state.downloads.tasks[idx] = updated;
    else state.downloads.tasks.unshift(updated);
    if (payload.cursor) state.downloads.syncCursor = payload.cursor;
    renderDownloadTasks(state.downloads.tasks);
  });
  stream.addEventListener('tasks_removed', event => {
    if (state.downloads.tasksStream !== stream) return;
    let payload;
    try { payload = JSON.parse(event.data); } catch { return; }
    const dead = new Set(payload?.keys || []);
    if (dead.size) {
      state.downloads.tasks = state.downloads.tasks.filter(t => !dead.has(t.key || ('task-' + t.id)));
      renderDownloadTasks(state.downloads.tasks);
    }
    if (payload.cursor) state.downloads.syncCursor = payload.cursor;
  });
  stream.addEventListener('tasks_meta', event => {
    if (state.downloads.tasksStream !== stream) return;
    let payload;
    try { payload = JSON.parse(event.data); } catch { return; }
    if (Array.isArray(payload.order) && payload.order.length) {
      const byKey = new Map(state.downloads.tasks.map(t => [t.key || ('task-' + t.id), t]));
      const ordered = [];
      for (const k of payload.order) if (byKey.has(k)) { ordered.push(byKey.get(k)); byKey.delete(k); }
      for (const rest of byKey.values()) ordered.push(rest);
      state.downloads.tasks = ordered.slice(0, Math.max(30, state.downloads.taskLimit || 30));
    }
    if (Object.hasOwn(payload, 'total')) state.downloads.total = payload.total;
    if (Object.hasOwn(payload, 'pages')) state.downloads.pages = Math.max(1, payload.pages || 1);
    if (Object.hasOwn(payload, 'has_more')) state.downloads.hasMore = Boolean(payload.has_more);
    if (Object.hasOwn(payload, 'next_cursor')) state.downloads.nextCursor = payload.next_cursor || '';
    if (payload.cursor) state.downloads.syncCursor = payload.cursor;
    renderDownloadTasks(state.downloads.tasks);
  });
}

function ensureDownloadHistoryStream(restart = false) {
  if (typeof EventSource === 'undefined' || !$('#downloads-view').classList.contains('active')) return;
  if (restart && state.downloads.historyStream) {
    state.downloads.historyStream.close();
    state.downloads.historyStream = null;
  }
  if (state.downloads.historyStream) return;
  const history = state.downloads.history;
  const params = new URLSearchParams({window: history.window || '1h'});
  const since = history.payload?.window === history.window ? incrementalSeriesSince(history.payload, 'providers') : '';
  if (since) params.set('since', since);
  const stream = new EventSource('/api/v1/monitor/downloads/stream?' + params.toString());
  state.downloads.historyStream = stream;
  const handle = event => {
    if (state.downloads.historyStream !== stream) return;
    let payload;
    try { payload = JSON.parse(event.data); } catch { return; }
    history.payload = mergeDownloadHistory(history.payload, payload, history.window);
    history.loadedAt = Date.now();
    $('#download-monitor-error').textContent = '';
    renderDownloadMonitor(state.downloads.providers, state.downloads.providers.length > 0 && !state.downloads.providerError);
  };
  stream.addEventListener('snapshot', handle);
  stream.addEventListener('delta', handle);
}

async function loadDownloads(schedule = true, forceHistory = false) {
  clearTimeout(state.downloads.poll);
  const ticket = ++state.downloads.pollSeq;
  ensureDownloadProviderStream();
  ensureDownloadTasksStream(false);
  ensureDownloadHistoryStream(forceHistory);
  const history = state.downloads.history;
  if (!downloadWindowSeconds[history.window]) history.window = '1h';
  const cacheFresh = !forceHistory && history.payload?.window === history.window && Date.now() - history.loadedAt < 15_000;
  const historySince = !forceHistory && history.payload?.window === history.window ? incrementalSeriesSince(history.payload, 'providers') : '';
  const taskParams = new URLSearchParams({scope: 'satellite', page: String(state.downloads.page || 1)});
  if ((state.downloads.page || 1) === 1) {
    taskParams.set('cursor', '');
    taskParams.set('limit', String(Math.max(30, state.downloads.taskLimit || 30)));
  }
  const requestURL = '/api/v1/download-tasks?' + taskParams.toString();
  const [requests, samples] = await Promise.allSettled([
    json(requestURL),
    cacheFresh ? Promise.resolve(history.payload) : readDownloadPageJSON('/api/v1/monitor/downloads?window=' + encodeURIComponent(history.window) +
      (historySince ? '&since=' + encodeURIComponent(historySince) : ''), 'providers'),
  ]);
  if (ticket !== state.downloads.pollSeq) return;
  state.downloads.requestError = requests.status === 'rejected' ? requests.reason.message : '';
  $('#downloads-error').textContent = [state.downloads.requestError, state.downloads.providerError].filter(Boolean).join(' · ');
  if (requests.status === 'fulfilled') {
    applyDownloadPage(requests.value);
    if (!state.downloads.tasks.length && state.downloads.page > 1) {
      state.downloads.page = Math.max(1, state.downloads.pages);
      loadDownloads(schedule, forceHistory);
      return;
    }
  }
  if (samples.status === 'fulfilled') {
    history.payload = cacheFresh ? samples.value : mergeDownloadHistory(history.payload, samples.value, history.window);
    if (!cacheFresh) history.loadedAt = Date.now();
  }
  $('#download-monitor-error').textContent = samples.status === 'rejected' ? '历史采样读取失败 · ' + samples.reason.message : '';
  renderDownloadProviders(state.downloads.providers, state.downloads.providers.length > 0 && !state.downloads.providerError);
  if (schedule && $('#downloads-view').classList.contains('active')) {
    const streamAlive = state.downloads.tasksStream?.readyState === 1 && state.downloads.historyStream?.readyState === 1;
    state.downloads.poll = setTimeout(() => loadDownloads(true), streamAlive ? 20_000 : 5000);
  }
}

function syncMonitorWindowButtons() {
  document.querySelectorAll('[data-monitor-window]').forEach(button => {
    button.classList.toggle('active', button.dataset.monitorWindow === state.monitor.window);
  });
}

function stopMonitorStream() {
  if (state.monitor.stream) {
    state.monitor.stream.close();
    state.monitor.stream = null;
  }
}

function ensureMonitorStream(restart = false) {
  if (typeof EventSource === 'undefined' || !$('#monitor-view').classList.contains('active')) return;
  if (restart && state.monitor.stream) {
    state.monitor.stream.close();
    state.monitor.stream = null;
  }
  if (state.monitor.stream) return;
  const params = new URLSearchParams({window: state.monitor.window || '1h'});
  const since = state.monitor.payload?.window === state.monitor.window ? incrementalSeriesSince(state.monitor.payload, 'links') : '';
  if (since) params.set('since', since);
  const stream = new EventSource('/api/v1/monitor/links/stream?' + params.toString());
  state.monitor.stream = stream;
  setLiveBadge('monitor-live-pill', 'monitor-live-text', 'connecting', '连接中');
  stream.addEventListener('open', () => {
    if (state.monitor.stream !== stream) return;
    state.monitor.connection = 'connected';
    setLiveBadge('monitor-live-pill', 'monitor-live-text', 'connected', '实时');
  });
  stream.addEventListener('error', () => {
    if (state.monitor.stream !== stream) return;
    state.monitor.connection = 'reconnecting';
    setLiveBadge('monitor-live-pill', 'monitor-live-text', 'reconnecting', '重连中');
  });
  const handle = event => {
    if (state.monitor.stream !== stream) return;
    let payload;
    try { payload = JSON.parse(event.data); } catch { return; }
    state.monitor.payload = mergeLinkHistory(state.monitor.payload, payload, state.monitor.window);
    if (payload.cursor) state.monitor.cursor = payload.cursor;
    $('#monitor-error').textContent = '';
    setLiveBadge('monitor-live-pill', 'monitor-live-text', 'connected', '实时');
    renderMonitor();
  };
  stream.addEventListener('snapshot', handle);
  stream.addEventListener('delta', handle);
}

async function loadMonitor(schedule = true) {
  clearTimeout(state.monitor.poll);
  syncMonitorWindowButtons();
  ensureMonitorStream(false);
  const needsFetch = typeof EventSource === 'undefined' || !state.monitor.payload || state.monitor.payload.window !== state.monitor.window;
  if (needsFetch) {
    try {
      const since = incrementalSeriesSince(state.monitor.payload, 'links');
      const payload = await json('/api/v1/monitor/links?window=' + encodeURIComponent(state.monitor.window) +
        (since ? '&since=' + encodeURIComponent(since) : ''));
      state.monitor.payload = mergeLinkHistory(state.monitor.payload, payload, state.monitor.window);
      $('#monitor-error').textContent = '';
      renderMonitor();
    } catch (error) {
      $('#monitor-error').textContent = '链路监控读取失败 · ' + error.message;
    }
  }
  if (schedule && $('#monitor-view').classList.contains('active') && typeof EventSource === 'undefined') {
    state.monitor.poll = setTimeout(() => loadMonitor(true), 15_000);
  }
}

const credentialTypes = {
  laads: {name: 'LAADS Token', url: 'https://ladsweb.modaps.eosdis.nasa.gov/', fields: [['token', '下载 Token']]},
  earthdata: {name: 'Earthdata Token', url: 'https://urs.earthdata.nasa.gov/', fields: [['token', 'User Token']]},
  earthcare: {name: 'ESA MAAP Token', url: 'https://portal.maap.eo.esa.int/ini/services/auth/token/90dToken.php', fields: [['token', '长期 Token']]},
  jaxa: {name: 'JAXA G-Portal SSH 凭据', url: 'https://www.gportal.jaxa.jp/information/support?lang=en', fields: [['username', 'G-Portal 用户名']]},
  eumetsat: {name: 'EUMETSAT API 凭据', url: 'https://api.eumetsat.int/api-key/', fields: [['consumer_key', 'Consumer Key'], ['consumer_secret', 'Consumer Secret']]},
  cdse: {name: 'Copernicus Data Space 账号', url: 'https://documentation.dataspace.copernicus.eu/Registration.html', fields: [['username', '账号'], ['password', '密码']]},
  cloudsat: {name: 'CloudSat THREDDS 账号', url: 'https://www.cloudsat.cira.colostate.edu/order/THREDDS-OpeNDAP-access', fields: [['username', '用户名'], ['password', 'THREDDS 密码']]},
  ads: {name: 'ADS Token', url: 'https://ads.atmosphere.copernicus.eu/profile', fields: [['token', '个人访问 Token']]},
  cds: {name: 'CDS Token', url: 'https://cds.climate.copernicus.eu/profile', fields: [['token', '个人访问 Token']]},
  gee: {name: 'Google Earth Engine 服务账号', url: 'https://developers.google.com/earth-engine/guides/service_account', fields: []},
};

function credentialTypeName(kind) {
  return credentialTypes[kind]?.name || kind || '公开';
}

function credentialDisplayName(item) {
  return /^profile-\d+-[a-f0-9]{16}$/.test(item.alias) ? `${credentialTypeName(item.kind)} #${item.id}` : item.alias;
}

function showAccessSection(section) {
  state.access.section = section;
  document.querySelectorAll('[data-access-section]').forEach(button => {
    const selected = button.dataset.accessSection === section;
    button.classList.toggle('active', selected);
    button.setAttribute('aria-pressed', String(selected));
  });
  document.querySelectorAll('[data-access-panel]').forEach(panel => {
    panel.classList.toggle('hidden', panel.dataset.accessPanel !== section);
  });
  if (section === 'egress') {
    loadAccessEgress();
    ensureAccessEgressStream();
  } else {
    clearTimeout(accessEgressTimer);
    accessEgressRequest?.abort();
    stopAccessEgressStream();
  }
}

async function loadAccess() {
  $('#access-error').textContent = '';
  if (state.access.section === 'egress') {
    loadAccessEgress();
    ensureAccessEgressStream();
  }
  try {
    await loadAccessPools();
  } catch (error) {
    $('#access-error').textContent = error.message;
  }
}

let accessEgressTimer;
let accessEgressRequest;
let accessEgressRoutes = [];
let accessEgressProxy;

function egressRouteMetrics(route, source) {
  const rates = source ? route.rates_by_source?.[source] : route;
  return {
    active: (source ? route.active_by_source?.[source] : route.active_transfers) || 0,
    live: rates?.download_mbps,
    smooth: rates?.smoothed_mbps,
  };
}

function isProxyEgress(route) {
  // east-hpc can participate in primary scheduling while still using the proxy.
  return route.id === 'east-hpc' || route.backup;
}

function egressSummary(routes, source) {
  const groups = [
    {label: '直连', active: 0, live: null, smooth: null},
    {label: 'VWAN 直连', active: 0, live: null, smooth: null},
    {label: 'VWAN + 东方超算云代理', active: 0, live: null, smooth: null},
  ];
  for (const route of routes) {
    const group = groups[isProxyEgress(route) ? 2 : route.id === 'direct' ? 0 : 1];
    const row = egressRouteMetrics(route, source);
    group.active += row.active;
    if (Number.isFinite(row.live)) group.live = (group.live ?? 0) + row.live;
    if (Number.isFinite(row.smooth)) group.smooth = (group.smooth ?? 0) + row.smooth;
  }
  return groups;
}

function egressRate(value) {
  return Number.isFinite(value) ? `${value.toFixed(2)} Mbps` : '—';
}

function egressRouteStatus(route, source) {
  if (route.blocked || (source && route.blocked_by_source?.[source])) return '冷却中';
  if (!source && Object.keys(route.blocked_by_source || {}).length) return '部分源冷却';
  if (source && route.slow_by_source?.[source]) return '低速限并发';
  if (!source && Object.keys(route.slow_by_source || {}).length) return '部分源限并发';
  const extra = source ? [route.extra_by_source?.[source]] : Object.values(route.extra_by_source || {});
  if (extra.includes('trial')) return '加并发测试';
  if (extra.includes('confirmed')) return '并发 +1';
  return '';
}

function setEgressText(node, value) {
  const text = String(value);
  if (node.textContent !== text) node.textContent = text;
}

function renderEgressDetailsTable(container, label, rows, emptyText = '') {
  if (!container.firstElementChild) {
    container.innerHTML = `<table class="egress-detail-table" aria-label="${esc(label)}"><thead><tr><th scope="col">${esc(label)}</th>
      <th scope="col">连接</th><th scope="col">实时</th><th scope="col">平滑</th></tr></thead><tbody></tbody></table>
      <div class="pool-empty">${esc(emptyText)}</div>`;
  }
  const [table, empty] = container.children;
  const body = table.tBodies[0];
  if (rows === null) {
    // A missing sample leaves the route layout intact while clearing the readings.
    for (const row of body.rows) {
      const [heading, ...values] = row.cells;
      const status = heading.lastElementChild;
      if (!status.classList.contains('hidden')) setEgressText(status, '监测暂不可用');
      for (const value of values) setEgressText(value, '—');
    }
  } else {
    const keys = new Set(rows.map(row => row.key));
    const existing = new Map();
    for (const row of [...body.rows]) {
      if (keys.has(row.dataset.key)) existing.set(row.dataset.key, row);
      else row.remove();
    }
    rows.forEach((row, index) => {
      let tr = existing.get(row.key);
      if (!tr) {
        tr = document.createElement('tr');
        tr.dataset.key = row.key;
        tr.innerHTML = '<th scope="row"><span></span><small></small></th><td></td><td></td><td></td>';
      }
      if (tr !== body.rows[index]) body.insertBefore(tr, body.rows[index] || null);
      const [heading, active, live, smooth] = tr.cells;
      const status = heading.lastElementChild;
      setEgressText(heading.firstElementChild, row.label);
      setEgressText(status, row.status || '');
      status.classList.toggle('hidden', !row.status);
      setEgressText(active, row.active);
      setEgressText(live, egressRate(row.live));
      setEgressText(smooth, egressRate(row.smooth));
    });
  }
  const hasRows = body.rows.length > 0;
  table.classList.toggle('hidden', !hasRows);
  empty.classList.toggle('hidden', hasRows);
  return hasRows;
}

function egressRouteRow(route, source) {
  return {key: route.id, label: route.id === 'direct' ? '节点直连' : route.id, ...egressRouteMetrics(route, source), status: egressRouteStatus(route, source)};
}

function egressProxyRows(proxy) {
  const labels = {vless:'VLESS', hysteria2:'Hysteria2', other:'其他节点'};
  return (proxy?.nodes || []).filter(node => Object.hasOwn(labels, node.protocol)).map(node => ({
    key: node.protocol, label: labels[node.protocol], active: node.active_connections, live: node.download_mbps, smooth: node.smoothed_mbps,
  }));
}

function egressProxyPaths(proxy) {
  const labels = {vless:'VLESS', hysteria2:'Hysteria2'};
  return (proxy?.paths || []).filter(row => Object.hasOwn(labels, row.protocol)).map(row => ({
    key: `${row.wan}/${row.protocol}`, label: `${row.wan} · ${labels[row.protocol]}`, active: row.active_connections,
    live: row.download_mbps, smooth: row.smoothed_mbps,
    status: row.healthy ? `轮询份额 ${row.slots}/6` : '健康检查未通过',
  }));
}

function stopAccessEgressStream() {
  if (state.access.egressStream) {
    state.access.egressStream.close();
    state.access.egressStream = null;
  }
}

function renderAccessEgress() {
  const routes = accessEgressRoutes;
  const selector = $('#download-egress-source');
  const summary = $('#download-egress-summary');
  const list = $('#download-egress-list');
  if (!selector || !summary || !list) return;
  const sources = uniqueSorted(routes.flatMap(route => [...(route.sources || []), ...Object.keys(route.active_by_source || {})]));
  const options = sources.map(source => '<option value="' + esc(source) + '">' + esc(accessSourceName(source)) + '</option>').join('');
  if (selector.dataset.options !== options) {
    const selected = selector.value;
    selector.innerHTML = '<option value="">全部数据源</option>' + options;
    selector.value = sources.includes(selected) ? selected : '';
    selector.dataset.options = options;
  }
  const source = selector.value;
  const groups = egressSummary(routes, source);
  if (routes.length && !summary.firstElementChild) {
    summary.innerHTML = groups.map(group =>
      `<div class="egress-summary-item"><strong>${group.label}</strong><div class="egress-metrics">
        <span>活动连接 <b></b></span><span>实时 <b></b></span><span>平滑 <b></b></span></div></div>`
    ).join('');
  }
  summary.classList.toggle('hidden', !routes.length);
  [...summary.children].forEach((item, index) => {
    const {active, live, smooth} = groups[index];
    const [count, rate, smoothed] = item.querySelectorAll('b');
    setEgressText(count, active);
    setEgressText(rate, egressRate(live));
    setEgressText(smoothed, egressRate(smooth));
  });

  const proxyRoutes = routes.filter(isProxyEgress);
  const directRoutes = routes.filter(route => !isProxyEgress(route));
  const proxySources = source ? [source] : sources.filter(id => proxyRoutes.some(route => {
    const row = egressRouteMetrics(route, id);
    return row.active || row.live > 0 || row.smooth >= 0.01 || route.blocked_by_source?.[id];
  }));
  const proxyRows = proxyRoutes.flatMap(route => proxySources.map(id => ({
    ...egressRouteRow(route, id), key: JSON.stringify([route.id, id]),
    label: proxyRoutes.length > 1 ? `${route.id} · ${accessSourceName(id)}` : accessSourceName(id),
  })));
  const protocols = egressProxyRows(accessEgressProxy);
  const proxyPaths = egressProxyPaths(accessEgressProxy);
  renderEgressDetailsTable($('#download-egress-proxy-sources'), '数据源', proxyRows, '暂无代理下载');
  renderEgressDetailsTable($('#download-egress-protocols'), '协议', protocols.length ? protocols : null, '暂无节点监测数据');
  const hasPaths = renderEgressDetailsTable($('#download-egress-paths'), '路径', proxyPaths.length ? proxyPaths : null);
  renderEgressDetailsTable($('#download-egress-direct'), '出口', directRoutes.map(route => egressRouteRow(route, source)));
  list.querySelector('[data-egress-detail="proxy"]').classList.toggle('hidden', !proxyRoutes.length);
  list.querySelector('[data-egress-detail="paths"]').classList.toggle('hidden', !hasPaths);
  list.querySelector('[data-egress-detail="direct"]').classList.toggle('hidden', !directRoutes.length);
  const empty = $('#download-egress-empty');
  setEgressText(empty, '未配置独立下载出口');
  empty.classList.toggle('hidden', !!routes.length);
}

function ensureAccessEgressStream() {
  if (typeof EventSource === 'undefined' || state.access.section !== 'egress' ||
      !$('#access-view')?.classList.contains('active') || state.access.user?.role !== 'admin') return;
  if (state.access.egressStream) return;
  const params = state.access.egressCursor ? '?since=' + encodeURIComponent(state.access.egressCursor) : '';
  const stream = new EventSource('/api/v1/access/download-egress/stream' + params);
  state.access.egressStream = stream;
  stream.addEventListener('open', () => {
    if (state.access.egressStream !== stream) return;
    setLiveBadge('access-egress-live', 'access-egress-live-label', 'connected', '实时遥测');
  });
  stream.addEventListener('error', () => {
    if (state.access.egressStream !== stream) return;
    setLiveBadge('access-egress-live', 'access-egress-live-label', 'reconnecting', '遥测重连中');
  });
  stream.addEventListener('sync', () => {
    if (state.access.egressStream !== stream) return;
    setLiveBadge('access-egress-live', 'access-egress-live-label', 'connected', '实时遥测');
  });
  stream.addEventListener('egress', event => {
    if (state.access.egressStream !== stream) return;
    let payload;
    try { payload = JSON.parse(event.data); } catch { return; }
    if (payload.cursor) state.access.egressCursor = payload.cursor;
    setLiveBadge('access-egress-live', 'access-egress-live-label', 'connected', '实时遥测');
    accessEgressRoutes = payload.routes || [];
    accessEgressProxy = payload.proxy;
    renderAccessEgress();
  });
}

async function loadAccessEgress() {
  clearTimeout(accessEgressTimer);
  accessEgressRequest?.abort();
  const request = new AbortController();
  accessEgressRequest = request;
  try {
    const payload = await json('/api/v1/access/download-egress', {signal: request.signal});
    if (request.signal.aborted) return;
    accessEgressRoutes = payload.routes || [];
    accessEgressProxy = payload.proxy;
    renderAccessEgress();
    if (!state.access.egressStream) setLiveBadge('access-egress-live', 'access-egress-live-label', 'connected', '实时遥测');
  } catch (error) {
    if (!request.signal.aborted) {
      if (!state.access.egressStream) setLiveBadge('access-egress-live', 'access-egress-live-label', 'reconnecting', '遥测暂不可用');
      if (!accessEgressRoutes.length) {
        const empty = $('#download-egress-empty');
        empty.textContent = '下载出口数据暂不可用';
        empty.classList.remove('hidden');
      }
    }
  } finally {
    if (accessEgressRequest === request && !request.signal.aborted && typeof EventSource === 'undefined') {
      accessEgressTimer = setTimeout(loadAccessEgress, 5000);
    }
  }
}

let cliKeyGeneration = 0;

function clearCLIKey() {
  cliKeyGeneration++;
  $('#cli-key-value').value = '';
  $('#cli-key-new').classList.add('hidden');
}

async function loadCLIKeys() {
  const keys = await json('/api/v1/me/api-keys');
  const node = $('#cli-key-list');
  node.innerHTML = keys.length ? keys.map(key => `<div class="cli-key-row"><div><strong>${esc(key.name)}</strong><code>${esc(key.prefix)}</code><small>创建 ${esc(key.created_at)}${key.last_used_at ? ' · 最近使用 ' + esc(key.last_used_at) : ''}${key.revoked_at ? ' · 已撤销' : ''}</small></div>${key.revoked_at ? '' : `<button type="button" data-cli-key-revoke="${esc(key.id)}">撤销</button>`}</div>`).join('') : '<div class="pool-empty">暂无 API Key</div>';
}

async function createCLIKey(event) {
  event.preventDefault();
  const button = $('#cli-key-create');
  if (button.disabled) return;
  clearCLIKey();
  const generation = cliKeyGeneration;
  $('#cli-key-error').textContent = '';
  button.disabled = true;
  try {
    const payload = await json('/api/v1/me/api-keys', {method:'POST', headers:{'Content-Type':'application/json', 'X-Satellite-Action':'1'}, body:JSON.stringify({name:$('#cli-key-name').value.trim()})});
    if (generation !== cliKeyGeneration) return;
    $('#cli-key-value').value = payload.api_key;
    $('#cli-key-new').classList.remove('hidden');
    $('#cli-key-name').value = '';
    await loadCLIKeys();
  } catch (error) { if (generation === cliKeyGeneration) $('#cli-key-error').textContent = error.message; }
  finally { button.disabled = false; }
}

async function revokeCLIKey(event) {
  const button = event.target.closest('[data-cli-key-revoke]');
  if (!button || !confirm('撤销这个 CLI API Key？')) return;
  button.disabled = true;
  $('#cli-key-error').textContent = '';
  try {
    await json('/api/v1/me/api-keys/' + encodeURIComponent(button.dataset.cliKeyRevoke), {method:'DELETE', headers:{'X-Satellite-Action':'1'}});
    clearCLIKey();
    await loadCLIKeys();
  } catch (error) { $('#cli-key-error').textContent = error.message; }
  finally { button.disabled = false; }
}

async function copyCLIKey() {
  try { await navigator.clipboard.writeText($('#cli-key-value').value); }
  catch { $('#cli-key-error').textContent = '剪贴板不可用'; }
}

async function loadAccessPools() {
  const payload = await json('/api/v1/access/pools');
  state.access.credentials = payload.credentials || [];
  state.access.proxies = payload.proxies || [];
  state.access.accounts = payload.accounts || [];
  rebuildAccessSources();
  rebuildAccessSelects();
  renderAccountList();
  renderCredentialList();
  renderProxyList();
}

function rebuildAccessSources() {
  const select = $('#account-source');
  const previous = select.value;
  const routes = downloadSources();
  select.replaceChildren(...routes.map(source => new Option(source.name, source.id)));
  if (routes.some(source => source.id === previous)) select.value = previous;
}

function poolStatePill(item) {
  const stateName = item.enabled === false ? 'disabled' : (item.state || 'ready');
  const label = {ready: '已启用', auth_required: '需认证', degraded: '异常', disabled: '已停用'}[stateName] || stateName;
  return `<span class="pool-pill ${esc(stateName)}">${esc(label)}</span>`;
}

function credentialExpiryPill(item) {
  const status = String(item?.expiry_status || 'unknown');
  const source = String(item?.expiry_source || '');
  const sourceTitle = source ? ` title="${esc(source)}"` : '';
  if (status === 'not_provided') return `<span class="pool-pill expiry-unknown"${sourceTitle}>有效期未知</span>`;
  if (status === 'check_failed') return `<span class="pool-pill expired"${sourceTitle}>有效期读取失败</span>`;
  if (status !== 'known' || !item?.expires_at) return `<span class="pool-pill expiry-unknown"${sourceTitle}>有效期待同步</span>`;
  const expiry = new Date(String(item.expires_at));
  if (!Number.isFinite(expiry.getTime())) return `<span class="pool-pill expiry-unknown"${sourceTitle}>到期 ${esc(item.expires_at)}</span>`;
  const now = new Date();
  const today = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  const expiryDay = new Date(expiry.getFullYear(), expiry.getMonth(), expiry.getDate());
  const days = Math.round((expiryDay.getTime() - today.getTime()) / 86400000);
  const date = expiry.toISOString().slice(0, 10);
  if (expiry <= now) return `<span class="pool-pill expired"${sourceTitle}>已过期 · ${esc(date)}</span>`;
  if (days === 0) return `<span class="pool-pill expiring"${sourceTitle}>今天到期 · ${esc(date)}</span>`;
  if (days <= 30) return `<span class="pool-pill expiring"${sourceTitle}>${days} 天后到期 · ${esc(date)}</span>`;
  return `<span class="pool-pill"${sourceTitle}>到期 ${esc(date)}</span>`;
}

function renderAccountList() {
  const node = $('#account-list');
  const credentials = new Map(state.access.credentials.map(item => [item.id, item]));
  node.innerHTML = state.access.accounts.map(item => {
    const route = item.proxy_mode === 'direct' ? '直连' : item.proxy_mode === 'auto' ? '代理池' : item.proxy_alias || '固定代理';
    const credential = credentials.get(item.credential_id);
    const credentialName = credential ? credentialDisplayName(credential) : accessSource(item.source_id)?.credential_kinds?.length ? '缺少凭据' : '公开';
    const detail = [accessSourceName(item.source_id), credentialName, route].join(' · ');
    return `<div class="pool-row">
      <div class="pool-row-main"><div class="pool-row-title"><strong>${esc(item.alias)}</strong><span>${esc(detail)}</span></div>
        <div class="pool-actions"><button type="button" data-edit-account="${item.id}">编辑</button><button type="button" data-delete-account="${item.id}">删除</button></div></div>
      <div class="pool-meta">${poolStatePill(item)}${item.priority ? `<span>优先级 ${esc(item.priority)}</span>` : ''}</div>
      ${item.last_error ? `<div class="form-error">${esc(item.last_error)}</div>` : ''}</div>`;
  }).join('') || '<div class="pool-empty">暂无访问配置</div>';
}

function renderCredentialList() {
  const node = $('#credential-list');
  node.innerHTML = state.access.credentials.map(item => {
    const sources = [...new Set(state.access.accounts.filter(account => account.credential_id === item.id).map(account => accessSourceName(account.source_id)))];
    const name = credentialDisplayName(item);
    const usage = sources.join('、') || '未绑定';
    const detail = name === item.alias ? `${credentialTypeName(item.kind)} · ${usage}` : usage;
    const gee = item.kind === 'gee';
    const bindOrCheck = gee
      ? `<button type="button" data-check-gee-credential="${item.id}"${item.enabled === false ? ' disabled' : ''}>验证 GEE</button>`
      : `<button type="button" data-bind-credential="${item.id}">绑定</button>`;
    return `<div class="pool-row">
      <div class="pool-row-main"><div class="pool-row-title"><strong>${esc(name)}</strong><span>${esc(detail)}</span></div>
        <div class="pool-actions">${bindOrCheck}<button type="button" data-edit-credential="${item.id}">编辑</button>
          ${sources.length ? '' : `<button type="button" data-delete-credential="${item.id}">删除</button>`}</div></div>
      <div class="pool-meta">${poolStatePill(item)}${credentialExpiryPill(item)}
        ${gee && item.project_id ? `<span>${esc(item.project_id)}</span>` : ''}
        ${gee ? `<span id="gee-check-result-${item.id}" role="status"></span>` : ''}</div></div>`;
  }).join('') || '<div class="pool-empty">暂无凭据</div>';
}

async function checkGEECredential(button) {
  const id = Number(button.dataset.checkGeeCredential);
  const result = $(`#gee-check-result-${id}`);
  button.disabled = true;
  result.textContent = '正在验证 GEE…';
  try {
    const info = await json(`/api/v1/access/credentials/${id}/check`, {method:'POST'});
    result.textContent = `验证通过 · ${info.project_id}`;
  } catch (error) {
    result.textContent = `验证失败 · ${error.message}`;
  } finally {
    button.disabled = false;
  }
}

function renderProxyList() {
  const node = $('#proxy-list');
  node.replaceChildren();
  if (!state.access.proxies.length) {
    node.innerHTML = '<div class="pool-empty">暂无代理</div>';
    return;
  }
  for (const item of state.access.proxies) {
    const scope = item.providers?.length && !item.providers.includes('*') ? item.providers.map(accessSourceName).join('、') : '全部数据源';
    const row = document.createElement('div');
    row.className = 'pool-row';
    row.innerHTML = `
      <div class="pool-row-main"><div class="pool-row-title"><strong>${esc(item.alias)}</strong><span>${esc(item.scheme)} · ${esc(item.endpoint_hint)} · ${esc(scope)}</span></div>
      <div class="pool-actions"><button type="button" data-edit-proxy="${item.id}">编辑</button><button type="button" data-delete-proxy="${item.id}">删除</button></div></div>
      <div class="pool-meta">${poolStatePill(item)}${item.priority ? `<span>优先级 ${esc(item.priority)}</span>` : ''}</div>
      ${item.last_error ? `<div class="form-error">${esc(item.last_error)}</div>` : ''}`;
    node.append(row);
  }
}

function credentialFields() {
  const kind = $('#credential-kind').value;
  const type = credentialTypes[kind];
  const link = $('#credential-link');
  link.classList.toggle('hidden', !type);
  if (type) link.href = type.url;
  const editing = Boolean($('#credential-id').value);
  if (kind === 'gee') {
    $('#credential-secret-fields').innerHTML = `<div class="secret-grid">
      <label for="credential-service-account-json">服务账号 JSON 密钥
        <small id="gee-key-hint">${editing ? '上传新密钥可替换现有密钥' : '选择从 Google Cloud 下载的 JSON 密钥'}</small>
        <input id="credential-service-account-json" name="service_account_json" type="file" accept=".json,application/json" aria-describedby="gee-key-hint"${editing ? '' : ' required'}></label>
      <label for="credential-project-id">运行项目 ID（可选）
        <small id="gee-project-hint">留空使用密钥中的项目</small>
        <input id="credential-project-id" name="project_id" type="text" maxlength="30" autocomplete="off" autocapitalize="none" spellcheck="false" aria-describedby="gee-project-hint"></label>
    </div>`;
    return;
  }
  const field = (key, name) => `<label>${esc(name)}<input id="credential-${key.replaceAll('_', '-')}" type="${key === 'username' ? 'text' : 'password'}" autocomplete="${key === 'username' ? 'off' : 'new-password'}"${editing ? ' placeholder="留空保留"' : ' required'}></label>`;
  const sshKey = kind === 'jaxa' ? `<label for="credential-ssh-private-key">SSH 私钥
    <input id="credential-ssh-private-key" name="ssh_private_key" type="file"${editing ? '' : ' required'}></label>` : '';
  $('#credential-secret-fields').innerHTML = type ? `<div class="secret-grid">${type.fields.map(([key, name]) => field(key, name)).join('')}${sshKey}</div>` : '';
}

function rebuildAccessSelects() {
  const credentialSelect = $('#account-credential');
  const previousCredential = credentialSelect.value;
  const source = $('#account-source').value;
  const kinds = accessSource(source)?.credential_kinds || [];
  credentialSelect.replaceChildren(new Option('选择凭据', ''));
  for (const item of state.access.credentials) {
    if (!kinds.includes(item.kind)) continue;
    const name = credentialDisplayName(item);
    credentialSelect.add(new Option(name === item.alias ? `${name} · ${credentialTypeName(item.kind)}` : name, String(item.id)));
  }
  if ([...credentialSelect.options].some(option => option.value === previousCredential)) credentialSelect.value = previousCredential;
  credentialSelect.required = kinds.length > 0;
  $('#account-credential-row').classList.toggle('hidden', !kinds.length);

  const proxySelect = $('#account-proxy');
  const previousProxy = proxySelect.value;
  proxySelect.replaceChildren(new Option('选择代理', ''));
  for (const item of state.access.proxies) {
    const allowed = !item.providers?.length || item.providers.includes('*') || item.providers.includes(source);
    if (!allowed || item.enabled === false) continue;
    proxySelect.add(new Option(`${item.alias} · ${item.endpoint_hint}`, String(item.id)));
  }
  if ([...proxySelect.options].some(option => option.value === previousProxy)) proxySelect.value = previousProxy;
  $('#account-proxy-row').classList.toggle('hidden', $('#account-proxy-mode').value !== 'fixed');
}

function openPoolForm(kind, item = null, savedCredential = null) {
  showAccessSection(kind);
  $(`#${kind}-form`).classList.remove('hidden');
  $(`#${kind}-error`).textContent = '';
  if (kind === 'proxy') {
    $('#proxy-id').value = item?.id || '';
    $('#proxy-alias').value = item?.alias || '';
    $('#proxy-url').value = '';
    $('#proxy-username').value = '';
    $('#proxy-password').value = '';
    $('#proxy-providers').value = item?.providers?.length ? item.providers.join(',') : '*';
    $('#proxy-priority').value = item?.priority ?? 0;
    $('#proxy-enabled').checked = item?.enabled ?? true;
  } else if (kind === 'credential') {
    $('#credential-id').value = item?.id || '';
    $('#credential-alias').value = item?.alias || '';
    const select = $('#credential-kind');
    const kinds = state.access.credentialForAccount
      ? accessSource($('#account-source').value)?.credential_kinds || []
      : Object.keys(credentialTypes);
    select.replaceChildren(...kinds.map(value => new Option(credentialTypeName(value), value)));
    if (item) select.value = item.kind;
    select.disabled = Boolean(item);
    $('#credential-enabled').checked = item?.enabled ?? true;
    credentialFields();
    if (item?.kind === 'gee') $('#credential-project-id').value = item.project_id || '';
  } else {
    rebuildAccessSources();
    const routes = downloadSources();
    const source = item?.source_id || routes.find(route => savedCredential && route.credential_kinds?.[0] === savedCredential.kind)?.id ||
      routes.find(route => route.credential_kinds?.includes(savedCredential?.kind))?.id || routes[0]?.id || '';
    $('#account-id').value = item?.id || '';
    $('#account-alias').value = item?.alias || '';
    $('#account-source').value = source;
    $('#account-proxy-mode').value = item?.proxy_mode || 'direct';
    $('#account-proxy').value = item?.proxy_id ? String(item.proxy_id) : '';
    $('#account-priority').value = item?.priority ?? 0;
    $('#account-enabled').checked = item?.enabled ?? true;
    rebuildAccessSelects();
    $('#account-credential').value = item?.credential_id ? String(item.credential_id) : savedCredential ? String(savedCredential.id) : '';
    if (item?.proxy_id) $('#account-proxy').value = String(item.proxy_id);
  }
}

function closePoolForm(kind) {
  $(`#${kind}-form`).classList.add('hidden');
  if (kind === 'credential') {
    $('#credential-secret-fields').replaceChildren();
    if (state.access.credentialForAccount) showAccessSection('account');
    state.access.credentialForAccount = false;
  }
  if (kind === 'proxy') {
    $('#proxy-url').value = '';
    $('#proxy-username').value = '';
    $('#proxy-password').value = '';
  }
}

async function saveProxy(event) {
  event.preventDefault();
  const currentId = Number($('#proxy-id').value || 0);
  const alias = $('#proxy-alias').value.trim();
  if (duplicateAlias(state.access.proxies, alias, currentId)) {
    $('#proxy-error').textContent = `代理别名“${alias}”已存在，请编辑已有代理或换一个别名。`;
    return;
  }
  const providers = $('#proxy-providers').value.split(',').map(value => value.trim()).filter(Boolean);
  const username = $('#proxy-username').value;
  const password = $('#proxy-password').value;
  let url = $('#proxy-url').value.trim();
  if (username || password) {
    if (!username || !password) {
      $('#proxy-error').textContent = '用户名和密码需要同时填写。';
      return;
    }
    if (url) {
      $('#proxy-error').textContent = '请使用完整代理 URL，或分别填写用户名和密码，不要同时填写。';
      return;
    }
    const current = state.access.proxies.find(item => item.id === currentId);
    if (!current?.scheme || !current?.endpoint_hint) {
      $('#proxy-error').textContent = '新增代理请填写完整代理 URL。';
      return;
    }
    url = `${current.scheme}://${encodeURIComponent(username)}:${encodeURIComponent(password)}@${current.endpoint_hint}`;
  }
  const payload = {
    alias, url, providers,
    priority: Number($('#proxy-priority').value || 0), enabled: $('#proxy-enabled').checked,
  };
  if (currentId) payload.id = currentId;
  try {
    await json('/api/v1/access/proxies', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)});
    closePoolForm('proxy');
    await loadAccessPools();
  } catch (error) { $('#proxy-error').textContent = error.message; }
}

async function saveAccount(event) {
  event.preventDefault();
  const currentId = Number($('#account-id').value || 0);
  const alias = $('#account-alias').value.trim();
  if (duplicateAlias(state.access.accounts, alias, currentId)) {
    $('#account-error').textContent = '访问配置名称已存在';
    return;
  }
  const credential = $('#account-credential').value;
  const proxy = $('#account-proxy').value;
  const payload = {
    alias, source_id: $('#account-source').value,
    credential_id: credential ? Number(credential) : null,
    proxy_mode: $('#account-proxy-mode').value,
    proxy_id: proxy ? Number(proxy) : null, priority: Number($('#account-priority').value || 0), enabled: $('#account-enabled').checked,
  };
  if (currentId) payload.id = currentId;
  try {
    await json('/api/v1/access/profiles', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)});
    closePoolForm('account');
    await loadAccessPools();
  } catch (error) { $('#account-error').textContent = error.message; }
}

async function saveCredential(event) {
  event.preventDefault();
  const currentId = Number($('#credential-id').value || 0);
  const alias = $('#credential-alias').value.trim();
  const kind = $('#credential-kind').value;
  const type = credentialTypes[kind];
  const error = $('#credential-error');
  const submit = $('#credential-form button[type="submit"]');
  if (submit.disabled) return;
  error.textContent = '';
  if (duplicateAlias(state.access.credentials, alias, currentId)) {
    error.textContent = '凭据名称已存在';
    return;
  }
  const secret = Object.fromEntries((type?.fields || []).map(([key]) => [key, $('#credential-' + key.replaceAll('_', '-')).value])
    .filter(([, value]) => value));
  const prior = state.access.credentials.find(item => item.id === currentId);
  const payload = {alias, kind, secret, enabled: $('#credential-enabled').checked, priority: prior?.priority || 0};
  if (currentId) payload.id = currentId;
  const forAccount = state.access.credentialForAccount;
  const keyInput = kind === 'gee' ? $('#credential-service-account-json') : kind === 'jaxa' ? $('#credential-ssh-private-key') : null;
  const keyFile = keyInput?.files?.[0];
  if (keyInput && ((!currentId && !keyFile) || keyFile?.size === 0 || keyFile?.size > 65536)) {
    error.textContent = kind === 'jaxa' ? '请选择 SSH 私钥，文件大小须在 64 KiB 以内' : '请选择 Google 服务账号 JSON 密钥，文件大小须在 64 KiB 以内';
    keyInput.focus();
    return;
  }
  if (kind === 'jaxa' && Boolean(secret.username?.trim()) !== Boolean(keyFile)) {
    error.textContent = '替换 JAXA 凭据时，请同时填写用户名并上传私钥';
    return;
  }
  if (prior && (Object.keys(secret).length || (kind === 'jaxa' && keyFile)) &&
      state.access.accounts.some(item => item.credential_id === currentId) &&
      !confirm('更新后，已绑定的访问配置将使用新凭据。继续吗？')) return;
  submit.disabled = true;
  try {
    if (kind === 'gee') {
      payload.project_id = $('#credential-project-id').value.trim();
      if (keyFile) secret.service_account_json = await keyFile.text();
    } else if (kind === 'jaxa' && keyFile) {
      secret.ssh_private_key = await keyFile.text();
    }
    const saved = await json('/api/v1/access/credentials', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)});
    closePoolForm('credential');
    await loadAccessPools();
    if (forAccount && saved.credential?.id) $('#account-credential').value = String(saved.credential.id);
  } catch (failure) { error.textContent = failure.message; }
  finally { submit.disabled = false; }
}

function duplicateAlias(items, alias, currentId = 0) {
  const normalized = String(alias || '').trim().toLocaleLowerCase();
  if (!normalized) return false;
  return items.some(item => item.id !== currentId && String(item.alias || '').trim().toLocaleLowerCase() === normalized);
}

async function deletePoolItem(kind, id) {
  const name = {account: '访问配置', credential: '凭据', proxy: '代理'}[kind];
  if (!confirm(`删除这个${name}？`)) return;
  try {
    const resource = kind === 'proxy' ? 'proxies' : `${kind}s`;
    await json(`/api/v1/access/${resource}/${id}`, {method:'DELETE'});
    await loadAccessPools();
  } catch (error) { alert(error.message); }
}

async function logoutPortal() {
  clearCLIKey();
  try {
    await json('/api/v1/auth/logout', {method:'POST'});
    window.location.replace('/login');
  } catch (error) { $('#service-label').textContent = error.message; }
}

async function health() {
  const dot = $('#service-dot');
  const label = $('#service-label');
  try {
    await json('/healthz');
    dot.classList.add('ok');
    label.textContent = '服务正常';
  } catch {
    dot.classList.remove('ok');
    label.textContent = '服务异常';
  }
}

function bind() {
  $('#era5-cds-limits').addEventListener('submit', saveERA5CDSQueueLimit);
  if (!globalThis.CSS?.supports('width', '1cqi')) {
    if (typeof ResizeObserver !== 'undefined') new ResizeObserver(fitYearCalendar).observe($('.calendar-wrap'));
    else window.addEventListener('resize', fitYearCalendar);
  }
  $('.sidebar-toggle').addEventListener('click', () => setSidebar(document.body.classList.contains('sidebar-collapsed'), true));
  document.querySelectorAll('.nav-item').forEach(node => node.addEventListener('click', event => {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    navigateView(node.dataset.view, 'push');
  }));
  window.addEventListener('popstate', () => navigateView(viewFromPath(), 'none'));
  window.addEventListener('pagehide', stopIndexStream);
  window.addEventListener('pageshow', event => {
    if (event.persisted) resumeCalendar();
  });
  sourceEl.addEventListener('change', () => { persistFilters(); loadCatalog(); });
  satelliteEl.addEventListener('change', () => { rebuildFilters('satellite'); persistFilters(); });
  instrumentEl.addEventListener('change', () => { rebuildFilters('instrument'); persistFilters(); });
  levelEl.addEventListener('change', () => { rebuildFilters('level'); persistFilters(); });
  areaEl.addEventListener('change', () => { rebuildFilters('area'); persistFilters(); });
  resolutionEl.addEventListener('change', () => { rebuildFilters('resolution'); persistFilters(); });
  versionEl.addEventListener('change', () => rebuildFilters('version'));
  distributorEl.addEventListener('change', () => { rebuildFilters('distributor'); persistFilters(); });
  productEl.addEventListener('change', updateSelectedProduct);
  yearEl.addEventListener('change', () => changeCalendarYear());
  timezoneEl.addEventListener('change', () => {
    state.displayZone = timezoneEl.value;
    localStorage.setItem('satellite-data-zone', state.displayZone);
    persistFilters();
    closeDetail();
    if (!allCalendarProducts()) renderCalendar(state.mainYear && !yearGrids.has(gridEl));
    if (state.coverage.supported && state.coverage.view === 'day') renderCoverageDay();
    if (state.monitor.payload) renderMonitor();
  });
  $('#reset-filters').addEventListener('click', resetFilters);
  $('#query-month').addEventListener('click', queryMonth);
  $('#clear-calendar').addEventListener('click', () => loadYear(true, true));
  $('#coverage-views').addEventListener('click', event => {
    const button = event.target.closest('[data-coverage-view]');
    if (!button || !state.coverage.supported) return;
    const view = button.dataset.coverageView;
    if (view !== 'day') {
      clearTimeout(state.coverage.poll);
      state.coverage.requestSeq++;
      state.coverage.fileSeq++;
    }
    state.coverage.view = view;
    renderCoverageShell();
    if (view === 'month') loadCoverageMonth();
    if (view === 'day') {
      const year = Number(yearEl.value);
      const today = new Date().toISOString().slice(0, 10);
      const day = state.coverage.day && state.coverage.day.startsWith(String(year))
        ? state.coverage.day : today.startsWith(String(year)) && Number(today.slice(5, 7)) === Number(monthEl.value) + 1
          ? today : `${year}-${String(Number(monthEl.value) + 1).padStart(2, '0')}-01`;
      openCoverageDay(day);
    }
  });
  $('#coverage-band').addEventListener('change', event => {
    state.coverage.band = Number(event.target.value);
    renderCalendar();
    if (state.coverage.view === 'month') loadCoverageMonth();
    if (state.coverage.view === 'day') { $('#coverage-files').replaceChildren(); renderCoverageDay(); }
  });
  $('#coverage-times').addEventListener('click', event => {
    const button = event.target.closest('[data-coverage-time]');
    if (!button || !state.coverage.supported) return;
    state.coverage.time = button.dataset.coverageTime;
    renderCoverageShell();
    renderCalendar();
    if (state.coverage.view === 'month') loadCoverageMonth();
    if (state.coverage.view === 'day') { $('#coverage-files').replaceChildren(); renderCoverageDay(); }
  });
  const yearLayout = $('#year-layout');
  const yearCell = event => event.target.closest('[data-day]');
  const cellLayout = cell => cell && yearGrids.get(cell.closest('.year-grid'));
  yearLayout.addEventListener('mouseover', event => {
    const cell = yearCell(event);
    const layout = cellLayout(cell);
    if (layout && !cell.contains(event.relatedTarget)) showTip(event, cell, layout);
  });
  yearLayout.addEventListener('mousemove', event => { if (!tipEl.classList.contains('hidden')) moveTip(event); });
  yearLayout.addEventListener('mouseout', event => { if (!event.relatedTarget?.closest?.('[data-day]')) hideTip(); });
  const openYearCell = event => {
    const cell = yearCell(event);
    const layout = cellLayout(cell);
    if (!layout) return;
    if (event.type === 'keydown') event.preventDefault();
    hideTip();
    layout.open(cell.dataset.day);
  };
  yearLayout.addEventListener('click', openYearCell);
  yearLayout.addEventListener('keydown', event => {
    if (event.key === 'Enter' || event.key === ' ') openYearCell(event);
  });
  $('#month-grid').addEventListener('click', event => {
    const day = event.target.closest('[data-day]')?.dataset.day;
    if (day) openCoverageDay(day);
  });
  $('#coverage-prev-month').addEventListener('click', () => moveCoverageMonth(-1));
  $('#coverage-next-month').addEventListener('click', () => moveCoverageMonth(1));
  $('#coverage-day-picker').addEventListener('change', event => openCoverageDay(event.target.value));
  $('#coverage-hour').addEventListener('change', event => {
    state.coverage.hour = Number(event.target.value);
    $('#coverage-files').replaceChildren();
    renderCoverageDay();
  });
  $('#coverage-matrix').addEventListener('click', event => {
    const cell = event.target.closest('[data-indices]');
    if (!cell) return;
    document.querySelector('#coverage-matrix .selected')?.classList.remove('selected');
    cell.classList.add('selected');
    showCoverageFiles(cell.dataset.indices ? cell.dataset.indices.split(',').map(Number) : [], Number(cell.dataset.band));
  });
  $('#close-detail').addEventListener('click', closeDetail);
  $('#refresh-sources').addEventListener('click', () => loadSources());
  $('#era5-form').addEventListener('submit', submitERA5);
  $('#era5-job-form').addEventListener('submit', event => {
    event.preventDefault();
    refreshERA5();
  });
  $('#era5-vertical').addEventListener('change', setReanalysisLevel);
  $('#era5-levels-all').addEventListener('click', () => {
    for (const option of $('#era5-pressure').options) option.selected = true;
    updateERA5Choices('pressure');
  });
  for (const id of ['#era5-date', '#era5-end']) {
    $(id).addEventListener('input', () => $(id).removeAttribute('aria-invalid'));
  }
  $('#era5-dataset').addEventListener('change', selectERA5Dataset);
  $('#era5-inventory-refresh').addEventListener('click', loadERA5Inventory);
  $('#era5-archive-legacy').addEventListener('toggle', event => { if (event.target.open && !state.era5.inventory) loadERA5Inventory(); });
  $('#era5-variable-search').addEventListener('input', () => updateERA5Choices('variables'));
  $('#era5-variable-search').addEventListener('keydown', event => {
    if (event.key === 'Enter' && !event.isComposing) event.preventDefault();
  });
  for (const [kind, box] of [['variables', 'variable'], ['pressure', 'pressure'], ['time', 'time']]) {
    $('#era5-' + box + '-options').addEventListener('change', event => {
      const option = [...$('#era5-' + kind).options].find(item => item.value === event.target.value);
      if (!option) return;
      option.selected = event.target.checked;
      updateERA5ChoiceCount(kind);
    });
  }
  document.querySelectorAll('[data-era5-toggle]').forEach(node => node.addEventListener('click', () => toggleERA5Choices(node.dataset.era5Toggle)));
  $('#era5-order-year').addEventListener('change', event => {
    const year = event.target.value;
    if (!year) return;
    const monthly = state.era5.selected?.cadence === 'monthly';
    const start = $('#era5-date'), end = $('#era5-end');
    start.value = [year + (monthly ? '-01' : '-01-01'), start.min].sort().at(-1);
    end.value = [year + (monthly ? '-12' : '-12-31'), end.max || '9999'].sort()[0];
  });
  $('#era5-archive-group').addEventListener('click', event => {
    const group = event.target.closest('[data-era5-archive-group]')?.dataset.era5ArchiveGroup;
    if (group) selectERA5ArchiveGroup(group);
  });
  $('#era5-archive-search').addEventListener('input', () => {
    if (!state.era5.dailyProfile?.variables) return;
    const previous = $('#era5-archive-variable').value;
    renderERA5ArchiveVariables();
    if ($('#era5-archive-variable').value !== previous) loadERA5Archive();
  });
  $('#era5-archive-variable').addEventListener('change', event => {
    if (event.target.value === ALL_ERA5_VARIABLES) {
      $('#era5-archive-search').value = '';
      renderERA5ArchiveVariables();
    }
    loadERA5Archive();
  });
  $('#era5-archive-year').addEventListener('change', event => {
    state.era5.archiveYearChoice = event.target.value;
    loadERA5Archive();
  });
  $('#era5-archive-level').addEventListener('change', selectERA5ArchiveLevel);
  $('#era5-archive-days').addEventListener('click', event => {
    const button = event.target.closest('[data-era5-day]');
    if (button) renderERA5ArchiveDay(button.dataset.era5Day);
  });
  $('#era5-archive-days').addEventListener('keydown', event => {
    const day = event.target.dataset.era5Day;
    const delta = {ArrowLeft: -7, ArrowRight: 7, ArrowUp: -1, ArrowDown: 1}[event.key];
    if (!day || !delta || event.altKey || event.ctrlKey || event.metaKey) return;
    const date = new Date(day + 'T00:00:00Z');
    if ((delta === -1 && date.getUTCDay() === 0) || (delta === 1 && date.getUTCDay() === 6)) return;
    date.setUTCDate(date.getUTCDate() + delta);
    const next = $('#era5-archive-days').querySelector(`[data-era5-day="${date.toISOString().slice(0,10)}"]`);
    if (!next) return;
    event.preventDefault();
    event.target.tabIndex = -1;
    next.tabIndex = 0;
    next.focus();
  });
  $('#era5-archive-detail').addEventListener('click', event => {
    const variable = event.target.closest('[data-era5-archive-variable]');
    if (variable) {
      renderERA5ArchiveVariables(variable.dataset.era5ArchiveVariable);
      $('#era5-archive-variable').focus();
      loadERA5Archive(variable.dataset.era5Day);
    }
    const extend = event.target.closest('[data-era5-extend]');
    if (extend) extendERA5ArchiveDay(extend.dataset.era5Extend);
  });
  $('#era5-queue').addEventListener('click', event => {
    const button = event.target.closest('[data-era5-order]');
    if (button) openERA5Order(button.dataset.era5Order, button.querySelector('.era5-queue-stage')?.textContent);
  });
  $('#era5-order-link').addEventListener('click', () => {
    state.era5.orderPage = 1;
    selectERA5Tab('monitor');
    $('#era5-tab-monitor').focus();
  });
  $('#reanalysis-page-prev').addEventListener('click', () => changeReanalysisOrderPage(state.era5.orderPage - 1));
  $('#reanalysis-page-next').addEventListener('click', () => changeReanalysisOrderPage(state.era5.orderPage + 1));
  const era5Tabs = [...document.querySelectorAll('[data-era5-tab]')];
  era5Tabs.forEach((node, index) => {
    node.addEventListener('click', () => selectERA5Tab(node.dataset.era5Tab));
    node.addEventListener('keydown', event => {
      if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
      event.preventDefault();
      const next = event.key === 'Home' ? 0 : event.key === 'End' ? era5Tabs.length - 1 :
        (index + (event.key === 'ArrowLeft' ? -1 : 1) + era5Tabs.length) % era5Tabs.length;
      selectERA5Tab(era5Tabs[next].dataset.era5Tab);
      era5Tabs[next].focus();
    });
  });
  document.querySelectorAll('[data-catalog-tab]').forEach(node => node.addEventListener('click', () => {
    const sources = node.dataset.catalogTab === 'sources';
    $('#catalog-products-panel').classList.toggle('hidden', sources);
    $('#catalog-sources-panel').classList.toggle('hidden', !sources);
    $('.catalog-search').classList.toggle('hidden', sources);
    $('#refresh-sources').classList.toggle('hidden', !sources);
    document.querySelectorAll('[data-catalog-tab]').forEach(tab => { tab.classList.toggle('active', tab === node); tab.setAttribute('aria-selected', String(tab === node)); });
  }));
  $('#refresh-monitor').addEventListener('click', () => loadMonitor(true));
  $('#refresh-downloads').addEventListener('click', () => {
    initializeDownloadSubmit();
    loadDownloads(true, true);
  });
  $('#download-page-prev').addEventListener('click', () => changeDownloadPage(-1));
  $('#download-page-next').addEventListener('click', () => changeDownloadPage(1));
  $('#download-load-more')?.addEventListener('click', loadMoreDownloadTasks);
  $('#download-timezone').addEventListener('change', event => setDownloadTimezone(event.target.value));
  $('#download-monitor-timezone').addEventListener('change', event => setDownloadMonitorTimezone(event.target.value));
  $('#download-monitor-provider').addEventListener('change', event => {
    state.downloads.history.selected = event.target.value;
    localStorage.setItem('satellite-data-download-provider', event.target.value);
    state.downloads.history.chartKey = '';
    loadDownloads(true);
  });
  $('#download-monitor-windows').addEventListener('click', event => {
    const button = event.target.closest('[data-download-window]');
    if (!button) return;
    state.downloads.history.window = button.dataset.downloadWindow;
    state.downloads.history.payload = null;
    state.downloads.history.loadedAt = 0;
    state.downloads.history.cursor = '';
    localStorage.setItem('satellite-data-download-window', button.dataset.downloadWindow);
    state.downloads.history.chartKey = '';
    loadDownloads(true, true);
  });
  $('#dl-timezone').addEventListener('change', event => setDownloadTimezone(event.target.value));
  $('#dl-guide').addEventListener('click', event => {
    const step = event.target.closest('[data-guide]')?.dataset.guide;
    if (step === '0') $('#dl-search').focus();
    if (step === '1') {
      const custom = selectedDownloadProducts().find(p => {
        const settings = downloadSettings(p);
        if (!settings.customTime) return false;
        try { downloadProductInterval(p,settings); return false; } catch { return true; }
      });
      const editor = custom && [...document.querySelectorAll('[data-download-options]')].find(n => n.dataset.downloadOptions === custom.product_key);
      if (editor) {
        editor.open = true;
        editor.querySelector('summary').focus();
      } else ($('#dl-start').value && !$('#dl-end').value ? $('#dl-end') : $('#dl-start')).focus();
    }
    if (step === '2') $('#dl-submit').click();
  });
  $('#download-submit-form').addEventListener('click', event => {
    const sw = event.target.closest('[data-maap-switch]');
    if (sw) {
      const targetMode = sw.dataset.maapSwitch;
      const key = sw.dataset.maapSwitchKey;
      if (targetMode === 'latest') setMAAPProductBaseline(key, {mode: 'latest'});
      else if (targetMode === 'uniform') openMAAPPicker({dataset: {maapKey: key}}, 'uniform');
      return;
    }
    const retry = event.target.closest('[data-maap-retry]');
    if (retry) {
      const key = retry.dataset.maapRetry;
      discardMAAPPreview(key);
      syncMAAPPreviews(new Set([key]));
      updateMAAPCardInPlace(key);
      return;
    }
    const batch = event.target.closest('[data-maap-batch]');
    if (batch) {
      openMAAPPicker(batch);
      return;
    }
    const trigger = event.target.closest('[data-maap-key]');
    if (trigger) openMAAPPicker(trigger);
  });
  $('#dl-filters').addEventListener('change', event => {
    const id = event.target.dataset.downloadFilter;
    if (!dlStages.some(([field]) => field === id)) return;
    if (id === 'processing_version') {
      changeDownloadVersion(event.target.value);
      return;
    }
    if (id === 'distributor') {
      changeDownloadDistributor(event.target.value);
      return;
    }
    const selected = state.downloads.filters[id] || new Set();
    if (event.target.checked) selected.add(event.target.value); else selected.delete(event.target.value);
    state.downloads.filters[id] = selected;
    refreshDownloadFilters();
  });
  $('#dl-filters').addEventListener('click', event => {
    const summary = event.target.closest('.download-filter>summary');
    if (summary) closeDownloadFilters(summary.parentElement);
    const button = event.target.closest('[data-download-filter-clear]');
    if (!button) return;
    if (button.dataset.downloadFilterClear === 'distributor') {
      changeDownloadDistributor('');
      return;
    }
    state.downloads.filters[button.dataset.downloadFilterClear] = new Set();
    refreshDownloadFilters();
  });
  window.addEventListener('click', event => {
    if (!event.target.closest('.download-filter')) closeDownloadFilters();
  });
  window.addEventListener('keydown', event => {
    if (event.key === 'Escape') closeDownloadFilters();
  });
  $('#dl-search').addEventListener('input', renderDownloadSelection);
  $('#dl-reset-filters').addEventListener('click', () => {
    state.downloads.filters = {};
    $('#dl-search').value = '';
    refreshDownloadFilters();
  });
  $('#dl-product-results').addEventListener('change', event => {
    const key = event.target.dataset.downloadProduct;
    if (key) selectDownloadProduct(key, event.target.checked);
  });
  $('#dl-selected-products').addEventListener('click', event => {
    const button = event.target.closest('[data-download-remove]');
    if (button) selectDownloadProduct(button.dataset.downloadRemove, false);
    const add = event.target.closest('[data-download-time-add]'), remove = event.target.closest('[data-download-time-remove]');
    if (add) changeDownloadTimeSelection(add.dataset.downloadTimeAdd, add.closest('.download-time-picker').querySelector('[data-download-slot]').value);
    if (remove) changeDownloadTimeSelection(remove.dataset.downloadTimeRemove, remove.dataset.time, true);
    const load = event.target.closest('[data-granule-load]'), clear = event.target.closest('[data-granule-clear]');
    if (load) { const panel=load.closest('.download-granules'); loadDownloadGranules(load.dataset.granuleLoad, panel.querySelector('[data-granule-date]').value, panel.querySelector('[data-granule-time]')?.value || ''); }
    const cancel = event.target.closest('[data-granule-cancel]');
    if (cancel) {
      const key=cancel.dataset.granuleCancel; downloadGranuleRequests.get(key)?.abort(); downloadGranuleRequests.delete(key);
      const picker=state.downloads.productOptions[key]?.granules;
      if (picker) { picker.loading=false; picker.status='查询已取消' + (picker.selected?.length ? '，已选场景来自先前查询' : ''); }
      renderDownloadSelection();
    }
    if (clear) {
      const saved = state.downloads.productOptions[clear.dataset.granuleClear];
      if (saved?.granules) { saved.granules.selected = []; saved.granules.status = '未选择场景'; }
      renderDownloadSelection();
    }
  });
  $('#dl-selected-products').addEventListener('change', event => {
    const gapSkipKey = event.target.dataset.maapGapSkip;
    if (gapSkipKey) {
      setMAAPGapSkip(gapSkipKey, event.target.checked);
      return;
    }
    const field = event.target.dataset.optionField;
    const editor = event.target.closest('[data-download-options]');
    if (field && editor) changeDownloadProductOption(editor.dataset.downloadOptions, field, event.target.value, event.target.checked);
    if (editor && event.target.matches('[data-granule-index]')) {
      const saved = state.downloads.productOptions[editor.dataset.downloadOptions], picker = saved?.granules;
      const item = picker?.items?.[Number(event.target.dataset.granuleIndex)];
      if (!item) return;
      const selected = (picker.selected || []).filter(value => value.id !== item.id);
      if (event.target.checked) selected.push(item);
      picker.selected = selected; picker.status = selected.length ? '已选 ' + selected.length + ' 个场景' : '未选择场景';
      event.target.closest('.download-granules').querySelector('[role="status"]').textContent = picker.status;
      const product = state.downloads.catalog.find(p => p.product_key === editor.dataset.downloadOptions);
      const replacement = document.createElement('div'); replacement.innerHTML = downloadProductOptions(product);
      editor.querySelector('.download-options-summary').textContent = replacement.querySelector('.download-options-summary').textContent;
    }
    if (editor && event.target.matches('[data-granule-date], [data-granule-time]')) {
      downloadGranuleRequests.get(editor.dataset.downloadOptions)?.abort();
      downloadGranuleRequests.delete(editor.dataset.downloadOptions);
      const saved = state.downloads.productOptions[editor.dataset.downloadOptions];
      if (saved?.granules) { saved.granules[event.target.matches('[data-granule-date]') ? 'date' : 'time'] = event.target.value; saved.granules.items = []; saved.granules.loading = false; saved.granules.status = saved.granules.selected?.length ? '已选场景来自先前查询' : ''; renderDownloadSelection(); }
    }
  });
  $('#dl-shared-options').addEventListener('change', event => {
    const field = event.target.dataset.sharedOption;
    if (field) changeSharedDownloadOption(field,event.target.value);
  });
  $('#dl-shared-options').addEventListener('click', event => {
    const add = event.target.closest('[data-download-time-add]'), remove = event.target.closest('[data-download-time-remove]');
    if (add) changeDownloadTimeSelection('', add.closest('.download-time-picker').querySelector('[data-download-slot]').value, false, true);
    if (remove) changeDownloadTimeSelection('', remove.dataset.time, true, true);
  });
  for (const id of ['dl-selected-products','dl-shared-options']) $('#' + id).addEventListener('keydown', event => {
    if (event.key !== 'Enter' || !event.target.matches('[data-download-slot]')) return;
    event.preventDefault();
    event.target.closest('.download-time-picker').querySelector('[data-download-time-add]').click();
  });
  $('#dl-select-results').addEventListener('change', event => selectDownloadResults(event.target.checked));
  $('#dl-clear-selection').addEventListener('click', () => {
    for (const controller of downloadGranuleRequests.values()) controller.abort();
    downloadGranuleRequests.clear();
    clearAllMAAPPreviews();
    state.downloads.selectedProducts.clear();
    state.downloads.productOptions = {};
    renderDownloadSelection();
  });
  for (const id of ['dl-start','dl-end']) $('#' + id).addEventListener('change', () => {
    discardAllStaleMAAPPreviews();
    renderDownloadSelection();
  });
  $('#download-submit-form').addEventListener('submit', submitDownload);
  $('#dl-confirm-summary').addEventListener('change', event => {
    const key = event.target.dataset?.maapConfirmGapSkip;
    const snapshot = state.downloads.confirmation;
    if (!key || !snapshot) return;
    const opt = snapshot.payload.options[key];
    const entry = snapshot.entries.find(item => item.product.product_key === key);
    if (!opt || !entry?.maapPreview) return;
    if (event.target.checked && entry.maapPreview.baseline_mode === 'stable' && entry.maapPreview.requires_choice && !entry.maapPreview.blocked) {
      opt.baseline_gap_action = 'skip';
    } else {
      delete opt.baseline_gap_action;
    }
    const saved = state.downloads.productOptions[key];
    if (saved && saved.baselinePreview?.signature === entry.maapPreview.signature && saved.baselinePreview?.revision === entry.maapPreview.revision) {
      if (opt.baseline_gap_action === 'skip') {
        saved.baselineGapConfirm = {action: 'skip', signature: entry.maapPreview.signature, revision: entry.maapPreview.revision};
      } else {
        delete saved.baselineGapConfirm;
      }
      updateMAAPCardInPlace(key);
    }
    updateConfirmSubmitState(snapshot);
  });
  $('#dl-confirm-submit').addEventListener('click', confirmDownloadSubmission);
  $('#dl-confirm-cancel').addEventListener('click', closeDownloadConfirmation);
  $('#dl-confirm-close').addEventListener('click', closeDownloadConfirmation);
  $('#download-confirm').addEventListener('close', () => {
    if (!$('#download-confirm').open) clearDownloadConfirmation();
  });
  $('#download-confirm').addEventListener('cancel', event => {
    event.preventDefault();
    closeDownloadConfirmation();
  });
  $('#download-confirm').addEventListener('click', event => {
    const dialog = event.currentTarget;
    if (event.target !== dialog || typeof dialog.getBoundingClientRect !== 'function') return;
    const rect = dialog.getBoundingClientRect();
    if (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom) {
      closeDownloadConfirmation();
    }
  });
  if (typeof HTMLElement === 'undefined' || !('popover' in HTMLElement.prototype)) {
    for (const trigger of document.querySelectorAll?.('[popovertarget]') || []) {
      trigger.addEventListener('click', () => {
        const panel = document.getElementById(trigger.getAttribute('popovertarget'));
        if (panel) panel.classList.toggle('popover-open-fallback');
      });
    }
  }
  if (typeof document?.addEventListener === 'function') {
    document.addEventListener('visibilitychange', () => {
      if (document.hidden) {
        stopIndexStream();
        stopDownloadsStreams();
        stopMonitorStream();
        stopAccessEgressStream();
        setLiveBadge('downloads-live-pill', 'downloads-live-text', 'paused', '已暂停');
        setLiveBadge('monitor-live-pill', 'monitor-live-text', 'paused', '已暂停');
        return;
      }
      resumeCalendar();
      if ($('#downloads-view')?.classList.contains('active')) loadDownloads(true);
      if ($('#monitor-view')?.classList.contains('active')) { ensureMonitorStream(true); loadMonitor(true); }
      if ($('#access-view')?.classList.contains('active') && state.access.section === 'egress') ensureAccessEgressStream();
    });
  }
  $('#monitor-window-tabs').addEventListener('click', event => {
    const button = event.target.closest('[data-monitor-window]');
    if (!button) return;
    state.monitor.window = button.dataset.monitorWindow;
    state.monitor.payload = null;
    state.monitor.cursor = '';
    localStorage.setItem('satellite-data-monitor-window', state.monitor.window);
    ensureMonitorStream(true);
    loadMonitor(true);
  });
  $('#monitor-links').addEventListener('click', event => {
    const card = event.target.closest('[data-monitor-source]');
    if (!card) return;
    state.monitor.selected = card.dataset.monitorSource;
    localStorage.setItem('satellite-data-monitor-source', state.monitor.selected);
    renderMonitor();
  });
  $('#portal-logout').addEventListener('click', logoutPortal);
  $('#refresh-cli-keys').addEventListener('click', () => { clearCLIKey(); loadCLIKeys().catch(error => { $('#cli-key-error').textContent = error.message; }); });
  $('#cli-key-form').addEventListener('submit', createCLIKey);
  $('#cli-key-list').addEventListener('click', revokeCLIKey);
  $('#cli-key-copy').addEventListener('click', copyCLIKey);
  $('#cli-key-dismiss').addEventListener('click', clearCLIKey);
  $('#refresh-access').addEventListener('click', loadAccess);
  $('#download-egress-source')?.addEventListener('change', renderAccessEgress);
  document.querySelectorAll('[data-access-section]').forEach(node => node.addEventListener('click', () => showAccessSection(node.dataset.accessSection)));
  document.querySelectorAll('[data-pool-new]').forEach(node => node.addEventListener('click', () => openPoolForm(node.dataset.poolNew)));
  document.querySelectorAll('[data-form-cancel]').forEach(node => node.addEventListener('click', () => closePoolForm(node.dataset.formCancel)));
  $('#account-source').addEventListener('change', rebuildAccessSelects);
  $('#credential-kind').addEventListener('change', credentialFields);
  $('#account-new-credential').addEventListener('click', () => {
    state.access.credentialForAccount = true;
    openPoolForm('credential');
  });
  $('#account-proxy-mode').addEventListener('change', () => $('#account-proxy-row').classList.toggle('hidden', $('#account-proxy-mode').value !== 'fixed'));
  $('#proxy-form').addEventListener('submit', saveProxy);
  $('#account-form').addEventListener('submit', saveAccount);
  $('#credential-form').addEventListener('submit', saveCredential);
  $('#proxy-list').addEventListener('click', event => {
    const edit = event.target.closest('[data-edit-proxy]');
    const remove = event.target.closest('[data-delete-proxy]');
    if (edit) openPoolForm('proxy', state.access.proxies.find(item => item.id === Number(edit.dataset.editProxy)));
    if (remove) deletePoolItem('proxy', Number(remove.dataset.deleteProxy));
  });
  $('#account-list').addEventListener('click', event => {
    const edit = event.target.closest('[data-edit-account]');
    const remove = event.target.closest('[data-delete-account]');
    if (edit) openPoolForm('account', state.access.accounts.find(item => item.id === Number(edit.dataset.editAccount)));
    if (remove) deletePoolItem('account', Number(remove.dataset.deleteAccount));
  });
  $('#credential-list').addEventListener('click', event => {
    const bind = event.target.closest('[data-bind-credential]');
    const check = event.target.closest('[data-check-gee-credential]');
    const edit = event.target.closest('[data-edit-credential]');
    const discard = event.target.closest('[data-delete-credential]');
    if (bind) openPoolForm('account', null, state.access.credentials.find(item => item.id === Number(bind.dataset.bindCredential)));
    if (check) void checkGEECredential(check);
    if (edit) openPoolForm('credential', state.access.credentials.find(item => item.id === Number(edit.dataset.editCredential)));
    if (discard) deletePoolItem('credential', Number(discard.dataset.deleteCredential));
  });
  $('#satellite-timeline-rows').addEventListener('click', event => {
    const row = event.target.closest('[data-satellite]');
    if (!row || ![...satelliteEl.options].some(option => option.value === row.dataset.satellite)) return;
    satelliteEl.value = row.dataset.satellite;
    rebuildFilters('satellite');
    persistFilters();
  });
}

async function boot() {
  const initialView = viewFromPath();
  setView(initialView);
  const sessionPromise = json('/api/v1/auth/session');
  setSidebar(localStorage.getItem(SIDEBAR_KEY) === '1');
  const saved = readFilters();
  if (saved.timezone === 'UTC' || saved.timezone === 'BJT') state.displayZone = saved.timezone;
  timezoneEl.value = state.displayZone;
  syncDownloadTimezones();
  fillYears();
  fillMonths();
  fitYearCalendar();
  bind();
  window.setInterval(refreshVisibleYearCapacity, 30000);
  // The health indicator is not a prerequisite for drawing the calendar.
  // Waiting for /healthz used to delay navigation even when year data was ready.
  void health();
  const sourcesPromise = loadSources().catch(error => {
    $('#product-title').textContent = '产品目录读取失败';
    $('#product-meta').textContent = error.message;
  });
  const session = await sessionPromise;
  state.access.user = session.user;
  $('#portal-user').textContent = session.user.username;
  document.querySelectorAll('[data-admin-only]').forEach(node => node.classList.toggle('hidden', session.user.role !== 'admin'));
  await sourcesPromise;
  if (initialView !== 'calendar-view' && viewFromPath() === initialView) loadViewContent(initialView);
}

boot();
