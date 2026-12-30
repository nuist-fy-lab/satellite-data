// Product timelines: one canvas that paints only the visible rows.
const DAY = 86400000;
const START = 10957; // 2000-01-01
const LANE = 15, PAD = 7, HEAD = 28, MIN_SPAN = 14;
const TONES = {
  stable: ['#21864a', '稳定推荐'], weak: ['#dba53a', '依据偏弱'],
  frontier: ['#8ec5fb', '前沿'], older: ['#a5dcb6', '旧版'], latest: ['#a3b8cc', '最新版'],
};
const PLAIN = TONES.latest[0], LOCAL = '#24292f';
const ACCESS = {calval: ' Cal/Val', commissioning: ' Commissioning'};
const SOURCES = ['earthcare', 'goes19', 'goes18', 'goes17', 'goes16', 'himawari9', 'himawari8', 'mtg', 'modis', 'viirs', 'sentinel', 'gpm', 'calipso', 'cloudsat', 'iasi', 'iasi-ng'];

export const dayOf = date => Math.floor(Date.parse(date) / DAY);
export const dateOf = day => new Date(day * DAY).toISOString().slice(0, 10);
const esc = value => String(value ?? '').replace(/[&<>"]/g, c => ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;'})[c]);

// The API alternates gaps and lengths. Ranges come back as [first, end).
export function unpack(packed = []) {
  const out = [];
  for (let i = 0, at = 0; i + 1 < packed.length; i += 2) {
    const from = at + packed[i];
    at = from + packed[i + 1];
    out.push([from, at]);
  }
  return out;
}

const firstEndingAfter = (runs, day) => {
  let low = 0, high = runs.length;
  while (low < high) {
    const mid = (low + high) >> 1;
    if (runs[mid][1] > day) high = mid; else low = mid + 1;
  }
  return low;
};

// The run or gap around a day, as inclusive dates. An open side is null.
export function around(runs, day) {
  const i = firstEndingAfter(runs, day);
  const hit = i < runs.length && runs[i][0] <= day;
  return hit ? {hit, from: runs[i][0], to: runs[i][1] - 1}
    : {hit, from: i ? runs[i - 1][1] : null, to: i < runs.length ? runs[i][0] - 1 : null};
}

export function zoom([from, to], factor, at, [low, high]) {
  const span = Math.min(high - low, Math.max(MIN_SPAN, (to - from) * factor));
  return clamp([at - (at - from) * span / (to - from), 0], span, [low, high]);
}

export function clamp([from], span, [low, high]) {
  const start = Math.max(low, Math.min(from, high - span));
  return [start, start + span];
}

// Ticks sit on calendar boundaries. Every step keeps labels clear of each other.
export function ticks([from, to], width) {
  const perDay = width / (to - from);
  const [unit, step] = [['d', 1], ['d', 2], ['d', 7], ['m', 1], ['m', 3], ['y', 1], ['y', 2], ['y', 5], ['y', 10]]
    .find(([unit, step]) => step * {d: 1, m: 28, y: 365}[unit] * perDay >= 44) || ['y', 20];
  const out = [];
  const start = new Date(Math.floor(from) * DAY);
  let year = start.getUTCFullYear(), month = unit === 'y' ? 0 : start.getUTCMonth();
  if (unit === 'y') year -= year % step;
  if (unit === 'm') month -= month % step;
  for (;; unit === 'y' ? year += step : month += unit === 'm' ? step : 1) {
    const first = Math.round(Date.UTC(year, month, 1) / DAY);
    if (first >= to) return out;
    const at = new Date(first * DAY);
    const y = at.getUTCFullYear(), m = at.getUTCMonth() + 1;
    const days = Math.round(Date.UTC(y, m, 1) / DAY) - first;
    for (let d = 0; d < (unit === 'd' ? days : 1); d += step) {
      // Leave room before the next month label.
      if (d && days - d < step / 2) break;
      const day = first + d;
      if (day >= from && day < to) {
        out.push({day, major: unit === 'y' || !d && (unit === 'd' || m === 1),
          label: unit === 'y' || !d && m === 1 ? String(y) : d ? m + '/' + (d + 1) : m + '月'});
      }
    }
  }
}

const rank = p => {
  const source = SOURCES.indexOf(p.source);
  return (source < 0 ? 99 : source) * 10 + (p.access === 'calval' ? 1 : p.access === 'commissioning' ? 2 : 0);
};

export function prepare(data) {
  const products = data.products.map(p => ({
    ...p, group: (p.satellite || p.source) + (ACCESS[p.access] || ''),
    text: [p.name, p.title, p.satellite, p.instrument, p.level].join(' ').toLowerCase(),
    rows: p.rows.map(row => ({...row, days: unpack(row.days), local: unpack(row.local)})),
  }));
  products.sort((a, b) => rank(a) - rank(b) || a.group.localeCompare(b.group) ||
    String(a.level).localeCompare(String(b.level)) || a.name.localeCompare(b.name));
  return products;
}

export function select(products, {query = '', group = '', local = false} = {}) {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  return products.filter(p => (!group || p.group === group) && (!local || p.rows.some(row => row.local.length)) &&
    words.every(word => p.text.includes(word) || p.rows.some(row => row.code?.toLowerCase() === word)));
}

export function layout(products, collapsed = new Set()) {
  const groups = [];
  let top = 0;
  for (const product of products) {
    let group = groups.at(-1);
    if (group?.name !== product.group) {
      group = {name: product.group, top, open: !collapsed.has(product.group), items: []};
      groups.push(group);
      top += HEAD;
    }
    const height = PAD + LANE * product.rows.length;
    group.items.push({product, top, height});
    if (group.open) top += height;
    group.end = top;
  }
  return {groups, height: top};
}

// How many products have data, as steps [day, count].
export function density(products) {
  const change = new Map();
  for (const p of products) {
    const ranges = p.rows.flatMap(row => row.days).sort((a, b) => a[0] - b[0]);
    let end = -Infinity;
    for (const [from, to] of ranges) {
      if (to <= end) continue;
      if (from > end) change.set(from, (change.get(from) || 0) + 1);
      else change.set(end, (change.get(end) || 0) + 1);
      change.set(to, (change.get(to) || 0) - 1);
      end = to;
    }
  }
  let count = 0;
  return [...change].sort((a, b) => a[0] - b[0]).filter(([, delta]) => delta).map(([day, delta]) => [day, count += delta]);
}

// Average the steps over each pixel, so narrow gaps fade instead of striping.
export function columns(steps, [from, to], width) {
  const out = new Float32Array(Math.ceil(width)), scale = width / (to - from);
  for (let i = 0; i + 1 < steps.length; i++) {
    if (!steps[i][1]) continue;
    const left = Math.max(0, (steps[i][0] - from) * scale), right = Math.min(width, (steps[i + 1][0] - from) * scale);
    for (let px = Math.floor(left); px < right; px++) out[px] += steps[i][1] * (Math.min(right, px + 1) - Math.max(left, px));
  }
  return out;
}

const store = {
  get(key) { try { return JSON.parse(localStorage.getItem(key)); } catch { return null; } },
  set(key, value) { try { localStorage.setItem(key, JSON.stringify(value)); } catch {} },
};
const COLLAPSED = 'satellite-data-timeline-collapsed';

let ui;

export function show(root, json) {
  ui ||= create(root, json);
  ui.start();
}
export function hide() { ui?.stop(); }

function create(root, json) {
  const $ = name => root.querySelector('#timeline-' + name);
  const board = $('board'), head = $('head'), body = $('body'), rows = $('rows'), plot = $('plot'), tip = $('tip');
  const search = $('search'), satellite = $('satellite'), local = $('local'), status = $('status'), fold = $('fold');
  let products = [], chosen = [], plan = layout([]), total = [], today = dayOf(new Date().toISOString());
  let bounds = [today - 3650, today + 1], view = bounds;
  // Few products start before 2000. They would squeeze all the others.
  const home = () => [Math.max(bounds[0], Math.min(START, today - 365)), bounds[1]];
  let collapsed = new Set(store.get(COLLAPSED) || ['EarthCARE Cal/Val', 'EarthCARE Commissioning']);
  let active = false, timer = 0, frame = 0, saver = 0, pointer = null, side = 0, width = 0;

  const x = day => (day - view[0]) / (view[1] - view[0]) * width;
  const dayAt = px => view[0] + px / width * (view[1] - view[0]);
  const draw = () => { frame ||= requestAnimationFrame(() => { frame = 0; if (active) paint(); }); };
  const setView = next => { view = next; draw(); save(); };
  const pan = days => setView(clamp([view[0] + days], view[1] - view[0], bounds));
  const zoomBy = (factor, at = (view[0] + view[1]) / 2) => setView(zoom(view, factor, at, bounds));

  function save() {
    clearTimeout(saver);
    saver = setTimeout(() => {
      if (!active) return;
      const query = new URLSearchParams();
      if (search.value.trim()) query.set('q', search.value.trim());
      if (satellite.value) query.set('satellite', satellite.value);
      if (local.checked) query.set('local', '1');
      if (home().some((day, i) => day !== view[i])) {
        query.set('from', dateOf(Math.floor(view[0])));
        query.set('to', dateOf(Math.ceil(view[1]) - 1));
      }
      history.replaceState(history.state, '', location.pathname + (query.size ? '?' + query : ''));
    }, 300);
  }

  function restore() {
    const query = new URLSearchParams(location.search);
    search.value = query.get('q') || '';
    local.checked = query.get('local') === '1';
    satellite.dataset.wanted = query.get('satellite') || '';
    const from = dayOf(query.get('from')), to = dayOf(query.get('to')) + 1;
    return to - from >= 1 ? [from, to] : null;
  }

  function choose(wanted) {
    chosen = select(products, {query: search.value, group: satellite.value, local: local.checked});
    plan = layout(chosen, search.value.trim() || satellite.value ? new Set() : collapsed);
    total = density(chosen);
    for (const group of plan.groups) group.steps = null;
    const untouched = home().every((day, i) => day === view[i]);
    const first = chosen.reduce((low, p) => p.rows.reduce((low, row) => Math.min(low, row.days[0]?.[0] ?? low, row.local[0]?.[0] ?? low), low), Infinity);
    bounds = [Math.min(first, today - 30), today + 1];
    const next = wanted || (untouched ? home() : view);
    view = clamp(next, Math.min(bounds[1] - bounds[0], Math.max(MIN_SPAN, next[1] - next[0])), bounds);
    rows.style.height = plan.height + 'px';
    const pending = products.reduce((sum, p) => sum + p.rows.filter(row => row.pending).length, 0);
    status.textContent = !products.length ? '' : !chosen.length ? '没有匹配的产品'
      : pending ? '正在向官网拉取索引，剩余 ' + pending + ' 个产品' : '';
    const tones = new Set(chosen.flatMap(p => p.rows.map(row => row.tone)));
    for (const item of root.querySelectorAll('[data-tone]')) item.hidden = !tones.has(item.dataset.tone);
    fold.textContent = plan.groups.some(group => group.open) ? '全部收起' : '全部展开';
    fold.hidden = !!(search.value.trim() || satellite.value) || !plan.groups.length;
    draw();
  }

  async function load(wanted) {
    clearTimeout(timer);
    try {
      const data = await json('/api/timeline');
      if (!active) return;
      today = data.today;
      products = prepare(data);
      const value = satellite.dataset.wanted ?? satellite.value;
      delete satellite.dataset.wanted;
      satellite.replaceChildren(new Option('全部卫星', ''), ...[...new Set(products.map(p => p.group))].map(name => new Option(name, name)));
      satellite.value = value;
      if (satellite.selectedIndex < 0) satellite.value = '';
      choose(wanted);
    } catch (error) {
      if (active) status.textContent = error.message;
    }
    if (active) timer = setTimeout(load, products.some(p => p.rows.some(row => row.pending)) || !products.length ? 60000 : 600000);
  }

  function prepareCanvas(canvas, w, h) {
    const scale = devicePixelRatio || 1;
    if (canvas.width !== Math.round(w * scale) || canvas.height !== Math.round(h * scale)) {
      canvas.width = Math.round(w * scale);
      canvas.height = Math.round(h * scale);
      canvas.style.width = w + 'px';
      canvas.style.height = h + 'px';
    }
    const g = canvas.getContext('2d');
    g.setTransform(scale, 0, 0, scale, 0, 0);
    g.clearRect(0, 0, w, h);
    g.font = '11px ' + getComputedStyle(board).fontFamily;
    g.textBaseline = 'middle';
    return g;
  }

  function bars(g, runs, y, height, colour) {
    g.fillStyle = colour;
    for (let i = firstEndingAfter(runs, view[0]); i < runs.length && runs[i][0] < view[1]; i++) {
      const left = Math.max(0, x(runs[i][0]));
      g.fillRect(left, y, Math.max(1, Math.min(width, x(runs[i][1])) - left), height);
    }
  }

  function summary(steps, range, place) {
    const peak = Math.max(1, ...steps.map(step => step[1]));
    columns(steps, range, width).forEach((count, px) => { if (count > 0) place(px, count / peak); });
  }

  function paint() {
    side = fold.parentElement.offsetWidth;
    width = Math.max(1, body.clientWidth - side);
    const height = body.clientHeight, scroll = body.scrollTop;
    paintHead();
    const g = prepareCanvas(plot, width, height);
    const marks = ticks(view, width);
    g.fillStyle = '#eaeef2';
    for (const tick of marks) g.fillRect(Math.round(x(tick.day)), 0, 1, height);
    let labels = '';
    for (const group of plan.groups) {
      if (group.end < scroll) continue;
      if (group.top > scroll + height) break;
      if (group.open) for (const {product, top, height: tall} of group.items) {
        if (top + tall < scroll || top > scroll + height) continue;
        const y = top - scroll;
        g.fillStyle = '#f0f2f5';
        g.fillRect(0, Math.round(y + tall) - 1, width, 1);
        product.rows.forEach((row, i) => {
          const at = y + 4 + i * LANE;
          bars(g, row.days, at, 9, TONES[row.tone]?.[0] || PLAIN);
          bars(g, row.local, at + 9, 4, LOCAL);
          if (row.days.length || row.local.length) return;
          g.fillStyle = '#57606a';
          g.fillText(row.pending ? '待索引' : '官方无数据', 8, at + 7);
        });
        labels += '<div class="tl-label" style="top:' + top + 'px;height:' + tall + 'px" title="' +
          esc([product.name, product.title, [product.instrument, product.level].filter(Boolean).join(' ')].filter(Boolean).join('\n')) + '"><span>' +
          esc(product.name) + '</span>' +
          (product.rows[0].code ? '<ul>' + product.rows.map(row => '<li>' + esc(row.code) + '</li>').join('') + '</ul>' : '') + '</div>';
      }
      // The heading stays on top while its products scroll by.
      const top = Math.max(group.top, Math.min(scroll, group.end - HEAD));
      g.fillStyle = group.open ? '#f6f8fa' : '#fff';
      g.fillRect(0, top - scroll, width, HEAD);
      g.fillStyle = '#eaeef2';
      g.fillRect(0, Math.round(top - scroll) + HEAD - 1, width, 1);
      if (!group.open) {
        group.steps ||= density(group.items.map(item => item.product));
        g.fillStyle = PLAIN;
        summary(group.steps, view, (px, share) => {
          g.globalAlpha = .2 + .8 * share;
          g.fillRect(px, top - scroll + 9, 1, 10);
        });
        g.globalAlpha = 1;
      }
      labels += '<button type="button" class="tl-group" data-group="' + esc(group.name) + '" aria-expanded="' + group.open +
        '" style="top:' + top + 'px"><i aria-hidden="true"></i>' + esc(group.name) + '<small>' + group.items.length + '</small></button>';
    }
    if (labels !== rows.dataset.drawn) {
      const focused = rows.contains(document.activeElement) ? document.activeElement.dataset.group : null;
      rows.innerHTML = labels;
      rows.dataset.drawn = labels;
      if (focused) [...rows.querySelectorAll('.tl-group')].find(node => node.dataset.group === focused)?.focus({preventScroll: true});
    }
    if (pointer && pointer.day >= view[0] && pointer.day < view[1]) {
      g.fillStyle = '#0969da';
      g.fillRect(Math.round(x(pointer.day)), 0, 1, height);
    }
  }

  const OVER = 32, RULER = 24;
  const mapX = day => (day - bounds[0]) / (bounds[1] - bounds[0]) * width;
  // Keep a narrow window wide enough to grab.
  const shown = () => {
    const [left, right] = view.map(mapX), room = Math.max(0, 16 - (right - left)) / 2;
    const start = Math.max(0, Math.min(left - room, width - 16));
    return [start, Math.max(start + 16, right)];
  };
  function paintHead() {
    const g = prepareCanvas(head, width, OVER + RULER);
    g.fillStyle = PLAIN;
    summary(total, bounds, (px, share) => {
      const tall = Math.max(1, share * (OVER - 6));
      g.fillRect(px, OVER - tall, 1, tall);
    });
    const [left, right] = shown();
    g.fillStyle = '#ffffffb8';
    g.fillRect(0, 0, left, OVER);
    g.fillRect(right, 0, width - right, OVER);
    g.strokeStyle = '#57606a';
    g.strokeRect(Math.max(.5, left), .5, Math.min(width - .5, right) - Math.max(.5, left), OVER - 1);
    g.fillStyle = '#57606a';
    for (const at of [Math.max(0, left - 2), Math.min(width - 5, right - 3)]) g.fillRect(at, OVER / 2 - 8, 5, 16);
    let free = -Infinity;
    for (const tick of ticks(view, width)) {
      const at = x(tick.day);
      g.fillStyle = '#d0d7de';
      g.fillRect(Math.round(at), OVER + 6, 1, RULER - 6);
      if (at < free || at + 26 > width) continue;
      g.fillStyle = tick.major ? '#24292f' : '#57606a';
      g.fillText(tick.label, at + 5, OVER + 15);
      free = at + 34;
    }
    if (pointer && pointer.day >= view[0] && pointer.day < view[1]) {
      const label = dateOf(Math.floor(pointer.day)), at = Math.max(0, Math.min(width - 78, x(pointer.day) - 39));
      g.fillStyle = '#0969da';
      g.fillRect(at, OVER + 4, 78, 18);
      g.fillStyle = '#fff';
      g.fillText(label, at + 8, OVER + 14);
    }
  }

  function hover(event) {
    const box = body.getBoundingClientRect();
    const px = event.clientX - box.left - side;
    if (px < 0 || px >= width) return leave();
    pointer = {day: dayAt(px)};
    const y = event.clientY - box.top + body.scrollTop;
    const group = plan.groups.find(group => y < group.end && y >= group.top);
    const item = group?.open && event.clientY - box.top >= HEAD ? group.items.find(item => y >= item.top && y < item.top + item.height) : null;
    tip.hidden = !item;
    if (!tip.hidden) {
      const day = Math.floor(pointer.day);
      const row = item.product.rows[Math.max(0, Math.min(item.product.rows.length - 1, Math.floor((y - item.top - 3) / LANE)))];
      const at = around(row.days, day);
      const range = at.from !== null && at.to !== null ? dateOf(at.from) + ' 至 ' + dateOf(at.to)
        : at.from !== null ? dateOf(at.from) + ' 起' : at.to !== null ? dateOf(at.to) + ' 及以前' : '';
      tip.innerHTML = '<b>' + esc(item.product.name) + (row.code ? ' ' + esc(row.code) : '') + '</b>' +
        (row.tone ? '<span>' + TONES[row.tone][1] + '</span>' : '') +
        '<span>' + (row.pending ? '待索引' : at.hit ? '官方有数据' : '官方无数据') + '</span>' + (range && '<span>' + range + '</span>') +
        (around(row.local, day).hit ? '<span>本地已归档</span>' : '');
      const area = board.getBoundingClientRect();
      const left = event.clientX - area.left, top = event.clientY - area.top;
      tip.style.left = Math.max(0, left + 14 + tip.offsetWidth > area.width ? left - 14 - tip.offsetWidth : left + 14) + 'px';
      tip.style.top = Math.max(0, Math.min(area.height - tip.offsetHeight, top + 14)) + 'px';
    }
    draw();
  }
  function leave() { pointer = null; tip.hidden = true; draw(); }

  // Dragging pans both ways with a mouse. On touch the browser scrolls
  // vertically and two fingers zoom.
  const touches = new Map();
  body.addEventListener('pointerdown', event => {
    if (event.button || event.clientX - body.getBoundingClientRect().left < side || event.clientX > body.getBoundingClientRect().left + side + width) return;
    touches.set(event.pointerId, event);
    body.setPointerCapture(event.pointerId);
    body.classList.add('dragging');
    tip.hidden = true;
  });
  body.addEventListener('pointermove', event => {
    const last = touches.get(event.pointerId);
    if (!last) return event.pointerType === 'mouse' ? hover(event) : undefined;
    const perDay = width / (view[1] - view[0]);
    if (touches.size === 2) {
      const other = [...touches].find(([id]) => id !== event.pointerId)[1];
      const before = Math.abs(last.clientX - other.clientX), after = Math.abs(event.clientX - other.clientX);
      if (before > 10 && after > 10) zoomBy(before / after, dayAt((event.clientX + other.clientX) / 2 - body.getBoundingClientRect().left - side));
    } else {
      pan((last.clientX - event.clientX) / perDay);
      if (event.pointerType === 'mouse') body.scrollTop += last.clientY - event.clientY;
    }
    touches.set(event.pointerId, event);
  });
  for (const type of ['pointerup', 'pointercancel']) body.addEventListener(type, event => {
    touches.delete(event.pointerId);
    if (!touches.size) body.classList.remove('dragging');
  });
  body.addEventListener('pointerleave', leave);
  body.addEventListener('scroll', () => { tip.hidden = true; draw(); }, {passive: true});

  const wheel = (event, always) => {
    const box = body.getBoundingClientRect(), at = dayAt(Math.max(0, Math.min(width, event.clientX - box.left - side)));
    const unit = event.deltaMode === 1 ? 16 : 1;
    const across = event.shiftKey && !event.deltaX ? event.deltaY : event.deltaX;
    if (event.ctrlKey || event.metaKey) zoomBy(Math.exp(event.deltaY * unit * (event.deltaMode ? .01 : .008)), at);
    else if (event.shiftKey || Math.abs(across) > Math.abs(event.deltaY)) pan(across * unit / width * (view[1] - view[0]));
    else if (always) zoomBy(Math.exp(event.deltaY * unit * .003), at);
    else return;
    event.preventDefault();
    tip.hidden = true;
  };
  body.addEventListener('wheel', event => wheel(event, false), {passive: false});
  head.addEventListener('wheel', event => wheel(event, true), {passive: false});

  // The overview moves the window, its two edges resize it. The ruler pans.
  head.addEventListener('pointermove', event => {
    if (head.hasPointerCapture(event.pointerId)) return;
    const box = head.getBoundingClientRect(), px = event.clientX - box.left, [left, right] = shown();
    head.style.cursor = event.clientY - box.top > OVER ? 'grab' : Math.min(Math.abs(px - left), Math.abs(px - right)) < 8 ? 'ew-resize' : 'grab';
  });
  head.addEventListener('pointerdown', event => {
    if (event.button) return;
    const box = head.getBoundingClientRect(), px = event.clientX - box.left, [left, right] = shown();
    const over = event.clientY - box.top <= OVER, reach = event.pointerType === 'mouse' ? 8 : 18;
    const edge = !over ? '' : Math.abs(px - right) < reach && (Math.abs(px - right) < Math.abs(px - left) || px > right) ? 'right' : Math.abs(px - left) < reach ? 'left' : '';
    const perPixel = () => (over ? bounds[1] - bounds[0] : view[0] - view[1]) / width;
    if (over && !edge && (px < left || px > right)) pan(bounds[0] + px * perPixel() - (view[0] + view[1]) / 2);
    head.setPointerCapture(event.pointerId);
    let last = event.clientX;
    const move = event => {
      const days = (event.clientX - last) * perPixel();
      last = event.clientX;
      if (edge) {
        const day = bounds[0] + (event.clientX - box.left) * perPixel();
        setView(edge === 'left' ? [Math.max(bounds[0], Math.min(day, view[1] - MIN_SPAN)), view[1]]
          : [view[0], Math.min(bounds[1], Math.max(day, view[0] + MIN_SPAN))]);
      } else pan(days);
    };
    head.addEventListener('pointermove', move);
    const done = () => { head.removeEventListener('pointermove', move); head.removeEventListener('pointerup', done); head.removeEventListener('pointercancel', done); };
    head.addEventListener('pointerup', done);
    head.addEventListener('pointercancel', done);
  });

  body.addEventListener('keydown', event => {
    if (event.target !== body || event.ctrlKey || event.metaKey || event.altKey) return;
    const span = view[1] - view[0];
    const act = {ArrowLeft: () => pan(-span / 10), ArrowRight: () => pan(span / 10), '+': () => zoomBy(.7), '=': () => zoomBy(.7), '-': () => zoomBy(1 / .7)}[event.key];
    if (act) { act(); event.preventDefault(); }
  });
  rows.addEventListener('click', event => {
    const name = event.target.closest('.tl-group')?.dataset.group;
    if (!name) return;
    const group = plan.groups.find(group => group.name === name);
    if (group.open) collapsed.add(name); else collapsed.delete(name);
    store.set(COLLAPSED, [...collapsed]);
    const pinned = body.scrollTop > group.top;
    group.open = !group.open;
    plan = layout(chosen, new Set(plan.groups.filter(group => !group.open).map(group => group.name)));
    rows.style.height = plan.height + 'px';
    if (pinned) body.scrollTop = plan.groups.find(group => group.name === name).top;
    fold.textContent = plan.groups.some(group => group.open) ? '全部收起' : '全部展开';
    draw();
  });
  fold.addEventListener('click', () => {
    const open = plan.groups.some(group => group.open);
    collapsed = new Set(open ? plan.groups.map(group => group.name) : []);
    store.set(COLLAPSED, [...collapsed]);
    body.scrollTop = 0;
    choose();
  });
  search.addEventListener('input', () => { body.scrollTop = 0; choose(); save(); });
  for (const input of [satellite, local]) input.addEventListener('change', () => { body.scrollTop = 0; choose(); save(); });
  $('range').addEventListener('click', event => {
    const button = event.target.closest('button');
    if (!button) return;
    const {zoom: factor, days} = button.dataset;
    if (factor) return zoomBy(Number(factor));
    setView(days ? clamp([bounds[1] - Number(days)], Math.min(Number(days), bounds[1] - bounds[0]), bounds) : bounds);
  });
  new ResizeObserver(draw).observe(body);

  return {
    start() {
      active = true;
      status.textContent = products.length ? status.textContent : '读取时间线…';
      load(products.length ? undefined : restore());
      draw();
    },
    stop() { active = false; clearTimeout(timer); clearTimeout(saver); },
  };
}
