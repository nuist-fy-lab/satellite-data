import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';

const app = (await readFile(new URL('./static/app.js', import.meta.url), 'utf8')).replace(/\nboot\(\);\s*$/, '\n');
const css = await readFile(new URL('./static/styles.css', import.meta.url), 'utf8');

test('grouped EarthCARE collections keep source and baseline choices in the order', async () => {
  const h = harness();
  const calval = 'earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B';
  const commissioning = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  h.run(`state.downloads.catalog=[
    {product_key:'${commissioning}',source_id:'earthcare',satellite:'EarthCARE',data_type:'AC__TC__2B',version:'2.0',
     collection_family:'EarthCAREL2:AC__TC__2B',metadata:{access_class:'commissioning'},time_profile:{kind:'observation'}},
    {product_key:'${calval}',source_id:'earthcare',satellite:'EarthCARE',data_type:'AC__TC__2B',version:'2.0',
     collection_family:'EarthCAREL2:AC__TC__2B',metadata:{access_class:'calval'},processing_baselines:['BC'],time_profile:{kind:'observation'}},
    {product_key:'modis:c61',data_type:'MYD03',version:'6.1',version_alternatives:[{product_key:'modis:c7'}]},
    {product_key:'modis:c7',data_type:'MYD03',version:'7',version_alternatives:[{product_key:'modis:c61'}]},
  ];renderDownloadSelection();`);
  assert.equal(h.element('#dl-filtered-count').textContent, '2');
  assert.match(h.element('#dl-product-results').innerHTML, /Cal\/Val/);
  assert.match(h.element('#dl-product-results').innerHTML, /Commissioning/);
  assert.match(h.element('#dl-product-results').innerHTML, /版本 6\.1/);
  h.context.selectDownloadResults(true);
  assert.deepEqual([...h.run('state.downloads.selectedProducts')], [calval, 'modis:c61', 'modis:c7']);
  h.context.selectDownloadProduct('modis:c61', false);
  h.context.selectDownloadProduct('modis:c7', false);
  h.context.changeDownloadProductOption(calval, 'related-collections', '', true);
  h.context.changeDownloadProductOption(calval, 'processing-baseline', 'BC');
  h.element('#dl-start').value = h.element('#dl-end').value = '2026-07-12';
  await h.context.submitDownload({preventDefault() {}});
  const option = h.run(`state.downloads.confirmation.payload.options['${calval}']`);
  assert.equal(option.related_collections, true);
  assert.equal(option.processing_baseline, 'BC');
});

test('verified EarthCARE access aliases share one card but CALIPSO releases remain selectable', async () => {
  const h = harness();
  h.run(`const alias = {source_id:'earthcare',satellite:'EarthCARE',instrument:'Synergy',level:'L2B',data_type:'AC__TC__2B',
      collection_family:'EarthCAREL2:AC__TC__2B',shared_asset_family:'EarthCAREL2:AC__TC__2B',time_profile:{kind:'observation'}};
    const release = {source_id:'calipso',satellite:'CALIPSO',instrument:'CALIPSO',level:'L2',data_type:'CER_CCCM_Aqua-FM3-MODIS-CAL-CS'};
    state.downloads.catalog=[
      {...alias,product_key:'earthcare:calval',version:'2.0',display_name:'EarthCARE ESA L2 Products for Cal/Val Users · AC__TC__2B',metadata:{access_class:'calval'}},
      {...alias,product_key:'earthcare:open',version:'4.0',display_name:'EarthCARE ESA L2 Products · AC__TC__2B',metadata:{access_class:'open'}},
      {...release,product_key:'calipso:d1',version:'RelD1',display_name:'CCCM Merged Release D1',version_alternatives:[{product_key:'calipso:d2',version:'RelD2'}]},
      {...release,product_key:'calipso:d2',version:'RelD2',display_name:'CCCM Merged Release D2',version_alternatives:[{product_key:'calipso:d1',version:'RelD1'}]},
    ];renderDownloadSelection();`);
  const html = h.element('#dl-product-results').innerHTML;
  assert.equal(h.element('#dl-filtered-count').textContent, '2');
  assert.match(html, /data-download-product="earthcare:open"/);
  assert.doesNotMatch(html, /earthcare:calval|data-download-family="EarthCAREL2|目录版本|4\.0/);
  assert.match(html, /EarthCARE ESA L2 Products · AC__TC__2B/);
  assert.match(html, /download-product-family-summary.*2 个版本.*CCCM Merged.*版本 RelD1.*CCCM Merged Release D1.*版本 RelD2.*CCCM Merged Release D2/);
  h.context.selectDownloadProduct('earthcare:open', true);
  h.element('#dl-search').value = 'Cal/Val';
  h.context.renderDownloadSelection();
  assert.match(h.element('#dl-product-results').innerHTML, /data-download-product="earthcare:open" checked/);
  h.context.selectDownloadResults(false);
  assert.equal(h.run('state.downloads.selectedProducts.size'), 0);
  h.element('#dl-search').value = '';
  h.context.selectDownloadProduct('earthcare:open', true);
  assert.doesNotMatch(h.element('#dl-selected-products').innerHTML, /data-option-field="related-collections"/);
  h.element('#dl-start').value = h.element('#dl-end').value = '2026-07-12';
  await h.context.submitDownload({preventDefault() {}});
  assert.equal(h.run("state.downloads.confirmation.payload.options['earthcare:open'].related_collections"), true);
});

test('EarthCARE filters keep distributor, collection and file processing version independent', async () => {
  const h = harness();
  const open = 'earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B';
  const calval = 'earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B';
  const jaxa = 'earthcare:GPortal:AC__TC__2B';
  h.run(`const product = {source_id:'earthcare', satellite:'EarthCARE', data_type:'AC__TC__2B', time_profile:{kind:'observation'}};
    const maap = {...product, collection_family:'EarthCAREL2:AC__TC__2B', shared_asset_family:'EarthCAREL2:AC__TC__2B'};
    state.downloads.catalog=[
      {...maap, product_key:'${open}', version:'4.0', processing_baselines:['BD'], metadata:{distributor:'ESA MAAP', access_class:'open'}},
      {...maap, product_key:'${calval}', version:'2.0', processing_baselines:['CB'], metadata:{distributor:'ESA MAAP', access_class:'calval'}},
      {...product, product_key:'${jaxa}', processing_versions:['vCb'], metadata:{distributor:'JAXA G-Portal', official_id:'16042001'}},
    ];
    state.downloads.filters.source=new Set(['earthcare']);`);
  h.context.refreshDownloadFilters();
  const filters = h.element('#dl-filters').innerHTML;
  assert.match(filters, /分发渠道.*ESA MAAP.*JAXA G-Portal/);
  assert.match(filters, /访问集合.*16042001.*Cal\/Val · EarthCAREL2InstChecked_MAAP/);
  assert.match(filters, /目录版本.*value="2\.0".*value="4\.0"/);
  assert.match(filters, /处理基线<\/span><button[^>]*aria-haspopup="dialog"[^>]*data-maap-key=""/);
  assert.match(filters, /处理版本<select[^>]*>.*value="vCb"/);
  h.context.selectDownloadProduct(open, true);
  h.run("state.downloads.filters.version=new Set(['2.0']);");
  h.context.refreshDownloadFilters();
  assert.match(h.element('#dl-product-results').innerHTML, /EarthCAREL2InstChecked_MAAP/);
  assert.doesNotMatch(h.element('#dl-product-results').innerHTML, /EarthCAREL2Validated_MAAP/);
  h.run("state.downloads.filters.version.clear();");
  h.run(`state.downloads.filters.distributor=new Set(['ESA MAAP']);
    state.downloads.filters.collection=new Set(['EarthCAREL2InstChecked_MAAP']);
    state.downloads.filters.processing_baseline=new Set(['CB']);`);
  h.context.refreshDownloadFilters();
  assert.deepEqual([...h.run('filteredDownloadProducts().map(p=>p.product_key)')], [calval]);
  assert.match(h.element('#dl-product-results').innerHTML, /data-download-product="earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B".*Cal\/Val/);
  assert.doesNotMatch(h.element('#dl-product-results').innerHTML, /EarthCAREL2Validated_MAAP/);
  h.context.selectDownloadResults(true);
  assert.deepEqual([...h.run('state.downloads.selectedProducts')], [calval]);
  h.run('state.downloads.filters.collection.clear()');
  h.context.changeDownloadBaseline('BD');
  assert.deepEqual([...h.run('filteredDownloadProducts().map(p=>p.product_key)')], [open]);
  assert.equal(h.run('state.downloads.productOptions[state.downloads.catalog[1].product_key].processingBaseline'), 'CB');
  h.context.changeDownloadBaseline('');
  assert.match(h.element('#dl-selected-products').innerHTML, /data-maap-key="earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B"[^>]*>.*<b>CB<\/b>/);
  h.element('#dl-start').value = h.element('#dl-end').value = '2026-01-01';
  await h.context.submitDownload({preventDefault() {}});
  const options = h.run(`state.downloads.confirmation.payload.options['${calval}']`);
  assert.equal(options.processing_baseline, 'CB');
  assert.equal(options.related_collections, undefined);
  assert.match(h.element('#dl-confirm-summary').innerHTML, /ESA MAAP · Cal\/Val · EarthCAREL2InstChecked_MAAP/);
  assert.match(h.element('#dl-confirm-summary').innerHTML, /处理基线 CB/);
  assert.match(h.context.downloadTaskDetails({downloads:[{source_id:'earthcare',collection_id:calval,
    selection:options}]}), /ESA MAAP · Cal\/Val · 处理基线 CB/);
  h.run("state.downloads.filters.distributor=new Set(['JAXA G-Portal']);");
  h.context.refreshDownloadFilters();
  assert.deepEqual([...h.run('filteredDownloadProducts().map(p=>p.product_key)')], [jaxa]);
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
  const nodes = new Map(), requests = [];
  const element = key => {
    if (!nodes.has(key)) nodes.set(key, {value:'', innerHTML:'', textContent:'', disabled:false,
      classList:{add(){},remove(){},toggle(){},contains(){return false;}},
      querySelectorAll(){return [];}, addEventListener(){}, showModal(){this.open=true;}, close(){this.open=false;}});
    return nodes.get(key);
  };
  const context = vm.createContext({document:{querySelector:element,querySelectorAll:()=>[]},
    window:{addEventListener(){}}, localStorage:{getItem(){return null;},setItem(){}},
    fetch:async (url,options={}) => {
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
  return {context,element,requests,run:source=>vm.runInContext(source,context)};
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
  assert.match(product,/展开设置/);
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
    assert.ok(html.includes(`已发现 ${total} · 已完成 ${done}`));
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
  assert.match(html,/历史请求 #7/);assert.match(html,/传输中/);assert.match(html,/已发现 9 · 已完成 2/);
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

test('incompatible shared controls are disabled and cannot alter independent selections', () => {
  const h=harness();
  h.run(`state.downloads.catalog=[{product_key:'a',instrument:'ABI',time_profile:{kind:'scan',cadence_minutes:10},bands:[{number:2,wavelength:'0.64 µm',resolution:'0.5 km'}]},
    {product_key:'b',instrument:'AHI',time_profile:{kind:'scan',cadence_minutes:10},bands:[{number:2,wavelength:'0.51 µm',resolution:'1 km'}]}];
    state.downloads.selectedProducts=new Set(['a','b']);`);
  h.context.renderDownloadSelection();
  assert.match(h.element('#dl-shared-options').innerHTML,/data-shared-option="mode"[^>]* disabled/);
  assert.match(h.element('#dl-shared-options').innerHTML,/data-shared-option="band"[^>]* disabled/);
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
  assert.match(rendered,/展开设置/);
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

test('MAAP dialog refreshes the product window and pins an explicit choice', async () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B';
  const product = {source_id:'earthcare', product_key:key, data_type:'ACM_CAP_2B', processing_baselines:['BA','BC'],time_profile:{kind:'observation'}};
  const feed = {checked_at:'2026-12-26T04:00:00Z',products:{ACM_CAP_2B:[
    {code:'BC',deployment:'2025-11-18',valid_from:'2025-11-18'},
    {code:'BD',deployment:'2026-11-25',valid_from:'2024-07-25'}]}};
  h.context.fetch = async url => {
    assert.equal(url,'/api/v1/downloads/maap-baselines');
    return {ok:true,json:async()=>feed};
  };
  h.run(`state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  const list=h.element('#maap-choices');
  list.querySelector=()=>null;
  h.element('#maap-close').focus=()=>{};
  h.context.openMAAPPicker({dataset:{maapKey:key}});
  assert.equal(h.element('#maap-picker').open,true);
  await new Promise(resolve=>setImmediate(resolve));
  assert.match(list.innerHTML,/data-maap-code="BD".*部署 2026-11-25 · 官方观测起始日 2024-07-25.*最新.*data-maap-code="BC"/);
  assert.doesNotMatch(list.innerHTML,/data-maap-code="BA"/);
  list.onclick({target:{closest:()=>({dataset:{maapCode:'BD'}})}});
  assert.equal(h.element('#maap-picker').open,false);
  assert.equal(h.run(`state.downloads.productOptions['${key}'].processingBaseline`),'BD');
  const alias = {...product,product_key:key.replace('Validated','InstChecked')};
  const choices=h.context.maapChoiceList([product,alias],feed,'BC',false,'acm');
  assert.equal((choices.match(/data-maap-code="BC"/g)||[]).length,1);
  assert.match(choices,/data-maap-code="BC" aria-pressed="true"/);
  assert.match(h.context.maapChoiceList([product],feed,'',true,'xyz'),/没有匹配/);
});

test('MAAP deployment bars include history but only the latest three available codes can be ordered', () => {
  const h = harness();
  const periods = ['AA','AB','AC','AD','AE'].map((code,i) => ({
    code, deployment:'2025-0'+(i+1)+'-01', end:'2025-0'+(i+2)+'-01', valid_from:'2024-07-25',
    processor:'AC', version:'1.0', available:i!==1
  }));
  const feed = {products:{ACM_CAP_2B:periods.slice(-3)},history:{ACM_CAP_2B:periods}};
  const types = new Set(['ACM_CAP_2B','AUX_OTH_1D']);
  const chart = h.context.maapTimeline(types, feed, 'acm');
  assert.equal(chart.end,'2025-06-01');
  assert.equal((chart.html.match(/class="pick"/g)||[]).length,3);
  assert.match(chart.html,/class="off" aria-label="ACM_CAP_2B  ·  AB/);
  assert.match(chart.html,/class="past" aria-label="ACM_CAP_2B  ·  AA/);
  assert.equal(h.context.maapTimeline(types,feed,'xyz'),null);
  const options = h.context.maapChoiceList([{product_key:'earthcare:X_MAAP:ACM_CAP_2B'}],feed,'',true);
  assert.match(options,/最近三版.*data-maap-code="AE".*data-maap-code="AD".*data-maap-code="AC"/);
  assert.doesNotMatch(options,/data-maap-code="A[AB]"/);
});

test('MAAP guidance explains a partial year, keeps the manual choice and allows returning to automatic', () => {
  const h = harness();
  const key = 'earthcare:EarthCAREL2Products_MAAP:AC__TC__2B';
  const product = {source_id:'earthcare',product_key:key,processing_baselines:['BA','BC','BD'],time_profile:{kind:'observation'}};
  const feed = {products:{AC__TC__2B:[
    {code:'BA',valid_from:'2024-07-25'}, {code:'BC',valid_from:'2025-11-18'}, {code:'BD',valid_from:'2026-11-25'}]}};
  h.run(`maapFeed=${JSON.stringify(feed)};state.downloads.catalog=[${JSON.stringify(product)}];state.downloads.selectedProducts.add('${key}')`);
  h.context.renderDownloadSelection();
  assert.match(h.element('#dl-next').textContent,/起止日期/);
  h.element('#dl-start').value='2025-01-01';
  h.element('#dl-end').value='2025-12-31';
  h.context.changeDownloadProductOption(key,'processing-baseline','BC');
  const html=h.element('#dl-selected-products').innerHTML;
  assert.match(html,/2025-01-01 至 2025-11-17.*尝试 BA.*改为自动/);
  assert.equal(h.context.downloadSettings(product).processingBaseline,'BC');
  const range = h.context.downloadProductInterval(product,h.context.downloadSettings(product));
  const choices = h.context.maapChoiceList([product],feed,'BC',true,'',range);
  assert.match(choices,/BD.*早于起始日.*BC.*可能缺前段/);
  h.context.changeDownloadProductOption(key,'processing-baseline','');
  assert.match(h.element('#dl-selected-products').innerHTML,/可能匹配 BA、BC.*多个版本/);
  assert.match(h.element('#dl-next').textContent,/官方时间线.*预览后再确认提交/);
  assert.equal(h.context.maapAdvice({...product,product_key:'earthcare:GPortal:AC__TC__2B'},{}),null);
});
