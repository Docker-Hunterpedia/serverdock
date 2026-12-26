import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, test } from './fixtures';
import { mockAction, mockActivity, seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0043, D: the TCP and UDP ports of an app (against the real server, which has no Docker here, so nothing is ever
// "open") and a database's access from outside (mocked: its actions need a running database).
test.use({ storageState: { cookies: [], origins: [] } });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
}
const slow = { timeout: 40_000 };
const large = (page: Page, on: boolean) => page.evaluate((v) => (document.documentElement.style.fontSize = v), on ? '200%' : '');

test('a port is confirmed before it is opened, is never said open without the server, and is changed and closed', async ({ page, server, admin, allow5xx }) => {
	allow5xx(); // without Docker the activity answers 503
	test.setTimeout(180_000);
	const id = seedService(server, { project: 'shop', name: 'mqtt', containerPort: 80, publicPort: 8080 });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/mqtt/settings#ports`);
	const card = page.getByRole('region', { name: 'TCP and UDP ports' });
	await expect(page.getByRole('heading', { name: 'TCP and UDP ports' })).toBeFocused();
	await expect(card).toContainText('No port is saved. Whether one is still open could not be checked.');
	await expect(card).toContainText('cuts the open connections');

	const open = card.getByRole('button', { name: 'Open port' });
	await open.click();
	await expect(card.getByRole('alert')).toContainText('Nothing was changed. Check what is marked.');
	await expect(card.getByLabel('Port on this server')).toHaveAttribute('aria-invalid', 'true');
	await expect(card.getByRole('alert').getByRole('link', { name: /^Port on this server: A number/ })).toBeVisible();
	await expect(card.getByRole('alert').getByRole('link', { name: /^Port of the app: A number/ })).toBeVisible();
	await sound(page, 'the port form with errors');

	// The web port: the server's own refusal, as it is.
	await card.getByLabel('Port on this server').fill('40000');
	await expect(card).toContainText('also used by outgoing connections');
	await card.getByLabel('Port of the app').fill('80');
	await card.getByLabel('Addresses or ranges').fill('203.0.113.7');
	await open.click();
	const ask = page.getByRole('dialog', { name: 'Open TCP 40000 on shop/mqtt?' });
	// However tall the text is on this screen, the dialog opens with its title in view.
	await expect(ask.getByRole('heading')).toBeInViewport();
	await expect(ask).toContainText('Only these can connect: 203.0.113.7.');
	await ask.getByRole('button', { name: 'Open port' }).click();
	await expect(card.getByRole('alert')).toContainText("port 80 is the app's web port");
	await expect(card.getByLabel('Port of the app')).toHaveValue('80');

	await card.getByLabel('Port of the app').fill('1883');
	await card.getByRole('radio', { name: 'Everyone on the internet' }).check();
	await open.click();
	await expect(ask).toContainText('Everyone on the internet can connect');
	await ask.getByRole('button', { name: 'Open port' }).click();
	// Without Docker the server waits for its own bound before it answers.
	await expect(card.locator('.alerts [role="status"]')).toContainText('TCP 40000: saved, but the server has not confirmed it', slow);
	await expect(card.locator('.alerts [role="status"]')).toBeFocused();
	const row = card.getByTestId('port');
	await expect(row).toContainText('TCP 40000 to port 1883 of the app.');
	await expect(row).toContainText('Closed');
	await expect(row).toContainText('the containers have not been listed yet');
	await expect(row).toContainText('Everyone on the internet');
	expect(server.query('SELECT public_port, container_port, public FROM port_forwards')).toEqual([{ public_port: 40000, container_port: 1883, public: 1 }]);
	await sound(page, 'a saved port');
	await large(page, true);
	await sound(page, 'a saved port at 200% text');
	await large(page, false);

	await row.getByRole('button', { name: 'Try again TCP 40000' }).click();
	await expect(page.getByRole('heading', { name: 'TCP and UDP ports' })).toBeFocused(slow);

	await row.getByRole('button', { name: 'Change TCP 40000' }).click();
	await expect(card.getByLabel('Port of the app')).toBeFocused();
	await card.getByRole('radio', { name: 'Only these addresses' }).check();
	await card.getByLabel('Addresses or ranges').fill('198.51.100.0/24');
	await card.getByRole('button', { name: 'Change port' }).click();
	await page.getByRole('dialog', { name: 'Change TCP 40000?' }).getByRole('button', { name: 'Change port' }).click();
	await expect(row).toContainText('198.51.100.0/24', slow);

	await row.getByRole('button', { name: 'Activity of TCP 40000' }).click();
	await expect(row.getByRole('status')).toContainText('the server could not be asked');

	await row.getByRole('button', { name: 'Close TCP 40000' }).click();
	await page.getByRole('dialog', { name: 'Close TCP 40000?' }).getByRole('button', { name: 'Close port' }).click();
	await expect(card).toContainText('No port is saved. Whether one is still open could not be checked.', slow);
	await expect(page.getByRole('heading', { name: 'TCP and UDP ports' })).toBeFocused();

	// A port held since a state restore waits for an admin.
	server.sql(`INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, public, held, created_at, updated_at) VALUES (?, 'udp', 5000, 5000, 'plain', '["203.0.113.7/32"]', 0, 1, 1, 1)`, id);
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(row).toContainText('Held');
	await expect(row.getByRole('button', { name: /^Change/ })).toHaveCount(0);
	await row.getByRole('button', { name: 'Confirm UDP 5000' }).click();
	await page.getByRole('dialog', { name: 'Open UDP 5000 again?' }).getByRole('button', { name: 'Open it again' }).click();
	await expect(row).toContainText('Closed', slow);
	expect(server.query('SELECT held FROM port_forwards')).toEqual([{ held: 0 }]);
});

const db = { service: 'shop/db', engine: 'postgres', version: '17', host: 'db', port: 5432, image: 'postgres:17', url: 'x', password_variable: 'DB_PASSWORD', created_at: '2026-01-01T00:00:00Z', timezone: 'UTC', keep: 7 };
const opened = {
	service: 'shop/db',
	proto: 'tcp',
	public_port: 15432,
	container_port: 5432,
	allow: ['203.0.113.7/32'],
	public: false,
	state: 'open',
	database: { engine: 'postgres', ca_usage: 'Put serverdock-ca.pem beside your program and keep sslrootcert in the string.', names: ['db.example.com'], password_variable: 'DB_PASSWORD', url: 'postgres://app:<password>@db.example.com:15432/app?sslmode=verify-full&sslrootcert=serverdock-ca.pem' }
};

async function database(page: Page, server: TestServer, admin: Admin, ports: object[]) {
	await mockAction(page, 'databases.list', { databases: [db], engines: [] });
	await mockAction(page, 'backups.list', { engine: 'postgres', keep: 7, backups: [], restores: [], restore_test_days: 0, target: false });
	await mockAction(page, 'databases.pooler_get', { service: 'shop/db', present: false, direct_url: 'x', update_available: false, applied: false, direct_holders: [], pooled_holders: [] });
	await mockAction(page, 'ports.list', { ports });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	return page.getByTestId('access');
}

test('access from outside is checked first, every running command is accepted by hand, and checking is not called open', async ({ page, server, admin }) => {
	const card = await database(page, server, admin, []);
	await expect(card).toContainText('Off: nothing outside this server can reach the database.');
	await card.getByRole('button', { name: 'Set up access' }).click();
	await expect(card.getByLabel('Port on this server')).toBeFocused();
	await expect(card.getByLabel('Names your program connects to')).toHaveValue('127.0.0.1');
	await card.getByRole('button', { name: 'Cancel' }).click();
	await expect(card.getByRole('button', { name: 'Set up access' })).toBeFocused();
	await card.getByRole('button', { name: 'Set up access' }).click();
	await card.getByRole('button', { name: 'Check' }).click();
	await expect(page.locator('main .alerts [role="alert"]').first()).toContainText('Check what is marked.');
	await card.getByLabel('Port on this server').fill('15432');
	await card.getByLabel('Addresses that may connect').fill('203.0.113.7');

	const sent: Record<string, unknown>[] = [];
	let code = true;
	await page.route('**/api/v1/actions/databases.open_access', (route) => {
		const body = route.request().postDataJSON() as Record<string, unknown>;
		// A dry run is asked for by its header, and answers a plan.
		const dry = route.request().headers()['sd-dry-run'] === '1';
		sent.push(body);
		const json = (status: number, b: object) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(b) });
		if (code) {
			code = false;
			return json(403, { error: { code: 'mfa_required', message: 'fresh two-factor confirmation required' } });
		}
		if (dry) return json(200, { plan: { summary: 'Open shop/db to 1 range.', steps: ['cron job nightly: pg_dump'] } });
		return json(200, { audit: 'recorded', data: { port: { ...opened, state: 'checking', reason: 'the database is being checked before the port opens' }, applied: true } });
	});
	expireStepUp(server);
	await card.getByRole('button', { name: 'Check' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(step).toContainText('to open shop/db to outside');
	await step.getByRole('textbox').fill(nextCode(admin));
	await step.getByRole('button', { name: 'Check' }).click();
	await expect(card.getByRole('heading', { name: 'Before it opens' })).toBeFocused();
	await expect(card.getByRole('checkbox', { name: 'cron job nightly: pg_dump' })).not.toBeChecked();
	await card.getByRole('button', { name: 'Open access' }).click();
	await expect(page.locator('main .alerts [role="alert"]').first()).toContainText('Tick every line');
	await card.getByRole('checkbox', { name: 'cron job nightly: pg_dump' }).check();
	await sound(page, 'the access form');
	await large(page, true);
	await sound(page, 'the access form at 200% text');
	await large(page, false);
	await card.getByRole('button', { name: 'Open access' }).click();
	await mockAction(page, 'ports.list', { ports: [{ ...opened, state: 'checking', reason: 'the database is being checked before the port opens' }] });
	const sure = page.getByRole('dialog', { name: 'Open shop/db to outside?' });
	await expect(sure.getByRole('heading')).toBeInViewport();
	await sure.getByRole('button', { name: 'Open access' }).click();
	await expect(page.locator('main .alerts [role="status"]').first()).toContainText('TCP 15432 is saved. It is checking: the database is being checked before the port opens.');
	await expect(card).toContainText('Checking');
	await expect(card).not.toContainText('● Open');
	// While it is checking the page asks again by itself, and says the result once.
	await mockAction(page, 'ports.list', { ports: [opened] });
	await expect(card).toContainText('Open', { timeout: 10_000 });
	await expect(page.locator('main .alerts [role="status"]').first()).toHaveText('TCP 15432 is saved. It is open.');
	expect(sent.at(-1)).toEqual({ service: 'shop/db', public_port: 15432, allow: ['203.0.113.7'], names: ['127.0.0.1'], accept: ['cron job nightly: pg_dump'] });
});

test('an open database shows the string without a password and the CA, and is closed after a confirmation', async ({ page, server, admin }) => {
	const card = await database(page, server, admin, [opened]);
	await expect(card).toContainText('Port 15432.');
	await expect(card).toContainText('<password>@db.example.com:15432');
	await expect(card).toContainText('DB_PASSWORD');
	await expect(card).toContainText('do not install it system-wide');
	await expect(card).toContainText('Put serverdock-ca.pem beside your program');
	await mockAction(page, 'databases.access_ca', { pem: '-----BEGIN CERTIFICATE-----\nMII\n-----END CERTIFICATE-----\n' });
	const download = page.waitForEvent('download');
	await card.getByRole('button', { name: 'Download certificate authority' }).click();
	expect((await download).suggestedFilename()).toBe('serverdock-ca.pem');
	await sound(page, 'an open database');
	await large(page, true);
	await sound(page, 'an open database at 200% text');
	await large(page, false);
	await mockAction(page, 'databases.close_access', { applied: true });
	await card.getByRole('button', { name: 'Close access' }).click();
	await mockAction(page, 'ports.list', { ports: [] });
	await page.getByRole('dialog', { name: 'Close access to shop/db?' }).getByRole('button', { name: 'Close access' }).click();
	await expect(page.locator('main .alerts [role="status"]').first()).toHaveText('Access from outside is closed.');
	await expect(card).toContainText('Off:');
	await expect(page.locator('main .alerts [role="status"]').first()).toBeFocused();
	await page.goto(`${server.baseURL}/databases`);
	await page.goto(`${server.baseURL}/databases/shop/db#access`);
	await expect(card.getByRole('heading', { name: 'Access from outside' })).toBeFocused();
});

// After a close that the server has not confirmed, the list holds an entry marked removed. It is never "Off".
for (const [state, reason] of [
	['open', 'being closed: removed, but the server has not confirmed it; open to 203.0.113.7/32'],
	['unknown', 'being closed: removed, and the server could not be asked']
]) {
	test(`a database port not confirmed closed (${state}) is not said to be off, also after a reload`, async ({ page, server, admin }) => {
		const card = await database(page, server, admin, [opened]);
		await mockAction(page, 'databases.close_access', { applied: false, notice: 'removed, but the server has not confirmed that the port is closed' });
		await card.getByRole('button', { name: 'Close access' }).click();
		const removed = { ...opened, removed: true, allow: [], state, reason, database: { ...opened.database, names: [], url: '' } };
		await mockAction(page, 'ports.list', { ports: [removed], answered: state === 'open' });
		await page.getByRole('dialog', { name: 'Close access to shop/db?' }).getByRole('button', { name: 'Close access' }).click();
		await expect(page.locator('main .alerts [role="status"]').first()).toHaveText('removed, but the server has not confirmed that the port is closed');
		for (const when of ['at once', 'after a reload']) {
			await expect(card, when).toContainText('the database may still be reachable');
			await expect(card, when).toContainText(reason);
			await expect(card, when).not.toContainText('Off:');
			await expect(card.getByRole('button'), when).toHaveCount(0);
			await sound(page, `a port being closed ${when}`);
			if (when === 'at once') await page.reload();
		}
	});
}

test('a saved port whose connection string cannot be shown keeps its buttons', async ({ page, server, admin }) => {
	const card = await database(page, server, admin, [{ ...opened, database: { ...opened.database, url: '', password_variable: '' } }]);
	await expect(card).toContainText('The connection string cannot be shown');
	await expect(card).toContainText('Port 15432.');
	await expect(card).not.toContainText('may still be reachable');
	await expect(card.getByRole('button', { name: 'Close access' })).toBeVisible();
	await expect(card.getByRole('button', { name: /^Copy/ })).toHaveCount(0);
	await sound(page, 'an open database without a string');
});

test('a list of ranges that is everyone is refused in the form, and very wide ones are warned about', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	seedService(server, { project: 'shop', name: 'mqtt', containerPort: 80 });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/mqtt/settings#ports`);
	const card = page.getByRole('region', { name: 'TCP and UDP ports' });
	await card.getByLabel('Port on this server').fill('15000');
	await card.getByLabel('Port of the app').fill('1883');
	const ranges = card.getByLabel('Addresses or ranges');
	for (const all of ['0.0.0.0/0', '::/0', '0.0.0.0/1 128.0.0.0/1', '::/1\n8000::/1']) {
		await ranges.fill(all);
		await card.getByRole('button', { name: 'Open port' }).click();
		await expect(ranges, all).toHaveAccessibleDescription(/This is everyone: choose Everyone on the internet/);
		await expect(page.getByRole('dialog'), all).toHaveCount(0);
	}
	await ranges.fill('10.0.0.0/8 2001:db8::/32 64.0.0.0/2 2000::/3');
	await card.getByRole('button', { name: 'Open port' }).click();
	await expect(page.getByRole('dialog')).toContainText('Very wide, a large part of the internet: 64.0.0.0/2, 2000::/3.');
});

test('a database is never opened to everyone', async ({ page, server, admin }) => {
	const card = await database(page, server, admin, []);
	await card.getByRole('button', { name: 'Set up access' }).click();
	await card.getByLabel('Port on this server').fill('15432');
	await card.getByLabel('Addresses that may connect').fill('0.0.0.0/0');
	// Said also while another field still wants something.
	await card.getByLabel('Names your program connects to').fill('');
	await card.getByRole('button', { name: 'Check' }).click();
	await expect(page.getByRole('link', { name: /^Addresses that may connect: This is everyone/ })).toBeVisible();
	await expect(page.getByRole('link', { name: /^Names your program connects to: Enter/ })).toBeVisible();
	await expect(card.getByLabel('Addresses that may connect')).toHaveAccessibleDescription(/A database is never opened to everyone/);
});

test('a MySQL database is opened like the others, with its own certificate authority', async ({ page, server, admin }) => {
	const url = 'mysql://app:<password>@db.example.com:15432/app?ssl-mode=VERIFY_CA&ssl-ca=serverdock-mysql-ca.pem';
	const mysql = { ...opened, container_port: 3306, database: { ...opened.database, engine: 'mysql', ca_usage: 'MySQL has its own certificate authority: take the file of this database.', url } };
	await mockAction(page, 'databases.list', { databases: [{ ...db, engine: 'mysql', version: '8.4', password_variable: 'MYSQL_PASSWORD' }], engines: [] });
	await mockAction(page, 'backups.list', { engine: 'mysql', keep: 7, backups: [], restores: [], restore_test_days: 0, target: false });
	await mockAction(page, 'ports.list', { ports: [mysql] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	const card = page.getByTestId('access');
	await expect(card).toContainText('serverdock-mysql-ca.pem');
	await expect(card).toContainText('MySQL has its own certificate authority');
	await expect(card).toContainText('Names to connect to: db.example.com');
	await expect(card).not.toContainText('cannot be opened');
	let asked: unknown;
	await page.route('**/api/v1/actions/databases.access_ca', (route) => {
		asked = route.request().postDataJSON();
		return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { pem: 'x' } }) });
	});
	const download = page.waitForEvent('download');
	await card.getByRole('button', { name: 'Download certificate authority' }).click();
	expect((await download).suggestedFilename()).toBe('serverdock-mysql-ca.pem');
	expect(asked).toEqual({ service: 'shop/db' });
	await card.getByRole('button', { name: 'Change access' }).click();
	await expect(card.getByLabel('Names your program connects to')).toHaveAccessibleDescription(/goes into the connection string/);
	await sound(page, 'an open MySQL database');
});

test('the end of checking is said even when the first read already shows it, and so is a read that fails', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	const card = await database(page, server, admin, []);
	let next: object = { ...opened };
	await page.route('**/api/v1/actions/databases.open_access', (route) =>
		route.fulfill({
			status: 200,
			contentType: 'application/json',
			body: JSON.stringify(route.request().headers()['sd-dry-run'] ? { plan: { summary: 'Open shop/db.' } } : { audit: 'recorded', data: { port: { ...opened, state: 'checking' }, applied: true } })
		})
	);
	const openIt = async () => {
		await card.getByLabel('Port on this server').fill('15432');
		await card.getByLabel('Addresses that may connect').fill('203.0.113.7');
		await card.getByRole('button', { name: 'Check' }).click();
		await card.getByRole('button', { name: 'Open access' }).click();
		await mockAction(page, 'ports.list', { ports: [next] });
		await page.getByRole('dialog').getByRole('button', { name: 'Open access' }).click();
	};
	const status = page.locator('main .alerts [role="status"]').first();
	await card.getByRole('button', { name: 'Set up access' }).click();
	await openIt();
	await expect(status).toHaveText('TCP 15432 is saved. It is open.');

	next = { ...opened, state: 'checking' };
	await card.getByRole('button', { name: 'Change access' }).click();
	await openIt();
	await expect(card).toContainText('Checking');
	await page.route('**/api/v1/actions/ports.list', (route) => route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unavailable', message: 'no answer' } }) }));
	await expect(page.locator('main .alerts [role="alert"]').first()).toContainText('Whether access is open could not be read.', { timeout: 10_000 });
});

test('Needs attention links to the ports and the database, one line per port; activity names the changes', async ({ page, server, admin }) => {
	const line = (code: string, text: string, link: string) => ({ code, severity: 'warning', text, link });
	await page.route('**/api/v1/actions/system.maintenance', async (route) => {
		const res = await route.fetch();
		const body = (await res.json()) as { data: Record<string, unknown> };
		body.data.attention = [
			line('port_closed', 'Public tcp port 5000 could not be opened: x. Set it again to retry.', '/services/shop/mqtt/settings#ports'),
			line('port_closed', 'Public udp port 5001 could not be opened: x. Set it again to retry.', '/'),
			line('database_unchecked', 'Access to shop/db from outside is closed: it could not be checked.', '/databases/shop/db#access'),
			line('database_unchecked', 'Access to shop/two from outside is closed: it could not be checked.', '/')
		];
		await route.fulfill({ response: res, json: body });
	});
	await mockActivity(page, [{ kind: 'database_access_opened', at: '2026-12-01T00:00:00Z', subject: 'shop/db' }, { kind: 'port_opened', at: '2026-12-01T00:00:00Z', subject: 'shop/mqtt' }]);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	const attention = page.getByTestId('needs-attention');
	await expect(attention.getByRole('link', { name: 'Open the app’s ports' })).toHaveAttribute('href', '/services/shop/mqtt/settings#ports');
	await expect(attention.getByRole('link', { name: 'Open Services' })).toHaveAttribute('href', '/services');
	await expect(attention.getByRole('link', { name: 'Open the database' })).toHaveAttribute('href', '/databases/shop/db#access');
	await expect(attention.getByRole('link', { name: 'Open Databases' })).toHaveAttribute('href', '/databases');
	await page.goto(`${server.baseURL}/infrastructure`);
	await expect(page.locator('main')).toContainText('access from outside set up for a database');
	await expect(page.locator('main')).toContainText('public TCP or UDP port saved');
});
