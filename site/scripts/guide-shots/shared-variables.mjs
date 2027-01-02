import { main, win, panel, dialog, button, inDialog, press } from './_helpers.mjs';

const menu = (p) => p.getByRole('link', { name: 'Projects', exact: true }).first();
const shop = (p) => p.locator('[data-project="shop"]');
const tab = (p) => p.getByRole('navigation', { name: 'Project pages' }).getByRole('link', { name: 'Variables', exact: true });
const first = (name) => (p) => p.getByRole('button', { name }).first();
const field = (name) => (p) => p.getByRole('dialog').getByLabel(name, { exact: true });

const add = async (p) => {
	await press('Add variable')(p);
	await field('Name')(p).fill('SMTP_HOST');
	await field('Value')(p).fill('smtp.example.com');
};
const menuOf = (name) => (p) => p.getByRole('button', { name: `Actions for ${name}` }).click();

// A reference typed into the variables of a service; nothing is saved.
const typed = async (p) => {
	await p.getByRole('button', { name: 'Show values' }).click();
	const box = p.getByRole('textbox', { name: 'Environment variables of shop/web' });
	await box.click();
	await box.press('ControlOrMeta+End');
	await box.pressSequentially('\nMAIL_API_KEY=${{environment.MAIL_API_KEY}}');
};
// What the page says after a Save: the request is answered here, so the demo keeps its data.
const notApplied = async (p) => {
	await p.route('**/api/v1/actions/services.env_set', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data: { service: 'shop/web', version: 4, applied: false } }) }));
	await typed(p);
	await p.getByRole('button', { name: 'Save variables' }).click();
	await p.getByRole('button', { name: 'Deploy now' }).waitFor();
};
// Services that still run older values: the demo has none.
const stale = (then) => async (p) => {
	await p.route('**/api/v1/actions/projects.variables', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		body.data.stale = [{ service: 'shop/api', build_again: false }, { service: 'shop/worker', build_again: false }];
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('button', { name: 'Deploy 2 services' }).waitFor();
	await then?.(p);
};
// The values behind the code, with example values: the demo answers no code.
const revealed = (button) => async (p) => {
	await p.route('**/api/v1/actions/projects.variables_reveal', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data: { version: 1, variables: [{ name: 'LOG_LEVEL', value: 'info' }, { name: 'MAIL_API_KEY', value: 'example-key-not-real' }] } }) }));
	await p.getByRole('button', { name: button }).click();
	await p.getByRole('dialog').getByRole('textbox').first().click();
	await p.keyboard.type('123456');
	await p.getByRole('dialog').getByRole('button', { name: 'Show values' }).click();
};
const environmentCard = (p) => panel('Environment variables: production')(p);

export default [
	['shared-variables-1-open', '/projects', null, win, 975, [menu, shop]],
	['shared-variables-2-tab', '/projects/shop/variables', null, main, 900, [tab]],
	['shared-variables-3-add', '/projects/shop/variables', null, main, 420, [button('Add variable')]],
	['shared-variables-4-form', '/projects/shop/variables', add, dialog, undefined, [field('Where'), field('Name'), inDialog('Save variable')]],
	['shared-variables-5-copy', '/projects/shop/variables', menuOf('MAIL_API_KEY'), (p) => [...environmentCard(p), p.locator('.menu-button-root .pop')], undefined, [(p) => p.getByRole('button', { name: 'Copy reference' })]],
	['shared-variables-6-write', '/services/shop/web/environment', typed, panel('Environment variables'), undefined, [(p) => p.getByRole('textbox', { name: 'Environment variables of shop/web' }), button('Save variables')]],
	['shared-variables-7-deploy', '/services/shop/web/environment', notApplied, (p) => [p.getByTestId('env-saved')], undefined, [button('Deploy now')]],
	['shared-variables-8-stale', '/projects/shop/variables', stale(), main, 560, [button('Deploy 2 services')]],
	['shared-variables-9-stale-confirm', '/projects/shop/variables', stale(press('Deploy 2 services')), dialog, undefined, [inDialog('Deploy')]],
	['shared-variables-10-reveal', '/projects/shop/variables', null, environmentCard, undefined, [first(/^Reveal values of environment/), first(/^Edit as \.env.*environment/)]],
	['shared-variables-11-code', '/projects/shop/variables', press(/^Reveal values of environment/), dialog, undefined, [(p) => p.getByRole('dialog').locator('#var-code').first(), inDialog('Show values')]],
	['shared-variables-12-shown', '/projects/shop/variables', async (p) => (await revealed(/^Reveal values of environment/)(p), await p.getByText('example-key-not-real').first().waitFor()), environmentCard, undefined, [first(/^Hide values/)]],
	['shared-variables-13-env', '/projects/shop/variables', revealed(/^Edit as \.env.*environment/), dialog, undefined, [inDialog('Save variables')]],
];
