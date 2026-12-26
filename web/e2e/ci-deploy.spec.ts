import { createHmac } from 'node:crypto';
import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, test } from './fixtures';
import { seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0045 F: Service > Builds, "Build in GitHub Actions". No Docker is needed: the hook, the workflow and the
// refusal of a delivery are the server's own.
test.use({ storageState: { cookies: [], origins: [] } });

const IMAGE = 'ghcr.io/acme/web';
const noHScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

async function open(page: Page, server: TestServer, admin: Admin, image: string) {
	seedService(server, { project: 'shop', name: 'web', image, containerPort: 8080 });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/web/builds`);
	await expect(page.getByRole('heading', { name: 'Source', level: 2 })).toBeVisible();
}

test('the steps in order: image, hook with its secret, what to build, environment, secrets, file', async ({ page, context, browserName, server, admin }) => {
	await open(page, server, admin, 'nginx:1.27');
	await page.getByRole('button', { name: 'Build in GitHub Actions' }).click();
	const card = page.getByTestId('card-ci');
	await expect(card.getByRole('heading', { name: 'Build in GitHub Actions' })).toBeFocused();
	await expect(card.getByTestId('ci-hook')).toContainText('Not set up');
	await expect(card.getByRole('button', { name: 'Make hook' })).toHaveAccessibleDescription('First do step 1.');
	await expect(card.getByRole('button', { name: 'Write the workflow' })).toHaveAttribute('aria-disabled', 'true');
	await expectNoAxeViolations(page, 'the CI steps, nothing done');
	await noHScroll(page);
	await card.getByRole('button', { name: 'Close the steps' }).click();
	await expect(page.getByRole('status').filter({ hasText: /^Steps closed\.$/ })).toBeVisible();
	await page.getByRole('button', { name: 'Build in GitHub Actions' }).click();

	await expect(card.locator('ol.steps')).toHaveAttribute('role', 'list');
	await expect(card.locator('ol.steps > li').first().getByTestId('ci-private')).toBeVisible();
	// Writing before step 1 sends nothing.
	let written = 0;
	page.on('request', (r) => void (r.url().endsWith('/api/v1/actions/ci.workflow') && written++));
	await card.getByRole('button', { name: 'Write the workflow' }).focus();
	await page.keyboard.press('Enter');
	await expect(page.getByRole('status').filter({ hasText: 'First do step 1.' })).toBeVisible();
	expect(written).toBe(0);
	// A wrong name says so at the field.
	await card.getByLabel('Image').fill('ghcr.io/Acme/Shop:latest');
	await card.getByRole('button', { name: 'Save image' }).click();
	await expect(card.getByLabel('Image')).toBeFocused();
	await expect(card.getByLabel('Image')).toHaveAttribute('aria-invalid', 'true');
	await expect(card.getByLabel('Image')).toHaveAccessibleDescription(/with its name in lowercase/);

	await card.getByLabel('Image').fill(`${IMAGE}:latest`);
	await card.getByRole('button', { name: 'Save image' }).click();
	await expect(card.getByTestId('ci-image-done')).toContainText(IMAGE);
	await expect(card.getByRole('heading', { name: /^1\. / })).toBeFocused();
	await expect(page.getByRole('status').filter({ hasText: 'The first run on GitHub makes this image; do not deploy before it.' })).toBeVisible();

	await expireStepUp(server);
	await card.getByRole('button', { name: 'Make hook' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(step).toContainText('to make the deploy hook of shop/web');
	await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
	await step.getByRole('button', { name: 'Make hook' }).click();
	const box = card.getByTestId('ci-secret');
	await expect(box.getByRole('heading', { name: 'Hook secret' })).toBeFocused();
	const secret = (await box.locator('code').innerText()).trim();
	expect(secret).toMatch(/^sdci_[0-9a-f]{64}$/);
	await expect(card.getByTestId('ci-hook')).toContainText('Set up');
	await expect(card.getByTestId('ci-last')).toHaveText('None yet');

	// The secret is not shown again: the page is not left before it is marked as saved.
	await page.getByRole('link', { name: 'Deploys', exact: true }).first().click();
	await expect(page.getByRole('status').filter({ hasText: 'Tick "I have saved the secret"' })).toBeVisible();
	await expect(page).toHaveURL(/\/builds$/);
	// The box comes into view, also when the refusal was said before.
	await expect(box.getByRole('heading', { name: 'Hook secret' })).toBeFocused();
	await box.getByRole('checkbox').focus();
	await page.getByRole('link', { name: 'Deploys', exact: true }).first().click();
	await expect(box.getByRole('heading', { name: 'Hook secret' })).toBeFocused();
	if (browserName === 'chromium') await context.grantPermissions(['clipboard-read', 'clipboard-write']);
	await box.getByRole('button', { name: 'Copy secret' }).click();
	await expect(box.getByText('Copied', { exact: true })).toBeVisible();
	await expect(box).toContainText(secret);
	// A Refresh that fails keeps the secret and its checkbox where they are.
	await page.route('**/api/v1/actions/image_hooks.get', (route) => route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'the panel is restarting' } }) }));
	await page.getByRole('button', { name: 'Refresh', exact: true }).first().click();
	await expect(card).toContainText('Status unknown: could not read the deploy hook.');
	await expect(box).toContainText(secret);
	await expect(box.getByRole('checkbox', { name: 'I have saved the secret' })).toBeVisible();
	await page.unroute('**/api/v1/actions/image_hooks.get');
	await card.getByRole('button', { name: 'Try again' }).click();
	await expect(card).not.toContainText('Status unknown');
	await expectNoAxeViolations(page, 'the CI steps, secret shown');
	await noHScroll(page);
	await box.getByRole('checkbox', { name: 'I have saved the secret' }).check();
	await box.getByRole('button', { name: 'Hide the secret' }).click();
	await expect(box).toHaveCount(0);
	await expect(card.getByRole('heading', { name: /^2\. / })).toBeFocused();

	await card.getByRole('button', { name: 'Write the workflow' }).click();
	await expect(card.getByTestId('ci-file')).toHaveText('.github/workflows/serverdock-shop.web.yml');
	await expect(card).toContainText('new environment named serverdock-shop.web.');
	await expect(card).toContainText('add the branch main.');
	await expect(card).toContainText('SERVERDOCK_HOOK_URL');
	await expect(card).toContainText('SERVERDOCK_HOOK_SECRET');
	await expect(card.getByTestId('ci-url')).toContainText(`${new URL(server.baseURL).origin}/api/v1/hooks/`);
	const file = card.getByRole('region', { name: 'Workflow file' });
	await expect(file).toContainText(`IMAGE: "${IMAGE}"`);
	await expect(file).not.toContainText(secret);
	await expect(card.getByTestId('ci-private')).toContainText('credential for ghcr.io');
	const download = page.waitForEvent('download');
	await card.getByRole('button', { name: 'Download the file' }).click();
	expect((await download).suggestedFilename()).toBe('serverdock-shop.web.yml');
	await expect(card.getByText('Download started', { exact: true })).toBeVisible();
	await card.getByRole('button', { name: 'Copy the text' }).click();
	await expect(card.getByText('Copied', { exact: true })).toBeVisible();
	await card.getByRole('button', { name: 'Copy address' }).click();
	await expect(card.getByText('Copied', { exact: true })).toBeVisible();
	// The warnings come before the file they are about.
	const text = await card.innerText();
	expect(text.indexOf('What ServerDock cannot check')).toBeLessThan(text.indexOf('6. Save the workflow file'));
	// A changed input takes the old file away.
	await card.getByLabel('Branch').fill('release');
	await expect(card.getByTestId('ci-file')).toHaveCount(0);
	await expect(card).toContainText('What to build changed: write the workflow again.');
	await card.getByRole('button', { name: 'Write the workflow' }).click();
	await expect(card).toContainText('add the branch release.');
	await expectNoAxeViolations(page, 'the CI steps, workflow written');
	await noHScroll(page);

	// Opened again, the page shows the mode by itself, and no secret.
	await page.reload();
	await expect(page.getByTestId('source-ci')).toContainText('A deploy hook for GitHub Actions is set up');
	await expect(page.getByTestId('card-ci').getByTestId('ci-hook')).toContainText('Set up');
	await expect(page.getByTestId('card-ci').getByRole('heading', { name: 'Build in GitHub Actions' })).not.toBeFocused();
	await expect(page.getByTestId('ci-secret')).toHaveCount(0);
});

test('a refused request is said with its reason; building here again deletes the hook', async ({ page, server, admin }) => {
	await open(page, server, admin, `${IMAGE}:latest`);
	await page.getByRole('button', { name: 'Build in GitHub Actions' }).click();
	const card = page.getByTestId('card-ci');
	// The sign-in is fresh, so no code is asked.
	await card.getByRole('button', { name: 'Make hook' }).click();
	const secret = (await card.getByTestId('ci-secret').locator('code').innerText()).trim();
	await card.getByRole('checkbox', { name: 'I have saved the secret' }).check();
	await card.getByRole('button', { name: 'Write the workflow' }).click();
	const url = (await card.getByTestId('ci-url').innerText()).trim();

	const body = JSON.stringify({ image: `ghcr.io/acme/other@sha256:${'a'.repeat(64)}` });
	const ts = String(Math.floor(Date.now() / 1000));
	const signature = createHmac('sha256', secret).update(`${ts}.run-0001.${body}`).digest('hex');
	const sent = await page.request.post(url, {
		data: body,
		headers: { 'Content-Type': 'application/json', 'X-ServerDock-Timestamp': ts, 'X-ServerDock-Delivery': 'run-0001', 'X-ServerDock-Signature': `sha256=${signature}` }
	});
	expect(sent.status()).toBeLessThan(500);
	await page.getByRole('button', { name: 'Refresh', exact: true }).first().click();
	await expect(card.getByTestId('ci-refused')).toContainText("not of this app's repository");
	await expect(card.getByTestId('ci-last')).not.toHaveText('None yet');
	await expectNoAxeViolations(page, 'the CI steps, a refusal');
	await noHScroll(page);

	await card.getByRole('button', { name: 'Build here instead' }).click();
	const ask = page.getByRole('dialog', { name: 'Build shop/web here again?' });
	await expect(ask).toContainText('Delete the workflow file there');
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await expect(card.getByTestId('ci-hook')).toContainText('Set up');
	await card.getByRole('button', { name: 'Build here instead' }).click();
	await ask.getByRole('button', { name: 'Delete hook and go on' }).click();
	await expect(card).toHaveCount(0);
	await expect(page.getByLabel('Repository address')).toBeVisible();
	expect(server.query('SELECT 1 FROM image_hooks')).toHaveLength(0);
});

test('an app that builds from git offers no second way to keep building here', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web', image: `${IMAGE}:latest`, containerPort: 8080 });
	server.sql(`INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) SELECT id, 'git', 'https://git.example.com/acme/shop', 'main', created_at, updated_at FROM services WHERE name = 'web'`);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/web/builds`);
	await page.getByRole('button', { name: 'Build in GitHub Actions' }).click();
	const card = page.getByTestId('card-ci');
	await expect(card.getByRole('button', { name: 'Close the steps' })).toBeVisible();
	await expect(card.getByRole('button', { name: /Keep building here|Build here instead/ })).toHaveCount(0);
});
