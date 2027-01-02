import AxeBuilder from '@axe-core/playwright';
import { expect, test as base, type Locator, type Page } from '@playwright/test';
import { isDockerServer, signInWithRecoveryCode, binaryVersion, startServer, totp, type Admin, type TestServer } from './server';

/** The panel's one phone breakpoint (plan 0016 D6, R10): below 900 CSS px the top bar and Menu replace the sidebar. */
export const PHONE_BELOW = 900;
export const isPhone = (page: Page) => (page.viewportSize()?.width ?? 1280) < PHONE_BELOW;
/** The least height of a control: 44 px on phones and touch, 36 px with a mouse on a desktop (app.css, --target). */
export const target = (page: Page) => (isPhone(page) ? 44 : 36);

/**
 * What ServerDock itself shows for its own RAM and CPU once a poll worked: a real figure where /proc/self/status
 * exists (Linux, CI), "RAM ◌ unknown" where it does not (a macOS dev run; plan 0016 D8). The server runs on the
 * same host as the tests, so the host decides.
 */
export const OWN_FIGURES = process.platform === 'linux' ? /\d+ MB RAM/ : /RAM ◌ unknown · /;
/** The self figures after a failed or paused poll: only "unknown", no RAM or CPU. */
export const OWN_FIGURES_UNKNOWN = /^ServerDock itself\s*◌ unknown$/;

/**
 * The home page (Projects) has loaded: its figures are there. Needs attention and Getting started are on it; the
 * server's rings, facts, busiest services and recent activity are on Infrastructure > Monitoring.
 */
export const homeLoaded = (page: Page) => expect(page.locator('ul [data-fact="services"]')).toBeVisible();

/** Redeploy of an app's page is behind its "⋯" button: opens it and gives the entry. */
export async function inAppMenu(page: Page, name: 'Redeploy' | 'Refresh' | 'Restart' | 'Stop') {
	await page.getByRole('button', { name: /^More for / }).click();
	return page.locator('.more-menu').getByRole('button', { name, exact: true });
}

/** Refresh of an app's page: behind the "⋯", and beside it while something on the page could not be read. */
export async function refreshApp(page: Page) {
	await expect(page.getByRole('button', { name: /^More for / })).toBeVisible();
	const beside = page.getByRole('button', { name: 'Refresh', exact: true });
	await ((await beside.isVisible()) ? beside : await inAppMenu(page, 'Refresh')).click();
}

/** One of the settings listed beside an app's General page; a phone has them behind one button above it. */
export async function openPart(page: Page, service: string, part: string) {
	if (narrow(page)) await page.getByRole('button', { name: 'Jump to a setting' }).click();
	const list = narrow(page) ? page.getByRole('list', { name: 'Jump to a setting' }) : page.getByRole('navigation', { name: `Settings of ${service}` });
	await list.getByRole('link', { name: part, exact: true }).click();
}

/** A phone and a narrow window: the areas, and the account with them, are behind "Menu". */
export const narrow = (page: Page) => (page.viewportSize()?.width ?? 1280) < 900;

/** Restart and Stop of an app are beside Deploy on a wide screen, and in the "⋯" on a phone. */
export async function appAction(page: Page, name: 'Restart' | 'Stop') {
	return narrow(page) ? inAppMenu(page, name) : page.getByRole('button', { name, exact: true });
}

/** A button of a list's row: in the row on a wide screen; on a phone, with two or more, in the row's "⋯" (lib/Line.svelte). `opener` is what has the focus again afterwards. */
export function rowButton(page: Page, wide: Locator, whom: string, item: string) {
	if (!narrow(page)) return { opener: wide, press: () => wide.click() };
	const opener = page.getByRole('button', { name: `Actions for ${whom}`, exact: true });
	const press = async () => {
		await opener.click();
		await page.getByRole('list', { name: `Actions for ${whom}` }).getByRole('button', { name: item, exact: true }).click();
	};
	return { opener, press };
}

/** Opens the account menu: at the end of the top bar, on a phone at the end of the menu. Returns what holds it. */
export async function openAccount(page: Page) {
	if (narrow(page)) await page.getByRole('banner').getByRole('button', { name: 'Menu', exact: true }).click();
	const at = narrow(page) ? page.locator('.drawer-foot') : page.getByRole('banner');
	await at.getByRole('button', { name: 'Account menu' }).click();
	return at;
}

/** Signs out as a person does. */
export async function signOut(page: Page) {
	const at = await openAccount(page);
	await at.getByRole('button', { name: 'Sign out' }).click();
}

/** The variables of a service are one text, NAME=value on each line (Service > Environment and New service). */
export const envBox = (page: Page) => page.getByRole('textbox', { name: /^Environment variables of / });
/** The lock beside a line of that text: pressed when the variable is a secret. */
export const secretLock = (page: Page, name: string) => page.getByRole('button', { name: `Secret: ${name}`, exact: true });
/** What stands in that text for the value of a saved secret. */
export const KEPT = '••••••••';

export const AXE_TAGS = ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa', 'best-practice'];

/** Zero axe violations under the A5 tags, with a readable failure message. */
export async function expectNoAxeViolations(page: Page, what: string) {
	// Audited from the top of the page: a control that a test scrolled half under the sticky phone top bar is "partially
	// obscured" by the bar's Menu button, and where that happens depends on the system font. Nothing is hidden by this:
	// every rule still runs on the whole page.
	// In a dialog on a phone the pinned button bar can cover a part of a field in the same way, so a dialog is audited from
	// its end, where the bar lies in its own place.
	// What just opened (a terminal, say) can still scroll itself into view: go to the top until the page stays there.
	await page.evaluate(async () => {
		for (let i = 0; i < 10; i++) {
			window.scrollTo(0, 0);
			await new Promise((r) => setTimeout(r, 50));
			if (window.scrollY === 0) break;
		}
		for (const d of document.querySelectorAll('dialog[open]')) d.scrollTo(0, d.scrollHeight);
	});
	const { violations } = await new AxeBuilder({ page }).withTags(AXE_TAGS).analyze();
	const summary = violations.map((v) => `${v.id} (${v.impact}): ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`);
	expect(summary, `axe violations on ${what}`).toEqual([]);
}

// Every test also fails on a CSP violation, a page error or a console error.
type Fixtures = { problems: string[]; server: TestServer; admin: Admin; allow5xx: () => void; quietMaintenance: void; quietSetup: void; quietVersions: void };

/** The M7b answer with nothing to say (passphrase set, an archive, no update): the default of every test. */
export const QUIET_MAINTENANCE = {
	backup: { passphrase_set: true, daily_on: true, local_only: true, directory: '/var/lib/serverdock/backups/state', archives: [], stale: false },
	// The running version, as the status in the footer says it: another one there means "read again" to the page.
	update: { current: binaryVersion(), check_on: true, newer: false, stale_file: false, releases_url: 'https://github.com/Docker-Hunterpedia/serverdock/releases', self_update: false },
	attention: []
};
/** The services.versions answer with nothing on the server (plan 0019): the default of every test, because a server without Docker answers 503. */
export const QUIET_VERSIONS = { service: '', keep_versions: 10, note: 'Sizes include layers shared with other images, so deleting frees at most this much.', total_bytes: 0, versions: [] };
/** Lets a test reach the real system.maintenance again (the Backups and updates tests). */
export const realMaintenance = (page: Page) => page.unroute('**/api/v1/actions/system.maintenance');

// `server` is a fresh binary with nothing set up (state-changing tests own one, so
// back-off counters and the one-time setup token are never shared); `admin` has also
// done the first run. Use them with an empty storageState.
const allowed = { value: false };
const stopping = { value: false };
export const test = base.extend<Fixtures>({
	server: async ({}, use) => {
		const server = await startServer();
		await use(server);
		// The page is still open here (Playwright closes it after this fixture), and its polls still run: from now on a
		// failed request or a 502 from the proxy in front of a server that is shutting down is teardown, not the test.
		stopping.value = true;
		await server.stop();
	},
	admin: async ({ server }, use) => {
		await use(await server.firstRun());
	},
	allow5xx: async ({}, use) => {
		// A test that provokes a server error on purpose calls this first.
		await use(() => (allowed.value = true));
	},
	// A fresh test server has no backup passphrase, so the Overview would always list "No state backup exists"
	// (plan 0010). Every test sees a quiet answer instead; e2e/maintenance.spec.ts asks the real server or mocks its own.
	quietMaintenance: [
		async ({ page }, use) => {
			await page.route('**/api/v1/actions/system.maintenance', (route) =>
				route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: QUIET_MAINTENANCE }) })
			);
			await use();
		},
		{ auto: true }
	],
	// The Overview's Getting started card (plan 0020 D8) reads overview.setup. Every test sees it hidden so no extra card or
	// link appears; e2e/overview.spec.ts and the Settings tests mock their own, and a later page.route wins.
	quietSetup: [
		async ({ page }, use) => {
			await page.route('**/api/v1/actions/overview.setup', (route) =>
				route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { hidden: true, steps: [] } }) })
			);
			await use();
		},
		{ auto: true }
	],
	// The service page's Kept versions card reads services.versions when it opens (plan 0019). A fresh test server has no
	// Docker images, so every test sees an empty list; e2e/versions-disk.spec.ts mocks its own.
	quietVersions: [
		async ({ page }, use) => {
			await page.route('**/api/v1/actions/services.versions', (route) =>
				route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: QUIET_VERSIONS }) })
			);
			await use();
		},
		{ auto: true }
	],
	problems: [
		async ({ page }, use) => {
			const problems: string[] = [];
			allowed.value = false;
			stopping.value = false;
			// What failed to load among the app's own files: not a problem by itself (a navigation aborts requests),
			// but when a console error like "Unable to preload CSS" does fail the test, it names its cause.
			const assetTrouble: string[] = [];
			page.on('requestfailed', (r) => {
				if (new URL(r.url()).pathname.startsWith('/_app/')) assetTrouble.push(`${r.url()} failed: ${r.failure()?.errorText}`);
			});
			page.on('response', (r) => {
				if (stopping.value) return;
				if (new URL(r.url()).pathname.startsWith('/_app/') && (r.status() < 200 || r.status() > 299)) assetTrouble.push(`${r.url()} answered ${r.status()}`);
				// The Overview asks system.exposure on every load; a server started without Docker answers 503 by design and the page says it could not check.
				if (r.status() >= 500 && r.url().includes('/api/v1/') && !(r.url().endsWith('/actions/system.exposure') && !isDockerServer(r.url()))) problems.push(`API ${r.status()} on ${new URL(r.url()).pathname} (call allow5xx() if the test provokes it)`);
			});
			await page.addInitScript(() => {
				addEventListener('securitypolicyviolation', (e) => {
					console.error('CSP violation: ' + e.violatedDirective + ' ' + e.blockedURI);
				});
			});
			// WebKit reports a fetch that a navigation cancels as a page error ("TypeError: Load failed", or
			// "<url> due to access control checks."), even though the app catches the rejection. Such a line is not a
			// problem in the 3 s after a main-frame navigation began (a test's page.goto while the old page still asks
			// the API); any other page error, or the same line at another time, still fails the test.
			let lastNav = 0;
			page.on('request', (r) => {
				if (r.isNavigationRequest() && r.frame() === page.mainFrame()) lastNav = Date.now();
			});
			const cancelledByNavigation = (msg: string) =>
				Date.now() - lastNav < 3000 && (msg === 'TypeError: Load failed' || msg === 'Load failed' || / due to access control checks\.$/.test(msg));
			// The same for an app file it was still loading ahead. WebKit can say so before the request itself is reported,
			// so it is judged at the end: a problem once any app file failed for another reason or was answered with an error.
			const cancelledFile = (msg: string) => Date.now() - lastNav < 3000 && /^((Type)?Error: )?(Unable to preload CSS for |Importing a module script failed\.$)/.test(msg);
			const fileErrors: string[] = [];
			page.on('pageerror', (e) => {
				if (stopping.value || cancelledByNavigation(e.message)) return;
				(cancelledFile(e.message) ? fileErrors : problems).push('pageerror: ' + e.message);
			});
			page.on('console', (m) => {
				if (m.type() !== 'error' || stopping.value) return;
				// The browser itself logs every 4xx/5xx answer of an API call; tests that
				// provoke one on purpose assert the screen, not this line.
				if (m.text().startsWith('Failed to load resource') && m.location().url.includes('/api/v1/')) return;
				(cancelledFile(m.text()) ? fileErrors : problems).push('console: ' + m.text() + (m.location().url ? ` (at ${m.location().url})` : ''));
			});
			await use(problems);
			if (assetTrouble.some((a) => !a.endsWith('failed: Load request cancelled'))) problems.push(...fileErrors);
			if (problems.length && assetTrouble.length) problems.push('app files that failed or answered non-2xx: ' + assetTrouble.join('; '));
			if (allowed.value) problems.splice(0, problems.length, ...problems.filter((p) => !p.startsWith('API 5')));
			expect(problems, 'CSP violations, page errors or console errors').toEqual([]);
		},
		{ auto: true }
	]
});
export { expect };

// Seen in Playwright's macOS WebKit (not verified in Safari itself): Safari on macOS skips links and buttons when tabbing unless Option is held; Playwright's macOS
// WebKit follows that. Linux WebKit (CI) and every other browser tab through them, so only
// webkit-on-darwin presses Alt+Tab, which walks the same order. Use this for Tab-order tests.
/** A confirmation with a text field opens on Cancel, or on its heading (at the top) when it is taller than the screen. */
export async function expectDialogStart(dialog: Locator) {
	await expect(dialog).toBeVisible();
	// The confirm and form dialogs have a focusable heading for this.
	const tall = await dialog.evaluate((e) => !!e.querySelector('h2[tabindex="-1"]') && e.scrollHeight > e.clientHeight);
	await expect(tall ? dialog.getByRole('heading') : dialog.getByRole('button', { name: 'Cancel' })).toBeFocused();
	if (tall) expect(await dialog.evaluate((e) => e.scrollTop), 'the dialog opens at its top').toBe(0);
	return tall;
}
export const tab = (page: Page) =>
	page.keyboard.press(process.platform === 'darwin' && page.context().browser()?.browserType().name() === 'webkit' ? 'Alt+Tab' : 'Tab');

/** Counts the requests a page sends to /api/ from now on (the no-requests-while-idle tests). */
export function countApiRequests(page: Page) {
	const seen: string[] = [];
	page.on('request', (r) => {
		if (r.url().includes('/api/')) seen.push(new URL(r.url()).pathname);
	});
	return { seen, reset: () => seen.splice(0, seen.length) };
}

/**
 * Signs the page in to an own server (state-changing and seeded tests) with the
 * admin's recovery code number `n` (each code works once; there are 10). Use the
 * server's absolute URL afterwards: page.goto(`${server.baseURL}/services`).
 */
export async function signIn(page: Page, server: TestServer, admin: Admin, n = 0) {
	const state = await signInWithRecoveryCode(server, admin.recoveryCodes[n]);
	await page.context().addCookies(state.cookies);
}

/**
 * A deploy (or restart, or delete) queued in the same second the account was created
 * fails closed ("the password or authenticator changed after this job was queued":
 * internal/auth/jobactor.go). Call this after firstRun() in any test that queues a job.
 */
export const letTheAccountAge = () => new Promise((r) => setTimeout(r, 1500));

/** Makes the next step-up-protected action ask for a fresh code (the 5-minute window ends now). */
export const expireStepUp = (server: TestServer) => server.sql('UPDATE sessions SET mfa_fresh_until = 1');

/** The first code a step-up dialog accepts after the sign-in (one step ahead of any code already used). */
export const nextCode = (admin: Admin) => totp(admin.secret, Date.now() + 30_000);

/**
 * Calls an action as the signed-in page (cookies, CSRF and Origin like the SPA). For the
 * setup of tests that deploy for real: the page then shows what the API made.
 */
export async function callAction<T = unknown>(page: Page, server: TestServer, name: string, input: object = {}, confirm?: string): Promise<T> {
	const session = await page.request.get(`${server.baseURL}/api/v1/auth/session`);
	const { csrf } = (await session.json()) as { csrf: string };
	const res = await page.request.post(`${server.baseURL}/api/v1/actions/${name}`, {
		data: input,
		headers: { 'X-SD-CSRF': csrf, Origin: server.baseURL, ...(confirm ? { 'SD-Confirm': confirm } : {}) }
	});
	if (!res.ok()) throw new Error(`${name} ${res.status()}: ${await res.text()}`);
	return ((await res.json()) as { data: T }).data;
}

/** Waits until a deploy of a real service reached the status (it fails fast, with the reason, on a failed deploy). */
export async function waitForDeploy(server: TestServer, ref: string, number: number, status = 'succeeded', timeout = 180_000) {
	const [project, name] = ref.split('/');
	await expect
		.poll(
			() => {
				const r = server.query<{ status: string; reason: string | null }>(
					`SELECT d.status, d.reason FROM deploys d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ? AND d.number = ?`,
					project,
					name,
					number
				)[0];
				return r ? (r.status === 'failed' && status !== 'failed' ? `failed: ${r.reason}` : r.status) : 'no such deploy';
			},
			{ timeout, message: `deploy #${number} of ${ref}` }
		)
		.toBe(status);
}

/** Tab until the element is the active one (up to 60 presses), with the webkit-on-macOS Alt+Tab workaround. */
export async function tabToElement(page: Page, target: ReturnType<Page['locator']>, what: string) {
	for (let i = 0; i < 60; i++) {
		if (await target.evaluate((el) => el === document.activeElement).catch(() => false)) return;
		await tab(page);
	}
	throw new Error(`Tab never reached ${what}`);
}

export const CUE = 'Scroll sideways for more columns';

/**
 * A table box that scrolls: force a width no content area can hold (set through the CSSOM, which the CSP allows), then
 * check the cue shows and names the group, Tab reaches the group, and ArrowRight scrolls it sideways.
 */
export async function expectKeyboardScrollableTable(page: Page, group: ReturnType<Page['locator']>, what: string) {
	await group.evaluate((w) => {
		(w.querySelector('table') as HTMLElement).style.minWidth = '1400px';
	});
	await expect(group.locator('xpath=preceding-sibling::p[1]'), `${what}: the cue shows while the table overflows`).toBeVisible();
	await expect(group).toHaveAccessibleDescription(CUE);
	await tabToElement(page, group, what);
	// Scrolling is animated, and Playwright's WebKit drops the first arrow key after a focus change (seen there, unverified in
	// Safari): press until it moves.
	await expect
		.poll(
			async () => {
				await page.keyboard.press('ArrowRight');
				return group.evaluate((w) => w.scrollLeft);
			},
			{ message: `${what}: ArrowRight scrolls the box`, intervals: [300, 300, 500, 500, 1000] }
		)
		.toBeGreaterThan(0);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
}

/** A Settings section page names where you are: the breadcrumb ending at `name` on wide screens, the Back to Settings link and the section name on a phone. */
export async function expectSettingsCrumb(page: Page, name: string) {
	if (isPhone(page)) {
		await expect(page.getByRole('link', { name: 'Back to Settings' })).toBeVisible();
		await expect(page.locator('.pname')).toHaveText(name);
	} else {
		await expect(page.getByRole('navigation', { name: 'Breadcrumb' }).getByText(name, { exact: true })).toHaveAttribute('aria-current', 'page');
	}
}
