import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, tabToElement, target, test } from './fixtures';
import { mockAction, mockActionError, seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0040, G2: a service's Protection tab.
test.use({ storageState: { cookies: [], origins: [] } });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const small = await page.locator('main button:visible, main input:not([type=radio]):not([type=checkbox]):visible, main select:visible, dialog[open] button:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5 && !e.classList.contains('link')).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}

const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]').first();
const state = (page: Page) => page.getByTestId('guard-state');

async function open(page: Page, server: TestServer, admin: Admin, tab = 'protection') {
	seedService(server, { project: 'shop', name: 'api', deploys: [{ number: 1, live: true }] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/${tab}`);
}

const SETTINGS = {
	request_id: 'off',
	log: { mode: 'off', sample: 1, days: 7, address: 'full' },
	probes: 'off',
	bans: 'off',
	sensitive: {},
	excluded: ['/api/'],
	headers: {}
};
const GUARD = { service: 'shop/api', version: 3, status: { state: 'off' }, settings: SETTINGS, rules: [] as object[], domains: 1 };

test('a saved limit is never called enforcing before the server confirmed it', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await expect(state(page)).toHaveAttribute('data-state', 'off');
	await sound(page, 'the protection tab, off');
	await page.getByLabel('Requests a minute per visitor').fill('0');
	await page.getByRole('button', { name: 'Save protection' }).click();
	await expect(alert(page)).toContainText('a whole number from 1');
	await expect(page.getByLabel('Requests a minute per visitor')).toHaveAttribute('aria-invalid', 'true');
	await expect(page.getByLabel('Requests a minute per visitor')).toHaveAccessibleDescription(/600 is a good start.*a whole number from 1/);
	await page.getByLabel('Requests a minute per visitor').fill('600');
	await page.getByRole('button', { name: 'Save protection' }).click();
	await expect(status(page)).toContainText('Saved.');
	await expect(status(page)).toBeFocused();
	await expect(status(page)).toBeInViewport();
	await expect(state(page)).not.toHaveAttribute('data-state', 'off');
	const got = await callAction<{ status: { state: string }; settings: { visitor_per_min: number; visitor_burst: number } }>(page, server, 'guard.get', { service: 'shop/api' });
	expect(got.settings.visitor_per_min).toBe(600);
	expect(got.settings.visitor_burst).toBe(100);
	// The words are the server's, whatever it says.
	await expect(state(page)).toHaveAttribute('data-state', got.status.state);
});

test('a rule that would refuse the person saving wants a tick, and removing it wants a code', async ({ page, server, admin }) => {
	// The browser here is on loopback, which no rule refuses: the server's question is faked once.
	await mockActionError(page, 'guard.rules_set', 409, 'needs_ack', 'these rules would refuse the address you are using', 1);
	await open(page, server, admin);
	await page.getByRole('button', { name: 'Add a rule' }).click();
	const dialog = page.getByRole('dialog', { name: 'Add a rule' });
	await dialog.getByRole('button', { name: 'Save rule' }).click();
	await expect(dialog.getByRole('alert')).toContainText('Give the rule a name.');
	await expect(dialog.getByRole('alert')).toBeFocused();
	await expect(dialog.getByLabel('Name')).toHaveAttribute('aria-invalid', 'true');
	await expect(dialog.getByLabel('Name')).toHaveAccessibleDescription('Give the rule a name.');
	await dialog.getByRole('alert').getByRole('link', { name: 'Name' }).click();
	await expect(dialog.getByLabel('Name')).toBeFocused();
	await dialog.getByLabel('Name').fill('office');
	await dialog.getByLabel('Addresses or ranges').fill('127.0.0.1');
	await sound(page, 'the rule form');
	await dialog.getByRole('button', { name: 'Save rule' }).click();
	await expect(dialog.getByRole('alert')).toContainText('refuse the address you are using');
	expect((await callAction<{ rules: unknown[] }>(page, server, 'guard.get', { service: 'shop/api' })).rules).toHaveLength(0);
	// The tickbox is at the far end of the form: the alert leads to it.
	await dialog.getByRole('alert').getByRole('link', { name: 'Save anyway' }).click();
	await expect(dialog.getByLabel(/Save anyway/)).toBeFocused();
	await expect(dialog.getByLabel(/Save anyway/)).toBeInViewport();
	await dialog.getByLabel(/Save anyway/).check();
	const again = page.waitForRequest('**/api/v1/actions/guard.rules_set');
	await dialog.getByRole('button', { name: 'Save rule' }).click();
	expect((await again).postDataJSON()).toMatchObject({ ack_lockout: true });
	await expect(dialog).toBeHidden();
	await expect(status(page)).toContainText('Saved the rule office.');
	await expect(page.getByRole('region', { name: 'Rules' })).toContainText('127.0.0.1/32');
	await sound(page, 'the protection tab with a rule');

	expireStepUp(server);
	await page.getByRole('button', { name: 'Remove rule office' }).filter({ visible: true }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Remove rule' }).click();
	await page.getByRole('dialog', { name: /Confirm/ }).getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toContainText('Cancelled. Nothing was changed.');
	await page.getByRole('button', { name: 'Remove rule office' }).filter({ visible: true }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Remove rule' }).click();
	const code = page.getByRole('dialog', { name: /Confirm/ });
	await code.getByRole('textbox').fill(nextCode(admin));
	await code.getByRole('button', { name: 'Save the rules' }).click();
	await expect(status(page)).toContainText('Removed the rule office.');
	await expect(status(page)).toBeFocused();
});

test('somebody else saved meanwhile: the input stays and the difference is shown', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await page.getByLabel('Requests a minute per visitor').fill('200');
	await page.getByRole('button', { name: 'Add the usual sign-in pages' }).click();
	await callAction(page, server, 'guard.set', { service: 'shop/api', version: 0, settings: { ...SETTINGS, visitor_per_min: 100, visitor_burst: 100, app_per_min: 5000 } });
	await page.getByRole('button', { name: 'Save protection' }).click();
	await expect(alert(page)).toContainText('changed meanwhile. Nothing was saved.');
	await expect(page.getByTestId('settings-changes')).toContainText('Requests a minute per visitor: they set 100; your form keeps 200.');
	await expect(page.getByTestId('settings-changes')).toContainText('Requests a minute for the whole app: they set 5000; your form now has this.');
	await expect(page.getByLabel('Requests a minute per visitor')).toHaveValue('200');
	await expect(page.getByRole('textbox', { name: 'Sensitive paths' })).toHaveValue(/\/login/);
	await sound(page, 'the protection tab after a change by somebody else');
});

test('a lost answer claims neither saved nor not saved', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await page.getByLabel('Requests a minute per visitor').fill('200');
	await page.route('**/api/v1/actions/guard.set', (r) => r.abort());
	await page.getByRole('button', { name: 'Save protection' }).click();
	await expect(alert(page)).toContainText('may or may not have gone through');
	await expect(alert(page)).not.toContainText('Nothing was saved');
	await expect(page.getByLabel('Requests a minute per visitor')).toHaveValue('200');
	await page.route('**/api/v1/actions/guard.attack_set', (r) => r.abort());
	await page.getByRole('button', { name: 'Switch on Under attack' }).click();
	await expect(alert(page)).toContainText('look at the state shown before pressing again');
	await expect(state(page)).toHaveAttribute('data-state', 'off');
});

test('every state is said with its reason, and counters and warnings are shown', async ({ page, server, admin }) => {
	await mockAction(page, 'guard.get', {
		...GUARD,
		status: { state: 'partly_enforced', reason: 'visitors whose address cannot be proved were seen', confirmed_at: '2026-12-23T14:02:00Z', closed: true, unsupported: true },
		counters: { service: 1, refused: { cf_only: 4, probe: 2 }, watched: { ban: 1 }, bans_full: true, missing: ['country'] },
		attack_until: '2027-01-01T00:00:00Z',
		bans_watch_until: '2027-01-02T00:00:00Z',
		claimed_domain: 'shop.example.test',
		settings: { ...SETTINGS, cloudflare_only: true, proxy: { header: 'X-Real-IP', cidrs: ['10.1.0.0/16'] }, headers: { hsts_days: 365 }, browser_check: true }
	});
	await open(page, server, admin);
	await expect(state(page)).toContainText('Partly enforced: visitors whose address cannot be proved were seen');
	await expect(state(page)).toContainText('closed to visitors');
	await expect(page.getByTestId('refused')).toContainText('Not through Cloudflare 4');
	await expect(page.getByTestId('attack-state')).toContainText('until 2027-01-01 00:00 UTC');
	await expect(page.locator('main')).toContainText('anyone who rents an address there can forge visitors');
	await expect(page.locator('main')).toContainText('you cannot take it back');
	await expect(page.locator('main')).toContainText('a browser-driven bot passes');
	await sound(page, 'the protection tab, partly enforced');
});

test('a load that fails says unknown', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockActionError(page, 'guard.get', 503, 'unavailable', 'not now');
	await open(page, server, admin);
	await expect(alert(page)).toContainText('Could not load the protection.');
	await expect(page.locator('main')).toContainText('Status unknown');
});

test('a member reads the protection and changes nothing', async ({ page, server, admin }) => {
	await page.route('**/api/v1/auth/session', async (route) => {
		const res = await route.fetch();
		await route.fulfill({ response: res, json: { ...(await res.json()), role: 'member', may: ['guard.get', 'requests.search', 'requests.trace', 'services.get', 'deploys.list', 'services.runtime', 'system.info'] } });
	});
	await mockAction(page, 'guard.get', { ...GUARD, addresses_hidden: true, rules: [{ id: 1, name: 'bad', action: 'block', state: 'on', match: {} }] });
	await open(page, server, admin);
	await expect(page.getByRole('link', { name: 'Protection', exact: true })).toBeVisible();
	await expect(page.locator('main')).toContainText('Only an administrator can change these.');
	await expect(page.locator('main')).toContainText('addresses not shown');
	await expect(page.getByRole('button', { name: /Save protection|Add a rule|Under attack|Remove|Edit/ })).toHaveCount(0);
	await sound(page, 'the protection tab of a member');
});

test('the rule form works by keyboard and gives focus back', async ({ page, server, admin }) => {
	await open(page, server, admin);
	const add = page.getByRole('button', { name: 'Add a rule' });
	await expect(add).toBeVisible();
	await tabToElement(page, add, 'Add a rule');
	await page.keyboard.press('Enter');
	const dialog = page.getByRole('dialog', { name: 'Add a rule' });
	await expect(dialog.getByLabel('Name')).toBeFocused();
	await page.keyboard.press('Escape');
	await expect(dialog).toBeHidden();
	await expect(add).toBeFocused();
});

test('a corrected rule needs no tick, and each wrong field says so', async ({ page, server, admin }) => {
	await mockActionError(page, 'guard.rules_set', 409, 'needs_ack', 'these rules would refuse the address you are using', 1);
	await open(page, server, admin);
	await page.getByRole('button', { name: 'Add a rule' }).click();
	const dialog = page.getByRole('dialog', { name: 'Add a rule' });
	await dialog.getByLabel('Name').fill('office');
	for (const [field, value, action] of [['Countries (two letters)', 'XYZ', 'block'], ['Requests a minute', 'many', 'limit']]) {
		await dialog.getByLabel('Action').selectOption(action);
		await dialog.getByLabel(field).fill(value);
		await dialog.getByRole('button', { name: 'Save rule' }).click();
		await expect(dialog.getByLabel(field)).toHaveAttribute('aria-invalid', 'true');
		await expect(dialog.getByLabel(field)).toHaveAccessibleDescription(/two letters|the rate/);
		await dialog.getByLabel(field).fill('');
	}
	await dialog.getByLabel('Action').selectOption('block');
	await dialog.getByLabel('Addresses or ranges').fill('203.0.113.9');
	await dialog.getByRole('button', { name: 'Save rule' }).click();
	await expect(dialog.getByRole('alert')).toContainText('refuse the address you are using');
	await dialog.getByLabel('Addresses or ranges').fill('198.51.100.7');
	await dialog.getByRole('button', { name: 'Save rule' }).click();
	await expect(dialog).toBeHidden();
	await expect(status(page)).toContainText('Saved the rule office.');
});

const sent = (page: Page, name: string) => {
	const seen: Record<string, unknown>[] = [];
	page.on('request', (r) => r.url().endsWith(`/actions/${name}`) && seen.push(r.postDataJSON()));
	return seen;
};

test('what is typed while saving stays, and the server\'s form of my input is nobody else\'s change', async ({ page, server, admin }) => {
	let release = () => {};
	const held = new Promise<void>((r) => (release = r));
	await page.route('**/api/v1/actions/guard.set', async (r) => {
		await held;
		await r.continue();
	});
	await open(page, server, admin);
	await page.getByLabel('Excluded prefixes').fill('/a, /b');
	await page.getByRole('button', { name: 'Save protection' }).click();
	await expect(status(page)).toContainText('Saving');
	await page.getByLabel('Requests a minute per visitor').fill('90');
	release();
	await expect(status(page)).toContainText('Saved.');
	await expect(page.getByLabel('Excluded prefixes')).toHaveValue('/a\n/b');
	await expect(page.getByLabel('Requests a minute per visitor')).toHaveValue('90');
	await expect(page.getByTestId('settings-changes')).toHaveCount(0);
});

test('protection switched off at the console is not switched on unasked', async ({ page, server, admin }) => {
	const off = { state: 'off', reason: 'switched off at the console; the settings are kept' };
	await mockAction(page, 'guard.get', { ...GUARD, status: off });
	await mockAction(page, 'guard.set', { version: 4, status: off });
	await open(page, server, admin);
	await expect(page.locator('main')).toContainText('switched off at the console. Saving switches it on again.');
	await expect(page.locator('main')).toContainText('Switching on Under attack switches the rest of it on again too.');
	const saves = sent(page, 'guard.set');
	await page.getByRole('button', { name: 'Save protection' }).click();
	const ask = page.getByRole('dialog', { name: 'Switch the protection on again?' });
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toContainText('Nothing was saved. The protection stays off.');
	expect(saves).toHaveLength(0);
	await page.getByRole('button', { name: 'Save protection' }).click();
	await ask.getByRole('button', { name: 'Save and switch on' }).click();
	await expect(status(page)).toContainText('Saved.');
	expect(saves).toHaveLength(1);
});

test('a hidden tick skips no watch, and a wide IPv6 range is warned about', async ({ page, server, admin }) => {
	await mockAction(page, 'guard.set', { version: 4, status: { state: 'off' } });
	await mockAction(page, 'guard.get', GUARD);
	await open(page, server, admin);
	await page.getByRole('combobox', { name: /^Probe pack/ }).selectOption('on');
	await page.getByLabel('Refuse at once, without 24 hours of watch first').check();
	await page.getByRole('combobox', { name: /^Probe pack/ }).selectOption('off');
	const saves = sent(page, 'guard.set');
	await page.getByRole('button', { name: 'Save protection' }).click();
	await expect(status(page)).toContainText('Saved.');
	expect(saves[0]).toMatchObject({ skip_watch: false });
	await page.getByLabel('A proxy of your own').selectOption('X-Real-IP');
	await page.getByRole('textbox', { name: 'The proxy\'s addresses or ranges' }).fill('2001:db8::/32');
	await expect(page.locator('main')).toContainText('anyone who rents an address there');
});

test('removing a rule that others need asks and then removes it, loading once', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await page.getByRole('button', { name: 'Add a rule' }).click();
	const dialog = page.getByRole('dialog', { name: 'Add a rule' });
	await dialog.getByLabel('Name').fill('office');
	await dialog.getByLabel('Action').selectOption('only');
	await expect(dialog).toContainText('An older version of ServerDock does not know this rule');
	await dialog.getByLabel('Action').selectOption('block');
	await dialog.getByLabel('Addresses or ranges').fill('198.51.100.7');
	const reads = sent(page, 'guard.get');
	await dialog.getByRole('button', { name: 'Save rule' }).click();
	await expect(status(page)).toContainText('Saved the rule office.');
	expect(reads).toHaveLength(1);
	await mockActionError(page, 'guard.rules_set', 409, 'needs_ack', 'the others would refuse you', 1);
	const writes = sent(page, 'guard.rules_set');
	expireStepUp(server);
	await page.getByRole('button', { name: 'Remove rule office' }).filter({ visible: true }).click();
	await page.getByRole('dialog', { name: 'Remove the rule office?' }).getByRole('button', { name: 'Remove rule' }).click();
	const anyway = page.getByRole('dialog', { name: 'Remove anyway?' });
	await anyway.getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toContainText('Nothing was removed.');
	await expect(status(page)).not.toContainText('Saved the rule');
	await mockActionError(page, 'guard.rules_set', 409, 'needs_ack', 'the others would refuse you', 1);
	await page.getByRole('button', { name: 'Remove rule office' }).filter({ visible: true }).click();
	await page.getByRole('dialog', { name: 'Remove the rule office?' }).getByRole('button', { name: 'Remove rule' }).click();
	// the code is asked again only once the answer is not needs_ack
	await anyway.getByRole('button', { name: 'Remove anyway' }).click();
	const code = page.getByRole('dialog', { name: /Confirm/ });
	await code.getByRole('textbox').fill(nextCode(admin));
	await code.getByRole('button', { name: 'Save the rules' }).click();
	await expect(status(page)).toContainText('Removed the rule office.');
	expect(writes.at(-1)).toMatchObject({ ack_lockout: true, rules: [] });
});

test('the result of a change is on screen where the focus goes', async ({ page, server, admin }) => {
	// Stands for a server that answers before the browser reports that a dialog was closed: it does so in a later task.
	await page.addInitScript(() => {
		addEventListener(
			'close',
			(e) => {
				if (!e.isTrusted || !(e.target instanceof HTMLDialogElement)) return;
				e.stopImmediatePropagation();
				const dialog = e.target;
				setTimeout(() => dialog.dispatchEvent(new Event('close')), 1500);
			},
			true
		);
	});
	await open(page, server, admin);
	const onScreen = async (words: string) => {
		await expect(status(page)).toContainText(words);
		await expect(status(page)).toBeFocused();
		await expect(status(page)).toBeInViewport({ ratio: 1 });
	};
	const stays = async () => {
		await page.waitForTimeout(1800);
		await expect(status(page)).toBeFocused();
	};
	await page.getByRole('button', { name: 'Save protection' }).click();
	await onScreen('Saved.');
	// again, from far down, with the message already there once
	await page.getByRole('button', { name: 'Save protection' }).click();
	await onScreen('Saved.');
	await page.getByRole('button', { name: 'Add a rule' }).click();
	const dialog = page.getByRole('dialog', { name: 'Add a rule' });
	await dialog.getByLabel('Name').fill('office');
	await dialog.getByLabel('Addresses or ranges').fill('198.51.100.7');
	await dialog.getByRole('button', { name: 'Save rule' }).click();
	await onScreen('Saved the rule office.');
	await stays();
	await page.getByRole('button', { name: 'Remove rule office' }).filter({ visible: true }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Remove rule' }).click();
	await onScreen('Removed the rule office.');
});

test('the status is scrolled to, also when focusing it does not scroll', async ({ page, server, admin }) => {
	// Stands for a page that grows after the focus: the browser does not scroll a second time.
	await page.addInitScript(() => {
		const focus = HTMLElement.prototype.focus;
		HTMLElement.prototype.focus = function (o) {
			focus.call(this, this.getAttribute('role') === 'status' ? { ...o, preventScroll: true } : o);
		};
	});
	await open(page, server, admin);
	await page.getByRole('button', { name: 'Save protection' }).click();
	await expect(status(page)).toContainText('Saved.');
	await expect(status(page)).toBeFocused();
	await expect(status(page)).toBeInViewport({ ratio: 1 });
});
