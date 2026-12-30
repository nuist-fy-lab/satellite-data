import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';

const app = (await readFile(new URL('./static/app.js', import.meta.url), 'utf8')).replace(/\nboot\(\);\s*$/, '\n');
const css = await readFile(new URL('./static/styles.css', import.meta.url), 'utf8');

test('EarthCARE lists open collections until another collection is picked', async () => {
  const h = harness();
  const key = series => 'earthcare:' + series + ':AC__TC__2B';
  const open = key('EarthCAREL2Validated_MAAP'), calval = key('EarthCAREL2InstChecked_MAAP'), commissioning = key('EarthCAREL2Products_MAAP');
  h.run(`const ec = {source_id:'earthcare',satellite:'EarthCARE',data_type:'AC__TC__2B',version:'2.0',
      collection_family:'EarthCAREL2:AC__TC__2B',processing_baselines:['BC'],time_profile:{kind:'observation'}};
    state.downloads.catalog=[
      {...ec,product_key:'${commissioning}',metadata:{access_class:'commissioning'}},
      {...ec,product_key:'${calval}',metadata:{access_class:'calval'}},
      {...ec,product_key:'${open}',metadata:{access_class:'open'}},
      {...ec,product_key:'earthcare:EarthCAREL2InstChecked_MAAP:CPR_APC_2A',data_type:'CPR_APC_2A',collection_family:'',metadata:{access_class:'calval'}},
      {product_key:'modis:c61',data_type:'MYD03',version:'6.1',version_alternatives:[{product_key:'modis:c7'}]},
      {product_key:'modis:c7',data_type:'MYD03',version:'7',version_alternatives:[{product_key:'modis:c61'}]},
    ];refreshDownloadFilters();`);
  const results = () => h.element('#dl-product-results').innerHTML;
  const pick = h.context.changeDownloadCollection;
  assert.equal(h.element('#dl-filtered-count').textContent, '2');
  assert.match(results(), /data-download-product="earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B".*公开集合/);
  assert.doesNotMatch(results(), /Cal\/Val|Commissioning/);
  assert.match(results(), /版本 6\.1/);
  // The other collections stay available as choices.
  const filters = h.element('#dl-filters').innerHTML;
  assert.match(filters, /访问集合：公开集合".*value="EarthCAREL2Validated_MAAP" checked>.*公开集合.*value="EarthCAREL2InstChecked_MAAP">.*Cal\/Val.*value="EarthCAREL2Products_MAAP">.*Commissioning/);
  assert.doesNotMatch(filters, /data-download-filter-clear="collection"/);
  assert.doesNotMatch(filters, /CPR_APC_2A/);
  h.element('#dl-search').value = 'CPR_APC_2A';
  h.context.renderDownloadSelection();
  assert.match(results(), /所选集合中没有匹配的产品/);
  pick('EarthCAREL2InstChecked_MAAP', true);
  assert.match(results(), /data-download-product="earthcare:EarthCAREL2InstChecked_MAAP:CPR_APC_2A"/);
  h.element('#dl-search').value = '';

  pick('EarthCAREL2Products_MAAP', true);
  assert.match(results(), /download-product-family-summary.*3 个集合/);
  assert.match(h.element('#dl-filters').innerHTML, /访问集合：公开集合、Cal\/Val、Commissioning"/);
  pick('EarthCAREL2Validated_MAAP', false);
  assert.match(results(), /2 个集合/);
  assert.doesNotMatch(results(), /公开集合/);
  pick('EarthCAREL2InstChecked_MAAP', false);
  pick('EarthCAREL2Products_MAAP', false);
  assert.match(h.element('#dl-filters').innerHTML, /访问集合：未选择"/);
  pick('EarthCAREL2Validated_MAAP', true);
  assert.equal(h.run('state.downloads.filters.collection.size'), 0, 'back to the default');
  h.context.selectDownloadResults(true);
  assert.deepEqual([...h.run('state.downloads.selectedProducts')].sort(), [open, 'modis:c61', 'modis:c7']);
  h.context.selectDownloadProduct('modis:c61', false);
  h.context.selectDownloadProduct('modis:c7', false);

  // An order reads only the open collection unless the user widens it.
  h.element('#dl-start').value = h.element('#dl-end').value = '2026-07-12';
  h.context.changeDownloadProductOption(open, 'processing-baseline', 'BC');
  await h.context.submitDownload({preventDefault() {}});
  assert.equal(h.run(`state.downloads.confirmation.payload.options['${open}'].related_collections`), undefined);
  assert.match(h.element('#dl-selected-products').innerHTML, /同时查找 Cal\/Val 和 Commissioning 集合/);
  h.context.closeDownloadConfirmation();
  h.context.changeDownloadProductOption(open, 'related-collections', '', true);
  await h.context.submitDownload({preventDefault() {}});
  const option = h.run(`state.downloads.confirmation.payload.options['${open}']`);
  assert.equal(option.related_collections, true);
  assert.equal(option.baseline_mode, 'uniform');
  assert.deepEqual([...option.processing_baselines], ['BC']);
  assert.equal(option.processing_baseline, undefined);
  assert.match(option.baseline_revision, /^rev-uniform-BC-/);
});

test('CALIPSO releases remain selectable in one group', () => {
  const h = harness();
  h.run(`const release = {source_id:'calipso',satellite:'CALIPSO',instrument:'CALIPSO',level:'L2',data_type:'CER_CCCM_Aqua-FM3-MODIS-CAL-CS'};
    state.downloads.catalog=[
      {...release,product_key:'calipso:d1',version:'RelD1',display_name:'CCCM Merged Release D1',version_alternatives:[{product_key:'calipso:d2',version:'RelD2'}]},
      {...release,product_key:'calipso:d2',version:'RelD2',display_name:'CCCM Merged Release D2',version_alternatives:[{product_key:'calipso:d1',version:'RelD1'}]},
    ];renderDownloadSelection();`);
  assert.equal(h.element('#dl-filtered-count').textContent, '1');
  assert.match(h.element('#dl-product-results').innerHTML, /download-product-family-summary.*2 个版本.*CCCM Merged.*版本 RelD1.*CCCM Merged Release D1.*版本 RelD2.*CCCM Merged Release D2/);
  h.context.selectDownloadResults(true);
  assert.equal(h.run('state.downloads.selectedProducts.size'), 2);
});

test('EarthCARE filters keep distributor, collection and file processing version independent', async () => {
  const h = harness();
  const open = 'earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B';
  const calval = 'earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B';
  const jaxa = 'earthcare:GPortal:AC__TC__2B';
  h.run(`offlineDistributors.clear();
    const product = {source_id:'earthcare', satellite:'EarthCARE', data_type:'AC__TC__2B', time_profile:{kind:'observation'}};
    const maap = {...product, collection_family:'EarthCAREL2:AC__TC__2B'};
    state.downloads.catalog=[
      {...maap, product_key:'${open}', version:'4.0', processing_baselines:['BD'], metadata:{distributor:'ESA MAAP', access_class:'open'}},
      {...maap, product_key:'${calval}', version:'2.0', processing_baselines:['CB'], metadata:{distributor:'ESA MAAP', access_class:'calval'}},
      {...product, product_key:'${jaxa}', processing_versions:['vCb'], metadata:{distributor:'JAXA G-Portal', official_id:'16042001'}},
    ];
    state.downloads.filters.source=new Set(['earthcare']);`);
  h.context.changeDownloadDistributor('');
  h.run("state.downloads.filters.collection=new Set(['EarthCAREL2InstChecked_MAAP']);");
  h.context.refreshDownloadFilters();
  const filters = h.element('#dl-filters').innerHTML;
  assert.match(filters, /分发渠道.*ESA MAAP.*JAXA G-Portal/);
  assert.match(filters, /访问集合.*value="16042001" checked>.*Cal\/Val<small[^>]*>EarthCAREL2InstChecked_MAAP</);
  assert.match(filters, /目录版本.*value="2\.0".*value="4\.0"/);
  assert.match(filters, /可用基线<\/span><button[^>]*aria-haspopup="dialog"[^>]*data-maap-key=""/);
  assert.match(filters, /处理版本<select[^>]*>.*value="vCb"/);
  h.context.selectDownloadProduct(open, true);
  h.run("state.downloads.filters.version=new Set(['2.0']);");
  h.context.refreshDownloadFilters();
  assert.match(h.element('#dl-product-results').innerHTML, /EarthCAREL2InstChecked_MAAP/);
  assert.doesNotMatch(h.element('#dl-product-results').innerHTML, /EarthCAREL2Validated_MAAP/);
  h.run("state.downloads.filters.version.clear();");
  h.run(`state.downloads.filters.distributor=new Set(['ESA MAAP']);
    state.downloads.filters.collection=new Set(['EarthCAREL2InstChecked_MAAP','EarthCAREL2Validated_MAAP']);
    state.downloads.filters.processing_baseline=new Set(['CB']);`);
  h.context.refreshDownloadFilters();
  assert.deepEqual([...h.run('filteredDownloadProducts().map(p=>p.product_key)')], [calval]);
  assert.match(h.element('#dl-product-results').innerHTML, /data-download-product="earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B".*Cal\/Val/);
  assert.doesNotMatch(h.element('#dl-product-results').innerHTML, /EarthCAREL2Validated_MAAP/);
  h.context.selectDownloadProduct(open, false);
  h.context.selectDownloadResults(true);
  assert.deepEqual([...h.run('state.downloads.selectedProducts')], [calval]);
  // Selecting under a catalog baseline filter must NOT override the order mode from latest.
  assert.equal(h.run(`maapBaselineConfig(state.downloads.catalog[1]).mode`), 'latest');
  h.context.setMAAPProductBaseline(calval, {mode: 'uniform', baselines: ['CB']});
  h.run('state.downloads.filters.collection.clear()');
  h.context.changeDownloadBaseline('BD');
  assert.deepEqual([...h.run('filteredDownloadProducts().map(p=>p.product_key)')], [open]);
  assert.deepEqual([...h.run(`maapBaselineConfig(state.downloads.catalog[1]).validBaselines`)], ['CB']);
  h.context.changeDownloadBaseline('');
  assert.match(h.element('#dl-selected-products').innerHTML, /data-maap-key="earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B"/);
  assert.match(h.element('#dl-selected-products').innerHTML, /统一基线.*CB/);
  h.element('#dl-start').value = h.element('#dl-end').value = '2026-01-01';
  await h.context.submitDownload({preventDefault() {}});
  const options = h.run(`state.downloads.confirmation.payload.options['${calval}']`);
  assert.equal(options.baseline_mode, 'uniform');
  assert.deepEqual([...options.processing_baselines], ['CB']);
  assert.equal(options.processing_baseline, undefined);
  assert.equal(options.related_collections, undefined);
  assert.match(h.element('#dl-confirm-summary').innerHTML, /ESA MAAP Cal\/Val（EarthCAREL2InstChecked_MAAP）/);
  assert.match(h.element('#dl-confirm-summary').innerHTML, /统一基线.*CB/);
  assert.match(h.context.downloadTaskDetails({downloads:[{source_id:'earthcare',collection_id:calval,
    selection:options}]}), /ESA MAAP<\/span><span>Cal\/Val<\/span><span>统一基线 CB/);
  assert.match(h.context.downloadTaskDetails({downloads:[{source_id:'earthcare',collection_id:calval,
    selection:{processing_baseline:'CB'}}]}), /ESA MAAP<\/span><span>Cal\/Val<\/span><span>处理基线 CB/);
  h.run("state.downloads.filters.distributor=new Set(['JAXA G-Portal']);");
  h.context.refreshDownloadFilters();
  assert.deepEqual([...h.run('filteredDownloadProducts().map(p=>p.product_key)')], [jaxa]);
});

test('EarthCARE downloads default to MAAP and show only that channel\'s version control', () => {
  const h = harness();
  h.run(`offlineDistributors.clear();
    const ec = {source_id:'earthcare', satellite:'EarthCARE', data_type:'AC__TC__2B', time_profile:{kind:'observation'}};
    state.downloads.catalog=[
      {...ec, product_key:'earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B', processing_baselines:['BD'], metadata:{distributor:'ESA MAAP'}},
      {...ec, product_key:'earthcare:GPortal:AC__TC__2B', processing_versions:['vCb'], metadata:{distributor:'JAXA G-Portal', official_id:'16042001'}},
      {product_key:'goes18:ABI-L1b-RadF', source_id:'goes18', satellite:'GOES-18', data_type:'ABI-L1b-RadF', time_profile:{kind:'observation'}},
    ];`);
  const keys = () => [...h.run('filteredDownloadProducts().map(p=>p.product_key.split(":")[1])')];
  const html = () => h.element('#dl-filters').innerHTML;
  const source = value => { h.run(`state.downloads.filters.source=new Set(${JSON.stringify(value ? [value] : [])})`); h.context.refreshDownloadFilters(); };
  source('');
  assert.equal(keys().length, 3, 'mixed sources stay unfiltered');
  source('earthcare');
  assert.deepEqual(keys(), ['EarthCAREL2Validated_MAAP']);
  assert.match(html(), /type="radio" name="dl-distributor" data-download-filter="distributor" value="ESA MAAP" checked/);
  assert.match(html(), /可用基线/);
  assert.doesNotMatch(html(), /处理版本/);
  source('goes');
  assert.deepEqual(keys(), ['ABI-L1b-RadF'], 'the default does not follow the user to another source');
  source('earthcare');
  h.context.changeDownloadCollection('EarthCAREL2Validated_MAAP', false);
  h.context.changeDownloadDistributor('JAXA G-Portal');
  assert.deepEqual(keys(), ['GPortal'], 'a collection of the other channel is dropped');
  assert.match(html(), /处理版本<select[^>]*>.*value="vCb"/);
  assert.doesNotMatch(html(), /可用基线/);
  h.context.changeDownloadVersion('vCb');
  h.context.changeDownloadDistributor('ESA MAAP');
  assert.deepEqual(keys(), ['EarthCAREL2Validated_MAAP'], 'a hidden version no longer filters');
  h.context.changeDownloadDistributor('');
  h.context.refreshDownloadFilters();
  assert.equal(keys().length, 2, 'an explicit all is kept');
  assert.match(html(), /可用基线.*处理版本/);
});

test('JAXA downloads are greyed out while the channel is offline', () => {
  const h = harness();
  h.run(`const ec = {source_id:'earthcare', satellite:'EarthCARE', time_profile:{kind:'observation'}};
    state.downloads.catalog=[
      {...ec, data_type:'AC__TC__2B', product_key:'earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B', processing_baselines:['BD'], metadata:{distributor:'ESA MAAP'}},
      {...ec, data_type:'AUX__3D', product_key:'earthcare:GPortal:AUX__3D', processing_versions:['vCc'], metadata:{distributor:'JAXA G-Portal', official_id:'16104001'}},
    ];`);
  const keys = () => [...h.run('filteredDownloadProducts().map(p=>p.data_type)')];
  h.context.refreshDownloadFilters();
  assert.deepEqual(keys(), ['AC__TC__2B']);
  h.context.changeDownloadDistributor('');
  const html = h.element('#dl-filters').innerHTML;
  assert.deepEqual(keys(), ['AC__TC__2B'], 'choosing all does not bring JAXA back');
  assert.match(html, /<label class="offline"><input type="radio" name="dl-distributor" disabled><span>JAXA G-Portal（暂时下线）/);
  assert.doesNotMatch(html, /AUX__3D|16104001|处理版本|value="JAXA G-Portal"/);
  h.context.selectDownloadResults(true);
  assert.deepEqual([...h.run('state.downloads.selectedProducts')], ['earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B']);
});

test('actual granule snapshot retains ID and BJT instant across midnight', async () => {
  const h = harness();
  h.run(`state.downloads.catalog=[{product_key:'viirs:C3860041042-LAADS',source_id:'viirs',available_granules:true,time_profile:{kind:'observation'}}];
    state.downloads.selectedProducts=new Set(['viirs:C3860041042-LAADS']);
    state.downloads.displayZone='BJT';
    state.downloads.productOptions['viirs:C3860041042-LAADS']={granules:{selected:[{id:'viirs:g1',start:'2024-01-01T16:02:30.123Z'}]}};`);
  h.element('#dl-start').value='2024-01-02'; h.element('#dl-end').value='2024-01-02';
  await h.context.submitDownload({preventDefault(){}});
  assert.deepEqual([...h.run("state.downloads.confirmation.payload.options['viirs:C3860041042-LAADS'].granule_ids")], ['viirs:g1']);
  assert.match(h.element('#dl-confirm-summary').innerHTML,/2024-01-02 00:02:30\.123 BJT/);
  h.run("state.downloads.productOptions['viirs:C3860041042-LAADS'].granules.selected=[]");
  assert.equal(h.run("state.downloads.confirmation.payload.options['viirs:C3860041042-LAADS'].granule_ids.length"),1);
});

test('derived GOES observation submits listed group without a scan grid', async () => {
  for (const code of ['ABI-L2-ACHAF','ABI-L2-ACMF']) {
    const h=harness();
    h.run(`state.downloads.catalog=[{product_key:'goes18:${code}',source_id:'goes18',available_granules:true,time_profile:{kind:'observation'}}];state.downloads.selectedProducts=new Set(['goes18:${code}']);state.downloads.productOptions['goes18:${code}']={granules:{selected:[{id:'group',start:'2024-01-01T00:00:20.9Z'}]}}`);
    h.element('#dl-start').value='2024-01-01';h.element('#dl-end').value='2024-01-01';
    assert.match(h.context.downloadProductOptions(h.run('state.downloads.catalog[0]')),/实际可用场景/);
    await h.context.submitDownload({preventDefault(){}});
    assert.deepEqual([...h.run(`state.downloads.confirmation.payload.options['goes18:${code}'].granule_ids`)],['group']);
    assert.deepEqual([...h.run(`state.downloads.confirmation.payload.options['goes18:${code}'].times`)],[]);
    assert.match(h.element('#dl-confirm-summary').innerHTML,/00:00:20\.9 UTC/);
  }
});

test('regional real intervals use UTC query window and overlap selection', async () => {
  const h=harness(); h.context.AbortController=AbortController;h.context.URLSearchParams=URLSearchParams;
  const calls=[];h.context.fetch=async url=>{calls.push(url);return {ok:true,json:async()=>({granules:[{id:'group',start:'2024-01-01T15:59:59.250Z',end:'2024-01-01T16:00:01.500Z'}]})}};
  h.run(`state.downloads.catalog=[{product_key:'himawari9:AHI-L1b-Japan',source_id:'himawari9',available_granules:true,available_granules_window:'10m',time_profile:{kind:'observation'}}];state.downloads.selectedProducts=new Set(['himawari9:AHI-L1b-Japan']);state.downloads.displayZone='BJT'`);
  h.element('#dl-start').value='2024-01-02';h.element('#dl-end').value='2024-01-02';
  await h.context.loadDownloadGranules('himawari9:AHI-L1b-Japan','2024-01-01','00:03');assert.equal(calls.length,0);
  await h.context.loadDownloadGranules('himawari9:AHI-L1b-Japan','2024-01-01','16:00');
  assert.match(calls[0],/time=16%3A00/);
  h.run("state.downloads.productOptions['himawari9:AHI-L1b-Japan'].granules.selected=[...state.downloads.productOptions['himawari9:AHI-L1b-Japan'].granules.items]");
  await h.context.submitDownload({preventDefault(){}});
  assert.deepEqual([...h.run("state.downloads.confirmation.payload.options['himawari9:AHI-L1b-Japan'].granule_ids")],['group']);
  assert.match(h.element('#dl-confirm-summary').innerHTML,/2024-01-01 23:59:59\.25 BJT/);
  assert.match(h.element('#dl-selected-products').innerHTML,/时段（UTC）/);
});

test('stale actual granule response cannot replace the newer date', async () => {
  const h = harness(), pending = [];
  h.context.AbortController = AbortController; h.context.URLSearchParams = URLSearchParams;
  h.context.fetch = () => new Promise(resolve => pending.push(resolve));
  h.run("state.downloads.catalog=[{product_key:'viirs:C3860041042-LAADS',available_granules:true,time_profile:{kind:'observation'}}];state.downloads.selectedProducts=new Set(['viirs:C3860041042-LAADS'])");
  const first = h.context.loadDownloadGranules('viirs:C3860041042-LAADS','2024-01-01');
  const second = h.context.loadDownloadGranules('viirs:C3860041042-LAADS','2024-01-02');
  pending[1]({ok:true,json:async()=>({granules:[{id:'new',start:'2024-01-02T00:00:00Z'}]})}); await second;
  pending[0]({ok:true,json:async()=>({granules:[{id:'old',start:'2024-01-01T00:00:00Z'}]})}); await first;
  assert.equal(h.run("state.downloads.productOptions['viirs:C3860041042-LAADS'].granules.items[0].id"),'new');
});

test('granule response preserves edits made while loading', async () => {
  const h = harness(); let resolve;
  h.context.AbortController=AbortController; h.context.URLSearchParams=URLSearchParams;
  h.context.fetch=()=>new Promise(r=>{resolve=r;});
  h.run(`state.downloads.catalog=[{product_key:'goes18:ABI-L1b-RadF',available_granules:true,time_profile:{kind:'scan',cadence_minutes:10},bands:[{number:2}]}];state.downloads.selectedProducts=new Set(['goes18:ABI-L1b-RadF']);`);
  h.element('#dl-start').value='2024-01-01'; h.element('#dl-end').value='2024-01-01';
  const pending=h.context.loadDownloadGranules('goes18:ABI-L1b-RadF','2024-01-01');
  h.context.changeDownloadProductOption('goes18:ABI-L1b-RadF','band','2');
  h.context.changeDownloadProductOption('goes18:ABI-L1b-RadF','inherit','',false);
  h.context.setDownloadTimezone('BJT');
  resolve({ok:true,json:async()=>({granules:[{id:'g',start:'2024-01-01T00:00:00Z'}]})}); await pending;
  assert.equal(h.run("state.downloads.productOptions['goes18:ABI-L1b-RadF'].band"),2);
  assert.equal(h.run("state.downloads.productOptions['goes18:ABI-L1b-RadF'].customTime"),true);
  assert.equal(h.run("state.downloads.productOptions['goes18:ABI-L1b-RadF'].granules.items[0].id"),'g');
  assert.match(h.element('#dl-selected-products').innerHTML,/查询日期（UTC）/);
});

test('actual selection preserves prior scan mode until explicitly changed', async () => {
  const h=harness();
  h.run(`state.downloads.catalog=[{product_key:'g',available_granules:true,time_profile:{kind:'scan',cadence_minutes:10}}];state.downloads.selectedProducts=new Set(['g']);state.downloads.productOptions.g={mode:'custom',custom:'12:00',granules:{selected:[{id:'g1',start:'2024-01-01T00:00:00Z'}]}}`);
  h.element('#dl-start').value='2024-01-01';h.element('#dl-end').value='2024-01-01';
  await h.context.submitDownload({preventDefault(){}});
  assert.deepEqual([...h.run('state.downloads.confirmation.payload.options.g.granule_ids')],['g1']);
  assert.equal(h.run('state.downloads.productOptions.g.custom'),'12:00');
  h.context.closeDownloadConfirmation();
  h.run('state.downloads.productOptions.g.granules.selected=[]');
  await h.context.submitDownload({preventDefault(){}});
  assert.deepEqual([...h.run('state.downloads.confirmation.payload.options.g.times')],['12:00']);
  h.run("state.downloads.productOptions.g.granules.selected=[{id:'g1',start:'2024-01-01T00:00:00Z'}]");
  h.context.changeDownloadProductOption('g','mode','hourly');
  assert.equal(h.run('state.downloads.productOptions.g.granules.selected.length'),0);
});

test('catalog and history retry interrupted reads once', async () => {
  const h = harness();
  h.context.setTimeout = callback => callback();
  for (const [url, field] of [['/api/v1/downloads/catalog', 'products'], ['/api/v1/monitor/downloads?window=1h', 'providers']]) {
    let calls = 0;
    h.context.fetch = async requestedURL => {
      assert.equal(requestedURL, url);
      if (++calls === 1) throw new TypeError('Failed to fetch');
      return {ok: true, json: async () => ({[field]: []})};
    };
    assert.deepEqual((await h.context.readDownloadPageJSON(url, field))[field], []);
    assert.equal(calls, 2);

    calls = 0;
    h.context.fetch = async () => {
      calls++;
      return {ok: false, status: 403, json: async () => ({error: 'Forbidden'})};
    };
    await assert.rejects(h.context.readDownloadPageJSON(url, field), {status: 403});
    assert.equal(calls, 1);
  }
});

function harness() {
  const nodes = new Map(), requests = [], previewRequests = [];
  const element = key => {
    if (!nodes.has(key)) nodes.set(key, {value:'', innerHTML:'', textContent:'', disabled:false, hidden:false, dataset:{},
      classList:{add(){},remove(){},toggle(){},contains(){return false;}},
      querySelector(){return null;}, querySelectorAll(){return [];}, addEventListener(){},
      setAttribute(){}, getAttribute(){return null;}, focus(){}, scrollIntoView(){},
      showModal(){this.open=true;}, close(){this.open=false;}});
    return nodes.get(key);
  };
  const context = vm.createContext({document:{querySelector:element,querySelectorAll:()=>[]},
    window:{addEventListener(){}}, localStorage:{getItem(){return null;},setItem(){}},
    fetch:async (url,options={}) => {
      if (url === '/api/v1/downloads/maap-baselines/preview') {
        const body = JSON.parse(options.body);
        previewRequests.push(body);
        const baselines = body.baseline_mode === 'uniform' ? (body.processing_baselines || []) : ['BD'];
        return {ok:true,json:async()=>({
          baseline_mode:body.baseline_mode,
          processing_baselines:body.baseline_mode === 'uniform' ? baselines : (body.baseline_mode === 'stable' ? ['BD'] : []),
          segments:[{start:body.start,end:body.end,baselines,missing:[]}],
          warnings:[],
          requires_choice:false,
          blocked:false,
          reviewed_on:body.baseline_mode === 'stable' ? '2026-12-27' : '',
          revision:`rev-${body.baseline_mode}-${baselines.join('-') || 'def'}-${body.related_collections ? 'rel' : 'one'}-${body.start.slice(0,10)}-${body.end.slice(0,10)}`,
          reason:body.baseline_mode === 'stable' ? '科学质量优先，人工审核推荐' : '按所选策略匹配',
        })};
      }
      if (url === '/api/v1/download-tasks/estimate') {
        const {products} = JSON.parse(options.body);
        return {ok:true,json:async()=>({estimated_bytes:products.length * 1000, products:products.map(product=>({product,bytes:1000,basis:'official_samples'}))})};
      }
      requests.push({url,options});
      return {ok:true,json:async()=>({created:true,task:{id:1,downloads:[]}})};
    },
    AbortController,setTimeout,clearTimeout,console});
  vm.runInContext(app,context);
  vm.runInContext('loadDownloads = () => {}',context);
  return {context,element,requests,previewRequests,run:source=>vm.runInContext(source,context)};
}

test('shared controls require matching instrument, scan cadence and complete band definitions', () => {
  const h=harness();
  h.run(`state.downloads.catalog=[
    {product_key:'a',satellite:'GOES-16',instrument:'ABI',time_profile:{kind:'scan',cadence_minutes:10},bands:[{number:2,wavelength:'0.64 µm',resolution:'0.5 km'}]},
    {product_key:'b',satellite:'GOES-18',instrument:'ABI',time_profile:{kind:'scan',cadence_minutes:10},bands:[{number:2,wavelength:'0.64 µm',resolution:'0.5 km'}]}];`);
  const capabilities = () => JSON.parse(h.run('JSON.stringify(sharedDownloadCapabilities(state.downloads.catalog))'));
  assert.deepEqual(capabilities(),{time:true,band:true});
  h.run("state.downloads.catalog[1].bands[0].wavelength='0.51 µm'");
  assert.deepEqual(capabilities(),{time:true,band:false});
  h.run("state.downloads.catalog[1].bands[0].wavelength='0.64 µm';state.downloads.catalog[1].bands[0].resolution='1 km'");
  assert.deepEqual(capabilities(),{time:true,band:false});
  h.run("state.downloads.catalog[1].bands[0].resolution='0.5 km';state.downloads.catalog[1].time_profile.cadence_minutes=5");
  assert.deepEqual(capabilities(),{time:false,band:true});
  h.run("state.downloads.catalog[1].instrument='AHI'");
  assert.deepEqual(capabilities(),{time:false,band:false});
  h.run("state.downloads.catalog[1].instrument='ABI';delete state.downloads.catalog[1].bands[0].wavelength");
  assert.equal(capabilities().band,false);
});

test('shared changes update products, while removal clears only removed settings', () => {
  const h=harness();
  h.run(`state.downloads.catalog=['a','b'].map(product_key=>({product_key,instrument:'ABI',time_profile:{kind:'scan',cadence_minutes:10},bands:[{number:2,wavelength:'0.64 µm',resolution:'0.5 km'}]}));state.downloads.selectedProducts=new Set(['a','b']);`);
  h.context.changeSharedDownloadOption('mode','custom');
  h.context.changeSharedDownloadOption('custom','00:10, 12:00');
  h.context.changeSharedDownloadOption('band','2');
  assert.equal(h.run("downloadSettings(state.downloads.catalog[1]).custom"),'00:10, 12:00');
  assert.equal(h.run("downloadSettings(state.downloads.catalog[1]).band"),2);
  h.context.selectDownloadProduct('a',false);
  h.context.selectDownloadProduct('a',true);
  assert.equal(h.run("downloadSettings(state.downloads.catalog[0]).band"),0);
  assert.equal(h.run("downloadSettings(state.downloads.catalog[1]).band"),2);
  assert.match(h.element('#dl-shared-options').innerHTML,/分别设置/);
});

test('visible product names are searchable and selections survive unrelated search', () => {
  const h=harness();
  h.run("state.downloads.catalog=[{product_key:'modis:a',data_type:'MYD06_L2',display_name:'MYD06_L2',product_name:'Cloud properties'},{product_key:'modis:b',data_type:'other'}];state.downloads.selectedProducts.add('modis:b')");
  h.element('#dl-search').value='Cloud properties';
  assert.deepEqual([...h.context.filteredDownloadProducts()].map(p=>p.product_key),['modis:a']);
  assert.equal(h.run("state.downloads.selectedProducts.has('modis:b')"),true);
});

test('scientific time semantics appear in facets, product cards and confirmation without inventing scans', async () => {
  const h=harness();
  h.run(`state.downloads.catalog=[
    {product_key:'glm',data_type:'GLM-L2-LCFA',time_profile:{kind:'observation',semantic:'event',semantic_label:'闪电事件'}},
    {product_key:'li',data_type:'LI',time_profile:{kind:'observation',semantic:'accumulation',semantic_label:'闪电累计'}},
    {product_key:'half',data_type:'GEOLEO',time_profile:{kind:'observation',semantic:'composite',semantic_label:'半小时合成',window_minutes:30}},
    {product_key:'unknown',time_profile:{kind:'observation',label:'数据时间'}}
  ];state.downloads.selectedProducts=new Set(['glm','li','half']);`);
  h.element('#dl-start').value='2024-02-29';h.element('#dl-end').value='2024-02-29';
  h.context.refreshDownloadFilters();
  assert.match(h.element('#dl-filters').innerHTML,/时间组织形式/);
  assert.match(h.element('#dl-filters').innerHTML,/时间覆盖区间/);
  assert.match(h.element('#dl-filters').innerHTML,/产品类别/);
  assert.match(h.element('#dl-filters').innerHTML,/事件探测/);
  assert.match(h.element('#dl-filters').innerHTML,/累计产品/);
  assert.match(h.element('#dl-filters').innerHTML,/按单个文件的观测或有效时间起止范围检索/);
  assert.match(h.element('#dl-product-results').innerHTML,/半小时合成/);
  assert.doesNotMatch(h.element('#dl-selected-products').innerHTML,/data-option-field="mode"|全部扫描/);
  assert.equal(h.context.downloadTimeLabel({time_profile:{kind:'observation',label:'数据时间'}}),'时间范围');
  for (const [key, label] of [['glm','事件时间'],['li','累计时间'],['half','合成时间']]) {
    h.context.changeDownloadProductOption(key,'inherit','',false);
    const product=h.run(`state.downloads.catalog.find(p=>p.product_key==='${key}')`);
    const editor=h.context.downloadProductOptions(product);
    assert.match(editor,new RegExp(label+'从'));
    assert.doesNotMatch(editor,/时间与波段|data-option-field="mode"/);
  }
  await h.context.submitDownload({preventDefault(){}});
  assert.match(h.element('#dl-confirm-summary').innerHTML,/半小时合成/);
  assert.match(h.element('#dl-confirm-summary').innerHTML,/闪电累计/);
  assert.equal(h.requests.length,0);
});

test('verified coverage, update cadence and scientific semantics stay independent', () => {
  const h=harness();
  const flood={product_key:'goes19:ABI-Flood-Hourly-TIF',source_id:'goes19',time_profile:{
    kind:'observation',semantic:'composite',subtype:'hourly_flood',semantic_label:'逐小时更新合成',
    nominal_update_minutes:60,coverage_basis:'file_coverage'
  }};
  const rmcp={product_key:'cloudsat:3S-RMCP.R05_V0002',source_id:'cloudsat',time_profile:{
    kind:'observation',semantic:'statistics',subtype:'multi_period',semantic_label:'多周期统计',coverage_basis:'filename_period'
  }};
  const orbit={product_key:'cloudsat:2B-GEOPROF.P1_R05',source_id:'cloudsat',time_profile:{kind:'orbit',selection_basis:'file_start'}};
  h.run('state.downloads.catalog=[]');
  assert.equal(h.context.downloadSelectionLabel(flood),'时间覆盖区间');
  assert.equal(h.context.downloadTimeLabel(flood),'逐小时更新合成');
  assert.equal(h.context.downloadNominalUpdateLabel(flood),'标称每小时更新');
  assert.equal(h.context.downloadCoverageBasisLabel(flood),'按实际文件覆盖区间检索');
  assert.equal(h.context.downloadScientificTimeLabel(rmcp),'多周期统计');
  assert.equal(h.context.downloadCoverageBasisLabel(rmcp),'按文件标注统计区间检索');
  assert.equal(h.context.downloadRangeLabel(flood),'文件覆盖时间');
  assert.equal(h.context.downloadSelectionLabel(orbit),'时间覆盖区间');
  assert.equal(h.context.downloadSelectionLabel({time_profile:{kind:'scan'}}),'扫描时次');
  const imerg={time_profile:{kind:'scan',label:'半小时时次',cadence_minutes:30,semantic:'composite'}};
  assert.equal(h.context.downloadSelectionLabel(imerg),'半小时时次');
  assert.match(h.context.downloadTimeModes('all',imerg),/全部时次/);
  assert.equal(h.context.downloadSelectionLabel({time_profile:{kind:'monthly'}}),'周期产品');
  assert.equal(h.context.downloadProductCategoryLabel(flood),'合成产品');
  assert.equal(h.context.downloadProductCategoryLabel(rmcp),'统计产品');
  assert.equal(h.context.downloadProductCategoryLabel(orbit),'');
  assert.equal(h.context.downloadCoverageBasisLabel(orbit),'按文件起始时间检索');
  assert.equal(h.context.downloadNominalUpdateLabel(rmcp),'');
  assert.equal(h.context.downloadTimeLabel({time_profile:{kind:'daily',subtype:'daily_flood',semantic:'composite'}}),'每日更新合成');
});

test('ten remote-sensing facets render as two logical groups with distinct time and product categories', () => {
  const h=harness();
  h.run(`state.downloads.catalog=[{product_key:'goes18:example',source_id:'goes18',satellite:'GOES-18',
    instrument:'ABI',level:'L2',data_type:'ABI-L2-EXAMPLE',version:'1.0',area_type:'FULL_DISK',
    resolution:'2 km',time_profile:{kind:'observation',semantic:'event',semantic_label:'闪电事件'}}]`);
  h.context.refreshDownloadFilters();
  const html=h.element('#dl-filters').innerHTML;
  const positions=[...html.matchAll(/data-filter="([^"]+)"/g)].map(value=>value[1]);
  assert.deepEqual(positions,['source','satellite','instrument','level','product',
    'version','area','resolution','temporal','time_semantic']);
  assert.match(html,/时间组织形式/);
  assert.match(html,/时间覆盖区间/);
  assert.match(html,/产品类别/);
  assert.match(html,/事件探测/);
  assert.doesNotMatch(html,/实际时间范围|时间属性|时间分辨率/);
  assert.equal(h.context.downloadTemporalOptionHint('时间覆盖区间'),'按单个文件的观测或有效时间起止范围检索');
});

test('dated NOAA scan samples and actual collection variants are visible without inferred periods', () => {
  const h=harness();
  const checked={
    product_key:'goes16:ABI-L1b-RadF',source_id:'goes16',satellite:'GOES-16',data_type:'ABI-L1b-RadF',
    version_alternatives:[],time_profile:{kind:'scan',cadence_minutes:10,selection_minutes:5,
      observed_scan_modes:[{date:'2018-06-15',mode:'M3'},{date:'2020-06-15',mode:'M6'},{date:'2023-06-15',mode:'M6'}]}
  };
  const variant={
    product_key:'modis:c61',source_id:'modis',satellite:'Aqua',data_type:'MYD03',version:'6.1',
    version_alternatives:[{product_key:'modis:c7',version:'7',official_id:'C3860236666-LAADS'}],
    time_profile:{kind:'observation'}
  };
  h.run('state.downloads.catalog=[]');
  assert.equal(h.context.downloadVersionAlternativesLabel(variant),'另有版本 7');
  assert.equal(h.context.downloadScanEvidenceLabel(checked),
    '2018-06-15 M3 / 2020-06-15 M6 / 2023-06-15 M6');
  const html=h.context.downloadProductRow(checked);
  assert.match(html,/核验日扫描模式（非切换日期）/);
  assert.match(html,/2018-06-15 M3/);
  assert.match(html,/2020-06-15 M6/);
  assert.match(h.context.downloadProductRow(variant),/其他版本/);
  assert.match(h.context.downloadProductRow(variant),/版本 7/);
  assert.equal(h.context.downloadScanEvidenceLabel(variant),'');
});

test('actual scene picker displays the file scan mode without extrapolating its date', () => {
  const h=harness();
  const product={product_key:'goes16:ABI-L1b-RadF',source_id:'goes16',available_granules:true,
    time_profile:{kind:'scan',cadence_minutes:10,selection_minutes:5}};
  h.run('state.downloads.catalog=[]');
  const picker=h.context.downloadGranulePicker({...product, product_key:'goes16:ABI-L1b-RadF'});
  assert.doesNotMatch(picker,/M3|M6/);
  h.run(`state.downloads.productOptions['goes16:ABI-L1b-RadF']={granules:{
    date:'2018-06-15',items:[{id:'g1',start:'2018-06-15T00:00:41Z',scan_mode:'M3'},
      {id:'g2',start:'2018-06-15T00:15:40Z',scan_mode:'M3'}],selected:[]}}`);
  const html=h.context.downloadGranulePicker(product);
  assert.match(html,/M3（实际文件扫描模式）/);
  assert.match(html,/00:00:41 UTC · M3/);
  assert.doesNotMatch(html,/M6/);
  assert.equal(h.context.downloadScanEvidenceLabel(product),'');
});

test('same nominal cadence with different selection steps or ownership cannot share times', () => {
  const h=harness();
  h.run(`state.downloads.catalog=['a','b'].map(product_key=>({product_key,instrument:'ABI',time_profile:{kind:'scan',cadence_minutes:10,selection_minutes:5}}));state.downloads.selectedProducts=new Set(['a','b']);`);
  assert.equal(h.context.sharedDownloadCapabilities().time,true);
  h.run('state.downloads.catalog[1].time_profile.selection_minutes=10');
  assert.equal(h.context.sharedDownloadCapabilities().time,false);
  h.context.changeSharedDownloadOption('mode','hourly');
  assert.equal(h.run('Object.keys(state.downloads.productOptions).length'),0);
  h.run("state.downloads.catalog[1].time_profile.selection_minutes=5;state.downloads.catalog[1].time_profile.selection_basis='file_start'");
  assert.equal(h.context.sharedDownloadCapabilities().time,false);
});

test('time chips normalize, validate and remove explicit selections without expanding to every scan', async () => {
  const h=harness();
  h.run(`state.downloads.catalog=['a','b'].map(product_key=>({product_key,instrument:'ABI',time_profile:{kind:'scan',cadence_minutes:10,selection_minutes:5}}));state.downloads.selectedProducts=new Set(['a','b']);`);
  h.element('#dl-start').value='2024-02-29';h.element('#dl-end').value='2024-02-29';
  h.context.changeDownloadTimeSelection('a','00:05');
  h.context.changeDownloadTimeSelection('a','00:05');
  h.context.changeDownloadTimeSelection('a','23:55');
  assert.equal(h.run("downloadSettings(state.downloads.catalog[0]).custom"),'00:05, 23:55');
  assert.equal(h.run("downloadSettings(state.downloads.catalog[1]).mode"),'all');
  h.context.changeDownloadTimeSelection('a','00:03');
  assert.match(h.element('#dl-submit-status').textContent,/5 分钟/);
  assert.equal(h.run("downloadSettings(state.downloads.catalog[0]).custom"),'00:05, 23:55');
  h.context.changeDownloadTimeSelection('', '12:00', false, true);
  assert.equal(h.run("downloadSettings(state.downloads.catalog[1]).custom"),'00:05, 12:00, 23:55');
  h.context.changeDownloadTimeSelection('a','00:05',true);
  h.context.changeDownloadTimeSelection('a','12:00',true);
  h.context.changeDownloadTimeSelection('a','23:55',true);
  assert.equal(h.run("downloadSettings(state.downloads.catalog[0]).mode"),'custom');
  await h.context.submitDownload({preventDefault(){}});
  assert.match(h.element('#dl-submit-status').textContent,/至少填一个/);
  assert.equal(h.requests.length,0);
});

test('timezone changes preserve each valid bound and time chip while other fields are incomplete', () => {
  const h=harness();
  h.run(`state.downloads.catalog=[{product_key:'scan',time_profile:{kind:'scan',cadence_minutes:10,selection_minutes:5}}];
    state.downloads.selectedProducts.add('scan');
    state.downloads.productOptions.scan={customTime:true,start:'2024-12-31T20:00',end:'2024-12-31T21:00',mode:'custom',custom:''};`);
  h.context.setDownloadTimezone('BJT');
  assert.equal(h.run('state.downloads.productOptions.scan.start'),'2025-01-01T04:00');
  assert.equal(h.run('state.downloads.productOptions.scan.end'),'2025-01-01T05:00');
  h.context.setDownloadTimezone('UTC');
  assert.equal(h.run('state.downloads.productOptions.scan.start'),'2024-12-31T20:00');
  h.run("state.downloads.productOptions.scan.end='';state.downloads.productOptions.scan.custom='20:05'");
  h.context.setDownloadTimezone('BJT');
  assert.equal(h.run('state.downloads.productOptions.scan.start'),'2025-01-01T04:00');
  assert.equal(h.run('state.downloads.productOptions.scan.end'),'');
  assert.equal(h.run('state.downloads.productOptions.scan.custom'),'04:05');
  h.context.setDownloadTimezone('UTC');
  assert.equal(h.run('state.downloads.productOptions.scan.custom'),'20:05');
  h.run("state.downloads.productOptions.scan.start='2024-02-30T00:00';state.downloads.productOptions.scan.end='2024-03-01T00:00'");
  h.context.setDownloadTimezone('BJT');
  assert.equal(h.run('state.downloads.productOptions.scan.start'),'2024-02-30T00:00');
  assert.equal(h.run('state.downloads.productOptions.scan.end'),'2024-03-01T08:00');
  assert.equal(h.run('state.downloads.productOptions.scan.custom'),'04:05');
});

test('regional scans and event ranges retain second precision through payload and timezone round trips', async () => {
  const h=harness();
  h.run(`state.downloads.catalog=[{product_key:'regional',time_profile:{kind:'observation',semantic:'scanning',semantic_label:'区域扫描'}}];
    state.downloads.selectedProducts.add('regional');
    state.downloads.productOptions.regional={customTime:true,start:'2024-12-31T23:57:30',end:'2025-01-01T00:02:30'};`);
  h.context.setDownloadTimezone('BJT');
  assert.equal(h.run('state.downloads.productOptions.regional.start'),'2025-01-01T07:57:30');
  await h.context.submitDownload({preventDefault(){}});
  const payload=JSON.parse(h.run('JSON.stringify(state.downloads.confirmation.payload)'));
  assert.equal(payload.options.regional.start,'2024-12-31T23:57:30.000Z');
  assert.equal(payload.options.regional.end,'2025-01-01T00:02:30.000Z');
  assert.match(h.element('#dl-confirm-summary').innerHTML,/07:57:30/);
  assert.equal(h.context.downloadTimestamp(payload.options.regional.end,'BJT',true,true),'2025-01-01 08:02:30 BJT');
  const details=h.context.downloadTaskDetails({downloads:[{start:payload.options.regional.start,end:payload.options.regional.end}],created_at:'2025-01-01T00:00:00Z'});
  assert.match(details,/08:02:30/);
  h.context.setDownloadTimezone('UTC');
  assert.equal(h.run('state.downloads.productOptions.regional.end'),'2025-01-01T00:02:30');
  assert.equal(h.requests.length,0);
});

test('a typed time must be added or cleared before confirmation', async () => {
  const h=harness();
  h.run("state.downloads.catalog=[{product_key:'scan',time_profile:{kind:'scan',cadence_minutes:10}}];state.downloads.selectedProducts.add('scan')");
  h.element('#dl-start').value='2024-02-29';h.element('#dl-end').value='2024-02-29';
  h.context.document.querySelectorAll=selector=>selector==='[data-download-slot]'?[{value:'12:00'}]:[];
  await h.context.submitDownload({preventDefault(){}});
  assert.match(h.element('#dl-submit-status').textContent,/请先添加已输入的时次/);
  assert.equal(h.run('state.downloads.confirmation'),null);
  assert.equal(h.requests.length,0);
});

test('period boundaries, invalid dates, and scan cadence are checked before submission', async () => {
  const h=harness();
  const interval=(kind,start,end,extra={})=>h.context.downloadProductInterval({time_profile:{kind,cadence_minutes:10}},{start,end,mode:'all',...extra},'BJT');
  assert.equal(interval('monthly','2024-02','2024-02').end,'2024-03-01T00:00:00.000Z');
  assert.equal(interval('annual','2024','2024').end,'2025-01-01T00:00:00.000Z');
  assert.equal(interval('observation','2024-02-29T00:00','2024-03-01T00:00').start,'2024-02-28T16:00:00.000Z');
  assert.throws(()=>interval('scan','2024-02-30','2024-03-01'));
  assert.throws(()=>interval('scan','2024-02-29','2024-02-29',{mode:'custom',custom:'00:05'}));
  assert.throws(()=>interval('observation','2024-02-29T01:00','2024-02-29T01:00'));
  assert.equal(h.requests.length,0);
});

test('confirmation freezes mixed selections and blocks concurrent submissions', async () => {
  const h=harness();
  h.run("state.downloads.catalog=[{product_key:'scan',time_profile:{kind:'scan',cadence_minutes:10}},{product_key:'orbit',time_profile:{kind:'orbit'}}];state.downloads.selectedProducts=new Set(['scan','orbit'])");
  h.element('#dl-start').value='2024-02-29'; h.element('#dl-end').value='2024-02-29';
  await h.context.submitDownload({preventDefault(){}});
  h.run('state.downloads.selectedProducts.clear()');
  h.element('#dl-start').value='2025-01-01';
  let resolve;
  h.context.fetch=(url,options)=>{h.requests.push({url,options});return new Promise(r=>{resolve=r;});};
  const a=h.context.confirmDownloadSubmission(), b=h.context.confirmDownloadSubmission();
  assert.equal(h.requests.length,1);
  const body=JSON.parse(h.requests[0].options.body);
  assert.deepEqual(body.products,['scan','orbit']);
  assert.equal(body.start,'2024-02-29T00:00:00.000Z');
  resolve({ok:true,json:async()=>({created:true,task:{id:1,downloads:[]}})});
  await Promise.all([a,b]);
  assert.equal(h.element('#download-confirm').open,false);
});

test('queue and product renderers expose native keyboard-operable expanders', () => {
  const h=harness();
  const queue=h.context.downloadQueueCard('task-1',['等待查询',''],'long name','0','details',false);
  assert.match(queue,/<button[^>]+aria-expanded="false"/);
  const product=h.context.downloadProductOptions({product_key:'x',time_profile:{kind:'observation'}});
  assert.match(product,/<details[^>]*>[\s\S]*<summary>/);
  assert.match(product,/<details[^>]*><summary><span class="download-options-heading">/);
  assert.match(css,/\.download-queue-toggle[^{}]*\{[^}]*\}/);
});

test('file progress uses queued assets as the total for completed and in-flight requests', () => {
  const h = harness();
  for (const [total, done, failed, waitingAuth] of [
    [1, 1, 0, 0],
    [25011, 23286, 2, 3],
    [104164, 83988, 1, 0],
    [104164, 104163, 0, 0],
  ]) {
    const html = h.context.downloadTaskDetails({
      assets_queued: total, files_done: done, files_failed: failed, files_waiting_auth: waitingAuth,
    });
    const counts = h.context.downloadQueueCounts({assets_queued: total, files_done: done, files_failed: failed, files_waiting_auth: waitingAuth});
    assert.ok(counts.includes(`${done.toLocaleString('en-US')} / ${total.toLocaleString('en-US')} 个文件`));
    assert.equal(counts.includes('失败 '), failed > 0);
    assert.equal(counts.includes('待授权 '), waitingAuth > 0);
    assert.ok(html.includes(`<progress class="download-task-progress" aria-label="文件归档进度" value="${done}" max="${total}"></progress>`));
  }
  assert.doesNotMatch(h.context.downloadTaskDetails({assets_queued: 0, files_done: 0}), /<progress\b/);
});

test('legacy requests share paging and keep expansion separate from same-number groups', () => {
  const h=harness();
  h.run(`state.downloads.displayZone='UTC'; expandedDownloadTasks.add('legacy:7');`);
  const child={source_id:'modis',satellite:'Aqua',product_code:'MYD06',start:'2024-01-01T00:00:00Z',end:'2024-01-02T00:00:00Z',state:'transferring',assets_queued:9,files_done:2};
  h.context.applyDownloadPage({tasks:[
    {id:7,kind:'group',key:'group:7',state:'done',assets_queued:4,files_done:4,downloads:[{...child,state:'done',assets_queued:4,files_done:4}]},
    {id:7,request_id:7,kind:'legacy',key:'legacy:7',state:'transferring',assets_queued:9,files_done:2,downloads:[child]},
  ],page:2,pages:2,total:32});
  const html=h.element('#download-tasks').innerHTML;
  assert.match(html,/data-queue-key="group:7"/);assert.match(html,/data-queue-key="legacy:7"/);
  assert.match(html,/历史请求 #7/);assert.match(html,/传输中/);assert.match(html,/2 \/ 9 个文件/);
  assert.match(html,/download-queue-card expanded" data-queue-key="legacy:7"/);
  assert.doesNotMatch(html,/download-queue-card expanded" data-queue-key="group:7"/);
  assert.doesNotMatch(html,/href=|\/downloads\/batch/);
  assert.equal(h.element('#download-page-current').textContent,'第 2 / 2 页');
  assert.equal(h.element('#download-page-prev').disabled,false);assert.equal(h.element('#download-page-next').disabled,true);
  h.context.renderDownloadTasks(h.run('state.downloads.tasks'));
  assert.match(h.element('#download-tasks').innerHTML,/download-queue-card expanded" data-queue-key="legacy:7"/);
});

test('timezone changes preserve minute-exact observation overrides through midnight and back', async () => {
  const h=harness();
  h.run(`state.downloads.catalog=[{product_key:'orbit',time_profile:{kind:'orbit'}},
    {product_key:'observation',time_profile:{kind:'observation'}},
    {product_key:'monthly',time_profile:{kind:'monthly'}}];
    state.downloads.selectedProducts=new Set(['orbit','observation','monthly']);
    state.downloads.productOptions.orbit={customTime:true,start:'2024-12-31T20:45',end:'2025-01-01T01:15'};
    state.downloads.productOptions.observation={customTime:true,start:'2024-02-29T23:30',end:'2024-03-01T00:30'};
    state.downloads.productOptions.monthly={customTime:true,start:'2024-02',end:'2024-03'};`);
  h.element('#dl-start').value='2024-02-29'; h.element('#dl-end').value='2024-03-01';
  const snapshot=async()=>{
    await h.context.submitDownload({preventDefault(){}});
    const payload = h.run('JSON.parse(JSON.stringify(state.downloads.confirmation.payload.options))');
    h.context.closeDownloadConfirmation();
    return payload;
  };
  const before=await snapshot();
  h.context.setDownloadTimezone('BJT');
  const after=await snapshot();
  assert.deepEqual(after,before);
  assert.equal(h.element('#dl-start').value,'2024-02-29');
  assert.equal(h.element('#dl-end').value,'2024-03-01');
  assert.equal(h.run("downloadSettings(state.downloads.catalog[0]).start"),'2025-01-01T04:45');
  assert.equal(h.run("downloadSettings(state.downloads.catalog[1]).end"),'2024-03-01T08:30');
  assert.equal(h.run("downloadSettings(state.downloads.catalog[2]).start"),'2024-02');
  h.context.setDownloadTimezone('UTC');
  assert.deepEqual(await snapshot(),before);
});

test('timezone changes preserve exact overridden scan bounds and selected times', async () => {
  const h=harness();
  h.run(`state.downloads.catalog=[{product_key:'scan',instrument:'ABI',time_profile:{kind:'scan',cadence_minutes:10}}];
    state.downloads.selectedProducts.add('scan');
    state.downloads.productOptions.scan={customTime:true,start:'2024-12-31',end:'2024-12-31',mode:'custom',custom:'00:10, 23:50'};`);
  h.element('#dl-start').value='2024-12-31'; h.element('#dl-end').value='2024-12-31';
  const snapshot=async()=>{
    await h.context.submitDownload({preventDefault(){}});
    const selection = h.run('JSON.parse(JSON.stringify(state.downloads.confirmation.payload.options.scan))');
    h.context.closeDownloadConfirmation();
    return selection;
  };
  const before=await snapshot();
  h.context.setDownloadTimezone('BJT');
  assert.deepEqual(await snapshot(),before);
  assert.equal(h.element('#dl-start').value,'2024-12-31');
  assert.equal(h.element('#dl-end').value,'2024-12-31');
  h.context.setDownloadTimezone('UTC');
  assert.deepEqual(await snapshot(),before);
});

test('shared civil dates stay selected across zone changes while UTC periods stay UTC', async () => {
  const h=harness();
  h.run(`state.downloads.catalog=[{product_key:'observation',time_profile:{kind:'observation'}},
    {product_key:'daily',time_profile:{kind:'daily'}}];state.downloads.selectedProducts=new Set(['observation','daily']);`);
  h.element('#dl-start').value='2024-02-29'; h.element('#dl-end').value='2024-02-29';
  const snapshot=async()=>{
    await h.context.submitDownload({preventDefault(){}});
    const selection = h.run('JSON.parse(JSON.stringify(state.downloads.confirmation.payload.options))');
    h.context.closeDownloadConfirmation();
    return selection;
  };
  const before=await snapshot();
  h.context.setDownloadTimezone('BJT');
  const after=await snapshot();
  assert.equal(h.element('#dl-start').value,'2024-02-29');
  assert.equal(h.element('#dl-end').value,'2024-02-29');
  assert.equal(after.observation.start,'2024-02-28T16:00:00.000Z');
  assert.equal(after.observation.end,'2024-02-29T16:00:00.000Z');
  assert.deepEqual(after.daily,before.daily);
});

test('incompatible shared controls are absent and cannot alter independent selections', () => {
  const h=harness();
  h.run(`state.downloads.catalog=[{product_key:'a',instrument:'ABI',time_profile:{kind:'scan',cadence_minutes:10},bands:[{number:2,wavelength:'0.64 µm',resolution:'0.5 km'}]},
    {product_key:'b',instrument:'AHI',time_profile:{kind:'scan',cadence_minutes:10},bands:[{number:2,wavelength:'0.51 µm',resolution:'1 km'}]}];
    state.downloads.selectedProducts=new Set(['a','b']);`);
  h.context.renderDownloadSelection();
  assert.equal(h.element('#dl-shared-options').innerHTML,'');
  h.context.changeSharedDownloadOption('mode','custom');
  h.context.changeSharedDownloadOption('band','2');
  assert.equal(h.run("downloadSettings(state.downloads.catalog[0]).mode"),'all');
  assert.equal(h.run("downloadSettings(state.downloads.catalog[1]).band"),0);
});

test('rendering omits absent metadata and uses the chosen band resolution', () => {
  const h=harness();
  h.run(`state.downloads.catalog=[{product_key:'a',satellite:'GOES-18',data_type:'ABI',instrument:'ABI',
    time_profile:{kind:'scan',cadence_minutes:10},bands:[{number:2,wavelength:'0.64 µm',resolution:'0.5 km'},{number:7,wavelength:'3.9 µm',resolution:'2 km'}]}];
    state.downloads.selectedProducts.add('a');state.downloads.productOptions.a={band:2};`);
  const rendered=h.run('downloadProductRow(state.downloads.catalog[0],true)');
  assert.match(rendered,/标称分辨率：0\.5 km/);
  assert.doesNotMatch(rendered,/版本：|区域：|未知|__not_applicable/);
  assert.match(rendered,/时间与波段/);
});

test('download egress summarizes activity and both rates by source and route kind', () => {
  const h = harness();
  const routes = [
    {id:'direct', active_transfers:3, active_by_source:{modis:2, viirs:1}, download_mbps:5, smoothed_mbps:4,
      rates_by_source:{modis:{download_mbps:3, smoothed_mbps:2}}},
    {id:'vwan1', active_transfers:3, active_by_source:{modis:3}, download_mbps:2, smoothed_mbps:3,
      rates_by_source:{modis:{download_mbps:2, smoothed_mbps:3}}},
    {id:'vwan2', active_transfers:0, active_by_source:{}, download_mbps:0, smoothed_mbps:1},
    {id:'east-hpc', backup:true, active_transfers:2, active_by_source:{modis:1, viirs:1}, download_mbps:8, smoothed_mbps:7,
      rates_by_source:{modis:{download_mbps:4, smoothed_mbps:3}}},
  ];
  const report = source => Array.from(h.context.egressSummary(routes, source), row => [row.active, row.live, row.smooth]);
  assert.deepEqual(report(''), [[3,5,4],[3,2,4],[2,8,7]]);
  assert.deepEqual(report('modis'), [[2,3,2],[3,2,3],[1,4,3]]);
  assert.deepEqual(report('era5'), [[0,null,null],[0,null,null],[0,null,null]]);
});

test('download egress separates proxy protocols from per-source throughput and reports slow routes', () => {
  const h = harness();
  const route = {id:'vwan2', active_by_source:{modis:1}, slow_by_source:{modis:true},
    rates_by_source:{modis:{download_mbps:0.1, smoothed_mbps:0.2}}};
  const modis = h.context.egressRouteRow(route, 'modis');
  assert.equal(modis.active, 1);
  assert.equal(modis.live, 0.1);
  assert.equal(modis.status, '低速限并发');
  assert.equal(h.context.egressRouteRow(route, 'viirs').status, '');
  assert.equal(h.context.egressRouteRow(route, '').status, '部分源限并发');
  const nodes = [{protocol:'vless', active_connections:2, download_mbps:15, smoothed_mbps:12},
    {protocol:'hysteria2', active_connections:1, download_mbps:22, smoothed_mbps:18}];
  const rows = h.context.egressProxyRows({nodes});
  assert.deepEqual(Array.from(rows, row => [row.label, row.active, row.live]), [['VLESS',2,15],['Hysteria2',1,22]]);
  assert.equal(h.context.egressRate(rows[1].live), '22.00 Mbps');
  const paths = [{wan:'vwan7', protocol:'hysteria2', active_connections:2, download_mbps:15,
    smoothed_mbps:12, healthy:true, slots:3}];
  assert.deepEqual(Array.from(h.context.egressProxyPaths({paths}), row => [row.label, row.active, row.status]),
    [['vwan7 · Hysteria2', 2, '轮询份额 3/6']]);
});

test('MAAP dialog filter mode refreshes all official available baselines without altering order mode', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'ACM_CAP_2B', processing_baselines:['BA','BC'], time_profile:{kind:'observation'}};
  const feed = {checked_at:'2026-12-26T04:00:00Z', products:{ACM_CAP_2B:[
    {code:'AA',deployment:'2024-09-01',valid_from:'2024-07-25'},
    {code:'BA',deployment:'2025-07-08',valid_from:'2024-07-25'},
    {code:'BC',deployment:'2025-11-18',valid_from:'2025-11-18'},
    {code:'BD',deployment:'2026-11-25',valid_from:'2026-11-25'}]}};
  h.context.fetch = async url => {
    assert.equal(url, '/api/v1/downloads/maap-baselines');
    return {ok:true, json:async()=>feed};
  };
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  const list = h.element('#maap-choices');
  h.context.openMAAPPicker({dataset:{maapKey:''}});
  assert.equal(h.element('#maap-picker').open, true);
  assert.equal(h.element('#maap-order-panel').hidden, true);
  assert.equal(list.hidden, false);
  await new Promise(resolve => setImmediate(resolve));
  assert.match(list.innerHTML, /data-maap-code="BD".*部署 2026-11-25 · 官方观测起始日 2026-11-25.*最新.*data-maap-code="BC".*data-maap-code="BA".*data-maap-code="AA"/);
  assert.doesNotMatch(list.innerHTML, /自动|近三版|最近三版|最多三版/);
  list.onclick({target:{closest:()=>({dataset:{maapCode:'BD'}})}});
  assert.equal(h.element('#maap-picker').open, false);
  assert.equal(h.context.selectedDownloadBaseline(), 'BD');
  assert.equal(h.run(`maapBaselineConfig(state.downloads.catalog[0]).mode`), 'latest');
  const alias = {...product, product_key:key.replace('Validated','InstChecked')};
  const choices = h.context.maapChoiceList([product,alias], feed, 'BC', 'acm');
  assert.equal((choices.match(/data-maap-code="BC"/g) || []).length, 1);
  assert.match(choices, /data-maap-code="BC" aria-pressed="true"/);
  assert.match(h.context.maapChoiceList([product], feed, '', 'xyz'), /没有匹配/);
});

test('MAAP deployment timeline preserves history and exposes all official available baselines', () => {
  const h = harness();
  const periods = ['AA','AB','AC','AD','AE'].map((code,i) => ({
    code, deployment:'2025-0'+(i+1)+'-01', end:'2025-0'+(i+2)+'-01', valid_from:'2024-07-25',
    processor:'AC', version:'1.0', available:i!==1
  }));
  const feed = {products:{ACM_CAP_2B:periods.filter(p=>p.available)}, history:{ACM_CAP_2B:periods}};
  const types = new Set(['ACM_CAP_2B','AUX_OTH_1D']);
  const chart = h.context.maapTimeline(types, feed, 'acm');
  const tones = value => [...value.matchAll(/class="(\w+)" aria-label="(\w\w)/g)].map(m => m[2] + ':' + m[1]);
  assert.deepEqual(tones(chart), ['AA:older','AB:off','AC:older','AD:older','AE:frontier']);
  const reviewed = (codes, evidence) => tones(h.context.maapTimeline(types, {...feed, recommendations:{ACM_CAP_2B:{evidence, periods:codes.map(code => ({code}))}}}));
  assert.deepEqual(reviewed(['AD'], 'weak'), ['AA:older','AB:off','AC:older','AD:weak','AE:frontier']);
  assert.deepEqual(reviewed(['AC','AD']), ['AA:older','AB:off','AC:stable','AD:stable','AE:frontier']);
  assert.deepEqual(reviewed(['AE']), ['AA:older','AB:off','AC:older','AD:older','AE:stable']);
  assert.match(chart, /class="off" aria-label="AB　2025-02-01 至 2025-03-01　已停用"/);
  assert.match(chart, /class="older" aria-label="AA　2025-01-01 至 2025-02-01　旧版"/);
  assert.equal(h.context.maapTimeline(types, feed, 'xyz'), '');
  const options = h.context.maapChoiceList([{source_id:'earthcare', product_key:'earthcare:X_MAAP:ACM_CAP_2B'}], feed, '');
  assert.match(options, /data-maap-code="AE".*data-maap-code="AD".*data-maap-code="AC".*data-maap-code="AA"/);
  assert.doesNotMatch(options, /自动|近三版|最近三版|最多三版|data-maap-code="AB"/);
});

test('MAAP default latest mode omits processing_baselines and legacy processing_baseline', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'AC__TC__2B', processing_baselines:['AA','BA','BC','BD'], time_profile:{kind:'observation'}};
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  h.element('#dl-start').value = '2025-01-01';
  h.element('#dl-end').value = '2025-12-31';
  h.context.renderDownloadSelection();
  await new Promise(resolve => setImmediate(resolve));
  const card = h.element('#dl-selected-products').innerHTML;
  assert.match(card, /最新基线/);
  assert.doesNotMatch(card, /自动|近三版|最近三版|最多三版/);
  assert.equal(h.previewRequests.length, 1);
  assert.deepEqual(h.previewRequests[0], {
    product_key:key,
    start:'2025-01-01T00:00:00.000Z',
    end:'2026-01-01T00:00:00.000Z',
    baseline_mode:'latest',
    related_collections:false,
  });
  await h.context.submitDownload({preventDefault(){}});
  const option = h.run(`state.downloads.confirmation.payload.options['${key}']`);
  assert.equal(option.baseline_mode, 'latest');
  assert.equal(option.processing_baselines, undefined);
  assert.equal(option.processing_baseline, undefined);
  assert.equal(option.baseline_revision, 'rev-latest-BD-one-2025-01-01-2026-01-01');
  assert.match(h.element('#dl-confirm-summary').innerHTML, /最新基线/);
});

test('MAAP uniform multi-select warns on missing, empty, and unknown segments and blocks empty submit', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'AC__TC__2B', processing_baselines:['AA','BA','BC','BD'], time_profile:{kind:'observation'}};
  const origFetch = h.context.fetch;
  h.context.fetch = async (url, options) => {
    if (url === '/api/v1/downloads/maap-baselines/preview') {
      const body = JSON.parse(options.body);
      h.previewRequests.push(body);
      return {ok:true, json:async()=>({
        baseline_mode:'uniform',
        processing_baselines:body.processing_baselines,
        segments:[
          {start:'2025-01-01T00:00:00Z', end:'2025-06-01T00:00:00Z', baselines:[], missing:['BC','BD']},
          {start:'2025-06-01T00:00:00Z', end:'2025-11-18T00:00:00Z', baselines:['BC'], missing:['BD']},
          {start:'2025-11-18T00:00:00Z', end:'2026-01-01T00:00:00Z', baselines:[], missing:[], unknown:true},
        ],
        warnings:['2025-01-01 至 2025-05-31 无所选基线文件'],
        revision:'rev-gap-1',
        reason:'严格匹配 BC、BD，不回退至 AA/BA',
      })};
    }
    return origFetch(url, options);
  };
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  h.element('#dl-start').value = '2025-01-01';
  h.element('#dl-end').value = '2025-12-31';

  h.context.setMAAPProductBaseline(key, {mode:'uniform', baselines:[]});
  await h.context.submitDownload({preventDefault(){}});
  assert.match(h.element('#dl-submit-status').textContent, /至少需勾选 1 个基线/);
  assert.equal(h.run('state.downloads.confirmation'), null);

  h.context.setMAAPProductBaseline(key, {mode:'uniform', baselines:['AA','BA','BC','BD']});
  await new Promise(resolve => setImmediate(resolve));
  const card = h.element('#dl-selected-products').innerHTML;
  assert.match(card, /统一基线/);
  assert.match(card, /AA、BA、BC、BD/);
  assert.match(card, /seg-empty/);
  assert.match(card, /seg-partial/);
  assert.match(card, /seg-unknown/);
  assert.match(card, /缺失时段不会用其他基线补上/);
  assert.match(card, /未收录/);

  await h.context.submitDownload({preventDefault(){}});
  const opt = h.run(`state.downloads.confirmation.payload.options['${key}']`);
  assert.equal(opt.baseline_mode, 'uniform');
  assert.deepEqual([...opt.processing_baselines], ['AA','BA','BC','BD']);
  assert.equal(opt.processing_baseline, undefined);
  assert.equal(opt.baseline_revision, 'rev-gap-1');
  assert.match(h.element('#dl-confirm-summary').innerHTML, /缺失时段不会用其他基线补上/);
});

test('MAAP stable mode follows reviewed principles and omits processing_baselines', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'AC__TC__2B', processing_baselines:['BA','BC','BD'], time_profile:{kind:'observation'}};
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  h.element('#dl-start').value = '2025-07-01';
  h.element('#dl-end').value = '2025-10-01';
  h.context.setMAAPProductBaseline(key, {mode:'stable'});
  await new Promise(resolve => setImmediate(resolve));
  const card = h.element('#dl-selected-products').innerHTML;
  assert.match(card, /稳定业务/);
  assert.match(card, /人工审核于 2026-12-27/);
  assert.match(card, /2026-12-27/);
  assert.doesNotMatch(card, /60\s*天/);
  assert.equal(h.previewRequests[0].processing_baselines, undefined);
  assert.equal(h.previewRequests[0].related_collections, false);
  await h.context.submitDownload({preventDefault(){}});
  const opt = h.run(`state.downloads.confirmation.payload.options['${key}']`);
  assert.equal(opt.baseline_mode, 'stable');
  assert.equal(opt.processing_baselines, undefined);
  assert.equal(opt.processing_baseline, undefined);
  assert.equal(opt.baseline_gap_action, undefined);
  assert.match(h.element('#dl-confirm-summary').innerHTML, /人工审核于 2026-12-27/);
  assert.match(h.context.downloadTaskDetails({downloads:[{source_id:'earthcare',collection_id:key,
    selection:{baseline_mode:'stable',processing_baselines:['BC','BD'],baseline_gap_action:'skip'}}]}), /稳定业务 BC → BD（缺失跳过）/);
});

test('MAAP discards stale previews on date, timezone, and mode changes and ignores out-of-order responses', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'AC__TC__2B', processing_baselines:['BA','BC','BD'], time_profile:{kind:'observation'}};
  const pending = [];
  h.context.fetch = (url, options) => {
    if (url === '/api/v1/downloads/maap-baselines/preview') {
      const body = JSON.parse(options.body);
      h.previewRequests.push(body);
      return new Promise(resolve => pending.push({body, resolve}));
    }
    return Promise.resolve({ok:true, json:async()=>({estimated_bytes:1000, products:[{product:key, bytes:1000, basis:'official_samples'}]})});
  };
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  h.element('#dl-start').value = '2025-01-01';
  h.element('#dl-end').value = '2025-01-31';
  h.context.renderDownloadSelection();
  // Change range before first preview finishes -> triggers second request and aborts first
  h.element('#dl-end').value = '2025-02-28';
  h.context.discardAllStaleMAAPPreviews();
  h.context.renderDownloadSelection();
  assert.equal(pending.length, 2);
  pending[1].resolve({ok:true, json:async()=>({
    baseline_mode:'latest', processing_baselines:[], segments:[{start:pending[1].body.start,end:pending[1].body.end,baselines:['BC'],missing:[]}],
    warnings:[], revision:'rev-feb', reason:'二月范围',
  })});
  await new Promise(resolve => setImmediate(resolve));
  pending[0].resolve({ok:true, json:async()=>({
    baseline_mode:'latest', processing_baselines:[], segments:[{start:pending[0].body.start,end:pending[0].body.end,baselines:['BA'],missing:[]}],
    warnings:[], revision:'rev-jan-stale', reason:'过期响应',
  })});
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.run(`state.downloads.productOptions['${key}'].baselinePreview.revision`), 'rev-feb');

  // Timezone change shifts UTC half-open interval -> discards rev-feb immediately
  h.context.setDownloadTimezone('BJT');
  assert.equal(h.run(`state.downloads.productOptions['${key}'].baselinePreview`), undefined);
  assert.equal(pending.length, 3);
  assert.equal(pending[2].body.start, '2024-12-31T16:00:00.000Z');

  // Mode change discards preview immediately
  h.context.setMAAPProductBaseline(key, {mode:'stable'});
  assert.equal(h.run(`state.downloads.productOptions['${key}'].baselinePreview`), undefined);

  // Custom date override discards preview immediately
  h.context.changeDownloadProductOption(key, 'start', '2025-02-01T00:00');
  assert.equal(h.run(`state.downloads.productOptions['${key}'].baselinePreview`), undefined);
});

test('MAAP migrates legacy single-select processingBaseline state without sending legacy field', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'AC__TC__2B', processing_baselines:['BA','BC','BD'], time_profile:{kind:'observation'}};
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];
    state.downloads.selectedProducts.add('${key}');
    state.downloads.productOptions['${key}']={processingBaseline:'BC'};`);
  h.element('#dl-start').value = '2025-01-01';
  h.element('#dl-end').value = '2025-01-02';
  const cfg = h.run(`maapBaselineConfig(state.downloads.catalog[0])`);
  assert.equal(cfg.mode, 'uniform');
  assert.deepEqual([...cfg.validBaselines], ['BC']);
  assert.equal(cfg.legacy, true);
  assert.match(h.context.maapProductGuide(product, h.context.downloadSettings(product)), /原来的单选基线已改为统一基线/);
  await h.context.submitDownload({preventDefault(){}});
  const opt = h.run(`state.downloads.confirmation.payload.options['${key}']`);
  assert.equal(opt.baseline_mode, 'uniform');
  assert.deepEqual([...opt.processing_baselines], ['BC']);
  assert.equal(opt.processing_baseline, undefined);
});

test('MAAP batch dialog configures multiple selected products and validates compatibility', async () => {
  const h = harness();
  const k1 = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const k2 = 'earthcare:EarthCAREL2Products_MAAP:ALL_RAD_2B';
  h.run(`state.downloads.catalog=[
    {source_id:'earthcare', product_key:'${k1}', data_type:'AC__TC__2B', processing_baselines:['BA','BC','BD'], time_profile:{kind:'observation'}},
    {source_id:'earthcare', product_key:'${k2}', data_type:'ALL_RAD_2B', processing_baselines:['BA','BB'], time_profile:{kind:'observation'}},
  ];state.downloads.selectedProducts=new Set(['${k1}','${k2}']);`);
  h.element('#dl-start').value = '2025-12-01';
  h.element('#dl-end').value = '2025-12-05';
  h.context.renderDownloadSelection();
  const batchBar = h.element('#dl-maap-batch');
  assert.equal(batchBar.hidden, false);
  assert.match(batchBar.innerHTML, /2 个 MAAP 产品/);
  assert.match(batchBar.innerHTML, /批量配置基线/);

  const modeCards = h.element('#maap-mode-cards');
  const uniformList = h.element('#maap-uniform-list');
  h.context.openMAAPPicker({dataset:{maapBatch:'1'}});
  assert.equal(h.element('#maap-picker').open, true);
  assert.equal(h.element('#maap-order-panel').hidden, false);
  assert.equal(h.element('#maap-actions').hidden, false);

  // Switch to uniform with only BD selected (unsupported by ALL_RAD_2B) -> apply disabled
  modeCards.onchange({target:{name:'maap-mode', value:'uniform'}});
  uniformList.onchange({target:{name:'maap-uniform-code', value:'BD', checked:true}});
  assert.equal(h.element('#maap-apply').disabled, true);
  assert.match(h.element('#maap-uniform-error').textContent, /ALL_RAD_2B/);

  // Add BA (supported by both) -> apply enabled and updates both products
  uniformList.onchange({target:{name:'maap-uniform-code', value:'BA', checked:true}});
  assert.equal(h.element('#maap-apply').disabled, false);
  await new Promise(resolve => setImmediate(resolve));
  h.element('#maap-apply').onclick();
  assert.equal(h.element('#maap-picker').open, false);
  assert.deepEqual([...h.run(`maapBaselineConfig(state.downloads.catalog[0]).validBaselines`)], ['BA','BD']);
  assert.deepEqual([...h.run(`maapBaselineConfig(state.downloads.catalog[1]).validBaselines`)], ['BA']);
});

test('MAAP estimate response can enrich confirmation preview and baseline_revision', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'AC__TC__2B', processing_baselines:['BA','BC','BD'], time_profile:{kind:'observation'}};
  const origFetch = h.context.fetch;
  h.context.fetch = async (url, options) => {
    if (url === '/api/v1/download-tasks/estimate') {
      return {ok:true, json:async()=>({
        estimated_bytes:2048,
        products:[{
          product:key,
          bytes:2048,
          basis:'official_samples',
          baseline_preview:{
            baseline_mode:'latest',
            processing_baselines:[],
            segments:[{start:'2025-11-18T00:00:00Z', end:'2025-11-20T00:00:00Z', baselines:['BC'], missing:[]}],
            warnings:[],
            revision:'rev-from-estimate',
            reason:'来自服务端预估',
          },
        }],
      })};
    }
    return origFetch(url, options);
  };
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  h.element('#dl-start').value = '2025-11-18';
  h.element('#dl-end').value = '2025-11-19';
  await h.context.submitDownload({preventDefault(){}});
  assert.equal(h.run(`state.downloads.confirmation.payload.options['${key}'].baseline_revision`), 'rev-from-estimate');
  assert.match(h.element('#dl-confirm-summary').innerHTML, /2025-11-18 ~ 2025-11-19 UTC · 基线 BC/);
});

test('MAAP historical and preview timelines label every segment, however short', () => {
  const h = harness();
  const feed = {
    products:{ATL_NOM_1B:[
      {code:'BA', deployment:'2025-06-24', valid_from:'2024-07-25'},
      {code:'BF', deployment:'2026-07-13', valid_from:'2026-07-13'},
      {code:'CA', deployment:'2026-07-15', valid_from:'2024-08-02'},
    ]},
    history:{ATL_NOM_1B:[
      {code:'BA', deployment:'2025-06-24', end:'2026-07-13', valid_from:'2024-07-25', processor:'AT', version:'1', available:true},
      {code:'BF', deployment:'2026-07-13', end:'2026-07-15', valid_from:'2026-07-13', processor:'AT', version:'2', available:true},
      {code:'CA', deployment:'2026-07-15', end:'2026-12-27', valid_from:'2024-08-02', processor:'AT', version:'3', available:true},
    ]},
  };
  const chart = h.context.maapTimeline(new Set(['ATL_NOM_1B']), feed);
  const bars = [...chart.matchAll(/left:([\d.]+)%;width:([\d.]+)%">([A-Z]{2})</g)].map(m => [m[3], Number(m[1]), Number(m[2])]);
  assert.deepEqual(bars.map(b => b[0]), ['BA', 'BF', 'CA']);
  for (const [i, [code, left, width]] of bars.entries()) {
    assert.ok(width >= 24 / 600 * 100 - 1e-9, code + ' has no room for its code');
    assert.ok(Math.abs(left + width - (bars[i + 1]?.[1] ?? 100)) < 1e-9, code + ' overlaps or leaves a gap');
  }

  const preview = {
    baseline_mode:'latest',
    processing_baselines:[],
    segments:[
      {start:'2025-01-01T00:00:00Z', end:'2025-12-29T00:00:00Z', baselines:['BA'], missing:[]},
      {start:'2025-12-29T00:00:00Z', end:'2025-12-31T00:00:00Z', baselines:['BF'], missing:[]},
      {start:'2025-12-31T00:00:00Z', end:'2026-01-01T00:00:00Z', baselines:['CA'], missing:[], unknown:true},
    ],
    warnings:[], revision:'r-short', reason:'含短片段与推测段',
  };
  h.run(`maapFeed=${JSON.stringify({...feed, recommendations:{ATL_NOM_1B:{periods:[{from:'2024-07-25', code:'BA'}], evidence:'full'}}})}`);
  preview.segments.push({start:'2026-01-01T00:00:00Z', end:'2026-01-02T00:00:00Z', baselines:['BA','BF'], missing:['CA']});
  const full = h.context.renderMAAPSegmentedTimeline(preview, 'ATL_NOM_1B', {interactive:true});
  const labels = html => [...html.matchAll(/data-maap-seg="\d+"[^>]*>(.*?)<\/button>/g)].map(m => m[1]);
  assert.deepEqual(labels(full), ['<i class="stable">BA</i>', '<i class="older">BF</i>', '<i>CA?</i>',
    '<i class="stable">BA</i><i class="older">BF</i>']);
  assert.match(full, /2025-12-29 ~ 2025-12-30 UTC<\/span><span class="maap-seg-chip older">BF</);
  assert.match(full, /基线 BA（稳定推荐）、BF（旧版） · 缺失 CA/);
  assert.match(full, /CA（推测）/);
  assert.match(full, /seg-unknown-inferred/);
  const compact = h.context.renderMAAPSegmentedTimeline(preview, 'ATL_NOM_1B', {compact:true});
  assert.match(compact, /<i class="older">BF<\/i>/);
  assert.match(compact, /title="2025-12-29 ~ 2025-12-30 UTC · 基线 BF（旧版）"/);
  assert.doesNotMatch(compact, /maap-seg-rows/);
  // Without the feed's history nothing is known about a baseline's standing.
  h.run('maapFeed=undefined');
  assert.match(h.context.renderMAAPSegmentedTimeline(preview, 'ATL_NOM_1B'), /<i class="plain">BA<\/i>/);
});

test('MAAP preview sends related_collections matching order and refreshes when toggled', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'AC__TC__2B', collection_family:'EarthCAREL2:AC__TC__2B', processing_baselines:['BA','BC','BD'], time_profile:{kind:'observation'}};
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  h.element('#dl-start').value = '2025-07-01';
  h.element('#dl-end').value = '2025-07-02';
  h.context.renderDownloadSelection();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.previewRequests.length, 1);
  assert.equal(h.previewRequests[0].related_collections, false);
  h.context.changeDownloadProductOption(key, 'related-collections', '', true);
  assert.equal(h.run(`state.downloads.productOptions['${key}'].baselinePreview`), undefined);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.previewRequests.length, 2);
  assert.equal(h.previewRequests[1].related_collections, true);
  await h.context.submitDownload({preventDefault(){}});
  assert.equal(h.run(`state.downloads.confirmation.payload.options['${key}'].related_collections`), true);
  assert.match(h.run(`state.downloads.confirmation.payload.options['${key}'].baseline_revision`), /-rel-/);
});

test('MAAP stable blocked forbids ordering and offers uniform or latest switch', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'AC__TC__2B', processing_baselines:['BA','BC','BD'], time_profile:{kind:'observation'}};
  const origFetch = h.context.fetch;
  h.context.fetch = async (url, options) => {
    if (url === '/api/v1/downloads/maap-baselines/preview') {
      const body = JSON.parse(options.body);
      h.previewRequests.push(body);
      return {ok:true, json:async()=>({
        baseline_mode:'stable', processing_baselines:['BD'],
        segments:[{start:body.start, end:body.end, baselines:[], missing:['BD']}],
        warnings:['当前时段没有可下载的推荐基线'], requires_choice:true, blocked:true,
        reviewed_on:'2026-12-27', revision:'rev-blocked', reason:'当前时段无审核通过的可用推荐基线',
      })};
    }
    return origFetch(url, options);
  };
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  h.element('#dl-start').value = '2025-01-01';
  h.element('#dl-end').value = '2025-01-02';
  h.context.setMAAPProductBaseline(key, {mode:'stable'});
  await new Promise(resolve => setImmediate(resolve));
  const card = h.element('#dl-selected-products').innerHTML;
  assert.match(card, /稳定业务当前不可下单/);
  assert.match(card, /改选统一基线/);
  assert.match(card, /改为最新基线/);
  await h.context.submitDownload({preventDefault(){}});
  assert.match(h.element('#dl-submit-status').textContent, /不可下单/);
  assert.equal(h.run('state.downloads.confirmation'), null);

  // Picker modal also disables apply button when blocked
  h.context.openMAAPPicker({dataset:{maapKey:key}});
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.element('#maap-apply').disabled, true);
  assert.match(h.element('#maap-preview-body').innerHTML, /禁止下单/);
});

test('MAAP stable requires_choice demands explicit skip confirmation and resets on state changes', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'AC__TC__2B', collection_family:'EarthCAREL2:AC__TC__2B', processing_baselines:['BA','BC','BD'], time_profile:{kind:'observation'}};
  let revSeq = 0;
  const origFetch = h.context.fetch;
  h.context.fetch = async (url, options) => {
    if (url === '/api/v1/downloads/maap-baselines/preview') {
      const body = JSON.parse(options.body);
      h.previewRequests.push(body);
      revSeq++;
      return {ok:true, json:async()=>({
        baseline_mode:body.baseline_mode,
        processing_baselines:body.baseline_mode === 'stable' ? ['BD','BC'] : [],
        segments:[
          {start:body.start, end:body.end, baselines:['BC'], missing:['BD']},
        ],
        warnings:['推荐基线有部分日期缺失'],
        requires_choice:body.baseline_mode === 'stable',
        blocked:false,
        reviewed_on:'2026-12-27',
        revision:`rev-choice-${revSeq}`,
        reason:'科学质量优先，人工审核顺序 BD → BC',
      })};
    }
    return origFetch(url, options);
  };
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  h.element('#dl-start').value = '2025-07-01';
  h.element('#dl-end').value = '2025-07-02';
  h.context.setMAAPProductBaseline(key, {mode:'stable'});
  await new Promise(resolve => setImmediate(resolve));
  const card = h.element('#dl-selected-products').innerHTML;
  assert.match(card, /仅下载推荐基线，缺失跳过/);
  assert.match(card, /推荐 BD → BC/);

  // Blocked without checking skip confirmation
  await h.context.submitDownload({preventDefault(){}});
  assert.match(h.element('#dl-submit-status').textContent, /仅下载推荐基线，缺失跳过/);
  assert.equal(h.run('state.downloads.confirmation'), null);

  // Confirm skip -> submits baseline_gap_action:"skip" + matching baseline_revision
  h.context.setMAAPGapSkip(key, true);
  await h.context.submitDownload({preventDefault(){}});
  const opt = h.run(`state.downloads.confirmation.payload.options['${key}']`);
  assert.equal(opt.baseline_mode, 'stable');
  assert.equal(opt.baseline_gap_action, 'skip');
  assert.equal(opt.baseline_revision, 'rev-choice-1');
  assert.equal(opt.processing_baselines, undefined);
  assert.equal(opt.processing_baseline, undefined);
  h.context.closeDownloadConfirmation();

  // Toggling related_collections clears confirmation and triggers fresh preview
  h.context.changeDownloadProductOption(key, 'related-collections', '', true);
  assert.equal(h.run(`state.downloads.productOptions['${key}'].baselineGapConfirm`), undefined);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.run(`state.downloads.productOptions['${key}'].baselinePreview.revision`), 'rev-choice-2');
  await h.context.submitDownload({preventDefault(){}});
  assert.equal(h.run('state.downloads.confirmation'), null);

  // Date change also clears confirmation
  h.context.setMAAPGapSkip(key, true);
  assert.ok(h.run(`state.downloads.productOptions['${key}'].baselineGapConfirm`));
  h.element('#dl-end').value = '2025-07-03';
  h.context.discardAllStaleMAAPPreviews();
  assert.equal(h.run(`state.downloads.productOptions['${key}'].baselineGapConfirm`), undefined);

  // Mode change and deselection clear confirmation
  h.context.renderDownloadSelection();
  await new Promise(resolve => setImmediate(resolve));
  h.context.setMAAPGapSkip(key, true);
  assert.ok(h.run(`state.downloads.productOptions['${key}'].baselineGapConfirm`));
  h.context.setMAAPProductBaseline(key, {mode:'latest'});
  assert.equal(h.run(`state.downloads.productOptions['${key}'].baselineGapConfirm`), undefined);
});

test('MAAP recommendation button explains reviewed periods without selecting a mode', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B';
  const policies = JSON.parse(await readFile(new URL('../internal/maapbaseline/stable.json', import.meta.url), 'utf8'));
  const feed = {products:{ACM_CAP_2B:[{code:'BA'}, {code:'BC'}, {code:'BD'}]}, recommendations:policies};
  const html = await readFile(new URL('./static/index.html', import.meta.url), 'utf8');
  assert.match(html, /id="maap-rationale-toggle"[^>]*aria-controls="maap-rationale">\s*<svg[^>]+><use href="\/icons.svg#help"\/><\/svg>推荐依据/);
  h.run(`state.downloads.catalog=[{product_key:'${key}',source_id:'earthcare',processing_baselines:['BA','BC','BD'],time_profile:{kind:'observation'}}];
    state.downloads.selectedProducts.add('${key}');maapFeed=${JSON.stringify(feed)}`);
  h.element('#dl-start').value = '2025-11-01';
  h.element('#dl-end').value = '2025-12-01';
  h.context.openMAAPPicker({dataset:{maapKey:key}});
  const toggle = h.element('#maap-rationale-toggle');
  const panel = h.element('#maap-rationale');
  assert.equal(panel.hidden, true);
  toggle.onclick();
  const content = h.element('#maap-rationale-products').innerHTML;
  assert.equal(panel.hidden, false);
  assert.ok(content.includes(policies.ACM_CAP_2B.reviewed_on));
  assert.ok(content.includes(policies.ACM_CAP_2B.reason));
  assert.match(content, /<b>BA<\/b>.*2024-07-25.*<b>BC<\/b>.*2025-11-18/);
  assert.doesNotMatch(content, /<b>BD<\/b>|CPR_NOM_1B/);
  toggle.onclick();
  assert.equal(panel.hidden, true);
  assert.equal(h.run('maapBaselineConfig(state.downloads.catalog[0]).mode'), 'latest');
  h.element('#maap-close').onclick();
  const mixed = h.context.maapRationaleHTML(['ACM_CAP_2B', 'UNKNOWN'],feed);
  assert.match(mixed, /UNKNOWN.*暂无经人工审核/);
});

test('MAAP preview refreshes until official dates are indexed and never pins an unfinished result', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'ACM_CAP_2B', processing_baselines:['BA','BC'], time_profile:{kind:'observation'}};
  const timers = [];
  h.context.setTimeout = (fn, delay) => { timers.push({fn, delay}); return timers.length; };
  h.context.clearTimeout = () => {};
  const settle = () => new Promise(resolve => setImmediate(resolve));
  const poll = async () => { const at = timers.findIndex(item => [4000, 10000, 30000].includes(item.delay)); assert.notEqual(at, -1); const [item] = timers.splice(at, 1); item.fn(); await settle(); return item.delay; };
  let indexing = {pending:3, failed:0}, fail = false, calls = 0;
  const origFetch = h.context.fetch;
  h.context.fetch = async (url, options) => {
    if (url !== '/api/v1/downloads/maap-baselines/preview') return origFetch(url, options);
    calls++;
    if (fail) throw new TypeError('Failed to fetch');
    const body = JSON.parse(options.body), waiting = indexing.pending > 0;
    return {ok:true, json:async()=>({baseline_mode:body.baseline_mode, processing_baselines:['BA'], indexing,
      segments:[{start:body.start, end:body.end, baselines:['BA'], missing:waiting ? [] : ['BA'], unknown:waiting}],
      warnings:waiting ? ['部分日期目录尚未完整索引，按适用起始日推测的版本仅供参考，实际以检索结果为准。'] : [],
      requires_choice:body.baseline_mode === 'stable', revision:waiting ? 'rev-wait' : 'rev-done', reason:'x'})};
  };
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  h.element('#dl-start').value = '2024-08-01';
  h.element('#dl-end').value = '2024-08-03';
  h.context.renderDownloadSelection();
  await settle();
  const card = () => h.context.maapProductGuide(product, h.context.downloadSettings(product));
  assert.match(card(), /正在向官方目录补查 3 天/);
  assert.doesNotMatch(card(), /尚未完整索引/);
  // Latest orders can proceed, but without the revision that is about to change.
  await h.context.submitDownload({preventDefault(){}});
  let option = h.run(`state.downloads.confirmation.payload.options['${key}']`);
  assert.equal(option.baseline_mode, 'latest');
  assert.equal(option.baseline_revision, undefined);
  h.run('state.downloads.confirmation = null');
  h.element('#download-confirm').open = false;

  // Stable orders must wait for the real gaps.
  h.context.setMAAPProductBaseline(key, {mode:'stable'});
  await settle();
  assert.doesNotMatch(card(), /data-maap-gap-skip/);
  h.context.setMAAPGapSkip(key, true);
  await h.context.submitDownload({preventDefault(){}});
  assert.match(h.element('#dl-submit-status').textContent, /正在向官方目录补查/);
  assert.equal(h.run('state.downloads.confirmation'), null);

  // A failed refresh keeps the last preview and retries more slowly.
  fail = true;
  assert.equal(await poll(), 4000);
  assert.match(card(), /正在向官方目录补查 3 天/);
  fail = false;
  indexing = {pending:0, failed:1};
  assert.equal(await poll(), 10000);
  assert.match(card(), /data-maap-gap-skip/);
  assert.match(card(), /有 1 天暂时无法从官方目录查到/);
  // Days waiting for their retry are refreshed slowly without losing the confirmation.
  h.context.setMAAPGapSkip(key, true);
  assert.equal(await poll(), 30000);
  assert.match(card(), /data-maap-gap-skip="[^"]+" checked/);
  indexing = {pending:0, failed:0};
  assert.equal(await poll(), 30000);
  const settled = calls;
  assert.equal(timers.filter(item => [4000, 10000, 30000].includes(item.delay)).length, 0);
  h.context.renderDownloadSelection();
  await settle();
  assert.equal(calls, settled);
  h.context.setMAAPGapSkip(key, true);
  await h.context.submitDownload({preventDefault(){}});
  option = h.run(`state.downloads.confirmation.payload.options['${key}']`);
  assert.equal(option.baseline_revision, 'rev-done');
  assert.equal(option.baseline_gap_action, 'skip');
});

test('one time can be ordered from the common dates', () => {
  const h = harness();
  h.run(`state.downloads.catalog=[
    {product_key:'full',time_profile:{kind:'scan',cadence_minutes:10,selection_minutes:5}},
    {product_key:'rain',time_profile:{kind:'scan',cadence_minutes:30,selection_minutes:30}},
    {product_key:'orbit',time_profile:{kind:'orbit'}},
    {product_key:'day',time_profile:{kind:'daily'}}];
    for (const product of state.downloads.catalog) state.downloads.selectedProducts.add(product.product_key);`);
  const value = (id, text) => { if (text !== undefined) h.element(id).value = text; return h.element(id).value; };
  const range = key => h.run(`(() => { const p=state.downloads.catalog.find(p=>p.product_key==='${key}'), r=downloadProductInterval(p,downloadSettings(p)); return r.start.slice(5,16)+' '+r.end.slice(5,16); })()`);
  h.context.setDownloadTimezone('UTC');
  value('#dl-start', '2024-12-31');
  value('#dl-start-time', '20:40');
  h.context.followDownloadStartTime();
  assert.deepEqual([value('#dl-end'), value('#dl-end-time')], ['2024-12-31', '20:40']);
  assert.equal(range('full'), '12-31T20:40 12-31T20:50');
  assert.equal(range('rain'), '12-31T20:30 12-31T21:00');
  assert.equal(range('orbit'), '12-31T20:40 12-31T20:41');
  assert.equal(range('day'), '12-31T00:00 01-01T00:00');

  h.context.setDownloadTimezone('BJT');
  assert.deepEqual([value('#dl-start'), value('#dl-start-time'), value('#dl-end-time')], ['2025-01-01', '04:40', '04:40']);
  assert.equal(range('full'), '12-31T20:40 12-31T20:50');
  h.context.setDownloadTimezone('UTC');

  // An end the user chose stays, and the last slot of a day ends at midnight.
  value('#dl-end-time', '23:55');
  value('#dl-start-time', '21:00');
  h.context.followDownloadStartTime();
  assert.equal(range('full'), '12-31T21:00 01-01T00:00');
  value('#dl-end-time', '');
  assert.equal(range('orbit'), '12-31T21:00 01-01T00:00');
  h.context.setDownloadTimezone('BJT');
  assert.equal(range('orbit'), '12-31T21:00 01-01T00:00');
  h.context.setDownloadTimezone('UTC');
  value('#dl-start-time', ''); value('#dl-end-time', '');
  assert.equal(range('full'), '12-31T00:00 01-01T00:00');
});
