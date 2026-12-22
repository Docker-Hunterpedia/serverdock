import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, target, test } from './fixtures';
import { seedService } from './seed';
import type { TestServer } from './server';

// Plan 0038 E: the config files on Service > Environment, against the real server without Docker. What a deploy does with them is the
// Go tests' (internal/deploy, against a real Docker).
test.use({ storageState: { cookies: [], origins: [] } });

const REF = 'shop/api';
const SECRET = 'sentinel-file-line-51c7-do-not-show';
const dialog = (page: Page, name: string | RegExp) => page.getByRole('dialog', { name });
const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const row = (page: Page, path: string) => page.getByRole('listitem').filter({ hasText: path });

type FileIn = { path: string; secret: boolean; content?: string; mode?: string; keep?: boolean };
type FilesGet = { version: number; lost: boolean; files: { path: string; mode: string; secret: boolean; content?: string }[] };
const setFiles = (page: Page, server: TestServer, base: number, files: FileIn[]) => callAction(page, server, 'services.files_set', { service: REF, base_version: base, files });
const getFiles = (page: Page, server: TestServer) => callAction<FilesGet>(page, server, 'services.files_get', { service: REF });

function seed(server: TestServer) {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
}
async function open(page: Page, server: TestServer) {
	await page.goto(`${server.baseURL}/services/${REF}/environment`);
	await expect(page.getByRole('button', { name: 'Add file' })).toBeVisible();
}
/** No sideways scrolling, no axe violation, no control under the target size. */
async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const small = await page.locator('main button:visible, dialog[open] button:visible, dialog[open] select:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}
/** The markup and every field's value: nothing a secret could be in. */
const everything = (page: Page) => page.evaluate(() => document.documentElement.outerHTML + [...document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>('input, textarea')].map((e) => e.value).join('\n'));

test('add, refusals next to their field, edit, remove', async ({ page, server, admin }) => {
	seed(server);
	await signIn(page, server, admin);
	await open(page, server);
	// A variable typed but not saved survives what happens to the files.
	await page.getByRole('button', { name: 'Add variable' }).click();
	await page.getByLabel('Name of new variable 1').fill('NOT_SAVED');

	await page.getByRole('button', { name: 'Add file' }).click();
	const form = dialog(page, 'Add a config file');
	const path = form.getByLabel('Path in the container');
	await expect(path).toBeFocused();
	await path.fill('etc/app.yml');
	await form.getByRole('button', { name: 'Save file' }).click();
	await expect(path).toBeFocused();
	await expect(path).toHaveAccessibleDescription(/Enter the full path, starting with \/\./);
	await sound(page, 'the file form');
	// A rule only the server knows: its words, and what was typed stays.
	await path.fill('/etc/passwd');
	await form.getByLabel('Text').fill('level: info\n');
	await form.getByRole('button', { name: 'Save file' }).click();
	await expect(form.getByRole('alert')).toContainText('Not saved');
	await expect(form.getByRole('alert')).toContainText('/etc/passwd belongs to Docker or the system');
	await expect(form.getByLabel('Text')).toHaveValue('level: info\n');
	await path.fill('/etc/app/config.yml');
	await form.getByRole('button', { name: 'Save file' }).click();
	await expect(form).toBeHidden();
	await expect(status(page)).toHaveText('/etc/app/config.yml is saved. Deploy to apply.');
	await expect(row(page, '/etc/app/config.yml')).toContainText('12 bytes. Everyone in the container reads it');
	await expect(page.getByLabel('Name of new variable 1')).toHaveValue('NOT_SAVED');
	await sound(page, 'the list of files');

	// The same path twice.
	await page.getByRole('button', { name: 'Add file' }).click();
	await path.fill('/etc/app/config.yml');
	await form.getByRole('button', { name: 'Save file' }).click();
	await expect(path).toHaveAccessibleDescription(/already in the list/);
	await page.keyboard.press('Escape');
	await expect(page.getByRole('button', { name: 'Add file' })).toBeFocused();

	await page.getByRole('button', { name: 'Edit /etc/app/config.yml' }).click();
	const edit = dialog(page, 'Edit /etc/app/config.yml');
	await expect(edit.getByLabel('Text')).toHaveValue('level: info\n');
	await edit.getByLabel('Text').fill('level: debug\n');
	await edit.getByLabel('Who can read it').selectOption('0440');
	await edit.getByRole('button', { name: 'Save file' }).click();
	await expect(edit).toBeHidden();
	expect((await getFiles(page, server)).files).toMatchObject([{ path: '/etc/app/config.yml', mode: '0440', secret: false, content: 'level: debug\n' }]);

	await page.getByRole('button', { name: 'Remove /etc/app/config.yml' }).click();
	await dialog(page, 'Remove /etc/app/config.yml?').getByRole('button', { name: 'Remove file' }).click();
	await expect(status(page)).toHaveText(/^\/etc\/app\/config\.yml is removed\./);
	await expect(row(page, '/etc/app/config.yml')).toHaveCount(0);
	await expect(page.locator('#files-title')).toBeFocused();
	expect((await getFiles(page, server)).files).toEqual([]);
});

test('a secret file is hidden, kept, never made readable, and shown only with a fresh code', async ({ page, server, admin }) => {
	seed(server);
	await signIn(page, server, admin);
	await setFiles(page, server, 0, [
		{ path: '/etc/app/a.yml', secret: false, content: 'plain: text\n' },
		{ path: '/etc/app/key.pem', secret: true, content: SECRET }
	]);
	await open(page, server);
	await expect(row(page, '/etc/app/key.pem')).toContainText('Secret, ');
	expect(await everything(page)).not.toContain(SECRET);
	// A path keeps a readable width beside or above its three buttons, at 320 px too.
	expect((await row(page, '/etc/app/key.pem').locator('code').locator('..').boundingBox())!.width).toBeGreaterThan(150);

	// Another mode, the text left empty: the saved text is kept.
	await page.getByRole('button', { name: 'Edit /etc/app/key.pem' }).click();
	const edit = dialog(page, 'Edit /etc/app/key.pem');
	await expect(edit.getByLabel('Text')).toHaveValue('');
	await expect(edit.getByLabel('Text')).toHaveAccessibleDescription(/The saved text is hidden\. Leave this empty to keep it/);
	await edit.getByRole('checkbox', { name: 'Secret' }).uncheck();
	await edit.getByRole('button', { name: 'Save file' }).click();
	await expect(edit.getByLabel('Text')).toBeFocused();
	await expect(edit.getByLabel('Text')).toHaveAccessibleDescription(/is not made readable/);
	await sound(page, 'the form of a secret file');
	await edit.getByRole('checkbox', { name: 'Secret' }).check();
	await edit.getByLabel('Who can read it').selectOption('0440');
	await edit.getByRole('button', { name: 'Save file' }).click();
	await expect(edit).toBeHidden();
	await expect(row(page, '/etc/app/key.pem')).toContainText(`${SECRET.length} bytes. The app’s user and group read it`);

	// Reveal: a fresh code first; Cancel shows nothing; closing the form forgets the text.
	expireStepUp(server);
	const reveal = page.getByRole('button', { name: 'Reveal /etc/app/key.pem' });
	await reveal.click();
	const step = dialog(page, 'Confirm it is you');
	await expect(step).toContainText('to show /etc/app/key.pem');
	await step.getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toHaveText('Cancelled. Nothing was shown.');
	await reveal.click();
	await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
	await step.getByRole('button', { name: 'Confirm' }).click();
	await expect(edit.getByLabel('Text')).toHaveValue(SECRET);
	await edit.getByRole('button', { name: 'Cancel' }).click();
	await expect(edit).toBeHidden();
	// The dialog's close event, which wipes the text, comes just after it is hidden.
	await expect.poll(async () => (await everything(page)).includes(SECRET)).toBe(false);
	await page.reload();
	await expect(row(page, '/etc/app/key.pem')).toBeVisible();
	expect(await everything(page)).not.toContain(SECRET);
});

test('somebody else saved first: nothing is lost, and the second try is made on their list', async ({ page, server, admin }) => {
	seed(server);
	await signIn(page, server, admin);
	await open(page, server);
	await page.getByRole('button', { name: 'Add file' }).click();
	const form = dialog(page, 'Add a config file');
	await form.getByLabel('Path in the container').fill('/etc/app/mine.yml');
	await form.getByLabel('Text').fill('mine');
	await setFiles(page, server, 0, [{ path: '/etc/app/theirs.yml', secret: false, content: 'theirs' }]);
	await form.getByRole('button', { name: 'Save file' }).click();
	await expect(form.getByRole('alert')).toContainText('somebody else changed the files. Saving again replaces their version of this file.');
	await expect(form.getByRole('alert')).toBeFocused();
	await expect(form.getByLabel('Text')).toHaveValue('mine');
	await form.getByRole('button', { name: 'Save file' }).click();
	await expect(form).toBeHidden();
	expect((await getFiles(page, server)).files.map((f) => f.path).sort()).toEqual(['/etc/app/mine.yml', '/etc/app/theirs.yml']);
});

test('an app that uses a folder of the server asks for a fresh code before its files change', async ({ page, server, admin }) => {
	seed(server);
	server.sql("INSERT INTO service_volumes(service_id, kind, host_path, target, created_at) VALUES (?, 'bind', '/srv/data', '/data', 'x')".replace('?', '(SELECT id FROM services)'));
	await signIn(page, server, admin);
	await open(page, server);
	expireStepUp(server);
	await page.getByRole('button', { name: 'Add file' }).click();
	const form = dialog(page, 'Add a config file');
	await form.getByLabel('Path in the container').fill('/etc/app/a.yml');
	await form.getByLabel('Text').fill('a: 1');
	await form.getByRole('button', { name: 'Save file' }).click();
	const step = dialog(page, 'Confirm it is you');
	await expect(step).toContainText('to change the config files');
	await step.getByRole('button', { name: 'Cancel' }).click();
	await expect(form.getByLabel('Text')).toHaveValue('a: 1');
	await form.getByRole('button', { name: 'Save file' }).click();
	await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
	await step.getByRole('button', { name: 'Save' }).click();
	await expect(form).toBeHidden();
	expect((await getFiles(page, server)).files.map((f) => f.path)).toEqual(['/etc/app/a.yml']);
});

test('files lost with the master key, and a list that did not load, say so', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	seed(server);
	server.sql('UPDATE services SET files_lost = 1');
	await signIn(page, server, admin);
	await open(page, server);
	await expect(page.getByTestId('files-lost')).toContainText('The saved config files are lost');
	await sound(page, 'lost files');
	await page.route('**/api/v1/actions/services.files_get', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"internal","message":"x"}}' }), { times: 1 });
	await page.reload();
	const card = page.locator('.note').filter({ hasText: 'could not load the config files' });
	await expect(card).toContainText('Status unknown');
	await card.getByRole('button', { name: 'Try again' }).click();
	await expect(page.getByTestId('files-lost')).toBeVisible();
});
