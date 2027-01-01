import { button, dialog, inDialog, markCards, panel, win } from './_helpers.mjs';

// The states below are for these pictures only: the demo's own data is not changed and nothing is sent.
const answer = (p, action, data) => p.route(`**/api/v1/actions/${action}`, (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) }));
const day = (d) => `${d}T03:00:00Z`;
const backup = (id, d, more) => ({ id, kind: 'scheduled', state: 'verified', started_at: day(d), finished_at: day(d), dump_bytes: 50331648, stored_bytes: 12582912, ...more });
const good = [backup(12, '2026-12-26'), backup(11, '2026-12-25'), backup(10, '2026-12-24')];
const locked = [backup(13, '2026-12-26', { state: 'failed', stored_bytes: undefined, dump_bytes: undefined, error: 'the backup failed: the dump waited 30 minutes for a locked table and gave up. Table "orders" (schema "public") is locked, and 2 more.' }), ...good.slice(1)];
const pooler = {
	off: { service: 'shop/db', present: false, applied: false, update_available: false, pooled_holders: [], direct_holders: ['shop/api'], direct_url: 'postgres://shop:<password>@db:5432/shop' },
	on: { service: 'shop/db', present: true, applied: true, update_available: false, pooler: 'shop/db-pooler', mode: 'transaction', max_clients: 200, pool_size: 10, password_state: 'current', pooled_holders: [], direct_holders: ['shop/api'], direct_url: 'postgres://shop:<password>@db:5432/shop', pooled_url: 'postgres://shop:<password>@db-pooler:5432/shop' },
};

// Open the database's page with its backups and its pooler in a given state.
const database = ({ backups = good, pool = pooler.off } = {}, then) => async (p) => {
	await p.route('**/api/v1/actions/backups.list', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data, { backups, target_name: 'Offsite', next_run: '2026-12-27T03:00:00Z', restore_test: { state: 'passed', started_at: day('2026-12-25'), finished_at: day('2026-12-25'), detail: '14 tables were read back.' } });
		await r.fulfill({ response: res, json: body });
	});
	await answer(p, 'databases.pooler_get', pool);
	await p.route('**/api/v1/actions/services.runtime', (r) => (r.request().postData().includes('db-pooler') ? r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data: { containers: [{ role: 'live', state: 'running' }] } }) }) : r.continue()));
	await p.reload();
	await p.getByText('Offsite').first().waitFor();
	await p.getByRole('heading', { name: 'Connection pooler' }).waitFor();
	await p.addStyleTag({ content: 'aside.status { display: none !important; } .tested + .actions { margin-bottom: 1rem; }' });
	await p.evaluate(markCards);
	await then?.(p);
};

const variables = async (p) => {
	await answer(p, 'services.env_get', { service: 'shop/db', version: 1, live_version: 1, applied: true, lost: false, vars: [{ name: 'POSTGRES_DB', secret: false, value: 'shop' }, { name: 'POSTGRES_PASSWORD', secret: true }, { name: 'POSTGRES_USER', secret: false, value: 'shop' }] });
	await p.reload();
	await p.getByRole('heading', { name: 'Environment variables' }).waitFor();
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await p.evaluate(markCards);
};

const tables = [
	{ schema: 'public', name: 'customers', kind: 'table', estimate: 1240, openable: true },
	{ schema: 'public', name: 'orders', kind: 'table', estimate: 8600, openable: true },
	{ schema: 'public', name: 'products', kind: 'table', estimate: 96, openable: true },
];
const text = (t) => ({ kind: 'text', text: t, size: t.length, cut: false });
const explorer = (enabled, then) => async (p) => {
	await answer(p, 'explorer.tables', { engine: 'postgres', enabled, tables: enabled ? tables : [] });
	await answer(p, 'explorer.rows', { columns: [{ name: 'id', type: 'bigint', key: true }, { name: 'name', type: 'text', key: false }, { name: 'price', type: 'numeric', key: false }], rows: [[text('1'), text('Blue mug'), text('9.50')], [text('2'), text('Green mug'), text('9.50')], [text('3'), text('Notebook'), text('4.00')]], offset: 0, estimate: 96, more: true });
	await p.reload();
	await p.getByRole('heading', { name: /The data explorer is/ }).first().waitFor({ state: 'attached' });
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await p.evaluate(markCards);
	await then?.(p);
};

const link = (name) => (p) => p.locator('main').getByRole('link', { name, exact: true }).first();

export default [
	['databases-1-open', '/databases', null, win, 620, [(p) => p.getByRole('link', { name: 'Databases', exact: true }).first(), link('New database')]],
	['databases-2-new', '/databases/new', async (p) => {
		await p.locator('#db-project').fill('shop');
		await p.locator('#db-name').fill('orders');
		await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
		await p.evaluate(markCards);
	}, panel('Details'), undefined, [(p) => p.locator('#db-engine'), (p) => p.locator('#db-project'), (p) => p.locator('#db-name'), button('Create database')]],
	['databases-3-connect', '/databases/shop/db', database(), panel('Connect'), undefined, [link("reveal it on the service's Environment page")]],
	['databases-4-password', '/services/shop/db/environment', variables, panel('Environment variables'), undefined, [(p) => p.locator('button').filter({ hasText: /^\s*Show\b/ }).first()]],
	['databases-5-schedule', '/databases/shop/db', database(), panel('Backup schedule'), undefined, [(p) => p.locator('fieldset.when'), (p) => p.locator('#sch-keep'), button('Save schedule'), button('Back up now')]],
	['databases-6-backups', '/databases/shop/db', database(), panel('Backups'), undefined, [button('Test a restore now'), button('Restore backup 12')]],
	['databases-7-restore', '/databases/shop/db', database({}, async (p) => {
		await p.getByRole('button', { name: 'Restore backup 12' }).click();
		await p.getByRole('dialog').getByRole('textbox').fill('shop/db');
	}), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('textbox'), inDialog('Restore shop/db')]],
	['databases-8-locked', '/databases/shop/db', database({ backups: locked }), panel('Backups'), undefined, [(p) => p.locator('tbody tr').first()]],
	['databases-9-terminal', '/services/shop/db', null, win, 420, [(p) => p.locator('main').getByRole('link', { name: 'Terminal' }).or(p.locator('main').getByRole('button', { name: 'Terminal' })).first()]],
	['databases-10-token', '/settings/security/tokens', async (p) => {
		await p.getByRole('button', { name: 'Create a token' }).click();
		await p.getByRole('dialog').getByLabel('Name').fill('backup before deploy');
		await p.getByRole('dialog').getByRole('radio', { name: 'Admin' }).check();
	}, dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Name'), (p) => p.getByRole('dialog').getByRole('radio', { name: 'Admin' }).locator('xpath=..'), inDialog(/Create/)]],
	['databases-11-pooler-off', '/databases/shop/db', database(), panel('Connection pooler'), undefined, [(p) => p.locator('#pl-mode'), button('Add pooler')]],
	['databases-12-pooler-on', '/databases/shop/db', database({ pool: pooler.on }), panel('Connection pooler'), undefined, [(p) => p.locator('dt:text-is("Pooled address") + dd'), button('Update pooler')]],
	['databases-13-data-link', '/databases/shop/db', database(), win, 520, [link('Data')]],
	['databases-14-data-on', '/databases/shop/db/data', explorer(false), panel('The data explorer is off'), undefined, [button('Turn on the data explorer')]],
	['databases-15-rows', '/databases/shop/db/data', explorer(true, async (p) => {
		await p.getByRole('button', { name: 'public.products' }).click();
		await p.getByRole('cell', { name: 'Notebook' }).waitFor();
	}), (p) => [p.locator('main')], 900, [(p) => p.locator('li').filter({ hasText: 'public.products' })]],
];
