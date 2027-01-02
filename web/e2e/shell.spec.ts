import type { Page } from '@playwright/test';
import { request } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, isPhone, OWN_FIGURES, OWN_FIGURES_UNKNOWN, signIn, tab, test, target, narrow } from './fixtures';
import { seedService } from './seed';
import { signInWithRecoveryCode, type TestServer } from './server';

const INFO = '**/api/v1/actions/system.info';

async function openOverview(page: Page) {
	await page.goto('/');
	await expect(page.getByRole('heading', { level: 1, name: 'Home' })).toBeVisible();
	await expect(page).toHaveTitle('Home · ServerDock');
}
// ServerDock's own figures: the root of SelfStatus (plan 0016 D7, R14), at the end of the page.
const footer = (page: Page) => page.getByTestId('self-status');
/** The sidebar's areas. Settings is its home and one button for each group of it. */
const PROJECTS = ['Home', 'Projects', 'Databases', 'Templates'];
const INFRA = ['Servers', 'Docker', 'ShieldDock', 'Monitoring'];
// Settings' home: the menu's heading on a wide screen, a row of the phone menu.
const settingsHome = (page: Page) => (isPhone(page) ? 'All settings' : 'Settings');
/** What the navigation lists on the home page. */
const onHome = (page: Page) => [...PROJECTS, ...INFRA, settingsHome(page)];
/** The account menu from the keyboard: Security, Sessions, Devices, the theme (one stop, a radio group), Sign out; Escape goes back. */
async function walkAccountMenu(page: Page) {
	// On a phone the account is at the end of the menu, which is opened first.
	if (narrow(page)) await page.getByRole('banner').getByRole('button', { name: 'Menu', exact: true }).click();
	const at = narrow(page) ? page.locator('.drawer-foot') : page.getByRole('banner');
	const account = at.getByRole('button', { name: 'Account menu' });
	await account.focus();
	await page.keyboard.press('Enter');
	await expect(account).toHaveAttribute('aria-expanded', 'true');
	for (const name of ['Security', 'Sessions', 'Devices']) {
		await tab(page);
		await expect(at.getByRole('link', { name })).toBeFocused();
	}
	await tab(page);
	await expect(page.getByRole('radio', { name: 'System' })).toBeFocused();
	await tab(page);
	await expect(page.getByRole('button', { name: 'Sign out' })).toBeFocused();
	await page.keyboard.press('Escape');
	await expect(account).toBeFocused();
	await expect(account).toHaveAttribute('aria-expanded', 'false');
}

test.describe('shell states', () => {
	test('Overview: empty state, landmarks and no axe violations', async ({ page }) => {
		await openOverview(page);
		await expect(page.getByRole('heading', { level: 2, name: 'No services yet' })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Create your first project' })).toBeVisible();
		await expect(page.getByTestId('empty-card').getByRole('link', { name: 'an image' })).toHaveAttribute('href', '/services/new');
		await expect(page.getByRole('link', { name: 'Read the first-deploy guide (opens the website)' })).toBeVisible();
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

	test('navigation shows the three areas and their pages, with aria-current', async ({ page }) => {
		await openOverview(page);
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu', exact: true }).click();
		const nav = page.getByRole('navigation', { name: 'Main' });
		await expect(nav.getByRole('link')).toHaveText(onHome(page));
		await expect(nav.getByRole('link', { name: 'Home' })).toHaveAttribute('aria-current', 'page');
		await expect(nav.getByRole('link', { name: settingsHome(page) })).not.toHaveAttribute('aria-current', /.+/);
		await nav.getByRole('link', { name: settingsHome(page) }).click();
		await expect(page).toHaveURL(/\/settings$/);
		await expect(page).toHaveTitle('Settings · ServerDock');
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu', exact: true }).click();
		await expect(nav.getByRole('link', { name: settingsHome(page) })).toHaveAttribute('aria-current', 'page');
		await expect(nav.getByRole('link')).toHaveText(onHome(page));
		await expectNoAxeViolations(page, 'Settings placeholder');
	});

	test('the phone menu: a named button, aria-expanded, Escape returns focus', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		const header = page.getByRole('banner');
		await expect(header).toBeVisible();
		const button = header.getByRole('button', { name: 'Menu', exact: true });
		await expect(button).toHaveAttribute('aria-expanded', 'false');
		await expect(button).toHaveAccessibleName('Menu'); // the icon has a name in words
		await expect(page.getByRole('navigation', { name: 'Main' })).toBeHidden();
		await expectNoAxeViolations(page, 'phone, menu closed');
		await button.click();
		await expect(button).toHaveAttribute('aria-expanded', 'true');
		await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
		await expectNoAxeViolations(page, 'phone, menu open');
		await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Projects' }).focus();
		await page.keyboard.press('Escape');
		await expect(button).toHaveAttribute('aria-expanded', 'false');
		await expect(button).toBeFocused();
		await expect(page.getByRole('navigation', { name: 'Main' })).toBeHidden();
	});

	test('the main navigation is grouped and labelled', async ({ page }) => {
		await openOverview(page);
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu', exact: true }).click();
		const nav = page.getByRole('navigation', { name: 'Main' });
		await expect(nav.getByRole('list', { name: 'Projects' }).getByRole('link')).toHaveText(PROJECTS);
		await expect(nav.getByRole('list', { name: 'Infrastructure' }).getByRole('link')).toHaveText(INFRA);
		if (isPhone(page)) await expect(nav.getByRole('list', { name: 'Settings' }).getByRole('link').first()).toHaveText('All settings');
		else await expect(nav.getByRole('link', { name: 'Settings', exact: true })).toHaveAttribute('href', '/settings');
	});

	test('desktop: the sidebar closes, the areas move to the top bar, the choice is remembered', async ({ page }) => {
		test.skip(isPhone(page), 'wide layouts only');
		await openOverview(page);
		const close = page.getByRole('button', { name: 'Close sidebar' });
		const open = page.getByRole('button', { name: 'Open sidebar' });
		await close.focus();
		await page.keyboard.press('Enter');
		await expect(open).toBeFocused(); // focus goes to the button that undoes it
		await expect(close).toHaveCount(0);
		expect(await page.evaluate(() => localStorage.getItem('sd-sidebar'))).toBe('closed');
		const areas = page.getByRole('navigation', { name: 'Main' });
		await expect(areas.getByRole('link')).toHaveText(['Projects', 'Infrastructure', 'Settings']);
		await expect(areas.getByRole('link', { name: 'Projects' })).toHaveAttribute('aria-current', 'true');
		// The pages of the open area are the row under the bar.
		await expect(page.getByRole('navigation', { name: 'Projects pages' }).getByRole('link')).toHaveText(PROJECTS);
		await expect(footer(page)).toContainText(OWN_FIGURES); // ServerDock's figures stay
		await expectNoAxeViolations(page, 'closed sidebar');
		await page.reload();
		await expect(open).toBeVisible();
		await open.click();
		await expect(close).toBeFocused();
		expect(await page.evaluate(() => localStorage.getItem('sd-sidebar'))).toBeNull();
	});

	test('a stored collapsed sidebar does not shrink the phone drawer', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await page.addInitScript(() => localStorage.setItem('sd-sidebar', 'collapsed'));
		await openOverview(page);
		await page.getByRole('banner').getByRole('button', { name: 'Menu', exact: true }).click();
		await expect(page.getByRole('navigation', { name: 'Main' }).getByText('Databases', { exact: true })).toBeVisible();
		await page.locator('.drawer-foot').getByRole('button', { name: 'Account menu' }).click();
		await expect(page.getByRole('group', { name: 'Theme' }).getByRole('radio', { name: 'Light' })).toBeAttached();
	});

	test('the phone drawer has a Close button that returns focus to Menu', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		const menu = page.getByRole('banner').getByRole('button', { name: 'Menu', exact: true });
		await menu.click();
		await expect(page.getByRole('button', { name: /sidebar/ })).toHaveCount(0);
		await page.getByRole('button', { name: 'Close navigation' }).click();
		await expect(menu).toHaveAttribute('aria-expanded', 'false');
		await expect(menu).toBeFocused();
	});

	test('desktop: the sidebar is there without a Menu button; the top bar has the search and the account', async ({ page }) => {
		test.skip(isPhone(page), 'wide layouts only');
		await openOverview(page);
		await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
		const bar = page.getByRole('banner');
		await expect(bar.getByRole('link', { name: 'ServerDock' })).toHaveAttribute('href', '/');
		await expect(page.getByRole('region', { name: 'Top bar' }).getByRole('button', { name: /Search or jump to/ })).toBeVisible();
		await expect(bar.getByRole('button', { name: 'Account menu' })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Menu', exact: true })).toHaveCount(0);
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
			const menu = page.getByRole('button', { name: 'Menu', exact: true });
			await expect(menu).toBeFocused();
			await page.keyboard.press('Enter');
			await expect(page.getByRole('button', { name: 'Close navigation' })).toBeFocused();
		} else {
			await expect(page.getByRole('banner').getByRole('link', { name: 'ServerDock' })).toBeFocused();
		}
		for (const name of [...PROJECTS, ...INFRA]) {
			await tab(page);
			await expect(page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name, exact: true })).toBeFocused();
		}
		await tab(page);
		await expect(page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: settingsHome(page), exact: true })).toBeFocused();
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
			const b = (await page.getByRole('button', { name: 'Menu', exact: true }).boundingBox())!;
			expect(b.width).toBeGreaterThanOrEqual(target(page));
			expect(b.height).toBeGreaterThanOrEqual(target(page));
			await page.getByRole('button', { name: 'Menu', exact: true }).click();
		}
		const row = isPhone(page) ? 44 : 36; // the sidebar's rows are 36 px with a mouse
		for (const name of ['Projects', 'ShieldDock', ...(isPhone(page) ? ['All settings'] : [])]) {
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
			if (isPhone(page)) await page.getByRole('button', { name: 'Menu', exact: true }).click();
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
			expect(prefs.bg).toBe('rgb(0, 0, 0)'); // --bg of the dark variant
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
		const link = (await page.getByRole('link', { name: 'Go to your projects' }).boundingBox())!;
		expect(link.height).toBeGreaterThanOrEqual(target(page));
		await page.unroute('**/api/v1/auth/session');
		await retry.click();
		await expect(page.getByRole('heading', { level: 1, name: 'Home' })).toBeVisible();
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
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu', exact: true }).click();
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
		for (const [path, heading, title] of [['/', 'Home', 'Home'], ['/projects', 'Your projects', 'Projects'], ['/settings', 'Settings', 'Settings'], ['/signed-out', 'Signed out', 'Signed out'], ['/no/such/page', 'Page not found', 'Page not found']]) {
			await page.goto(path);
			const h1 = page.getByRole('heading', { level: 1 });
			await expect(h1).toHaveCount(1);
			await expect(h1).toHaveText(heading);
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
			const main = document.querySelector('main')!;
			main.insertBefore(spacer, main.firstChild);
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
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu', exact: true }).click();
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
		await page.getByRole('button', { name: 'Menu', exact: true }).click();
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
		for (const part of ['general', 'source', 'resources', 'storage', 'network', 'delete']) {
			await page.goto(`${server.baseURL}/services/shop/web/settings?part=${part}`);
			await expect(page.getByRole('navigation', { name: 'Settings of web' })).toBeVisible();
			if (part === 'storage') await expect(page.getByTestId('volume-backups')).toContainText('No copy yet.');
			await page.waitForLoadState('networkidle');
			await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
			expect(await page.evaluate(() => document.documentElement.scrollWidth), part).toBeLessThanOrEqual(page.viewportSize()!.width);
		}
	});
});

const mainNav = (page: Page) => page.getByRole('navigation', { name: 'Main' });
const menuButton = (page: Page) => page.getByRole('button', { name: 'Menu', exact: true });

test.describe('sidebar, top bar and self figures (plan 0016 D3, D6, D7, D23)', () => {
	test('nav icons and the logo are hidden from the accessibility tree; every item keeps its text', async ({ page }) => {
		await openOverview(page);
		if (isPhone(page)) await menuButton(page).click();
		const svgs = page.locator('nav svg, header svg');
		expect(await svgs.count()).toBeGreaterThan(4);
		expect(await svgs.evaluateAll((els) => els.every((e) => e.getAttribute('aria-hidden') === 'true' && e.getAttribute('focusable') === 'false'))).toBe(true);
		await expect(mainNav(page).getByRole('link')).toHaveText(onHome(page));
		if (isPhone(page)) await page.locator('.drawer-foot').getByRole('button', { name: 'Account menu' }).click();
		else await page.getByRole('banner').getByRole('button', { name: 'Account menu' }).click();
		await expect(page.getByRole('button', { name: 'Sign out' })).toBeVisible();
		expect(await svgs.evaluateAll((els) => els.every((e) => e.getAttribute('aria-hidden') === 'true' && e.getAttribute('focusable') === 'false'))).toBe(true);
	});

	test('the phone menu shows below 900 px and the sidebar from 900 px up', async ({ page }) => {
		await openOverview(page);
		await page.setViewportSize({ width: 899, height: 800 });
		await expect(page.getByRole('banner')).toBeVisible();
		await expect(menuButton(page)).toBeVisible();
		await expect(mainNav(page)).toBeHidden();
		await page.setViewportSize({ width: 900, height: 800 });
		await expect(menuButton(page)).toHaveCount(0);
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
			await page.getByTestId('self-status').scrollIntoViewIfNeeded();
			await expect(page.getByTestId('self-status')).toBeInViewport(); // at the end of the page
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
		// The longest list is the one of Settings.
		await page.goto('/settings');
		for (const name of onHome(page)) {
			await mainNav(page).getByRole('link', { name, exact: true }).focus();
			await expect(mainNav(page).getByRole('link', { name, exact: true })).toBeInViewport();
		}
		await expectNoAxeViolations(page, 'sidebar at 1000 x 400');
	});

	test('keyboard walk, wide: skip link, the brand, the sidebar, the top bar, then main; the account menu by keyboard', async ({ page }) => {
		test.skip(isPhone(page), 'the sidebar layout');
		await openOverview(page);
		await tab(page);
		await expect(page.getByRole('link', { name: 'Skip to main content' })).toBeFocused();
		await tab(page);
		await expect(page.getByRole('banner').getByRole('link', { name: 'ServerDock' })).toBeFocused();
		for (const name of onHome(page)) {
			await tab(page);
			await expect(mainNav(page).getByRole('link', { name, exact: true })).toBeFocused();
		}
		// The groups of Settings are buttons after its home.
		for (const name of ['Account', 'Server', 'Apps and builds', 'Maintenance']) {
			await tab(page);
			await expect(page.getByRole('button', { name, exact: true })).toBeFocused();
		}
		// At the bottom: Guides, Support, the account and the close button.
		for (const name of [/^Guides/, /^Support/]) {
			await tab(page);
			await expect(page.getByRole('banner').getByRole('link', { name })).toBeFocused();
		}
		for (const name of ['Account menu', 'Close sidebar']) {
			await tab(page);
			await expect(page.getByRole('button', { name, exact: name !== 'Account menu' })).toBeFocused(); // that one's name has the username after it
		}
		// Then the bar above the page: search and the notices.
		for (const name of [/^Search or jump to/, /^Notices/]) {
			await tab(page);
			await expect(page.getByRole('region', { name: 'Top bar' }).getByRole('button', { name })).toBeFocused();
		}
		await tab(page);
		expect(await page.evaluate(() => !!document.activeElement?.closest('main'))).toBe(true); // out of the shell, into the page
		await walkAccountMenu(page);
	});

	test('the phone menu: opening moves focus to Close; closed links are not focusable; the keyboard walk and Escape', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		const button = menuButton(page);
		await expect(button).not.toHaveAttribute('aria-label', /.+/); // the visible text is the name
		await expect(mainNav(page)).toBeHidden(); // display:none: not in the accessibility tree
		await expect(page.getByRole('link', { name: 'Databases' })).toHaveCount(0);
		await tab(page); // skip link
		await tab(page);
		await expect(button).toBeFocused();
		await page.keyboard.press('Enter');
		await expect(button).toHaveAttribute('aria-expanded', 'true');
		await expect(page.getByRole('button', { name: 'Close navigation' })).toBeFocused(); // the sheet takes the focus
		for (const name of onHome(page)) {
			await tab(page);
			await expect(mainNav(page).getByRole('link', { name, exact: true })).toBeFocused();
		}
		await page.keyboard.press('Escape');
		await expect(button).toBeFocused();
		await expect(button).toHaveAttribute('aria-expanded', 'false');
		await expect(mainNav(page)).toBeHidden();
		await walkAccountMenu(page);
	});

	test('the phone menu closes on a route change, and the top bar has no heading', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await openOverview(page);
		expect(await page.getByRole('banner').getByRole('heading').count()).toBe(0);
		await menuButton(page).click();
		await mainNav(page).getByRole('link', { name: 'Settings' }).click();
		await expect(page).toHaveURL(/\/settings$/);
		await expect(menuButton(page)).toHaveAttribute('aria-expanded', 'false');
		await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
	});

	test('the phone menu is usable at a short viewport: every item reachable, and the figures at the end', async ({ page }) => {
		test.skip(!isPhone(page), 'phone layouts only');
		await page.setViewportSize({ width: 640, height: 300 }); // the 200 % zoom window, shorter
		await openOverview(page);
		await menuButton(page).click();
		await mainNav(page).getByRole('link', { name: 'Housekeeping' }).focus();
		await expect(mainNav(page).getByRole('link', { name: 'Housekeeping' })).toBeInViewport();
		await page.getByTestId('self-status').scrollIntoViewIfNeeded();
		await expect(page.getByTestId('self-status')).toBeInViewport();
		await expectNoAxeViolations(page, 'phone menu at a short viewport');
		await page.keyboard.press('Escape');
		await expect(mainNav(page)).toBeHidden();
	});
});

test.describe('phone menu placement and dialogs (plan 0016 review fixes)', () => {
	test('scrolled down, opening Menu shows the panel from its top', async ({ page }) => {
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
		await expect(mainNav(page).getByRole('link', { name: 'Projects' })).toBeInViewport();
		await expect(page.getByRole('button', { name: 'Close navigation' })).toBeFocused();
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
		await expect(menuButton(page)).toHaveCount(0); // the wide layout has really applied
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
		const current = mainNav(page).getByRole('link', { name: 'Projects' });
		expect(await current.evaluate((e) => getComputedStyle(e).outlineStyle)).toBe('solid');
		expect(parseFloat(await current.evaluate((e) => getComputedStyle(e).outlineWidth))).toBeGreaterThanOrEqual(2);
		await mainNav(page).getByRole('link', { name: 'Databases' }).focus();
		await page.keyboard.press('Shift+Tab');
		await page.keyboard.press('Tab');
		expect(parseFloat(await mainNav(page).getByRole('link', { name: 'Databases' }).evaluate((e) => getComputedStyle(e).outlineWidth))).toBeGreaterThanOrEqual(3);
	});

	test('dark: the page, the sidebar and the primary button use the dark tokens', async ({ page }, info) => {
		test.skip(info.project.name !== 'dark', 'dark project only');
		await openOverview(page);
		const c = await page.evaluate(() => {
			const bg = (e: Element) => getComputedStyle(e).backgroundColor;
			return { body: bg(document.body), nav: bg(document.querySelector('nav[aria-label="Main"]')!.parentElement!), primary: bg(document.querySelector('main .primary')!), primaryText: getComputedStyle(document.querySelector('main .primary')!).color };
		});
		expect(c.body).toBe('rgb(0, 0, 0)');
		expect(c.nav).toBe('rgba(0, 0, 0, 0)'); // the sidebar stands on the page's own background
		expect(c.primary).toBe('rgb(250, 250, 250)'); // the near-white primary button, #FAFAFA
		expect(c.primaryText).toBe('rgb(9, 9, 11)'); // --on-accent #09090B
	});
});
