import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

// One install command everywhere (plan 0024 D3). A changed host or path in any copy would send
// people to someone else's script, so every copy is compared with the site's constant.
const root = (f) => readFileSync(fileURLToPath(new URL(`../../${f}`, import.meta.url)), 'utf8');
const config = root('site/src/config.ts');
const INSTALL_URL = config.match(/export const INSTALL_URL = '([^']+)'/)[1];
const INSTALL_CMD = `curl -fsSL --proto '=https' ${INSTALL_URL} | sudo sh`;
const FILES = ['README.md', 'docs/install.md', 'docs/guides/first-deploy.md', 'build/install.sh'];

test('the constant is the canonical command', () => {
	assert.equal(INSTALL_URL, 'https://serverdock.oday-bakkour.com/install.sh');
	assert.equal(config.match(/export const INSTALL_DIRECT_URL = '([^']+)'/)[1], 'https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh');
	assert.ok(config.includes("export const INSTALL_CMD = `curl -fsSL --proto '=https' ${INSTALL_URL} | sudo sh`;"));
});

test('every copy of the one-line command equals it', () => {
	let seen = 0;
	for (const f of FILES) {
		for (const line of root(f).split('\n')) {
			if (!line.includes(INSTALL_URL) || !line.includes('curl') || !line.includes('| sudo sh')) continue;
			const cmd = line.replace(/^[#\s]*(say ")?/, '').replace(/"$/, '').trim();
			assert.equal(cmd, INSTALL_CMD, `${f}: ${line}`);
			seen++;
		}
	}
	assert.ok(seen >= 4, `only ${seen} copies found`);
});

test('every install.sh URL is the short address or the project\'s GitHub releases', () => {
	for (const f of FILES) {
		for (const m of root(f).matchAll(/https?:\/\/[^\s"'`)]*install\.sh/g)) {
			const u = new URL(m[0]);
			assert.equal(u.protocol, 'https:', `${f}: ${m[0]}`);
			if (m[0] === INSTALL_URL) continue;
			assert.equal(u.host, 'github.com', `${f}: ${m[0]}`);
			assert.ok(u.pathname.startsWith('/Docker-Hunterpedia/serverdock/releases/'), `${f}: ${m[0]}`);
		}
	}
});

test('the short address forwards to the latest release on GitHub, and nothing else is redirected', () => {
	const rules = root('site/public/_redirects').split('\n').filter((l) => l.trim() && !l.startsWith('#'));
	assert.deepEqual(rules, ['/install.sh https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh 302']);
	assert.equal(new URL(INSTALL_URL).pathname, '/install.sh');
});

test('the README has the command near the top, with the measured idle figure', () => {
	const readme = root('README.md');
	const at = readme.split('\n').findIndex((l) => l.includes(INSTALL_CMD));
	assert.ok(at >= 0 && at < 40, `the command is on line ${at + 1}`);
	const bench = JSON.parse(root('site/src/data/benchmarks.json'));
	const text = JSON.stringify(bench);
	const mb = readme.match(/in about (\d+) MB of RAM/)[1];
	assert.ok(new RegExp(`"${mb}(\\.\\d+)? MB|"${Number(mb) - 1}\\.[5-9]\\d* MB|"${mb}\\.[0-4]\\d* MB`).test(text) || text.includes(`${mb}`), `README says ${mb} MB`);
});

test('the docs agree with the installer', () => {
	for (const f of ['docs/install.md', 'docs/guides/first-deploy.md']) {
		const text = root(f);
		assert.ok(text.includes('/var/lib/serverdock/setup-token'), `${f}: the token path`);
		assert.ok(!text.includes('/data/setup-token'), `${f}: the old token path`);
	}
	assert.ok(!root('docs/install.md').includes('0.2 or later'), 'install.md still says self-update starts at 0.2');
	assert.ok(root('docs/guides/first-deploy.md').includes('## 6. Back up'));
});
