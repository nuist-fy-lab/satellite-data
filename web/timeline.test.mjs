import assert from 'node:assert/strict';
import test from 'node:test';
import {around, clamp, columns, dateOf, dayOf, density, layout, prepare, select, ticks, unpack, zoom} from './static/timeline.js';

const product = (name, extra = {}) => ({key: name, name, source: 'goes18', satellite: 'GOES-18', rows: [{}], ...extra});

test('packed days become half-open ranges', () => {
  assert.deepEqual(unpack([10, 3, 2, 1]), [[10, 13], [15, 16]]);
  assert.deepEqual(unpack(), []);
  assert.equal(dateOf(dayOf('2024-02-29')), '2024-02-29');
});

test('a day resolves to its run or gap', () => {
  const runs = [[10, 13], [15, 16]];
  assert.deepEqual(around(runs, 12), {hit: true, from: 10, to: 12});
  assert.deepEqual(around(runs, 13), {hit: false, from: 13, to: 14});
  assert.deepEqual(around(runs, 9), {hit: false, from: null, to: 9});
  assert.deepEqual(around(runs, 16), {hit: false, from: 16, to: null});
});

test('zoom keeps the day under the cursor and stays inside the archive', () => {
  const [from, to] = zoom([100, 200], .5, 150, [0, 1000]);
  assert.deepEqual([from, to], [125, 175]);
  assert.deepEqual(zoom([100, 200], 100, 150, [0, 1000]), [0, 1000]);
  const [a, b] = zoom([100, 200], .001, 150, [0, 1000]);
  assert.ok(Math.abs(b - a - 14) < 1e-9 && a < 150 && b > 150);
  assert.deepEqual(clamp([990], 100, [0, 1000]), [900, 1000]);
});

test('ticks fall on calendar boundaries and keep their distance', () => {
  for (const [from, to] of [['1998-01-01', '2026-12-31'], ['2020-01-01', '2026-12-31'], ['2025-12-20', '2026-12-31'], ['2026-01-20', '2026-04-10'], ['2026-02-20', '2026-03-06']]) {
    const marks = ticks([dayOf(from), dayOf(to)], 1000);
    assert.ok(marks.length >= 4 && marks.length <= 23, `${from}: ${marks.length} ticks`);
    for (let i = 1; i < marks.length; i++) assert.ok((marks[i].day - marks[i - 1].day) * 1000 / (dayOf(to) - dayOf(from)) >= 35);
  }
  assert.deepEqual(ticks([dayOf('2025-11-15'), dayOf('2026-03-20')], 300).map(t => t.label), ['12月', '2026', '2月', '3月']);
});

test('EarthCARE leads, restricted collections follow, and search matches baselines', () => {
  const ec = (name, access) => product(name, {source: 'earthcare', satellite: 'EarthCARE', access, rows: [{code: 'BA', days: [100, 2]}]});
  const all = prepare({products: [product('ABI-L1b-RadF', {instrument: 'ABI', rows: [{days: [1, 1], local: [1, 1]}]}), ec('ACM_CAP_2B', 'calval'), ec('ACM_CAP_2B', 'open')]});
  assert.deepEqual(all.map(p => p.group), ['EarthCARE', 'EarthCARE Cal/Val', 'GOES-18']);
  assert.deepEqual(select(all, {query: 'acm ba'}).map(p => p.group), ['EarthCARE', 'EarthCARE Cal/Val']);
  assert.deepEqual(select(all, {query: 'abi radf'}).map(p => p.name), ['ABI-L1b-RadF']);
  assert.deepEqual(select(all, {local: true}).map(p => p.name), ['ABI-L1b-RadF']);
  assert.deepEqual(select(all, {group: 'EarthCARE'}).length, 1);
});

test('collapsed groups only take their heading', () => {
  const list = [product('A'), product('B', {rows: [{}, {}, {}]}), product('C', {satellite: 'GOES-19'})].map(p => ({...p, group: p.satellite}));
  const open = layout(list), folded = layout(list, new Set(['GOES-18']));
  assert.equal(open.height - folded.height, open.groups[0].end - open.groups[0].top - (folded.groups[0].end - folded.groups[0].top));
  assert.ok(open.groups[0].items[1].height > open.groups[0].items[0].height);
  assert.equal(folded.groups[1].top, folded.groups[0].end);
});

test('density counts a product once however many baselines overlap', () => {
  const list = [{rows: [{days: [[0, 10]]}, {days: [[5, 15], [20, 21]]}]}, {rows: [{days: [[8, 12]]}]}];
  assert.deepEqual(density(list), [[0, 1], [8, 2], [12, 1], [15, 0], [20, 1], [21, 0]]);
});

test('summary columns average the days behind each pixel', () => {
  assert.deepEqual([...columns([[0, 4], [5, 0], [15, 2], [40, 0]], [0, 40], 4)], [2, 1, 2, 2]);
  assert.deepEqual([...columns([[0, 4], [5, 0]], [10, 20], 2)], [0, 0]);
});
