import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test, inAppMenu } from './fixtures';
import { deployFixture, deployGetFixture, mockAction, mockDeployLog, seedService, serviceFixture, stageRows } from './seed';
import type { TestServer } from './server';

// Plan 0067, part 2: a memory limit below what the app used, in the Resources form and in the deploy dialogs. A test
// server measures nothing, so the warning is answered here; the numbers themselves are tested in Go.
test.use({ storageState: { cookies: [], origins: [] } });

const REF = 'shop/api';
const WARNING = 'The limit is 256 MB, and this app used up to 412 MB on 28 December. With this limit it may be stopped for using too much memory.';
const warned = { memory_mb: 256, recent_memory_mb: 412, warnings: [{ code: 'memory_below_use', message: WARNING }] };
const GIT = { repo_url: 'https://github.com/example/api', branch: 'main', auto_deploy: false, dockerfile: 'Dockerfile', kind: 'git', method: 'dockerfile' };

type App = { over: Record<string, unknown> };

/** Answers services.get with what the test says, and records what is asked to change. */
async function fake(page: Page, server: TestServer, app: App) {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
	const service = () => serviceFixture({ project: 'shop', name: 'api', image_ref: 'nginx:1.27', active_deploy: 1, ...app.over });
	await page.route('**/api/v1/actions/services.get', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: service() }) }));
	await mockAction(page, 'system.docker', { available: true, mem_total_mb: 1024, ncpu: 2 });
	const sent: string[] = [];
	await page.route(/\/api\/v1\/actions\/(services\.set_resources|services\.deploy|services\.redeploy|builds\.start)$/, (r) => {
		const name = new URL(r.request().url()).pathname.split('/').pop()!;
		sent.push(name);
		if (name === 'services.set_resources') app.over = (r.request().postDataJSON() as { memory_mb: number }).memory_mb < 412 ? warned : { memory_mb: 512, recent_memory_mb: 412, warnings: [] };
		const data = name === 'services.set_resources' ? { service: service(), applied: true, notice: 'Saved. Deploy to apply.' } : name === 'builds.start' ? { build: 2, status: 'queued' } : { service: REF, deploy: 2, job: 1, status: 'queued' };
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
	});
	return sent;
}

const dialog = (page: Page) => page.getByRole('dialog');
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test('Resources: saving works, the warning is read with "Saved" above Deploy now, and one click still deploys', async ({ page, server, admin }) => {
	const sent = await fake(page, server, { over: {} });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/${REF}/settings?part=resources`);
	await expect(page.getByRole('heading', { name: 'Resources', level: 2, exact: true })).toBeVisible();
	await expect(page.getByRole('link', { name: /Guide to a limit below/ })).toHaveAttribute('href', /\/docs\/guides\/why-a-deploy-failed\/#a-limit-below-what-the-app-used$/);
	await expect(page.getByText(WARNING)).toHaveCount(0);
	await page.getByLabel('Memory limit (MB)').fill('256');
	await page.getByRole('button', { name: 'Save resources' }).click();
	// One region: what a screen reader is told holds both, and the keyboard is there.
	const status = page.getByRole('status').filter({ hasText: 'Saved. The limits apply at the next deploy: memory 256 MB' });
	await expect(status).toContainText(WARNING);
	await expect(status).toBeFocused();
	// Someone who tabs to the field hears it, also on a later visit, and it is no error.
	await expect(page.getByLabel('Memory limit (MB)')).toHaveAccessibleDescription(/used up to 412 MB/);
	await expect(page.getByLabel('Memory limit (MB)')).not.toHaveAttribute('aria-invalid', 'true');
	await expect(page.getByLabel('Memory limit (MB)')).toHaveValue('256');
	await expectNoAxeViolations(page, 'resources with the memory warning');
	await noScroll(page);
	await page.getByRole('button', { name: 'Deploy now' }).click();
	await expect.poll(() => sent).toEqual(['services.set_resources', 'services.redeploy']);
	await expect(dialog(page)).toHaveCount(0);
	// A limit at or above what was used takes the warning away.
	await page.getByLabel('Memory limit (MB)').fill('512');
	await page.getByRole('button', { name: 'Save resources' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'memory 512 MB' })).toBeVisible();
	await expect(page.getByText(WARNING)).toHaveCount(0);
});

const open = async (page: Page, button: string) => {
	// Redeploy is behind the "⋯" of the app's page.
	await (button === 'Redeploy' ? await inAppMenu(page, button) : page.getByRole('button', { name: button, exact: true })).click();
	await expect(dialog(page)).toBeVisible();
};

test('The dialogs of Deploy and Redeploy say it, and the button keeps its name', async ({ page, server, admin }) => {
	const app: App = { over: warned };
	const sent = await fake(page, server, app);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/${REF}`);
	for (const button of ['Deploy', 'Redeploy']) {
		await open(page, button);
		await expect(dialog(page)).toContainText(WARNING);
		await expect(dialog(page).getByRole('button', { name: button, exact: true })).toBeVisible();
		await expectNoAxeViolations(page, `the ${button} dialog with the memory warning`);
		await page.keyboard.press('Escape');
		await expect(dialog(page)).toHaveCount(0);
	}
	expect(sent).toEqual([]);
	// Without a warning from the server, nothing of it.
	app.over = { memory_mb: 256 };
	await page.reload();
	for (const button of ['Deploy', 'Redeploy']) {
		await open(page, button);
		await expect(dialog(page)).not.toContainText('used up to');
		await page.keyboard.press('Escape');
	}
});

test('The Build and deploy dialog says it', async ({ page, server, admin }) => {
	await fake(page, server, { over: { ...warned, git: GIT } });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/${REF}`);
	await open(page, 'Deploy');
	await expect(dialog(page)).toContainText('Builds the newest commit of main');
	await expect(dialog(page)).toContainText(WARNING);
	await expect(dialog(page).getByRole('button', { name: 'Build and deploy' })).toBeVisible();
});

test("The Redeploy dialog of a deploy's page says it", async ({ page, server, admin }) => {
	await fake(page, server, { over: warned });
	await mockAction(page, 'deploys.list', { service: REF, deploys: [deployFixture({ number: 1, active: true, was_live: true })] });
	await mockAction(page, 'deploys.get', deployGetFixture({ deploy: { number: 1, status: 'succeeded', active: true, was_live: true }, stages: stageRows('blue_green', 9, 'ok') }));
	await mockDeployLog(page, { text: 'log line\n' });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/${REF}/deploys/1`);
	await page.getByTestId('redeploy').click();
	await expect(dialog(page)).toContainText(WARNING);
});
