import type { Page } from '@playwright/test';
import { expect, signIn, test } from './fixtures';
import { dom, mockAction, mockDomains, refusal } from './domains-helpers';
import { atDoubleText, sound, zones } from './dns-helpers';
import { seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0041, 41-E and 41-F: the tunnel card of a server, the move of a domain into the tunnel and back, and the address
// offered for a server. Cloudflare is faked at the action.
test.use({ storageState: { cookies: [], origins: [] } });

const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]');
const TOKEN = 'cf-account-token-0123456789abcdef';
const WARNING = "Anyone who can manage tunnels in this Cloudflare account can reach this server's network.";
const REMOVAL = 'Deleting the tunnel at Cloudflare also ends its connections.';
const NONE = { server: '', exists: false, domains: [], warning: WARNING, remove_warning: REMOVAL };
const ON = { ...NONE, exists: true, state: 'on', status: 'connected', name: 'serverdock-this', version: '2026.11.1' };
const SERVER = {
	kind: 'agent', name: 'web-2', state: 'enrolled', status: 'connected', connected: true, projects: 0, services: 0,
	enrolled_at: '2026-12-01T10:00:00Z', enrolled_from: '93.184.216.50', caps: [] as string[]
};
const NAME = 'shop.example.com';
const DETAIL = `/services/shop/api/domains/${NAME}`;

async function server2(page: Page, server: TestServer, admin: Admin, tunnel: unknown) {
	await signIn(page, server, admin);
	await mockAction(page, 'servers.get', SERVER);
	await mockAction(page, 'services.list', { services: [] });
	await mockDomains(page, []);
	await mockAction(page, 'dns.zones_list', zones());
	await mockAction(page, 'tunnel.status', tunnel);
	await page.goto(`${server.baseURL}/servers/web-2`);
}

async function domain(page: Page, server: TestServer, admin: Admin, d: Record<string, unknown>, tunnel: unknown = ON) {
	seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
	await signIn(page, server, admin);
	await mockDomains(page, [dom({ name: NAME, state: 'secure', zone: 'example.com', ...d } as never)]);
	await mockAction(page, 'dns.zones_list', zones());
	await mockAction(page, 'tunnel.status', tunnel);
	await page.goto(`${server.baseURL}${DETAIL}`);
}

test('Create a tunnel: the warning whole, accepted, with a token that is used once', async ({ page, server, admin }) => {
	await server2(page, server, admin, NONE);
	const card = page.getByTestId('tunnel');
	await expect(card).toContainText('No tunnel.');
	await expect(card.getByRole('link', { name: /firewall rules/ })).toHaveAttribute('href', /\/docs\/guides\/cloudflare-tunnel\/#close-it-with-firewall-rules$/);
	await page.getByRole('button', { name: 'Create a tunnel for web-2' }).click();
	const dialog = page.getByRole('dialog', { name: 'Create a tunnel for web-2' });
	await expect(dialog).toContainText(WARNING);
	const field = dialog.getByLabel('Cloudflare account token');
	await expect(field).toHaveAttribute('type', 'password');
	await expect(field).toHaveAttribute('autocomplete', 'off');
	await dialog.getByRole('button', { name: 'Create the tunnel' }).click();
	await expect(field).toBeFocused();
	await expect(field).toHaveAccessibleDescription(/Enter the account token\./);
	await sound(page, 'create tunnel');

	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/tunnel.create', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { tunnel: { ...ON, server: 'web-2', status: 'not_connected' }, leftover: ['serverdock-old'], problem: 'The tunnel was created, but the server has not started it yet.' } }) });
	});
	await field.fill(TOKEN);
	await dialog.getByLabel('I have read the warning and accept it').check();
	await mockAction(page, 'tunnel.status', { ...ON, server: 'web-2', status: 'not_connected' });
	await dialog.getByRole('button', { name: 'Create the tunnel' }).click();
	await expect(dialog).toBeHidden();
	expect(sent).toEqual([{ server: 'web-2', accept: true, account_token: TOKEN }]);
	await expect(status(page)).toHaveText('The tunnel of web-2 was created, but not everything is done: see below.');
	await expect(status(page)).toBeFocused();
	await expect(card).toContainText('the server has not started it yet');
	await expect(card).toContainText('serverdock-old');
	await expect(card).toContainText('Not measured');
	await expect(card).toContainText('2026.11.1');
	expect(await page.evaluate((t) => document.documentElement.outerHTML.includes(t) || [...document.querySelectorAll('input')].some((i) => i.value === t), TOKEN), 'the token is gone from the page').toBe(false);
	await sound(page, 'tunnel card');
	await atDoubleText(page, 'tunnel card');

	// Starting it again does not delete the old ones: they stay listed.
	await mockAction(page, 'tunnel.retry', { tunnel: { ...ON, server: 'web-2', status: 'connected' } });
	await page.getByRole('button', { name: 'Try to start it again' }).click();
	await expect(status(page)).toContainText('Tried again.');
	await expect(card).toContainText('serverdock-old');
});

test('Remove a tunnel: its warning, the server’s refusal, and a lost answer', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await server2(page, server, admin, { ...ON, server: 'web-2', status: 'not_connected', reason: 'cloudflared stopped', domains: [NAME] });
	await expect(page.getByTestId('tunnel')).toContainText('Not connected');
	await expect(page.getByTestId('tunnel')).toContainText('cloudflared stopped');
	await page.getByRole('button', { name: 'Remove the tunnel of web-2' }).click();
	const dialog = page.getByRole('dialog');
	await expect(dialog).toContainText(REMOVAL);
	await mockAction(page, 'tunnel.remove', refusal('conflict', `these domains go through the tunnel: ${NAME}. Move or remove them first`), 409);
	await dialog.getByRole('button', { name: 'Remove the tunnel' }).click();
	await expect(dialog.getByRole('alert')).toContainText('Move or remove them first');
	await page.unroute('**/api/v1/actions/tunnel.remove');
	await page.route('**/api/v1/actions/tunnel.remove', (r) => r.abort());
	await dialog.getByRole('button', { name: 'Remove the tunnel' }).click();
	await expect(dialog.getByRole('alert')).toContainText('may or may not have gone through');
	await expect(dialog.getByRole('alert')).not.toContainText('Nothing was');
});

test('The tunnel cannot be asked about: it says so and asks again', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await server2(page, server, admin, NONE);
	await expect(page.getByTestId('tunnel')).toContainText('No tunnel.');
	await page.unroute('**/api/v1/actions/tunnel.status');
	await mockAction(page, 'tunnel.status', refusal('unavailable', 'the database is busy'), 503);
	await page.reload();
	await expect(page.locator('main')).toContainText('The tunnel could not be asked about.');
	await page.unroute('**/api/v1/actions/tunnel.status');
	await mockAction(page, 'tunnel.status', NONE);
	await page.getByRole('button', { name: 'Ask again about the tunnel' }).click();
	await expect(page.getByTestId('tunnel')).toContainText('No tunnel.');
});

test('Move into the tunnel: what happens, what still waits, and finishing', async ({ page, server, admin }) => {
	await domain(page, server, admin, {});
	const sent: Record<string, unknown>[] = [];
	let answer: Record<string, unknown> = {
		applied: true, domain: {}, warnings: ['Visitors are now seen through Cloudflare.'],
		record_result: { done: false, message: 'The record is changed. The old way stays open until DNS answers the new one; Finish closes it now.' }
	};
	await page.route('**/api/v1/actions/domains.set_via', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: answer }) });
	});
	await page.getByRole('button', { name: 'Move into the tunnel' }).click();
	const dialog = page.getByRole('dialog');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(page.getByRole('button', { name: 'Move into the tunnel' })).toBeFocused();
	await page.getByRole('button', { name: 'Move into the tunnel' }).click();
	await expect(dialog).toContainText('serves shop.example.com both ways');
	await page.unroute('**/api/v1/actions/domains.list');
	await mockDomains(page, [dom({ name: NAME, state: 'secure', zone: 'example.com', via: 'moving', via_to: 'tunnel' } as never)]);
	await dialog.getByRole('button', { name: 'Move into the tunnel' }).click();
	await expect(page.getByTestId('move-waits')).toContainText('“Finish now” closes it now');
	await expect(page.getByTestId('dns-warnings')).toContainText('seen through Cloudflare');
	await expect(status(page)).toContainText('Not finished');
	await expect(status(page)).toBeFocused();
	await expect(page.locator('main')).toContainText('Moving into the tunnel');
	await sound(page, 'moving into the tunnel');
	await atDoubleText(page, 'moving into the tunnel');

	answer = { applied: true, domain: {}, record_result: { done: true, message: 'The move is finished.' } };
	await page.getByRole('button', { name: 'Finish now' }).click();
	await expect(dialog).toContainText('without waiting for DNS');
	await page.unroute('**/api/v1/actions/domains.list');
	await mockDomains(page, [dom({ name: NAME, state: 'secure', zone: 'example.com', via: 'tunnel' } as never)]);
	await dialog.getByRole('button', { name: 'Finish now' }).click();
	await expect(status(page)).toHaveText('The move is finished.');
	await expect(page.locator('main')).toContainText("through the server's Cloudflare tunnel");
	expect(sent).toEqual([{ name: NAME, via: 'tunnel' }, { name: NAME, via: 'tunnel', finish: true }]);
});

test('Back to direct: “Switch now” warns that the site may be unreachable, and a refusal stays', async ({ page, server, admin }) => {
	await domain(page, server, admin, { via: 'moving', via_to: 'direct' });
	await expect(page.getByTestId('move-waits')).toContainText('press Check again');
	await mockAction(page, 'domains.check', { name: NAME, code: 'dns_ok', checked_at: '2026-12-20T10:00:00Z', message: { code: 'dns_ok', heading: '● DNS is right', happened: 'ok', todo: '' }, findings: [], stored: true, move_problem: 'Waiting for the certificate. The record changes once it is there; switch_now does not wait.' });
	await page.getByRole('button', { name: `Check again for ${NAME}` }).click();
	await expect(page.getByTestId('move-waits')).toContainText('“Switch now” does not wait');
	await page.getByRole('button', { name: 'Switch now' }).click();
	const dialog = page.getByRole('dialog');
	await expect(dialog).toContainText('The site may be unreachable for a while');
	await sound(page, 'switch now');
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/domains.set_via', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify(refusal('conflict', 'enter the public address of this server in Settings > DNS first')) });
	});
	await dialog.getByRole('button', { name: 'Switch now' }).click();
	await expect(alert(page)).toContainText('enter the public address');
	expect(sent).toEqual([{ name: NAME, via: 'direct', switch_now: true }]);
	await page.unroute('**/api/v1/actions/domains.set_via');
	await page.route('**/api/v1/actions/domains.set_via', (r) => r.abort());
	await page.getByRole('button', { name: 'Try again', exact: true }).click();
	await expect(alert(page)).toContainText('may or may not have gone through');
});

test('Without a tunnel there is no move into one', async ({ page, server, admin }) => {
	await domain(page, server, admin, {}, NONE);
	await expect(page.locator('main')).toContainText("create one on the server's page first");
	await expect(page.getByRole('button', { name: 'Move into the tunnel' })).toHaveCount(0);
});

test('Add a domain through the tunnel: no record or proxy choice, the way is sent', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
	await signIn(page, server, admin);
	await mockDomains(page, []);
	await mockAction(page, 'dns.zones_list', zones());
	await mockAction(page, 'tunnel.status', ON);
	await page.goto(`${server.baseURL}/services/shop/api/domains/new`);
	await page.getByLabel('Domain name').fill('new.example.com');
	await page.getByLabel('Through the Cloudflare tunnel').check();
	await expect(page.getByLabel('Create the DNS record for me')).toHaveCount(0);
	await expect(page.getByLabel("Behind Cloudflare's proxy")).toHaveCount(0);
	await sound(page, 'add through the tunnel');
	await atDoubleText(page, 'add through the tunnel');
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/domains.add', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify(refusal('conflict', 'the tunnel is not connected: nothing is changed until it is')) });
	});
	await page.getByRole('button', { name: 'Add domain' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Add new.example.com' }).click();
	await expect(alert(page)).toContainText('the tunnel is not connected');
	expect(sent).toEqual([{ service: 'shop/api', name: 'new.example.com', source: 'automatic', via: 'tunnel' }]);
});

test('An enrolled server with no address is offered the one it enrolled from, to check', async ({ page, server, admin }) => {
	await server2(page, server, admin, NONE);
	await page.getByRole('button', { name: 'Change address of web-2' }).click();
	const dialog = page.getByRole('dialog', { name: 'Address of web-2' });
	await expect(dialog.getByLabel('Public IPv4 address')).toHaveValue('93.184.216.50');
	await expect(dialog).toContainText('Filled in with the address it enrolled from');
	await expect(dialog).toContainText("hosting provider's control panel");
});

test('A tunnel that is not up can be tried again, and what still fails is said', async ({ page, server, admin }) => {
	await server2(page, server, admin, { ...ON, server: 'web-2', status: 'not_connected', reason: 'cloudflared stopped' });
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/tunnel.retry', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { tunnel: { ...ON, server: 'web-2', status: 'not_connected' }, problem: 'cloudflared could not be started.' } }) });
	});
	await page.getByRole('button', { name: 'Try to start it again' }).click();
	await expect(status(page)).toContainText('still does not work');
	await expect(status(page)).toBeFocused();
	await expect(page.getByTestId('tunnel')).toContainText('cloudflared could not be started.');
	expect(sent).toEqual([{ server: 'web-2' }]);
	await sound(page, 'tunnel tried again');
});

test('While the tunnel is not known, the page says so and does not tell to create one', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await domain(page, server, admin, {}, NONE);
	await expect(page.locator('main')).toContainText('create one on');
	await page.unroute('**/api/v1/actions/tunnel.status');
	await mockAction(page, 'tunnel.status', refusal('unavailable', 'the database is busy'), 503);
	await page.reload();
	await expect(page.locator('main')).toContainText('Whether this server has a tunnel is not known');
	await expect(page.locator('main')).not.toContainText('create one on');
});

test('After a tunnel is removed, focus is on the result', async ({ page, server, admin }) => {
	await server2(page, server, admin, { ...ON, server: 'web-2' });
	await mockAction(page, 'tunnel.remove', { server: 'web-2', left: [] });
	await page.getByRole('button', { name: 'Remove the tunnel of web-2' }).click();
	await page.unroute('**/api/v1/actions/tunnel.status');
	await mockAction(page, 'tunnel.status', { ...NONE, server: 'web-2' });
	await page.getByRole('dialog').getByRole('button', { name: 'Remove the tunnel' }).click();
	await expect(page.getByTestId('tunnel')).toContainText('No tunnel.');
	await expect(status(page)).toHaveText('The tunnel of web-2 is being removed.');
	await expect(status(page)).toBeFocused();
});
