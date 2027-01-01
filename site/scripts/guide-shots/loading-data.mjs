import { dialog, press } from './_helpers.mjs';

// "Load a dump" up to the checked file. The demo takes no upload, so the answers are given here, for these pictures only.
const checked = async (p) => {
	let load;
	const answer = (data) => ({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data }) });
	await p.route('**/api/v1/actions/loads.get', (r) => r.fulfill(answer(load ? { load } : {})));
	await p.route('**/api/v1/actions/loads.begin', (r) => {
		const b = r.request().postDataJSON();
		load = { upload: 'demo', state: 'ready', name: b.name, bytes: b.bytes, format: 'pg_custom', mine: true, created_at: new Date().toISOString(), findings: { version: '17.2', tables: ['customers', 'orders', 'order_items', 'products'] } };
		return r.fulfill(answer({ upload: 'demo' }));
	});
	await p.route('**/api/v1/loads/*', (r) => r.fulfill({ status: 200, json: {} }));
	await p.reload();
	await press('Load a dump')(p);
	await p.getByLabel('Dump file').setInputFiles({ name: 'shop.pgc', mimeType: 'application/octet-stream', buffer: Buffer.alloc(12_000_000, 'PGDMP') });
	await p.getByRole('button', { name: 'Upload and check' }).click();
	await p.getByRole('heading', { name: 'The file was checked' }).waitFor();
};

export default [
	['loading-data-dialog', '/databases/shop/db', press('Load a dump'), dialog],
	['loading-data-ready', '/databases/shop/db', checked, dialog]
];
