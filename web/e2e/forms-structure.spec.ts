import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { dom, mockDomains } from './domains-helpers';
import { seedService } from './seed';

// Plan 0016 batch E: New service, Environment and Domains keep one h1, no skipped levels, links (not tabs) for the
// service sections, and the chosen kind is said by a radio.
test.use({ storageState: { cookies: [], origins: [] } });

/** The heading levels in main, in order. */
async function outline(page: Page): Promise<number[]> {
	return page.getByRole('main').getByRole('heading').evaluateAll((els) => els.map((e) => Number(e.tagName[1])));
}
function expectNoSkips(levels: number[]) {
	expect(levels.filter((l) => l === 1), 'one h1').toHaveLength(1);
	expect(levels[0]).toBe(1);
	for (let i = 1; i < levels.length; i++) expect(levels[i] - levels[i - 1], `level step at ${i}: ${levels.join(',')}`).toBeLessThanOrEqual(1);
}

test('New service: five kinds as links with the current one marked; Git shows its own fields and keeps what was typed', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/new`);
	const kinds = page.getByRole('navigation', { name: 'What to add' });
	await expect(kinds.getByRole('link')).toHaveCount(5);
	await expect(kinds.getByRole('link', { name: /^Docker image/ })).toHaveAttribute('aria-current', 'page');
	await page.getByLabel('Name', { exact: true }).fill('site');
	await kinds.getByRole('link', { name: /^Git repository/ }).click();
	await expect(page.getByRole('heading', { name: 'Deploy from a git repository', level: 1 })).toBeVisible();
	await expect(kinds.getByRole('link', { name: /^Git repository/ })).toHaveAttribute('aria-current', 'page');
	await expect(page.getByLabel('Name', { exact: true })).toHaveValue('site');
	await expect(page.getByLabel('Image', { exact: true })).toHaveCount(0);
	await page.getByRole('button', { name: 'Create and deploy' }).click();
	await expect(page.locator('#f-repo-error')).toBeVisible(); // an empty address is refused before anything is sent
	const sent = page.waitForRequest('**/api/v1/actions/services.create');
	await page.route('**/api/v1/actions/services.create', (r) => r.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ error: { code: 'invalid_input', message: 'git: the repository could not be read' } }) }));
	await page.getByLabel('Repository address').fill('https://github.com/example/site');
	await page.getByRole('button', { name: 'Create and deploy' }).click();
	expect((await sent).postDataJSON()).toMatchObject({ project: 'default', name: 'site', image_ref: '', deploy: true, git: { repo_url: 'https://github.com/example/site', branch: 'main' } });
	await expect(page.locator('#f-repo-error')).toContainText('could not be read');
	await expectNoAxeViolations(page, 'New service, git');
	await kinds.getByRole('link', { name: /^Docker image/ }).click();
	await expect(page.getByLabel('Image', { exact: true })).toBeVisible();
	expectNoSkips(await outline(page));
	await expect(page.getByRole('tab')).toHaveCount(0);
	await expect(page.locator('main').getByRole('region')).toHaveCount(0); // the shell's Appearance section is outside main
	await expectNoAxeViolations(page, 'New service, restyled');
});

test('Environment and Domains: one h1, no skipped levels, section links and not tabs', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/environment`);
	await expect(page.getByRole('heading', { name: 'Environment variables', level: 2 })).toBeVisible();
	await expect(page.getByTestId('env-intro')).toBeVisible();
	expectNoSkips(await outline(page));
	await expect(page.getByRole('tab')).toHaveCount(0);
	const nav = page.getByRole('navigation', { name: 'Service sections' });
	await expect(nav.getByRole('link', { name: 'Environment' })).toHaveAttribute('aria-current', 'page');

	await mockDomains(page, [dom({ name: 'shop.example.com', state: 'secure', primary: true })]);
	await page.goto(`${server.baseURL}/services/shop/api/domains`);
	await expect(page.getByRole('heading', { name: 'Domains', level: 2 })).toBeVisible();
	await expect(page.getByRole('link', { name: 'Details for shop.example.com' }).first()).toBeVisible();
	expectNoSkips(await outline(page));
	await expect(page.getByRole('tab')).toHaveCount(0);
	await expect(nav.getByRole('link', { name: 'Domains' })).toHaveAttribute('aria-current', 'true');
	await expect(page.getByRole('navigation', { name: 'Domains pages' }).getByRole('link', { name: 'Domains' })).toHaveAttribute('aria-current', 'page');
});

test('Domain pages: one h1, no skipped levels, a breadcrumb that ends on the page', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
	await signIn(page, server, admin);
	await mockDomains(page, [dom({ name: 'shop.example.com', state: 'secure', primary: true })]);
	for (const path of ['', '/certificate']) {
		await page.goto(`${server.baseURL}/services/shop/api/domains/shop.example.com${path}`);
		await expect(page.getByRole('navigation', { name: 'Breadcrumb' }).locator('[aria-current="page"]')).toBeVisible();
		expectNoSkips(await outline(page));
	}
	await mockDomains(page, []);
	await page.goto(`${server.baseURL}/services/shop/api/domains/new`);
	await expect(page.getByRole('heading', { name: 'Add domain', level: 1 })).toBeVisible();
	expectNoSkips(await outline(page));
	await expectNoAxeViolations(page, 'Add domain, restyled');
});

// Plan 0025 D5: a field error has no icon (red text, a red 2 px border, aria-invalid, aria-describedby); the summary box has the
// error icon, a single link is inline after the message and two or more are a list.
test('field errors: no icon, red text and border, described; the summary has the error icon and an inline single link', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/new`);
	await page.getByLabel('Project', { exact: true }).fill('Bad Project');
	await page.getByLabel('Name', { exact: true }).fill('Bad Name');
	await page.getByText('Advanced', { exact: true }).click();
	await page.getByLabel('Public port (optional)').fill('80');
	await page.getByRole('button', { name: 'Create and deploy' }).click();
	const alert = page.getByRole('alert').filter({ hasText: 'need fixing' });
	await expect(alert).toBeFocused();
	await expect(alert.locator('[data-icon="error"]')).toHaveCount(1);
	await expect(alert.locator('ul a')).toHaveCount(4); // two or more links: a list
	const red = await page.evaluate(() => {
		const probe = document.createElement('span');
		probe.style.color = 'var(--red)';
		document.body.append(probe);
		const c = getComputedStyle(probe).color;
		probe.remove();
		return c;
	});
	for (const id of ['f-project', 'f-name', 'f-image', 'f-public-port']) {
		const input = page.locator(`#${id}`);
		const error = page.locator(`#${id}-error`);
		await expect(error.locator('svg, [data-icon]')).toHaveCount(0);
		await expect(error).toHaveCSS('color', red);
		await expect(input).toHaveAttribute('aria-invalid', 'true');
		await expect(input).toHaveCSS('border-top-color', red);
		await expect(input).toHaveCSS('border-top-width', '2px');
		expect(await input.getAttribute('aria-describedby')).toContain(`${id}-error`);
	}
	await expectNoAxeViolations(page, 'New service, red field errors');
	// One problem left: one link, drawn inline after the message and not as a list.
	await page.getByLabel('Project', { exact: true }).fill('shop');
	await page.getByLabel('Name', { exact: true }).fill('web');
	await page.locator('#f-image').fill('nginx:1.27');
	await page.getByRole('button', { name: 'Create and deploy' }).click();
	const one = page.getByRole('alert').filter({ hasText: 'Public port' });
	await expect(one.locator('p a')).toHaveCount(1);
	await expect(one.locator('ul')).toHaveCount(0);
	await expectNoAxeViolations(page, 'New service, one inline link');
	await one.locator('p a').click();
	await expect(page.locator('#f-public-port')).toBeFocused();
});
