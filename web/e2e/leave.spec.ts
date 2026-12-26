// A change of page: nothing read, asked or typed for one page is shown, answered or sent for another, and a secret that is
// shown once is not lost on the way. The pages are moved the way Back does it, without a reload.
import type { Page } from '@playwright/test';
import { expect, signIn, test } from './fixtures';
import { mockDomains } from './domains-helpers';
import { mockAction, mockServiceDetail, seedService, serviceFixture } from './seed';

test.use({ storageState: { cookies: [], origins: [] } });

/** A link followed inside the panel. */
const visit = async (page: Page, path: string) => {
	await page.evaluate((p) => {
		const a = document.createElement('a');
		a.href = p;
		document.querySelector('main')!.append(a);
		a.click();
	}, path);
	await expect(page).toHaveURL((u) => u.pathname + u.search === path);
};
const jump = (page: Page, steps: number) => page.evaluate((n) => history.go(n), steps);

const db = (name: string) => ({ service: `${name}/db`, engine: 'postgres', version: '17', host: 'db', port: 5432, image: 'postgres:17', url: 'postgres://app:<password>@db:5432/app', state: 'running', attached: [] });

test('a database page reached by a jump reads that database and sends what it shows', async ({ page, server, admin }) => {
	await mockAction(page, 'databases.list', { databases: [db('shop'), db('blog')], engines: [] });
	await page.route('**/api/v1/actions/backups.list', (r) => {
		const mine = r.request().postDataJSON().service === 'shop/db';
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { engine: 'postgres', keep: mine ? 30 : 1, schedule: mine ? '0 3 * * *' : '', backups: [], restores: [], restore_test_days: 0, target: false } }) });
	});
	await mockAction(page, 'databases.pooler_get', { service: 'shop/db', present: false, direct_url: 'x', update_available: false, applied: false, direct_holders: [], pooled_holders: [] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	const keep = page.getByLabel(/keep/i).first();
	await expect(keep).toHaveValue('30');
	await visit(page, '/databases');
	await visit(page, '/databases/blog/db');
	await expect(keep).toHaveValue('1');
	await jump(page, -2);
	await expect(page.getByRole('heading', { level: 1 })).toContainText('shop/db');
	await expect(keep).toHaveValue('30');
});

test("a certificate page reached by a jump between two domains reads that domain", async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'web', server: 'web-2', server_status: 'connected' }));
	await mockDomains(page, [
		{ service: 'shop/web', name: 'a.example.com', source: 'upload', state: 'secure', site_certificate: { state: 'requested', requested_at: '2026-12-20T10:00:00Z' } },
		{ service: 'shop/web', name: 'b.example.com', source: 'automatic', state: 'secure' }
	]);
	await mockAction(page, 'certificates.list', { certificates: [] });
	await signIn(page, server, admin);
	const at = (n: string) => `/services/shop/web/domains/${n}.example.com/certificate`;
	const waiting = page.getByText('Waiting for the signed certificate.');
	await page.goto(`${server.baseURL}${at('a')}`);
	await expect(waiting).toBeVisible();
	await visit(page, '/services');
	await visit(page, at('b'));
	await expect(page.getByRole('heading', { level: 1 })).toContainText('b.example.com');
	await expect(waiting).toHaveCount(0);
	await jump(page, -2);
	await expect(page.getByRole('heading', { level: 1 })).toContainText('a.example.com');
	await expect(waiting).toBeVisible();
});

test('a claim asked after a jump names and sends the project and the address that are shown', async ({ page, server, admin }) => {
	await page.route('**/api/v1/actions/templates.status', (r) => {
		const project: string = r.request().postDataJSON().project;
		const state = { service: `${project}/web`, deploy: 'live', live: true, domain: `${project}.example.com` };
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { project, template: 't', web: `${project}/web`, account: 'unclaimed', states: [state], missing: [], installed: 1, available: 1 } }) });
	});
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/templates.claimed', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { account: 'claimed', notice: '' } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/templates/installed/mine`);
	await expect(page.getByRole('link', { name: 'https://mine.example.com' }).first()).toBeVisible();
	await visit(page, '/templates');
	await visit(page, '/templates/installed/other');
	await expect(page.getByRole('link', { name: 'https://other.example.com' }).first()).toBeVisible();
	await jump(page, -2);
	await page.getByRole('button', { name: 'The account is claimed' }).click();
	const ask = page.getByRole('dialog', { name: 'Claim mine?' });
	await expect(ask).toContainText('https://mine.example.com');
	await ask.getByRole('button', { name: 'Claim mine' }).click();
	await expect.poll(() => sent).toEqual([{ project: 'mine', address: 'mine.example.com' }]);
});

test('a question asked by a settings layout closes on Back; new recovery codes on their way hold the page', async ({ page, server, admin }) => {
	let release: () => void = () => undefined;
	const gate = new Promise<void>((resolve) => (release = resolve));
	let made = 0;
	await page.route('**/api/v1/actions/auth.recovery_regenerate', async (r) => {
		made++;
		await gate;
		await r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { codes: ['aaaa-bbbb', 'cccc-dddd'] } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/security/sessions`);
	await expect(page.getByRole('heading', { level: 2 }).first()).toBeVisible();
	await visit(page, '/settings/security/sign-in');
	const open = page.getByRole('button', { name: 'Make new recovery codes…' });
	await open.click();
	const ask = page.getByRole('dialog', { name: 'Make new recovery codes?' });
	await expect(ask).toBeVisible();
	await jump(page, -1);
	await expect(page).toHaveURL(/\/sessions$/);
	await expect(ask).toBeHidden();
	expect(made).toBe(0);

	await visit(page, '/settings/security/sign-in');
	await open.click();
	await ask.getByRole('button', { name: 'Make new codes' }).click();
	await expect.poll(() => made).toBe(1);
	await jump(page, -1);
	await expect(page.locator('main')).toContainText('Wait for the new recovery codes');
	await expect(page).toHaveURL(/\/sign-in$/);
	release();
	await expect(page.getByRole('dialog', { name: 'Your new recovery codes' })).toContainText('aaaa-bbbb');
});

test('an environments question does not stay open on another project', async ({ page, server, admin }) => {
	for (const project of ['alpha', 'beta', 'old']) seedService(server, { project, name: 'web' });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/environments?project=beta`);
	await expect(page.getByRole('heading', { level: 1 })).toContainText('beta');
	await visit(page, '/services/environments?project=alpha');
	await page.getByLabel('Project', { exact: true }).selectOption('old');
	await page.getByLabel('Name of the environment').fill('staging');
	await page.getByRole('button', { name: 'Use as environment…' }).click();
	const ask = page.getByRole('dialog', { name: 'Make old the staging environment of alpha?' });
	await expect(ask).toBeVisible();
	await jump(page, -1);
	await expect(page.getByRole('heading', { level: 1 })).toContainText('beta');
	await expect(ask).toBeHidden();
});
