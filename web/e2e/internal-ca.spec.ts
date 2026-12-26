import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockServiceDetail, serviceFixture } from './seed';
import { mockDomains } from './domains-helpers';
import type { Locator, Page } from '@playwright/test';

// Plan 0046 G: the internal CA on Settings > Certificates and on a private domain. All answers
// are mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const NAME = 'wiki.corp.internal';
const DEVICES = 'Browsers accept these names only on devices where you installed the root. ServerDock cannot install it or see whether it is there.';
const TRUST = 'Installing the root means trusting this panel as it was when the CA was made. Nobody can check afterwards that the root’s key was really thrown away.';
const REVOKE = 'These certificates cannot be revoked. If this server was taken over, remove the root from every device. It is valid until 23 December 2031.';
const ROOT = '-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n';
const ca = (over: Record<string, unknown> = {}) => ({ name: 'home', zones: ['corp.internal'], state: 'active', root_pem: ROOT, fingerprint: 'ab'.repeat(32), not_after: '2031-12-23T10:00:00Z', created_at: '2026-12-23T10:00:00Z', ...over });
const NOTE = 'A certificate that could not be signed now is signed at the next daily run.';
const retired = ca({ name: 'old', state: 'retired', fingerprint: 'cd'.repeat(32), names: [NAME, 'nas.corp.internal'] });

const WAITS = 'The internal CA waits for your confirmation.';
const alert = (page: Page | Locator) => page.getByRole('alert').filter({ hasText: /\S/ });
const status = (page: Page | Locator) => page.getByRole('status').filter({ hasText: /\S/ });
const expectNoSidewaysScroll = (page: Page) => expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const ok = (data: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
const refusal = (code: string, message: string) => ({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code, message } }) });

/** Records what is posted to an action and answers in turn. */
async function answer(page: Page, action: string, ...replies: ReturnType<typeof ok>[]) {
	const sent: { body: unknown; confirm?: string }[] = [];
	await page.route(`**/api/v1/actions/${action}`, (r) => {
		sent.push({ body: r.request().postDataJSON(), confirm: r.request().headers()['sd-confirm'] });
		return r.fulfill(replies[Math.min(sent.length - 1, replies.length - 1)]);
	});
	return sent;
}

async function settings(page: Page, server: { baseURL: string }, admin: Parameters<typeof signIn>[2], data: unknown) {
	await mockAction(page, 'internal_ca.get', data);
	await signIn(page, server as Parameters<typeof signIn>[1], admin);
	await page.goto(`${server.baseURL}/settings/certificates`);
}

test('the first CA: what it means is said before it is made', async ({ page, server, admin }) => {
	const sent = await answer(page, 'internal_ca.create', ok(ca()));
	await settings(page, server, admin, { cas: [] });
	const section = page.getByTestId('internal-ca');
	await expect(section).toContainText(DEVICES);
	const opener = section.getByRole('button', { name: 'Make an internal CA…' });
	await opener.click();
	const dialog = page.getByRole('dialog', { name: 'Make an internal CA' });
	await expect(dialog.getByRole('textbox', { name: 'Name' })).toBeFocused();
	await expect(dialog).toContainText(TRUST);
	await expectNoAxeViolations(page, 'make an internal CA');
	await page.keyboard.press('Escape');
	await expect(opener).toBeFocused();
	await opener.click();
	await dialog.getByRole('button', { name: 'Make the CA' }).click();
	await expect(alert(page)).toContainText('No CA was made. Fix what is marked.');
	await expect(alert(page)).toBeFocused();
	expect(sent).toEqual([]);
	await dialog.getByRole('textbox', { name: 'Name' }).fill('home');
	await dialog.getByRole('textbox', { name: 'Zones' }).fill('corp.internal\nlan');
	await mockAction(page, 'internal_ca.get', { cas: [ca()] });
	await dialog.getByRole('button', { name: 'Make the CA' }).click();
	await expect(status(page)).toContainText('home was made. Install its root');
	await expect(status(page)).toBeFocused();
	expect(sent.map((s) => s.body)).toEqual([{ name: 'home', zones: ['corp.internal', 'lan'] }]);
	await expect(section.getByTestId('ca-active')).toContainText(REVOKE);
});

test('a CA in use: the root with its fingerprint, how to trust it, and replacing it by typed name', async ({ page, server, admin }) => {
	const sent = await answer(page, 'internal_ca.replace', ok(ca({ name: 'home2' })));
	await settings(page, server, admin, { cas: [ca({ names: [NAME] })] });
	const card = page.getByTestId('ca-active');
	await expect(card).toContainText(TRUST);
	await expect(card).toContainText(REVOKE);
	await expect(card).toContainText(Array(32).fill('AB').join(' '));
	await expect(card).toContainText(NAME);
	// No state is ever called trusted; only Windows' own store has the word.
	await expect(card).not.toContainText(/\btrusted\b(?! Root)/i);
	const [file] = await Promise.all([page.waitForEvent('download'), card.getByRole('button', { name: 'Download the root certificate' }).click()]);
	expect(file.suggestedFilename()).toBe('home-root.crt');
	await card.getByText('How to trust it on a device').click();
	await expect(card).toContainText('Certificate Trust Settings');
	await expectNoSidewaysScroll(page);
	await expectNoAxeViolations(page, 'internal CA in use');
	const opener = card.getByRole('button', { name: 'Replace this CA…' });
	await opener.click();
	const dialog = page.getByRole('dialog', { name: 'Replace home' });
	await expect(dialog.getByRole('heading', { name: 'Replace home' })).toBeFocused();
	await dialog.getByRole('textbox', { name: 'Name of the new CA' }).fill('home2');
	await dialog.getByRole('button', { name: 'Replace the CA' }).click();
	await expect(alert(page)).toContainText('Type home to replace it.');
	expect(sent).toEqual([]);
	await expectNoAxeViolations(page, 'replace the CA');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(opener).toBeFocused();
	await opener.click();
	await dialog.getByRole('textbox', { name: 'Name of the new CA' }).fill('home2');
	await dialog.getByRole('textbox', { name: 'Type home to confirm' }).fill('home');
	await dialog.getByRole('button', { name: 'Replace the CA' }).click();
	await expect(status(page)).toContainText('home2 was made and signs from now on.');
	expect(sent.map((s) => s.body)).toEqual([{ name: 'home2', zones: ['corp.internal'] }]);
});

test('an old root: switch the names with one button, and remove it only with the tick and its name', async ({ page, server, admin }) => {
	const switched = await answer(page, 'domains.use_internal_ca', ok({ applied: true }), refusal('conflict', 'web-2 is not connected'));
	const removed = await answer(page, 'internal_ca.remove', ok({ cas: [ca({ name: 'home' })] }));
	await settings(page, server, admin, { cas: [ca(), retired] });
	await expect(page.getByTestId('ca-active').getByRole('button', { name: 'Replace this CA…' })).toHaveCount(0);
	const card = page.getByTestId('ca-retired');
	await expect(card).toContainText('Its root is still to be removed from the devices.');
	await expect(card).toContainText(Array(32).fill('CD').join(' '));
	await expect(card.getByRole('listitem')).toHaveCount(3);
	await expectNoSidewaysScroll(page);
	await expectNoAxeViolations(page, 'old root');
	await card.getByRole('button', { name: 'Switch the names to home…' }).click();
	const confirm = page.getByRole('dialog', { name: 'Switch 2 names to home?' });
	await expect(confirm.getByRole('button', { name: 'Cancel' })).toBeFocused();
	await confirm.getByRole('button', { name: 'Switch' }).click();
	await expect(alert(page)).toContainText('Switched 1 of 2. Not switched: nas.corp.internal:');
	// Said in the section itself, under its heading: the page does not jump to its top.
	await expect(alert(page.getByTestId('internal-ca'))).toBeFocused();
	const fingerprint = 'ab'.repeat(32);
	expect(switched.map((s) => s.body)).toEqual([{ name: NAME, fingerprint }, { name: 'nas.corp.internal', fingerprint }]);

	const opener = card.getByRole('button', { name: 'Remove the old root…' });
	await opener.click();
	const dialog = page.getByRole('dialog', { name: 'Remove the old root of old?' });
	await expect(dialog.getByRole('heading')).toBeFocused();
	await expect(dialog).toContainText(Array(32).fill('CD').join(' '));
	// The step cannot be skipped: the name alone removes nothing.
	await dialog.getByRole('textbox', { name: 'Type old to confirm' }).fill('old');
	const remove = dialog.getByRole('button', { name: 'Remove the root' });
	await expect(remove).toHaveAttribute('aria-disabled', 'true');
	await remove.click({ force: true });
	await expect(dialog.getByRole('alert')).toContainText('tick “Removed everywhere”');
	expect(removed).toEqual([]);
	await expectNoAxeViolations(page, 'remove the old root');
	await dialog.getByRole('checkbox', { name: 'Removed everywhere' }).check();
	await mockAction(page, 'internal_ca.get', { cas: [ca()] });
	await expect(remove).not.toHaveAttribute('aria-disabled', 'true');
	await remove.click();
	await expect(status(page)).toContainText('The root of old was removed from the list.');
	await expect(status(page.getByTestId('internal-ca'))).toBeFocused();
	expect(removed).toEqual([{ body: { name: 'old', fingerprint: 'cd'.repeat(32), removed_everywhere: true }, confirm: 'old' }]);
});

test('a lost key and a server that was enrolled again', async ({ page, server, admin }) => {
	const confirmed = await answer(page, 'internal_ca.confirm_server', ok({ signed: [NAME], failed: ['nas.corp.internal'], note: NOTE }));
	await settings(page, server, admin, { cas: [ca({ state: 'lost' })], unconfirmed_servers: [{ server: 'web-2', enrolled_at: '2026-12-24T09:30:00Z', enrolled_from: '192.0.2.7' }] });
	await expect(page.getByRole('button', { name: 'Make an internal CA…' })).toBeVisible();
	const card = page.getByTestId('ca-lost');
	await expect(card).toContainText('Its key cannot be opened any more.');
	await expect(card).toContainText('Make a new internal CA');
	await expect(card.getByRole('button', { name: 'Remove the old root…' })).toBeVisible();
	const held = page.getByTestId('unconfirmed');
	await expect(held).toContainText('Confirm web-2.');
	const top = page.getByRole('link', { name: WAITS });
	await expect(top).toBeVisible();
	await expect(held).toContainText('It was enrolled on 24 December 2026, 09:30 UTC from 192.0.2.7.');
	const opener = held.getByRole('button', { name: 'Confirm web-2…' });
	await opener.click();
	const dialog = page.getByRole('dialog', { name: 'Confirm web-2 for the internal CA?' });
	await expect(dialog).toContainText('Confirm only if the machine that enrolled as web-2 is yours');
	await expectNoAxeViolations(page, 'confirm a server');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(opener).toBeFocused();
	expect(confirmed).toEqual([]);
	await opener.click();
	await mockAction(page, 'internal_ca.get', { cas: [ca({ state: 'lost' })] });
	await dialog.getByRole('button', { name: 'Confirm web-2' }).click();
	await expect(alert(page)).toContainText(`Confirmed: web-2. Signed now: ${NAME}. Not signed: nas.corp.internal. ${NOTE}`);
	await expect(held).toHaveCount(0);
	await expect(top).toHaveCount(0);
	expect(confirmed.map((s) => s.body)).toEqual([{ server: 'web-2', enrolled_at: '2026-12-24T09:30:00Z' }]);
});

test('after a restore the CA is confirmed by its fingerprint before it signs', async ({ page, server, admin }) => {
	const sent = await answer(page, 'internal_ca.confirm', ok({ signed: [], note: NOTE }));
	await settings(page, server, admin, { cas: [ca({ unconfirmed: true })] });
	const held = page.getByTestId('restored');
	await expect(held).toContainText('Is home still the CA your devices trust?');
	await expect(held).toContainText(Array(32).fill('AB').join(' '));
	await expectNoSidewaysScroll(page);
	await expectNoAxeViolations(page, 'restored CA');
	// The top of the page says that something waits further down, and leads there.
	await page.getByRole('link', { name: WAITS }).click();
	await expect(page.getByRole('heading', { name: 'Internal CA' })).toBeFocused();
	const opener = held.getByRole('button', { name: 'Confirm home…' });
	await opener.click();
	const dialog = page.getByRole('dialog', { name: 'Is home still the CA your devices trust?' });
	await expect.poll(() => dialog.evaluate((d) => d.contains(document.activeElement))).toBe(true);
	await expectNoAxeViolations(page, 'confirm the CA');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(opener).toBeFocused();
	expect(sent).toEqual([]);
	await opener.click();
	await mockAction(page, 'internal_ca.get', { cas: [ca()] });
	await dialog.getByRole('button', { name: 'Confirm home' }).click();
	await expect(status(page)).toContainText(`Confirmed: home. ${NOTE}`);
	await expect(status(page)).toBeFocused();
	await expect(held).toHaveCount(0);
	expect(sent.map((s) => s.body)).toEqual([{ name: 'home', fingerprint: 'ab'.repeat(32) }]);
});

const domain = (over: Record<string, unknown> = {}) => ({ name: NAME, service: 'shop/web', source: 'upload', state: 'needs_action', ...over });
const site = (state: string, over: Record<string, unknown> = {}) => ({ state, requested_at: '2026-12-23T10:00:00Z', ...over });

async function certificatePage(page: Page, server: { baseURL: string }, admin: Parameters<typeof signIn>[2], d: ReturnType<typeof domain>, cas: unknown[] = [ca()]) {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'web', server: 'web-2', server_status: 'connected' }));
	await mockDomains(page, [d]);
	await mockAction(page, 'certificates.list', { certificates: [] });
	await mockAction(page, 'internal_ca.get', { cas });
	await signIn(page, server as Parameters<typeof signIn>[1], admin);
	await page.goto(`${server.baseURL}/services/shop/web/domains/${NAME}/certificate`);
}

test('a private domain is signed by the internal CA, after a yes to replacing a waiting request', async ({ page, server, admin }) => {
	const sent = await answer(page, 'domains.use_internal_ca', refusal('site_request_waiting', 'a signing request is waiting'), ok({ domain: domain(), applied: true }));
	await certificatePage(page, server, admin, domain());
	await expect(page.getByRole('radio', { name: 'A certificate of the internal CA' })).toBeChecked();
	await expect(page.getByRole('radio', { name: "Let's Encrypt (automatic)" })).toHaveCount(0);
	const card = page.getByTestId('internal-cert');
	await expect(card).toContainText(DEVICES);
	await expectNoSidewaysScroll(page);
	await expectNoAxeViolations(page, 'private domain');
	const opener = card.getByRole('button', { name: 'Use the internal CA…' });
	await opener.click();
	const first = page.getByRole('dialog', { name: `Use the internal CA for ${NAME}?` });
	// Cancel, or the heading when the dialog is taller than the screen.
	await expect.poll(() => first.evaluate((d) => d.contains(document.activeElement))).toBe(true);
	await first.getByRole('button', { name: 'Cancel' }).click();
	await expect(opener).toBeFocused();
	expect(sent).toEqual([]);
	await opener.click();
	await first.getByRole('button', { name: 'Use the internal CA' }).click();
	const replace = page.getByRole('dialog', { name: `Replace the waiting signing request for ${NAME}?` });
	await mockDomains(page, [domain({ state: 'secure', site_certificate: site('installed', { installed: true, internal_ca: true, not_after: '2027-03-23T10:00:00Z' }) })]);
	await mockAction(page, 'internal_ca.get', { cas: [ca({ names: [NAME] })] });
	await replace.getByRole('button', { name: 'Replace and use the internal CA' }).click();
	await expect(status(page)).toContainText(`${NAME} is served with a certificate of home.`);
	const fingerprint = 'ab'.repeat(32);
	expect(sent.map((s) => s.body)).toEqual([{ name: NAME, fingerprint }, { name: NAME, fingerprint, replace: true }]);
	await expect(card.getByTestId('ica-use')).toContainText('Signed by the internal CA. It ends on 2027-03-23.');
	await expect(card).toContainText(REVOKE);
	await expect(card).not.toContainText(/trusted/i);
});

test('another CA that signs by then is read and asked about before anything is signed', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	const sent = await answer(page, 'domains.use_internal_ca', refusal('ca_changed', 'another internal CA signs now'), ok({ domain: domain(), applied: true }));
	await certificatePage(page, server, admin, domain());
	await page.getByTestId('internal-cert').getByRole('button', { name: 'Use the internal CA…' }).click();
	const ask = page.getByRole('dialog', { name: `Use the internal CA for ${NAME}?` });
	await expect(ask).toContainText('home signs a certificate');
	await mockAction(page, 'internal_ca.get', { cas: [ca({ name: 'home2', fingerprint: 'ef'.repeat(32) })] });
	await ask.getByRole('button', { name: 'Use the internal CA' }).click();
	await expect(ask).toContainText('another internal CA signs now');
	await expect(ask).toContainText('home2 signs a certificate');
	expect(sent).toHaveLength(1);
	await ask.getByRole('button', { name: 'Use the internal CA' }).click();
	await expect.poll(() => sent.map((s) => (s.body as { fingerprint: string }).fingerprint)).toEqual(['ab'.repeat(32), 'ef'.repeat(32)]);
});

test('the question about one domain does not stay open over another', async ({ page, server, admin }) => {
	const sent = await answer(page, 'domains.use_internal_ca', ok({ domain: domain(), applied: true }));
	await certificatePage(page, server, admin, domain());
	const other = 'nas.corp.internal';
	await mockDomains(page, [domain(), domain({ name: other })]);
	await page.reload();
	await page.getByTestId('internal-cert').getByRole('button', { name: 'Use the internal CA…' }).click();
	const dialog = page.getByRole('dialog', { name: `Use the internal CA for ${NAME}?` });
	await expect(dialog).toBeVisible();
	// As Back between two certificate pages does: the page component stays.
	await page.evaluate((to) => {
		const a = Object.assign(document.createElement('a'), { href: to });
		document.body.append(a);
		a.click();
	}, `/services/shop/web/domains/${other}/certificate`);
	await expect(page).toHaveURL(new RegExp(`/domains/${other}/certificate$`));
	await expect(page.getByRole('dialog')).toHaveCount(0);
	expect(sent).toEqual([]);
});

test('what was asked for and not installed is said with its reason', async ({ page, server, admin }) => {
	await certificatePage(page, server, admin, domain({ state: 'secure', site_certificate: site('requested', { installed: true, internal_ca: true, not_after: '2027-03-23T10:00:00Z', reason: 'web-2 refused the certificate' }) }), [ca({ names: [NAME] })]);
	const state = page.getByTestId('internal-cert').getByTestId('ica-state');
	await expect(state).toContainText('The last certificate was not installed. Why: web-2 refused the certificate');
	await mockDomains(page, [domain({ site_certificate: site('failed', { installed: true, internal_ca: true, reason: 'the server does not hold this certificate.' }) })]);
	await page.reload();
	await expect(state).toContainText('Not on the server. Why: the server does not hold this certificate.');
	await expectNoAxeViolations(page, 'not on the server');
});

test('adding a private name asks no public authority', async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'web' }));
	await mockDomains(page, []);
	const sent = await answer(page, 'domains.add', refusal('conflict', 'a private name is served only with a certificate of the internal CA'));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/web/domains/new`);
	await page.getByRole('textbox', { name: 'Domain name' }).fill(NAME);
	await expect(page.getByTestId('private-note')).toContainText(DEVICES);
	await expect(page.getByRole('radio', { name: /Let's Encrypt/ })).toHaveCount(0);
	await expectNoSidewaysScroll(page);
	await expectNoAxeViolations(page, 'add a private name');
	await page.getByRole('button', { name: 'Add domain' }).click();
	await page.getByRole('dialog').getByRole('button', { name: `Add ${NAME}` }).click();
	await expect(alert(page)).toContainText('The domain was not added.');
	expect(sent.map((s) => s.body)).toEqual([{ service: 'shop/web', name: NAME, source: 'upload' }]);
});
