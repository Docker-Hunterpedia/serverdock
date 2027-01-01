import { panel, dialog, button, win, authCard } from './_helpers.mjs';

// The demo has one account only: the people, the invitation and its link are given here, for these pictures only.
const act = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const raw = (data) => ({ contentType: 'application/json', body: JSON.stringify(data) });
const PAGE = '/settings/people';
const person = (id, username, role, over = {}) => ({ id, username, role, joined: '2026-10-01T09:00:00Z', last_seen_at: '2026-12-26T08:00:00Z', sessions: 1, tokens: 0, passkeys: 0, auto_updates: 0, ...over });
const INVITE = { id: 7, username: 'sam', invited_by: 'admin', expires_at: '2026-12-29T11:00:00Z' };
const LIST = { people: [person(1, 'admin', 'admin', { sessions: 2, tokens: 1, passkeys: 1 }), person(2, 'alex', 'member', { joined: '2026-12-06T09:00:00Z' })], invitations: [INVITE] };
const JOINED = { people: [...LIST.people, person(3, 'sam', 'member', { joined: '2026-12-26T09:00:00Z', last_seen_at: '2026-12-26T10:55:00Z' })], invitations: [] };
// Made-up values: nothing here works anywhere.
const ENROLL = { username: 'sam', enrollment_id: 'example', secret: 'EXAMPLEEXAMPLEEXAMPLEEXAMPLE2345', otpauth_uri: 'otpauth://totp/ServerDock:sam?secret=EXAMPLEEXAMPLEEXAMPLEEXAMPLE2345&issuer=ServerDock' };
const CODES = Array.from({ length: 10 }, (_, i) => `example-code-${String(i + 1).padStart(2, '0')}`);

const at = (path, list = LIST, then) => async (p) => {
	await p.route('**/api/v1/actions/members.list', (r) => r.fulfill(act(list)));
	await p.route('**/api/v1/actions/members.invite', (r) => r.fulfill(act({ id: 7, username: 'sam', expires_at: INVITE.expires_at, link: 'https://panel.example.com/join#example-invitation-link' })));
	await p.goto(new URL(path, p.url()).href, { waitUntil: 'networkidle' });
	await p.locator('h1').first().waitFor();
	await p.waitForTimeout(500);
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await then?.(p);
};
const invite = (create) => async (p) => {
	await p.getByRole('button', { name: /Invite someone/ }).click();
	await p.getByRole('dialog').getByLabel('Username').fill('sam');
	if (create) {
		await p.getByRole('button', { name: /Create link/ }).click();
		await p.getByRole('button', { name: 'Copy link' }).waitFor();
	}
};
const join = (upTo) => async (p) => {
	await p.route('**/api/v1/join/begin', (r) => r.fulfill(raw(ENROLL)));
	await p.route('**/api/v1/join/complete', (r) => r.fulfill(raw({ user: { id: 3, username: 'sam' }, csrf: 'example', public_id: 'example', recovery_codes: CODES })));
	await p.goto(new URL('/join#example-invitation-link', p.url()).href, { waitUntil: 'networkidle' });
	await p.getByLabel('Password', { exact: true }).fill('a long example passphrase');
	if (upTo === 'password') return;
	await p.getByRole('button', { name: 'Continue' }).click();
	await p.getByRole('button', { name: 'Create account' }).waitFor();
	if (upTo === 'enroll') return;
	await p.locator('#code').first().pressSequentially('123456');
	await p.getByRole('button', { name: 'Create account' }).click();
	await p.getByLabel('I have saved these codes').check();
};
const press = (name) => (p) => p.getByRole('button', { name }).first().click();
const chain = (...steps) => async (p) => {
	for (const s of steps) await s(p);
};

export default [
	['people-1-open', '/', at(PAGE), win, 900, [(p) => p.locator('a[href="/settings/people"]').first()]],
	['people-2-invite', '/', at(PAGE), panel('People'), undefined, [button(/Invite someone/)]],
	['people-3-name', '/', at(PAGE, LIST, invite(false)), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Username'), button(/Create link/)]],
	['people-4-link', '/', at(PAGE, LIST, invite(true)), dialog, undefined, [button('Copy link'), button('I have copied it')]],
	['people-5-open-invitations', '/', at(PAGE), panel('Open invitations'), undefined, [button(/^Cancel/)]],
	['people-6-password', '/', join('password'), authCard, undefined, [(p) => p.getByLabel('Password', { exact: true }), button('Continue')]],
	['people-7-authenticator', '/', join('enroll'), authCard, undefined, [button('Create account')]],
	['people-8-codes', '/', join('codes'), authCard, undefined, [button('Download as text'), button('Continue')]],
	['people-9-joined', '/', at(PAGE, JOINED), panel('People'), undefined, [(p) => p.getByText('sam', { exact: true }).first()]],
	['people-role', '/', at(PAGE), panel('People'), undefined, [button(/^Make administrator/), button(/^Sign out/), button(/^Remove/)]],
	['people-make-admin', '/', at(PAGE, LIST, press(/^Make administrator/)), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('button', { name: 'Make administrator' })]],
	['people-sign-out', '/', at(PAGE, LIST, press(/^Sign out/)), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('button', { name: 'Sign out everywhere' })]],
	['people-remove', '/', at(PAGE, LIST, chain(press(/^Remove/), async (p) => p.getByRole('dialog').getByRole('textbox').fill('alex'))), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('textbox'), (p) => p.getByRole('dialog').getByRole('button', { name: 'Remove person' })]],
];
