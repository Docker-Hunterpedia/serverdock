import type { Locator, Page } from '@playwright/test';
import { expectDialogStart, callAction, countApiRequests, expect, expectNoAxeViolations, expireStepUp, isPhone, nextCode, signIn, tab, test, target } from './fixtures';
import { dom, makeCert, mockAction, mockDomains, msg, PANEL_IDLE, refusal, type FakeDomain } from './domains-helpers';
import { seedService } from './seed';

// Plan 0006 step 12: Service > Domains, Domain details, Upload certificate and the optional Domain of New
// service. The server's own answers are tested in Go; most screen states here use a faked domains.list so
// that every state can be shown, and the flows that matter (add, upload, step-up, remove) run against the
// real server. Each test runs in all 8 projects.
test.use({ storageState: { cookies: [], origins: [] } });
test.setTimeout(120_000);

const SECURE = { name: 'shop.example.com', state: 'secure', primary: true, issuer: "Let's Encrypt (E7)", not_before: '2026-12-02T09:12:00Z', not_after: '2027-03-02T09:12:00Z', sha256: 'a'.repeat(64), dns: { checked_at: '2026-12-02T14:00:00Z', code: 'dns_ok', message: msg('dns_ok', '● DNS points here', 'shop.example.com points to 198.51.100.20, which is this server.', "Nothing. We can't test from inside whether your provider's firewall lets the internet reach ports 80 and 443.") } };
const SETTING_UP = { name: 'new.example.com', state: 'setting_up' };
const ACME_CONN = msg('acme_connection', "▲ Let's Encrypt couldn't connect", "Let's Encrypt couldn't reach 198.51.100.20 on port 80 or 443.", "Open ports 80 and 443 to the internet in your provider's firewall (and on this server's firewall, if it has one). ServerDock keeps retrying automatically.");
const PAUSED = { name: 'blog.example.com', state: 'paused', code: 'acme_paused', paused_until: '2026-12-02T14:20:00Z', detail: 'Timeout during connect (likely firewall problem)', message: msg('acme_paused', '⏸ Paused', "Several attempts failed recently, so ServerDock paused to stay under Let's Encrypt's limits.", 'Fix the problem shown with the last error, then press Try again now, or wait: ServerDock tries again at 2026-12-02 14:20 UTC.') };
const NEEDS = { name: 'd1.example.com', state: 'needs_action', code: 'acme_connection', message: ACME_CONN };
const WAITING = { name: 'cdn.example.com', source: 'upload', state: 'setting_up', code: 'byo_waiting', message: msg('byo_waiting', '… Waiting for your certificate', 'This domain uses an uploaded certificate, and none is uploaded yet. Visitors see a certificate warning, or Cloudflare error 526.', 'Upload the certificate and key, or switch to automatic HTTPS.') };
const EXPIRED = { name: 'old.example.com', source: 'upload', state: 'expired', code: 'byo_expired', sha256: 'b'.repeat(64), not_after: '2026-11-28T09:12:00Z', message: msg('byo_expired', '✕ Certificate expired', 'The uploaded certificate expired on 2026-11-28 09:12 UTC. Browsers, and Cloudflare in Full (strict), reject it.', 'Replace it now, or switch to automatic HTTPS.') };
const EXPIRING = { name: 'soon.example.com', source: 'upload', state: 'needs_action', code: 'byo_expiring', days_left: 3, sha256: 'c'.repeat(64), not_after: '2026-12-05T09:12:00Z', message: msg('byo_expiring', '▲ Expires in 3 days', 'The uploaded certificate expires on 2026-12-05 09:12 UTC. ServerDock can’t renew uploaded certificates.', 'Create a new certificate and replace this one.') };
const TEST = { name: 'staging.example.com', state: 'test', code: 'test_cert', test_certs: true, sha256: 'd'.repeat(64), message: msg('test_cert', '◇ Test certificate', "This domain uses Let's Encrypt's staging service. Browsers will show a warning.", 'When testing is done, switch to real certificates.') };
const NOT_PUBLIC = { name: 'intranet.example.com', state: 'not_public', code: 'not_public', issuer: 'Example Internal CA', message: msg('not_public', "◇ Not publicly trusted", "The certificate comes from Example Internal CA, which browsers don't trust by default.", "That's expected with a private certificate authority. For a public site, use Let's Encrypt.") };
const UNICODE = { name: 'xn--bcher-kva.example', unicode: 'bücher.example', state: 'secure' };

const seedApi = (server: Parameters<typeof seedService>[0]) => seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
const status = (page: Page) => page.getByRole('status').filter({ visible: true }).first();

async function expectTargets(page: Page, loc: Locator, what: string) {
	for (const el of await loc.all()) {
		const box = await el.boundingBox();
		if (!box) continue;
		expect(box.height, `${what}: ${await el.innerText().catch(() => '')} is at least 44 px high`).toBeGreaterThanOrEqual(target(page) - 0.5);
	}
}

test.describe('Service > Domains', () => {
	test('empty, then add a domain through the confirmation (real server)', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		await expect(page.getByRole('heading', { name: 'No domains yet' })).toBeVisible();
		await expect(page.getByRole('navigation', { name: 'Service sections' }).getByRole('link')).toHaveText(['General', 'Deploys', 'Logs', 'Monitoring', 'Environment']);
		await expect(page.getByRole('navigation', { name: 'General pages' }).getByRole('link')).toHaveText(['General', 'Domains', 'Protection', 'Jobs']);
		await expect(page.getByRole('link', { name: 'Domains' }).and(page.locator('[aria-current=page]'))).toBeVisible();
		await expectNoAxeViolations(page, 'Domains, empty');
		await page.getByRole('link', { name: 'Add domain' }).first().click();
		await expect(page.getByRole('heading', { name: 'Add domain', level: 1 })).toBeVisible();
		await expectNoAxeViolations(page, 'Add domain');
		// An empty name is refused in the field and the summary, which takes focus.
		await page.getByRole('button', { name: 'Add domain' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'The domain was not added' })).toBeFocused();
		await expect(page.getByLabel('Domain name')).toHaveAttribute('aria-invalid', 'true');
		await page.getByLabel('Domain name').fill('shop.example.com');
		const add = page.getByRole('button', { name: 'Add domain' });
		await add.click();
		const dlg = page.getByRole('dialog', { name: 'Add shop.example.com to api?' });
		await expect(dlg).toBeVisible();
		await expect(dlg).toContainText('start getting a free certificate from Let\'s Encrypt');
		await expectDialogStart(dlg);
		await expectNoAxeViolations(page, 'Add domain confirmation');
		await page.keyboard.press('Escape');
		await expect(dlg).toBeHidden();
		await expect(add).toBeFocused();
		await add.click();
		await dlg.getByRole('button', { name: 'Add shop.example.com' }).click();
		await expect(page).toHaveURL(/\/services\/shop\/api\/domains$/, { timeout: 60_000 });
		await expect(page.locator('[data-row="shop.example.com"]:visible')).toContainText('Setting up HTTPS');
		await expect(status(page)).toContainText('shop.example.com was added');
		await expectNoAxeViolations(page, 'Domains, one setting up');
	});

	test('upload source: no test checkbox; a refused name shows in the field', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/shop/api/domains/new`);
		await expect(page.getByLabel('Use test certificates while I set this up')).toBeVisible();
		await page.getByLabel("I'll upload my own").check();
		await expect(page.getByLabel('Use test certificates while I set this up')).toHaveCount(0);
		await mockAction(page, 'domains.add', refusal('invalid_input', 'IP addresses and names like localhost aren’t allowed.'), 400);
		await page.getByLabel('Domain name').fill('localhost');
		await page.getByRole('button', { name: 'Add domain' }).click();
		await expect(page.getByRole('dialog', { name: 'Add localhost to api?' })).toContainText('wait for a certificate you upload');
		await page.getByRole('button', { name: 'Add localhost' }).click();
		const alert = page.getByRole('alert').filter({ hasText: 'The domain was not added' });
		await expect(alert).toBeFocused();
		await expect(page.getByLabel('Domain name')).toHaveAccessibleDescription(/aren.t allowed/);
		await expectNoAxeViolations(page, 'Add domain, refused');
	});

	test('the confirmation adds the DNS-not-ready and other-failing-domain notes only when they apply', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [PAUSED]);
		await mockAction(page, 'domains.check', { name: 'shop.example.com', checked_at: '2026-12-02T14:00:00Z', code: 'dns_none', stored: false, findings: [], server_addrs: ['203.0.113.7'], message: msg('dns_none', '▲ No address records', 'shop.example.com has no A or AAAA record yet.', 'At your DNS provider, add an A record for shop.example.com pointing to 203.0.113.7.') });
		await page.goto(`${server.baseURL}/services/shop/api/domains/new`);
		await page.getByLabel('Domain name').fill('shop.example.com');
		await page.getByRole('button', { name: 'Check DNS' }).click();
		await expect(page.getByTestId('dns-result')).toContainText('No address records');
		await page.getByRole('button', { name: 'Add domain' }).click();
		const dlg = page.getByRole('dialog', { name: 'Add shop.example.com to api?' });
		await expect(dlg).toContainText("DNS isn't ready: No address records");
		await expect(dlg).toContainText('blog.example.com is still failing to get a certificate');
		await expectDialogStart(dlg);
	});

	test('a finding shows the provider help link only when the server names a provider (plan 0026 A); axe', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [PAUSED]);
		const check = (provider?: { name: string; help_url: string }) =>
			mockAction(page, 'domains.check', { name: 'shop.example.com', checked_at: '2026-12-02T14:00:00Z', code: 'dns_none', stored: false, findings: [], server_addrs: ['203.0.113.7'], ...(provider ? { provider } : {}), message: msg('dns_none', '▲ No address records', 'shop.example.com has no A or AAAA record yet.', 'At your DNS provider, add an A record for shop.example.com pointing to 203.0.113.7.') });
		await check({ name: 'Cloudflare', help_url: 'https://developers.cloudflare.com/dns/manage-dns-records/how-to/create-dns-records/' });
		await page.goto(`${server.baseURL}/services/shop/api/domains/new`);
		await page.getByLabel('Domain name').fill('shop.example.com');
		await page.getByRole('button', { name: 'Check DNS' }).click();
		const link = page.getByRole('link', { name: "How to add a record at Cloudflare (opens Cloudflare's docs)" });
		await expect(link).toBeVisible();
		await expect(link).toHaveAttribute('href', 'https://developers.cloudflare.com/dns/manage-dns-records/how-to/create-dns-records/');
		await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
		await expectNoAxeViolations(page, 'domain finding with a help link');
		await page.unroute('**/api/v1/actions/domains.check');
		await check();
		await page.getByRole('button', { name: 'Check DNS' }).click();
		await expect(page.getByTestId('dns-result')).toContainText('No address records');
		await expect(page.getByRole('link', { name: /How to add a record/ })).toHaveCount(0);
	});

	test('Check DNS: one announcement, focus stays on the button, a rate limit goes to the alert', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		let n = 0;
		await page.route('**/api/v1/actions/domains.check', (r) => {
			n++;
			if (n === 2) return r.fulfill({ status: 429, headers: { 'Retry-After': '10' }, contentType: 'application/json', body: JSON.stringify(refusal('rate_limited', 'x')) });
			return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { name: 'shop.example.com', checked_at: '2026-12-02T14:00:00Z', code: 'dns_ok', stored: false, server_addrs: ['203.0.113.7', '2001:db8::7'], findings: [], message: msg('dns_ok', '● DNS points here', 'shop.example.com points to 198.51.100.20, which is this server.', "Nothing. We can't test from inside whether your provider's firewall lets the internet reach ports 80 and 443.") } }) });
		});
		await page.goto(`${server.baseURL}/services/shop/api/domains/new`);
		await page.getByLabel('Domain name').fill('Shop.Example.com');
		const btn = page.getByRole('button', { name: 'Check DNS' });
		await btn.focus(); // WebKit does not focus a button on click; the keyboard path is the one that keeps focus
		await page.keyboard.press('Enter');
		await expect(page.getByTestId('dns-result')).toContainText('Nothing to do. We can');
		await expect(page.getByRole('status').filter({ hasText: 'DNS points here' })).toBeVisible();
		await expect(page.getByRole("status")).toHaveCount(1); // one status region on the page
		await expect(btn).toBeFocused();
		await expect(page.getByLabel('Domain name')).toHaveAccessibleDescription(/an A record to 203\.0\.113\.7 .* AAAA record to 2001:db8::7/);
		await page.keyboard.press('Enter');
		await expect(page.getByRole('alert')).toContainText('Too many checks just now. Try again in 10 seconds.');
		await expectNoAxeViolations(page, 'Add domain, Check DNS');
	});

	test('every state in the list: word plus symbol, row controls name their domain, 44 px, no axe violations', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [SECURE, UNICODE, SETTING_UP, TEST, NOT_PUBLIC, PAUSED, WAITING, NEEDS, EXPIRED, EXPIRING].map((d) => ({ ...d })));
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		const row = (n: string) => page.locator(`[data-row="${n}"]:visible`);
		await expect(row('shop.example.com')).toContainText('Secure');
		await expect(row('shop.example.com')).toContainText('Primary domain');
		await expect(row('shop.example.com')).toContainText('DNS points here');
		await expect(row('xn--bcher-kva.example')).toContainText('bücher.example');
		await expect(row('xn--bcher-kva.example')).toContainText('ASCII: xn--bcher-kva.example');
		await expect(row('new.example.com')).toContainText('Setting up HTTPS');
		await expect(row('staging.example.com')).toContainText('Test certificate');
		await expect(row('intranet.example.com')).toContainText('Not publicly trusted');
		await expect(row('blog.example.com')).toContainText('Paused');
		await expect(row('blog.example.com').getByRole('button', { name: 'Try again now for blog.example.com' })).toBeVisible();
		await expect(row('cdn.example.com')).toContainText('Waiting for your certificate');
		await expect(row('cdn.example.com').getByRole('link', { name: 'Upload certificate for cdn.example.com' })).toBeVisible();
		await expect(row('d1.example.com')).toContainText("Needs action");
		await expect(row('d1.example.com')).toContainText("Let's Encrypt couldn't connect");
		await expect(row('old.example.com')).toContainText('Expired');
		await expect(row('soon.example.com')).toContainText('Expires in 3 days');
		for (const n of ['shop.example.com', 'blog.example.com', 'd1.example.com']) await expect(row(n).getByRole('link', { name: `Details for ${n}` })).toBeVisible();
		if (isPhone(page)) await expect(page.getByRole('list', { name: 'Domains of api' })).toBeVisible();
		else await expect(page.getByRole('table', { name: 'Domains of api' })).toBeVisible();
		await expectTargets(page, page.locator('main button:visible, main a.button:visible'), 'Domains');
		await expectNoAxeViolations(page, 'Domains, every state');
	});

	test('a name paused before any check ran says so, in words, in the list and on its details page', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		const UNTRIED = { name: 'fresh.example.com', state: 'paused', code: 'acme_paused_untried', paused_until: '2026-12-02T14:20:00Z', message: msg('acme_paused_untried', '⏸ Paused', 'Paused before a check could run: several setting changes in a short time restarted it.', 'It retries by itself at 2026-12-02 14:20 UTC.') };
		await mockDomains(page, [UNTRIED, PAUSED]);
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		const row = page.locator('[data-row="fresh.example.com"]:visible');
		await expect(row).toContainText('Paused');
		// The symbol is decoration: a screen reader hears the word only.
		await expect(row.locator('[aria-hidden="true"]', { hasText: '⏸' }).first()).toBeAttached();
		await expect(row.getByRole('button', { name: 'Try again now for fresh.example.com' })).toBeVisible();
		await expectNoAxeViolations(page, 'Domains, paused before a check');
		await page.goto(`${server.baseURL}/services/shop/api/domains/fresh.example.com`);
		await expect(page.getByText('Paused before a check could run: several setting changes in a short time restarted it.').first()).toBeVisible();
		await expect(page.getByText('It retries by itself at 2026-12-02 14:20 UTC.').first()).toBeVisible();
		await expect(page.getByText('Several attempts failed recently')).toHaveCount(0);
		await expectNoAxeViolations(page, 'Domain details, paused before a check');
	});

	test('Try again now on a paused row says what it did, once, and moves no focus', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [PAUSED]);
		await mockAction(page, 'domains.retry', { applied: true, domain: dom({ ...PAUSED, state: 'setting_up' }) });
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		const b = page.locator('[data-row="blog.example.com"]:visible').getByRole('button', { name: 'Try again now for blog.example.com' });
		await b.click();
		await expect(status(page)).toContainText('Trying again for blog.example.com');
		await expect(page.getByRole('alert').filter({ hasText: /./ })).toHaveCount(0);
	});

	test('Retry on the Domains tab is the one place to retry: a 44 px button reached by keyboard that sends domains.retry for that name and shows the result', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [PAUSED]);
		let sent = '';
		await page.route('**/api/v1/actions/domains.retry', (r) => {
			sent = JSON.parse(r.request().postData() ?? '{}').name;
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { applied: true, domain: dom({ ...PAUSED, state: 'setting_up' }) } }) });
		});
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		const b = page.locator('[data-row="blog.example.com"]:visible').getByRole('button', { name: 'Try again now for blog.example.com' });
		expect((await b.boundingBox())!.height).toBeGreaterThanOrEqual(target(page) - 0.5);
		await b.focus();
		await expect(b).toBeFocused();
		await page.keyboard.press('Enter');
		await expect.poll(() => sent).toBe('blog.example.com');
		await expect(status(page)).toContainText('Trying again for blog.example.com');
	});

	test('polling: 5 s then 15 s, one announcement per change, nothing once none is setting up', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		// The answers are given inside the page, in microtasks, so the page re-arms its timer in the same instant of the fake clock.
		await page.addInitScript((list) => {
			const w = window as unknown as { __polls: number[]; __phase: number };
			w.__polls = [];
			w.__phase = 0;
			const orig = window.fetch;
			window.fetch = async function (this: unknown, ...args: Parameters<typeof fetch>) {
				const url = typeof args[0] === 'string' ? args[0] : args[0] instanceof Request ? args[0].url : String(args[0]);
				if (!url.includes('/actions/domains.list')) return orig.apply(this, args);
				w.__polls.push(Date.now());
				return { ok: true, status: 200, headers: new Headers(), json: async () => ({ data: { domains: [w.__phase === 0 ? list[0] : list[1]] } }) } as unknown as Response;
			};
		}, [dom(SETTING_UP), dom({ name: 'new.example.com', state: 'secure' })]);
		const polls = () => page.evaluate(() => (window as unknown as { __polls: number[] }).__polls.length);
		await page.clock.install();
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		await expect(page.locator('[data-row="new.example.com"]:visible')).toContainText('Setting up HTTPS');
		const base = await polls();
		await page.clock.runFor(4_000);
		expect(await polls()).toBe(base);
		await page.clock.runFor(1_500);
		expect(await polls()).toBe(base + 1);
		await page.evaluate(() => ((window as unknown as { __phase: number }).__phase = 1));
		await page.clock.runFor(5_100);
		await expect(page.locator('[data-row="new.example.com"]:visible')).toContainText('Secure');
		await expect(status(page)).toContainText("new.example.com: Secure. Let's Encrypt issued the certificate.");
		const after = await polls();
		await page.clock.runFor(120_000);
		expect(await polls()).toBe(after); // nothing is setting up: no requests while idle
	});

	test('polling: every 5 s for 2 minutes, then every 15 s, none after 10 minutes, then a Refresh button', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [SETTING_UP]);
		// The page's own clock is read INSIDE the page when a domains.list request starts. The answer is given in the
		// page itself, in microtasks (no network, no real-time wait), so the page handles it in the same instant of the
		// fake clock and the gaps between polls are exactly the page's own delays.
		await page.addInitScript((list) => {
			const w = window as unknown as { __polls: number[] };
			w.__polls = [];
			const orig = window.fetch;
			window.fetch = async function (this: unknown, ...args: Parameters<typeof fetch>) {
				const url = typeof args[0] === 'string' ? args[0] : args[0] instanceof Request ? args[0].url : String(args[0]);
				if (!url.includes('/actions/domains.list')) return orig.apply(this, args);
				w.__polls.push(Date.now());
				return { ok: true, status: 200, headers: new Headers(), json: async () => ({ data: { domains: list } }) } as unknown as Response;
			};
		}, [dom(SETTING_UP)]);
		await page.clock.install();
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		await expect(page.locator('[data-row="new.example.com"]:visible')).toBeVisible();
		const polls = () => page.evaluate(() => (window as unknown as { __polls: number[] }).__polls);
		const stopped = page.getByTestId('polling-stopped');
		for (let i = 0; i < 100 && !(await stopped.isVisible()); i++) await page.clock.runFor(10_000);
		await expect(stopped).toContainText('Not checking any more');
		const times = await polls();
		const gaps = times.slice(1).map((t, i) => t - times[i]);
		const fast = gaps.slice(0, 24);
		const slow = gaps.slice(24);
		expect(gaps.length, '24 polls of 5 s, then 32 of 15 s').toBe(56);
		for (const g of fast) expect(g, 'a 5 s gap in the first 2 minutes').toBeGreaterThanOrEqual(5_000);
		for (const g of fast) expect(g).toBeLessThan(5_050);
		for (const g of slow) expect(g, 'a 15 s gap afterwards').toBeGreaterThanOrEqual(15_000);
		for (const g of slow) expect(g).toBeLessThan(15_050);
		expect(times[24] - times[0], 'the fast part lasts 2 minutes').toBeLessThan(121_000);
		expect(times[times.length - 1] - times[0], 'the last poll is at 10 minutes').toBeLessThan(603_000);
		// After it stopped, the page settles and then no request is made however long the clock runs.
		const n = times.length;
		await page.clock.runFor(120_000);
		expect((await polls()).length, 'no poll after it stopped').toBe(n);
		await expectNoAxeViolations(page, 'Domains, polling stopped');
		await expect(status(page)).toContainText('Not checking any more. A domain is still setting up. Use Refresh to check again.');
		await page.getByRole('button', { name: 'Refresh' }).last().click();
		await expect.poll(async () => (await polls()).length).toBeGreaterThan(n);
	});

	test('polling stops while the page is hidden', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		const count = { n: 0 };
		await mockDomains(page, [SETTING_UP], {}, count);
		await page.clock.install();
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		await expect(page.locator('[data-row="new.example.com"]:visible')).toBeVisible();
		await page.evaluate(() => {
			Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
			document.dispatchEvent(new Event('visibilitychange'));
		});
		const n = count.n;
		await page.clock.runFor(60_000);
		expect(count.n).toBe(n);
	});

	test('no requests while idle when nothing is setting up', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [SECURE]);
		await page.clock.install();
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		await expect(page.locator('[data-row="shop.example.com"]:visible')).toBeVisible();
		const reqs = countApiRequests(page);
		await page.clock.runFor(60_000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
	});

	test('keyboard only: Tab reaches Add domain and the row controls in order', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [PAUSED]);
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		const row = page.locator('[data-row="blog.example.com"]:visible');
		await expect(row).toBeVisible();
		const targets = [page.getByRole('link', { name: 'Add domain' }), row.getByRole('button', { name: 'Try again now for blog.example.com' }), row.getByRole('link', { name: 'Details for blog.example.com' })];
		await page.getByRole('link', { name: 'Add domain' }).focus();
		await expect(targets[0]).toBeFocused();
		for (let i = 0; i < 12 && !(await targets[1].evaluate((e) => e === document.activeElement)); i++) await tab(page);
		await expect(targets[1]).toBeFocused();
		await tab(page);
		await expect(targets[2]).toBeFocused();
	});
});
