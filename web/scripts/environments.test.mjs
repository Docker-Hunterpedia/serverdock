// The environment screens' logic (plan 0039, D): src/lib/environments.ts and the Services list's order.
import assert from 'node:assert/strict';
import test from 'node:test';
import { adoptable, environmentNameError, missingLines, onlyChannels, projectNameError, withoutApiHint } from '../src/lib/environments.ts';
import { environmentOrder } from '../src/lib/serviceslist.ts';

test('environment names follow the server: 1 to 20, no reserved names', () => {
	for (const ok of ['staging', 'a', 'dev-2', 'pr', 'pr-x', 'a'.repeat(20)]) assert.equal(environmentNameError(ok), '', ok);
	for (const bad of ['', 'Staging', '2nd', 'dev-', 'a'.repeat(21), 'production', 'preview', 'pr-12']) assert.notEqual(environmentNameError(bad), '', bad);
	assert.equal(projectNameError('a'.repeat(30)), '');
	assert.notEqual(projectNameError('a'.repeat(31)), '');
});

test('only a project that stands alone and has no environments can be adopted', () => {
	const p = (name, environment_of = '') => ({ name, environment: environment_of ? 'staging' : 'production', environment_of });
	const all = [p('shop'), p('shop-staging', 'shop'), p('blog'), p('api'), p('api-dev', 'api'), p('old')];
	assert.deepEqual(adoptable(all, 'shop'), ['blog', 'old']);
});

test('what the target of a promote lacks is named, never a value', () => {
	const diff = { services: [{ name: 'web', variables_only_in_from: ['MAIL_KEY'], files_only_in_from: [] }] };
	assert.deepEqual(missingLines(diff, 'web', 'production'), ['production has no variable MAIL_KEY.']);
	assert.deepEqual(missingLines(diff, 'worker', 'production'), []);
	const many = { services: [{ name: 'web', variables_only_in_from: Array.from({ length: 12 }, (_, i) => `V${i}`), files_only_in_from: ['/etc/a', '/etc/b'] }] };
	const lines = missingLines(many, 'web', 'shop');
	assert.match(lines[0], /^shop has no variables V0, .*V9 and 2 more\.$/);
	assert.equal(lines[1], 'shop has no config files at /etc/a, /etc/b.');
});

test('channels that list only the project or its apps, and the server text without the field name', () => {
	const c = (name, projects) => ({ name, projects });
	assert.deepEqual(onlyChannels([c('a', ['x']), c('b', ['x', 'y']), c('c', []), c('d', null), c('e', ['y'])], 'x'), ['a']);
	const withApps = [
		{ name: 'apps', apps: ['x/web', 'x/api'] },
		{ name: 'both', projects: ['x'], apps: ['x/web'] },
		{ name: 'other-app', projects: ['x'], apps: ['y/web'] },
		{ name: 'one-other', apps: ['x/web', 'xx/web'] }
	];
	assert.deepEqual(onlyChannels(withApps, 'x'), ['apps', 'both']);
	assert.equal(withoutApiHint('it is another image: promoting it may replace the program. It would be deploy #2 of lab/web (nginx:1). Send ack_other_image with deploy 2 to go on'), 'it is another image: promoting it may replace the program. It would be deploy #2 of lab/web (nginx:1).');
});

test('environments follow their project in the Services list, production first', () => {
	const g = (project, environment_of = '', environment = 'production') => [project, [{ project, environment, environment_of }]];
	const order = environmentOrder([g('a-blog'), g('shop'), g('shop-api'), g('x-test', 'shop', 'test'), g('shop-staging', 'shop', 'staging'), g('gone-dev', 'gone', 'dev')]);
	assert.deepEqual(order.map((x) => x[0]), ['a-blog', 'gone-dev', 'shop', 'shop-staging', 'x-test', 'shop-api']);
});
