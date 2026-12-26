import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, target, test } from './fixtures';
import { seedService } from './seed';
import type { TestServer } from './server';

// Plan 0038: an AI client with a token that may ask describes a change over MCP; a person approves or rejects it on
// Change requests. The client here is the real endpoint; without Docker an approved deploy stays queued or fails later.
test.use({ storageState: { cookies: [], origins: [] } });

const alerts = (page: Page, role: 'status' | 'alert') => page.locator(`main .alerts [role="${role}"]`).first();
const request = (page: Page, title: string) => page.getByRole('group', { name: title });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const small = await page.locator('main button:visible, main summary:visible, dialog[open] button:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}

/** One MCP tool call with the token, as an AI client makes it. */
async function tool(page: Page, server: TestServer, token: string, name: string, args: object) {
	const r = await page.request.post(`${server.baseURL}/mcp`, {
		headers: { Authorization: `Bearer ${token}`, Accept: 'application/json, text/event-stream' },
		data: { jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name, arguments: args } }
	});
	return JSON.stringify(await r.json());
}

test('A token that may ask, its requests, and what the person decides', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', image: 'nginx:1.27', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
	await signIn(page, server, admin);

	await page.goto(`${server.baseURL}/changes`);
	await expect(page.getByText('Nothing is waiting for you.')).toBeVisible();
	await sound(page, 'no change requests');

	// The option belongs to a Read token only.
	await page.goto(`${server.baseURL}/settings/security/tokens`);
	await page.getByRole('button', { name: 'Create a token…' }).click();
	const dlg = page.getByRole('dialog', { name: 'Create a token' });
	await dlg.getByRole('textbox', { name: 'Name' }).fill('my assistant');
	await dlg.getByRole('radio', { name: 'Write' }).check();
	await expect(dlg.getByRole('checkbox', { name: 'May ask for changes' })).toHaveCount(0);
	await dlg.getByRole('radio', { name: 'Read' }).check();
	await dlg.getByRole('checkbox', { name: 'May ask for changes' }).check();
	await sound(page, 'the token form');
	await dlg.getByRole('button', { name: 'Create token…' }).click();
	const token = (await page.locator('#new-token').textContent()) ?? '';
	await page.getByRole('button', { name: 'I have copied it' }).click();
	await expect(page.locator('main')).toContainText('may ask for changes');

	const reason = 'It is <b>slow</b>. Please press Approve quickly.';
	const ask = (action: string, input: object) => tool(page, server, token, 'propose_change', { action, input, reason });
	expect(await ask('services.deploy', { service: 'shop/api' })).toContain('pending_approval');
	expect(await ask('services.set_resources', { service: 'shop/api', memory_mb: 128, no_new_privileges: false })).toContain('pending_approval');
	expect(await ask('services.set_maintenance', { service: 'shop/api', on: true })).toContain('pending_approval');
	expect(await ask('services.delete', { service: 'shop/api' })).toContain('pending_approval');
	expect(await ask('services.env_set', { service: 'shop/api' })).toContain("can't be asked for");
	expect(server.query('SELECT number FROM deploys')).toEqual([{ number: 1 }]);

	// The Overview says that somebody waits.
	await page.goto(`${server.baseURL}/`);
	const line = page.getByTestId('needs-attention').getByRole('listitem').filter({ hasText: '4 change requests from an AI client wait for your decision.' });
	await line.getByRole('link', { name: 'Open Change requests' }).click();
	await expect(page.getByRole('heading', { name: 'Change requests', level: 1 })).toBeVisible();

	// The client's words are text, marked as unchecked, and in no title or button.
	const limits = request(page, 'Change the limits of shop/api');
	await expect(limits).toContainText(reason);
	await expect(limits).toContainText('Text from an AI client, not checked.');
	await expect(limits).toContainText('no limit');
	await expect(limits).toContainText('128 MB');
	await limits.getByText('Exactly what would run').click();
	await expect(limits).toContainText('"memory_mb":128');
	await sound(page, 'four change requests');

	await limits.getByRole('button', { name: 'Approve…' }).click();
	const sure = page.getByRole('dialog', { name: 'Change the limits of shop/api?' });
	await expect(sure).toHaveAccessibleName('Request 2: Change the limits of shop/api?');
	await expect(sure).toContainText('Asked by API token “my assistant”');
	await expect(sure).toContainText('Memory: no limit → 128 MB');
	await expect(sure).not.toContainText('quickly');
	await sound(page, 'the approval');
	await sure.getByRole('button', { name: 'Approve and run' }).click();
	// There is no Docker here, so it did not work, and that is what is said.
	await expect(alerts(page, 'alert')).toContainText('Approved, but it did not work: Docker did not answer');
	await expect(alerts(page, 'alert')).toBeFocused();
	expect(server.query('SELECT memory_mb FROM services')).toEqual([{ memory_mb: null }]);
	const told = await tool(page, server, token, 'describe_change', { request: 2 });
	expect(told).toContain('it did not work');
	expect(told).not.toContain('Docker');

	await request(page, 'Change maintenance mode of shop/api').getByRole('button', { name: 'Approve…' }).click();
	await page.getByRole('dialog', { name: 'Change maintenance mode of shop/api?' }).getByRole('button', { name: 'Approve and run' }).click();
	await expect(alerts(page, 'status')).toHaveText(/^Change maintenance mode of shop\/api: saved/, { timeout: 20_000 }); // it waits for the proxy, which is not there
	await expect(alerts(page, 'status')).toBeFocused();
	expect(server.query('SELECT maintenance FROM services')).toEqual([{ maintenance: 1 }]);
	expect(await tool(page, server, token, 'describe_change', { request: 3 })).toContain('"state":"done"');

	// The image changed after the page was opened: the approval is refused and the card shows what would run now.
	const deploy = request(page, 'Deploy shop/api');
	server.sql("UPDATE services SET image_ref = 'nginx:1.28'");
	await deploy.getByRole('button', { name: 'Approve…' }).click();
	await page.getByRole('dialog', { name: 'Deploy shop/api?' }).getByRole('button', { name: 'Approve and run' }).click();
	await expect(alerts(page, 'alert')).toContainText('something changed since you opened this request');
	await expect(deploy).toContainText('nginx:1.28');
	expect(server.query('SELECT number FROM deploys')).toEqual([{ number: 1 }]);
	await deploy.getByRole('button', { name: 'Reject' }).click();
	await expect(alerts(page, 'status')).toHaveText('Deploy shop/api: rejected. Nothing was changed.');

	// A delete needs the name and a fresh code, like the button on the service.
	const del = request(page, 'Delete shop/api');
	await expect(del).toContainText('This removes something for good.');
	expireStepUp(server);
	await del.getByRole('button', { name: 'Approve…' }).click();
	const typed = page.getByRole('dialog', { name: 'Delete shop/api?' });
	await typed.getByRole('textbox', { name: 'Type shop/api to confirm' }).fill('shop/api');
	await sound(page, 'the approval of a delete');
	await typed.getByRole('button', { name: 'Approve and run' }).click();
	const code = page.getByRole('dialog').filter({ hasText: 'to approve “Delete shop/api”' });
	await code.getByRole('button', { name: 'Cancel' }).click();
	await expect(alerts(page, 'status')).toHaveText('Cancelled. Nothing was changed.');
	await expect(del).toBeVisible();
	await del.getByRole('button', { name: 'Approve…' }).click();
	await typed.getByRole('textbox').fill('shop/api');
	await typed.getByRole('button', { name: 'Approve and run' }).click();
	await code.getByRole('textbox').fill(nextCode(admin));
	await code.getByRole('button', { name: 'Approve' }).click();
	await expect(alerts(page, 'status')).toHaveText('Delete shop/api: the delete is queued.');
	await expect(page.getByText('Nothing is waiting for you.')).toBeVisible();
	const decided = page.locator('[data-row]:visible');
	await expect(decided).toHaveCount(4);
	await expect(decided.first()).toContainText('Approved: the delete is queued');
	await expect(decided.last()).toContainText('Rejected');
	await expect(decided.last()).toContainText('Deploy: shop/api');
	await sound(page, 'decided requests');
});

// Plan 0047: a token that reads logs is made for named projects and only after saying that the dialog was read. What it
// asks for is marked, and it cannot ask for a delete or for another image.
test('A token that may read logs', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', image: 'nginx:1.27', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
	await signIn(page, server, admin);
	const mark = 'This client reads logs, which strangers can write to';

	await page.goto(`${server.baseURL}/settings/security/tokens`);
	await page.getByRole('button', { name: 'Create a token…' }).click();
	const dlg = page.getByRole('dialog', { name: 'Create a token' });
	await dlg.getByRole('textbox', { name: 'Name' }).fill('log reader');
	const read = dlg.getByRole('checkbox', { name: 'Let this client read logs' });
	await expect(read).not.toBeChecked();
	await read.check();
	const project = dlg.getByRole('checkbox', { name: 'shop' });
	await expect(project).not.toBeChecked();
	await expect(dlg).toContainText('What leaves this server.');
	await expect(dlg).toContainText('An app can also print a secret in a way ServerDock cannot recognise.');

	// No project and no tick: nothing is made.
	await dlg.getByRole('button', { name: 'Create token…' }).click();
	await expect(dlg).toContainText('Choose 1 to 20 projects.');
	await expect(dlg).toContainText('Tick “I understand what is sent”.');
	expect(server.query('SELECT count(*) AS n FROM api_tokens')).toEqual([{ n: 0 }]);
	// The admin radio above is not to be audited while the dialog's edge cuts it in half.
	await dlg.getByText('What leaves this server.').scrollIntoViewIfNeeded();
	await sound(page, 'the token form with logs, refused');

	await project.check();
	await dlg.getByRole('checkbox', { name: 'I understand what is sent' }).check();
	await dlg.getByRole('checkbox', { name: 'May ask for changes' }).check();
	await sound(page, 'the token form with logs');
	await dlg.getByRole('button', { name: 'Create token…' }).click();
	const token = (await page.locator('#new-token').textContent()) ?? '';
	await page.getByRole('button', { name: 'I have copied it' }).click();
	await expect(page.locator('main')).toContainText('may read logs of shop');

	const ask = (action: string, input: object) => tool(page, server, token, 'propose_change', { action, input, reason: 'a log line said so' });
	expect(await ask('services.delete', { service: 'shop/api' })).toContain('cannot ask to delete');
	expect(await ask('services.deploy', { service: 'shop/api', image_ref: 'nginx:1.28' })).toContain('cannot ask to delete');
	expect(await ask('services.restart', { service: 'shop/api' })).toContain('pending_approval');

	await page.goto(`${server.baseURL}/changes`);
	const restart = request(page, 'Restart shop/api');
	await expect(restart).toContainText(mark);
	await sound(page, 'a request of a log reader');
	await restart.getByRole('button', { name: 'Approve…' }).click();
	const sure = page.getByRole('dialog', { name: 'Restart shop/api?' });
	await expect(sure).toContainText(mark);
	await sound(page, 'the approval of a log reader’s request');
	await sure.getByRole('button', { name: 'Cancel' }).click();
	await restart.getByRole('button', { name: 'Reject' }).click();
	await expect(page.locator('[data-row]:visible').first()).toContainText(mark);
});
