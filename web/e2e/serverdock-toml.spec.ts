import { callAction, expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { deployGetFixture, mockAction, mockDeployGet, seedService } from './seed';

// Plan 0044 A5: serverdock.toml in the panel. The switch is saved against the real server;
// what a live version took from its file is faked, because without Docker nothing is built.
test.use({ storageState: { cookies: [], origins: [] } });

const live = { commit: '3f2a91c0000000000000000000000000000000aa', keys: ['app.port', 'app.memory'], lowered: [{ key: 'app.memory', file: 1024, used: 128 }] };

test('the switch is saved, and what the live file set is marked beside the saved values', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await callAction(page, server, 'services.create', { project: 'shop', name: 'web', image_ref: '', container_port: 8080, git: { repo_url: 'https://github.com/example/app', branch: 'main' }, deploy: false });
	await page.goto(`${server.baseURL}/services/shop/web/settings`);
	const card = page.getByRole('region', { name: 'Config file (serverdock.toml)' });
	const on = card.getByRole('switch', { name: /Read the file at each build/ });
	await expect(on).toBeChecked();
	await card.getByLabel('File path in the repository').fill('ops/app.toml');
	await card.getByRole('button', { name: 'Save config file' }).click();
	await expect(card.getByRole('status')).toContainText('Saved. It is used by the next build.');
	await expect(card).toContainText('The next build looks for ops/app.toml.');
	await card.getByLabel('File path in the repository').fill('../x');
	await card.getByRole('button', { name: 'Save config file' }).click();
	await expect(card.getByRole('alert')).toBeFocused();
	await on.uncheck();
	await card.getByLabel('File path in the repository').fill('');
	await card.getByRole('button', { name: 'Save config file' }).click();
	await expect(card.getByRole('status')).toContainText('Saved.');
	await page.reload();
	await expect(on).not.toBeChecked();

	await mockAction(page, 'services.config_file', { service: 'shop/web', git: true, enabled: true, path: '', read_at: 'serverdock.toml', live, text: '[app]\nport = 3000\nmemory = "1GB"\n' });
	await page.reload();
	await expect(page.getByLabel('Port your app listens on')).toHaveAccessibleDescription(/From serverdock\.toml in 3f2a91c/);
	await expect(page.getByLabel('Memory limit (MB)')).toHaveAccessibleDescription(/asks for more; this saved value is used/);
	await expect(card.getByTestId('config-live')).toContainText('app.memory: the file asks for 1024 MB, lowered to 128 MB.');
	await card.getByText('Show the file').click();
	await expect(card.getByRole('region', { name: 'serverdock.toml of the live version' })).toContainText('port = 3000');
	await expectNoAxeViolations(page, 'settings with serverdock.toml');
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
});

test('the deploy page says what came from the file and what was lowered', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', deploys: [{ number: 3, status: 'queued' }] });
	await signIn(page, server, admin);
	await mockDeployGet(page, () => ({ ...deployGetFixture(), config_file: live }));
	await page.goto(`${server.baseURL}/services/shop/api/deploys/3`);
	const from = page.getByTestId('deploy-config-file');
	await expect(from).toContainText('app.port, app.memory');
	await expect(from).toContainText('lowered to 128 MB');
	await expectNoAxeViolations(page, 'deploy with serverdock.toml');
});
