// The server refuses with 409 when what was confirmed is no longer so: the page reads again, says why and asks again.
import { expect, signIn, test } from './fixtures';
import { deployStates, mockAction, mockDeployLog, seedService } from './seed';

test.use({ storageState: { cookies: [], origins: [] } });

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const refused = (code: string, message: string) => json({ error: { code, message } }, 409);

test("Redeploy on a deploy's page names the live deploy, and asks again when another one is live", async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	seedService(server, { project: 'shop', name: 'api', deploys: [{ number: 3, live: true }] });
	await mockAction(page, 'deploys.get', deployStates.succeeded());
	await mockDeployLog(page, { message: 'No log' });
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/services.redeploy', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill(sent.length === 1 ? refused('live_changed', 'Deploy #3 is not the live one any more') : json({ data: { service: 'shop/api', deploy: 4 } }));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/deploys/3`);
	await page.getByTestId('redeploy').click();
	const ask = page.getByRole('dialog', { name: 'Redeploy shop/api?' });
	await ask.getByRole('button', { name: 'Redeploy' }).click();
	await expect(ask).toContainText('Deploy #3 is not the live one any more');
	expect(sent).toEqual([{ service: 'shop/api', deploy: 3 }]);
	await ask.getByRole('button', { name: 'Redeploy' }).click();
	await expect.poll(() => sent.length).toBe(2);
});

test('A claim refused for another address reads it and asks again', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	let address = 'old.example.com';
	await page.route('**/api/v1/actions/templates.status', (r) => {
		const state = { service: 'mine/web', deploy: 'live', live: true, domain: address };
		return r.fulfill(json({ data: { project: 'mine', template: 't', web: 'mine/web', account: 'unclaimed', states: [state], missing: [], installed: 1, available: 1 } }));
	});
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/templates.claimed', (r) => {
		sent.push(r.request().postDataJSON());
		if (sent.length > 1) return r.fulfill(json({ data: { account: 'claimed', notice: '' } }));
		address = 'new.example.com';
		return r.fulfill(refused('address_changed', 'The address is not the one you confirmed'));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/templates/installed/mine`);
	await page.getByRole('button', { name: 'The account is claimed' }).click();
	const ask = page.getByRole('dialog', { name: 'Claim mine?' });
	await ask.getByRole('button', { name: 'Claim mine' }).click();
	await expect(ask).toContainText('The address is not the one you confirmed');
	await expect(ask).toContainText('https://new.example.com');
	await ask.getByRole('button', { name: 'Claim mine' }).click();
	await expect.poll(() => sent).toEqual([{ project: 'mine', address: 'old.example.com' }, { project: 'mine', address: 'new.example.com' }]);
});

test('Keeping an allowlist that was replaced meanwhile shows the new one and keeps nothing', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	let cidr = '198.51.100.0/24';
	await page.route('**/api/v1/actions/access.get', (r) =>
		r.fulfill(json({ data: { active: [], pending: [{ cidr, label: '', created_at: '2026-12-10T08:00:00Z' }], allowed_now: true, allowed_pending: true, behind_cdn: false, max_entries: 100, reset_command: 'serverdock access reset', window_seconds: 600, your_address: '', hooks_strict: false, loopback: true, unreadable: false, deadline: new Date(Date.now() + 600_000).toISOString() } }))
	);
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/access.confirm', (r) => {
		sent.push(r.request().postDataJSON());
		if (sent.length > 1) return r.fulfill(json({ data: { active: [{ cidr }] } }));
		cidr = '203.0.113.0/24';
		return r.fulfill(refused('pending_changed', 'Another list is on trial now'));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/shield`);
	const access = page.getByTestId('panel-access');
	const keep = access.getByRole('button', { name: 'Keep the new list' });
	await keep.click();
	await expect(page.getByRole('alert')).toContainText('Another list is on trial now');
	await expect(access.getByTestId('trial')).toContainText('203.0.113.0/24');
	expect(sent).toEqual([{ cidrs: ['198.51.100.0/24'] }]);
	await keep.click();
	await expect.poll(() => sent).toEqual([{ cidrs: ['198.51.100.0/24'] }, { cidrs: ['203.0.113.0/24'] }]);
});
