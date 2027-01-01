import { panel, dialog, button, inDialog, win } from './_helpers.mjs';

// The demo has no internal CA: the answers are given here, for these pictures only. Each picture starts on the
// home page, sets the answers and only then opens its page.
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const NAME = 'wiki.corp.internal';
const ca = (over = {}) => ({ name: 'Home network', state: 'active', zones: ['corp.internal'], created_at: '2026-12-01T00:00:00Z', not_after: '2031-12-01T00:00:00Z', fingerprint: 'ab'.repeat(32), root_pem: 'example', names: [], ...over });
const domain = (over = {}) => ({ name: NAME, service: 'shop/web', source: 'upload', state: 'needs_action', primary: false, ...over });
const SIGNED = { internal_ca: true, installed: true, state: 'installed', not_after: '2027-03-26T00:00:00Z', requested_at: '2026-12-26T10:00:00Z' };

const at = (path, answers = {}, then) => async (p) => {
	const all = { 'internal_ca.get': { cas: [ca()] }, 'domains.list': { domains: [domain()] }, ...answers };
	for (const [name, data] of Object.entries(all)) await p.route(`**/api/v1/actions/${name}`, (r) => r.fulfill(json(data)));
	await p.goto(new URL(path, p.url()).href, { waitUntil: 'networkidle' });
	await p.locator('h1').first().waitFor();
	await p.waitForTimeout(500);
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await then?.(p);
};
const CERTS = '/settings/certificates';
const CERT = `/services/shop/web/domains/${NAME}/certificate`;
const NONE = { 'internal_ca.get': { cas: [] } };
const section = (p) => [p.getByTestId('internal-ca')];
const card = (p) => [p.getByTestId('ca-active')];
const inCard = (name) => (p) => p.getByTestId('ca-active').getByRole('button', { name });
const open = (name) => async (p) => {
	await p.getByRole('button', { name }).first().click();
	await p.getByRole('dialog').waitFor();
};
const makeForm = async (p) => {
	await open('Make an internal CA…')(p);
	await p.getByRole('dialog').getByLabel('Name').fill('Home network');
	await p.getByRole('dialog').getByLabel('Zones').fill('corp.internal');
};
const signed = { 'internal_ca.get': { cas: [ca({ names: [NAME] })] }, 'domains.list': { domains: [domain({ state: 'secure', site_certificate: SIGNED })] } };
const replaced = { 'internal_ca.get': { cas: [ca({ name: 'Home network 2', fingerprint: 'cd'.repeat(32) }), ca({ state: 'retired', names: [NAME] })] } };

export default [
	['internal-ca-1-open', '/', at(CERTS, NONE), win, 940, [(p) => p.locator('a[href="/settings/certificates"]').first()]],
	['internal-ca-2-make', '/', at(CERTS, NONE), section, undefined, [button('Make an internal CA…')]],
	['internal-ca-3-form', '/', at(CERTS, NONE, makeForm), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Name'), (p) => p.getByRole('dialog').getByLabel('Zones'), inDialog('Make the CA')]],
	['internal-ca-4-download', '/', at(CERTS), card, 640, [inCard('Download the root certificate')]],
	['internal-ca-5-how', '/', at(CERTS, {}, (p) => p.getByText('How to trust it on a device').click()), (p) => [p.getByTestId('ca-active').locator('details')], undefined, [(p) => p.getByText('How to trust it on a device')]],
	['internal-ca-6-add', '/', at('/services/shop/web/domains/new', { 'domains.list': { domains: [] } }, (p) => p.getByLabel('Domain name').fill(NAME)), panel('Add domain to web'), 700, [(p) => p.getByLabel('Domain name'), (p) => p.getByTestId('private-note'), button('Add domain')]],
	['internal-ca-7-certificate', '/', at(CERT), (p) => [p.getByTestId('internal-cert')], undefined, [button('Use the internal CA…')]],
	['internal-ca-8-confirm', '/', at(CERT, {}, open('Use the internal CA…')), dialog, undefined, [inDialog('Use the internal CA')]],
	['internal-ca-9-signed', '/', at(CERT, signed), (p) => [p.getByTestId('internal-cert')], undefined, [(p) => p.getByTestId('ica-use')]],
	['internal-ca-replace', '/', at(CERTS, {}, async (p) => {
		await open('Replace this CA…')(p);
		await p.getByRole('dialog').getByLabel('Name of the new CA').fill('Home network 2');
		await p.getByRole('dialog').getByLabel('Type Home network to confirm').fill('Home network');
	}), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Name of the new CA'), (p) => p.getByRole('dialog').getByLabel('Type Home network to confirm'), inDialog('Replace the CA')]],
	['internal-ca-switch', '/', at(CERTS, replaced), (p) => [p.getByTestId('ca-retired')], undefined, [button('Switch the names to Home network 2…')]],
	['internal-ca-remove', '/', at(CERTS, { 'internal_ca.get': { cas: [ca({ name: 'Home network 2', fingerprint: 'cd'.repeat(32) }), ca({ state: 'retired' })] } }, async (p) => {
		await open('Remove the old root…')(p);
		await p.getByRole('dialog').getByLabel('Removed everywhere').check();
		await p.getByRole('dialog').getByLabel('Type Home network to confirm').fill('Home network');
	}), dialog, undefined, [(p) => p.getByRole('dialog').getByText('Removed everywhere', { exact: true }), (p) => p.getByRole('dialog').getByLabel('Type Home network to confirm'), inDialog('Remove the root')]],
	['internal-ca-confirm-server', '/', at(CERTS, { 'internal_ca.get': { cas: [ca()], unconfirmed_servers: [{ server: 'web1', enrolled_at: '2026-12-24T14:05:00Z', enrolled_from: '203.0.113.30' }] } }), (p) => [p.getByTestId('unconfirmed')], undefined, [button('Confirm web1…')]],
	['internal-ca-restored', '/', at(CERTS, { 'internal_ca.get': { cas: [ca({ unconfirmed: true })] } }), (p) => [p.getByTestId('restored')], undefined, [button('Confirm Home network…')]],
];
