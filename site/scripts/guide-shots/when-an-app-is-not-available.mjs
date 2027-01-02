import { main, win, panel, dialog, button, inDialog, press } from './_helpers.mjs';

// The pictures 6 and 7 are not here: they show the page visitors see, which the proxy writes
// and the demo dashboard does not have. They were taken in Chrome from a proxy with
// example.com names (320 px would be too narrow to read; 700 x 400, dark).

const menu = (p) => p.getByRole('link', { name: 'Projects', exact: true }).first();
const shop = (p) => p.locator('[data-project="shop"]');
const card = panel('Maintenance page');
const message = (p) => p.getByLabel('Message (optional)');
const write = async (p) => {
	await message(p).fill('We are moving the shop to a bigger server. Back at about three o’clock.');
};
// The page after it was turned on, for one picture: the demo's own app stays as it is.
const on = async (p) => {
	await p.route('**/api/v1/actions/services.site', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data, { maintenance: true, message: 'We are moving the shop to a bigger server. Back at about three o’clock.' });
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('button', { name: 'Turn off' }).waitFor();
};

export default [
	['when-an-app-is-not-available-1-open', '/projects', null, win, 975, [menu, shop]],
	['when-an-app-is-not-available-2-domains', '/services/shop/web', null, main, 420, [(p) => p.getByRole('link', { name: 'Domains', exact: true }).first()]],
	['when-an-app-is-not-available-3-message', '/services/shop/web/domains', write, card, undefined, [message, button('Turn on…')]],
	['when-an-app-is-not-available-4-confirm', '/services/shop/web/domains', async (p) => {
		await write(p);
		await press('Turn on…')(p);
	}, dialog, undefined, [inDialog('Show the page')]],
	['when-an-app-is-not-available-5-on', '/services/shop/web/domains', on, card, undefined, [button('Turn off')]],
	['when-an-app-is-not-available-save', '/services/shop/web/domains', async (p) => {
		await on(p);
		await message(p).fill('The move takes longer than planned. Back at about four o’clock.');
	}, card, undefined, [message, button('Save message')]],
];
