import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test, rowButton } from './fixtures';

// Plans 0059 and 0061: ShieldDock's security pages. A test server downloads nothing, so the
// reads are answered here.
test.use({ storageState: { cookies: [], origins: [] } });

const vulns = { on: true, state: 'ok', checking: false, packages: 643, used_known: true, updates_known: true, pending: 4, counts: { total: 2, used: 1, critical: 0, high: 1, fixable: 1 }, not_checked_count: 0 };
const item = { id: 'CVE-2026-31431', source: 'linux', installed: '6.8.0-90.91', fixed: '6.8.0-100.100', priority: 'high', used: true, action: 'update_waiting', summary: 'A flaw in the kernel.' };

async function fake(page: Page, answers: Record<string, unknown>) {
	await page.route(/\/api\/v1\/actions\/(security|dependencies)\./, (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop()!;
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: answers[name] ?? { queued: true } }) });
	});
}
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

const ANSWERS = {
	'security.status': { on: true, dates_from: '2026-12-21', sources: [], vulnerabilities: vulns, end_of_support: [{ kind: 'app', project: 'shop', name: 'web', product: 'nodejs', version: '20', state: 'ended', date: '2026-04-30' }] },
	'security.vulnerabilities': { vulnerabilities: vulns, more: 0, items: [item] },
	'dependencies.status': { apps: [{ service: 'shop/web', on: false, state: 'off', deploy: 4 }] }
};

test.describe('The security pages', () => {
	for (const [path, heading, seen, guide] of [
		['vulnerabilities', 'Vulnerabilities', 'CVE-2026-31431', 'vulnerabilities'],
		['end-of-support', 'End of support', 'shop/web', 'end-of-support'],
		['dependencies', 'App dependencies', 'shop/web', 'app-dependencies']
	]) {
		test(`${path}: it fits, axe finds nothing and the Guide is there`, async ({ page, server, admin }) => {
			await fake(page, ANSWERS);
			await signIn(page, server, admin);
			await page.goto(`${server.baseURL}/shield/${path}`);
			await expect(page.getByRole('heading', { level: 1, name: heading })).toBeVisible();
			await expect(page.getByText(seen).filter({ visible: true }).first()).toBeVisible();
			await expect(page.locator('#main').getByRole('link', { name: /Guide/ })).toHaveAttribute('href', new RegExp(`/docs/guides/${guide}/$`));
			await noScroll(page);
			await expectNoAxeViolations(page, path);
		});
	}

	test('A list that could not be renewed is said, also while the state is ok', async ({ page, server, admin }) => {
		const line = "CISA's list of problems used in attacks could not be renewed: refused. The one in use is from 28 December 2026.";
		await fake(page, { 'security.vulnerabilities': { vulnerabilities: { ...vulns, source_errors: [line] }, more: 0, items: [item] } });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/vulnerabilities`);
		await expect(page.getByText(line)).toBeVisible();
		await noScroll(page);
	});

	test('The overview does not wait for the card that asks Docker', async ({ page, server, admin }) => {
		let release = () => {};
		const hung = new Promise<void>((r) => (release = r));
		await fake(page, ANSWERS);
		await page.route(/\/api\/v1\/actions\/security\.status/, async (route) => {
			await hung;
			await route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: ANSWERS['security.status'] }) });
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		await expect(page.getByTestId('host-checks')).toBeVisible();
		await expect(page.getByTestId('security-lists')).toContainText('Loading');
		release();
		await expect(page.getByTestId('security-lists')).toContainText('End of support');
	});

	test('An unknown answer never reads as no problems', async ({ page, server, admin }) => {
		const unknown = { on: true, state: 'unknown', reason: 'The list is old.', checking: false, packages: 0, used_known: false, updates_known: false, not_checked_count: 0 };
		await fake(page, { 'security.vulnerabilities': { vulnerabilities: unknown, more: 0, items: [] } });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/vulnerabilities`);
		await expect(page.getByTestId('unknown')).toContainText('The list is old.');
		await expect(page.getByText('That does not mean there are no problems.')).toBeVisible();
		await expect(page.getByText(/No known problems/)).toHaveCount(0);
	});

	const refusal = { status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'refused' } }) };

	test('a change that is refused leaves the focus on the error', async ({ page, server, admin, problems }) => {
		await fake(page, { ...ANSWERS, 'dependencies.status': { apps: [{ service: 'shop/web', on: true, state: 'ok', deploy: 4 }] } });
		await page.route(/\/api\/v1\/actions\/(security\.check|dependencies\.check)/, (r) => r.fulfill(refusal));
		await signIn(page, server, admin);
		for (const path of ['vulnerabilities', 'dependencies']) {
			await page.goto(`${server.baseURL}/shield/${path}`);
			const check = page.getByRole('button', { name: /^Check now/ }).filter({ visible: true });
			await (path === 'dependencies' ? rowButton(page, check, 'shop/web', 'Check now').press() : check.click());
			const alert = page.getByRole('alert').filter({ hasText: 'Nothing was changed.' });
			await expect(alert).toBeFocused();
			// also after the button is usable again
			await page.waitForTimeout(300);
			await expect(alert).toBeFocused();
		}
		problems.splice(0, problems.length, ...problems.filter((p) => !p.includes('.check') && !p.includes('409')));
	});

	test('large text at 320 px does not make vulnerabilities scroll sideways', async ({ page, server, admin }) => {
		await fake(page, { 'security.vulnerabilities': { vulnerabilities: vulns, more: 0, items: [{ ...item, installed: '3.0.13-0ubuntu3.5' }] } });
		await page.setViewportSize({ width: 320, height: 568 });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/vulnerabilities`);
		await expect(page.getByRole('button', { name: 'Check now' })).toBeVisible();
		await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
		await noScroll(page);
	});

	test('Switching an app on says what is sent, by keyboard, and Cancel sends nothing', async ({ page, server, admin }) => {
		await fake(page, ANSWERS);
		const sent: string[] = [];
		page.on('request', (r) => r.url().includes('dependencies.set') && sent.push(r.url()));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/dependencies`);
		await page.getByRole('button', { name: /^Turn on/ }).focus();
		await page.keyboard.press('Enter');
		const dlg = page.getByRole('dialog');
		await expect(dlg).toContainText('OSV.dev, a public database run by Google');
		await expect(dlg).toContainText('the one at the root of the repository is used');
		await expect(dlg).toContainText('Poetry');
		await expect(dlg).toContainText('their names must stay secret, leave this off');
		await expect(dlg.getByRole('textbox', { name: /^Never send names that begin with/ })).toBeVisible();
		await expectNoAxeViolations(page, 'turn on the dependency check');
		await page.keyboard.press('Escape');
		await expect(dlg).toBeHidden();
		expect(sent).toHaveLength(0);
	});

	test('A row says what to do, and what is not known is never shown as 0', async ({ page, server, admin }) => {
		const state = { ...vulns, used_known: false, updates_known: false };
		await fake(page, { 'security.vulnerabilities': { vulnerabilities: state, more: 0, items: [{ ...item, used: false, action: 'restart' }] } });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/vulnerabilities`);
		const chip = page.getByRole('button', { name: /^Used in attacks/ });
		await expect(chip).toHaveAccessibleName(/unknown/);
		await chip.click();
		await expect(page.getByText('This is not known, so none can be listed.')).toBeVisible();
		await page.getByRole('button', { name: /^All/ }).click();
		await page.getByRole('button', { name: /^Details/ }).filter({ visible: true }).click();
		await expect(page.getByRole('dialog')).toContainText('Restart the server to start using the fixed version.');
		await expectNoAxeViolations(page, 'vulnerability details');
	});

	test('A harmful package says what to do at once', async ({ page, server, admin }) => {
		const app = { service: 'shop/web', on: true, state: 'ok', deploy: 4, packages: 3, left_out: 0, counts: { total: 1, harmful: 1, critical_high: 0 } };
		const found = { id: 'MAL-2026-1', ecosystem: 'npm', package: 'bad', version: '1.0.0', harmful: true, link: 'https://osv.dev/vulnerability/MAL-2026-1' };
		await fake(page, { 'dependencies.status': { apps: [app] }, 'dependencies.findings': { app, items: [found], more: 0 } });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/dependencies`);
		await page.getByRole('button', { name: /^Details/ }).filter({ visible: true }).click();
		const dlg = page.getByRole('dialog');
		await expect(dlg).toContainText('commit the new lock file and deploy');
		await expect(dlg).toContainText('Remove this package now.');
		await expectNoAxeViolations(page, 'dependency details');
	});

	test('The names that stay here are sent with the switch', async ({ page, server, admin }) => {
		await fake(page, ANSWERS);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/dependencies`);
		await page.getByRole('button', { name: /^Turn on/ }).click();
		const dlg = page.getByRole('dialog');
		await dlg.getByRole('textbox').fill('@acme/, git.acme.test/');
		const request = page.waitForRequest(/dependencies\.set/);
		await dlg.getByRole('button', { name: 'Turn on and send names' }).click();
		expect((await request).postDataJSON()).toMatchObject({ on: true, never_send: ['@acme/', 'git.acme.test/'] });
	});
});
