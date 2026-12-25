import type { Page } from '@playwright/test';
import { callAction, countApiRequests, expect, expectNoAxeViolations, expireStepUp, isPhone, nextCode, signIn, tabToElement, test } from './fixtures';
import { seedService } from './seed';
import type { TestServer } from './server';

// Plan 0005 step 13: Service > Environment and the New service variables. A server with no Docker is enough:
// the variables live in the database, and what a deploy does with them is the docker spec's.
test.use({ storageState: { cookies: [], origins: [] } });

const SECRET = 'sentinel-secret-9f3a1c-do-not-show';
const REF = 'shop/api';
const dialog = (page: Page, name: string | RegExp) => page.getByRole('dialog', { name });

/** A deployed service (live deploy #1, no Docker) the page can show. */
function seedLive(server: TestServer) {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
}
type Var = { name: string; secret: boolean; value?: string; keep?: boolean };
async function setVars(page: Page, server: TestServer, base: number, vars: Var[]) {
	return callAction<{ version: number }>(page, server, 'services.env_set', { service: REF, base_version: base, vars });
}
async function openEnv(page: Page, server: TestServer) {
	await page.goto(`${server.baseURL}/services/${REF}/environment`);
	await expect(page.getByRole('heading', { name: 'Environment variables', level: 2 })).toBeVisible();
	await expect(page.getByTestId('env-intro')).toBeVisible();
}
const row = (page: Page, name: string) => page.locator(`tr[data-var="${name}"]`);
/** The page's visible text, every field's value and the markup: nothing a secret could be in. */
async function everythingOnThePage(page: Page): Promise<string> {
	return page.evaluate(() => {
		const values = [...document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>('input, textarea')].map((e) => e.value).join('\n');
		return document.documentElement.outerHTML + '\n' + document.body.innerText + '\n' + values;
	});
}
/** Writes what the page copies to window.__copied instead of the system clipboard (the same in every browser). */
async function stubClipboard(page: Page) {
	await page.addInitScript(() => {
		Object.defineProperty(navigator, 'clipboard', {
			configurable: true,
			value: { writeText: (t: string) => ((window as unknown as { __copied: string }).__copied = t, Promise.resolve()) }
		});
	});
}
const copied = (page: Page) => page.evaluate(() => (window as unknown as { __copied?: string }).__copied);

test.describe('Environment: each screen state', () => {
	test('empty: a hint and a docs link, Save says why it is off; the read-only context variables are listed', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openEnv(page, server);
		await expect(page.getByTestId('env-intro')).toHaveText('No variables are set. The live deploy #1 runs with none of your own.');
		const empty = page.getByTestId('env-empty');
		await expect(empty).toContainText('No variables yet');
		await expect(empty.getByRole('link', { name: /Read about environment variables/ })).toHaveAttribute('href', /docs/);
		const save = page.getByRole('button', { name: 'Save variables' });
		await expect(save).toHaveAttribute('aria-disabled', 'true');
		await expect(save).toHaveAccessibleDescription('Nothing to save yet.');
		await expect(page.getByRole('heading', { name: 'Set by ServerDock' })).toBeVisible();
		for (const n of ['SD_DEPLOY_ID', 'SD_ENV', 'SD_FQDN', 'SD_COMMIT']) await expect(page.locator(`[data-row="${n}"]:visible`)).toContainText(n);
		const nav = page.getByRole('navigation', { name: 'Service sections' });
		await expect(nav.getByRole('link', { name: 'Environment' })).toHaveAttribute('aria-current', 'page');
		await expectNoAxeViolations(page, 'environment, empty');
	});

	test('plain and secret rows; a saved secret shows only the word Hidden; nothing sensitive is on the page', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await setVars(page, server, 0, [
			{ name: 'NODE_ENV', secret: false, value: 'production' },
			{ name: 'DATABASE_URL', secret: true, value: SECRET }
		]);
		await openEnv(page, server);
		await expect(page.getByTestId('env-intro')).toContainText('Version 1 is saved. The live deploy #1 runs with none of your own variables.');
		await expect(row(page, 'NODE_ENV').getByLabel('Value of NODE_ENV')).toHaveValue('production');
		const secretRow = row(page, 'DATABASE_URL');
		await expect(secretRow).toContainText('Hidden');
		await expect(secretRow.getByRole('button', { name: 'Reveal DATABASE_URL' })).toBeVisible();
		await expect(secretRow.getByRole('button', { name: 'Replace DATABASE_URL' })).toBeVisible();
		await expect(secretRow.getByRole('button', { name: 'Remove DATABASE_URL' })).toBeVisible();
		await expect(secretRow.getByRole('checkbox', { name: 'Secret: DATABASE_URL' })).toBeChecked();
		// A DOM scan finds no secret value before Reveal: not in the markup, the text, any field, the history state or the storage.
		const all = await everythingOnThePage(page);
		expect(all).not.toContain(SECRET);
		expect(all).toContain('production'); // the scan sees what is there
		const stored = await page.evaluate(() => JSON.stringify({ h: history.state, l: { ...localStorage }, s: { ...sessionStorage } }));
		expect(stored).not.toContain(SECRET);
		await expectNoAxeViolations(page, 'environment, plain and secret rows');
	});

	test('the rows reflow, nothing scrolls sideways, and every control is a 44 px target', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await setVars(page, server, 0, [
			{ name: 'NODE_ENV', secret: false, value: 'production' },
			{ name: 'A_VERY_LONG_VARIABLE_NAME_THAT_HAS_NO_SPACES_TO_WRAP_AT_ALL_AT_320_PX_WIDTH', secret: true, value: SECRET }
		]);
		await openEnv(page, server);
		await page.getByRole('button', { name: 'Add variable' }).click();
		expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
		const small = await page.evaluate(() =>
			[...document.querySelectorAll<HTMLElement>('main button, main a[href], main input[type="text"], main input[type="password"], main input[type="checkbox"], main summary')]
				.filter((e) => e.getBoundingClientRect().width > 0 && !e.closest('p, .hint, .note') && !e.classList.contains('sr'))
				// A checkbox is a target through its label (a 44 px box), as everywhere in the app.
				.map((e) => (e instanceof HTMLInputElement && e.type === 'checkbox' ? (e.closest('label') as HTMLElement) : e))
				.filter((e) => e.getBoundingClientRect().height < parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--target')) * 16 - 0.5)
				.map((e) => `${e.tagName} ${e.textContent?.trim().slice(0, 30)} ${Math.round(e.getBoundingClientRect().height)}`)
		);
		expect(small, 'targets under 44 px').toEqual([]);
		if (isPhone(page)) expect(await page.getByRole('table', { name: /^Environment variables of/ }).locator('thead').evaluate((e) => e.getBoundingClientRect().width)).toBeLessThanOrEqual(1); // cards: the header row is hidden, every value has its own visible label
		await expectNoAxeViolations(page, 'environment, reflow');
	});

	test('not deployed yet: the variables are saved as version 1 for the first deploy', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 8080 });
		await signIn(page, server, admin);
		await openEnv(page, server);
		await expect(page.getByTestId('env-intro')).toHaveText('○ Not deployed yet. Variables you save are used by the first deploy.');
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 1').fill('NODE_ENV');
		await page.getByLabel('Value of NODE_ENV').fill('production');
		await page.getByRole('button', { name: 'Save variables' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved as version 1. Deploy to apply.' })).toBeVisible();
		await expect(page.getByTestId('env-intro')).toHaveText('○ Not deployed yet. These variables are saved as version 1 and are used by the first deploy.');
		const deploy = page.getByRole('button', { name: 'Deploy now' });
		await expect(deploy).toHaveAccessibleDescription('Starts the first deploy with these variables.');
		await expectNoAxeViolations(page, 'environment, not deployed yet');
	});

	test('field errors: the summary links every field, nothing is sent, typed input is kept', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openEnv(page, server);
		const reqs = countApiRequests(page);
		for (let i = 0; i < 3; i++) await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 1').fill('1-BAD NAME');
		await page.getByLabel('Value of 1-BAD NAME').fill('x');
		await page.getByLabel('Name of new variable 2').fill('SD_TOKEN');
		await page.getByLabel('Value of SD_TOKEN').fill('hello');
		await page.getByLabel('Name of new variable 3').fill('SESSION_SECRET');
		await page.getByRole('checkbox', { name: 'Secret: SESSION_SECRET' }).check();
		await page.getByLabel('Value of SESSION_SECRET').fill('abc');
		await page.getByRole('button', { name: 'Save variables' }).click();
		const alert = page.getByRole('alert').filter({ hasText: '3 problems. Nothing was saved.' });
		await expect(alert).toBeVisible();
		await expect(alert).toBeFocused();
		await expect(alert.getByRole('link')).toHaveCount(3);
		const bad = page.getByLabel('Name of new variable 1');
		await expect(bad).toHaveAttribute('aria-invalid', 'true');
		await expect(bad).toHaveAccessibleDescription(/Use letters, digits and _ only/);
		await expect(page.getByLabel('Name of new variable 2')).toHaveAccessibleDescription(/Names starting with SD_ are set by ServerDock/);
		await expect(page.getByLabel('Value of SESSION_SECRET')).toHaveAccessibleDescription('A secret needs at least 8 characters.');
		await expect(page.getByLabel('Value of SESSION_SECRET')).toHaveValue('abc'); // typed input kept
		await expectNoAxeViolations(page, 'environment, field errors');
		// The summary links go to the field.
		await alert.getByRole('link').first().click();
		await expect(bad).toBeFocused();
		// Fixing a field clears its own error.
		await bad.fill('FIXED_NAME');
		await expect(bad).not.toHaveAttribute('aria-invalid', 'true');
		expect(reqs.seen.filter((p) => p.endsWith('services.env_set'))).toEqual([]);
	});

	test('too large for the set: the total is named and nothing is sent', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openEnv(page, server);
		const reqs = countApiRequests(page);
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 1').fill('LICENSE_BLOB');
		await page.getByLabel('Value of LICENSE_BLOB').fill('x'.repeat(26 * 1024));
		await page.getByRole('button', { name: 'Save variables' }).click();
		await expect(page.getByRole('alert').filter({ hasText: '1 problem. Nothing was saved.' })).toContainText('over the 24 KiB limit');
		await expect(page.locator('#env-form-error')).toContainText('at most 24 KiB are allowed');
		expect(reqs.seen.filter((p) => p.endsWith('services.env_set'))).toEqual([]);
		await expectNoAxeViolations(page, 'environment, too large');
	});

	test('a refusal that names a variable goes back to its row', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openEnv(page, server);
		await page.route('**/api/v1/actions/services.env_set', (r) =>
			r.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ error: { code: 'invalid_input', message: 'variable "WEIRD": a value may not contain NUL' } }) })
		);
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 1').fill('WEIRD');
		await page.getByLabel('Value of WEIRD').fill('fine');
		await page.getByRole('button', { name: 'Save variables' }).click();
		await expect(page.getByRole('alert').filter({ hasText: '1 problem. Nothing was saved.' })).toBeVisible();
		await expect(page.getByLabel('Value of WEIRD')).toHaveAttribute('aria-invalid', 'true');
		await expect(page.getByLabel('Value of WEIRD')).toHaveAccessibleDescription(/may not contain NUL/);
	});

	test('save failed: the typed input is kept and the message does not claim nothing happened', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openEnv(page, server);
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 1').fill('SMTP_PASSWORD');
		await page.getByRole('checkbox', { name: 'Secret: SMTP_PASSWORD' }).check();
		await page.getByLabel('Value of SMTP_PASSWORD').fill('hunter2-demo-0000');
		await page.route('**/api/v1/actions/services.env_set', (r) => r.abort());
		await page.getByRole('button', { name: 'Save variables' }).click();
		const alert = page.getByRole('alert').filter({ hasText: 'Not confirmed: could not reach the server' });
		await expect(alert).toBeVisible();
		await expect(alert).toContainText('cannot say whether this was saved');
		await expect(page.getByLabel('Value of SMTP_PASSWORD')).toHaveValue('hunter2-demo-0000');
		await alert.getByRole('link', { name: 'Go to Save variables' }).click();
		await expect(page.getByRole('button', { name: 'Save variables' })).toBeFocused();
		await expectNoAxeViolations(page, 'environment, save failed');
	});

	test('env_lost: the banner says what happened and the form starts empty', async ({ page, server, admin }) => {
		seedLive(server);
		server.sql(`UPDATE services SET env_lost = 1 WHERE name = 'api'`);
		await signIn(page, server, admin);
		await openEnv(page, server);
		const banner = page.getByTestId('env-lost');
		await expect(banner).toHaveAttribute('role', 'alert');
		await expect(banner).toContainText('The saved variables of this service are lost');
		await expect(banner).toContainText('Secrets cannot be recovered');
		await expect(banner.getByRole('link', { name: /Read about recovering variables/ })).toBeVisible();
		await expect(page.getByTestId('env-intro')).toHaveText('The saved variables cannot be read.');
		await expect(page.getByRole('button', { name: 'Save these variables' })).toBeVisible();
		await expectNoAxeViolations(page, 'environment, env_lost');
	});
});

test.describe('Environment: save, conflict, replace', () => {
	// An app that uses a folder of the server: a variable that runs code needs a fresh code.
	function seedBound(server: TestServer) {
		seedLive(server);
		server.sql("INSERT INTO service_volumes(service_id, kind, host_path, target, created_at) VALUES ((SELECT id FROM services), 'bind', '/srv/data', '/data', 'x')");
	}
	const savedVersion = async (page: Page, server: TestServer) => (await callAction<{ version: number }>(page, server, 'services.env_get', { service: REF })).version;

	test('a typed variable that runs code asks for the code and is saved', async ({ page, server, admin }) => {
		seedBound(server);
		await signIn(page, server, admin);
		await openEnv(page, server);
		expireStepUp(server);
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 1').fill('NODE_OPTIONS');
		await page.getByLabel('Value of NODE_OPTIONS').fill('--max-old-space-size=256');
		await page.getByRole('button', { name: 'Save variables' }).click();
		const step = dialog(page, 'Confirm it is you');
		await expect(step).toContainText(`to save the variables of ${REF}`);
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Save variables' }).click();
		await expect(step).toBeHidden();
		await expect.poll(() => savedVersion(page, server)).toBe(1);
		await expect(row(page, 'NODE_OPTIONS').getByLabel('Value of NODE_OPTIONS')).toHaveValue('--max-old-space-size=256');
	});

	test('an imported variable that runs code asks for the code; cancelling saves nothing', async ({ page, server, admin }) => {
		seedBound(server);
		await signIn(page, server, admin);
		await openEnv(page, server);
		expireStepUp(server);
		await page.getByRole('button', { name: /Import/ }).first().click();
		await page.getByLabel('Paste the file here').fill('LD_PRELOAD=/data/x.so\n');
		await page.getByRole('button', { name: 'Add to the list' }).click();
		const save = page.getByRole('button', { name: 'Save variables' });
		await save.click();
		const step = dialog(page, 'Confirm it is you');
		await step.getByRole('button', { name: 'Cancel' }).click();
		await expect(page.getByLabel('Value of LD_PRELOAD')).toHaveValue('/data/x.so'); // kept in the list
		expect(await savedVersion(page, server)).toBe(0);
		await save.click();
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Save variables' }).click();
		await expect(step).toBeHidden();
		await expect.poll(() => savedVersion(page, server)).toBe(1);
	});

	test('a plain variable is saved; the version and Deploy now follow; Deploy now says what it does', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openEnv(page, server);
		await page.getByRole('button', { name: 'Add variable' }).click();
		// Add moves focus to the new row's name field.
		await expect(page.getByLabel('Name of new variable 1')).toBeFocused();
		await page.getByLabel('Name of new variable 1').fill('GREETING');
		await page.getByLabel('Value of GREETING').fill('hello');
		await page.getByRole('button', { name: 'Save variables' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved as version 1. Deploy to apply.' })).toBeVisible();
		await expect(page.getByTestId('env-intro')).toContainText('Version 1 is saved. The live deploy #1 runs with none of your own variables.');
		await expect(row(page, 'GREETING').getByLabel('Value of GREETING')).toHaveValue('hello');
		// The row is a saved one now: its name is read-only text.
		await expect(row(page, 'GREETING').locator('th code')).toHaveText('GREETING');
		const deploy = page.getByRole('button', { name: 'Deploy now' });
		await expect(deploy).toHaveAccessibleDescription(/Starts a redeploy of the live version with these variables\. This service is blue-green/);
		// An edit takes the offer away: it would deploy the saved version, not the edit.
		await row(page, 'GREETING').getByLabel('Value of GREETING').fill('hello again');
		await expect(deploy).toHaveCount(0);
		await expectNoAxeViolations(page, 'environment, saved');
	});

	test('Replace opens an empty new-value field with focus; Keep the saved value goes back and returns focus', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await setVars(page, server, 0, [{ name: 'DATABASE_URL', secret: true, value: SECRET }]);
		await openEnv(page, server);
		const r = row(page, 'DATABASE_URL');
		await r.getByRole('button', { name: 'Replace DATABASE_URL' }).click();
		const field = r.getByLabel('New value of DATABASE_URL');
		await expect(field).toBeFocused();
		await expect(field).toHaveValue('');
		await expect(field).toHaveAttribute('type', 'password');
		await expect(field).toHaveAttribute('autocomplete', 'new-password');
		await expectNoAxeViolations(page, 'environment, replacing a secret');
		await r.getByRole('button', { name: 'Keep the saved value of DATABASE_URL' }).click();
		await expect(r.getByRole('button', { name: 'Replace DATABASE_URL' })).toBeFocused();
		await expect(r).toContainText('Hidden');
		// Saving with nothing replaced keeps the secret as it is (no change at all).
		await page.getByRole('button', { name: 'Save variables' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'No changes' })).toBeVisible();
	});

	test('a replaced secret is saved, the others are kept; Show typed values shows only what was typed', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await setVars(page, server, 0, [
			{ name: 'DATABASE_URL', secret: true, value: SECRET },
			{ name: 'API_KEY', secret: true, value: 'other-secret-value-1234' }
		]);
		await openEnv(page, server);
		const bodies: string[] = [];
		page.on('request', (rq) => {
			if (rq.url().endsWith('services.env_set')) bodies.push(rq.postData() ?? '');
		});
		await row(page, 'DATABASE_URL').getByRole('button', { name: 'Replace DATABASE_URL' }).click();
		await row(page, 'DATABASE_URL').getByLabel('New value of DATABASE_URL').fill('a-brand-new-secret-77');
		await page.getByRole('checkbox', { name: 'Show typed values' }).check();
		await expect(row(page, 'DATABASE_URL').getByLabel('New value of DATABASE_URL')).toHaveAttribute('type', 'text');
		await page.getByRole('checkbox', { name: 'Show typed values' }).uncheck();
		await expect(row(page, 'DATABASE_URL').getByLabel('New value of DATABASE_URL')).toHaveAttribute('type', 'password');
		await page.getByRole('button', { name: 'Save variables' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved as version 2' })).toBeVisible();
		const sent = JSON.parse(bodies[0]) as { base_version: number; vars: Var[] };
		expect(sent.base_version).toBe(1);
		expect(sent.vars).toEqual([
			{ name: 'DATABASE_URL', secret: true, value: 'a-brand-new-secret-77' },
			{ name: 'API_KEY', secret: true, keep: true }
		]);
		// Nothing typed stays in the page after the save.
		expect(await everythingOnThePage(page)).not.toContain('a-brand-new-secret-77');
	});

	test('changed elsewhere (409): the input is kept, Reload asks first, Copy my changes leaves secrets out', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await stubClipboard(page);
		await setVars(page, server, 0, [
			{ name: 'NODE_ENV', secret: false, value: 'production' },
			{ name: 'DATABASE_URL', secret: true, value: SECRET }
		]);
		await openEnv(page, server);
		await setVars(page, server, 1, [{ name: 'NODE_ENV', secret: false, value: 'staging' }, { name: 'DATABASE_URL', secret: true, keep: true }]); // somebody else saved version 2
		await row(page, 'NODE_ENV').getByLabel('Value of NODE_ENV').fill('mine');
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 3').fill('FEATURE_TOKEN');
		await page.getByRole('checkbox', { name: 'Secret: FEATURE_TOKEN' }).check();
		await page.getByLabel('Value of FEATURE_TOKEN').fill('typed-secret-value-0000');
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 4').fill('PLAIN_NEW');
		await page.getByLabel('Value of PLAIN_NEW').fill('plain-new');
		await page.getByRole('button', { name: 'Save variables' }).click();
		const alert = page.getByRole('alert').filter({ hasText: 'The variables were changed since you opened them' });
		await expect(alert).toContainText('you opened version 1; it is now version 2');
		await expect(alert).toContainText('Your typed changes are kept below and are not saved.');
		await expect(row(page, 'NODE_ENV').getByLabel('Value of NODE_ENV')).toHaveValue('mine');
		await expectNoAxeViolations(page, 'environment, changed elsewhere');
		// The alert's link goes to Reload.
		await alert.getByRole('link', { name: 'Go to Reload variables' }).click();
		await expect(page.getByRole('button', { name: 'Reload variables…' })).toBeFocused();
		// Copy my changes: names and plain values only; announced in the page's one status region.
		await page.getByRole('button', { name: 'Copy my changes (secrets not included)' }).click();
		await expect(page.locator('#env-live')).toHaveText('Copied');
		const text = await copied(page);
		expect(text).toContain('NODE_ENV=mine');
		expect(text).toContain('PLAIN_NEW=plain-new');
		expect(text).not.toContain('typed-secret-value-0000');
		expect(text).not.toContain('FEATURE_TOKEN');
		// Reload asks first: it names what is lost, says typed secrets cannot be recovered, and Cancel has the focus.
		const reload = page.getByRole('button', { name: 'Reload variables…' });
		await reload.click();
		const d = dialog(page, 'Reload the variables of shop/api?');
		await expect(d).toContainText('This replaces what you typed with version 2, the current version.');
		await expect(d).toContainText('Typed secrets cannot be recovered.');
		await expect(d).toContainText('1 changed value');
		await expect(d.getByRole('button', { name: 'Cancel' })).toBeFocused();
		await expectNoAxeViolations(page, 'environment, reload dialog');
		await page.keyboard.press('Escape');
		await expect(d).toBeHidden();
		await expect(reload).toBeFocused();
		expect(await everythingOnThePage(page)).toContain('typed-secret-value-0000'); // Cancel changed nothing
		await reload.click();
		await d.getByRole('button', { name: 'Reload and discard my changes' }).click();
		await expect(page.locator('#env-live')).toHaveText('Loaded version 2');
		await expect(page.locator('#env-live')).toBeFocused();
		await expect(row(page, 'NODE_ENV').getByLabel('Value of NODE_ENV')).toHaveValue('staging');
		await expect(page.getByLabel('Name of new variable 3')).toHaveCount(0);
		expect(await everythingOnThePage(page)).not.toContain('typed-secret-value-0000');
	});
});

test.describe('Environment: Reveal', () => {
	test('Reveal needs a fresh code, never moves focus, announces once, and Hide returns focus to Reveal', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await stubClipboard(page);
		await setVars(page, server, 0, [{ name: 'DATABASE_URL', secret: true, value: SECRET }, { name: 'NODE_ENV', secret: false, value: 'production' }]);
		await openEnv(page, server);
		expect(await everythingOnThePage(page)).not.toContain(SECRET);
		const r = row(page, 'DATABASE_URL');
		const reveal = r.getByRole('button', { name: 'Reveal DATABASE_URL' });
		const live = page.locator('#env-live');
		await expect(live).toHaveText('');
		await expect(live).toHaveAttribute('role', 'status');
		expireStepUp(server);
		await reveal.click();
		const step = dialog(page, 'Confirm it is you');
		await expect(step).toContainText('to show DATABASE_URL');
		// A wrong code keeps what was typed, marks the field and links the error.
		const code = step.getByLabel('Code from your authenticator');
		await code.fill('000000');
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(code).toHaveAttribute('aria-invalid', 'true');
		await expect(code).toHaveValue('000000');
		await expect(code).toBeFocused();
		expect(await everythingOnThePage(page)).not.toContain(SECRET);
		// Cancel: focus returns to Reveal and nothing was shown.
		await step.getByRole('button', { name: 'Cancel' }).click();
		await expect(reveal).toBeFocused();
		await expect(live).toHaveText('Cancelled. Nothing was shown.');
		expect(await everythingOnThePage(page)).not.toContain(SECRET);
		// The right code: the value is shown read-only, focus stays on the button (now Hide), and "Value shown" is said once.
		await reveal.click();
		await code.fill(nextCode(admin));
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(step).toBeHidden();
		const shown = r.getByLabel('Value of DATABASE_URL (read-only, shown)');
		await expect(shown).toHaveValue(SECRET);
		await expect(shown).toHaveJSProperty('readOnly', true);
		await expect(live).toHaveText('Value shown');
		const hide = r.getByRole('button', { name: 'Hide DATABASE_URL' });
		await expect(hide).toBeFocused();
		await expect(hide).not.toHaveAttribute('aria-expanded', /.*/);
		expect(await page.evaluate(() => JSON.stringify({ h: history.state, l: { ...localStorage }, s: { ...sessionStorage } }))).not.toContain(SECRET);
		await expectNoAxeViolations(page, 'environment, value shown');
		// Copy: the value goes to the clipboard and "Copied" to the same region.
		await r.getByRole('button', { name: 'Copy DATABASE_URL' }).click();
		await expect(live).toHaveText('Copied');
		expect(await copied(page)).toBe(SECRET);
		// Hide: the value is gone from the page, the region is cleared, focus is on Reveal.
		await hide.click();
		await expect(r.getByRole('button', { name: 'Reveal DATABASE_URL' })).toBeFocused();
		await expect(live).toHaveText('');
		expect(await everythingOnThePage(page)).not.toContain(SECRET);
	});

	test('Reveal with the keyboard only', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await setVars(page, server, 0, [{ name: 'DATABASE_URL', secret: true, value: SECRET }]);
		await openEnv(page, server);
		expireStepUp(server);
		const reveal = row(page, 'DATABASE_URL').getByRole('button', { name: 'Reveal DATABASE_URL' });
		await tabToElement(page, reveal, 'Reveal DATABASE_URL');
		await page.keyboard.press('Enter');
		const step = dialog(page, 'Confirm it is you');
		await expect(step.getByLabel('Code from your authenticator')).toBeFocused();
		await page.keyboard.type(nextCode(admin));
		await page.keyboard.press('Enter');
		await expect(row(page, 'DATABASE_URL').getByLabel('Value of DATABASE_URL (read-only, shown)')).toHaveValue(SECRET);
		await expect(row(page, 'DATABASE_URL').getByRole('button', { name: 'Hide DATABASE_URL' })).toBeFocused();
		await page.keyboard.press('Enter'); // Hide
		await expect(row(page, 'DATABASE_URL').getByRole('button', { name: 'Reveal DATABASE_URL' })).toBeFocused();
		expect(await everythingOnThePage(page)).not.toContain(SECRET);
	});

	test('leaving the page forgets a shown value', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await setVars(page, server, 0, [{ name: 'DATABASE_URL', secret: true, value: SECRET }]);
		await openEnv(page, server);
		expireStepUp(server);
		await row(page, 'DATABASE_URL').getByRole('button', { name: 'Reveal DATABASE_URL' }).click();
		await dialog(page, 'Confirm it is you').getByLabel('Code from your authenticator').fill(nextCode(admin));
		await page.keyboard.press('Enter');
		await expect(row(page, 'DATABASE_URL').getByLabel('Value of DATABASE_URL (read-only, shown)')).toHaveValue(SECRET);
		await page.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Deploys' }).click();
		await expect(page.getByRole('heading', { name: 'Deploys', level: 2 })).toBeVisible();
		await page.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Environment' }).click();
		await expect(row(page, 'DATABASE_URL')).toContainText('Hidden');
		expect(await everythingOnThePage(page)).not.toContain(SECRET);
	});
});

test.describe('Environment: idle, keyboard', () => {
	test('the page sends nothing while idle', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openEnv(page, server);
		const reqs = countApiRequests(page);
		await page.waitForTimeout(3000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
	});

	test('add, fill, mark secret and save with the keyboard only', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openEnv(page, server);
		const add = page.getByRole('button', { name: 'Add variable' });
		await tabToElement(page, add, 'Add variable');
		await page.keyboard.press('Enter');
		await expect(page.getByLabel('Name of new variable 1')).toBeFocused();
		await page.keyboard.type('API_TOKEN');
		await page.keyboard.press('Tab');
		await expect(page.getByLabel('Value of API_TOKEN')).toBeFocused();
		await page.keyboard.type('a-long-enough-token');
		await page.keyboard.press('Tab');
		await expect(page.getByRole('checkbox', { name: 'Secret: API_TOKEN' })).toBeFocused();
		await page.keyboard.press('Space');
		await expect(page.getByLabel('Value of API_TOKEN')).toHaveAttribute('type', 'password');
		await tabToElement(page, page.getByRole('button', { name: 'Save variables' }), 'Save variables');
		await page.keyboard.press('Enter');
		await expect(page.getByRole('status').filter({ hasText: 'Saved as version 1. Deploy to apply.' })).toBeVisible();
		await expect(row(page, 'API_TOKEN')).toContainText('Hidden');
		expect(await everythingOnThePage(page)).not.toContain('a-long-enough-token');
	});

	test('Remove keeps focus where the work is, and says it was not saved', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await setVars(page, server, 0, [{ name: 'ONE', secret: false, value: '1' }, { name: 'TWO', secret: false, value: '2' }]);
		await openEnv(page, server);
		await row(page, 'ONE').getByRole('button', { name: 'Remove ONE' }).click();
		await expect(row(page, 'ONE')).toHaveCount(0);
		await expect(page.locator('#env-live')).toHaveText('Removed ONE. Not saved yet.');
		await expect(row(page, 'TWO').getByRole('button', { name: 'Remove TWO' })).toBeFocused();
	});
});

test.describe('New service: environment variables', () => {
	const body = (page: Page) => {
		const seen: { env?: Var[] }[] = [];
		void page.route('**/api/v1/actions/services.create', (route) => {
			seen.push(JSON.parse(route.request().postData() ?? '{}'));
			return route.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ error: { code: 'invalid_input', message: 'variable "DATABASE_URL": a secret value is at least 8 bytes' } }) });
		});
		return seen;
	};
	async function openNew(page: Page, server: TestServer) {
		await page.goto(`${server.baseURL}/services/new`);
		await expect(page.getByRole('heading', { name: 'Deploy a Docker image', level: 1 })).toBeVisible();
		await page.getByLabel('Name', { exact: true }).fill('api');
		await page.getByLabel('Image', { exact: true }).fill('registry.example.com/shop/api:1.4.2');
	}

	test('the disclosure is optional and closed; variables are sent in services.create; a refusal opens it and marks the row', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const seen = body(page);
		await openNew(page, server);
		const disclosure = page.locator('details', { hasText: 'Environment variables (optional)' });
		await expect(disclosure).not.toHaveAttribute('open', '');
		// Without variables nothing is sent for them.
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(page.getByRole('alert')).toBeVisible();
		expect(seen[0].env).toBeUndefined();
		await expectNoAxeViolations(page, 'new service, no variables');
		await page.getByText('Environment variables (optional)').click();
		await expect(disclosure).toHaveAttribute('open', '');
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 1').fill('NODE_ENV');
		await page.getByLabel('Value of NODE_ENV').fill('production');
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 2').fill('DATABASE_URL');
		await page.getByRole('checkbox', { name: 'Secret: DATABASE_URL' }).check();
		await page.getByLabel('Value of DATABASE_URL').fill('postgres://app:pw-1234567@db/shop');
		await expect(page.getByLabel('Value of DATABASE_URL')).toHaveAttribute('type', 'password');
		await expectNoAxeViolations(page, 'new service, variables open');
		// A blank row is not a variable.
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(page.getByRole('alert').filter({ hasText: '1 problem. The service was not created.' })).toBeVisible();
		expect(seen[1].env).toEqual([
			{ name: 'NODE_ENV', secret: false, value: 'production' },
			{ name: 'DATABASE_URL', secret: true, value: 'postgres://app:pw-1234567@db/shop' }
		]);
		// The server named the variable: its row is marked and linked from the summary.
		const field = page.getByLabel('Value of DATABASE_URL');
		await expect(field).toHaveAttribute('aria-invalid', 'true');
		await expect(field).toHaveAccessibleDescription(/at least 8 bytes/);
		await expect(page.getByLabel('Value of NODE_ENV')).toHaveValue('production'); // typed input is kept
		await expectNoAxeViolations(page, 'new service, variable refused');
	});

	test('the disclosure opens by itself when a field inside it has an error', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openNew(page, server);
		await page.getByText('Environment variables (optional)').click();
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name of new variable 1').fill('SD_NOPE');
		await page.getByLabel('Value of SD_NOPE').fill('x');
		await page.getByText('Environment variables (optional)').click(); // closed again
		await expect(page.getByLabel('Name of new variable 1')).toBeHidden();
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		const disclosure = page.locator('details', { hasText: 'Environment variables (optional)' });
		await expect(disclosure).toHaveAttribute('open', '');
		await expect(page.getByLabel('Name of new variable 1')).toHaveAttribute('aria-invalid', 'true');
		await page.getByRole('alert').getByRole('link').first().click();
		await expect(page.getByLabel('Name of new variable 1')).toBeFocused();
		await expectNoAxeViolations(page, 'new service, variable error');
	});
});

// A server with no Docker is also the place to check the reveal's audit trail needs no extra requests.
test('Reveal sends exactly one reveal request per code', async ({ page, server, admin }) => {
	seedLive(server);
	await signIn(page, server, admin);
	await setVars(page, server, 0, [{ name: 'DATABASE_URL', secret: true, value: SECRET }]);
	await openEnv(page, server);
	const reqs = countApiRequests(page);
	expireStepUp(server);
	await row(page, 'DATABASE_URL').getByRole('button', { name: 'Reveal DATABASE_URL' }).click();
	await dialog(page, 'Confirm it is you').getByLabel('Code from your authenticator').fill(nextCode(admin));
	await page.keyboard.press('Enter');
	await expect(row(page, 'DATABASE_URL').getByLabel('Value of DATABASE_URL (read-only, shown)')).toHaveValue(SECRET);
	expect(reqs.seen.filter((p) => p.endsWith('services.env_reveal')).length).toBe(2); // the first is refused (403) and asks for the code; the second shows the value
});

test('a shown value and a typed secret are forgotten when the page is hidden; Copy carries a clipboard-history hint', async ({ page, server, admin }) => {
	seedLive(server);
	await signIn(page, server, admin);
	await setVars(page, server, 0, [{ name: 'DATABASE_URL', secret: true, value: SECRET }]);
	await openEnv(page, server);
	await page.getByRole('button', { name: 'Add variable' }).click();
	await page.getByLabel('Name of new variable 2').fill('TYPED');
	await page.getByRole('checkbox', { name: 'Secret: TYPED' }).check();
	await page.getByLabel('Value of TYPED').fill('typed-secret-0000');
	expireStepUp(server);
	await row(page, 'DATABASE_URL').getByRole('button', { name: 'Reveal DATABASE_URL' }).click();
	await dialog(page, 'Confirm it is you').getByLabel('Code from your authenticator').fill(nextCode(admin));
	await page.keyboard.press('Enter');
	await expect(row(page, 'DATABASE_URL').getByLabel('Value of DATABASE_URL (read-only, shown)')).toHaveValue(SECRET);
	await expect(page.getByText('Clipboard history apps may keep a copy')).toBeVisible();
	await page.evaluate(() => window.dispatchEvent(new Event('pagehide')));
	await expect(row(page, 'DATABASE_URL')).toContainText('Hidden');
	await expect(page.getByLabel('Value of TYPED')).toHaveValue('');
	const all = await everythingOnThePage(page);
	expect(all).not.toContain(SECRET);
	expect(all).not.toContain('typed-secret-0000');
});

test('Cache-Control: no-store on the page, so Back does not bring a shown value back', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const res = await page.request.get(`${server.baseURL}/services/shop/api/environment`);
	expect(res.headers()['cache-control']).toBe('no-store');
});
