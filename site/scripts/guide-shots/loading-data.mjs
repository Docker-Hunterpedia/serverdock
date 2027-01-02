import { answered, dialog, link, main, press, win, inDialog } from './_helpers.mjs';

// What the check of an archive of files finds.
const FILES = { volume: { names: ['uploads/', 'uploads/products/', 'uploads/products/chair.jpg', 'uploads/products/table.jpg', 'uploads/invoices/2026-001.pdf'], entries: 214, bytes: 52_000_000, top: 'uploads', owner: '1000:1000' } };

// "Load a dump" up to the checked file. The demo takes no upload, so the answers are given here, for these pictures only.
const checked = async (p, name = 'shop.pgc', { button = 'Load a dump', field = 'Dump file', reload = true } = {}) => {
	let load;
	const answer = (data) => ({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data }) });
	await p.route('**/api/v1/actions/loads.get', (r) => r.fulfill(answer(load ? { load } : {})));
	await p.route('**/api/v1/actions/loads.begin', (r) => {
		const b = r.request().postDataJSON();
		load = { upload: 'demo', state: 'ready', name: b.name, bytes: b.bytes, format: b.volume ? 'tar' : b.name.endsWith('.sql') ? 'mysql_sql' : 'pg_custom', mine: true, created_at: new Date().toISOString(), findings: b.volume ? FILES : { version: b.name.endsWith('.sql') ? '8.4' : '17.2', ...(b.name.endsWith('.sql') ? { unpacked: b.bytes } : {}), tables: ['customers', 'orders', 'order_items', 'products'] } };
		return r.fulfill(answer({ upload: 'demo' }));
	});
	await p.route('**/api/v1/loads/*', (r) => r.fulfill({ status: 200, json: {} }));
	if (reload) await p.reload();
	await press(button)(p);
	await p.getByLabel(field).setInputFiles({ name, mimeType: 'application/octet-stream', buffer: Buffer.alloc(12_000_000, 'PGDMP') });
	await p.getByRole('button', { name: 'Upload and check' }).click();
	await p.getByRole('heading', { name: 'The file was checked' }).waitFor();
};

// A load that ended well: the demo has none.
const LOADED = (d) => {
	const at = new Date().toISOString();
	d.load = { upload: 'demo', state: 'done', name: 'shop.pgc', bytes: 12_000_000, format: 'pg_custom', mine: true, created_at: at, finished_at: at, pre_backup: 13 };
};
const card = (p) => [p.getByRole('button', { name: 'Load a dump' }).locator('xpath=ancestor::*[@data-card][1]')];

// A MySQL database, for the question which apps use it: the demo's own is PostgreSQL.
const mysql = async (p) => {
	await p.route('**/api/v1/actions/databases.list', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data.databases.find((d) => d.service === 'shop/db'), { engine: 'mysql', image: 'mysql:8.4', port: 3306 });
		await r.fulfill({ response: res, json: body });
	});
	await checked(p, 'shop.sql');
};

// The app's volume, for these pictures only.
const copy = { id: 5, state: 'verified', mode: 'live', started_at: '2026-12-26T03:00:00Z', finished_at: '2026-12-26T03:01:00Z', raw_bytes: 734003200 };
const uploads = (more) => ({ name: 'uploads', mount_path: '/app/uploads', schedule: '0 3 * * *', timezone: 'UTC', mode: 'live', keep: 7, max_minutes: 30, next_run: '2026-12-27T03:00:00Z', last_backup: copy, ...more });
const volume = (v, then) => async (p) => {
	const answer = (data) => (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
	await p.route('**/api/v1/actions/volumes.list', answer({ service: 'shop/web', target: true, volumes: [v] }));
	await p.route('**/api/v1/actions/loads.get', answer({}));
	await p.reload();
	await p.getByTestId('volume').waitFor();
	await p.addStyleTag({ content: 'aside.status { display: none !important; } .volume .actions { gap: 1.25rem; margin-block: 1.25rem; }' });
	await then?.(p);
	await p.getByTestId('volume').scrollIntoViewIfNeeded();
};
// The upload of an archive, up to the checked file.
const files = async (p) => {
	await volume(uploads())(p);
	await p.addStyleTag({ content: 'dialog fieldset { margin-block: 1.25rem; }' });
	await checked(p, 'files.tar.gz', { button: /^Load files/, field: 'Archive file', reload: false });
};
const ready = { id: 2, state: 'ready', reason: 'load', since: '2026-12-26T10:00:00Z', size_bytes: 52_000_000, size_at: '2026-12-26T10:00:00Z' };
const app = '/services/shop/web?section=storage';
const loadFiles = (p) => p.getByRole('button', { name: /^Load files/ });

export default [
	['loading-data-open', '/databases', null, win, 620, [link('Databases'), (p) => p.locator('main').getByRole('link', { name: 'shop/db' }).first()]],
	['loading-data-button', '/databases/shop/db', null, card, undefined, [(p) => p.getByRole('button', { name: 'Load a dump' })]],
	['loading-data-dialog', '/databases/shop/db', press('Load a dump'), dialog, undefined, [(p) => p.getByLabel('Dump file'), inDialog('Upload and check')]],
	['loading-data-ready', '/databases/shop/db', (p) => checked(p), dialog, undefined, [(p) => p.getByLabel('Type shop/db to confirm'), inDialog('Load the dump')]],
	['loading-data-done', '/databases/shop/db', answered('loads.get', LOADED), card],
	['loading-data-apps', '/databases/shop/db', mysql, dialog, undefined, [(p) => p.getByRole('dialog').locator('fieldset')]],
	['loading-data-refresh', '/databases/shop/db', null, main, 420, [(p) => p.getByRole('button', { name: 'Refresh', exact: true })]],
	['loading-data-files-button', app, volume(uploads()), (p) => [p.getByTestId('volume')], undefined, [loadFiles]],
	['loading-data-files-dialog', app, volume(uploads(), (p) => loadFiles(p).click()), dialog, undefined, [(p) => p.getByLabel('Archive file'), inDialog('Upload and check')]],
	['loading-data-files-ready', app, files, dialog, undefined, [(p) => p.getByRole('dialog').locator('fieldset'), inDialog('Load into a new volume')]],
	['loading-data-files-switch', app, volume(uploads({ spares: [ready] })), (p) => [p.getByTestId('volume')], undefined, [(p) => p.getByTestId('volume').getByRole('button', { name: /^Switch to it/ })]]
];
