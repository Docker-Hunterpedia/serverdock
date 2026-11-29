// The deploy job's security shape (plan 0014, section 3.5). A text check of site.yml: it guards the
// properties a later edit must not lose. It does not replace the security review.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';

const yml = readFileSync(new URL('../../.github/workflows/site.yml', import.meta.url), 'utf8');
const deploy = yml.slice(yml.indexOf('\n  deploy:\n'));
const build = yml.slice(yml.indexOf('\n  build:\n'), yml.indexOf('\n  e2e:\n'));
const e2e = yml.slice(yml.indexOf('\n  e2e:\n'), yml.indexOf('\n  deploy:\n'));
const code = (t) => t.split('\n').filter((l) => !/^\s*#/.test(l)).join('\n');
const topLevel = code(yml.slice(0, yml.indexOf('\njobs:\n')));

test('deploy waits for build and for both e2e shards, on main push or dispatch only', () => {
	assert.match(deploy, /needs: \[build, e2e\]/);
	const m = deploy.match(/^    if: (.*)$/m);
	assert.equal(m?.[1], "github.ref == 'refs/heads/main' && (github.event_name == 'push' || github.event_name == 'workflow_dispatch')");
	assert.doesNotMatch(m[1], /always|cancelled|failure|success/); // a status function would run the deploy after a failed need
});

test('a failed shard or a WebKit failure blocks the deploy: nothing in build or e2e is allowed to fail softly', () => {
	assert.doesNotMatch(build, /continue-on-error/);
	assert.doesNotMatch(e2e, /continue-on-error/);
	assert.match(e2e, /SITE_E2E_SKIP_WEBKIT: \$\{\{ github\.event_name == 'pull_request' && '1' \|\| '' \}\}\n/);
	assert.equal(e2e.match(/SITE_E2E_SKIP_WEBKIT/g)?.length, 1);
});

test('deploy: environment, no permissions, queued concurrency', () => {
	assert.match(deploy, /environment: production/);
	assert.match(deploy, /permissions: \{\}/);
	assert.match(deploy, /group: site-deploy-main\n\s+cancel-in-progress: false/);
});

test('deploy: sparse checkout without credentials, scripts off, gates before wrangler', () => {
	assert.match(deploy, /\/site\/deploy\/\n\s+\/site\/scripts\/gates\.mjs\n/);
	assert.match(deploy, /persist-credentials: false/);
	assert.match(deploy, /npm ci --ignore-scripts/);
	assert.ok(deploy.indexOf('gates.mjs --dist-only') < deploy.indexOf('wrangler pages deploy'));
	assert.match(deploy, /--project-name=serverdock --branch=main --commit-hash="\$GITHUB_SHA"/);
});

test('the token appears once in the whole file, in the wrangler step, with metrics off', () => {
	assert.equal(yml.match(/\$\{\{ *secrets\./g)?.length, 1);
	assert.match(deploy, /env:\n\s+CLOUDFLARE_API_TOKEN: \$\{\{ secrets\.CLOUDFLARE_API_TOKEN \}\}\n\s+CLOUDFLARE_ACCOUNT_ID: \$\{\{ vars\.CLOUDFLARE_ACCOUNT_ID \}\}\n\s+WRANGLER_SEND_METRICS: "false"\n\s+run: \|\n\s+"\$GITHUB_WORKSPACE\/site\/deploy\/node_modules\/\.bin\/wrangler"/);
	// nothing Cloudflare-related, and no secret, before `jobs:` (workflow-level env) or in any other job
	assert.doesNotMatch(topLevel, /CLOUDFLARE|WRANGLER|\$\{\{ *(secrets|vars)\./);
	assert.doesNotMatch(code(yml.slice(0, yml.indexOf('\n  deploy:\n'))), /CLOUDFLARE|WRANGLER/);
	assert.equal(deploy.match(/CLOUDFLARE_API_TOKEN/g)?.length, 2); // the env key and its secrets. reference
});

test('build uploads the production dist with hidden files; main runs never cancel each other', () => {
	assert.match(build, /name: site-dist\n\s+path: site\/dist\n\s+include-hidden-files: true/);
	assert.match(yml, /cancel-in-progress: \$\{\{ github\.event_name == 'pull_request' \}\}/);
});

test('deploy: wrangler runs from a new empty folder by its full path (it reads functions/, wrangler.toml, .npmrc from cwd)', () => {
	assert.match(deploy, /working-directory: \$\{\{ runner\.temp \}\}\/wrangler-cwd\n\s+env:/);
	assert.match(deploy, /run: mkdir "\$RUNNER_TEMP\/wrangler-cwd"/);
	assert.match(deploy, /"\$GITHUB_WORKSPACE\/site\/deploy\/node_modules\/\.bin\/wrangler" pages deploy/);
	assert.doesNotMatch(deploy, /npx/);
});

test('site/deploy holds only package.json, package-lock.json (and node_modules locally): no config wrangler or npm would read', () => {
	const names = readdirSync(new URL('../deploy/', import.meta.url)).filter((n) => n !== 'node_modules').sort();
	assert.deepEqual(names, ['package-lock.json', 'package.json']);
});

test('the deploy job installs the same Node as site/.nvmrc', () => {
	const nvmrc = readFileSync(new URL('../.nvmrc', import.meta.url), 'utf8').trim();
	assert.equal(deploy.match(/node-version: "([^"]+)"/)?.[1], nvmrc);
});

test('the failed summary also appears when the job is cancelled', () => {
	assert.match(deploy, /if: failure\(\) \|\| cancelled\(\)\n\s+run: echo "deploy failed/);
	assert.match(deploy, /if: success\(\)\n\s+run: echo "deployed/);
});

test('every action is pinned by a full SHA', () => {
	for (const m of yml.matchAll(/uses: (\S+)/g)) assert.match(m[1], /@[0-9a-f]{40}$/, m[1]);
});
