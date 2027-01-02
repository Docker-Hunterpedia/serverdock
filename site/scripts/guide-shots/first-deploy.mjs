import { panel, dialog, win, authCard, button, inDialog } from './_helpers.mjs';

// Answers of the demo's API that this guide changes for one picture. Nothing reaches the demo.
const answers = (routes, then) => async (p) => {
	for (const [name, change] of Object.entries(routes)) {
		await p.route(`**/api/v1/actions/${name}`, async (r) => {
			const res = await r.fetch();
			const body = await res.json();
			body.data = typeof change === 'function' ? change(body.data ?? {}) : change;
			await r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: body.data }) });
		});
	}
	await p.reload({ waitUntil: 'networkidle' });
	await then?.(p);
};
const json = (status, body) => (r) => r.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });

// The first sign-in: the demo is already set up, so its answers say it is not.
const setup = (stage) => async (p) => {
	await p.route('**/api/v1/auth/session', json(401, { error: { code: 'unauthorized', message: 'Sign in first.' } }));
	await p.route('**/api/v1/setup/status', json(200, { setup_required: true, passkey_sign_in: false, server_time: '2026-12-26T11:00:00Z', token_file: '/var/lib/serverdock/setup-token', token_expires_at: '2026-12-26T12:00:00Z' }));
	await p.route('**/api/v1/setup/enroll', json(200, { enrollment_id: 'example', secret: 'JBSWY3DPEHPK3PXP', otpauth_uri: 'otpauth://totp/ServerDock:admin?secret=JBSWY3DPEHPK3PXP&issuer=ServerDock' }));
	await p.route('**/api/v1/setup/complete', json(200, { user: { id: 1, username: 'admin' }, csrf: 'example', public_id: 'example', recovery_codes: Array.from({ length: 10 }, (_, i) => `EXAMP-LE${String(i).padStart(3, '0')}`) }));
	await p.goto(new URL('/setup', p.url()).href, { waitUntil: 'networkidle' });
	const next = () => p.getByRole('button', { name: 'Continue' }).click();
	if (stage === 'token') return;
	await p.getByLabel('Setup token').fill('sd_setup_example');
	await next();
	await p.getByLabel('Username').waitFor();
	if (stage === 'account') return;
	await p.getByLabel('Password', { exact: true }).fill('maple river candle orbit');
	await next();
	await p.getByLabel(/Code from your authenticator/).first().waitFor();
	if (stage === 'enroll') return;
	await p.getByLabel(/Code from your authenticator/).first().pressSequentially('123456');
	await p.getByRole('button', { name: 'Create account' }).click();
	await p.getByLabel('I have saved these codes').waitFor();
	if (stage === 'codes') return;
	await p.getByLabel('I have saved these codes').check();
	await next();
	await p.getByLabel('Panel domain').fill('panel.example.com');
};

const noDomain = { applied: true, trusted: false, trusted_for_redirects: false, keep_ip: false, keep_ip_source: 'none', dropped_events: 0, domain: '' };
const checklist = (d) => ({ ...d, checklist: { pending: true, domain: 'localhost', items: [{ action: 'auth.totp_reenroll_begin', label: 'Set up your authenticator again' }, { action: 'auth.change_password', label: 'Change your password' }, { action: 'auth.recovery_regenerate', label: 'Make new recovery codes' }, { action: 'auth.sessions_revoke_others', label: 'Sign out your other sessions' }] } });

const newProject = async (p) => {
	await p.getByRole('button', { name: 'Create project' }).click();
	await p.getByLabel('Project name').fill('hello');
};
const application = async (p) => {
	await p.getByLabel('Name', { exact: true }).fill('web');
	await p.getByLabel('Image', { exact: true }).fill('ghcr.io/example/hello:1.2.3');
	await p.getByLabel(/Port your app listens on/).fill('8080');
	await p.getByLabel(/Domain \(optional\)/).fill('app.example.com');
};
const field = (label, exact = true) => (p) => p.getByLabel(label, { exact });
const inD = (label) => (p) => p.getByRole('dialog').getByLabel(label, { exact: true });
const link = (name, within = 'body') => (p) => p.locator(within).getByRole('link', { name, exact: true }).first();

export default [
	['first-deploy-1-token', '/', setup('token'), authCard, undefined, [field('Setup token'), button('Continue')]],
	['first-deploy-2-account', '/', setup('account'), authCard, undefined, [field('Username'), field('Password'), button('Continue')]],
	['first-deploy-3-authenticator', '/', setup('enroll'), authCard, undefined, [(p) => p.getByLabel(/Code from your authenticator/).first(), button('Create account')]],
	['first-deploy-4-codes', '/', setup('codes'), authCard, undefined, [field('I have saved these codes'), button('Continue')]],
	['first-deploy-5-address', '/', setup('address'), authCard, undefined, [field('Panel domain'), button('Check DNS'), button('Save and continue')]],
	['first-deploy-6-settings', '/settings', null, win, 760, [link('Settings'), (p) => p.locator('main a[href="/settings/panel"]').first()]],
	['first-deploy-7-panel-domain', '/settings/panel', answers({ 'panel.status': noDomain }, (p) => p.getByRole('textbox', { name: 'Panel domain' }).fill('panel.example.com')), panel('Panel domain'), undefined, [(p) => p.getByRole('textbox', { name: 'Panel domain' }), button('Check DNS'), button('Save panel domain')]],
	['first-deploy-8-secure', '/settings/panel', null, panel('Panel domain'), undefined, [(p) => p.locator('dt:text-is("HTTPS") + dd')]],
	['first-deploy-9-checklist', '/settings/security', answers({ 'panel.status': checklist }, async (p) => {
		await p.getByTestId('checklist').waitFor();
		// The demo runs on localhost; on a server this is the panel's own name.
		await p.getByTestId('checklist').evaluate((e) => {
			for (const n of e.querySelector('p').childNodes) n.textContent = n.textContent.replace('localhost', 'panel.example.com');
		});
	}), (p) => [p.getByTestId('checklist')], undefined, [(p) => p.getByTestId('checklist').locator('ul')]],
	['first-deploy-10-passkey', '/settings/security/passkeys', answers({ 'auth.passkeys_list': { available: true, panel_domain: 'localhost', passkeys: [] } }), (p) => [p.locator('main')], 560, [button('Add a passkey…')]],
	['first-deploy-11-projects', '/projects', null, win, 620, [link('Projects'), button('Create project')]],
	['first-deploy-12-project-name', '/', newProject, dialog, undefined, [inD('Project name'), inDialog('Create project')]],
	['first-deploy-13-choose', '/projects/hello?new=1', null, win, 760, [(p) => p.locator('main').getByText('Docker image', { exact: true }).locator('xpath=ancestor::*[self::a or self::button][1]')]],
	['first-deploy-14-form', '/services/new?project=hello', application, panel('Image and name'), undefined, [field('Name'), field('Image'), (p) => p.getByLabel(/Port your app listens on/)]],
	['first-deploy-15-create-and-deploy', '/services/new?project=hello', async (p) => {
		await p.getByLabel('Name', { exact: true }).fill('web');
		await p.getByLabel('Image', { exact: true }).fill('ghcr.io/example/hello:1.2.3');
		await p.getByText('Environment variables (optional)').click();
		await p.getByLabel('Environment variables of the new service').fill('LOG_LEVEL=info\nAPI_KEY=example');
	}, (p) => [p.locator('details.more').first(), p.getByRole('button', { name: 'Create and deploy' })], undefined, [(p) => p.getByRole('button', { name: /^Secret: API_KEY/ }), button('Create and deploy')]],
	['first-deploy-16-stages', '/services/shop/web/deploys/18', null, (p) => [p.locator('main')], 760],
	['first-deploy-17-domains-tab', '/services/shop/web/domains', null, (p) => [p.locator('main')], 620, [link('Domains', 'main'), link('Add domain', 'main')]],
	['first-deploy-18-add-domain', '/services/shop/web/domains/new', (p) => p.getByLabel('Domain name').fill('app.example.com'), panel('Add domain to web'), undefined, [field('Domain name'), button('Check DNS'), button('Add domain')]],
	['first-deploy-19-secure', '/services/shop/web/domains', null, (p) => [p.locator('main')], 620, [(p) => p.locator('tr[data-row="shop.example.com"] td').first()]],
	['first-deploy-20-passphrase', '/settings/backups', answers({ 'system.maintenance': (d) => ({ ...d, backup: { ...d.backup, passphrase_set: false, daily_on: true, archives: [], newest: undefined } }) }), (p) => [p.locator('main')], 760, [button('Set a passphrase…')]],
	['first-deploy-21-passphrase-window', '/settings/backups', answers({ 'system.maintenance': (d) => ({ ...d, backup: { ...d.backup, passphrase_set: false, newest: undefined } }) }, (p) => p.getByRole('button', { name: 'Set a passphrase…' }).click()), dialog, undefined, [inD('Backup passphrase'), inD('Repeat the passphrase'), inDialog('Set passphrase…')]],
	['first-deploy-22-storage', '/settings/backups/storage', null, (p) => [p.locator('main')], 760, [button('Add a target')]],
	['first-deploy-23-schedule', '/databases/shop/db', answers({ 'backups.list': (d) => ({ ...d, target_name: 'Offsite' }) }), panel('Backup schedule'), undefined, [(p) => p.getByRole('radio').first().locator('xpath=ancestor::fieldset[1]'), button('Save schedule')]],
];
