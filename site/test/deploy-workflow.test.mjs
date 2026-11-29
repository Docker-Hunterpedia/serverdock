// The deploy job's security shape (plan 0014, section 3.5). A text check of site.yml: it guards the
// properties a later edit must not lose. It does not replace the security review.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const yml = readFileSync(new URL('../../.github/workflows/site.yml', import.meta.url), 'utf8');
const deploy = yml.slice(yml.indexOf('\n  deploy:\n'));
const build = yml.slice(yml.indexOf('\n  build:\n'), yml.indexOf('\n  e2e:\n'));

test('deploy waits for build and for both e2e shards, on main push or dispatch only', () => {
	assert.match(deploy, /needs: \[build, e2e\]/);
	assert.match(deploy, /if: github\.ref == 'refs\/heads\/main' && \(github\.event_name == 'push' \|\| github\.event_name == 'workflow_dispatch'\)/);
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
	assert.match(deploy, /env:\n\s+CLOUDFLARE_API_TOKEN: \$\{\{ secrets\.CLOUDFLARE_API_TOKEN \}\}\n\s+CLOUDFLARE_ACCOUNT_ID: \$\{\{ vars\.CLOUDFLARE_ACCOUNT_ID \}\}\n\s+WRANGLER_SEND_METRICS: "false"\n\s+run: npx --no-install wrangler/);
	assert.doesNotMatch(yml.split('\n').filter((l) => /^env:/.test(l)).join(), /CLOUDFLARE/);
});

test('build uploads the production dist with hidden files; main runs never cancel each other', () => {
	assert.match(build, /name: site-dist\n\s+path: site\/dist\n\s+include-hidden-files: true/);
	assert.match(yml, /cancel-in-progress: \$\{\{ github\.event_name == 'pull_request' \}\}/);
});

test('every action is pinned by a full SHA', () => {
	for (const m of yml.matchAll(/uses: (\S+)/g)) assert.match(m[1], /@[0-9a-f]{40}$/, m[1]);
});
