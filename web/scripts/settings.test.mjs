// The Settings home logic (plan 0027): the status words, the worst-first strip and the redirect table. One test per row of
// the URL map in docs/design/settings/index.html.
import assert from 'node:assert/strict';
import test from 'node:test';
import { GROUPS, redirectFor, statusOf, worst } from '../src/lib/settings.ts';

const ok = () => ({
	security: { totp_on: true, passkeys: 1, recovery_codes_left: 10 },
	sessions: { count: 3, others: 2 },
	tokens: { active: 2, expiring_soon: 0 },
	panel: { domain: 'panel.example.com', trusted: true },
	https: { domains: 4, needs_action: 0 },
	certificates: { count: 3, expiring: 0, expired: 0, unused: 0 },
	notifications: { channels: 2, failing: 0, last_sent_at: '2026-06-01T09:14:00Z' },
	registries: { count: 1 },
	builds: { github_app: true, git_tokens: 1 },
	backups: { passphrase_set: true, daily_on: true, last_at: '2026-06-01T03:00:00Z', last_outcome: 'ok', stale: false },
	updates: { running: 'v0.1.0', newer: false },
	housekeeping: { last_at: '2026-06-01T04:00:00Z', last_outcome: 'ok', disk_pct: 61 }
});

test('every card has a status in the quiet case, and none needs action', () => {
	const s = ok();
	for (const g of GROUPS) for (const c of g.cards) assert.ok(statusOf(c.key, s).text.length > 0, c.key);
	assert.equal(worst(s), undefined);
	assert.equal(statusOf('security', s).text, 'Two-factor on · 1 passkey · 10 recovery codes');
	assert.equal(statusOf('notifications', s).text, '2 channels · last sent 09:14 UTC');
});

test('a section the server could not read says so and is not a problem', () => {
	const s = ok();
	s.sessions = { unavailable: true };
	assert.deepEqual(statusOf('sessions', s), { icon: 'info', text: 'Status unavailable', tone: 'info' });
	assert.equal(worst(s), undefined);
	assert.equal(statusOf('sessions', undefined).text, 'Status unavailable');
});

test('the strip picks an error before a warning, then the first in group order', () => {
	const s = ok();
	s.tokens = { active: 2, expiring_soon: 1, soonest_days: 6 };
	s.https = { domains: 4, needs_action: 1 };
	assert.equal(worst(s)?.card.key, 'tokens');
	s.certificates = { count: 3, expiring: 0, expired: 1, unused: 0 };
	assert.equal(worst(s)?.card.key, 'certificates');
	assert.equal(statusOf('tokens', s).text, '2 active · 1 expires in 6 days');
});

test('backups and housekeeping words', () => {
	const s = ok();
	s.backups.passphrase_set = false;
	assert.equal(statusOf('backups', s).tone, 'warn');
	s.housekeeping.disk_pct = 91;
	assert.equal(statusOf('housekeeping', s).tone, 'warn');
});

const rows = [
	['/settings/security', '#sessions-heading', '/settings/security/sessions'],
	['/settings/security', '#tokens-heading', '/settings/security/tokens'],
	['/settings/security', '#passkeys-heading', '/settings/security/passkeys'],
	['/settings/security', '#panel-heading', '/settings/security/server'],
	['/settings/security', '#password-heading', '/settings/security/sign-in#password-heading'],
	['/settings/security', '#totp-heading', '/settings/security/sign-in#totp-heading'],
	['/settings/security', '#codes-heading', '/settings/security/sign-in#codes-heading'],
	['/settings/backups', '#target', '/settings/backups/storage'],
	['/settings/maintenance', '#updates', '/settings/updates'],
	['/settings/maintenance', '#backups', '/settings/backups'],
	['/settings/maintenance', '', '/settings/backups']
];
for (const [p, h, to] of rows) test(`${p}${h} goes to ${to}`, () => assert.equal(redirectFor(p, h), to));

test('a current URL is not redirected', () => {
	assert.equal(redirectFor('/settings/security', ''), undefined);
	assert.equal(redirectFor('/settings/security/sessions', '#x'), undefined);
	assert.equal(redirectFor('/settings/backups', ''), undefined);
	assert.equal(redirectFor('/settings/security/', '#tokens-heading'), '/settings/security/tokens');
});

test('a link the server still sends maps to the new URL', async () => {
	const { currentHref } = await import('../src/lib/settings.ts');
	assert.equal(currentHref('/settings/maintenance#updates'), '/settings/updates');
	assert.equal(currentHref('/settings/maintenance#backups'), '/settings/backups');
	assert.equal(currentHref('/settings/panel'), '/settings/panel');
});

test('certificate status words', async () => {
	const { certStatus, dropped, worstCert, usedByCount } = await import('../src/lib/certs.ts');
	const c = (days_left, state, n) => ({ days_left, state, used_by: Array(n).fill('a.example.com') });
	assert.equal(certStatus(c(400, 'valid', 2)).text, 'Valid');
	assert.equal(certStatus(c(400, 'valid', 0)).text, 'Not used');
	assert.equal(certStatus(c(12, 'expiring', 2)).text, 'Expires in 12 days');
	assert.equal(certStatus(c(-9, 'expired', 1)).text, 'Expired 9 days ago. Browsers reject it.');
	assert.equal(certStatus(c(-9, 'expired', 1)).icon, 'error');
	assert.deepEqual(dropped(['a', 'b'], ['a']), ['b']);
	assert.equal(usedByCount(0), 'No domain');
	assert.equal(usedByCount(1), '1 domain');
	assert.equal(worstCert([{ ...c(12, 'expiring', 1), name: 'x' }, { ...c(3, 'expiring', 1), name: 'y' }, { ...c(1, 'expiring', 0), name: 'z' }])?.name, 'y');
});
