// What was submitted is what is sent, also after the code dialog, and no late answer overwrites what a person typed.
import { expect, nextCode, signIn, test } from './fixtures';
import { mockAction, seedService, serviceFixture } from './seed';

test.use({ storageState: { cookies: [], origins: [] } });

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const stepUp = json({ error: { code: 'mfa_required', message: 'a fresh code is needed' } }, 403);

/** A request that waits until it is let go. */
function gate() {
	let open: () => void = () => undefined;
	return { wait: new Promise<void>((r) => (open = r)), open: () => open() };
}

test('the request after the code is the one that was submitted, and the form takes nothing meanwhile', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	const first = gate();
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/tokens.create', async (r) => {
		sent.push(r.request().postDataJSON());
		if (sent.length > 1) return r.fulfill(json({ data: { id: 1, token: 'sd_x_y', prefix: 'x', name: 'ci', scope: 'read', expires_at: '2027-01-01T00:00:00Z' } }));
		await first.wait;
		return r.fulfill(stepUp);
	});
	await page.route('**/api/v1/auth/reauth', (r) => r.fulfill(json({})));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/security/tokens`);
	await page.getByRole('button', { name: 'Create a token…' }).click();
	const name = page.getByLabel('Name', { exact: true });
	await name.fill('ci');
	await name.press('Enter');
	await expect.poll(() => sent.length).toBe(1);
	// Still focusable and readable, but it takes no typing and no choice.
	await expect(name).toBeFocused();
	await page.keyboard.type('-more');
	await expect(name).toHaveValue('ci');
	// Even a value that changed by another way is not what goes out.
	await name.evaluate((e: HTMLInputElement) => {
		e.form!.removeAttribute('data-hold');
		e.value = 'another';
		e.dispatchEvent(new Event('input'));
	});
	first.open();
	const code = page.getByRole('dialog', { name: 'Confirm it is you' });
	await code.getByLabel('Code from your authenticator').fill(nextCode(admin));
	await code.getByRole('button', { name: 'Confirm' }).click();
	await expect.poll(() => sent.length).toBe(2);
	expect(sent[1]).toEqual(sent[0]);
});

test('variables cannot be typed over while they are saved', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	seedService(server, { project: 'shop', name: 'api' });
	const save = gate();
	let asked = false;
	await page.route('**/api/v1/actions/services.env_set', async (r) => {
		asked = true;
		await save.wait;
		return r.fulfill(json({ error: { code: 'conflict', message: 'not now' } }, 409));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/environment`);
	await page.getByRole('button', { name: 'Add variable' }).first().click();
	await page.getByRole('textbox', { name: /^Name/ }).fill('MODE');
	const value = page.getByRole('textbox', { name: /^Value/ });
	await value.fill('one');
	await page.getByRole('button', { name: 'Save variables' }).click();
	await expect.poll(() => asked).toBe(true);
	await value.focus();
	await page.keyboard.type('two');
	await expect(value).toHaveValue('one');
	save.open();
	await expect(page.getByRole('button', { name: 'Save variables' })).toBeVisible();
	await value.press('End');
	await page.keyboard.type('!');
	await expect(value).toHaveValue('one!');
});

test("a phone keyboard's composing does not get into a held form", async ({ page, browserName, server, admin, allow5xx }) => {
	allow5xx();
	seedService(server, { project: 'shop', name: 'api' });
	const save = gate();
	let asked = false;
	await page.route('**/api/v1/actions/services.env_set', async (r) => {
		asked = true;
		await save.wait;
		return r.fulfill(json({ error: { code: 'conflict', message: 'not now' } }, 409));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/environment`);
	await page.getByRole('button', { name: 'Add variable' }).first().click();
	await page.getByRole('textbox', { name: /^Name/ }).fill('MODE');
	const value = page.getByRole('textbox', { name: /^Value/ });
	await value.fill('old');
	await page.getByRole('button', { name: 'Save variables' }).click();
	await expect.poll(() => asked).toBe(true);
	await value.focus();
	await value.press('End');
	if (browserName === 'chromium') {
		const cdp = await page.context().newCDPSession(page);
		await cdp.send('Input.imeSetComposition', { text: 'new', selectionStart: 3, selectionEnd: 3 });
	} else {
		// Only Chromium lets a test compose for real: elsewhere the same events, in the order a keyboard sends them.
		await value.evaluate((el: HTMLInputElement) => {
			const sent = { data: 'new', inputType: 'insertCompositionText', bubbles: true, cancelable: false };
			el.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true }));
			el.dispatchEvent(new InputEvent('beforeinput', sent));
			el.value += 'new';
			el.dispatchEvent(new InputEvent('input', sent));
		});
	}
	await expect(value).toHaveValue('old');
	save.open();
});

test('a poll of a domain that is setting up does not take back what is being chosen', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api' });
	let reads = 0;
	await page.route('**/api/v1/actions/domains.list', (r) => {
		reads++;
		return r.fulfill(json({ data: { domains: ['a', 'b'].map((n) => ({ service: 'shop/api', source: 'automatic', name: `${n}.example.com`, state: 'setting_up' })) } }));
	});
	await mockAction(page, 'services.get', { ...serviceFixture({ project: 'shop', name: 'api' }), domains: [{ name: 'a.example.com' }, { name: 'b.example.com' }] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/domains/a.example.com`);
	const target = page.getByLabel('Visitors of this domain');
	await target.selectOption('b.example.com');
	const before = reads;
	await expect.poll(() => reads, { timeout: 20_000 }).toBeGreaterThan(before + 1);
	await expect(target).toHaveValue('b.example.com');
});

test('a warning about a list that changed while it was checked is not shown for the new one', async ({ page, server, admin }) => {
	const check = gate();
	let asked = false;
	await page.route('**/api/v1/actions/access.check', async (r) => {
		asked = true;
		await check.wait;
		return r.fulfill(json({ data: { weakens: false, reasons: [], warnings: [{ code: 'single_family', text: 'The list has no IPv6 entry.' }] } }));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/shield`);
	const access = page.getByTestId('panel-access');
	await access.getByRole('button', { name: 'Set up an allowlist' }).click();
	const list = page.getByLabel('Allowed addresses');
	await list.fill('198.51.100.0/24 office');
	await access.getByRole('button', { name: /Put on trial/ }).click();
	await expect.poll(() => asked).toBe(true);
	await list.fill('203.0.113.0/24 other');
	check.open();
	await expect(page.getByRole('alert')).toContainText('The list changed while it was checked');
	await expect(access.getByRole('button', { name: 'Save anyway' })).toHaveCount(0);
});
