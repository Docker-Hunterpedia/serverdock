// Scheduled jobs and commands around a deploy (src/lib/tasks.ts), and the .env import (src/lib/dotenv.ts). Plan 0037.
import assert from 'node:assert/strict';
import test from 'node:test';
import { argvOf, cronOf, lineOf, runMark, scheduleText, took, whenOf } from '../src/lib/tasks.ts';
import { applyImport, looksSecret, parseDotenv, planImport } from '../src/lib/dotenv.ts';

test('a command line and its argv are each other’s inverse', () => {
	for (const argv of [['/bin/sh', '-c', 'cd /app && npm run migrate'], ['node', 'a b.js', '--name=x'], ['echo', '', "it's", '"q"', 'back\\slash'], ['/bin/sh', '-c'], ['/bin/sh', 'x.sh']]) {
		assert.deepEqual(argvOf(lineOf(argv)), argv);
	}
	assert.deepEqual(lineOf(['/bin/sh', '-c', 'ls | wc']), { text: 'ls | wc', shell: true });
	assert.deepEqual(argvOf({ text: 'npm run "my task" a\\ b', shell: false }), ['npm', 'run', 'my task', 'a b']);
	assert.equal(argvOf({ text: 'echo "open', shell: false }), undefined);
	assert.deepEqual(argvOf({ text: '   ', shell: true }), []);
	assert.deepEqual(lineOf(undefined), { text: '', shell: true });
});

test('a schedule survives the form, and one the form cannot say stays as it is', () => {
	for (const c of ['*/5 * * * *', '*/15 * * * *', '*/10 * * * *', '0 * * * *', '30 3 * * *', '0 9 * * 1', '5 0 1 * *', '@daily', '0 9 * * MON-FRI', '0 3 1 * 1', '61 3 * * *', '0 0 1 1 *']) assert.equal(cronOf(whenOf(c)), c, c);
	assert.equal(scheduleText('30 3 * * *'), 'Every day at 03:30');
	assert.equal(scheduleText('0 9 * * 0'), 'Every Sunday at 09:00');
	assert.equal(scheduleText('0 3 1 * 1'), '0 3 1 * 1');
	assert.equal(cronOf({ every: 'day', time: '', day: '1', cron: '' }), undefined);
	assert.equal(cronOf({ every: 'custom', time: '', day: '1', cron: '  ' }), undefined);
});

test('a run state this panel does not know is never a success', () => {
	assert.equal(runMark({ state: 'succeeded' }).word, 'Succeeded');
	for (const state of ['constructor', '__proto__', 'new_state']) assert.equal(runMark({ state }).word, 'Unknown');
	assert.equal(runMark({ state: 'timed_out' }).icon, 'error');
	assert.equal(took({ started_at: '2026-12-01T00:00:00Z', finished_at: '2026-12-01T00:03:05Z' }), '3 min 5 s');
	assert.equal(took({ started_at: '2026-12-01T00:00:00Z' }), '');
});

test('.env: comments, quotes, several lines, export and doubles', () => {
	const { vars, problems } = parseDotenv(
		'\uFEFF# a comment\r\nexport A=1\nB = two words  # note\nC="x\\ny # kept"\nD=\'raw \\n $HOME\'\nKEY="-----BEGIN\nabc\n-----END" # pem\nE=\nF=a#b\nA=2\nURL=postgres://u:p@h/db?x=1\nG= # only a note\n'
	);
	assert.deepEqual(problems, []);
	assert.deepEqual(Object.fromEntries(vars.map((v) => [v.name, v.value])), { A: '2', B: 'two words', C: 'x\ny # kept', D: 'raw \\n $HOME', KEY: '-----BEGIN\nabc\n-----END', E: '', F: 'a#b', URL: 'postgres://u:p@h/db?x=1', G: '' });
});

test('.env: a problem names its line and never repeats a value', () => {
	const { vars, problems } = parseDotenv('GOOD=1\njust words hunter2\n1BAD=hunter2\nSD_ENV=hunter2\nOPEN="hunter2\nNEXT=3');
	assert.deepEqual(vars.map((v) => v.name), ['GOOD', 'NEXT']);
	assert.deepEqual(problems.map((p) => p.line), [2, 3, 4, 5]);
	assert.ok(!JSON.stringify(problems).includes('hunter2'));
});

test('the import changes and adds, and never removes', () => {
	const row = (name, over = {}) => ({ key: name, name, saved: true, wasSecret: false, secret: false, replacing: false, value: 'v', ...over });
	const rows = [row('KEEP'), row('SAME'), row('CHANGE'), row('PASSWORD', { wasSecret: true, secret: true, value: '' })];
	const items = planImport(rows, parseDotenv('SAME=v\nCHANGE=w\nPASSWORD=longer-than-8\nAPI_TOKEN=abcdefgh\nPIN_KEY=123').vars);
	assert.deepEqual(items.map((i) => i.what), ['same', 'changed', 'secret', 'new', 'new']);
	const out = applyImport(rows, items);
	assert.deepEqual(out.map((r) => r.name), ['KEEP', 'SAME', 'CHANGE', 'PASSWORD', 'API_TOKEN', 'PIN_KEY']);
	assert.equal(out[2].value, 'w');
	assert.deepEqual([out[3].replacing, out[3].secret, out[3].value], [true, true, 'longer-than-8']);
	assert.deepEqual([out[4].secret, out[5].secret, out[4].saved], [true, false, false]);
	assert.equal(rows[2].value, 'v', 'the rows given are not changed');
	assert.ok(!looksSecret('LOG_LEVEL', 'information'));
});
