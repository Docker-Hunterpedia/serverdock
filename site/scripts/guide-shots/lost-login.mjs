import { panel, button, win, authCard } from './_helpers.mjs';

// The pages of a lost login. Codes, keys and names are made up and given here, for these pictures only.
const act = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const raw = (data) => ({ contentType: 'application/json', body: JSON.stringify(data) });
const ENROLL = { username: 'alex', enrollment_id: 'example', secret: 'EXAMPLEEXAMPLEEXAMPLEEXAMPLE2345', otpauth_uri: 'otpauth://totp/ServerDock:alex?secret=EXAMPLEEXAMPLEEXAMPLEEXAMPLE2345&issuer=ServerDock' };
const CODES = Array.from({ length: 10 }, (_, i) => `example-code-${String(i + 1).padStart(2, '0')}`);

const at = (path, then) => async (p) => {
	await p.goto(new URL(path, p.url()).href, { waitUntil: 'networkidle' });
	await p.locator('h1').first().waitFor();
	await p.waitForTimeout(500);
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await then?.(p);
};
const reset = (upTo) => async (p) => {
	await p.route('**/api/v1/reset/begin', (r) => r.fulfill(raw(ENROLL)));
	await p.route('**/api/v1/reset/complete', (r) => r.fulfill(raw({ user: { id: 2, username: 'alex' }, csrf: 'example', public_id: 'example', recovery_codes: CODES })));
	await p.goto(new URL('/reset', p.url()).href, { waitUntil: 'networkidle' });
	await p.getByLabel('Reset code').fill('sdreset_example');
	if (upTo === 'code') return p.waitForTimeout(2000);
	await p.getByRole('button', { name: 'Continue' }).click();
	await p.getByLabel('Password', { exact: true }).fill('a long example passphrase');
	if (upTo === 'password') return;
	await p.getByRole('button', { name: 'Continue' }).click();
	await p.getByRole('button', { name: 'Save new login' }).waitFor();
	if (upTo === 'enroll') return;
	await p.locator('#code').first().pressSequentially('123456');
	await p.getByRole('button', { name: 'Save new login' }).click();
	await p.getByLabel('I have saved these codes').check();
};
const members = (p) => p.route('**/api/v1/actions/members.list', (r) => r.fulfill(act({ people: [{ id: 1, username: 'admin', role: 'admin', joined: '2026-10-01T09:00:00Z', last_seen_at: '2026-12-26T10:00:00Z', sessions: 2, tokens: 1, passkeys: 1, auto_updates: 0 }, { id: 2, username: 'alex', role: 'member', joined: '2026-12-06T09:00:00Z', last_seen_at: '2026-12-20T08:00:00Z', sessions: 0, tokens: 0, passkeys: 0, auto_updates: 0 }], invitations: [] })));
// What happened lately, on the fixed day of the pictures.
const ACTIVITY = { items: [
	{ kind: 'signed_in', at: '2026-12-26T10:58:00Z', by: 'alex', result: 'ok' },
	{ kind: 'environment_changed', at: '2026-12-26T09:20:00Z', by: 'alex', result: 'ok', subject: 'shop/api' },
	{ kind: 'deploy', at: '2026-12-25T15:05:00Z', by: 'alex', result: 'ok', subject: 'shop/web', number: 18, status: 'succeeded', deploy_kind: 'deploy', active_number: 18 },
] };
const recent = async (p) => {
	await p.route('**/api/v1/actions/activity.recent', (r) => r.fulfill(act(ACTIVITY)));
	await at('/infrastructure')(p);
};
const help = async (p) => p.getByText("Can't sign in?").click();

/** The sign-in page names the address it was opened at: show the example one. */
const exampleHost = (p) =>
	p.evaluate(() => {
		const walk = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
		while (walk.nextNode()) walk.currentNode.data = walk.currentNode.data.replaceAll(location.host, 'panel.example.com');
	});

export default [
	['lost-login-recovery', '/login', at('/login/2fa', (p) => p.getByRole('button', { name: 'Use a recovery code instead' }).click()), authCard, undefined, [(p) => p.getByLabel('Recovery code'), button('Verify')]],
	['lost-login-security', '/', at('/settings/security/sign-in'), win, 900, [button(/Replace authenticator/)]],
	['lost-login-remove', '/', async (p) => (await members(p), await at('/settings/people')(p)), panel('People'), undefined, [button(/^Remove/), button(/Invite someone/)]],
	['lost-login-signin', '/login', async (p) => (await help(p), await exampleHost(p)), authCard, undefined, [(p) => p.getByRole('link', { name: 'I have a reset code' })]],
	['lost-login-code', '/reset', reset('code'), authCard, undefined, [(p) => p.getByLabel('Reset code'), button('Continue')]],
	['lost-login-password', '/reset', reset('password'), authCard, undefined, [(p) => p.getByLabel('Password', { exact: true }), button('Continue')]],
	['lost-login-authenticator', '/reset', reset('enroll'), authCard, undefined, [button('Save new login')]],
	['lost-login-codes', '/reset', reset('codes'), authCard, undefined, [button('Download as text'), button('Continue')]],
	['lost-login-activity', '/', recent, panel('Recent activity'), undefined, []],
];
