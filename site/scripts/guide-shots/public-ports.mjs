import { panel, win, dialog, button, inDialog, press } from './_helpers.mjs';

const NET = '/services/shop/web/settings?part=network';
const DB = '/databases/shop/db';
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
// The status bar stays at the bottom of the window and would lie over a long page.
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });

const PORT = { service: 'shop/web', proto: 'tcp', public_port: 1883, container_port: 1883, public: false, allow: ['203.0.113.7'], state: 'open' };
const DBPORT = {
	service: 'shop/db', proto: 'tcp', public_port: 15432, container_port: 5432, public: false, allow: ['203.0.113.7'], state: 'open',
	database: { engine: 'postgres', names: ['panel.example.com'], password_variable: 'POSTGRES_PASSWORD', user: 'shop', db_name: 'shop', url: 'postgres://shop:<password>@panel.example.com:15432/shop?sslmode=verify-full&sslrootcert=serverdock-ca.pem', ca_usage: 'Save the certificate authority as serverdock-ca.pem where the program runs.' }
};

// The ports and the pooler are answered here: the demo cannot read them. For these pictures only.
const ports = (list, then) => async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/ports.list', (r) => r.fulfill(json({ ports: list, answered: true })));
	await p.route('**/api/v1/actions/databases.pooler_get', (r) => r.fulfill(json({ present: false, direct_holders: ['shop/api', 'shop/worker'] })));
	await p.reload();
	await p.waitForLoadState('networkidle');
	await then?.(p);
};
const heading = (p) => p.getByRole('heading', { name: 'TCP and UDP ports' });
const section = (p) => [p.locator('#ports')];
const filled = async (p) => {
	await p.locator('#port-outside').fill('1883');
	await p.locator('#port-inside').fill('1883');
	await p.locator('#port-ranges').fill('203.0.113.7');
	await p.getByRole('button', { name: 'Open port' }).scrollIntoViewIfNeeded();
};
const opening = async (p) => {
	await filled(p);
	await p.getByRole('button', { name: 'Open port' }).click();
	await p.getByRole('dialog').waitFor();
};
const closing = async (p) => {
	await p.getByRole('button', { name: 'Close TCP 1883' }).click();
	await p.getByRole('dialog').waitFor();
};
const formPart = (p) => [p.locator('#ports form')];

const access = async (p) => {
	await p.getByRole('button', { name: 'Set up access' }).click();
	await p.locator('#access-port').fill('15432');
	await p.locator('#access-ranges').fill('203.0.113.7');
	await p.locator('#access-names').fill('panel.example.com');
};
const checked = async (p) => {
	await p.route('**/api/v1/actions/databases.open_access', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ plan: { summary: 'Port 15432 opens to shop/db for the addresses listed, over TLS.', steps: ['the command before a deploy of shop/db'] } }) }));
	await access(p);
	await p.getByRole('button', { name: 'Check', exact: true }).click();
	await p.getByRole('checkbox').first().check();
};
const card = panel('Access from outside');

export default [
	['public-ports-1-open', '/projects/shop/grid', null, win, 900, [(p) => p.locator('main [data-service="web"]').first()]],
	['public-ports-2-part', '/services/shop/web', null, win, 600, [(p) => p.getByRole('link', { name: 'Networking' })]],
	['public-ports-3-ports', NET, ports([], filled), formPart, undefined, [(p) => p.getByRole('group', { name: 'Protocol' }), (p) => p.locator('#port-outside'), (p) => p.locator('#port-inside')]],
	['public-ports-4-who', NET, ports([], filled), formPart, undefined, [(p) => p.getByRole('group', { name: 'Who may connect' }), (p) => p.locator('#port-ranges'), button('Open port')]],
	['public-ports-5-confirm', NET, ports([], opening), dialog, undefined, [inDialog('Open port')]],
	['public-ports-6-state', NET, ports([PORT], (p) => heading(p).scrollIntoViewIfNeeded()), (p) => [heading(p), p.locator('#ports [data-testid="port"]')], undefined, [(p) => p.locator('#ports [data-testid="port"]')]],
	['public-ports-7-close', NET, ports([PORT], closing), dialog, undefined, [inDialog('Close port')]],
	['public-ports-8-held', NET, ports([{ ...PORT, state: 'held' }], (p) => heading(p).scrollIntoViewIfNeeded()), (p) => [heading(p), p.locator('#ports [data-testid="port"]')], undefined, [button('Confirm TCP 1883')]],
	['public-ports-9-databases', '/databases', null, win, 520, [(p) => p.getByRole('link', { name: 'Databases', exact: true }).first(), (p) => p.getByRole('link', { name: 'shop/db' }).first()]],
	['public-ports-10-setup', DB, ports([]), card, undefined, [button('Set up access')]],
	['public-ports-11-form', DB, ports([], access), card, undefined, [(p) => p.locator('#access-port'), (p) => p.locator('#access-ranges'), button('Check')]],
	['public-ports-12-check', DB, ports([], checked), card, undefined, [(p) => p.locator('#access-step-0'), button('Open access')]],
	['public-ports-13-opened', DB, ports([DBPORT]), card, 622, [button('Copy connection string'), button('Download certificate authority')]],
	['public-ports-14-close', DB, ports([DBPORT], async (p) => (await p.getByRole('button', { name: 'Close access' }).click(), await p.getByRole('dialog').waitFor())), dialog, undefined, [inDialog('Close access')]],
];
