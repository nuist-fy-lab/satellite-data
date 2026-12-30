import assert from 'node:assert/strict';
import {mkdir, open, readFile, writeFile} from 'node:fs/promises';
import {createServer} from 'node:http';
import {createRequire} from 'node:module';

const require = createRequire(import.meta.url);
const {Builder, By, Key} = require('selenium-webdriver');
const firefox = require('selenium-webdriver/firefox');
const app = (await readFile(new URL('./static/app.js', import.meta.url), 'utf8')).replace(/\nboot\(\);\s*$/, '\n');
// Synthetic data exercises the real renderers without accounts or upstream APIs.
const fixture = `
window.downloadFamilyFixture = function() {
  const item = {source_id:'calipso',satellite:'CALIPSO',instrument:'CALIPSO',level:'L2',area_type:'SWATH',time_profile:{kind:'observation'}};
  const code = 'CER_CCCM_Aqua-FM3-MODIS-CAL-CS';
  const name = 'CERES A-Train Integrated CALIPSO, CloudSat, CERES, and MODIS (CCCM) Merged';
  state.downloads.catalog = [
    {...item,product_key:'calipso:single',data_type:'CAL_LID_L2',version:'5.0',display_name:'CALIPSO lidar cloud profiles'},
    {...item,product_key:'calipso:d1',data_type:code,version:'RelD1',display_name:name+' Release D1',version_alternatives:[{product_key:'calipso:d2'}]},
    {...item,product_key:'calipso:d2',data_type:code,version:'RelD2',display_name:name+' Release D2',version_alternatives:[{product_key:'calipso:d1'}]},
  ];
  state.downloads.selectedProducts = new Set();
  renderDownloadSelection();
};
window.styleFixture = async function(view, mode, wide) {
  state.downloads.catalogReady = true;
  state.downloads.catalog = [
    {product_key:'goes18:ABI-L1b-RadF',source_id:'goes18',satellite:'GOES-18',instrument:'ABI',level:'L1B',data_type:'ABI-L1b-RadF',version:'',display_name:'Full disk radiance with the complete official product name visible below metadata tags',area_type:'DISK',resolution:'0.5 / 1 / 2 km',time_profile:{kind:'scan',label:'扫描时次',semantic_label:'扫描时间',cadence_minutes:10,selection_minutes:5},bands:[{number:2,wavelength:'0.64 µm',resolution:'0.5 km'}]},
    {product_key:'modis:terra',source_id:'modis',satellite:'Terra',instrument:'MODIS',level:'L2',data_type:'MOD06_L2',display_name:'Cloud properties',time_profile:{kind:'observation',semantic:'observation',semantic_label:'沿轨观测'},area_type:'SWATH',resolution:'1 km',bands:[]},
    {product_key:'modis:aqua',source_id:'modis',satellite:'Aqua',instrument:'MODIS',level:'L2',data_type:'MYD06_L2',display_name:'Cloud properties',time_profile:{kind:'observation',semantic:'observation',semantic_label:'沿轨观测'},area_type:'SWATH',resolution:'1 km',bands:[]}
  ];
  state.downloads.selectedProducts = new Set(['goes18:ABI-L1b-RadF','modis:aqua']);
  stopIndexStream(); state.satelliteYears.clear();
  $('#satellite-year-calendars').replaceChildren();
  setView(view);
  setSidebar(wide);
  const bands = Array.from({length:16}, (_, i) => i + 1);
  const product = {id:'goes18:ABI-L1b-RadF',source_id:'goes18',product:'ABI-L1b-RadF',satellite:'GOES-18',cadence:'10m',metadata:{}};
  state.selected = product;
  state.collections = [product];
  $('#product-title').textContent = 'GOES-18 · ABI-L1b-RadF';
  $('#product-meta').textContent = 'ABI · L1b · Full disk · UTC';
  state.access.user = {username:'operator', role:'admin'};
  $('#portal-user').textContent = 'operator';
  $('#service-label').textContent = '服务正常';
  $('#service-dot').classList.add('ok');
  for (const node of document.querySelectorAll('select')) {
    if (!node.options.length && node.id !== 'coverage-hour') node.add(new Option('全部', 'all'));
  }
  yearEl.replaceChildren(new Option('2023','2023'));
  monthEl.value = '5'; // Hidden month-view state; no homepage month filter.
  sourceEl.replaceChildren(new Option('GOES-18','goes18'));
  satelliteEl.replaceChildren(new Option('GOES-18','GOES-18'));
  instrumentEl.replaceChildren(new Option('ABI','ABI'));
  levelEl.replaceChildren(new Option('L1b','L1b'));
  fillMetadataSelect(areaEl,state.collections,'area_type');
  fillMetadataSelect(resolutionEl,state.collections,'resolution');
  fillMetadataSelect(versionEl,state.collections,'version');
  productEl.replaceChildren(new Option('ABI-L1b-RadF','goes18:ABI-L1b-RadF'));
  const totals = bands.map(band => [band,144,band===6?24:0,24,band===6?24:0,0,0,0,0,0,0]);
  const hours = Array.from({length:24}, (_, hour) => [hour,16,1,0,0,0]);
  const coverage = state.coverage;
  Object.assign(coverage,{supported:true,bands,view:mode,time:'all',band:0,day:'2023-06-14',hour:-1});
  coverage.yearDays = new Map(Array.from({length:30}, (_, i) => ['2023-06-'+String(i+1).padStart(2,'0'),[151+i,'missing',2304,24,384,24,0,2280,0,0,false,'',totals,2,'grid']]));
  coverage.month = {days:Array.from({length:30}, (_, i) => [i+1,2,false,'grid',totals,hours])};
  const times = Array.from({length:144}, (_, i) => ['2023-06-14T'+String(Math.floor(i/6)).padStart(2,'0')+':'+String(i%6*10).padStart(2,'0')+':21Z',i*10]);
  const cells = times.flatMap((_, i) => bands.map(band => [i,band,1,band===6 && i%6===0?1:0,0,0]));
  coverage.dayData = {mode:'grid',cadence:10,official_state:2,indexing:false,times,cells};
  coverage.cells = new Map(cells.map(cell => [cell[0]+':'+cell[1],cell]));
  renderSatelliteTimelines(); renderCoverageShell(); renderCoverageYear(); renderCoverageMonth(); renderCoverageDay();
  state.sources = [
    {id:'goes18',name:'GOES-18',access:{id:'goes',name:'GOES',catalog:'NOAA NODD · GCS',downloads:[
      {name:'NOAA NODD · GCS',host:'storage.googleapis.com'},
    ]}},
    {id:'modis',name:'MODIS',access:{id:'modis',name:'MODIS',catalog:'NASA CMR · LAADS',credential_kinds:['laads','earthdata'],downloads:[
      {name:'LAADS 原生归档',host:'ladsweb.modaps.eosdis.nasa.gov',credential_kind:'laads'},
      {name:'LAADS Earthdata Cloud',host:'data.laadsdaac.earthdatacloud.nasa.gov',credential_kind:'earthdata'},
    ]}},
    {id:'era5',name:'ERA5 / ERA5-Land',access:{id:'era5',name:'ERA5 / ERA5-Land',catalog:'Copernicus CDS · STAC',credential_kinds:['cds'],downloads:[
      {name:'Copernicus CDS · 按需生成',host:'cds.climate.copernicus.eu',credential_kind:'cds'},
    ]}},
  ];
  renderSources();
  state.access.credentials = [{id:1,alias:'ERA5 primary',kind:'cds',state:'ready',enabled:true}];
  state.access.accounts = [{id:1,alias:'ERA5 primary',source_id:'era5',credential_id:1,proxy_mode:'direct',state:'ready',enabled:true}];
  state.access.proxies = [{id:1,alias:'US West',scheme:'socks5',endpoint_hint:'proxy.example:1080',providers:['era5','mtg'],state:'ready',enabled:true}];
  renderAccountList(); renderCredentialList(); renderProxyList(); rebuildAccessSources(); rebuildAccessSelects();
  const points = Array.from({length:24}, (_, i) => ({at:new Date(Date.now()-(23-i)*150000).toISOString(),latency_ms:170+i%5*10,jitter_ms:4+i%3,loss_pct:0}));
  state.monitor.payload = {origin:'服务节点',links:['GOES-18','EarthCARE','ERA5','MTG'].map((name,i) => ({name,source_id:['goes18','earthcare','era5','mtg'][i],target:['noaa-goes18.s3.amazonaws.com','earthcare.example','cds.climate.copernicus.eu','api.eumetsat.int'][i],port:443,latest:points.at(-1),points}))};
  renderMonitor();
  state.downloads.displayZone = 'UTC';
  state.downloads.history.displayZone = 'BJT';
  state.downloads.history.chartKey = '';
  state.downloads.tasks = [{id:20,state:'done',products:1,files_done:720,assets_queued:720,created_at:'2026-10-30T00:00:00Z',downloads:[{
    id:1,collection_id:'goes18:ABI-L1b-RadF',satellite:'GOES-18',product_code:'ABI-L1b-RadF',product_name:'Full disk radiance',state:'done',files_done:720,assets_queued:720,
    start:'2026-12-31T20:00:00Z',end:'2027-01-01T02:00:00Z',selection:{band:6,times:['00:00','12:00']}}]}];
  const transferPoints = Array.from({length:24}, (_, i) => ({sampled_at:new Date(Date.now()-(23-i)*150000).toISOString(),bytes_per_second:1048576,active_transfers:2,adaptive_concurrency:4}));
  state.downloads.providers = [
    {source_id:'goes',enabled:true,bytes_per_second:1048576,active_transfers:2,adaptive_concurrency:4,states:{done:720}},
    {source_id:'earthcare',enabled:true,bytes_per_second:0,active_transfers:0,adaptive_concurrency:22,
     verify_concurrency:10,archive_check_bytes_per_second:2097152,states:{archive_check:3656,archive_checking:14,archive_review:1,done:123456789}},
  ];
  state.downloads.history.payload = {window:'1h',generated_at:new Date().toISOString(),bucket_seconds:15,
    providers:[{source_id:'goes',latest:transferPoints.at(-1),points:transferPoints}]};
  syncDownloadTimezones();
  renderDownloadTasks(state.downloads.tasks);
  refreshDownloadFilters();
  $('#dl-start').value='2026-12-31';$('#dl-end').value='2027-01-02';renderDownloadSelection();
  renderDownloadProviders(state.downloads.providers, true);
  if (mode === 'form') openPoolForm('account', state.access.accounts[0]);
  if (view === 'era5-view') {
    const download=mode==='download';
    const monitor=mode==='monitor';
    document.querySelectorAll('[data-era5-tab]').forEach(node=>{node.classList.toggle('active',node.dataset.era5Tab===mode);node.setAttribute('aria-selected',String(node.classList.contains('active')));});
    $('#era5-panel').classList.toggle('hidden',!download);
    $('#era5-inventory-panel').classList.toggle('hidden',mode!=='inventory');
    $('#era5-monitor-panel').classList.toggle('hidden',!monitor);
    const field = {id:'temperature', code:'T', label:'温度', pressure:true};
    state.era5.dailyProfile = {variables:[field], levels:[500,850]};
    $('#era5-dataset').replaceChildren(new Option('ERA5 等压层','era5:reanalysis-era5-pressure-levels'));
    $('#era5-pressure').replaceChildren(new Option('500','500'),new Option('850','850'));
    $('#era5-pressure-field').classList.remove('hidden');
    $('#era5-status').textContent='';
    $('#era5-date').value='2024-01-01';
    $('#era5-end').value='2024-12-31';
    $('#era5-variables').replaceChildren(new Option('温度','temperature'));
    $('#era5-time').replaceChildren(...Array.from({length:24},(_,hour)=>new Option(hour, String(hour).padStart(2,'0')+':00')));
    for (const kind of ['variables','pressure','time']) {
      for (const option of $('#era5-'+kind).options) option.selected = true;
      updateERA5Choices(kind);
    }
    $('#era5-order-year').replaceChildren(new Option('2024','2024'));
    if (mode === 'inventory') {
      state.era5.dailyProfile = null;
      $('#era5-archive-variable').replaceChildren();
      $('#era5-archive-year').replaceChildren();
      $('#era5-archive-level').replaceChildren();
      window.era5ArchiveRequests = [];
      await loadERA5Archive();
    }
    if (monitor) {
      renderERA5Activity({
        gee:[{order_id:100,variable:'BLH',day:'2024-01-01',stage:'downloading',hours:24,received:12,active:4,bytes:21600000,started_at:new Date(Date.now()-10000).toISOString()}],
        pipeline:{gee_in_flight:2,gee_limit:64,cds_in_flight:2,cds_limit:64,cds_waiting:1,dedup:1,gee:1,submit:0,preparing:1,ready:0,transfer:1,downloading:1,archiving:0},
        cds:{enabled:true,active_transfers:2,bytes_per_second:1048576,states:{queued:1,verifying:1}},
        ads:{enabled:true,active_transfers:0,bytes_per_second:0,states:{}},page:1,pages:2,
        orders:[{id:100,stage:'discovering',variables:['boundary_layer_height'],cursor:'2024-01-01T00:00:00Z',daily:true},
          {id:101,stage:'upstream_queued',variables:['temperature'],cursor:'2024-01-01T00:00:00Z',daily:true},
          {id:102,collection:'cams:cams-global-reanalysis-eac4',stage:'upstream_queued',variables:['ozone'],
            start:'2024-01-01T00:00:00Z',end:'2024-01-02T00:00:00Z'}],
      });
    }
  }
  if (view === 'catalog-view') {
    const sources=mode==='sources';
    $('#catalog-products-panel').classList.toggle('hidden',sources);
    $('#catalog-sources-panel').classList.toggle('hidden',!sources);
    $('.catalog-search').classList.toggle('hidden',sources);
    $('#refresh-sources').classList.toggle('hidden',!sources);
  }
  // The sidebar animates for 180ms; measure only after its layout settles.
  await new Promise(resolve=>setTimeout(resolve,250));
};
window.downloadConfirmationFixture = async function(open) {
  if (!open) {closeDownloadConfirmation(); return {open:$('#download-confirm').open};}
  await submitDownload({preventDefault(){}});
  const dialog=$('#download-confirm'),box=dialog.getBoundingClientRect();
  return {open:dialog.open,content:$('#dl-confirm-summary').textContent,estimate:$('#dl-confirm-estimate').textContent,
    ready:!$('#dl-confirm-submit').disabled,left:box.left,right:box.right,
    width:innerWidth,scroll:dialog.scrollWidth,client:dialog.clientWidth};
};
window.downloadTemporalFixture = function() {
  for (const kind of ['observation','orbit','daily','composite','monthly','annual']) {
    const key='modis:'+kind;
    state.downloads.catalog.push({product_key:key,source_id:'modis',satellite:'Terra',instrument:'MODIS',data_type:kind,version:'61',display_name:'Temporal product '+kind,time_profile:{kind,label:kind},bands:[]});
    state.downloads.selectedProducts.add(key);
    state.downloads.productOptions[key]={...downloadSettings(state.downloads.catalog.at(-1)),customTime:true};
  }
  refreshDownloadFilters();
  for(const editor of document.querySelectorAll('[data-download-options]'))editor.open=true;
  const controls=[...document.querySelectorAll('.download-option-fields input,.download-option-fields select')];
  return {types:controls.map(node=>node.type),
    overflow:controls.filter(node=>node.getBoundingClientRect().right>node.closest('.download-selected-item').getBoundingClientRect().right+1).map(node=>node.type),
    periodClock:!!document.querySelector('[data-download-options="modis:monthly"] [data-option-field="mode"]'),
    monthly:document.querySelector('[data-download-options="modis:monthly"] [data-option-field="start-month"]').type,
    observation:document.querySelector('[data-download-options="modis:observation"] [data-option-field="start"]').type};
};
window.downloadFilterLayoutFixture = function() {
  const original = state.downloads.catalog;
  state.downloads.catalog = [...original, {
    product_key:'goes18:filter-fixture',source_id:'goes18',satellite:'GOES-18',
    instrument:'ABI',level:'L2',data_type:'ABI-L2-FILTER',version:'1.0',
    area_type:'FULL_DISK',resolution:'2 km',
    time_profile:{kind:'observation',semantic:'event',semantic_label:'闪电事件'},
  }];
  try {
    refreshDownloadFilters();
    const grid=document.querySelector('.download-product-filters');
    const extra=grid.querySelector('.dl-extra');
    const visibleFields=()=>[...grid.querySelectorAll('.download-filter-field')].filter(n=>n.offsetWidth && n.offsetHeight);
    const collapsed=!extra.open;
    const initial=visibleFields().length;
    const toggle=extra.querySelector('summary');
    toggle.click();
    const columns=getComputedStyle(grid).gridTemplateColumns.split(' ').length;
    const fields=visibleFields();
    const rows=new Map();
    fields.forEach(field=>{
      const rect=field.getBoundingClientRect();
      const key=Math.round(rect.top);
      if(!rows.has(key))rows.set(key,[]);
      rows.get(key).push({width:rect.width,left:rect.left});
    });
    const expanded=extra.open;
    toggle.click();
    return {initial,collapsed,expanded,closedAgain:!extra.open && visibleFields().length===initial,
      width:grid.getBoundingClientRect().width,columns,count:fields.length,
      rows:[...rows.values()].map(items=>({count:items.length,
        equal:items.every(item=>Math.abs(item.width-items[0].width)<1)})),
      labels:fields.map(field=>field.firstElementChild?.textContent)};
  } finally {
    $('.dl-extra').open=false;
    state.downloads.catalog=original;
    refreshDownloadFilters();
  }
};
window.earthcareFilterLayoutFixture = function() {
  const original = state.downloads.catalog;
  const filters = state.downloads.filters;
  const savedFeed = maapFeed;
  const period = {processor:'AC',version:'11',code:'BD',deployment:'2026-01-01',end:'2026-12-16',valid_from:'2025-01-01',available:true};
  const short = {...period,code:'BC',deployment:'2025-12-31',end:'2026-01-01',available:false};
  maapFeed = {products:{AC__TC__2B:[period]},history:{AC__TC__2B:[short,period]},
    recommendations:{AC__TC__2B:{reviewed_on:'2026-12-27',reason:'分类质量修正',periods:[{code:'BD',from:'2026-01-01'}]}}};
  const product = {source_id:'earthcare',satellite:'EarthCARE',instrument:'Synergy',level:'L2B',data_type:'AC__TC__2B',time_profile:{kind:'observation'}};
  state.downloads.catalog = [
    {...product,product_key:'earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B',version:'2.0',processing_baselines:['BD'],metadata:{access_class:'calval'}},
    {...product,product_key:'earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B',version:'4.0',processing_baselines:['BD'],metadata:{access_class:'open'}},
    {...product,product_key:'earthcare:GPortal:AC__TC__2B',processing_versions:['vCb'],metadata:{official_id:'16042001'}},
  ];
  state.downloads.filters = {source:new Set(['earthcare'])};
  try {
    refreshDownloadFilters();
    $('.dl-extra').open=true;
    $('#dl-earthcare-processing_baseline').click();
    const dialog = $('#maap-picker');
    const popup = {
      timeline:!!dialog.querySelector('#maap-chart button.stable') && $('#maap-chart').clientHeight>0,
      open:dialog.open, codes:[...dialog.querySelectorAll('[data-maap-code]')].map(el=>el.dataset.maapCode),
      fits:dialog.offsetWidth<=innerWidth+1 && dialog.scrollWidth<=dialog.clientWidth+1 &&
        $('#maap-choices').scrollWidth<=$('#maap-choices').clientWidth+1
    };
    const bars = [...document.querySelectorAll('#maap-chart button')];
    const shortFits = bars.length===2 && bars.every(bar=>bar.offsetWidth>=20 && bar.scrollWidth<=bar.offsetWidth) &&
      $('#maap-chart').scrollWidth<=$('#maap-chart').clientWidth+1;
    // A two-year preview: one-day and mixed segments must still show their codes.
    const probe = document.createElement('div');
    probe.style.width = '270px';
    probe.innerHTML = renderMAAPSegmentedTimeline({segments:[
      ['2024-12-01','2026-06-01',['BA']],['2026-06-01','2026-06-02',['BA','BB']],['2026-06-02','2026-06-03',['BB']],
      ['2026-06-03','2026-06-04',[]],['2026-06-04','2026-06-05',['BC']],['2026-06-05','2026-12-01',['BD']],
    ].map(([start,end,baselines])=>({start:start+'T00:00:00Z',end:end+'T00:00:00Z',baselines,missing:[]}))}, 'AC__TC__2B', {interactive:true});
    dialog.append(probe);
    const segmentCodes = [...probe.querySelectorAll('.maap-seg i')].map(label=>{
      const range = document.createRange();
      range.selectNodeContents(label);
      const text = range.getBoundingClientRect(), cell = label.getBoundingClientRect();
      return getComputedStyle(label).visibility==='visible' && text.left>=cell.left-.5 && text.right<=cell.right+.5 &&
        text.bottom<=cell.bottom+2 ? label.textContent : '';
    }).join();
    const segmentBar = probe.querySelector('.maap-seg-bar');
    const segmentsFit = segmentBar.scrollWidth<=segmentBar.clientWidth+1 ? segmentCodes : 'overflow';
    probe.remove();
    $('#maap-close').click();
    openMAAPPicker({dataset:{maapKey:state.downloads.catalog[0].product_key}});
    const help = $('#maap-rationale-toggle');
    help.click();
    const explanation = $('#maap-rationale');
    const rationaleFits = !explanation.hidden && explanation.clientWidth>0 &&
      explanation.scrollWidth<=explanation.clientWidth+1 && explanation.textContent.includes('分类质量修正') &&
      help.getAttribute('aria-expanded')==='true' && help.scrollWidth<=help.clientWidth+1;
    help.click();
    const collapsed = explanation.hidden && help.getAttribute('aria-expanded')==='false';
    $('#maap-close').click();
    const holder = $('#dl-filters');
    const names = () => [...holder.querySelectorAll('.download-filter-field')].map(field=>field.firstChild.textContent);
    const maapFields = names();
    const offlineLabel = holder.querySelector('[data-filter="distributor"] label.offline');
    const offline = {disabled:!!offlineLabel?.querySelector('input:disabled'), text:offlineLabel?.textContent};
    // The JAXA controls must keep working for when the channel returns.
    offlineDistributors.clear();
    refreshDownloadFilters();
    const choose = holder.querySelector('[data-download-filter="distributor"][value="JAXA G-Portal"]');
    choose.closest('details').open = true;
    choose.focus();
    choose.click();
    const focus = document.activeElement?.value;
    const version = $('#dl-earthcare-processing_version');
    const box = version.getBoundingClientRect();
    const jaxaFields = names();
    version.value = 'vCb';
    version.dispatchEvent(new Event('change', {bubbles:true}));
    return {width:box.width,right:box.right,viewport:innerWidth,
      popup, shortFits, segmentsFit, rationaleFits, collapsed, offline, maapFields, jaxaFields, focused:focus, version:$('#dl-earthcare-processing_version').value,
      labels:[...holder.querySelectorAll('.download-filter-field')].map(field=>field.firstElementChild.textContent),
      products:filteredDownloadProducts().map(value=>value.product_key)};
  } finally {
    state.downloads.catalog = original;
    state.downloads.filters = filters;
    offlineDistributors.add('JAXA G-Portal');
    $('.dl-extra').open=false;
    maapFeed = savedFeed;
    closeDownloadFilters();
    refreshDownloadFilters();
  }
};
window.updateArchiveTransferFixture = function() {
  const provider = state.downloads.providers[1];
  provider.archive_check_bytes_per_second = 3 * 1024 * 1024;
  provider.states.archive_check = 3655;
  renderDownloadProviders(state.downloads.providers, true);
};
window.downloadSharedFixture = function(compatible) {
  const first=state.downloads.catalog.find(product=>product.source_id==='goes18');
  const second={...first,product_key:'goes16:ABI-L1b-RadF',source_id:'goes16',satellite:'GOES-16'};
  state.downloads.catalog=[first,second];
  state.downloads.selectedProducts=new Set([first.product_key,second.product_key]);
  state.downloads.productOptions={};
  if(!compatible)second.instrument='AHI';
  refreshDownloadFilters();
  return {time:!!document.querySelector('[data-shared-option="mode"]'),
    band:!!document.querySelector('[data-shared-option="band"]')};
};
window.inventoryFixture = async function() {
  const module=await import('/era5-inventory.js');
  const files=[{dataset:'era5:reanalysis-era5-single-levels',name:'temperature_january.nc',bytes:25171,verified:true,state:'ok',start:'2024-01-01T00:00:00Z',end:'2024-02-01T00:00:00Z',variables:['2m_temperature','total_precipitation'],levels:[],times:['00:00','12:00'],area:[32.25,118.5,32,118.75]},
    {dataset:'era5:reanalysis-era5-pressure-levels',name:'pressure.nc',bytes:65536,verified:true,state:'ok',start:'2024-02-01T00:00:00Z',end:'2024-03-01T00:00:00Z',variables:['temperature'],levels:['850','500'],times:['00:00'],area:[90,-180,-90,180]}];
  const unclassified=[{dataset:'era5:unclassified',files:1,bytes:128,revision:'fixture'}];
  let pageRequest='';
  module.initialize({files,unclassified,unverified_files:1,scanned_at:'2026-10-06T10:00:00Z'},async url=>{
    pageRequest=url;
    return {files:[{name:'historical_unclassified.nc',bytes:128,state:'ok'}]};
  });
  $('.inventory-unresolved').click();
  await new Promise(resolve=>requestAnimationFrame(resolve));
  const unclassifiedDetails=$('#era5-inventory-detail').textContent;
  document.querySelector('.inventory-month.has-data[data-dataset="era5:reanalysis-era5-single-levels"][data-month="0"]').click();
  await new Promise(resolve=>requestAnimationFrame(resolve));
  return {datasets:document.querySelectorAll('.inventory-dataset').length,months:document.querySelectorAll('.inventory-month.has-data').length,
    details:$('#era5-inventory-detail').textContent,status:$('#era5-inventory-status').textContent,unclassifiedDetails,pageRequest};
};
window.catalogFixture = async function() {
  const module=await import('/catalog.js');
  $('#catalog-search').value='';
  const products=[{product_key:'goes18:ABI-L1b-RadF',source_id:'goes18',satellite:'GOES-18',instrument:'ABI',level:'L1B',data_type:'ABI-L1b-RadF',display_name:'ABI Full Disk Radiance',resolution:'0.5 / 1 / 2 km',version:'',official_id:'ABI-L1b-RadF',area_type:'DISK',cadence:'10m',metadata:{official_product_url:'https://storage.googleapis.com/storage/v1/b/gcp-public-data-goes-18/o?prefix=ABI-L1b-RadF',version_status:'per_file'}},
    {product_key:'earthcare:validated:ACM_CAP_2B',source_id:'earthcare',satellite:'EarthCARE',instrument:'Synergy',level:'L2B',data_type:'ACM_CAP_2B',display_name:'Cloud aerosol precipitation synergy product',version:'4.0',official_id:'ACM_CAP_2B',metadata:{official_product_url:'https://catalog.maap.eo.esa.int/catalogue/collections?identifier=EarthCAREL2Validated_MAAP',access_class:'open'}}];
  module.initialize(products);
  document.querySelector('.catalog-product').open=true;
  await new Promise(resolve=>requestAnimationFrame(resolve));
  return {satellites:document.querySelectorAll('.catalog-satellite').length,products:document.querySelectorAll('.catalog-product').length,
    link:document.querySelector('.catalog-product-links a').href};
};
window.coverageTimelineStability = function() {
  const timeline = document.querySelector('#satellite-timelines');
  const supportedTop = timeline.getBoundingClientRect().top;
  state.coverage.supported = false;
  renderCoverageShell();
  const limitedTop = timeline.getBoundingClientRect().top;
  return {supportedTop, limitedTop};
};
window.calendarSizingFixture = async function(source, product, supported, year) {
  state.satelliteYears.clear();
  state.selected = {id:source+':'+product,source_id:source,product,satellite:source,cadence:'10m',metadata:{}};
  state.collections = [state.selected];
  state.coverage.supported = supported;
  state.coverage.bands = Array.from({length:16}, (_, i) => i+1);
  state.coverage.view = 'year';
  yearEl.replaceChildren(new Option(String(year),String(year)));
  renderCoverageShell();
  renderSatelliteTimelines();renderCalendar(true);
  const grid=$('#year-grid'),months=$('#calendar-months'),wrap=$('.calendar-wrap');
  const skeleton=grid.getBoundingClientRect().toJSON();
  const skeletonStyle=getComputedStyle(grid);
  const skeletonAppearance={gradient:skeletonStyle.backgroundImage, radius:skeletonStyle.borderTopLeftRadius,
    duration:skeletonStyle.animationDuration};
  const monthNodes=[...months.children];
  renderCalendar();
  await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));
  const cell=grid.querySelector('[data-day]');
  const box=grid.getBoundingClientRect(),rect=cell.getBoundingClientRect();
  const gap=parseFloat(getComputedStyle(grid).columnGap);
  const timeline=$('#satellite-timelines').getBoundingClientRect();
  const weekdayAxis=$('.calendar-axis');
  return {available:wrap.clientWidth,scrollWidth:wrap.scrollWidth,width:box.width,height:box.height,
    cellWidth:rect.width,cellHeight:rect.height,cellRadius:getComputedStyle(cell).borderTopLeftRadius,gap,
    compact:yearFrameEl.classList.contains('year-calendar-compact'),skeletonAppearance,
    skeletonShift:Math.max(...['left','top','width','height'].map(key=>Math.abs(skeleton[key]-box[key]))),
    monthsVisible:getComputedStyle(months).display!=='none',monthsStable:monthNodes.every((node,i)=>months.children[i]===node),
    monthLabels:[...months.children].map(node=>({label:node.textContent,left:node.getBoundingClientRect().left-box.left})),
    reducedMotion:matchMedia('(prefers-reduced-motion: reduce)').matches,
    columns:yearGridColumns(year),timelineWidth:timeline.width,timelineLeft:timeline.left,timelineRight:timeline.right,
    gridLeft:box.left,gridRight:box.right,
    weekdaysVisible:getComputedStyle(weekdayAxis).display!=='none',axisLeft:weekdayAxis.getBoundingClientRect().left,
    sidebarRight:$('.sidebar').getBoundingClientRect().right,
    scroll:document.documentElement.scrollWidth,viewport:innerWidth};
};
window.calendarIndexFixture = async function(mode, wide) {
  await window.styleFixture('calendar-view','day',wide);
  yearEl.replaceChildren(new Option('2025','2025'));
  Object.assign(state.coverage,{bands:[2,6,7,14],day:'2025-06-09',hour:-1});
  state.selected = {id:'goes18:ABI-L1b-RadC',source_id:'goes18',product:'ABI-L1b-RadC',cadence:'5m',metadata:{}};
  const times = mode === 'grid' ? Array.from({length:288},(_,i)=>i*5).filter(minute=>minute!==905)
    .map(minute=>['2025-06-09T'+String(Math.floor(minute/60)).padStart(2,'0')+':'+String(minute%60).padStart(2,'0')+':21Z',minute]) :
    [['2025-06-09T00:01:02.500Z',-1],['2025-06-09T22:30:40Z',-1]];
  const cells = times.flatMap((_,i)=>state.coverage.bands.map(band=>[i,band,1,1,0,0]));
  state.coverage.dayData = {v:1,day:'2025-06-09',mode,cadence:mode==='grid'?5:0,official_state:2,times,cells};
  state.coverage.cells = new Map(cells.map(cell=>[cell[0]+':'+cell[1],cell]));
  renderCoverageDay();
  await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));
  const track = document.querySelector('.band-track');
  const gap = track.querySelector('[data-minute="905"]');
  const trackBox = track.getBoundingClientRect();
  const slotBox = track.firstElementChild.getBoundingClientRect();
  const mainBox = document.querySelector('main').getBoundingClientRect();
  const sidebarBox = document.querySelector('.sidebar').getBoundingClientRect();
  const scroller = document.querySelector('.matrix-scroll');
  return {range:$('#coverage-hour').value,count:track.children.length,hours:$('#coverage-day-overview').children.length,
    gap:gap?.className,pattern:gap?getComputedStyle(gap).backgroundImage:'',
    positions:[...track.children].map(cell=>parseFloat(cell.style.left)),
    slotWidth:slotBox.width,slotHeight:slotBox.height,mainWidth:mainBox.width,availableWidth:document.documentElement.clientWidth-sidebarBox.right,
    matrixScrollWidth:scroller.scrollWidth,scrollerWidth:scroller.clientWidth,
    matrixWidth:document.querySelector('#coverage-matrix').getBoundingClientRect().width,
    trackWidth:trackBox.width,centres:[...track.children].map(cell=>{
      const box=cell.getBoundingClientRect();return box.left+box.width/2-trackBox.left;
    }),
    scroll:document.documentElement.scrollWidth,viewport:innerWidth};
};
window.incrementalIndexFixture = function() {
  applyCoverageYearRows(2025, [0,1].map(day=>[day,'missing',1,0,1,0,0,1,0,0,false,'',[[2,288,0,24,0,0,0,0,0,0,0]],2,'grid']));
  renderCoverageYear();
  const grid=$('#year-grid'),first=grid.querySelector('[data-day="2025-01-01"]'),second=grid.querySelector('[data-day="2025-01-02"]');
  const firstBand=first.children[0],secondBand=second.children[0];
  let stream;
  const previous=window.EventSource;
  window.EventSource=class {
    constructor(url) { this.url=url;this.listeners={};stream=this; }
    addEventListener(name,callback) { this.listeners[name]=callback; }
    close() {}
  };
  try { ensureIndexStream(state.selected.id,2025); } finally { window.EventSource=previous; }
  const changes=[];
  const observer=new MutationObserver(records=>changes.push(...records));
  observer.observe(grid,{childList:true});
  stream.listeners.index({data:JSON.stringify({coverage:true,bands:[2,6,7,14],active:false,
    days:[[0,'complete',1,1,1,1,0,0,0,0,false,'',[[2,288,288,24,24,0,0,0,0,0,0]],2,'grid']]})});
  const replaced=observer.takeRecords().length;observer.disconnect();stopIndexStream();
  return {sameDay:first===grid.querySelector('[data-day="2025-01-01"]'),sameBand:firstBand===first.children[0],
    untouched:secondBand===second.children[0],status:first.children[0].className,replaced};
};
window.coverageZoomFixture = function() {
  document.querySelector('[data-hour="15"]').click();
  const before={range:$('#coverage-hour').value,gaps:document.querySelectorAll('#coverage-matrix .official_missing').length};
  state.coverage.time='hourly';renderCoverageDay();
  before.hourlyRange=$('#coverage-hour').value;
  before.hourlyCount=document.querySelector('.band-track').children.length;
  before.hourlySlotWidth=document.querySelector('.band-slot').getBoundingClientRect().width;
  state.coverage.time='all';renderCoverageDay();
  $('#coverage-hour').value='-1';$('#coverage-hour').dispatchEvent(new Event('change'));
  return {...before,restored:document.querySelector('.band-track').children.length};
};
window.satelliteCalendarsFixture = async function() {
  state.collections = ['goes16','goes18','goes19'].map(source=>({id:source+':ABI-L1b-RadF',source_id:source,
    satellite:source.replace('goes','GOES-'),instrument:'ABI',level:'L1b',product:'ABI-L1b-RadF',metadata:{}}));
  state.selected = state.collections[1]; state.coverage.supported = false;
  satelliteEl.replaceChildren(new Option('全部卫星',''),new Option('GOES-18','GOES-18'));
  instrumentEl.replaceChildren(new Option('全部传感器',''));levelEl.replaceChildren(new Option('全部级别',''));
  fillMetadataSelect(areaEl,state.collections,'area_type');
  fillMetadataSelect(resolutionEl,state.collections,'resolution');
  state.dayState = new Map([['2025-01-01',{day:'2025-01-01',status:'complete'}]]);
  yearEl.replaceChildren(new Option('2025','2025'));
  state.satelliteYears = new Map([state.collections[0],state.collections[2]].map((product,index)=>[product.id,
    {product,days:new Map([['2025-01-01',{day:'2025-01-01',status:index?'partial':'missing'}]])}]));
  renderCoverageShell();renderCalendar();renderSatelliteTimelines();
  await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));
  const grids = [...document.querySelectorAll('#year-layout .year-grid')];
  return {count:grids.length,matchingProducts:filteredCollections(5).length,statuses:grids.map(grid=>grid.querySelector('[data-day="2025-01-01"]').dataset.status),
    widths:grids.map(grid=>grid.getBoundingClientRect().width),labels:[...document.querySelectorAll('.year-product-heading')].map(node=>node.textContent),
    scroll:document.documentElement.scrollWidth,viewport:innerWidth,
    headingFits:[...document.querySelectorAll('.year-product-heading')].every(node=>node.scrollWidth<=node.clientWidth)};
};
window.sidebarFooterFixture = async function(expanded) {
  setSidebar(expanded);
  await new Promise(resolve=>setTimeout(resolve,250));
  const sidebar=$('.sidebar').getBoundingClientRect();
  const button=$('#portal-logout'),box=button.getBoundingClientRect();
  const toggle=$('.sidebar-toggle').getBoundingClientRect();
  const range=document.createRange();range.selectNodeContents(button);
  const text=range.getBoundingClientRect();
  return {sidebarLeft:sidebar.left,sidebarRight:sidebar.right,sidebarBottom:sidebar.bottom,
    buttonLeft:box.left,buttonRight:box.right,buttonBottom:box.bottom,width:box.width,height:box.height,
    toggleLeft:toggle.left,toggleRight:toggle.right,textLeft:text.left,textRight:text.right,
    textLines:range.getClientRects().length,whiteSpace:getComputedStyle(button).whiteSpace,
    sidebarScroll:$('.sidebar').scrollWidth,sidebarClient:$('.sidebar').clientWidth,viewportHeight:innerHeight};
};
bind();
const originalFetch = window.fetch;
window.fetch = (url, options) => {
  if (String(url).startsWith('/api/v1/era5/daily')) window.era5ArchiveRequests?.push(String(url));
  return originalFetch(url, options);
};
window.egressScrollFixture = async function() {
  setView('access-view');
  state.access.user = {role:'admin'};
  state.access.section = 'egress';
  for (const panel of document.querySelectorAll('[data-access-panel]')) {
    panel.classList.toggle('hidden',panel.dataset.accessPanel!=='egress');
  }
  let stream;
  const previous=window.EventSource;
  window.EventSource=class {
    constructor() { this.listeners={}; stream=this; }
    addEventListener(name,callback) { this.listeners[name]=callback; }
    close() {}
  };
  try { ensureAccessEgressStream(); } finally { window.EventSource=previous; }
  const routes = [
    ...Array.from({length:9},(_,i)=>({id:'vwan'+(i+1),active_transfers:1})),
    {id:'east-hpc',sources:['modis'],active_by_source:{modis:8},active_transfers:8,download_mbps:13},
  ];
  const publish = (rate, available=true) => {
    const proxy = available ? {
      nodes:[{protocol:'hysteria2',active_connections:8,download_mbps:rate,smoothed_mbps:12}],
      paths:Array.from({length:18},(_,i)=>({wan:'vwan'+(Math.floor(i/2)+1),protocol:i%2?'vless':'hysteria2',
        healthy:true,slots:i<6?1:0,active_connections:1,download_mbps:rate,smoothed_mbps:12})),
    } : null;
    stream.listeners.egress({data:JSON.stringify({routes,proxy})});
  };
  const settle = () => new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));
  const findPaths = () => $('[data-egress-detail="paths"]');
  const findRow = () => findPaths()?.querySelectorAll('tbody tr')[12];
  try {
    publish(13);
    const paths = findPaths();
    const toggle = paths.querySelector('summary');
    toggle.click();
    toggle.focus();
    const row = findRow();
    row.scrollIntoView({block:'center'});
    await settle();
    const snapshot = () => ({y:scrollY,top:findRow()?.getBoundingClientRect().top??null,
      open:findPaths()?.open??false,focused:document.activeElement===toggle,sameRow:findRow()===row,
      rate:findRow()?.cells[2].textContent??null,status:findRow()?.querySelector('small').textContent??null});
    const before = snapshot();
    publish(127); await settle(); const tick = snapshot();
    publish(127,false); await settle(); const gap = snapshot();
    publish(19); await settle(); const recovered = snapshot();
    const direct = $('[data-egress-detail="direct"]');
    return {before,tick,gap,recovered,directRows:direct.querySelectorAll('tbody tr').length,
      protocol:$('[data-egress-detail="proxy"] table[aria-label="协议"]').textContent};
  } finally { stopAccessEgressStream(); }
};
window.era5OrderDetailFixture = async function() {
  const originalFetch = window.fetch;
  window.fetch = async url => {
    if (url !== '/api/v1/downloads/101?details=1') throw new Error('Unexpected order lookup');
    return {ok:true,json:async()=>({
      download:{collection_id:'era5:reanalysis-era5-pressure-levels', start:'2024-01-01T00:00:00Z', end:'2025-01-01T00:00:00Z',
        requested_at:'2026-12-09T00:00:00Z',state:'pending',files_done:2},
      inputs:{variable:['temperature'],time:['00:00','12:00'],pressure_level:['500','850'],archive_daily:true},
      batch_summary:{active:2,done:2,failed:0,planned_until:'2024-01-06T00:00:00Z'},
      parts:[
        {stage:'upstream_queued',start:'2024-01-03T00:00:00Z',end:'2024-01-04T00:00:00Z',variable:['temperature'],job_id:'fixture-cds-job',time:['00:00','12:00'],pressure_level:['500','850']},
        {stage:'upstream_running',start:'2024-01-04T00:00:00Z',end:'2024-01-06T00:00:00Z',variable:['temperature'],job_id:'fixture-second-job',time:['12:00'],pressure_level:['850']},
      ],
    })};
  };
  try {
    await openERA5Order('101', 'CDS 排队');
    const scope = $('#era5-order-detail').textContent;
    const batches = $('#era5-order-batches').textContent;
    return {open:$('#era5-order-dialog').open,title:$('#era5-order-title').textContent,
      details:['归档范围','2024-01-01','2024-12-31','500、850 hPa','00:00、12:00'].every(value=>scope.includes(value))
        && ['拆分批次','fixture-cds-job','fixture-second-job','2 个 UTC 时次','2 层','待规划 2024-01-06'].every(value=>batches.includes(value))
        && $('#era5-order-batches').querySelectorAll('li').length === 2};
  } finally {
    window.fetch = originalFetch;
  }
};
window.styleFixtureReady = true;
window.granuleFixtureSetup = function() {
 const p=state.downloads.catalog.find(p=>p.product_key==='goes18:ABI-L1b-RadF');p.available_granules=true;
 state.downloads.selectedProducts=new Set([p.product_key]);state.downloads.productOptions={};
 $('#dl-start').value='2026-12-31';$('#dl-end').value='2026-12-31';renderDownloadSelection();
 document.querySelector('[data-download-options]').open=true;
 window.__oldFetch=window.fetch;window.fetch=(url,options)=>url.startsWith('/api/v1/downloads/available-times')?
   new Promise(resolve=>window.__respond=resolve):window.__oldFetch(url,options);
 document.querySelector('[data-granule-load]').click();
};
window.granuleFixtureSubmit = () => submitDownload({preventDefault(){}});
window.legacyQueueFixture = function() {
 const child={source_id:'modis',satellite:'Aqua',product_code:'MYD06',start:'2024-01-01T00:00:00Z',end:'2024-01-02T00:00:00Z',state:'transferring',assets_queued:9,files_done:2};
 expandedDownloadTasks.clear();
 applyDownloadPage({tasks:[{id:7,kind:'group',key:'group:7',state:'done',assets_queued:4,files_done:4,downloads:[{...child,state:'done',assets_queued:4,files_done:4}]},
   {id:7,request_id:7,kind:'legacy',key:'legacy:7',state:'transferring',assets_queued:9,files_done:2,downloads:[child]}],page:2,pages:2,total:32});
};
window.regionalFixtureSetup = function() {
 const p={product_key:'himawari9:AHI-L1b-Japan',source_id:'himawari9',satellite:'Himawari-9',data_type:'AHI-L1b-Japan',available_granules:true,available_granules_window:'10m',time_profile:{kind:'observation'}};
 state.downloads.catalog=[p];state.downloads.selectedProducts=new Set([p.product_key]);state.downloads.productOptions={};
 $('#dl-start').value='2026-12-31';$('#dl-end').value='2026-12-31';renderDownloadSelection();
 document.querySelector('[data-download-options]').open=true;
 window.__oldFetch=window.fetch;window.fetch=(url,options)=>url.startsWith('/api/v1/downloads/available-times')?
   new Promise(resolve=>window.__respond=resolve):window.__oldFetch(url,options);
 document.querySelector('[data-granule-time]').value='00:10';document.querySelector('[data-granule-load]').click();
};
`;
const assets = new Map();
for (const file of ['index.html','login.html','styles.css','login.js','catalog.js','era5-inventory.js','timeline.js','icons.svg']) assets.set(file, await readFile(new URL('./static/'+file, import.meta.url)));
assets.set('app.js', Buffer.from(app+fixture));
const server = createServer((req, res) => {
  const {pathname:path, searchParams:query} = new URL(req.url,'http://localhost');
  if (path === '/api/v1/era5/daily' && (query.has('day') || query.get('view') === 'summary')) {
    const levels = [100,200,300,400,450,500,550,600,650,700,750,775,800,825,850,875,900,925,950,975,1000];
    const variables = [{id:'2m_temperature',code:'T2M',label:'2 米气温',pressure:false},
      {id:'temperature',code:'T',label:'温度',pressure:true}];
    const pressure = {
      '2024-01-01': {temperature:{hours:24,levels:Object.fromEntries(levels.map(level=>[level,level===850?12:24]))}},
      '2024-02-29': {temperature:{hours:24,levels:Object.fromEntries(levels.map(level=>[level,24]))}},
    };
    const single = {'2025-01-01':{'2m_temperature':{hours:24,levels:{0:24}}}};
    const onlyPressure = query.get('group') === 'pressure' || query.get('variable') === 'temperature';
    const year = Number(query.get('year')) || (onlyPressure ? 2024 : 2025);
    const years = onlyPressure ? [2024] : [2024,2025];
    const days = year === 2024 ? pressure : onlyPressure ? {} : single;
    const day = query.get('day');
    const hours = Object.fromEntries(Array.from({length:24}, (_, hour) => [hour,levels.filter(level=>level!==850||hour<12)]));
    res.setHeader('Content-Type','application/json');
    res.end(JSON.stringify(day ? {day,hours,file:'PressureLayer/T/2024/20240101.T.nc'} : {variables,levels,year,years,days}));
    return;
  }
  if (path === '/api/year/capacity') {
    res.setHeader('Content-Type','application/json');
    res.end(JSON.stringify({archived_bytes:3_200_000_000_000,in_flight_bytes:425_000_000_000,in_flight_scope:'product_year_tasks',in_flight_files:425}));
    return;
  }
  if (path === '/api/v1/download-tasks/estimate') {
    let body = '';
    req.on('data',chunk=>body+=chunk);
    req.on('end',()=>{
      const {products} = JSON.parse(body);
      res.setHeader('Content-Type','application/json');
      res.end(JSON.stringify({estimated_bytes:products.length*500_000_000,
        products:products.map(product=>({product,bytes:500_000_000,basis:'official_samples'}))}));
    });
    return;
  }
  const file = path==='/'||path==='/access'?'index.html':path==='/login'?'login.html':path.slice(1);
  if (!assets.has(file)) {res.writeHead(404);res.end();return;}
  res.setHeader('Content-Type',file.endsWith('.js')?'text/javascript':file.endsWith('.css')?'text/css':file.endsWith('.svg')?'image/svg+xml':'text/html');
  res.end(assets.get(file));
});
await new Promise(resolve => server.listen(0,'127.0.0.1',resolve));
const base = 'http://127.0.0.1:'+server.address().port;
await mkdir('dist/visual',{recursive:true});
let driver, geckodriverLog;
try {
  if (process.env.VISUAL_BROWSER === 'chrome') {
    const chrome = require('selenium-webdriver/chrome');
    const options = new chrome.Options().addArguments('--headless=new', '--disable-gpu');
    if (process.env.CHROME_BIN) options.setChromeBinaryPath(process.env.CHROME_BIN);
    const service = new chrome.ServiceBuilder(process.env.CHROMEDRIVER || require('chromedriver').path);
    driver = await new Builder().forBrowser('chrome').setChromeOptions(options).setChromeService(service).build();
  } else {
    const options = new firefox.Options().addArguments('-headless');
    if (process.env.FIREFOX_BIN) options.setBinary(process.env.FIREFOX_BIN);
    const service = new firefox.ServiceBuilder(process.env.GECKODRIVER);
    if (process.env.GECKODRIVER_LOG) {
      geckodriverLog = await open(process.env.GECKODRIVER_LOG, 'w');
      service.setStdio(['ignore', geckodriverLog.fd, geckodriverLog.fd]);
    }
    driver = await new Builder().forBrowser('firefox').setFirefoxOptions(options).setFirefoxService(service).build();
    console.log('Firefox WebDriver ready:', (await driver.getCapabilities()).get('browserVersion'));
  }
  await driver.manage().setTimeouts({pageLoad:15000,script:15000});
  let viewportFrame = null;
  async function openViewport(width, height, url) {
    await driver.switchTo().defaultContent();
    await driver.manage().window().setRect({width:Math.max(width+100, 600),height:height+250});
    await driver.get(base);
    await driver.executeScript(`document.body.innerHTML='';document.body.style.margin='0';
      const frame=document.createElement('iframe');frame.id='visual-viewport';frame.style.cssText='display:block;border:0;width:'+arguments[0]+'px;height:'+arguments[1]+'px';frame.src=arguments[2];document.body.append(frame);`,width,height,url);
    viewportFrame = await driver.findElement(By.id('visual-viewport'));
    await driver.switchTo().frame(viewportFrame);
    await driver.wait(async()=>await driver.executeScript('return document.readyState === "complete" && location.href === arguments[0]',url),10000);
    const actual=await driver.executeScript('return {width:innerWidth,outer:outerWidth,dpr:devicePixelRatio}');
    assert.equal(actual.width,width,'CSS viewport mismatch: '+JSON.stringify(actual));
  }
  async function viewportScreenshot() {
    await driver.switchTo().defaultContent();
    const screenshot = await viewportFrame.takeScreenshot(true);
    await driver.switchTo().frame(viewportFrame);
    return screenshot;
  }
  const focused = process.env.VISUAL_GRANULE_ONLY === '1';
  if (!focused) {
    for (const width of [320,390,1440]) {
      await openViewport(width,650,base+'/access');
      await driver.wait(() => driver.executeScript('return window.styleFixtureReady===true'),10000);
      const egress = await driver.executeScript('return window.egressScrollFixture()');
      assert.ok(egress.before.y>0,'egress fixture did not scroll');
      assert.equal(egress.directRows,9);
      assert.match(egress.protocol,/Hysteria2/);
      for (const frame of [egress.tick,egress.gap,egress.recovered]) {
        assert.ok(frame.open && frame.focused && frame.sameRow,'proxy paths were replaced or collapsed: '+JSON.stringify(egress));
        assert.ok(Math.abs(frame.top-egress.before.top)<=1,
          'egress update moved the reading position: '+JSON.stringify(egress));
      }
      assert.equal(egress.tick.rate,'127.00 Mbps');
      assert.equal(egress.gap.rate,'—');
      assert.equal(egress.gap.status,'监测暂不可用');
      assert.equal(egress.recovered.rate,'19.00 Mbps');
      console.log('Egress scroll OK:',width);
    }
  }
  const cases = focused ? [['downloads-view','year']] : [['calendar-view','year'],['calendar-view','month'],['calendar-view','day'],['era5-view','inventory'],['era5-view','download'],['era5-view','monitor'],['catalog-view','products'],['catalog-view','sources'],['downloads-view','year'],['monitor-view','year'],['access-view','year'],['access-view','form']];
  for (const width of focused ? [320,390,1440] : [320,390,1440,1920,2560]) {
    await openViewport(width,900,base+'/login');
    const loginSize = await driver.executeScript('return document.querySelector(".login-card").getBoundingClientRect().width');
    assert.equal(loginSize,280);
    await writeFile('dist/visual/login-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
    await openViewport(width,900,base+'/');
    await driver.wait(() => driver.executeScript('return window.styleFixtureReady===true'),10000);
    await driver.executeScript('return window.styleFixture("calendar-view","year",arguments[0])',width>820);
    await driver.wait(() => driver.executeScript('return document.querySelector(".year-capacity")?.textContent.includes("3.2 TB")'),5000);
    const metrics=await driver.executeScript(`
      const row=document.querySelector('#year-product-metrics'),bar=row.querySelector('.viz-bar');
      return {text:row.textContent,barWidth:bar.getBoundingClientRect().width,right:row.getBoundingClientRect().right,width:innerWidth};
    `);
    assert.match(metrics.text,/覆盖 0%.*已归档 3.2 TB · 在途 约 425 GB/);
    assert.ok(metrics.barWidth>0 && metrics.right<=metrics.width+1,'calendar metrics overflow');
    const calendarCardSizing = await driver.executeScript(`
      const view=document.querySelector("#calendar-view");
      const header=view.querySelector(".page-header");
      const card=view.querySelector(".calendar-card");
      const vb=view.getBoundingClientRect(),hb=header.getBoundingClientRect(),cb=card.getBoundingClientRect();
      return {width:vb.width,headerWidth:hb.width,cardWidth:cb.width,
        left:vb.left,headerLeft:hb.left,cardLeft:cb.left,
        right:vb.right,headerRight:hb.right,cardRight:cb.right,
        fontSize:parseFloat(getComputedStyle(view).fontSize),viewport:innerWidth,contentWidth:document.documentElement.clientWidth,
        sidebar:parseFloat(getComputedStyle(document.body).getPropertyValue("--sidebar-width"))||0};
    `);
    if (calendarCardSizing.viewport >= 1200) {
      const expected=Math.min(1600,calendarCardSizing.contentWidth-calendarCardSizing.sidebar-48);
      assert.ok(Math.abs(calendarCardSizing.width-expected)<1,
        'calendar view wide layout mismatch: '+JSON.stringify({...calendarCardSizing,expected}));
      assert.ok(Math.abs(calendarCardSizing.headerWidth-calendarCardSizing.cardWidth)<1,
        'calendar header/card widths differ: '+JSON.stringify(calendarCardSizing));
      assert.ok(Math.abs(calendarCardSizing.headerLeft-calendarCardSizing.cardLeft)<1 &&
        Math.abs(calendarCardSizing.headerRight-calendarCardSizing.cardRight)<1,
        'calendar header/card edges differ: '+JSON.stringify(calendarCardSizing));
    }
    assert.equal(calendarCardSizing.fontSize,14);
    for (const expanded of [false,true]) {
      const footer=await driver.executeScript('return window.sidebarFooterFixture(arguments[0])',expanded);
      assert.equal(footer.width,32);assert.equal(footer.height,28);
      assert.equal(footer.whiteSpace,'nowrap');assert.equal(footer.textLines,1,'logout wrapped: '+JSON.stringify(footer));
      assert.ok(footer.buttonLeft>=footer.sidebarLeft && footer.buttonRight<=footer.sidebarRight,'logout escapes sidebar: '+JSON.stringify(footer));
      assert.ok(footer.textLeft>=footer.buttonLeft && footer.textRight<=footer.buttonRight,'logout text escapes button: '+JSON.stringify(footer));
      assert.ok(footer.toggleLeft>=footer.sidebarLeft && footer.toggleRight<=footer.sidebarRight,'toggle escapes sidebar');
      assert.ok(footer.buttonBottom<=footer.sidebarBottom,'logout is below viewport');
      assert.ok(footer.sidebarScroll<=footer.sidebarClient,'sidebar scrolls horizontally');
    }
    await driver.executeScript('return window.sidebarFooterFixture(arguments[0])',width>820);
    const timelineStability = await driver.executeScript('return window.coverageTimelineStability()');
    assert.equal(timelineStability.limitedTop,timelineStability.supportedTop,'coverage capability changed timeline vertical position');
    const fixed=await driver.executeScript('return window.calendarIndexFixture("grid",arguments[0])',width>820);
    assert.equal(fixed.range,'-1','daily coverage is not all-day by default');
    assert.equal(fixed.count,288,'fixed-period timeline omitted nominal slots');
    assert.equal(fixed.hours,24,'hour overview missing');
    assert.match(fixed.gap,/official_missing/);
    assert.match(fixed.pattern,/repeating-linear-gradient/,'official gap has no hatch');
    assert.ok(fixed.scroll<=fixed.viewport+1,'all-day timeline overflows page');
    assert.ok(fixed.slotWidth>=2.99,'fixed slot was compressed: '+JSON.stringify(fixed));
    assert.ok(fixed.slotWidth<=5.01,'fixed slot exceeds 5px: '+JSON.stringify(fixed));
    assert.equal(fixed.slotHeight,28);
    assert.ok(Math.abs(fixed.matrixScrollWidth-Math.max(fixed.matrixWidth,fixed.scrollerWidth))<=1,'matrix overflow was not isolated: '+JSON.stringify(fixed));
    assert.ok(Math.abs(fixed.mainWidth-fixed.availableWidth)<1,'calendar does not use available width: '+JSON.stringify(fixed));
    const zoom=await driver.executeScript('return window.coverageZoomFixture()');
    assert.equal(zoom.range,'15');assert.equal(zoom.gaps,4);assert.equal(zoom.restored,288);
    assert.equal(zoom.hourlyRange,'-1');assert.equal(zoom.hourlyCount,24);
    assert.ok(zoom.hourlySlotWidth>=2.99 && zoom.hourlySlotWidth<=5.01,'hourly slot is outside 3-5px: '+JSON.stringify(zoom));
    await writeFile('dist/visual/calendar-all-day-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
    const incremental=await driver.executeScript('return window.incrementalIndexFixture()');
    assert.deepEqual(incremental,{sameDay:true,sameBand:true,untouched:true,status:'complete',replaced:0});
    const events=await driver.executeScript('return window.calendarIndexFixture("events",arguments[0])',width>820);
    assert.equal(events.count,2,'event timeline invented gaps');
    assert.ok(Math.abs(events.positions[0]-62.5/864)<1e-4,JSON.stringify(events));
    assert.ok(Math.abs(events.positions[1]-81040/864)<1e-4,JSON.stringify(events));
    assert.ok(Math.abs(events.centres[0]-events.trackWidth*62.5/86400)<.1,JSON.stringify(events));
    assert.ok(Math.abs(events.centres[1]-events.trackWidth*81040/86400)<.1,JSON.stringify(events));
    assert.ok(events.scroll<=events.viewport+1,'event timeline overflows page');
    assert.equal(events.slotWidth,3);
    assert.equal(events.slotHeight,26);
    await writeFile('dist/visual/calendar-events-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
    for (const [source,product,supported] of [['goes18','ABI-L1b-RadF',true],['goes18','GLM-L2-LCFA',false],
      ['himawari9','AHI-L1b-FLDK',true],['earthcare','ACM_CAP_2B',false],['cloudsat','2B-GEOPROF',false],
      ['modis','MOD021KM',false],['viirs','VNP02MOD',false],['mtg','FCI-L1c',false]]) {
      for (const year of [2026,2000]) {
        const size=await driver.executeScript('return window.calendarSizingFixture(...arguments)',source,product,supported,year);
        assert.ok(size.skeletonShift<.1,product+' skeleton differs from its rendered year: '+JSON.stringify(size));
        assert.ok(Math.abs(size.cellWidth-size.cellHeight)<.1,product+' cells not square');
        assert.ok(Math.abs(size.cellWidth-size.gap*4)<.1,product+' spacing not proportional: '+JSON.stringify(size));
        assert.ok(size.scroll<=size.viewport+1,product+' year calendar overflows page');
        assert.equal(size.compact,!supported,product+' year grid layout');
        assert.equal(size.weekdaysVisible,supported);
        assert.equal(size.monthsVisible,!supported);
        if (!supported) {
          assert.equal(size.cellWidth,12);
          assert.equal(size.gap,3);
          assert.equal(size.width,size.columns*15);
          assert.equal(size.height,102);
          assert.equal(size.cellRadius,'3px');
          assert.equal(size.skeletonAppearance.radius,'6px');
          assert.match(size.skeletonAppearance.gradient,/^linear-gradient/);
          assert.equal(size.skeletonAppearance.duration,size.reducedMotion?'0s':'1.4s');
          assert.ok(size.scrollWidth>=size.width);
          assert.equal(size.monthsStable,true);
          const jan=Date.UTC(year,0,1), weekday=new Date(jan).getUTCDay();
          assert.deepEqual(size.monthLabels,Array.from({length:12},(_,month)=>({
            label:`${month+1}月`, left:Math.floor(((Date.UTC(year,month,1)-jan)/86400000+weekday)/7)*15,
          })));
          continue;
        }
        assert.ok(size.axisLeft>=size.sidebarRight-.5,product+' weekday labels overlap sidebar');
        if (size.available>=size.columns*12+(size.columns-1)*3) {
          assert.ok(Math.abs(size.width-size.available)<1,product+' does not fill year width: '+JSON.stringify(size));
          assert.ok(Math.abs(size.timelineWidth-size.width)<1,product+' year is not timeline section width');
          assert.ok(Math.abs(size.timelineRight-size.gridRight)<1,product+' year/timeline right edges differ');
          assert.ok(Math.abs(size.timelineLeft-size.gridLeft)<1,product+' year/timeline left edges differ');
        } else assert.ok(size.cellWidth>=11.9,product+' mobile cells became unreadable');
      }
    }
    const satellites=await driver.executeScript('return window.satelliteCalendarsFixture()');
    assert.equal(satellites.matchingProducts,3,'satellite fixture metadata filters exclude expected peers');
    assert.equal(satellites.count,3);
    assert.deepEqual(satellites.statuses,['complete','missing','partial']);
    assert.ok(satellites.labels[0].includes('GOES-18') && satellites.labels[1].includes('GOES-16') && satellites.labels[2].includes('GOES-19'));
    assert.ok(satellites.widths.every(value=>Math.abs(value-satellites.widths[0])<1),'satellite year widths differ');
    assert.ok(satellites.scroll<=satellites.viewport+1,'all satellites overflow page');
    assert.equal(satellites.headingFits,true,'satellite heading overflows');
    await writeFile('dist/visual/calendar-all-satellites-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
    for (const [view,mode] of cases) {
      await driver.executeScript('return window.styleFixture(arguments[0],arguments[1],arguments[2])',view,mode,width>820);
      if(view==='era5-view') {
        const inventory=await driver.executeScript('return window.inventoryFixture()');
        assert.equal(inventory.datasets,3);assert.equal(inventory.months,2);
        assert.match(inventory.details,/2m_temperature/);assert.match(inventory.status,/待核验/);
        assert.match(inventory.unclassifiedDetails,/historical_unclassified\.nc/);
        assert.match(inventory.pageRequest,/unclassified=era5%3Aunclassified&revision=fixture&offset=0/);
        const fonts=await driver.executeScript(`
          const font = selector => getComputedStyle(document.querySelector(selector)).fontSize;
          return {title:font('#era5-view .brand'),siteTitle:font('#downloads-view .brand'),
            input:font('#era5-archive-search'),siteInput:font('#dl-start')};
        `);
        assert.equal(fonts.title,fonts.siteTitle,'ERA5 title differs from the portal title');
        assert.equal(fonts.input,fonts.siteInput,'ERA5 control differs from portal controls');
        if (mode==='inventory') {
          const initial = await driver.executeScript(`
            return {requests:window.era5ArchiveRequests.slice(),variable:document.querySelector('#era5-archive-variable').selectedOptions[0].text,
              year:document.querySelector('#era5-archive-year').value};
          `);
          assert.deepEqual(initial,{requests:['/api/v1/era5/daily?view=summary&group=all'],variable:'全部变量',year:'2025'});
          await driver.executeScript('document.querySelector("[data-era5-archive-group=pressure]").click()');
          await driver.wait(()=>driver.executeScript('return document.querySelector("#era5-archive-days").getAttribute("aria-busy") === "false"'),5000);
          const pressure = await driver.executeScript(`
            const select=document.querySelector('#era5-archive-level');
            return {visible:!select.closest('label').hidden,levels:select.options.length,first:select.options[0].text,
              variable:document.querySelector('#era5-archive-variable').selectedOptions[0].text,year:document.querySelector('#era5-archive-year').value};
          `);
          assert.deepEqual(pressure,{visible:true,levels:22,first:'全部 21 层',variable:'全部变量',year:'2024'});
          await writeFile('dist/visual/era5-pressure-year-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
          await driver.executeScript(`
            const level=document.querySelector('#era5-archive-level');level.value='500';level.dispatchEvent(new Event('change'));
            const variable=document.querySelector('#era5-archive-variable');variable.value='temperature';variable.dispatchEvent(new Event('change'));
          `);
          await driver.wait(()=>driver.executeScript('return document.querySelector("#era5-archive-days").getAttribute("aria-busy") === "false"'),5000);
          const filtered = await driver.executeScript(`
            const grid=document.querySelector('#era5-archive-days');
            const complete=grid.querySelector('[data-era5-day="2024-01-01"]').classList.contains('complete');
            const level=document.querySelector('#era5-archive-level');level.value='850';level.dispatchEvent(new Event('change'));
            return {complete,partial:grid.querySelector('[data-era5-day="2024-01-01"]').classList.contains('partial'),requests:window.era5ArchiveRequests.length};
          `);
          assert.deepEqual(filtered,{complete:true,partial:true,requests:3},'the hPa filter should use the loaded summary');
          await driver.executeScript(`document.querySelector('#era5-archive-days [data-era5-day="2024-01-01"]').click()`);
          await driver.wait(()=>driver.executeScript('return document.querySelectorAll(".era5-archive-hour").length===24'),5000);
          const calendar=await driver.executeScript(`
            const grid=document.querySelector('#era5-archive-days'), day=key=>grid.querySelector('[data-era5-day="'+key+'"]');
            const first=day('2024-01-01').getBoundingClientRect(), next=day('2024-01-08').getBoundingClientRect();
            return {days:grid.querySelectorAll('[data-era5-day]').length, size:[first.width,first.height], gap:next.left-first.right,
              partial:day('2024-01-01').classList.contains('partial'),full:day('2024-02-29').classList.contains('complete'),
              empty:day('2024-01-02').classList.contains('missing'),
              hours:document.querySelectorAll('.era5-archive-hour .complete').length,
              tabbable:grid.querySelectorAll('[data-era5-day][tabindex="0"]').length};
          `);
          assert.deepEqual(calendar,{days:366,size:[12,12],gap:3,partial:true,full:true,empty:true,hours:12,tabbable:1});
          assert.equal(await driver.executeScript('return window.era5ArchiveRequests.at(-1)'),
            '/api/v1/era5/daily?variable=temperature&day=2024-01-01');
        }
        if (mode==='monitor') {
          const monitor=await driver.executeScript('return [...document.querySelectorAll("#era5-monitor-panel li span, #era5-monitor-panel p")].filter(n=>n.getClientRects().length).map(n=>({text:n.textContent,size:parseFloat(getComputedStyle(n).fontSize)}))');
          assert.ok(monitor.some(node=>node.text.includes('CDS 排队')) && monitor.some(node=>node.text.includes('GEE 取数中')));
          assert.ok(monitor.some(node=>node.text.includes('ADS 排队')));
          assert.ok(monitor.some(node=>node.text.includes('GEE 2 / 64 批在途 · CDS 2 / 64 批在途')));
          const pages = await driver.executeScript('return {visible:!document.querySelector("#reanalysis-pages").hidden,prev:document.querySelector("#reanalysis-page-prev").disabled,next:document.querySelector("#reanalysis-page-next").disabled}');
          assert.deepEqual(pages, {visible:true,prev:true,next:false});
          assert.ok(monitor.every(node=>node.size===13),'ERA5 queue typography differs from the portal');
          assert.equal(await driver.executeScript('const n=document.querySelector("#era5-gee-title");return n.scrollWidth<=n.clientWidth'),true);
          const detail = await driver.executeAsyncScript(`
            const finish=arguments[arguments.length-1];
            return window.era5OrderDetailFixture().then(finish, error=>finish({error:String(error)}));
          `);
          assert.deepEqual(detail,{open:true, title:'订单 #101', details:true});
          await driver.wait(()=>driver.executeScript('return getComputedStyle(document.querySelector("#era5-order-dialog")).opacity==="1"'),2000);
          await writeFile('dist/visual/era5-order-detail-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
          await driver.executeScript('document.querySelector("#era5-order-dialog").close()');
        }
      }
      if(view==='catalog-view') {
        const catalog=await driver.executeScript('return window.catalogFixture()');
        assert.equal(catalog.satellites,2);assert.equal(catalog.products,1);
        assert.ok(catalog.link.startsWith('https://storage.googleapis.com/'));
      }
      const metrics = await driver.executeScript(`
        const bad = [];
        for (const node of document.querySelectorAll('.view.active button,.view.active input,.view.active select')) {
          const box = node.getBoundingClientRect();
          if (box.width && box.height && box.width < 8 && !node.classList.contains('band-slot')) bad.push(node.id||node.className);
        }
        return {width:innerWidth,scroll:document.documentElement.scrollWidth,bad};
      `);
      assert.ok(metrics.scroll<=metrics.width+1,view+' '+mode+' overflows: '+JSON.stringify(metrics));
      assert.deepEqual(metrics.bad,[],view+' has collapsed controls');
      if (view === 'downloads-view') {
        const transfers = await driver.executeScript(`
          const list = document.querySelector('#download-providers');
          const heads = [...list.querySelectorAll('thead th')];
          const rows = [...list.querySelectorAll('tbody tr')];
          const columns = heads.map(head=>head.getBoundingClientRect().left);
          const layout = rows.map(row => {
            const cells = [...row.children], boxes = cells.map(cell=>cell.getBoundingClientRect());
            return {cells:cells.length,columns:boxes.map(box=>box.left),
              oneLine:boxes.every(box=>box.height < 44),
              clipped:cells.filter(cell=>cell.scrollWidth > cell.clientWidth+1).map(cell=>cell.textContent)};
          });
          const narrow = list.scrollWidth > list.clientWidth;
          if (narrow) list.scrollLeft = 75;
          const before = list.scrollLeft;
          window.updateArchiveTransferFixture();
          const after = list.scrollLeft;
          list.scrollLeft = 0;
          const value = label => list.querySelector('tbody tr:last-child').children[heads.findIndex(head=>head.textContent===label)].textContent;
          return {layout,narrow,before,after,columns,
                  chartRate:document.querySelector('#download-chart-rate-now').textContent,
                  providerRate:value('速度'),archiveChecks:value('归档核销')};
        `);
        assert.equal(transfers.layout.length,2);
        assert.ok(transfers.layout.every(row=>row.cells===11),JSON.stringify(transfers));
        for (const row of transfers.layout) assert.deepEqual(row.columns,transfers.columns);
        assert.ok(transfers.layout.every(row=>row.oneLine&&!row.clipped.length),JSON.stringify(transfers));
        assert.equal(transfers.chartRate,'4.0 MiB/s');
        assert.equal(transfers.providerRate,'3.0 MiB/s');
        assert.equal(transfers.archiveChecks,'3,669');
        if (width<550) assert.ok(transfers.narrow&&transfers.before>0);
        assert.equal(transfers.after,transfers.before);
        const filterLayout=await driver.executeScript('return window.downloadFilterLayoutFixture()');
        const expectedColumns=filterLayout.width<=290?1:filterLayout.width<=480?2:filterLayout.width<=780?3:5;
        assert.equal(filterLayout.columns,expectedColumns,'responsive product facets: '+JSON.stringify(filterLayout));
        assert.ok(filterLayout.collapsed && filterLayout.expanded && filterLayout.closedAgain,JSON.stringify(filterLayout));
        assert.equal(filterLayout.initial,5,JSON.stringify(filterLayout));
        assert.equal(filterLayout.count,10,'ten product facets required: '+JSON.stringify(filterLayout));
        assert.ok(filterLayout.rows.every(row=>row.equal),'facet columns have uneven widths: '+JSON.stringify(filterLayout));
        if (filterLayout.columns===5) {
          assert.deepEqual(filterLayout.rows.map(row=>row.count),[5,5],'five-by-two desktop facet layout');
          assert.deepEqual(filterLayout.labels.slice(0,5),['数据源','卫星','传感器','级别','产品']);
          assert.deepEqual(filterLayout.labels.slice(5),['版本','区域','标称分辨率','时间组织形式','产品类别']);
        }
        const earthcareFilters=await driver.executeScript('return window.earthcareFilterLayoutFixture()');
        assert.ok(earthcareFilters.width > 0 && earthcareFilters.right <= earthcareFilters.viewport, JSON.stringify(earthcareFilters));
        assert.ok(['分发渠道','访问集合'].every(label=>earthcareFilters.labels.includes(label)), JSON.stringify(earthcareFilters));
        assert.deepEqual(earthcareFilters.popup,{timeline:true,open:true,codes:['','BD'],fits:true});
        assert.ok(earthcareFilters.shortFits && earthcareFilters.rationaleFits && earthcareFilters.collapsed,JSON.stringify(earthcareFilters));
        assert.equal(earthcareFilters.segmentsFit,'BA,BA,BB,BB,空,BC,BD',JSON.stringify(earthcareFilters));
        assert.equal(earthcareFilters.focused,'JAXA G-Portal');
        assert.deepEqual(earthcareFilters.offline,{disabled:true,text:'JAXA G-Portal（暂时下线）'});
        const has=(fields,label)=>fields.some(text=>text.startsWith(label));
        assert.ok(has(earthcareFilters.maapFields,'可用基线') && !has(earthcareFilters.maapFields,'处理版本'),JSON.stringify(earthcareFilters));
        assert.ok(has(earthcareFilters.jaxaFields,'处理版本') && !has(earthcareFilters.jaxaFields,'可用基线'),JSON.stringify(earthcareFilters));
        assert.equal(earthcareFilters.version,'vCb');
        assert.deepEqual(earthcareFilters.products,['earthcare:GPortal:AC__TC__2B']);
        const picker = await driver.executeScript(`
          const $=selector=>document.querySelector(selector);
          const checked=[...document.querySelectorAll('[data-download-product]:checked')].map(node=>node.dataset.downloadProduct);
          const panels=[...document.querySelectorAll('.download-product-panel')].map(node=>node.getBoundingClientRect());
          const row=$('.download-product-row'),rowBox=row.getBoundingClientRect();
          return {checked,selected:$('#dl-basket-count').textContent,results:$('#dl-filtered-count').textContent,
            stacked:panels[1].top>=panels[0].bottom,aligned:Math.abs(panels[1].left-panels[0].left)<1,
            cardHeight:rowBox.height,fontSize:parseFloat(getComputedStyle($('.download-product-name')).fontSize),
            tagCount:row.querySelectorAll('.download-product-tag').length,
            versionTag:!!row.querySelector('.download-product-tag[title^="版本："]'),
            nameBelow:row.querySelector('.download-product-name').getBoundingClientRect().top>=row.querySelector('.download-product-line').getBoundingClientRect().bottom,
            nameClipped:row.querySelector('.download-product-name').scrollWidth>row.querySelector('.download-product-name').clientWidth+1,
            legacy:!!document.querySelector('#dl-extra-products,#download-batches,#download-requests')};
        `);
        assert.equal(picker.checked.length,2);
        assert.equal(picker.selected,'2');
        assert.equal(picker.results,'3');
        assert.equal(picker.legacy,false);
        assert.equal(picker.stacked,true);
        assert.equal(picker.aligned,true);
        assert.ok(picker.fontSize<=12);
        assert.equal(picker.tagCount,7);
        assert.equal(picker.versionTag,false);
        assert.equal(picker.nameBelow,true);
        assert.equal(picker.nameClipped,false);
        await driver.executeScript('window.downloadFamilyFixture()');
        const family = By.css('#dl-product-results .download-product-family');
        const summary = By.css('#dl-product-results .download-product-family-summary');
        await (await driver.findElement(summary)).sendKeys(Key.ENTER);
        assert.equal(await (await driver.findElement(family)).getProperty('open'),true);
        const cards = await driver.executeScript(`
          const selectors = ['#dl-product-results > .download-product-row','.download-product-family-summary',
            '.download-product-family-options .download-product-row'];
          return selectors.map(selector=>{
            const node=document.querySelector(selector), style=getComputedStyle(node);
            const name=node.querySelector('.download-product-name'), tags=node.querySelector('.download-product-line');
            return {design:[style.borderTopWidth,style.borderLeftWidth,style.borderRadius,style.padding,getComputedStyle(name).fontSize],
              nameBelow:name.getBoundingClientRect().top>=tags.getBoundingClientRect().bottom,
              clipped:name.scrollWidth>name.clientWidth+1};
          });
        `);
        assert.deepEqual(cards.map(card=>card.design),[cards[0].design,cards[0].design,cards[0].design]);
        assert.ok(cards.every(card=>card.nameBelow&&!card.clipped),JSON.stringify(cards));
        const d2 = By.css('[data-download-product="calipso:d2"]');
        await (await driver.findElement(d2)).click();
        assert.equal(await (await driver.findElement(d2)).isSelected(),true);
        assert.equal(await (await driver.findElement(family)).getProperty('open'),true);
        await driver.executeScript('return window.styleFixture("downloads-view","year",arguments[0])',width>820);
        const queue=await driver.executeScript(`
          const card=document.querySelector('#download-tasks .download-queue-card');
          const toggle=card.querySelector('.download-queue-toggle');
          const title=toggle.querySelector('.download-queue-title');
          const before={height:toggle.getBoundingClientRect().height,
            details:getComputedStyle(card.querySelector('.download-queue-details')).display,
            nowrap:getComputedStyle(title).whiteSpace};
          toggle.click();before.expanded=toggle.getAttribute('aria-expanded')==='true';
          before.after=card.getBoundingClientRect().height;toggle.click();
          return before;
        `);
        assert.ok(queue.height<=40.1,'collapsed task exceeds one row: '+JSON.stringify(queue));
        assert.equal(queue.nowrap,'nowrap');assert.equal(queue.details,'none');
        assert.equal(queue.expanded,true);assert.ok(queue.after>queue.height+10);
        if ([320,390,1440].includes(width)) {
          await driver.executeScript('window.legacyQueueFixture()');
          const legacy=await driver.executeScript(`
            const cards=[...document.querySelectorAll('#download-tasks .download-queue-card')];
            const [group,old]=cards, a=group.querySelector('button'),b=old.querySelector('button');
            const heights=cards.map(card=>card.querySelector('button').getBoundingClientRect().height);
            b.click();const first=[a.getAttribute('aria-expanded'),b.getAttribute('aria-expanded')];
            const progress=old.querySelector('progress.download-task-progress');
            const fileProgress={value:progress.value,max:progress.max,height:progress.getBoundingClientRect().height};
            a.click();const second=[a.getAttribute('aria-expanded'),b.getAttribute('aria-expanded')];
            b.click();const third=[a.getAttribute('aria-expanded'),b.getAttribute('aria-expanded')];
            return {heights,first,second,third,fileProgress,text:old.textContent,links:old.querySelectorAll('a').length,page:document.querySelector('#download-page-current').textContent};
          `);
          assert.ok(legacy.heights.every(height=>height<=40.1),JSON.stringify(legacy));
          assert.deepEqual(legacy.first,['false','true']);assert.deepEqual(legacy.second,['true','true']);assert.deepEqual(legacy.third,['true','false']);
          assert.match(legacy.text,/历史请求 #7/);assert.match(legacy.text,/传输中/);assert.match(legacy.text,/2 \/ 9 个文件/);
          assert.deepEqual(legacy.fileProgress,{value:2,max:9,height:5});
          assert.equal(legacy.links,0);assert.equal(legacy.page,'第 2 / 2 页');
          await driver.executeScript("document.querySelector('#download-tasks').scrollIntoView({block:'center'})");
          await writeFile('dist/visual/download-legacy-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
          await driver.executeScript('return window.styleFixture("downloads-view","year",arguments[0])',width>820);
        }
        if(width>=1000)assert.ok(picker.cardHeight<=60,'product card is not compact: '+JSON.stringify(picker));
        const initial = await driver.executeScript(`const $=selector=>document.querySelector(selector);return {
          task:$('#download-timezone').value,monitor:$('#download-monitor-timezone').value,
          request:$('#download-tasks').textContent,
          axis:[...document.querySelectorAll('#download-chart-rate .plot-time span')].map(node=>node.textContent)
        }`);
        assert.equal(initial.task, 'UTC');
        assert.equal(initial.monitor, 'BJT');
        assert.match(initial.request, /2026-12-31 20:00 UTC/);
        assert.ok(initial.axis.length === 2 && initial.axis.every(value => value.endsWith(' BJT')));
        const changed = await driver.executeScript(`
          const $=selector=>document.querySelector(selector);
          $('#download-timezone').value='BJT';
          $('#download-timezone').dispatchEvent(new Event('change'));
          return {request:$('#download-tasks').textContent,
            label:$('#dl-start-label').textContent,
            axis:[...document.querySelectorAll('#download-chart-rate .plot-time span')].map(node=>node.textContent)};
        `);
        assert.match(changed.request, /2027-01-01 04:00 BJT/);
        assert.equal(changed.label, '开始日期（BJT）');
        assert.deepEqual(changed.axis, initial.axis);
        const monitorChanged = await driver.executeScript(`
          const $=selector=>document.querySelector(selector);
          $('#download-monitor-timezone').value='UTC';
          $('#download-monitor-timezone').dispatchEvent(new Event('change'));
          return {request:$('#download-tasks').textContent,
            axis:[...document.querySelectorAll('#download-chart-rate .plot-time span')].map(node=>node.textContent)};
        `);
        assert.equal(monitorChanged.request, changed.request);
        assert.ok(monitorChanged.axis.every(value => value.endsWith(' UTC')));
        await driver.executeScript(`
          for(const [id,value] of [['download-timezone','UTC'],['download-monitor-timezone','BJT']]) {
            const node=document.getElementById(id);node.value=value;node.dispatchEvent(new Event('change'));
          }
        `);
        const confirmation=await driver.executeScript('return window.downloadConfirmationFixture(true)');
        assert.equal(confirmation.open,true);
        assert.match(confirmation.content,/GOES-18/);
        assert.match(confirmation.content,/Aqua/);
        assert.match(confirmation.content,/约 500 MB（官方样本）/);
        assert.equal(confirmation.estimate,'约 1 GB');
        assert.equal(confirmation.ready,true);
        assert.ok(confirmation.left>=0&&confirmation.right<=confirmation.width+1,'task confirmation exceeds viewport');
        assert.ok(confirmation.scroll<=confirmation.client+1,'task confirmation has horizontal overflow');
        await writeFile('dist/visual/download-task-confirm-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
        await driver.executeScript('return window.downloadConfirmationFixture(false)');
        const dismissal=await driver.executeScript(`
          const filter=document.querySelector('.download-filter');
          filter.querySelector('summary').click();
          const opened=filter.open;
          document.querySelector('#downloads-view h2').click();
          const outside=!filter.open;
          filter.querySelector('summary').click();
          window.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape'}));
          return {opened,outside,escape:!filter.open};
        `);
        assert.deepEqual(dismissal,{opened:true,outside:true,escape:true});
        const expander=await driver.executeScript(`
          const editor=document.querySelector('[data-download-options]');
          const button=editor.querySelector('summary');
          button.click();
          const opened=editor.open;
          button.click();return {opened,closed:!editor.open};
        `);
        assert.equal(expander.opened,true);assert.equal(expander.closed,true);
        const temporal=await driver.executeScript('return window.downloadTemporalFixture()');
        assert.deepEqual(temporal.overflow,[],'product controls exceed card');
        assert.equal(temporal.periodClock,false);
        assert.equal(temporal.monthly,'select-one');assert.equal(temporal.observation,'datetime-local');
        await driver.executeScript("document.querySelector('#dl-selected-products').scrollIntoView({block:'start'})");
        await writeFile('dist/visual/download-product-options-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
        assert.deepEqual(await driver.executeScript('return window.downloadSharedFixture(true)'),{time:true,band:true});
        await driver.executeScript(`
          const band=document.querySelector('[data-shared-option="band"]');band.value='2';band.dispatchEvent(new Event('change',{bubbles:true}));
          const time=document.querySelector('[data-shared-option="mode"]');time.value='custom';time.dispatchEvent(new Event('change',{bubbles:true}));
          for (const value of ['00:10','12:00']) {
            const clock=document.querySelector('[data-shared-times] [data-download-slot]');clock.value=value;
            document.querySelector('[data-shared-times] [data-download-time-add]').click();
          }
        `);
        const shared=await driver.executeScript('return window.downloadConfirmationFixture(true)');
        assert.equal(shared.open,true);assert.match(shared.content,/00:10、12:00/);assert.match(shared.content,/0.64 µm/);
        await driver.executeScript('return window.downloadConfirmationFixture(false)');
        assert.deepEqual(await driver.executeScript('return window.downloadSharedFixture(false)'),{time:false,band:false});
        if (width === 390 || width === 1440) {
          await driver.executeScript('window.granuleFixtureSetup()');
          assert.match(await driver.executeScript('return document.querySelector(".download-granules [role=status]").textContent'),/正在查询/);
          await driver.executeScript(`window.__respond({ok:true,json:async()=>({granules:Array.from({length:40},(_,i)=>({id:'group-'+i,start:'2026-12-31T00:02:30.123Z'}))})})`);
          await driver.wait(() => driver.executeScript('return !!document.querySelector("[data-granule-index]")'),5000);
          await driver.executeScript('document.querySelector(".download-granule-list").scrollTop=100');
          const checkbox=await driver.findElement(By.css('[data-granule-index="30"]'));
          await checkbox.sendKeys(Key.SPACE);
          assert.equal(await driver.executeScript('return document.querySelector("[data-granule-index=\\"30\\"]").checked'),true);
          assert.ok(await driver.executeScript('return document.querySelector(".download-granule-list").scrollTop > 0'));
          await checkbox.sendKeys(Key.TAB,Key.SPACE);
          assert.equal(await driver.executeScript('return document.querySelector("[data-granule-index=\\"31\\"]").checked'),true);
          assert.match(await driver.executeScript('return document.querySelector(".download-options-summary").textContent'),/2 个实际可用场景/);
          assert.match(await driver.executeScript('return document.querySelector(".download-granules").textContent'),/查询日期（UTC）/);
          await driver.executeScript("document.querySelector('.download-granules').scrollIntoView({block:'center'})");
          const bounds=await driver.executeScript(`const r=document.querySelector('.download-granules').getBoundingClientRect();return {left:r.left,right:r.right,width:innerWidth,scroll:document.querySelector('.download-granules').scrollWidth,client:document.querySelector('.download-granules').clientWidth}`);
          assert.ok(bounds.left>=0 && bounds.right<=bounds.width+1 && bounds.scroll<=bounds.client+1,JSON.stringify(bounds));
          const row=await driver.executeScript(`const l=document.querySelector('.download-granule-list label'), c=l.querySelector('input'), t=l.querySelector('span');const a=l.getBoundingClientRect(),b=c.getBoundingClientRect(),d=t.getBoundingClientRect();return {row:a.height,checkboxWidth:b.width,checkboxHeight:b.height,textWidth:d.width,textHeight:d.height,text:t.textContent}`);
          assert.ok(row.checkboxWidth<=20 && row.checkboxHeight<=20 && row.row<=36 && row.textWidth>=120 && row.textHeight<=24,JSON.stringify(row));
          await writeFile('dist/visual/download-granules-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
          await driver.executeScript('return window.granuleFixtureSubmit()');
          assert.match(await driver.executeScript('return document.querySelector("#dl-confirm-summary").textContent'),/2 个实际可用场景/);
          await writeFile('dist/visual/download-granules-confirm-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
          await driver.executeScript(`document.querySelector('#download-confirm').close();
            window.fetch=async()=>({ok:false,status:429});document.querySelector('[data-granule-load]').click();`);
          await driver.wait(()=>driver.executeScript('return document.querySelector(".download-granules [role=status]").textContent.includes("繁忙")'),5000);
          await driver.executeScript(`window.fetch=async()=>({ok:false,status:500});document.querySelector('[data-granule-load]').click();`);
          await driver.wait(()=>driver.executeScript('return document.querySelector(".download-granules [role=status]").textContent.includes("失败")'),5000);
          await driver.executeScript(`window.fetch=async()=>({ok:true,json:async()=>({granules:[]})});document.querySelector('[data-granule-load]').click();`);
          await driver.wait(()=>driver.executeScript('return document.querySelector(".download-granules [role=status]").textContent.includes("无可用")'),5000);
          await driver.executeScript('window.fetch=window.__oldFetch');
        }
        if ([320,390,1440].includes(width)) {
          await driver.executeScript('window.regionalFixtureSetup()');
          assert.match(await driver.executeScript('return document.querySelector(".download-granules").textContent'),/时段（UTC）/);
          assert.equal(await driver.executeScript('return document.querySelector("[data-granule-time]").step'),'600');
          assert.ok(await driver.executeScript('return !!document.querySelector("[data-granule-cancel]")'));
          await driver.executeScript('document.querySelector("[data-granule-cancel]").click()');
          assert.match(await driver.executeScript('return document.querySelector(".download-granules [role=status]").textContent'),/查询已取消/);
          await driver.executeScript('document.querySelector("[data-granule-load]").click()');
          await driver.executeScript(`window.__respond({ok:true,json:async()=>({granules:[{id:'regional',start:'2026-12-31T00:09:59.250Z',end:'2026-12-31T00:10:12.500Z'}]})})`);
          await driver.wait(()=>driver.executeScript('return !!document.querySelector("[data-granule-index]")'),5000);
          const regionalBox=await driver.findElement(By.css('[data-granule-index]'));await regionalBox.sendKeys(Key.SPACE);
          await driver.executeScript("document.querySelector('.download-granules').scrollIntoView({block:'center'})");
          const regionalBounds=await driver.executeScript(`const e=document.querySelector('.download-granules'),r=e.getBoundingClientRect();return {left:r.left,right:r.right,width:innerWidth,scroll:e.scrollWidth,client:e.clientWidth}`);
          assert.ok(regionalBounds.left>=0 && regionalBounds.right<=regionalBounds.width+1 && regionalBounds.scroll<=regionalBounds.client+1,JSON.stringify(regionalBounds));
          await writeFile('dist/visual/download-regional-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
          await driver.executeScript('return window.granuleFixtureSubmit()');
          assert.match(await driver.executeScript('return document.querySelector("#dl-confirm-summary").textContent'),/1 个实际可用场景/);
          await driver.executeScript('document.querySelector("#download-confirm").close();window.fetch=window.__oldFetch');
        }
      }
      if (['month','era5','form'].includes(mode)||view==='monitor-view'||view==='downloads-view'||view==='era5-view'||(view==='calendar-view'&&mode==='year')) {
        await writeFile('dist/visual/'+view+'-'+mode+'-'+width+'.png',Buffer.from(await viewportScreenshot(),'base64'));
      }
      console.log('Layout OK:',width,view,mode);
    }
  }
  if (!focused) {
  await driver.switchTo().defaultContent();
  await driver.manage().window().setRect({width:2560,height:900});
  await driver.get(base);
  await driver.wait(() => driver.executeScript('return window.styleFixtureReady===true'),10000);
  await driver.executeScript('return window.styleFixture("calendar-view","year",false)');
  const wideCalendar = await driver.executeScript(`
    const view=document.querySelector("#calendar-view").getBoundingClientRect();
    const header=document.querySelector("#calendar-view>.page-header").getBoundingClientRect();
    const card=document.querySelector("#calendar-view>.calendar-card").getBoundingClientRect();
    const grid=document.querySelector("#year-grid").getBoundingClientRect();
    return {viewWidth:view.width,headerWidth:header.width,cardWidth:card.width,gridWidth:grid.width,viewport:innerWidth,
      viewLeft:view.left,headerLeft:header.left,cardLeft:card.left,
      viewRight:view.right,headerRight:header.right,cardRight:card.right,
      sidebar:parseFloat(getComputedStyle(document.body).getPropertyValue("--sidebar-width"))||0};
  `);
  assert.ok(Math.abs(wideCalendar.viewWidth-1600)<1,'2K calendar view is not 1600px wide: '+JSON.stringify(wideCalendar));
  assert.ok(Math.abs(wideCalendar.headerWidth-wideCalendar.cardWidth)<1,'2K header/card widths differ: '+JSON.stringify(wideCalendar));
  assert.ok(Math.abs(wideCalendar.headerLeft-wideCalendar.cardLeft)<1 &&
    Math.abs(wideCalendar.headerRight-wideCalendar.cardRight)<1,'2K header/card edges differ: '+JSON.stringify(wideCalendar));
  assert.ok(Math.abs(wideCalendar.gridWidth-wideCalendar.cardWidth)<1,'2K year grid does not fill calendar card: '+JSON.stringify(wideCalendar));
  await writeFile('dist/visual/calendar-view-year-2560.png',Buffer.from(await driver.takeScreenshot(),'base64'));
  for (const height of [240,480]) {
    await openViewport(390,height,base+'/');
    await driver.wait(() => driver.executeScript('return window.styleFixtureReady===true'),10000);
    assert.equal(await driver.executeScript('return innerHeight'),height,'short-window content height was not set');
    await driver.executeScript('return window.styleFixture("calendar-view","year",false)');
    for (const expanded of [false,true]) {
      const footer=await driver.executeScript('return window.sidebarFooterFixture(arguments[0])',expanded);
      assert.equal(footer.textLines,1,'short-window logout wrapped: '+JSON.stringify(footer));
      assert.ok(footer.buttonRight<=footer.sidebarRight,'short-window logout escapes sidebar');
      assert.ok(footer.buttonBottom<=Math.min(footer.sidebarBottom,footer.viewportHeight),'short-window logout is clipped: '+JSON.stringify(footer));
      await writeFile('dist/visual/sidebar-footer-'+height+'-'+(expanded?'expanded':'collapsed')+'.png',Buffer.from(await viewportScreenshot(),'base64'));
    }
  }
  }
} finally {
  try {if(driver) await driver.quit();}
  finally {
    try { await new Promise(resolve => server.close(resolve)); }
    finally { await geckodriverLog?.close(); }
  }
}
