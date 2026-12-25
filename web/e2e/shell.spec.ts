import type { Page } from '@playwright/test';
import { request } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, isPhone, OWN_FIGURES, OWN_FIGURES_UNKNOWN, signIn, tab, test, target } from './fixtures';
import { seedService } from './seed';
import { signInWithRecoveryCode, type TestServer } from './server';

const INFO = '**/api/v1/actions/system.info';

async function openOverview(page: Page) {
	await page.goto('/');
	await expect(page.getByRole('heading', { level: 1, name: 'Overview' })).toBeVisible();
	await expect(page).toHaveTitle('Overview · ServerDock');
}
// ServerDock's own figures: the root of SelfStatus (plan 0016 D7, R14). No landmark role: it is part of the nav.
const footer = (page: Page) => page.getByTestId('self-status');

test.describe('shell states', () => {
	test('Overview: empty state, landmarks and no axe violations', async ({ page }) => {
		await openOverview(page);
		await expect(page.getByRole('heading', { level: 2, name: 'No services yet' })).toBeVisible();
		await expect(page.getByRole('link', { name: 'Deploy an image' })).toBeVisible();
		await expect(page.getByRole('link', { name: 'Read the first-deploy guide (opens GitHub)' })).toBeVisible();
		await expect(page.locator('main')).toHaveCount(1);
		await expect(page.locator('h1')).toHaveCount(1);
		await expect(page.locator('html')).toHaveAttribute('lang', 'en');
		await expectNoAxeViolations(page, 'Overview');
	});

	test('the favicon (the ServerDock mark) is linked and served', async ({ page }) => {
		await openOverview(page);
		await expect(page.locator('link[rel="icon"]')).toHaveAttribute('href', /\/favicon\.svg$/);
		await expect(page.locator('link[rel="icon"]')).toHaveAttribute('type', 'image/svg+xml');
		const icon = await page.request.get('/favicon.svg');
		expect(icon.status()).toBe(200);
		expect(icon.headers()['content-type']).toContain('image/svg+xml');
		expect(await icon.text()).toContain('<svg');
		const touch = await page.request.get(String(await page.locator('link[rel="apple-touch-icon"]').getAttribute('href')));
		expect(touch.status()).toBe(200);
		expect(touch.headers()['content-type']).toBe('image/png');
	});

	test('navigation shows Overview, Services, ShieldDock and Settings, with aria-current', async ({ page }) => {
		await openOverview(page);
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu' }).click();
		const nav = page.getByRole('navigation', { name: 'Main' });
		await expect(nav.getByRole('link')).toHaveText(['Overview', 'Services', 'Databases', 'Templates', 'Change requests', 'Docker', 'ShieldDock', 'Servers', 'All settings', 'People', 'Panel address', 'Security', 'HTTPS', 'DNS', 'Certificates', 'Notifications', 'Registries', 'Builds', 'Backups', 'Updates', 'Housekeeping']);
		await expect(nav.getByRole('link', { name: 'Overview' })).toHaveAttribute('aria-current', 'page');
		await expect(nav.getByRole('link', { name: 'All settings' })).not.toHaveAttribute('aria-current', /.+/);
		await nav.getByRole('link', { name: 'All settings' }).click();
		await expect(page).toHaveURL(/\/settings$/);
		await expect(page).toHaveTitle('Settings · ServerDock');
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu' }).click();
		await expect(nav.getByRole('link', { name: 'All settings' })).toHaveAttribute('aria-current', 'page');
		await expectNoAxeViolations(page, 'Settings placeholder');
	});

	test('the phone menu: visible label, aria-expanded, Escape returns focus', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		const header = page.getByRole('banner');
		await expect(header).toBeVisible();
		const button = header.getByRole('button', { name: 'Menu' });
		await expect(button).toHaveAttribute('aria-expanded', 'false');
		await expect(button).toContainText('Menu'); // a visible text label, not only an icon
		await expect(page.getByRole('navigation', { name: 'Main' })).toBeHidden();
		await expectNoAxeViolations(page, 'phone, menu closed');
		await button.click();
		await expect(button).toHaveAttribute('aria-expanded', 'true');
		await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
		await expectNoAxeViolations(page, 'phone, menu open');
		await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Overview' }).focus();
		await page.keyboard.press('Escape');
		await expect(button).toHaveAttribute('aria-expanded', 'false');
		await expect(button).toBeFocused();
		await expect(page.getByRole('navigation', { name: 'Main' })).toBeHidden();
	});

	test('the main navigation is grouped and labelled', async ({ page }) => {
		await openOverview(page);
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu' }).click();
		const nav = page.getByRole('navigation', { name: 'Main' });
		await expect(nav.getByRole('list', { name: 'Apps' }).getByRole('link')).toHaveText(['Services', 'Databases', 'Templates', 'Change requests']);
		await expect(nav.getByRole('list', { name: 'Infrastructure' }).getByRole('link')).toHaveText(['Docker', 'ShieldDock', 'Servers']);
		await expect(nav.getByRole('list', { name: 'Settings' }).getByRole('link').first()).toHaveText('All settings');
	});

	test('desktop: the sidebar folds to an icon rail, the choice is remembered, links keep their names', async ({ page }) => {
		test.skip(isPhone(page), 'wide layouts only');
		await openOverview(page);
		const toggle = page.getByRole('button', { name: 'Sidebar', exact: true });
		await expect(toggle).toHaveAttribute('aria-expanded', 'true');
		const wide = (await page.locator('#main-nav').boundingBox())!.width;
		await toggle.focus();
		await page.keyboard.press('Enter');
		const expand = page.getByRole('button', { name: 'Sidebar', exact: true });
		await expect(expand).toHaveAttribute('aria-expanded', 'false'); // one fixed name; the state is aria-expanded
		await expect(expand).toBeFocused();
		expect((await page.locator('#main-nav').boundingBox())!.width).toBeLessThan(wide / 2);
		expect(await page.evaluate(() => localStorage.getItem('sd-sidebar'))).toBe('collapsed');
		await expect(page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Services' })).toBeVisible();
		expect((await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Services' }).boundingBox())!.height).toBeGreaterThanOrEqual(32);
		await expect(footer(page)).toContainText('MB RAM'); // ServerDock's figures stay, compact
		const services = page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Services' });
		await services.focus();
		await expect(page.locator('.tip')).toHaveText('Services'); // a visible name on focus
		await page.keyboard.press('Escape');
		await expect(page.locator('.tip')).toHaveCount(0);
		await services.hover();
		await expect(page.locator('.tip')).toHaveText('Services');
		await expectNoAxeViolations(page, 'collapsed sidebar');
		await page.reload();
		await expect(page.getByRole('button', { name: 'Sidebar', exact: true })).toHaveAttribute('aria-expanded', 'false');
		await page.getByRole('button', { name: 'Sidebar', exact: true }).click();
		await expect(page.getByRole('button', { name: 'Sidebar', exact: true })).toBeFocused();
		expect(await page.evaluate(() => localStorage.getItem('sd-sidebar'))).toBeNull();
	});

	test('a stored collapsed sidebar does not shrink the phone drawer', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await page.addInitScript(() => localStorage.setItem('sd-sidebar', 'collapsed'));
		await openOverview(page);
		await page.getByRole('banner').getByRole('button', { name: 'Menu' }).click();
		await expect(page.getByRole('group', { name: 'Theme' }).getByRole('radio', { name: 'Light' })).toBeAttached();
		await expect(page.getByRole('navigation', { name: 'Main' }).getByText('Services', { exact: true })).toBeVisible();
	});

	test('the phone drawer has a Close button that returns focus to Menu', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		const menu = page.getByRole('banner').getByRole('button', { name: 'Menu' });
		await menu.click();
		await expect(page.getByRole('button', { name: 'Sidebar', exact: true })).toBeHidden();
		await page.getByRole('button', { name: 'Close navigation' }).click();
		await expect(menu).toHaveAttribute('aria-expanded', 'false');
		await expect(menu).toBeFocused();
	});

	test('desktop: sidebar always visible, no header bar', async ({ page }) => {
		test.skip(isPhone(page), 'wide layouts only');
		await openOverview(page);
		await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
		await expect(page.getByRole('banner')).toHaveCount(0); // the phone bar is display: none
		await expect(page.getByRole('button', { name: 'Menu' })).toBeHidden();
	});

	test('Signed-out for each reason, and a missing session lands there', async ({ page, browser, baseURL }) => {
		const reasons: Record<string, string> = {
			signed_out: 'You signed out.',
			idle: '12 hours without activity',
			expired: '7-day session limit',
			step_up: 'too many wrong confirmation codes',
			credentials: 'password or authenticator changed',
			revoked: 'ended from another device',
			ended: 'Your session ended or you are not signed in.'
		};
		for (const [reason, text] of Object.entries(reasons)) {
			await page.goto(`/signed-out?reason=${reason}`);
			await expect(page.getByRole('heading', { level: 1, name: 'Signed out' })).toBeVisible();
			await expect(page.locator('#why')).toContainText(text);
			await expect(page.getByRole('link', { name: 'Sign in again' })).toBeVisible();
			await expect(page).toHaveTitle('Signed out · ServerDock');
			await expectNoAxeViolations(page, `Signed out (${reason})`);
		}
		// No cookie at all: the shell redirects to the Signed-out screen.
		const ctx = await browser.newContext({ baseURL, ignoreHTTPSErrors: true, storageState: { cookies: [], origins: [] } });
		const bare = await ctx.newPage();
		await bare.goto('/');
		await expect(bare).toHaveURL(/\/signed-out\?reason=ended$/);
		await expect(bare.getByRole('heading', { level: 1, name: 'Signed out' })).toBeVisible();
		await ctx.close();
	});

	test('an unknown path shows a not-found page, not a blank screen', async ({ page }) => {
		await page.goto('/no/such/page');
		await expect(page.getByRole('heading', { level: 1, name: 'Page not found' })).toBeVisible();
		await expectNoAxeViolations(page, 'not found');
	});
});

test.describe('footer status (A12)', () => {
	test('shows the numbers, is not a live region, and says unknown when a poll fails', async ({ page, problems, allow5xx }) => {
		allow5xx();
		await page.clock.install();
		await openOverview(page);
		await expect(footer(page)).toContainText(OWN_FIGURES);
		await expect(footer(page)).toContainText('ServerDock itself');
		// Not a live region: no aria-live, no status/alert role at or inside the footer.
		expect(await page.evaluate(() => {
			const f = document.querySelector('[data-testid="self-status"]')!;
			return [f, ...f.querySelectorAll('*')].some((e) => e.hasAttribute('aria-live') || ['status', 'alert', 'log'].includes(e.getAttribute('role') ?? ''));
		})).toBe(false);
		await expectNoAxeViolations(page, 'footer with numbers');

		await page.route(INFO, (r) => r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"internal","message":"x","request_id":"r"}}' }));
		await page.clock.runFor(15_000);
		await expect(footer(page)).toHaveText(OWN_FIGURES_UNKNOWN);
		await expect(footer(page)).not.toContainText('MB RAM'); // never stale numbers
		await expectNoAxeViolations(page, 'footer unknown');

		await page.unroute(INFO);
		await page.clock.runFor(15_000);
		await expect(footer(page)).toContainText(OWN_FIGURES);
		// The browser logs the mocked 500 itself; that is the one expected console error.
		problems.splice(0, problems.length, ...problems.filter((p) => !p.includes('status of 500')));
	});

	test('a request that never answers ends as unknown', async ({ page }) => {
		await page.clock.install();
		await openOverview(page);
		await expect(footer(page)).toContainText(OWN_FIGURES);
		await page.route(INFO, () => {
			/* never answered */
		});
		await page.clock.runFor(15_000); // the poll starts and hangs
		await page.clock.runFor(11_000); // its 10 s limit passes
		await expect(footer(page)).toHaveText(OWN_FIGURES_UNKNOWN);
	});

	test('polling stops while hidden; unknown until the first fresh poll', async ({ page }) => {
		await page.clock.install();
		await openOverview(page);
		await expect(footer(page)).toContainText(OWN_FIGURES);
		let polls = 0;
		page.on('request', (r) => r.url().endsWith('/system.info') && polls++);
		const setVisibility = (v: 'hidden' | 'visible') =>
			page.evaluate((state) => {
				Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state });
				document.dispatchEvent(new Event('visibilitychange'));
			}, v);

		await setVisibility('hidden');
		await expect(footer(page)).toHaveText(OWN_FIGURES_UNKNOWN);
		await page.clock.runFor(60_000);
		expect(polls, 'no polls while hidden').toBe(0);
		await expect(footer(page)).toHaveText(OWN_FIGURES_UNKNOWN);

		await setVisibility('visible');
		await expect(footer(page)).toContainText(OWN_FIGURES); // the first fresh poll
		expect(polls).toBe(1);
		await page.clock.runFor(15_000);
		await expect.poll(() => polls).toBe(2);
	});

	test('CPU reads "—" until a second sample (no extra request for it); the figures stay on one line', async ({ page }) => {
		let cpu = 10;
		await page.route(INFO, (r) =>
			r.fulfill({ json: { audit: 'not_audited', data: { version: 'test', uptime_seconds: 60, cpu_seconds: (cpu += 0.03), goroutines: 1, rss_bytes: 51 * 1048576, audit_head: 'x', audit_rows: 1 } } })
		);
		await page.clock.install();
		await openOverview(page);
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu' }).click();
		const figures = footer(page).locator('.figures');
		await expect(figures).toContainText('51 MB RAM · CPU —');
		await expect(figures.locator('.sr')).toHaveText('not measured yet');
		const lineHeight = await figures.evaluate((e) => parseFloat(getComputedStyle(e).lineHeight) || parseFloat(getComputedStyle(e).fontSize) * 1.6);
		expect((await figures.boundingBox())!.height).toBeLessThan(lineHeight * 1.5);
		await page.clock.runFor(15_000);
		await expect(figures).toHaveText(/^51 MB RAM · \d+\.\d% CPU$/);
	});

	test('a 401 from the poll sends you to Signed out', async ({ page, problems }) => {
		await page.clock.install();
		await openOverview(page);
		await page.route(INFO, (r) => r.fulfill({ status: 401, contentType: 'application/json', body: '{"error":{"code":"unauthenticated","message":"x","request_id":"r"}}' }));
		await page.clock.runFor(15_000);
		await expect(page).toHaveURL(/\/signed-out/);
		// The browser logs the mocked 401 itself; that is the one expected console error.
		problems.splice(0, problems.length, ...problems.filter((p) => !p.includes('status of 401')));
	});
});

test.describe('keyboard, focus and targets', () => {
	test('skip link is the first tab stop and moves focus to main', async ({ page }) => {
		await openOverview(page);
		await tab(page);
		const skip = page.getByRole('link', { name: 'Skip to main content' });
		await expect(skip).toBeFocused();
		await expect(skip).toBeInViewport();
		await page.keyboard.press('Enter');
		await expect(page.locator('main')).toBeFocused();
		await expectNoAxeViolations(page, 'after the skip link');
	});

	test('keyboard-only path through the shell; the h1 takes focus on a route change', async ({ page }) => {
		await openOverview(page);
		await tab(page); // skip link
		await tab(page);
		if (isPhone(page)) {
			await expect(page.getByRole('button', { name: 'Menu' })).toBeFocused();
			await page.keyboard.press('Enter');
			await expect(page.getByRole('button', { name: 'Menu' })).toHaveAttribute('aria-expanded', 'true');
			await tab(page);
			await expect(page.getByRole('button', { name: 'Close navigation' })).toBeFocused();
		} else await expect(page.getByRole('button', { name: 'Sidebar', exact: true })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('link', { name: 'Overview' })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('link', { name: 'Services' })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('link', { name: 'Databases', exact: true })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('link', { name: 'Templates', exact: true })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('link', { name: 'Change requests', exact: true })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('link', { name: 'Docker', exact: true })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('link', { name: 'ShieldDock', exact: true })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('link', { name: 'Servers', exact: true })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('link', { name: 'Settings' })).toBeFocused();
		await page.keyboard.press('Enter');
		await expect(page).toHaveURL(/\/settings$/);
		await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeFocused();
		// the h1 is focusable by script only, never a tab stop
		await expect(page.locator('h1')).toHaveAttribute('tabindex', '-1');
	});

	test('focus is never hidden under the sticky bar', async ({ page }) => {
		test.skip(!isPhone(page), 'the sticky bar is a phone layout');
		await openOverview(page);
		const barBottom = (await page.getByRole('banner').boundingBox())!.y + (await page.getByRole('banner').boundingBox())!.height;
		const pad = await page.evaluate(() => parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop));
		expect(pad).toBeGreaterThanOrEqual(barBottom);
		await page.getByRole('link', { name: /Read the first-deploy guide/ }).focus();
		const top = (await page.getByRole('link', { name: /Read the first-deploy guide/ }).boundingBox())!.y;
		expect(top).toBeGreaterThanOrEqual(barBottom);
	});

	test('interactive targets are at least 44 px', async ({ page }) => {
		await openOverview(page);
		if (isPhone(page)) {
			const b = (await page.getByRole('button', { name: 'Menu' }).boundingBox())!;
			expect(b.width).toBeGreaterThanOrEqual(target(page));
			expect(b.height).toBeGreaterThanOrEqual(target(page));
			await page.getByRole('button', { name: 'Menu' }).click();
		}
		const row = isPhone(page) ? 44 : 32; // the sidebar's rows are 32 px with a mouse
		for (const name of ['Overview', 'ShieldDock', 'All settings']) {
			const box = (await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name }).boundingBox())!;
			expect(box.height, `${name} height`).toBeGreaterThanOrEqual(row);
			expect(box.width, `${name} width`).toBeGreaterThanOrEqual(target(page));
		}
		await tab(page);
		const skip = (await page.getByRole('link', { name: 'Skip to main content' }).boundingBox())!;
		expect(skip.height).toBeGreaterThanOrEqual(target(page));
	});
});

test.describe('presentation preferences', () => {
	// Only the spacing test injects a style element; the CSP is checked everywhere else.
	test.describe('text spacing', () => {
		test.use({ bypassCSP: true });
		test('text spacing (WCAG 1.4.12) does not clip or overflow', async ({ page }) => {
			await openOverview(page);
			await page.addStyleTag({
				content: '* { line-height: 1.5 !important; letter-spacing: 0.12em !important; word-spacing: 0.16em !important; } p { margin-bottom: 2em !important; }'
			});
			if (isPhone(page)) await page.getByRole('button', { name: 'Menu' }).click();
			const clipped = await page.evaluate(() =>
				[...document.querySelectorAll('main, nav, footer, header, h1, h2, p, a, button')]
					.filter((e) => e.scrollWidth > e.clientWidth + 1 && getComputedStyle(e).display !== 'inline' && !e.matches('.sr')) // a visually hidden heading (the Overview's "Server usage") is 1 px by design
					.map((e) => e.tagName + ':' + (e.textContent ?? '').slice(0, 20))
			);
			expect(clipped).toEqual([]);
			const vertical = await page.evaluate(() => [...document.querySelectorAll('header')].filter((e) => e.scrollHeight > e.clientHeight + 1).length);
			expect(vertical, 'the phone bar grows with the text instead of clipping').toBe(0);
			expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
			await expectNoAxeViolations(page, 'text spacing');
		});
	});

	test('reflows without horizontal scrolling', async ({ page }) => {
		await openOverview(page);
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
	});

	test('colour scheme, reduced motion and forced colours are honoured', async ({ page }, info) => {
		await openOverview(page);
		const prefs = await page.evaluate(() => ({
			dark: matchMedia('(prefers-color-scheme: dark)').matches,
			reduce: matchMedia('(prefers-reduced-motion: reduce)').matches,
			forced: matchMedia('(forced-colors: active)').matches,
			bg: getComputedStyle(document.body).backgroundColor,
			scroll: getComputedStyle(document.documentElement).scrollBehavior,
			scheme: getComputedStyle(document.documentElement).colorScheme
		}));
		expect(prefs.scheme).toContain('dark');
		if (info.project.name === 'dark') {
			expect(prefs.dark).toBe(true);
			expect(prefs.bg).toBe('rgb(10, 10, 11)'); // --bg of the dark variant, #0A0A0B
		}
		if (prefs.reduce) expect(prefs.scroll).toBe('auto');
		if (info.project.name === 'forced-colors') expect(prefs.forced).toBe(true);
		if (info.project.name === 'reduced-motion') expect(prefs.reduce).toBe(true);
		// No transition or animation runs longer than 100 ms under reduced motion.
		if (prefs.reduce) {
			const long = await page.evaluate(() =>
				[...document.querySelectorAll('*')].filter((e) => {
					const s = getComputedStyle(e);
					return parseFloat(s.transitionDuration) > 0.1 || parseFloat(s.animationDuration) > 0.1;
				}).length
			);
			expect(long).toBe(0);
		}
	});
});

// A fresh binary's first-run admin signs in with a recovery code (never colliding
// with TOTP counters) and the session is then ended in a specific way.
async function sessionState(server: TestServer, recovery: string[], n: number) {
	return signInWithRecoveryCode(server, recovery[n]);
}

test.describe('Signed-out reasons come from the 401 code', () => {
	test.beforeEach(({}, info) => {
		test.skip(!['desktop', 'webkit'].includes(info.project.name), 'server-side behaviour, checked in two projects');
	});
	test.use({ storageState: { cookies: [], origins: [] } });

	async function expectReason(browser: import('@playwright/test').Browser, server: TestServer, state: Awaited<ReturnType<typeof sessionState>>, reason: string, text: string) {
		const ctx = await browser.newContext({ baseURL: server.baseURL, ignoreHTTPSErrors: true, storageState: state });
		const page = await ctx.newPage();
		await page.goto('/');
		await expect(page).toHaveURL(new RegExp(`/signed-out\\?reason=${reason}$`));
		await expect(page.locator('#why')).toContainText(text);
		await expectNoAxeViolations(page, `signed out (${reason})`);
		await ctx.close();
	}

	test('idle expiry', async ({ browser, server, admin }) => {
		const state = await sessionState(server, admin.recoveryCodes, 0);
		server.sql('UPDATE sessions SET idle_expires_at = 1');
		await expectReason(browser, server, state, 'idle', '12 hours');
	});

	test('absolute expiry', async ({ browser, server, admin }) => {
		const state = await sessionState(server, admin.recoveryCodes, 0);
		server.sql('UPDATE sessions SET abs_expires_at = 1');
		await expectReason(browser, server, state, 'expired', '7-day');
	});

	test('revoked from another session', async ({ browser, server, admin }) => {
		const a = await sessionState(server, admin.recoveryCodes, 0);
		const b = await sessionState(server, admin.recoveryCodes, 1);
		const ctx = await request.newContext({ baseURL: server.baseURL, ignoreHTTPSErrors: true, storageState: b, extraHTTPHeaders: { Origin: server.baseURL } });
		const sess = await (await ctx.get('/api/v1/auth/session')).json();
		const res = await ctx.post('/api/v1/actions/auth.sessions_revoke', { data: { all_others: true }, headers: { 'X-SD-CSRF': sess.csrf } });
		expect(res.ok(), await res.text()).toBe(true);
		await ctx.dispose();
		await expectReason(browser, server, a, 'revoked', 'another device');
	});

	test('no cookie at all is "ended"', async ({ browser, server, admin }) => {
		void admin;
		await expectReason(browser, server, { cookies: [], origins: [] }, 'ended', 'not signed in');
	});
});

test.describe('the footer poll maps the 401 code too', () => {
	for (const [code, reason] of [['idle_expired', 'idle'], ['absolute_expired', 'expired'], ['revoked', 'revoked'], ['mystery', 'ended']]) {
		test(`${code} -> ${reason}`, async ({ page, problems }) => {
			await page.clock.install();
			await openOverview(page);
			await page.route(INFO, (r) => r.fulfill({ status: 401, contentType: 'application/json', body: JSON.stringify({ error: { code, message: 'x', request_id: 'r' } }) }));
			await page.clock.runFor(15_000);
			await expect(page).toHaveURL(new RegExp(`/signed-out\\?reason=${reason}$`));
			problems.splice(0, problems.length, ...problems.filter((p) => !p.includes('status of 401')));
		});
	}
});

test.describe('error page', () => {
	test('a server error: title matches the heading and Try again works', async ({ page, problems, allow5xx }) => {
		allow5xx();
		await page.route('**/api/v1/auth/session', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"internal","message":"could not check the session","request_id":"r"}}' }));
		await page.goto('/');
		await expect(page.getByRole('heading', { level: 1, name: 'Something went wrong' })).toBeVisible();
		await expect(page).toHaveTitle('Something went wrong · ServerDock');
		await expectNoAxeViolations(page, 'error page (500)');
		const retry = page.getByRole('button', { name: 'Try again' });
		const box = (await retry.boundingBox())!;
		expect(box.height).toBeGreaterThanOrEqual(target(page));
		const link = (await page.getByRole('link', { name: 'Go to the Overview' }).boundingBox())!;
		expect(link.height).toBeGreaterThanOrEqual(target(page));
		await page.unroute('**/api/v1/auth/session');
		await retry.click();
		await expect(page.getByRole('heading', { level: 1, name: 'Overview' })).toBeVisible();
		problems.splice(0, problems.length, ...problems.filter((p) => !p.includes('status of 500')));
	});

	test('not found: title matches the heading, no Try again', async ({ page }) => {
		await page.goto('/no/such/page');
		await expect(page).toHaveTitle('Page not found · ServerDock');
		await expect(page.getByRole('button', { name: 'Try again' })).toHaveCount(0);
	});
});

test.describe('route announcer and headings', () => {
	test('the announcer has no inline style, is at most 1x1, and says the new title', async ({ page }) => {
		await openOverview(page);
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu' }).click();
		await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Settings' }).click();
		await expect(page).toHaveTitle('Settings · ServerDock');
		const a = page.locator('#svelte-announcer');
		await expect(a).toHaveClass(/sd-announcer/);
		await expect(a).not.toHaveAttribute('style', /.*/);
		await expect(a).toHaveText('Settings · ServerDock');
		const box = (await a.boundingBox())!;
		expect(box.width).toBeLessThanOrEqual(1);
		expect(box.height).toBeLessThanOrEqual(1);
	});

	test('every route has exactly one focusable h1 and a title ending in ServerDock', async ({ page }) => {
		for (const [path, title] of [['/', 'Overview'], ['/settings', 'Settings'], ['/signed-out', 'Signed out'], ['/no/such/page', 'Page not found']]) {
			await page.goto(path);
			const h1 = page.getByRole('heading', { level: 1 });
			await expect(h1).toHaveCount(1);
			await expect(h1).toHaveText(title);
			await expect(h1).toHaveAttribute('tabindex', '-1');
			await expect(page).toHaveTitle(`${title} · ServerDock`);
		}
	});
});

test.describe('targets, zoom and reflow', () => {
	test('the Signed-out button is at least 44 px', async ({ page }) => {
		await page.goto('/signed-out');
		const box = (await page.getByRole('link', { name: 'Sign in again' }).boundingBox())!;
		expect(box.height).toBeGreaterThanOrEqual(target(page));
		expect(box.width).toBeGreaterThanOrEqual(target(page));
	});

	test('the sticky bar never covers a focused element after a real scroll', async ({ page }) => {
		test.skip(!isPhone(page), 'the sticky bar is a phone layout');
		await openOverview(page);
		await page.evaluate(() => {
			const spacer = document.createElement('div');
			spacer.id = 'spacer';
			spacer.style.height = '200vh';
			document.querySelector('main')!.insertBefore(spacer, document.querySelector('.empty'));
		});
		await page.evaluate(() => scrollTo(0, 0));
		const link = page.getByRole('link', { name: /Read the first-deploy guide/ });
		await link.focus();
		await expect.poll(() => page.evaluate(() => scrollY)).toBeGreaterThan(100); // it really scrolled (smooth scrolling takes a moment)
		await expect.poll(async () => (await link.boundingBox())!.y).toBeGreaterThanOrEqual(0);
		await page.waitForTimeout(600); // let a smooth scroll settle
		const bar = (await page.getByRole('banner').boundingBox())!;
		const top = (await link.boundingBox())!.y;
		expect(top).toBeGreaterThanOrEqual(bar.y + bar.height);
	});

	test('a root font size of 200% keeps everything reachable', async ({ page }) => {
		await openOverview(page);
		await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu' }).click();
		await expect(page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Settings' })).toBeVisible();
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
		const overflow = await page.evaluate(() =>
			// The sidebar and the open menu scroll inside themselves by design (D7, R8); nothing else may clip.
			[...document.querySelectorAll('header, nav, main, footer')].filter((e) => getComputedStyle(e).overflowY !== 'auto' && e.scrollHeight > e.clientHeight + 1).map((e) => e.tagName)
		);
		expect(overflow).toEqual([]);
		await expectNoAxeViolations(page, 'root font size 200%');
	});

	test('400% zoom (320 x 256) reflows without two-dimensional scrolling', async ({ page }) => {
		await page.setViewportSize({ width: 320, height: 256 });
		await openOverview(page);
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
		await page.getByRole('button', { name: 'Menu' }).click();
		await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
		await expectNoAxeViolations(page, '320 x 256');
	});
});

// ---- the shell of plan 0016 step 2: sidebar, phone menu, self figures --------------------------------
test.describe('large text on a form page', () => {
	test.use({ storageState: { cookies: [], origins: [] } });

	test("a root font size of 200% does not widen a service's Settings page", async ({ page, server, admin }) => {
		// A volume, so that the storage table and the volume backups are on the page too.
		seedService(server, { project: 'shop', name: 'web', containerPort: 80 });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings`);
		await page.waitForLoadState('networkidle');
		await callAction(page, server, 'services.set_volumes', { service: 'shop/web', volumes: [{ kind: 'volume', name: 'data', target: '/data' }] });
		await page.goto(`${server.baseURL}/services/shop/web/settings`);
		await expect(page.getByTestId('volume-backups')).toContainText('No copy yet.');
		await page.waitForLoadState('networkidle');
		await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
		expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width);
	});
});

const mainNav = (page: Page) => page.getByRole('navigation', { name: 'Main' });
const menuButton = (page: Page) => page.getByRole('button', { name: 'Menu' });

test.describe('sidebar, top bar and self figures (plan 0016 D3, D6, D7, D23)', () => {
	test('nav icons and the logo are hidden from the accessibility tree; every item keeps its text', async ({ page }) => {
		await openOverview(page);
		if (isPhone(page)) await menuButton(page).click();
		const svgs = page.locator('nav svg, header svg');
		expect(await svgs.count()).toBeGreaterThan(4);
		expect(await svgs.evaluateAll((els) => els.every((e) => e.getAttribute('aria-hidden') === 'true' && e.getAttribute('focusable') === 'false'))).toBe(true);
		await expect(mainNav(page).getByRole('link')).toHaveText(['Overview', 'Services', 'Databases', 'Templates', 'Change requests', 'Docker', 'ShieldDock', 'Servers', 'All settings', 'People', 'Panel address', 'Security', 'HTTPS', 'DNS', 'Certificates', 'Notifications', 'Registries', 'Builds', 'Backups', 'Updates', 'Housekeeping']);
		await expect(mainNav(page).getByRole('button', { name: 'Sign out' })).toBeVisible();
	});

	test('the top bar shows below 900 px and the sidebar from 900 px up', async ({ page }) => {
		await openOverview(page);
		await page.setViewportSize({ width: 899, height: 800 });
		await expect(page.getByRole('banner')).toBeVisible();
		await expect(menuButton(page)).toBeVisible();
		await expect(mainNav(page)).toBeHidden();
		await page.setViewportSize({ width: 900, height: 800 });
		await expect(page.getByRole('banner')).toHaveCount(0);
		await expect(menuButton(page)).toBeHidden();
		await expect(mainNav(page)).toBeVisible();
	});

	test('desktop: ServerDock itself is in the viewport on the Overview without scrolling (B2)', async ({ page }) => {
		test.skip(isPhone(page), 'the sidebar layout');
		await page.setViewportSize({ width: 1280, height: 800 });
		await openOverview(page);
		await expect(footer(page)).toContainText(OWN_FIGURES);
		await expect(footer(page)).toBeInViewport({ ratio: 1 });
		// still there after scrolling a tall page
		await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));
		await expect(footer(page)).toBeInViewport({ ratio: 1 });
	});

	test('RSS not read: the figures say "RAM unknown", never 0 MB', async ({ page }) => {
		await page.route(INFO, (r) =>
			r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { version: 'v-test', uptime_seconds: 5, cpu_seconds: 1, goroutines: 4, audit_head: '', audit_rows: 0 } }) })
		);
		await openOverview(page);
		await expect(footer(page)).toContainText('RAM ◌ unknown');
		await expect(footer(page)).not.toContainText('0 MB');
		await expect(footer(page)).toContainText('v-test');
		await expectNoAxeViolations(page, 'self figures with RSS unknown');
	});

	test('exactly one SelfStatus is in the DOM, desktop and phone, menu open or closed', async ({ page }) => {
		await openOverview(page);
		await expect(page.getByTestId('self-status')).toHaveCount(1);
		if (isPhone(page)) {
			await menuButton(page).click();
			await expect(page.getByTestId('self-status')).toHaveCount(1);
			await expect(page.getByTestId('self-status')).toBeVisible(); // the last item of the open menu
		}
	});

	test('the sidebar is not a live region and has no landmark of its own around the figures', async ({ page }) => {
		await openOverview(page);
		await expect(page.getByRole('contentinfo')).toHaveCount(0);
		expect(await page.evaluate(() => !!document.querySelector('nav [aria-live], nav [role="status"], nav [role="alert"], nav [role="log"]'))).toBe(false);
	});

	test('wide: every sidebar link is reachable by Tab at about 1000 x 400 and the focused one scrolls into view', async ({ page }) => {
		test.skip(isPhone(page), 'the sidebar layout');
		await page.setViewportSize({ width: 1000, height: 400 });
		await openOverview(page);
		for (const name of ['Overview', 'Services', 'Databases', 'Templates', 'Change requests', 'Docker', 'ShieldDock', 'Servers', 'All settings', 'People', 'Panel address', 'Security', 'HTTPS', 'DNS', 'Certificates', 'Notifications', 'Registries', 'Builds', 'Backups', 'Updates', 'Housekeeping']) {
			await mainNav(page).getByRole('link', { name, exact: true }).focus();
			await expect(mainNav(page).getByRole('link', { name, exact: true })).toBeInViewport();
		}
		await mainNav(page).getByRole('button', { name: 'Sign out' }).focus();
		await expect(mainNav(page).getByRole('button', { name: 'Sign out' })).toBeInViewport();
		await expectNoAxeViolations(page, 'sidebar at 1000 x 400');
	});

	test('keyboard walk, wide: skip link, Overview, Services, ShieldDock, Settings, Sign out, then main; the logo is not a stop', async ({ page }) => {
		test.skip(isPhone(page), 'the sidebar layout');
		await openOverview(page);
		await tab(page);
		await expect(page.getByRole('link', { name: 'Skip to main content' })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('button', { name: 'Sidebar', exact: true })).toBeFocused();
		for (const name of ['Overview', 'Services', 'Databases', 'Templates', 'Change requests', 'Docker', 'ShieldDock', 'Servers', 'All settings', 'People', 'Panel address', 'Security', 'HTTPS', 'DNS', 'Certificates', 'Notifications', 'Registries', 'Builds', 'Backups', 'Updates', 'Housekeeping']) {
			await tab(page);
			await expect(page.getByRole('link', { name, exact: true })).toBeFocused();
		}
		await tab(page);
		await expect(page.getByRole('button', { name: 'Sign out' })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('radio', { name: 'System' })).toBeFocused(); // the theme switch is one stop (a radio group)
		await tab(page);
		expect(await page.evaluate(() => document.activeElement?.closest('nav') === null)).toBe(true); // out of the sidebar, into the page
	});

	test('the phone menu: opening keeps focus on Menu; closed links are not focusable; the keyboard walk and Escape', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		const button = menuButton(page);
		await expect(button).not.toHaveAttribute('aria-label', /.+/); // the visible text is the name
		await expect(page.getByRole('link', { name: 'Overview' })).toHaveCount(0); // display:none: not in the accessibility tree
		await tab(page); // skip link
		await tab(page);
		await expect(button).toBeFocused();
		await page.keyboard.press('Enter');
		await expect(button).toHaveAttribute('aria-expanded', 'true');
		await expect(button).toBeFocused(); // opening keeps focus on Menu
		await tab(page);
		await expect(page.getByRole('button', { name: 'Close navigation' })).toBeFocused();
		for (const name of ['Overview', 'Services', 'Databases', 'Templates', 'Change requests', 'Docker', 'ShieldDock', 'Servers', 'All settings', 'People', 'Panel address', 'Security', 'HTTPS', 'DNS', 'Certificates', 'Notifications', 'Registries', 'Builds', 'Backups', 'Updates', 'Housekeeping']) {
			await tab(page);
			await expect(page.getByRole('link', { name, exact: true })).toBeFocused();
		}
		await tab(page);
		await expect(page.getByRole('button', { name: 'Sign out' })).toBeFocused();
		await page.keyboard.press('Escape');
		await expect(button).toBeFocused();
		await expect(button).toHaveAttribute('aria-expanded', 'false');
		await expect(mainNav(page)).toBeHidden();
	});

	test('the phone menu closes on a route change and on a click outside, and the top bar has no heading', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		expect(await page.getByRole('banner').getByRole('heading').count()).toBe(0);
		await menuButton(page).click();
		await mainNav(page).getByRole('link', { name: 'Settings' }).click();
		await expect(page).toHaveURL(/\/settings$/);
		await expect(menuButton(page)).toHaveAttribute('aria-expanded', 'false');
		await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);

		await menuButton(page).click();
		await expect(menuButton(page)).toHaveAttribute('aria-expanded', 'true');
		await page.getByRole('heading', { level: 1 }).click({ position: { x: 5, y: 5 }, force: true });
		await expect(menuButton(page)).toHaveAttribute('aria-expanded', 'false');
		await expect(mainNav(page)).toBeHidden();
	});

	test('the phone menu is usable at a short viewport: every item reachable, and the figures at the end', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await page.setViewportSize({ width: 640, height: 300 }); // the 200 % zoom window, shorter
		await openOverview(page);
		await menuButton(page).click();
		await mainNav(page).getByRole('button', { name: 'Sign out' }).focus();
		await expect(mainNav(page).getByRole('button', { name: 'Sign out' })).toBeInViewport();
		await page.getByTestId('self-status').scrollIntoViewIfNeeded();
		await expect(page.getByTestId('self-status')).toBeInViewport();
		await expectNoAxeViolations(page, 'phone menu at a short viewport');
		await page.keyboard.press('Escape');
		await expect(mainNav(page)).toBeHidden();
	});
});

test.describe('phone menu placement and dialogs (plan 0016 review fixes)', () => {
	test('scrolled down, opening Menu brings the panel into view and focus stays on Menu', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		// A tall page, with the height set through the CSSOM (an inline style attribute or a style tag would break the CSP).
		await page.evaluate(() => {
			const d = document.createElement('div');
			d.style.height = '3000px';
			document.querySelector('main')!.appendChild(d);
		});
		await page.evaluate(() => window.scrollTo({ top: 1500, behavior: 'instant' }));
		await expect.poll(() => page.evaluate(() => scrollY)).toBeGreaterThan(500);
		await menuButton(page).click();
		await expect(mainNav(page).getByRole('link', { name: 'Overview' })).toBeInViewport();
		await expect(menuButton(page)).toBeFocused();
	});

	test('Escape with a dialog open closes the dialog and leaves the menu alone', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		await menuButton(page).click();
		await page.evaluate(() => {
			const d = document.createElement('dialog');
			d.id = 'probe';
			d.textContent = 'probe';
			document.body.appendChild(d);
			d.showModal();
		});
		await page.keyboard.press('Escape');
		await expect(menuButton(page)).toHaveAttribute('aria-expanded', 'true');
	});

	test('the menu is closed when the viewport goes wide and narrow again', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		await menuButton(page).click();
		await expect(menuButton(page)).toHaveAttribute('aria-expanded', 'true');
		await page.setViewportSize({ width: 1280, height: 800 });
		await expect(page.getByRole('banner')).toHaveCount(0); // the wide layout has really applied
		// Let the page see the wide layout for two frames before going narrow again: resize events are asynchronous
		// and two back-to-back size changes can be merged into none.
		await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 100)))));
		await page.setViewportSize({ width: 390, height: 844 });
		await expect(menuButton(page)).toHaveAttribute('aria-expanded', 'false');
		await expect(mainNav(page)).toBeHidden();
	});

	test('the scroll padding follows the real height of the sticky bar', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		const r = await page.evaluate(() => ({ pad: parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop), bar: document.querySelector('header')!.getBoundingClientRect().height }));
		expect(r.pad).toBeGreaterThanOrEqual(r.bar);
	});
});

test.describe('colour preferences of the shell (plan 0016 D1)', () => {
	test('increased contrast: black text, a 4 px focus ring, and axe passes', async ({ page }) => {
		await page.emulateMedia({ contrast: 'more' });
		await openOverview(page);
		const look = await page.evaluate(() => ({ text: getComputedStyle(document.body).color, width: getComputedStyle(document.documentElement).getPropertyValue('--focus-width').trim() }));
		expect(look.width).toBe('4px');
		expect(['rgb(0, 0, 0)', 'rgb(255, 255, 255)']).toContain(look.text); // black on light, white on dark
		await expectNoAxeViolations(page, 'increased contrast');
	});

	test('forced colours: the current nav item has an outline, not only a background, and focus is visible', async ({ page }, info) => {
		test.skip(info.project.name !== 'forced-colors', 'forced-colors project only');
		await openOverview(page);
		const current = mainNav(page).getByRole('link', { name: 'Overview' });
		expect(await current.evaluate((e) => getComputedStyle(e).outlineStyle)).toBe('solid');
		expect(parseFloat(await current.evaluate((e) => getComputedStyle(e).outlineWidth))).toBeGreaterThanOrEqual(2);
		await mainNav(page).getByRole('link', { name: 'Services' }).focus();
		await page.keyboard.press('Shift+Tab');
		await page.keyboard.press('Tab');
		expect(parseFloat(await mainNav(page).getByRole('link', { name: 'Services' }).evaluate((e) => getComputedStyle(e).outlineWidth))).toBeGreaterThanOrEqual(3);
	});

	test('dark: the page, the sidebar and the primary button use the dark tokens', async ({ page }, info) => {
		test.skip(info.project.name !== 'dark', 'dark project only');
		await openOverview(page);
		const c = await page.evaluate(() => {
			const bg = (e: Element) => getComputedStyle(e).backgroundColor;
			return { body: bg(document.body), nav: bg(document.querySelector('#main-nav')!), primary: bg(document.querySelector('a.primary')!), primaryText: getComputedStyle(document.querySelector('a.primary')!).color };
		});
		expect(c.body).toBe('rgb(10, 10, 11)'); // #0A0A0B
		expect(c.nav).toBe('rgb(22, 22, 24)'); // --surface-soft #161618
		expect(c.primary).toBe('rgb(232, 232, 234)'); // the near-white primary button, #E8E8EA
		expect(c.primaryText).toBe('rgb(24, 24, 27)'); // --on-accent #18181B
	});
});
