// The Services list's logic (plan 0020 D1) and the relative time (src/lib/time.ts).
import assert from 'node:assert/strict';
import test from 'node:test';
import { COLLAPSED_KEY, matchesFilter, matchesQuery, projectPills, readCollapsed, showingText, writeCollapsed } from '../src/lib/serviceslist.ts';
import { relative } from '../src/lib/time.ts';

const NOW = Date.parse('2026-12-09T12:23:00Z');
const ago = (ms) => new Date(NOW - ms).toISOString();

test('relative time: just now, minutes, hours under 48 h, then days; unknown and never are honest', () => {
	assert.equal(relative(ago(20_000), NOW), 'just now');
	assert.equal(relative(ago(59_999), NOW), 'just now');
	assert.equal(relative(ago(60_000), NOW), '1 min ago');
	assert.equal(relative(ago(18 * 60_000), NOW), '18 min ago');
	assert.equal(relative(ago(59 * 60_000 + 59_000), NOW), '59 min ago');
	assert.equal(relative(ago(60 * 60_000), NOW), '1 h ago');
	assert.equal(relative(ago(47 * 3_600_000 + 59 * 60_000), NOW), '47 h ago');
	assert.equal(relative(ago(48 * 3_600_000), NOW), '2 days ago');
	assert.equal(relative(ago(10 * 86_400_000), NOW), '10 days ago');
	assert.equal(relative(new Date(NOW + 5000).toISOString(), NOW), 'just now'); // a little skew
	assert.equal(relative(undefined, NOW), 'never');
	assert.equal(relative('', NOW), 'never');
	assert.equal(relative('garbage', NOW), 'unknown');
	assert.equal(relative('1970-01-01T00:00:00Z', NOW), 'unknown');
});

const row = (name, image, state = 'running', extra = {}) => ({ service: `p/${name}`, project: 'p', name, image_ref: image, state, last_deploy: null, ...extra });

test('the search matches the name or the image, case-insensitively', () => {
	const r = row('Api', 'ghcr.io/Example/api:1.9');
	assert.ok(matchesQuery(r, ''));
	assert.ok(matchesQuery(r, 'AP'));
	assert.ok(matchesQuery(r, 'example/api'));
	assert.ok(matchesQuery(r, '  1.9 '));
	assert.ok(!matchesQuery(r, 'redis'));
});

test('the chips use the Overview rule for attention, and deploying and not deployed by state', () => {
	const attn = (s) => s.state !== 'running' || s.last_deploy?.status === 'failed';
	const failed = row('a', 'x', 'running', { last_deploy: { status: 'failed' } });
	const dep = row('b', 'x', 'running', { last_deploy: { status: 'running' } });
	const never = row('c', 'x', 'not_deployed');
	assert.deepEqual([failed, dep, never].map((s) => matchesFilter(s, 'attention', attn)), [true, false, true]);
	assert.deepEqual([failed, dep, never].map((s) => matchesFilter(s, 'deploying', attn)), [false, true, false]);
	assert.deepEqual([failed, dep, never].map((s) => matchesFilter(s, 'notdeployed', attn)), [false, false, true]);
	assert.ok([failed, dep, never].every((s) => matchesFilter(s, 'all', attn)));
});

test('project pills: counts, words, and problems marked bad', () => {
	const rows = [
		row('a', 'x', 'running'),
		row('b', 'x', 'running', { last_deploy: { status: 'failed' } }),
		row('c', 'x', 'running', { last_deploy: { status: 'running' } }),
		row('d', 'x', 'running', { oom: { at: 'x' } }),
		row('e', 'x', 'unknown'),
		row('f', 'x', 'not_deployed')
	];
	const p = Object.fromEntries(projectPills(rows).map((x) => [x.key, x]));
	assert.equal(p.running.text, '3 running');
	assert.equal(p.deploying.text, '1 deploying');
	assert.equal(p.failed.text, '1 failed deploy');
	assert.ok(p.failed.bad && p.oom.bad && !p.running.bad && !p.unknown.bad);
	assert.equal(p.unknown.text, '1 unknown');
	assert.equal(p.notdeployed.text, '1 not deployed');
	assert.deepEqual(projectPills([]), []);
	assert.ok(projectPills([row('a', 'x', 'exited')]).every((x) => !/▲/.test(x.symbol)), 'no triangle glyphs in new UI');
});

const store = (initial) => {
	const m = new Map(initial ? [[COLLAPSED_KEY, initial]] : []);
	return { getItem: (k) => m.get(k) ?? null, setItem: (k, v) => m.set(k, v), m };
};

test('collapsed projects: read drops unknown names and caps; damaged or blocked storage reads as none', () => {
	assert.deepEqual([...readCollapsed(['shop', 'blog'], store('["shop","gone",3]'))], ['shop']);
	assert.deepEqual([...readCollapsed(['shop'], store('{"a":1}'))], []);
	assert.deepEqual([...readCollapsed(['shop'], store('not json'))], []);
	assert.deepEqual([...readCollapsed(['shop'], undefined)], []);
	const throwing = { getItem: () => { throw new DOMException('blocked'); } };
	assert.deepEqual([...readCollapsed(['shop'], throwing)], []);
	const many = Array.from({ length: 150 }, (_, i) => `p${i}`);
	assert.equal(readCollapsed(many, store(JSON.stringify(many))).size, 100);
});

test('collapsed projects: write keeps at most 100 names and never throws', () => {
	const s = store();
	writeCollapsed(Array.from({ length: 150 }, (_, i) => `p${i}`), s);
	assert.equal(JSON.parse(s.m.get(COLLAPSED_KEY)).length, 100);
	assert.doesNotThrow(() => writeCollapsed(['a'], { setItem: () => { throw new DOMException('full'); } }));
	assert.doesNotThrow(() => writeCollapsed(['a'], undefined));
});

test('the status line says Showing N of M only while a filter is on', () => {
	assert.equal(showingText(5, 5, false), '');
	assert.equal(showingText(2, 5, true), 'Showing 2 of 5 services');
	assert.equal(showingText(1, 1, true), 'Showing 1 of 1 service');
	assert.equal(showingText(0, 5, true), 'No services match.');
});

import { PRESETS, presetOf, scheduleWords } from '../src/lib/schedule.ts';

test('schedule presets: exact match selects, anything else is Custom, words for the list', () => {
	assert.deepEqual(PRESETS.map((p) => p.cron), ['0 3 * * *', '0 */6 * * *', '0 3 * * 0', '']);
	assert.equal(presetOf('0 3 * * *'), 'daily');
	assert.equal(presetOf(' 0 */6 * * * '), 'six');
	assert.equal(presetOf('0 3 * * 0'), 'weekly');
	assert.equal(presetOf(''), 'off');
	assert.equal(presetOf('@daily'), 'custom');
	assert.equal(presetOf('30 3 * * *'), 'custom');
	assert.equal(scheduleWords('0 3 * * *'), 'Daily at 03:00');
	assert.equal(scheduleWords('@daily'), 'Custom: @daily');
	assert.equal(scheduleWords(''), 'No schedule');
	assert.equal(scheduleWords(undefined), 'No schedule');
});

import { cpu, execCommand, mem, psCommand, safeName, safeProject, uptime } from '../src/lib/runtime.ts';

test('runtime helpers: uptime, memory, cpu, and the two copyable commands', () => {
	const at = '2026-12-09T12:23:00Z';
	assert.equal(uptime('2026-12-09T09:11:00Z', at), '3 h 12 min');
	assert.equal(uptime('2026-12-09T12:22:30Z', at), '30 s');
	assert.equal(uptime('2026-12-09T12:03:00Z', at), '20 min');
	assert.equal(uptime('2026-12-05T08:23:00Z', at), '4 days 4 h');
	assert.equal(uptime(undefined, at), 'unknown');
	assert.equal(uptime('2026-12-10T00:00:00Z', at), 'unknown');
	assert.equal(mem(212 * 1048576), '212 MiB');
	assert.equal(mem(1.5 * 1073741824), '1.5 GiB');
	assert.equal(mem(undefined), 'unknown');
	assert.equal(mem(0), '0.0 MiB');
	assert.equal(cpu(1.44), '1.4 %');
	assert.equal(cpu(null), 'unknown');
	assert.equal(psCommand('shop'), "docker ps --filter 'name=^sd-shop-'");
	assert.equal(execCommand('sd-shop-api-d127-a1'), 'docker exec -it sd-shop-api-d127-a1 sh');
	assert.ok(safeName('sd-shop-api-d127-a1'));
	assert.ok(!safeName('sd-shop-api') && !safeName('sd-shop-api-d1-a1; rm -rf /') && !safeName('SD-shop-api-d1-a1') && !safeName('sd-shop-api-d1-a1\n'));
	assert.ok(!safeName('sd-' + 'a'.repeat(95) + '-d1-a1'), 'longer than 96');
	assert.equal(psCommand("shop'; rm"), '');
	assert.equal(psCommand(''), '');
	assert.equal(psCommand('Shop'), '');
	assert.ok(safeProject('shop-x') && !safeProject('shop--x') && !safeProject('1shop') && !safeProject('a'.repeat(31)));
	assert.equal(execCommand('x; reboot'), '');
	assert.ok(!safeName('a b') && !safeName('x;rm') && !safeName("a'b") && !safeName(undefined) && !safeName(''));
});

test('a moved app and a held app are said, and a moved one is not "not deployed"', () => {
	const rows = [row('a', 'x', 'moved'), row('b', 'x', 'exited', { restore_held: true })];
	const pills = projectPills(rows);
	assert.deepEqual(pills.filter((p) => ['moved', 'held', 'notdeployed'].includes(p.key)).map((p) => [p.text, p.bad]), [['1 held after a restore', true], ['1 moved', false]]);
	assert.equal(matchesFilter(rows[0], 'notdeployed', () => false), false);
});
