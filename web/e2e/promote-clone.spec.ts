import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, target, test } from './fixtures';
import { seedService } from './seed';
import type { TestServer } from './server';

// Plan 0038, track F: promote the live image to another service, and clone a project. Without Docker the deploy
// stays queued or fails later; what is checked here is what the person reads and what was saved.
test.use({ storageState: { cookies: [], origins: [] } });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const small = await page.locator('main button:visible, main select:visible, main .actions a:visible, dialog[open] button:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}

/** Gives the live deploy what a real one recorded: the whole snapshot and the image id. */
function real(server: TestServer, service: number, image: string, port: number | null) {
	server.sql(
		`INSERT INTO deploys(service_id, number, kind, snapshot_json, image_id, status, committed_at, actor_kind, actor_id, created_at, finished_at) VALUES (?, 5, 'deploy', ?, ?, 'succeeded', 'x', 'user', '1', '2026-12-01T09:00:00.000Z', '2026-12-01T09:00:05.000Z')`,
		service,
		JSON.stringify({ v: 1, image_ref: image, container_port: port, health: { kind: 'tcp', timeout_s: 60, passes: 3 }, strategy: 'blue_green', drain_s: 10, stop_grace_s: 10 }),
		`sha256:${'a'.repeat(64)}`
	);
	server.sql('UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE service_id = ? AND number = 5) WHERE id = ?', service, service);
}

// Queuing a deploy waits up to 10 s for a Docker that is not there.
const slow = { timeout: 20_000 };

test('Promote the live version to another service', async ({ page, server, admin }) => {
	test.setTimeout(90_000); // two deploys are queued, each with that wait
	const live = { number: 1, live: true, wasLive: true };
	real(server, seedService(server, { project: 'staging', name: 'web', image: 'nginx:1.28', containerPort: 8080 }), 'nginx:1.28', 8080);
	seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 8080, deploys: [live] });
	seedService(server, { project: 'shop', name: 'cache', image: 'redis:7', deploys: [live] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/staging/web/deploys`);
	const card = page.getByRole('region', { name: 'Promote this version' });
	await expect(card.getByLabel('Promote to').getByRole('option')).toHaveText(['Choose a service', 'shop/cache', 'shop/web']);
	await sound(page, 'the promote card');

	await card.getByRole('button', { name: 'Promote…' }).click();
	await expect(card.getByLabel('Promote to')).toBeFocused();
	await expect(card.getByLabel('Promote to')).toHaveAccessibleDescription('Choose the service that gets this version.');
	await sound(page, 'the promote card with an error');

	await card.getByLabel('Promote to').selectOption('shop/web');
	await card.getByRole('button', { name: 'Promote…' }).click();
	const ask = page.getByRole('dialog', { name: 'Promote to shop/web?' });
	await expect(ask).toContainText('nginx:1.28 (deploy #5)');
	await expect(ask.getByRole('button', { name: 'Cancel' })).toBeFocused();
	await sound(page, 'the promote dialog');
	await ask.getByRole('button', { name: 'Promote' }).click();
	await expect(card.getByRole('link', { name: 'Follow deploy #2 of shop/web' })).toBeVisible(slow);
	await expect(page.locator('main .alerts [role="status"]').first()).toContainText('It is not live yet.');
	expect(server.query("SELECT image_ref FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop' AND s.name = 'web'")).toEqual([{ image_ref: 'nginx:1.28' }]);

	// Another program: the server asks once more, and Cancel changes nothing.
	const other = async () => {
		await card.getByLabel('Promote to').selectOption('shop/cache');
		await card.getByRole('button', { name: 'Promote…' }).click();
		await page.getByRole('dialog', { name: 'Promote to shop/cache?' }).getByRole('button', { name: 'Promote' }).click();
		return page.getByRole('dialog', { name: 'Replace the program of shop/cache?' });
	};
	let second = await other();
	await expect(second).toContainText('is from another image repository than shop/cache');
	await sound(page, 'the second dialog');
	await second.getByRole('button', { name: 'Cancel' }).click();
	await expect(page.locator('main .alerts [role="status"]').first()).toHaveText('Cancelled. Nothing was promoted.');
	const cache = "SELECT s.image_ref, (SELECT COUNT(*) FROM deploys d WHERE d.service_id = s.id) AS deploys FROM services s WHERE s.name = 'cache'";
	expect(server.query(cache)).toEqual([{ image_ref: 'redis:7', deploys: 1 }]);
	second = await other();
	await second.getByRole('button', { name: 'Replace and deploy' }).click();
	await expect(card.getByRole('link', { name: 'Follow deploy #2 of shop/cache' })).toBeVisible(slow);
	expect(server.query(cache)).toEqual([{ image_ref: 'nginx:1.28', deploys: 2 }]);
});

test('Promote to an app that uses a folder of the server asks for a fresh code, with the right words', async ({ page, server, admin }) => {
	real(server, seedService(server, { project: 'staging', name: 'web', image: 'nginx:1.28', containerPort: 8080 }), 'nginx:1.28', 8080);
	const prod = seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
	server.sql("INSERT INTO service_volumes(service_id, kind, host_path, target, created_at) VALUES (?, 'bind', '/srv/data', '/data', 'x')", prod);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/staging/web/deploys`);
	const card = page.getByRole('region', { name: 'Promote this version' });
	await card.getByLabel('Promote to').selectOption('shop/web');
	expireStepUp(server);
	await card.getByRole('button', { name: 'Promote…' }).click();
	await page.getByRole('dialog', { name: 'Promote to shop/web?' }).getByRole('button', { name: 'Promote' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(step).toContainText('to promote to shop/web');
	expect(server.query("SELECT s.image_ref FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop'")).toEqual([{ image_ref: 'nginx:1.27' }]);
	await expect(step.getByRole('button', { name: 'Promote' })).toBeVisible();
	await sound(page, 'the code for a promote');
	await step.getByRole('textbox').fill(nextCode(admin));
	const go = step.getByRole('button', { name: 'Promote' });
	if (await go.isVisible()) await go.click();
	await expect(card.getByRole('link', { name: 'Follow deploy #2 of shop/web' })).toBeVisible(slow);
	expect(server.query("SELECT s.image_ref FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop'")).toEqual([{ image_ref: 'nginx:1.28' }]);
});

test('Clone a project', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 8080, publicPort: 9000, deploys: [{ number: 1, live: true, wasLive: true }] });
	seedService(server, { project: 'shop', name: 'worker', image: 'nginx:1.27' });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services`);
	await page.getByRole('link', { name: 'Environments of shop' }).click();
	await page.getByRole('link', { name: 'Clone shop as a separate project…' }).click();
	await expect(page.getByRole('heading', { level: 1, name: 'Clone shop' })).toBeFocused();
	await expect(page.getByRole('radio', { name: /^Leave them out/ })).toBeChecked();
	await sound(page, 'the clone form');

	const name = page.getByLabel('Name of the new project');
	await name.fill('shop');
	await page.getByRole('button', { name: 'Clone…' }).click();
	await expect(name).toHaveAttribute('aria-invalid', 'true');
	await sound(page, 'the clone form with an error');

	await name.fill('staging');
	expireStepUp(server);
	await page.getByRole('button', { name: 'Clone…' }).click();
	const code = page.getByRole('dialog');
	await expect(code).toContainText('to clone the project shop');
	await code.getByRole('textbox').first().fill(nextCode(admin));
	const go = code.getByRole('button', { name: 'Clone' });
	if (await go.isVisible()) await go.click();
	await expect(page.getByRole('heading', { name: 'staging was created' })).toBeFocused();
	await expect(page.locator('main')).toContainText('public port 9000');
	await sound(page, 'the result of the clone');
	expect(server.query("SELECT s.name, s.public_port, s.active_deploy_id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'staging' ORDER BY s.name")).toEqual([
		{ name: 'web', public_port: null, active_deploy_id: null },
		{ name: 'worker', public_port: null, active_deploy_id: null }
	]);
	await page.getByRole('link', { name: 'staging/web' }).click();
	await expect(page.getByRole('heading', { level: 1 })).toContainText('web');
});
