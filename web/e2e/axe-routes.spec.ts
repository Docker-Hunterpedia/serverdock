import AxeBuilder from '@axe-core/playwright';
import type { Page } from '@playwright/test';
import { AXE_TAGS, expect, signIn, test } from './fixtures';
import routes from './routes.json' with { type: 'json' };
import { mockServiceDetail, seedThreeServices, serviceFixture } from './seed';
import type { TestServer } from './server';

// Plan 0047 47-F4: axe over every page, in every UI project, from one list (scripts/routes.test.mjs holds the list to
// the route files). A page that needs more than shop/api and shop/worker is seen in its empty or not-found state here;
// its own spec runs axe on it filled.
test.use({ storageState: { cookies: [], origins: [] } });

const inGroup = (group: string) => Object.entries(routes).filter(([, r]) => r.group === group);

/** The pages that send the browser on, on this server: what is looked at is where they lead. */
const REDIRECTS: Record<string, Record<string, string>> = { apps: { '(shell)/services/[project]/[name]/(service)/settings': '/services/shop/api' }, settings: { '(shell)/settings/maintenance': '/settings/backups', '(shell)/settings/servers': '/servers' } };

/** Opens each page and collects what axe finds, so that one run names every page that has something. */
async function sweep(page: Page, server: TestServer, group: string) {
	const found: string[] = [];
	const elsewhere: string[] = [];
	for (const [route, { at }] of inGroup(group)) {
		if (route === '(shell)/databases/[project]/[name]') await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'db', database: true }), []);
		await test.step(route, async () => {
			await page.goto(server.baseURL + at);
			// Some of these redirect in the browser, after the page is there: what is looked at must not depend on which was first.
			const to = REDIRECTS[group]?.[route];
			if (to) await page.waitForURL((url) => url.pathname === to);
			await expect(page.locator('h1').first(), route).toBeAttached();
			await expect(page.getByText(/^Loading\b/), route).toHaveCount(0);
			// A page that sends the browser elsewhere would not have been looked at.
			if (new URL(page.url()).pathname !== at) elsewhere.push(`${route} -> ${new URL(page.url()).pathname}`);
			await page.evaluate(() => window.scrollTo(0, 0));
			const { violations } = await new AxeBuilder({ page }).withTags(AXE_TAGS).analyze();
			for (const v of violations) found.push(`${route}: ${v.id} (${v.impact}): ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`);
		});
	}
	expect(found, 'axe violations').toEqual([]);
	expect(elsewhere, 'pages that sent the browser elsewhere').toEqual(Object.entries(REDIRECTS[group] ?? {}).map(([route, to]) => `${route} -> ${to}`));
}

for (const group of ['apps', 'create', 'server', 'settings']) {
	test(`axe on every page: ${group}`, async ({ page, server, admin, allow5xx }) => {
		test.setTimeout(180_000);
		allow5xx(); // this server has no Docker: the pages that need it say so
		seedThreeServices(server);
		await signIn(page, server, admin);
		await sweep(page, server, group);
	});
}

test('axe on every page: signed out', async ({ page, server }) => {
	test.setTimeout(120_000);
	// /setup is the page before the first run, the others after it.
	const found: string[] = [];
	const look = async (route: string, at: string) => {
		await page.goto(server.baseURL + at);
		await expect(page.locator('h1').first(), route).toBeAttached();
		const { violations } = await new AxeBuilder({ page }).withTags(AXE_TAGS).analyze();
		for (const v of violations) found.push(`${route}: ${v.id} (${v.impact}): ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`);
	};
	await look('(auth)/setup', routes['(auth)/setup'].at);
	await server.firstRun();
	for (const [route, { at }] of inGroup('out')) if (route !== '(auth)/setup') await look(route, at);
	expect(found, 'axe violations').toEqual([]);
});
