// Scheduled jobs and commands around a deploy (src/lib/tasks.ts), and the .env import (src/lib/dotenv.ts). Plan 0037.
import assert from 'node:assert/strict';
import test from 'node:test';
import { argvOf, cronOf, lineOf, runMark, scheduleText, took, whenOf } from '../src/lib/tasks.ts';
import { looksSecret, parseDotenv, planImport } from '../src/lib/dotenv.ts';
import { checkRows, varsFor } from '../src/lib/env.ts';
import { KEPT, lineErrors, paint, putImport, rowsFromText, textFrom } from '../src/lib/envtext.ts';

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

const row = (name, over = {}) => ({ key: 1, name, saved: true, wasSecret: false, secret: false, replacing: false, value: 'v', ...over });
const secretRow = (name) => row(name, { wasSecret: true, secret: true, value: '' });

test('the variables as text: every value is read back as it was', () => {
	const values = ['', 'plain', ' spaces ', 'a #b', '#x', '"q"', "it's", "'", 'a\nb', "a'\nb\\n\"$HOME", 'a\r\nb', '\\', 'x\u2028y', 'postgres://u:p@h/db?x=1'];
	const rows = values.map((value, i) => row(`V${i}`, { value }));
	const { rows: out, problems } = rowsFromText(textFrom(rows), rows, {});
	assert.deepEqual(problems, []);
	assert.deepEqual(out.map((r) => r.value), values);
});

test('the variables as text: a saved secret is kept, replaced, or refused when half of it is changed', () => {
	const saved = [secretRow('TOKEN'), row('PLAIN')];
	const text = textFrom(saved);
	assert.equal(text, `TOKEN=${KEPT}\nPLAIN=v`);
	assert.deepEqual(varsFor(rowsFromText(text, saved, {}).rows), [{ name: 'TOKEN', secret: true, keep: true }, { name: 'PLAIN', secret: false, value: 'v' }]);
	const typed = rowsFromText('TOKEN=longer-than-8\nPLAIN=v', saved, {});
	assert.deepEqual(varsFor(typed.rows)[0], { name: 'TOKEN', secret: true, value: 'longer-than-8' });
	assert.deepEqual(rowsFromText(`TOKEN=${KEPT}x`, saved, {}).problems.map((p) => p.line), [1]);
	assert.deepEqual(rowsFromText(`\nOTHER=${KEPT}`, saved, {}).problems.map((p) => p.line), [2], 'a renamed secret has no value to keep');
	// Not a secret any more: the value has to be typed, so checkRows refuses it and nothing is sent as dots.
	const plain = rowsFromText(text, saved, { TOKEN: false });
	assert.equal(lineErrors(plain, checkRows(plain.rows))[0].line, 1);
	assert.ok(!JSON.stringify(varsFor(plain.rows)).includes('•'));
	assert.deepEqual(rowsFromText('A=1\nA=2', [], {}).problems.map((p) => p.line), [2]);
	assert.deepEqual(rowsFromText('A=1\nAPI_TOKEN=abcdefgh', [], { A: true }).rows.map((r) => r.secret), [true, true]);
});

test('the import changes and adds, and never removes', () => {
	const rows = [row('KEEP'), row('SAME'), row('KEYFILE', { value: 'a\nb' }), row('CHANGE'), secretRow('PASSWORD')];
	const items = planImport(rows, parseDotenv('SAME=v\nCHANGE=w\nKEYFILE=one\nPASSWORD=longer-than-8\nAPI_TOKEN=abcdefgh').vars);
	assert.deepEqual(items.map((i) => i.what), ['same', 'changed', 'changed', 'secret', 'new']);
	assert.equal(putImport(`# mine\n${textFrom(rows)}`, items), '# mine\nKEEP=v\nSAME=v\nKEYFILE=one\nCHANGE=w\nPASSWORD=longer-than-8\nAPI_TOKEN=abcdefgh');
	assert.ok(!looksSecret('LOG_LEVEL', 'information'));
});

test('hidden values are drawn as dots, names are not', () => {
	assert.deepEqual(paint("A=xy\nK='1\n2'\n# c", true).map((l) => l.map((p) => p.text).join('')), ['A=••', 'K=••', '••', '# c']);
});
