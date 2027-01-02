// The sample answers of the demo against the API's own types (src/lib/api-types.ts): each one is written into a file as
// a value of its action's output type, and the TypeScript compiler reads it.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';
import { createDemo } from '../demo/answer.mjs';
import { PLAYING, REFUSED } from '../demo/lists.mjs';

const web = fileURLToPath(new URL('..', import.meta.url));
const documented = readFileSync(join(web, 'src/lib/api-types.ts'), 'utf8');
// What an action is asked for when the general input below does not fit it.
const INPUT = {
	'explorer.rows': { service: 'shop/db', schema: 'public', table: 'orders' },
	'moves.get': { move: 1 },
	'templates.get': { template: 'vaultwarden' },
	'services.versions': { service: 'shop/web' },
	'tunnel.status': { server: 'web1' }
};
// Reads that find nothing in the sample data, which is an answer too.
const NOTHING = ['certificates.get', 'templates.status', 'templates.update_check'];
const GENERAL = { service: 'shop/web', project: 'shop', number: 1, server: 'web1', volume: 'data', kind: 'containers', name: 'shop.example.com', containers: ['analytics'], from: 'production', to: 'production', source: 'serverdock', run: 9, scope: 'project', id: 'demo-1', path: '/etc/app/config.yml' };
const inputFor = (name) => INPUT[name] ?? (name.startsWith('servers.') ? { name: 'web1' } : name.startsWith('moves.') ? { service: 'shop/web', server: 'web1' } : GENERAL);

test('the samples and what plays fit the API', () => {
	let clock = Date.now();
	const demo = createDemo({ now: () => clock });
	const values = [];
	const ask = (name, body, headers = {}) => {
		const out = demo.answer('POST', `/api/v1/actions/${name}`, headers, body);
		if (out.status === 200 && documented.includes(`"/api/v1/actions/${name}"`) && out.body.data) values.push([name, out.body.data]);
		return out;
	};
	const readEverything = () => {
		for (const name of Object.keys(demo.reads)) {
			if (PLAYING.has(name) || REFUSED.has(name)) continue;
			const out = ask(name, inputFor(name));
			assert.equal(out.status, NOTHING.includes(name) ? 404 : 200, `${name}: ${out.body.error?.message}`);
		}
	};
	readEverything();
	const played = [
		['services.deploy', { service: 'shop/web' }],
		['services.restart', { service: 'blog/site' }],
		['services.stop', { service: 'shop/worker' }],
		['services.start', { service: 'internal/admin' }],
		['services.lock_deploys', { service: 'shop/worker', reason: 'No deploys before the fair' }],
		['services.unlock_deploys', { service: 'shop/worker' }],
		['host.service_control', { unit: 'cron.service', op: 'restart' }],
		['cleanup.run', {}],
		['docker.prune', { kind: 'containers', items: [{ ref: 'demo', fingerprint: 'demo' }] }],
		['builds.clear_cache', {}]
	];
	for (const [name, body] of played) assert.equal(ask(name, body).status, 200, name);
	readEverything();
	clock += 60_000;
	assert.equal(ask('host.updates_upgrade', { list_sha256: 'demo' }).status, 200);
	readEverything();
	clock += 60_000;
	assert.equal(ask('host.disk_clean_logs', {}).status, 200);
	readEverything();

	const dir = mkdtempSync(join(tmpdir(), 'sd-demo-types-'));
	const file = join(dir, 'samples.ts');
	const lines = values.map(([name, data], i) => `export const s${i}: Out<'${name}'> = ${JSON.stringify(data)};`);
	writeFileSync(file, `import type { operations } from '${join(web, 'src/lib/api-types')}';\ntype Out<N extends keyof operations> = operations[N] extends { responses: { 200: { content: { 'application/json': { data?: infer D } } } } } ? NonNullable<D> : never;\n${[...new Set(lines)].join('\n')}\n`);
	const tsc = spawnSync(process.execPath, [join(web, 'node_modules/typescript/bin/tsc'), '--noEmit', '--strict', '--skipLibCheck', '--pretty', 'false', '--target', 'es2022', '--module', 'esnext', '--moduleResolution', 'bundler', file], { encoding: 'utf8', cwd: dir });
	rmSync(dir, { recursive: true, force: true });
	// The action is named by the start of its line.
	const wrong = tsc.stdout.replace(/^.*samples\.ts\((\d+),\d+\)/gm, (_, n) => lines[Number(n) - 3]?.match(/Out<'([^']+)'>/)?.[1] ?? _);
	assert.equal(tsc.status, 0, [...new Set(wrong.split("\n"))].join("\n"));
});
