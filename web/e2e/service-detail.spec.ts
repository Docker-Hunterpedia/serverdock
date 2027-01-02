import type { Page, Route } from '@playwright/test';
import { countApiRequests, expect, expectNoAxeViolations, expireStepUp, isPhone, signIn, tab, test, target, expectDialogStart, inAppMenu, appAction, narrow } from './fixtures';
import { deployFixture, mockAction, mockActionError, mockServiceDetail, seedHistory, seedService, serviceFixture } from './seed';

// Plan 0004 step 13: the service detail page, its Deploys and Settings sub-pages and
// their dialogs. The implementer's smoke tests; the tester extends them to every
// listed screen state in all 8 projects.
test.use({ storageState: { cookies: [], origins: [] } });

const dialog = (page: Page, name: string | RegExp) => page.getByRole('dialog', { name });
/** The tabs of a service, and the pages of those that have more than one (Settings lists its own beside the page). */
const MAIN = ['General', 'Domains', 'Deploys', 'Builds', 'Logs', 'Monitoring', 'Environment', 'Protection', 'Jobs'];

/** Opens a service's page; `sub` is "" (Deploys) or "/settings". */
async function open(page: Page, baseURL: string, ref: string, sub = '') {
	await page.goto(`${baseURL}/services/${ref}${sub}`);
	await expect(page.getByRole('heading', { level: 1 })).toContainText(ref.split('/')[1]);
}

test.describe('Service detail: seeded history', () => {
	test('the section tabs are links in a navigation, not tab roles; the heading outline is h1 then the h2 cards', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		const nav = page.getByRole('navigation', { name: 'Service sections' });
		await expect(nav.getByRole('link')).toHaveText(MAIN);
		// Where this is: the crumbs on a phone, the path under the top bar on a wide screen.
		if (isPhone(page)) {
			const crumbs = page.getByRole('navigation', { name: 'Breadcrumb' });
			await expect(crumbs.getByRole('listitem')).toHaveText(['Projects', 'shop', 'api']);
			await expect(crumbs.locator('[aria-current="page"]')).toHaveText('api');
		} else {
			const path = page.getByRole('navigation', { name: 'Where you are' });
			await expect(path.getByRole('button', { name: 'Project shop' })).toBeVisible();
			await expect(path.getByRole('link', { name: 'api', exact: true })).toHaveAttribute('href', '/services/shop/api');
		}
		await expect(page.getByRole('tab')).toHaveCount(0);
		await expect(page.getByRole('tablist')).toHaveCount(0);
		await expect(nav.locator('[aria-current]')).toHaveCount(1);
		await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
		// What runs, then what is set up (plan 0051 D4).
		await expect(page.getByRole('heading', { level: 2 })).toContainText(['Live version', 'Who can reach this app', 'Traffic', 'Container', 'Image updates', 'Usage', 'Image repository', 'Domains', 'Public port', 'Service settings', 'Schedules', 'Danger zone']);
		// Each tab is a page of its own, marked while it is open.
		for (const tab of ['Deploys', 'Builds', 'Domains']) {
			await nav.getByRole('link', { name: tab, exact: true }).click();
			await expect(nav.getByRole('link', { name: tab, exact: true })).toHaveAttribute('aria-current', 'page');
		}
		await nav.getByRole('link', { name: 'General', exact: true }).click();
		await expect(page.getByRole('navigation', { name: 'Settings of api' }).getByRole('link')).toHaveText(['Source and updates', 'Networking', 'Deploy', 'Resources and copies', 'Volumes and backups', 'Schedules', 'Danger zone']);
		// A phone has Terminal in the "⋯".
		if (narrow(page)) await page.getByRole('button', { name: /^More for / }).click();
		await expect(page.getByRole('link', { name: 'Terminal', exact: true })).toHaveAttribute('href', '/services/shop/api/terminal');
		if (narrow(page)) await page.keyboard.press('Escape');
		await page.getByRole('button', { name: 'More for shop/api' }).click();
		for (const [name, href] of [['Jobs and commands', '/services/shop/api/jobs'], ['Move to another server', '/services/shop/api/move'], ['Delete service', '/services/shop/api#part-delete']]) await expect(page.locator('.more-menu').getByRole('link', { name })).toHaveAttribute('href', href);
	});

	test('a focused tab and its outline lie fully inside the tab strip (R7); the current tab keeps its underline in forced colours', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		const nav = page.getByRole('navigation', { name: 'Service sections' });
		for (const name of MAIN) {
			const link = nav.getByRole('link', { name, exact: true });
			// Focusing a tab brings it fully into the strip (WebKit on macOS does not tab to links, so focus() is used).
			await link.focus();
			await expect(link).toBeFocused();
			const measure = () =>
				link.evaluate((a) => {
					const cs = getComputedStyle(a);
					const reach = parseFloat(cs.outlineWidth) + parseFloat(cs.outlineOffset);
					const box = a.getBoundingClientRect();
					const strip = a.closest('nav')!.getBoundingClientRect();
					return { top: box.top - reach - strip.top, bottom: strip.bottom - (box.bottom + reach), left: box.left - reach - strip.left, right: strip.right - (box.right + reach), height: box.height };
				});
			await expect.poll(async () => Math.min(...Object.values(await measure()).slice(0, 4)), { message: `${name}: the outline lies inside the tab strip` }).toBeGreaterThanOrEqual(0);
			const r = await measure();
			expect(r.height, `${name}: 44 px target`).toBeGreaterThanOrEqual(target(page));
		}
		const cur = nav.getByRole('link', { name: 'Deploys', exact: true });
		const line = await cur.evaluate((a) => {
			const cs = getComputedStyle(a);
			return { width: parseFloat(cs.borderBottomWidth), color: cs.borderBottomColor, bg: getComputedStyle(document.body).backgroundColor, forced: matchMedia('(forced-colors: active)').matches };
		});
		expect(line.width).toBeGreaterThanOrEqual(1);
		expect(line.color).not.toBe('rgba(0, 0, 0, 0)');
		if (line.forced) expect(line.color, 'the underline is not the canvas colour').not.toBe(line.bg);
	});

	test('shows the header, the three cards, the sub-navigation and every result kind', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		const h1 = page.getByRole('heading', { level: 1 });
		await expect(h1).toContainText('api');
		await expect(h1).toContainText('Unknown'); // no Docker socket: the state is unknown, said in words
		for (const b of ['Deploy', 'Refresh']) await expect(page.getByRole('button', { name: b, exact: true })).toBeVisible();
		await expect(await appAction(page, 'Restart')).toBeVisible();
		if (narrow(page)) await page.keyboard.press('Escape');
		await expect(await inAppMenu(page, 'Redeploy')).toBeVisible();
		await page.keyboard.press('Escape');
		await expect(page.getByTestId('card-running')).toContainText('#8');
		await expect(page.getByTestId('card-traffic')).toContainText(':8081');
		await expect(page.getByTestId('card-traffic')).toContainText('same address as the panel');
		await expect(page.getByTestId('card-strategy')).toContainText('Blue-green');
		const nav = page.getByRole('navigation', { name: 'Service sections' });
		await expect(nav.getByRole('link', { name: 'General' })).toHaveAttribute('aria-current', 'page');
		await expect(nav.getByRole('link', { name: 'Settings' })).toHaveCount(0);
		await nav.getByRole('link', { name: 'Deploys' }).click();
		const row = (n: number) => page.locator(`[data-row="${n}"]:visible`);
		await expect(row(1)).toContainText('○ Replaced');
		await expect(row(2)).toContainText('Failed · app safe');
		await expect(row(2).locator('[data-icon="error"]')).toHaveCount(1);
		await expect(row(3)).toContainText('Failed · app not safe');
		await expect(row(3).locator('[data-icon="error"]')).toHaveCount(1);
		await expect(row(4)).toContainText('◌ Interrupted');
		await expect(row(5)).toContainText('⊘ Cancelled');
		await expect(row(6)).toContainText('⊘ Superseded by #7');
		await expect(row(7)).toContainText('○ Replaced');
		await expect(row(8)).toContainText('● Live');
		await expect(row(9)).toContainText('○ Queued');
		await expect(row(7)).toContainText('a deleted token');
		await expect(row(8)).toContainText('ServerDock itself');
		await expect(row(1)).toContainText('2026-11-11 09:00 UTC');
		// Roll back only where a deploy was once live and is not live now.
		for (const n of [1, 7]) await expect(row(n).getByRole('button', { name: `Roll back to #${n}` })).toBeVisible();
		for (const n of [2, 3, 4, 5, 6, 8, 9]) await expect(row(n).getByRole('button', { name: /Roll back/ })).toHaveCount(0);
		await expect(row(8).getByRole('link', { name: 'Details of deploy #8' })).toHaveAttribute('href', /\/services\/shop\/api\/deploys\/8$/);
		if (isPhone(page)) await expect(page.locator('table:visible')).toHaveCount(0);
		else await expect(page.getByRole('table', { name: /Deploys of shop\/api/ })).toBeVisible();
		await expectNoAxeViolations(page, 'service detail, history');
	});

	test('loads on navigation only, asks again on Refresh, and sends nothing while idle', async ({ page, server, admin }) => {
		// Nothing queued or running: work like that would be followed.
		seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true }] });
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		await expect(page.locator('[data-row="1"]:visible')).toBeVisible();
		// The kept versions are asked for on load, and can be the last to arrive.
		await expect(page.getByTestId('kv-summary')).toBeVisible();
		const reqs = countApiRequests(page);
		await page.waitForTimeout(3000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
		await page.getByRole('button', { name: 'Refresh', exact: true }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated.' })).toBeVisible();
		expect(reqs.seen.filter((p) => p.endsWith('/actions/services.get')).length).toBe(1);
		expect(reqs.seen.filter((p) => p.endsWith('/actions/deploys.list')).length).toBe(1);
	});

	test('who of another project reaches the app is said as what the settings say', async ({ page, server, admin }) => {
		seedHistory(server);
		await mockAction(page, 'projects.networks', { project: 'shop', server: '', preview: false, preset: 'open', services: [{ name: 'api', kind: 'app', port: 8080, no_internet: false, internet: 'yes', pending: false, public: [], warnings: [] }], networks: [], elsewhere: [{ project: 'blog', service: 'site' }] });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/shop/api`);
		await expect(page.getByTestId('card-reach')).toContainText('None by the settings.');
	});

	test('the page reflows: no horizontal scrolling on Deploys or Settings, and the 44 px targets hold', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		for (const sub of ['', '/deploys', '/settings', ...['source', 'resources', 'storage', 'network', 'delete'].map((p) => `/settings?part=${p}`)]) {
			await open(page, server.baseURL, 'shop/api', sub);
			await expect(page.getByRole('navigation', { name: 'Service sections' })).toBeVisible();
			const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
			expect(over, `horizontal overflow on ${sub || 'General'}`).toBeLessThanOrEqual(0);
			const small = await page.evaluate(() =>
				[...document.querySelectorAll<HTMLElement>('main button, main a[href], nav[aria-label="Service sections"] a')]
					.filter((e) => e.getBoundingClientRect().width > 0 && !e.closest('p, li > p, .hint, .note') )
					.filter((e) => e.getBoundingClientRect().height < parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--target')) * 16 - 0.5)
					.map((e) => `${e.tagName} ${e.textContent?.trim().slice(0, 30)} ${Math.round(e.getBoundingClientRect().height)}`)
			);
			expect(small, `targets under 44 px on ${sub || 'General'}`).toEqual([]);
		}
	});

	test('the Deploys list never scrolls sideways from 900 px up: the table where it fits (always from 1440 px, the website capture), else the cards, actions fully shown', async ({ page, server, admin }) => {
		test.skip(isPhone(page), 'phones always show the cards');
		seedHistory(server);
		await signIn(page, server, admin);
		const table = page.getByRole('table', { name: /Deploys of shop\/api/ });
		const cards = page.getByRole('list', { name: /Deploys of shop\/api/ });
		for (const width of [900, 1024, 1040, 1280, 1440, 1600]) {
			await page.setViewportSize({ width, height: 900 });
			await open(page, server.baseURL, 'shop/api', '/deploys');
			await expect(page.locator('[data-row="8"]:visible')).toBeVisible();
			// the table's fit is measured after the fonts load, then the layout settles
			await page.evaluate(() => document.fonts.ready.then(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))));
			// exactly one of the two is shown (and exposed), never both, never neither
			const shown = (await table.isVisible()) ? table : cards;
			// Whether the table fits between 900 and 1440 px depends on the system font (the side nav takes 15rem and the Linux CI
			// fonts are wider than a Mac's: at 1040 px it shows the cards there). The capture is 1440 px, 1142 px of content for a 658 px table.
			if (width >= 1440) await expect(table, `the table is shown at ${width} px`).toBeVisible();
			await expect(shown === table ? cards : table).toBeHidden();
			await expect(page.getByRole(shown === table ? 'list' : 'table', { name: /Deploys of shop\/api/ })).toHaveCount(0);
			const m = await shown.evaluate((el) => {
				const box = (el.tagName === 'TABLE' ? el.parentElement : el) as HTMLElement;
				const b = box.getBoundingClientRect();
				const cut = [...el.querySelectorAll<HTMLElement>('a, button')]
					.filter((e) => {
						const r = e.getBoundingClientRect();
						return r.left < b.left - 0.5 || r.right > b.right + 0.5;
					})
					.map((e) => e.textContent?.trim());
				const code = el.querySelector<HTMLElement>('[data-row="1"] code') as HTMLElement;
				const cs = getComputedStyle(code);
				const lh = parseFloat(cs.lineHeight) || parseFloat(cs.fontSize) * 1.2;
				return { over: box.scrollWidth - box.clientWidth, page: document.documentElement.scrollWidth - document.documentElement.clientWidth, cut, imageLines: Math.round(code.getBoundingClientRect().height / lh) };
			});
			expect(m.over, `the deploys scroll sideways at ${width} px`).toBeLessThanOrEqual(1);
			expect(m.page, `the page scrolls sideways at ${width} px`).toBeLessThanOrEqual(0);
			expect(m.cut, `actions cut off at ${width} px`).toEqual([]);
			// at most "registry.example.com/", "shop/", "api", ":2.3.0": never a line per dot
			expect(m.imageLines, `image reference lines at ${width} px`).toBeLessThanOrEqual(4);
			await expect(page.getByText('Scroll sideways for more columns')).toBeHidden();
		}
		// The stages and the trigger are the Result and When cells' second lines; the Roll back button's name still says where to.
		const row = (n: number) => page.locator(`[data-row="${n}"]:visible`);
		await expect(table.getByRole('columnheader')).toHaveText(['Deploy', 'Result', 'Image', 'When', 'Actions']);
		await expect(row(2)).toContainText('Stopped at: health check');
		await expect(row(8)).toContainText('All stages done');
		await expect(row(7)).toContainText('by a deleted token');
		await expect(row(1).getByRole('button', { name: 'Roll back to #1', exact: true })).toBeVisible();
		await expectNoAxeViolations(page, 'service detail, deploys table at 1600 px');
		await page.setViewportSize({ width: 900, height: 900 });
		await expectNoAxeViolations(page, 'service detail, deploys at 900 px');
	});

	test('an unknown service says so', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/shop/nope`);
		await expect(page.getByRole('heading', { name: 'Service not found', level: 1 })).toBeVisible();
		await expectNoAxeViolations(page, 'service not found');
	});
});

test.describe('Service detail: dialogs', () => {
	test('Restart states the downtime; Cancel has the focus, Escape closes, focus returns to the opener', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		const opener = narrow(page) ? page.getByRole('button', { name: /^More for / }) : page.getByRole('button', { name: 'Restart', exact: true });
		await (await appAction(page, 'Restart')).click();
		const d = dialog(page, 'Restart shop/api?');
		await expect(d).toContainText('down while its container restarts');
		await expect(d.getByRole('button', { name: 'Cancel' })).toBeFocused();
		await expect(d.getByRole('button', { name: 'Restart now' })).toBeVisible();
		await expectNoAxeViolations(page, 'restart dialog');
		await page.keyboard.press('Escape');
		await expect(d).toBeHidden();
		await expect(opener).toBeFocused();
	});

	test('Deploy asks for a tag or digest of the current repository; Redeploy and Roll back name their target', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		await page.getByRole('button', { name: 'Deploy', exact: true }).click();
		const dd = dialog(page, 'Deploy shop/api');
		await expect(dd.getByLabel('Tag or digest')).toHaveValue('registry.example.com/shop/api:2.4.1');
		await expect(dd).toContainText('The repository stays registry.example.com/shop/api');
		await expectDialogStart(dd);
		await expectNoAxeViolations(page, 'deploy dialog');
		await dd.getByRole('button', { name: 'Cancel' }).click();
		await expect(dd).toBeHidden();
		await (await inAppMenu(page, 'Redeploy')).click();
		const rd = dialog(page, 'Redeploy shop/api?');
		await expect(rd).toContainText('live deploy #8');
		await expectDialogStart(rd);
		await page.keyboard.press('Escape');
		await expect(rd).toBeHidden();
		await page.locator('[data-row="1"]:visible').getByRole('button', { name: 'Roll back to #1' }).click();
		const bd = dialog(page, 'Roll back shop/api to #1?');
		await expect(bd).toContainText('registry.example.com/shop/api:2.3.0');
		await expectDialogStart(bd);
		await expect(bd.getByRole('button', { name: 'Roll back to #1' })).toBeVisible();
		await expectNoAxeViolations(page, 'roll back dialog');
		await page.keyboard.press('Escape');
		await expect(bd).toBeHidden();
	});
});

test.describe('Service detail: cards for states that need no containers', () => {
	const detail = (over: Record<string, unknown> = {}) =>
		serviceFixture({ project: 'shop', name: 'api', public_port: 8081, active_deploy: 2, ...over });
	const history = () => [deployFixture({ number: 2, active: true, was_live: true }), deployFixture({ number: 1, was_live: true })];

	for (const source of ['git', 'upload'] as const) test(`a ${source} app with no port of its own: the port may come from its serverdock.toml`, async ({ page, server, admin }) => {
		const git = { repo_url: 'https://github.com/owner/repo', branch: 'main', dockerfile: 'Dockerfile', context: '', auto_build: true };
		await mockServiceDetail(page, detail({ container_port: null, public_port: null, ...(source === 'git' ? { git } : { image_ref: 'serverdock.invalid/s1:b1' }) }), history());
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(page.locator('main')).toContainText('Not exposed: the app has no public port. ');
		await expect(page.locator('main')).not.toContainText('listens on no port');
		await page.goto(`${server.baseURL}/services/shop/api/settings?part=network`);
		await page.getByRole('textbox', { name: 'Public port' }).fill('8081');
		await page.getByRole('button', { name: 'Expose on this port' }).click();
		// The confirm dialog: the server decides whether the live version has a port.
		await expect(dialog(page, 'Expose shop/api on port 8081?')).toBeVisible();
		await expect(page.locator('main')).not.toContainText('A public port needs the port your app listens on');
	});

	test('a route error, the SEC6 warning and a missing container', async ({ page, server, admin }) => {
		await mockServiceDetail(
			page,
			detail({ state: 'missing', route_error: 'port 8081 is in use by another program', warnings: [{ code: 'shares_panel_address', message: 'This app is reachable on the same address as the panel (203.0.113.5:8081).' }] }),
			history()
		);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(page.getByTestId('route-error')).toContainText('port 8081 is in use by another program');
		await expect(page.getByTestId('sec6')).toContainText('This panel was opened on 127.0.0.1');
		await expect(page.getByTestId('sec6')).not.toHaveAttribute('open', ''); // closed by default, its text is still in the page
		await page.getByTestId('sec6').locator('summary').click();
		await expect(page.getByTestId('sec6').getByRole('link', { name: /Read about this/ })).toHaveAttribute('href', /security\.md/);
		await expect(page.getByTestId('state-missing')).toContainText('cannot find the container');
		await expect(page.getByRole('heading', { level: 1 })).toContainText('Missing');
		await expectNoAxeViolations(page, 'service detail, route error, SEC6, missing');
	});

	test('a failed load says the status is unknown', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		seedHistory(server);
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/services.get', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"internal","message":"boom"}}' }));
		await page.goto(`${server.baseURL}/services/shop/api`);
		await expect(page.getByText('Status unknown: could not load this service')).toBeVisible();
		await expect(page.getByTestId('card-running')).toHaveCount(0);
		await expectNoAxeViolations(page, 'service detail, load failed');
	});
});

test.describe('Service detail: Settings', () => {
	test('saves the settings and the image repository: "Saved. Deploy to apply."', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/settings');
		// The old address leads to the General page, where every section is.
		await expect(page).toHaveURL(/\/services\/shop\/api$/);
		await page.getByLabel('Drain time (seconds)').fill('20');
		await page.getByRole('button', { name: 'Save settings' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved. Deploy to apply.' }).first()).toBeVisible();
		expect(server.query<{ drain_s: number }>(`SELECT drain_s FROM services WHERE name = 'api'`)[0].drain_s).toBe(20);
		await page.getByLabel('Drain time (seconds)').fill('5');
		await page.getByRole('button', { name: 'Save settings' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'needs fixing' })).toBeVisible();
		await expect(page.getByLabel('Drain time (seconds)')).toHaveValue('5'); // typed input kept
		// What was typed stays while the filter hides its section.
		await page.getByLabel('Filter settings').fill('image repository');
		await expect(page.getByLabel('Drain time (seconds)')).toBeHidden();
		await page.getByLabel('Filter settings').fill('');
		const parts = page.getByRole('navigation', { name: 'Settings of api' });
		await parts.getByRole('link', { name: 'Source and updates' }).click();
		await page.getByLabel('Image', { exact: true }).fill('registry.example.com/shop/api-v2:1');
		await page.getByRole('button', { name: 'Change image repository' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved. Deploy to apply.' }).filter({ visible: true })).toBeVisible();
		await expectNoAxeViolations(page, 'settings, saved');
		await parts.getByRole('link', { name: 'Deploy' }).click();
		await expect(page.getByLabel('Drain time (seconds)')).toHaveValue('5');
	});

	test('the public-port dialogs state what is applied now; Cancel changes nothing', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/settings?part=network');
		await page.getByRole('textbox', { name: 'Public port' }).fill('8090');
		await page.getByRole('button', { name: 'Change public port' }).click();
		const d = dialog(page, 'Change the public port of shop/api to 8090?');
		await expect(d).toContainText("Applied now: exposes the app on the internet at http://127.0.0.1:8090. ServerDock's firewall, when it is on, opens the port by itself; another firewall may still block it.");
		await expect(d).toContainText('no longer reachable at http://127.0.0.1:8081');
		await expectDialogStart(d);
		await expectNoAxeViolations(page, 'public port dialog, change');
		await d.getByRole('button', { name: 'Cancel' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'The public port was not changed' })).toBeVisible();
		expect(server.query<{ public_port: number }>(`SELECT public_port FROM services WHERE name = 'api'`)[0].public_port).toBe(8081);
		await page.getByRole('button', { name: 'Stop exposing' }).click();
		const c = dialog(page, 'Stop exposing shop/api?');
		await expect(c).toContainText('Applied now: the app is no longer reachable at http://127.0.0.1:8081');
		await expectNoAxeViolations(page, 'public port dialog, clear');
		await page.keyboard.press('Escape');
		expect(server.query<{ public_port: number }>(`SELECT public_port FROM services WHERE name = 'api'`)[0].public_port).toBe(8081);
	});

	test('"Try again" is offered for a route error and calls services.retry_port', async ({ page, server, admin }) => {
		await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', public_port: 8081, route_error: 'port 8081 is in use by another program' }), [deployFixture({ number: 1, active: true, was_live: true })]);
		await signIn(page, server, admin);
		let asked = 0;
		await page.route('**/api/v1/actions/services.retry_port', (route) => {
			asked++;
			return route.fulfill({
				status: 200,
				contentType: 'application/json',
				body: JSON.stringify({ audit: 'not_audited', data: { service: serviceFixture({ project: 'shop', name: 'api', public_port: 8081 }), applied: false, notice: 'Saved, but port 8081 is in use by another program. Use Try again once it is free.' } })
			});
		});
		await open(page, server.baseURL, 'shop/api', '/settings?part=network');
		await expect(page.getByTestId('port-route-error')).toContainText('in use by another program');
		await page.getByRole('button', { name: 'Try again' }).click();
		await expect(page.getByTestId('port-notice')).toContainText('Use Try again once it is free');
		expect(asked).toBe(1);
		await expectNoAxeViolations(page, 'settings, route error');
	});

	test('Delete needs the exact target and no code; a refusal is told in the server’s words', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		expireStepUp(server);
		// The session ended between the page and the request.
		await mockActionError(page, 'services.delete', 403, 'mfa_required', 'a signed-in session is required');
		await open(page, server.baseURL, 'shop/api', '/settings?part=delete');
		const opener = page.getByRole('button', { name: 'Delete service' });
		await opener.click();
		const d = dialog(page, 'Delete shop/api?');
		await expectDialogStart(d);
		await expect(d).toContainText('cannot be undone');
		await d.getByLabel('Type shop/api to confirm').fill('shop/ap');
		await d.getByRole('button', { name: 'Delete service' }).click({ force: true }); // aria-disabled until the target matches, but it still answers
		await expect(d).toContainText('Type shop/api exactly');
		await expect(d).toBeVisible(); // a wrong target does not close it
		await expectNoAxeViolations(page, 'delete dialog, wrong target');
		await d.getByLabel('Type shop/api to confirm').fill('shop/api');
		await d.getByRole('button', { name: 'Delete service' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'a signed-in session is required' })).toBeVisible();
		await expect(dialog(page, 'Confirm it is you')).toHaveCount(0);
		expect(server.query(`SELECT 1 FROM services WHERE name = 'api'`).length).toBe(1);
		await expectNoAxeViolations(page, 'delete, refused');
	});

	test('a service whose queued delete did not run offers Delete again', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 8080, needsAttention: 'delete_confirm_again', deploys: [{ number: 1, live: true }] });
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/settings?part=delete');
		await expect(page.getByRole('button', { name: 'Delete again' })).toBeVisible();
		await expect(page.getByTestId('needs-attention')).toContainText('the sign-in that queued it had ended');
	});

	test('a service whose delete did not finish offers Delete again', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 8080, needsAttention: 'delete_interrupted', deploys: [{ number: 1, live: true }] });
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/settings?part=delete');
		await expect(page.getByRole('button', { name: 'Delete again' })).toBeVisible();
		await expect(page.getByTestId('needs-attention')).toContainText('did not finish');
	});
});



// ---------------------------------------------------------------------------------
// Step 13 tests (the tester's extension): every screen state, every dialog, the
// keyboard-only paths and the real-Docker flows.
// ---------------------------------------------------------------------------------

/** The width the page and an open dialog overflow by, and the dialog's controls under 44 px. */
async function dialogGeometry(page: Page) {
	return page.evaluate(() => {
		const d = document.querySelector<HTMLDialogElement>('dialog[open]')!;
		const r = d.getBoundingClientRect();
		const small = [...d.querySelectorAll<HTMLElement>('button, input, a[href]')]
			.filter((e) => e.getBoundingClientRect().width > 0 && e.getBoundingClientRect().height < parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--target')) * 16 - 0.5)
			.map((e) => `${e.tagName} ${e.textContent?.trim().slice(0, 20)} ${Math.round(e.getBoundingClientRect().height)}`);
		return {
			pageOver: document.documentElement.scrollWidth - document.documentElement.clientWidth,
			dialogOver: d.scrollWidth - d.clientWidth,
			left: r.left,
			right: r.right,
			vw: document.documentElement.clientWidth,
			small
		};
	});
}

const running = (over: Record<string, unknown> = {}) =>
	serviceFixture({ project: 'shop', name: 'api', image_ref: 'registry.example.com/shop/api:2.4.1', container_port: 8080, public_port: 8081, active_deploy: 8, state: 'running', ...over });
const runningHistory = () => [
	deployFixture({ number: 8, active: true, was_live: true, image_ref: 'registry.example.com/shop/api:2.4.1', triggered_by: 'system' }),
	deployFixture({ number: 7, kind: 'redeploy', was_live: true, triggered_by: 'token' }),
	deployFixture({ number: 3, status: 'failed', stage: 'health', reason_code: 'health_timeout', reason: 'the new version did not become healthy', app_safe: 'yes' }),
	deployFixture({ number: 1, was_live: true })
];

test.describe('Service detail: each screen state, with zero axe violations', () => {
	test('a running service with history: desktop table or phone cards', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running(), runningHistory());
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		await expect(page.getByRole('heading', { level: 1 })).toContainText('Running');
		await expect(page.locator('[data-row="8"]:visible')).toContainText('● Live');
		await expect(page.locator('[data-row="3"]:visible')).toContainText('Failed · app safe');
		await expect(page.locator('[data-row="3"]:visible').getByRole('button', { name: /Roll back/ })).toHaveCount(0);
		await expect(page.locator('[data-row="7"]:visible').getByRole('button', { name: 'Roll back to #7' })).toBeVisible();
		// The table shows at 900 px and up, the cards below (A9): never both.
		if (isPhone(page)) {
			await expect(page.locator('table:visible')).toHaveCount(0);
			await expect(page.locator('[data-row]:visible')).toHaveCount(4);
		} else {
			await expect(page.getByRole('table', { name: /Deploys of shop\/api/ })).toBeVisible();
			await expect(page.locator('[data-row]:visible')).toHaveCount(4);
		}
		await expectNoAxeViolations(page, 'running service with history');
	});

	test('a route error', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running({ route_error: 'port 8081 is in use by another program' }), runningHistory());
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(page.getByTestId('route-error')).toContainText('port 8081 is in use by another program');
		await expectNoAxeViolations(page, 'route error');
	});

	test('the SEC6 warning names the address and links the explanation', async ({ page, server, admin }) => {
		await mockServiceDetail(
			page,
			running({ warnings: [{ code: 'shares_panel_address', message: 'This app is reachable on the same address as the panel (203.0.113.5:8081).' }] }),
			runningHistory()
		);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(page.getByTestId('sec6')).toContainText('same address as the panel');
		await expect(page.getByTestId('sec6')).not.toHaveAttribute('open', ''); // closed by default, its text is still in the page
		await page.getByTestId('sec6').locator('summary').click();
		await expect(page.getByTestId('sec6').getByRole('link', { name: /Read about this/ })).toHaveAttribute('href', /security\.md/);
		await expectNoAxeViolations(page, 'SEC6 warning');
	});

	test('a missing container says what ServerDock cannot find', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running({ state: 'missing' }), runningHistory());
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(page.getByRole('heading', { level: 1 })).toContainText('Missing');
		await expect(page.getByTestId('state-missing')).toContainText('cannot find the container');
		await expectNoAxeViolations(page, 'missing container');
	});

	test('the Settings page of a service with a route error', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running({ route_error: 'port 8081 is in use by another program' }), runningHistory());
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/settings?part=network');
		await expect(page.getByTestId('port-route-error')).toBeVisible();
		await expectNoAxeViolations(page, 'settings with a route error');
	});

	test('the Delete dialog with the right target', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/settings?part=delete');
		await page.getByRole('button', { name: 'Delete service' }).click();
		const d = dialog(page, 'Delete shop/api?');
		await d.getByLabel('Type shop/api to confirm').fill('shop/api');
		await expect(d.getByRole('button', { name: 'Delete service' })).not.toHaveAttribute('aria-disabled', 'true');
		await expectNoAxeViolations(page, 'delete dialog, right target');
	});
});

test.describe('Service detail: every dialog', () => {
	// Each row: where it is, how it opens, what its title and body must say, what the opener is.
	type Case = { name: string; sub: string; menu?: boolean; seed?: 'history' | 'plain'; open: (p: Page) => ReturnType<Page['getByRole']>; title: string; says: RegExp[]; confirm: string };
	const cases: Case[] = [
		{ name: 'Deploy', sub: '', open: (p) => p.getByRole('button', { name: 'Deploy', exact: true }), title: 'Deploy shop/api', says: [/pulls the image below again/, /Blue-green|blue-green|brief|old version/i], confirm: 'Deploy' },
		{ name: 'Redeploy', sub: '', menu: true, open: (p) => p.locator('.more-menu').getByRole('button', { name: 'Redeploy', exact: true }), title: 'Redeploy shop/api?', says: [/live deploy #8/, /Nothing is pulled again/], confirm: 'Redeploy' },
		{ name: 'Restart', sub: '', open: (p) => p.getByRole('button', { name: 'Restart', exact: true }).or(p.locator('.more-menu').getByRole('button', { name: 'Restart', exact: true })), title: 'Restart shop/api?', says: [/down while its container restarts/], confirm: 'Restart now' },
		{ name: 'Roll back', sub: '/deploys', open: (p) => p.locator('[data-row="7"]:visible').getByRole('button', { name: 'Roll back to #7' }), title: 'Roll back shop/api to #7?', says: [/deploy #7/, /registry\.example\.com\/shop\/api:2\.4\.1/, /once live/], confirm: 'Roll back to #7' },
		{ name: 'Public port, change', sub: '/settings?part=network', open: (p) => p.getByRole('button', { name: 'Change public port' }), title: 'Change the public port of shop/api to 8090?', says: [/Applied now: exposes the app on the internet at http:\/\/127\.0\.0\.1:8090/, /no longer reachable at http:\/\/127\.0\.0\.1:8081/], confirm: 'Change to port 8090' },
		{ name: 'Public port, expose', sub: '/settings?part=network', seed: 'plain', open: (p) => p.getByRole('button', { name: 'Expose on this port' }), title: 'Expose shop/api on port 8090?', says: [/Applied now: exposes the app on the internet at http:\/\/127\.0\.0\.1:8090\. ServerDock's firewall, when it is on/], confirm: 'Expose on port 8090' },
		{ name: 'Public port, stop exposing', sub: '/settings?part=network', open: (p) => p.getByRole('button', { name: 'Stop exposing' }), title: 'Stop exposing shop/api?', says: [/Applied now: the app is no longer reachable at http:\/\/127\.0\.0\.1:8081/], confirm: 'Stop exposing' },
		{ name: 'Delete', sub: '/settings?part=delete', open: (p) => p.getByRole('button', { name: 'Delete service' }), title: 'Delete shop/api?', says: [/cannot be undone/, /stops and removes the containers of shop\/api/], confirm: 'Delete service' }
	];
	for (const c of cases) {
		test(`${c.name}: names the target and the consequence, Cancel has the focus, Escape and Cancel give focus back to the opener`, async ({ page, server, admin }) => {
			if (c.seed === 'plain') seedService(server, { project: 'shop', name: 'api', image: 'registry.example.com/shop/api:2.4.1', containerPort: 8080, deploys: [{ number: 1, live: true }] });
			else seedHistory(server);
			await signIn(page, server, admin);
			await open(page, server.baseURL, 'shop/api', c.sub);
			if (c.name.startsWith('Public port') && c.name !== 'Public port, stop exposing') await page.getByRole('textbox', { name: 'Public port' }).fill('8090');
			const opener = c.open(page);
			const d = dialog(page, c.title);
			for (const how of ['Escape', 'Cancel'] as const) {
				if (c.menu || (c.name === 'Restart' && narrow(page))) await page.getByRole('button', { name: 'More for shop/api' }).click();
				await opener.click();
				await expect(d).toBeVisible();
				for (const re of c.says) await expect(d).toContainText(re);
				await expectDialogStart(d);
				await expect(d.getByRole('button', { name: c.confirm, exact: true })).toBeVisible();
				if (how === 'Escape') {
					await expectNoAxeViolations(page, `${c.name} dialog`);
					const g = await dialogGeometry(page);
					expect(g.pageOver, 'page overflow with the dialog open').toBeLessThanOrEqual(0);
					expect(g.dialogOver, 'dialog overflow').toBeLessThanOrEqual(0);
					expect(g.left, 'dialog off the left edge').toBeGreaterThanOrEqual(0);
					expect(g.right, 'dialog off the right edge').toBeLessThanOrEqual(g.vw);
					expect(g.small, 'dialog targets under 44 px').toEqual([]);
					await page.keyboard.press('Escape');
				} else await d.getByRole('button', { name: 'Cancel' }).click();
				await expect(d).toBeHidden();
				await expect(c.menu || (c.name === 'Restart' && narrow(page)) ? page.getByRole('button', { name: 'More for shop/api' }) : opener).toBeFocused();
			}
		});
	}

	test('nothing was started by a cancelled Deploy, Redeploy, Restart or Roll back', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		const reqs = countApiRequests(page);
		await (await appAction(page, 'Restart')).click();
		await page.keyboard.press('Escape');
		await (await inAppMenu(page, 'Redeploy')).click();
		await dialog(page, 'Redeploy shop/api?').getByRole('button', { name: 'Cancel' }).click();
		await page.getByRole('button', { name: 'Deploy', exact: true }).click();
		await dialog(page, 'Deploy shop/api').getByRole('button', { name: 'Cancel' }).click();
		await page.locator('[data-row="1"]:visible').getByRole('button', { name: 'Roll back to #1' }).click();
		await page.keyboard.press('Escape');
		await page.waitForTimeout(300);
		expect(reqs.seen.filter((p) => /services\.(deploy|redeploy|restart|rollback)$/.test(p))).toEqual([]);
		expect(server.query(`SELECT 1 FROM deploys WHERE service_id = (SELECT id FROM services WHERE name = 'api')`).length).toBe(9);
		expect(server.query(`SELECT 1 FROM jobs WHERE lock_key LIKE 'service:%'`).length).toBe(0);
	});

	test('the Deploy dialog refuses an empty image and keeps the dialog open', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await page.getByRole('button', { name: 'Deploy', exact: true }).click();
		const d = dialog(page, 'Deploy shop/api');
		await d.getByLabel('Tag or digest').fill('');
		await d.getByRole('button', { name: 'Deploy', exact: true }).click();
		await expect(d).toBeVisible();
		await expect(d).toContainText('Enter the image to deploy');
		expect(server.query(`SELECT 1 FROM jobs WHERE lock_key LIKE 'service:%'`).length).toBe(0);
		await expectNoAxeViolations(page, 'deploy dialog, empty image');
	});

	test('a deploy the server refuses shows its reason inside the dialog with the typed text kept', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await mockActionError(page, 'services.deploy', 400, 'invalid_input', 'image_ref: not a valid image reference');
		await open(page, server.baseURL, 'shop/api');
		await page.getByRole('button', { name: 'Deploy', exact: true }).click();
		const d = dialog(page, 'Deploy shop/api');
		await d.getByLabel('Tag or digest').fill('registry.example.com/shop/api:bad tag');
		await d.getByRole('button', { name: 'Deploy', exact: true }).click();
		await expect(d).toBeVisible();
		await expect(d).toContainText('not a valid image reference');
		await expect(d.getByLabel('Tag or digest')).toHaveValue('registry.example.com/shop/api:bad tag');
		await expectNoAxeViolations(page, 'deploy dialog, refused');
	});
});

test.describe('Service detail: refusals and errors', () => {
	test('versions_kept: a real refusal says to wait once, and the service is untouched', async ({ page, server, admin }) => {
		seedHistory(server, 'shop', 'api', { needsAttention: 'versions_kept' });
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await (await appAction(page, 'Restart')).click();
		await dialog(page, 'Restart shop/api?').getByRole('button', { name: 'Restart now' }).click();
		const alert = page.getByRole('alert').filter({ hasText: 'two versions of this service may be running' });
		await expect(alert).toBeVisible();
		await expect(alert).not.toContainText('afterwards'); // the next step is said once
		expect((await alert.innerText()).match(/try again/gi)?.length).toBe(1);
		await expect(page.getByRole('status').filter({ hasText: 'Restart queued' })).toHaveCount(0);
		await expectNoAxeViolations(page, 'restart refused (versions_kept)');
		// "Try again" really is another go: the next restart is asked for again.
		await (await appAction(page, 'Restart')).click();
		await expect(dialog(page, 'Restart shop/api?')).toBeVisible();
	});

	test('retry_port: "Try again" shows the saved state and the notice when the port is still blocked', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running({ route_error: 'port 8081 is in use by another program' }), runningHistory());
		await signIn(page, server, admin);
		let asked = 0;
		await page.route('**/api/v1/actions/services.retry_port', (route) => {
			asked++;
			const ok = asked > 1;
			return route.fulfill({
				status: 200,
				contentType: 'application/json',
				body: JSON.stringify({ audit: 'not_audited', data: { service: running(), applied: ok, ...(ok ? {} : { notice: 'Saved, but port 8081 is in use by another program. Use Try again once it is free.' }) } })
			});
		});
		await open(page, server.baseURL, 'shop/api', '/settings?part=network');
		await page.getByRole('button', { name: 'Try again' }).click();
		await expect(page.getByTestId('port-notice')).toContainText('Use Try again once it is free');
		await expectNoAxeViolations(page, 'retry_port, still blocked');
		await page.getByRole('button', { name: 'Try again' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Applied now: the proxy matches the saved routes.' })).toBeVisible();
		await expect(page.getByTestId('port-notice')).toHaveCount(0);
		expect(asked).toBe(2);
		await expectNoAxeViolations(page, 'retry_port, applied');
	});

	test('a Redeploy of a service with no live version is not offered as an action that works', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, status: 'failed', reasonCode: 'health_timeout', reason: 'x', appSafe: 'yes' }] });
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		await expect(page.locator('[data-row="1"]:visible').getByRole('button', { name: /Roll back/ })).toHaveCount(0);
		await (await inAppMenu(page, 'Redeploy')).click({ force: true });
		await expect(dialog(page, /Redeploy/)).toHaveCount(0); // no live deploy: no dialog, no job
		expect(server.query(`SELECT 1 FROM jobs WHERE lock_key LIKE 'service:%'`).length).toBe(0);
	});
});

test.describe('Service detail: keyboard only', () => {
	test('Restart: open with Enter, Tab to the verb button, Enter queues it', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		let restarts = 0;
		await page.route('**/api/v1/actions/services.restart', (r) => {
			restarts++;
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'audited', data: { status: 'queued' } }) });
		});
		await open(page, server.baseURL, 'shop/api');
		const opener = narrow(page) ? page.getByRole('button', { name: /^More for / }) : page.getByRole('button', { name: 'Restart', exact: true });
		await expect(opener).toBeEnabled(); // the service is loaded: before that a press does nothing
		await opener.focus();
		if (narrow(page)) {
			await page.keyboard.press('Enter');
			await page.locator('.more-menu').getByRole('button', { name: 'Restart', exact: true }).focus();
		}
		await page.keyboard.press('Enter');
		const d = dialog(page, 'Restart shop/api?');
		await expectDialogStart(d);
		await tab(page);
		await expect(d.getByRole('button', { name: 'Restart now' })).toBeFocused();
		expect(restarts).toBe(0);
		await page.keyboard.press('Enter');
		await expect(d).toBeHidden();
		await expect(page.getByRole('status').filter({ hasText: 'Restart queued' })).toBeVisible();
		expect(restarts).toBe(1);
	});

	test('Tab never reaches the page behind a modal dialog', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await (await appAction(page, 'Restart')).click();
		const d = dialog(page, 'Restart shop/api?');
		await expectDialogStart(d);
		for (let i = 0; i < 6; i++) {
			await tab(page);
			// Past the last control the browser may take focus to its own chrome, but never to the inert page.
			const outside = await page.evaluate(() => {
				const a = document.activeElement;
				return !!a && a !== document.body && !a.closest('dialog');
			});
			expect(outside, `focus escaped the dialog on Tab ${i + 1}`).toBe(false);
		}
	});

	test('Deploy: type a tag, Tab to the button and press Enter; the request carries the typed image', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		let body: Record<string, unknown> | undefined;
		await page.route('**/api/v1/actions/services.deploy', (r) => {
			body = r.request().postDataJSON();
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'audited', data: { deploy: 10 } }) });
		});
		await open(page, server.baseURL, 'shop/api');
		const opener = page.getByRole('button', { name: 'Deploy', exact: true });
		await expect(opener).toBeEnabled(); // the service is loaded: before that a press does nothing
		await opener.focus();
		await page.keyboard.press('Space');
		const d = dialog(page, 'Deploy shop/api');
		await page.keyboard.press((await expectDialogStart(d)) ? 'Tab' : 'Shift+Tab'); // from the heading or from Cancel to the field
		await expect(d.getByLabel('Tag or digest')).toBeFocused();
		await page.keyboard.press('ControlOrMeta+a');
		await page.keyboard.type('registry.example.com/shop/api:2.5.0');
		await page.keyboard.press('Enter'); // the form submits
		await expect(d).toBeHidden();
		expect(body).toMatchObject({ service: 'shop/api', image_ref: 'registry.example.com/shop/api:2.5.0' });
		await expect(page.getByRole('status').filter({ hasText: /queued as deploy #10/ })).toBeVisible();
	});

	test('Delete: the whole path with the keyboard asks for no code, and carries the exact target', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		expireStepUp(server);
		const seen: { confirm: string | undefined }[] = [];
		await page.route('**/api/v1/actions/services.delete', (r) => {
			seen.push({ confirm: r.request().headers()['sd-confirm'] });
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'audited', data: { cancelled: 0, flagged: 0 } }) });
		});
		await open(page, server.baseURL, 'shop/api', '/settings?part=delete');
		await expect(page.getByRole('button', { name: 'Delete service' })).toBeEnabled();
		await page.getByRole('button', { name: 'Delete service' }).focus();
		await page.keyboard.press('Enter');
		const d = dialog(page, 'Delete shop/api?');
		await page.keyboard.press((await expectDialogStart(d)) ? 'Tab' : 'Shift+Tab');
		await expect(d.getByLabel('Type shop/api to confirm')).toBeFocused();
		await page.keyboard.type('shop/api');
		await page.keyboard.press('Enter');
		await expect(page).toHaveURL(/\/services$/);
		await expect(page.getByRole('status').filter({ hasText: 'Delete of shop/api queued' })).toBeVisible();
		await expect(dialog(page, 'Confirm it is you')).toHaveCount(0);
		expect(seen.map((s) => s.confirm)).toEqual(['shop/api']);
		await expectNoAxeViolations(page, 'services list after a delete was queued');
	});

	test('Delete: Escape and Cancel at the dialog delete nothing', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		expireStepUp(server);
		const reqs = countApiRequests(page);
		await open(page, server.baseURL, 'shop/api', '/settings?part=delete');
		const opener = page.getByRole('button', { name: 'Delete service' });
		await opener.click();
		await expect(dialog(page, 'Delete shop/api?')).toBeVisible();
		await page.keyboard.press('Escape');
		await expect(page.getByRole('status').filter({ hasText: 'Cancelled. Nothing was deleted.' })).toBeVisible();
		await expect(opener).toBeFocused();
		await opener.click();
		const d = dialog(page, 'Delete shop/api?');
		await d.getByLabel('Type shop/api to confirm').fill('shop/api');
		await d.getByRole('button', { name: 'Cancel' }).click();
		await expect(d).toBeHidden();
		await expect(opener).toBeFocused();
		expect(server.query(`SELECT 1 FROM services WHERE name = 'api'`).length).toBe(1);
		expect(server.query(`SELECT 1 FROM jobs WHERE lock_key LIKE 'service:%'`).length).toBe(0);
		expect(reqs.seen.filter((p) => p.endsWith('services.delete')).length).toBe(0);
	});

	test('delete with volumes names them; when there are others now it reads again and asks again', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		seedHistory(server);
		server.sql("INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) SELECT id, 'volume', 'data', '/data', 0, 'x' FROM services WHERE name = 'api'");
		await signIn(page, server, admin);
		const sent: unknown[] = [];
		await page.route('**/api/v1/actions/services.delete', (r) => {
			sent.push(r.request().postDataJSON());
			server.sql("INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) SELECT id, 'volume', 'uploads', '/up', 0, 'x' FROM services WHERE name = 'api'");
			return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'volumes_changed', message: "The service's volumes are not the ones you were shown" } }) });
		});
		await open(page, server.baseURL, 'shop/api', '/settings?part=delete');
		await page.getByRole('button', { name: 'Delete service' }).click();
		const d = dialog(page, /Delete shop\/api/);
		await d.getByLabel('Also delete these volumes and their data').check();
		await d.getByLabel('Type shop/api to confirm').fill('shop/api');
		await d.getByRole('button', { name: 'Delete shop/api and its volumes' }).click();
		await expect(d).toContainText('are not the ones you were shown');
		await expect(d).toContainText('uploads, at /up');
		expect(sent).toEqual([{ service: 'shop/api', delete_volumes: true, volumes: ['data'] }]);
	});

	test('a wrong target does not send the delete at all', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		const reqs = countApiRequests(page);
		await open(page, server.baseURL, 'shop/api', '/settings?part=delete');
		await page.getByRole('button', { name: 'Delete service' }).click();
		const d = dialog(page, 'Delete shop/api?');
		for (const wrong of ['', 'shop/ap', 'Shop/api', 'shop/api2', 'api']) {
			await d.getByLabel('Type shop/api to confirm').fill(wrong);
			await d.getByRole('button', { name: 'Delete service' }).click({ force: true });
			await expect(d).toContainText('Type shop/api exactly');
			await expect(d).toBeVisible();
		}
		expect(reqs.seen.filter((p) => p.endsWith('services.delete'))).toEqual([]);
		expect(server.query(`SELECT 1 FROM services WHERE name = 'api'`).length).toBe(1);
	});
});


// ---- step 13 review fixes ---------------------------------------------------------------

test.describe('Service detail: review fixes', () => {
	test('settings compare with what is saved now: 8080 to 9090 and back to 8080 is really saved', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true }] });
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/settings');
		const port = () => server.query<{ container_port: number }>(`SELECT container_port FROM services WHERE name = 'api'`)[0].container_port;
		const field = page.getByLabel('Port your app listens on');
		await field.fill('9090');
		await page.getByRole('button', { name: 'Save settings' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved. Deploy to apply.' })).toBeVisible();
		expect(port()).toBe(9090);
		await field.fill('8080');
		await page.getByRole('button', { name: 'Save settings' }).click();
		await expect.poll(port).toBe(8080);
	});

	test('the Roll back dialog states the strategy of the target, not the service', async ({ page, server, admin }) => {
		seedService(server, {
			project: 'shop',
			name: 'api',
			containerPort: 8080,
			deploys: [
				{ number: 1, wasLive: true, strategy: 'stop_first', stage: 'done' },
				{ number: 2, live: true, stage: 'done' }
			]
		});
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		await page.locator('[data-row="1"]:visible').getByRole('button', { name: 'Roll back to #1' }).click();
		const d = dialog(page, 'Roll back shop/api to #1?');
		await expect(d).toContainText('keeps the strategy deploy #1 recorded, stop-first');
		await expect(d).not.toContainText('blue-green');
		await page.keyboard.press('Escape');
		// Redeploy uses the service's strategy (blue-green here).
		await (await inAppMenu(page, 'Redeploy')).click();
		await expect(dialog(page, 'Redeploy shop/api?')).toContainText('blue-green');
	});

	test('the Redeploy dialog says stop-first where a writable volume forces it', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, stage: 'done' }] });
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/services.get', async (r) => {
			const res = await r.fetch();
			const body = await res.json();
			body.data.effective_strategy = 'stop_first';
			await r.fulfill({ response: res, json: body });
		});
		await open(page, server.baseURL, 'shop/api');
		await expect(page.getByTestId('card-strategy')).toContainText('Stop-first');
		await expect(page.getByTestId('card-strategy')).not.toContainText('No downtime');
		await (await inAppMenu(page, 'Redeploy')).click();
		await expect(dialog(page, 'Redeploy shop/api?')).toContainText('stop-first: the app is briefly down');
	});

	test('a delete that needed a fresh confirmation shows its banner and offers Delete again', async ({ page, server, admin }) => {
		seedHistory(server, 'shop', 'api', { needsAttention: 'delete_confirm_again' });
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(page.getByTestId('needs-attention')).toContainText('Nothing was deleted');
		await expect(page.getByTestId('needs-attention')).toContainText('left as it was');
		await expect(page.getByTestId('needs-attention')).toContainText('were cancelled');
		await expectNoAxeViolations(page, 'service detail, delete_confirm_again');
		await page.getByRole('navigation', { name: 'Settings of api' }).getByRole('link', { name: 'Danger zone' }).click();
		await expect(page.getByRole('button', { name: 'Delete again' })).toBeVisible();
		await page.getByRole('button', { name: 'Delete again' }).click();
		const d = dialog(page, 'Delete shop/api?');
		await expect(d.getByRole('button', { name: 'Delete service again' })).toHaveAccessibleDescription(/works once the name above matches/);
		await page.keyboard.press('Escape');
		await page.goto(`${server.baseURL}/`);
		await expect(page.getByTestId('needs-attention')).toContainText('shop/api');
	});

	test('Escape and Cancel do nothing while a deploy request is in flight; the refusal then shows in the dialog', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/services.deploy', async (route) => {
			await new Promise((r) => setTimeout(r, 1500));
			await route.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ error: { code: 'invalid_input', message: 'image_ref: not a valid image reference' } }) });
		});
		await open(page, server.baseURL, 'shop/api');
		await page.getByRole('button', { name: 'Deploy', exact: true }).click();
		const d = dialog(page, 'Deploy shop/api');
		await d.getByRole('button', { name: 'Deploy', exact: true }).click();
		await expect(d.getByRole('status')).toContainText('Deploy request sent, waiting for the answer');
		await expect(d.getByRole('button', { name: 'Cancel' })).toHaveAttribute('aria-disabled', 'true');
		await page.keyboard.press('Escape');
		await d.getByRole('button', { name: 'Cancel' }).click({ force: true });
		await expect(d).toBeVisible();
		await expect(d).toContainText('not a valid image reference');
		await expect(d.getByRole('button', { name: 'Cancel' })).not.toHaveAttribute('aria-disabled', 'true');
		await page.keyboard.press('Escape');
		await expect(d).toBeHidden();
	});

	test('a dialog open at browser Back is closed and acts on nothing', async ({ page, server, admin }) => {
		seedHistory(server, 'shop', 'api');
		seedService(server, { project: 'shop', name: 'worker', deploys: [{ number: 1, live: true }] });
		await signIn(page, server, admin);
		let restarts = 0;
		await page.route('**/api/v1/actions/services.restart', (r) => {
			restarts++;
			return r.continue();
		});
		await page.goto(`${server.baseURL}/services`);
		await page.locator('[data-row="shop/api"]:visible').getByRole('link', { name: 'api' }).click();
		await expect(page.getByRole('heading', { level: 1 })).toContainText('api');
		await (await appAction(page, 'Restart')).click();
		await expect(dialog(page, 'Restart shop/api?')).toBeVisible();
		await page.goBack();
		await expect(page.getByRole('heading', { name: 'Services', level: 1 })).toBeVisible();
		await expect(page.getByRole('dialog')).toHaveCount(0);
		expect(restarts).toBe(0);
		// And forward again: the service page opens, nothing was queued.
		await page.goForward();
		await expect(page.getByRole('heading', { level: 1 })).toContainText('api');
		expect(restarts).toBe(0);
	});

	test('focus stays in the port section after Stop exposing and Try again remove their button', async ({ page, server, admin }) => {
		const base = { project: 'shop', name: 'api', public_port: 8081 };
		await mockServiceDetail(page, serviceFixture({ ...base, route_error: 'port 8081 is in use by another program' }), [deployFixture({ number: 1, active: true, was_live: true })]);
		await signIn(page, server, admin);
		const answer = (service: object) => ({ audit: 'not_audited', data: { service, applied: true } });
		await page.route('**/api/v1/actions/services.retry_port', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(answer(serviceFixture(base))) }));
		await page.route('**/api/v1/actions/services.set_public_port', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(answer(serviceFixture({ ...base, public_port: null }))) }));
		await open(page, server.baseURL, 'shop/api', '/settings?part=network');
		await page.getByRole('button', { name: 'Try again' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Applied now' })).toBeVisible();
		await expect(page.getByRole('textbox', { name: 'Public port' })).toBeFocused();
		await page.getByRole('button', { name: 'Stop exposing' }).click();
		await dialog(page, 'Stop exposing shop/api?').getByRole('button', { name: 'Stop exposing' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'no longer reachable' })).toBeVisible();
		await expect(page.getByRole('textbox', { name: 'Public port' })).toBeFocused();
	});

	test('a dropped answer reports what ServerDock reads, once, in the focused alert', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/services.set_public_port', (r) => r.abort('connectionreset'));
		await open(page, server.baseURL, 'shop/api', '/settings?part=network');
		await page.getByRole('textbox', { name: 'Public port' }).fill('8090');
		await page.getByRole('button', { name: 'Change public port' }).click();
		await dialog(page, 'Change the public port of shop/api to 8090?').getByRole('button', { name: 'Change to port 8090' }).click();
		const alert = page.getByRole('alert').filter({ hasText: 'dropped' });
		await expect(alert).toBeFocused();
		await expect(alert).toContainText('still reads the public port as http://127.0.0.1:8081');
		await expect(alert).not.toContainText('below');
		await expect(page.getByText('still reads the public port')).toHaveCount(1);
		await expect(page.getByRole('button', { name: 'Try again' })).toBeVisible();
	});

	test('sub-pages: titles, the section nav, focus on the section heading, #port, and no reload between them', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		await expect(page).toHaveTitle('Deploys · api · shop · ServerDock');
		const nav = page.getByRole('navigation', { name: 'Service sections' });
		const reqs = countApiRequests(page);
		await nav.getByRole('link', { name: 'General' }).click();
		await expect(page).toHaveTitle('General · api · shop · ServerDock');
		await expect(page.getByRole('heading', { name: 'Live version', level: 2 })).toBeFocused();
		expect(reqs.seen.filter((p) => /services\.get|deploys\.list/.test(p))).toEqual([]);
		await nav.getByRole('link', { name: 'Deploys' }).click();
		await expect(page.getByRole('heading', { name: 'Deploys', level: 2 })).toBeFocused();
		expect(reqs.seen.filter((p) => /services\.get|deploys\.list/.test(p))).toEqual([]);
		// The route error's link lands on the port section.
		await page.goto(`${server.baseURL}/services/shop/api/settings#port`);
		await expect(page.getByRole('heading', { name: 'Public port', level: 2 })).toBeFocused();
	});

	test('a failed Refresh keeps the Settings forms and what was typed, and says the status is unknown', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		seedHistory(server);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/settings');
		await page.getByLabel('Drain time (seconds)').fill('42');
		await page.route('**/api/v1/actions/services.get', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"internal","message":"boom"}}' }));
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByTestId('status-unknown')).toBeVisible();
		await expect(page.getByTestId('card-running')).toHaveCount(0);
		await expect(page.getByLabel('Drain time (seconds)')).toHaveValue('42');
		await expectNoAxeViolations(page, 'settings, refresh failed');
	});

	test('while one action runs another says why nothing happened', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/services.redeploy', async (route) => {
			await new Promise((r) => setTimeout(r, 1500));
			await route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'not now' } }) });
		});
		await open(page, server.baseURL, 'shop/api');
		await (await inAppMenu(page, 'Redeploy')).click();
		await dialog(page, 'Redeploy shop/api?').getByRole('button', { name: 'Redeploy', exact: true }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Redeploying…' })).toBeVisible();
		await (await appAction(page, 'Restart')).click({ force: true });
		await expect(page.getByRole('status').filter({ hasText: 'Another action is running. Try again when it finishes.' })).toBeVisible();
		await expect(page.getByRole('dialog')).toHaveCount(0);
	});
});

// ---- Plan 0020 D2, D10 to D12: Running now, Runtime, the shell bridge, the Compose note ----
const RUNTIME = {
	service: 'shop/api',
	sampled_at: '2026-12-09T12:23:00.000Z',
	cpu_pct: 1.44,
	mem_bytes: 212 * 1048576,
	mem_limit_bytes: 512 * 1048576,
	containers: [{ name: 'sd-shop-api-d127-a1', role: 'live', state: 'running', started_at: '2026-12-09T09:11:00.000Z', restart_count: 0 }]
};

test.describe('Service detail: Running now and Runtime, plan 0020', () => {
	test.use({ storageState: { cookies: [], origins: [] } });

	test('groups, uptime, restarts, CPU and memory with a decorative ring; the footer; no axe violations', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running(), runningHistory());
		await mockAction(page, 'services.runtime', RUNTIME);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		const card = page.getByTestId('card-running');
		await expect(card).toContainText('3 h 12 min');
		await expect(card).toContainText('0 restarts');
		await expect(card).toContainText('1.4 %');
		await expect(card).toContainText('212 MiB');
		await expect(card).toContainText('of 512 MiB limit');
		await expect(card).toContainText('Read 12:23 UTC');
		await expect(card.locator('.donut[aria-hidden="true"]')).toHaveCount(2); // CPU and memory, beside their numbers
		await expectNoAxeViolations(page, 'service detail, Running now');
	});

	test('unknown readings say unknown, never 0; the limit alone still shows', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running(), runningHistory());
		await mockAction(page, 'services.runtime', { service: 'shop/api', sampled_at: RUNTIME.sampled_at, mem_limit_bytes: 512 * 1048576, containers: [{ role: 'live', state: 'running' }], note: 'The container name could not be confirmed.' });
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		const card = page.getByTestId('card-running');
		await expect(card).toContainText('Unknown');
		await expect(card).toContainText('no sample in the last minute');
		await expect(card).toContainText('Limit 512 MiB');
		await expect(card.locator('.donut')).toHaveCount(0); // no reading: no ring
		await expect(page.getByTestId('card-runtime')).toContainText('Name not confirmed');
		await expect(page.getByTestId('card-runtime')).toContainText('could not be confirmed');
		await expect(page.getByTestId('card-runtime')).toContainText('No running container to open a shell in.');
	});

	test('Runtime: the name with Copy, the project list command, the shell bridge, the Compose note; Copy says what it did', async ({ page, server, admin, context }, testInfo) => {
		if (testInfo.project.name === 'desktop') await context.grantPermissions(['clipboard-read', 'clipboard-write']);
		await mockServiceDetail(page, running(), runningHistory());
		await mockAction(page, 'services.runtime', RUNTIME);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		const rt = page.getByTestId('card-runtime');
		await expect(rt).toContainText('sd-shop-api-d127-a1');
		await expect(rt).not.toContainText('Running'); // said once, beside the title
		await rt.getByText('Commands for the server').click(); // closed by default
		await expect(rt.locator('code', { hasText: "docker ps --filter 'name=^sd-shop-'" })).toBeVisible();
		await expect(rt.locator('code', { hasText: 'docker exec -it sd-shop-api-d127-a1 sh' })).toBeVisible();
		await expect(rt).toContainText('not recorded in ServerDock');
		await expect(rt).toContainText('ServerDock does not run docker compose');
		await expect(rt.getByRole('link', { name: /How Compose files are applied/ })).toHaveAttribute('href', /\/docs\/guides\/first-deploy\/#how-compose-files-are-applied/);
		await expect(rt.getByRole('button', { name: 'Copy container name sd-shop-api-d127-a1' })).toBeVisible();
		if (testInfo.project.name === 'desktop') {
			await rt.getByRole('button', { name: 'Copy shell command' }).click();
			await expect(rt.getByRole('status')).toHaveText('Copied the shell command.');
			expect(await page.evaluate(() => navigator.clipboard.readText())).toBe('docker exec -it sd-shop-api-d127-a1 sh');
		}
		await expectNoAxeViolations(page, 'service detail, Runtime');
	});

	test('a blue-green switch lists Candidate and Live; the shell command uses the live one', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running(), runningHistory());
		await mockAction(page, 'services.runtime', {
			...RUNTIME,
			containers: [
				{ name: 'sd-shop-api-d128-a1', role: 'live', state: 'running', started_at: '2026-12-09T09:11:00.000Z', restart_count: 0 },
				{ name: 'sd-shop-api-d129-a1', role: 'candidate', state: 'running', started_at: '2026-12-09T12:21:00.000Z', restart_count: 0 }
			]
		});
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		const rt = page.getByTestId('card-runtime');
		await expect(rt).toContainText('Live · ● Running · up 3 h 12 min · 0 restarts');
		await expect(rt).toContainText('Candidate');
		await rt.getByText('Commands for the server').click();
		await expect(rt.locator('code', { hasText: 'docker exec -it sd-shop-api-d128-a1 sh' })).toBeVisible();
	});

	test('a failed runtime read says unknown and the page still works', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running(), runningHistory());
		await page.route('**/api/v1/actions/services.runtime', (r) => r.abort());
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(page.getByTestId('card-runtime')).toContainText('could not read the containers from Docker just now');
		await expect(page.getByTestId('card-running')).toContainText('#8');
	});

	test('with no live version services.runtime is not called', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running({ state: 'not_deployed', active_deploy: null }), []);
		let called = 0;
		await page.route('**/api/v1/actions/services.runtime', (r) => {
			called++;
			return r.abort();
		});
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(page.getByTestId('card-runtime')).toContainText('No running container to show');
		expect(called).toBe(0);
	});

	test('a stopped app says what to do first, and shows no running time or usage', async ({ page, server, admin }) => {
		await mockServiceDetail(page, running({ state: 'exited' }), runningHistory());
		await mockAction(page, 'services.runtime', { ...RUNTIME, containers: [{ ...RUNTIME.containers[0], state: 'exited' }] });
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		const card = page.getByTestId('card-running');
		await expect(card).toContainText('The live version has exited. Restart it, or Redeploy.');
		await expect(card).toContainText('Not running');
		await expect(card).not.toContainText('3 h 12 min');
		await expect(card).not.toContainText('CPU');
		await expectNoAxeViolations(page, 'service detail, stopped');
	});

	test('the live version is on top; Traffic and Container share a row on wide screens and stack on phones', async ({ page, server, admin }, testInfo) => {
		test.skip(!['desktop', 'phone-390'].includes(testInfo.project.name), 'two layouts');
		await mockServiceDetail(page, running(), runningHistory());
		await mockAction(page, 'services.runtime', RUNTIME);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		const [live, traffic, container] = await Promise.all(['card-running', 'card-traffic', 'card-runtime'].map((t) => page.getByTestId(t).boundingBox()));
		expect(live!.y).toBeLessThan(traffic!.y);
		if (testInfo.project.name === 'desktop') expect(Math.abs(traffic!.y - container!.y), 'one row at 1280 px').toBeLessThanOrEqual(1);
		else expect(traffic!.y).toBeLessThan(container!.y);
	});
});

test.describe('Service detail: a push that was not deployed', () => {
	const notice = (page: Page) => page.getByTestId('refused-push');
	const api = (over: Record<string, unknown> = {}) =>
		serviceFixture({ project: 'shop', name: 'api', refused_push: { at: '2026-12-26T14:02:11.000Z', commit: 'abcdef0123456789' }, ...over });

	test('says when and which commit, and Deploy asks as the Deploy button does', async ({ page, server, admin }) => {
		await mockServiceDetail(page, api({ git: { repo_url: 'https://github.com/acme/api.git', branch: 'main' } }), [deployFixture({ number: 1, active: true, was_live: true })]);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(notice(page)).toContainText('A push from 2026-12-26 14:02 UTC was not deployed (commit abcdef0).');
		await expectNoAxeViolations(page, 'refused push');
		await notice(page).getByRole('button', { name: 'Deploy what was pushed' }).click();
		await expect(dialog(page, 'Build and deploy shop/api?')).toBeVisible();
	});

	test('an app that CI deploys gets no Deploy button, which would put the old image live', async ({ page, server, admin }) => {
		await mockServiceDetail(page, api({ refused_push: { at: '2026-12-26T14:02:11.000Z', commit: 'abcdef0123456789', reason: 'moved' } }), [deployFixture({ number: 1, active: true, was_live: true })]);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(notice(page)).toContainText('was not deployed (commit abcdef0) because the app was being moved. Run the CI job again to deploy it.');
		await expect(notice(page).getByRole('button')).toHaveCount(0);
	});

	test('a moved app says it without a Deploy, and without the commit a push did not name', async ({ page, server, admin }) => {
		await mockServiceDetail(page, api({ state: 'moved', refused_push: { at: '2026-12-26T14:02:11.000Z' } }), []);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(notice(page)).toHaveText(/A push from 2026-12-26 14:02 UTC was not deployed\.$/);
		await expect(notice(page).getByRole('button')).toHaveCount(0);
	});
});

test.describe('Service detail: a newer commit after a start', () => {
	const git = { repo_url: 'https://github.com/acme/api.git', branch: 'main' };
	const found = { checked_at: '2026-12-30T10:02:00Z', host: 'github.com', branch: 'main', commit: 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678' };
	const api = (push_check: Record<string, unknown>) => serviceFixture({ project: 'shop', name: 'api', git, push_check });
	const live = [deployFixture({ number: 1, active: true, was_live: true })];

	test('names the commit, and the question says what runs and what could not be checked', async ({ page, server, admin }) => {
		await mockServiceDetail(page, api({ ...found, rolled_back: true, identity: 'unknown_id' }), live);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		const line = page.getByTestId('newer-commit');
		await expect(line).toContainText('There is a newer commit on main: a1b2c3d. It was not built here. Checked 2026-12-30 10:02 UTC.');
		await expect(line).toContainText('it learns that with the next push');
		await expectNoAxeViolations(page, 'newer commit');
		await line.getByRole('button', { name: 'Deploy the newer commit' }).click();
		const ask = dialog(page, 'Build and deploy shop/api?');
		await expect(ask).toContainText('This builds the newest commit of main: a1b2c3d, or a newer one if there is one.');
		await expect(ask).toContainText('The version that runs now was rolled back to. Deploying replaces it.');
		await expect(ask).toContainText('it learns that with the next push. Look at the commit at your Git host first. Checked 2026-12-30 10:02 UTC.');
	});

	test('another repository at the address: a warning, no commit, and the Deploy question warns too', async ({ page, server, admin }) => {
		await mockServiceDetail(page, api({ checked_at: found.checked_at, host: 'github.com', branch: 'main', warning: 'other', warning_at: found.checked_at }), live);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(page.getByTestId('repo-warning')).toContainText('is not the one that pushed before');
		await expect(page.getByTestId('newer-commit')).toHaveCount(0);
		await expectNoAxeViolations(page, 'repository warning');
		await page.getByRole('button', { name: 'Deploy', exact: true }).click();
		await expect(dialog(page, 'Build and deploy shop/api?')).toContainText('Its name may belong to somebody else now.');
	});

	test('a host that did not answer is named', async ({ page, server, admin }) => {
		await mockServiceDetail(page, api({ checked_at: found.checked_at, host: 'github.com', branch: 'main', problem: 'no_answer' }), live);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await expect(page.getByTestId('push-check-failed')).toContainText('ServerDock could not ask github.com about new commits (no answer).');
	});
});

test.describe('Service detail: the page follows the work started on it', () => {
	const OLD = deployFixture({ number: 1, active: true, was_live: true });
	const NEXT = (status: string, over: Record<string, unknown> = {}) => deployFixture({ number: 2, kind: 'redeploy', status, stage: 'pull', finished_at: undefined, ...over });
	const LIVE = [NEXT('succeeded', { active: true, was_live: true, stage: 'done' }), { ...OLD, active: false }];

	/** A faked service whose answers a test changes as it goes; `asked` counts the reads. */
	async function fake(page: Page) {
		const at = {
			service: serviceFixture({ project: 'shop', name: 'api' }) as Record<string, unknown>,
			deploys: [OLD] as unknown[],
			down: false,
			asked: { get: 0, list: 0, runtime: 0 }
		};
		const answer = (key: 'get' | 'list' | 'runtime', data: () => unknown) => (r: Route) => {
			at.asked[key]++;
			if (at.down) return r.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unavailable', message: 'try later' } }) });
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: data() }) });
		};
		await page.route('**/api/v1/actions/services.get', answer('get', () => at.service));
		await page.route('**/api/v1/actions/deploys.list', answer('list', () => ({ service: 'shop/api', deploys: at.deploys })));
		await page.route('**/api/v1/actions/services.runtime', answer('runtime', () => ({ service: 'shop/api', sampled_at: '2026-12-20T12:23:00Z', containers: [] })));
		return at;
	}
	const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
	const hide = (page: Page, hidden: boolean) =>
		page.evaluate((h) => {
			Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => (h ? 'hidden' : 'visible') });
			document.dispatchEvent(new Event('visibilitychange'));
		}, hidden);
	async function redeploy(page: Page, at: Awaited<ReturnType<typeof fake>>) {
		await mockAction(page, 'services.redeploy', { service: 'shop/api', deploy: 2, status: 'queued' });
		await (await inAppMenu(page, 'Redeploy')).click();
		at.deploys = [NEXT('running'), OLD];
		await dialog(page, /Redeploy shop\/api/).getByRole('button', { name: 'Redeploy' }).click();
		await expect(status(page)).toContainText('Redeploy queued as deploy #2. It runs in the background, and this page follows it.');
	}

	test('a redeploy is followed to live, then nothing more is asked; a form and its focus stay', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
		const at = await fake(page);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/settings?part=source');
		await redeploy(page, at);
		const box = page.getByRole('textbox').first();
		await box.fill('TYPED_BY_HAND');
		at.deploys = LIVE;
		await expect(status(page)).toHaveText('Deploy #2 is live.', { timeout: 10_000 });
		await expect(box).toHaveValue('TYPED_BY_HAND');
		await expect(box).toBeFocused();
		const after = { ...at.asked };
		await page.waitForTimeout(5000);
		expect(at.asked, 'nothing is asked after the end').toEqual(after);
	});

	test('a failed deploy is said with its reason, in the alert, without moving focus', async ({ page, server, admin }) => {
		const at = await fake(page);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		await redeploy(page, at);
		const refresh = narrow(page) ? page.getByRole('button', { name: /^More for / }) : page.getByRole('button', { name: 'Restart', exact: true });
		await refresh.focus();
		at.deploys = [NEXT('failed', { reason: 'the health check did not pass.', app_safe: 'yes' }), OLD];
		await expect(page.locator('main .alerts [role="alert"]')).toContainText('Deploy #2 failed: the health check did not pass.', { timeout: 10_000 });
		await expect(refresh).toBeFocused();
	});

	test('a restart ends only when the server records it: success and failure', async ({ page, server, admin }) => {
		const at = await fake(page);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api');
		await mockAction(page, 'services.restart', { service: 'shop/api', job: 7, status: 'queued' });
		const restart = async () => {
			await (await appAction(page, 'Restart')).click();
			await dialog(page, /Restart shop\/api/).getByRole('button', { name: 'Restart now' }).click();
			await expect(status(page)).toContainText('Restart queued.');
			await expect(status(page)).toContainText('this page follows it');
		};
		await restart();
		// Running containers and no record: nothing is claimed.
		const before = at.asked.get;
		await expect.poll(() => at.asked.get, { timeout: 10_000 }).toBeGreaterThan(before);
		await expect(status(page)).toContainText('Restart queued.');
		const reads = at.asked.runtime;
		at.service = { ...at.service, last_restart: { state: 'succeeded' } };
		await expect(status(page)).toHaveText('Restart finished.', { timeout: 10_000 });
		await expect.poll(() => at.asked.runtime).toBe(reads + 1);

		delete at.service.last_restart;
		await restart();
		at.service = { ...at.service, last_restart: { state: 'failed', reason: 'the app did not pass its health check' } };
		await expect(page.locator('main .alerts [role="alert"]').first()).toContainText('The restart failed: the app did not pass its health check.', { timeout: 10_000 });
	});

	test('work the load already shows is followed; a hidden tab asks nothing', async ({ page, server, admin }) => {
		const at = await fake(page);
		at.deploys = [NEXT('running'), OLD];
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		await expect.poll(() => at.asked.list, { timeout: 10_000 }).toBeGreaterThan(1);
		await expect(status(page)).toHaveText('');
		await hide(page, true);
		await page.waitForTimeout(500);
		const hidden = { ...at.asked };
		at.deploys = LIVE;
		await page.waitForTimeout(5000);
		expect(at.asked, 'nothing is asked while hidden').toEqual(hidden);
		await hide(page, false);
		await expect(status(page)).toHaveText('Deploy #2 is live.');
	});

	test('nothing to follow asks nothing; after errors and after 10 minutes it stops and says to use Refresh', async ({ page, server, admin, allow5xx }) => {
		await page.clock.install();
		const at = await fake(page);
		await signIn(page, server, admin);
		await open(page, server.baseURL, 'shop/api', '/deploys');
		await expect.poll(() => at.asked.runtime).toBe(1);
		const idle = { ...at.asked };
		await page.clock.runFor(60_000);
		expect(at.asked).toEqual(idle);

		await redeploy(page, at);
		allow5xx();
		at.down = true;
		for (let i = 0; i < 6; i++) await page.clock.runFor(2500).then(() => page.waitForTimeout(200));
		await expect(status(page)).toContainText('Status unknown: could not ask how deploy #2 goes. Use Refresh to see.');
		const gaveUp = at.asked.list;
		await page.clock.runFor(60_000);
		expect(at.asked.list).toBe(gaveUp);

		at.down = false;
		await page.getByRole('button', { name: 'Refresh', exact: true }).click();
		await expect(status(page)).toContainText('Updated.');
		await page.clock.fastForward(601_000);
		await expect(status(page)).toContainText('Not following any more: deploy #2 is not finished. Use Refresh to see how it goes.');
		await expect(page.locator('main')).toContainText('Use Refresh to follow a running deploy');
		const capped = at.asked.list;
		await page.clock.runFor(60_000);
		expect(at.asked.list).toBe(capped);
	});
});
