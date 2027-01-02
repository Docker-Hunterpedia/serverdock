import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';

// Plan 0054 S7: the restore page. A test server is not started again by anything, so the state.restore_* actions are
// answered here; the flow itself is tested in Go (internal/restore).
test.use({ storageState: { cookies: [], origins: [] } });

const AT = '2026-12-28T03:15:00.000Z';
const comparison = {
	counts: [{ what: 'Apps', now: 4, backup: 3 }],
	added_apps: ['shop/new'],
	added_projects: [],
	added_servers: [],
	deployed_since: ['shop/web'],
	deleted_since: [],
	sign_in: [{ name: 'admin', why: 'admin' }],
	come_back: ['old-colleague'],
	role_changes: [],
	credentials: [],
	revoked_servers: [],
	unchecked_servers: [],
	opens: [{ name: 'shop/admin', why: 'no site login in the backup' }],
	panel: []
};

type Sent = { name: string; body: Record<string, unknown>; confirm: string };
type Outside = { service: number; name: string; server?: string; known: boolean };
/** What the fake server does; a test changes it while the page is open. */
type Server = {
	status: Record<string, unknown> & { job?: Record<string, unknown>; outside: Outside[] };
	/** Nothing answers: state.* and /healthz. */
	down: boolean;
	signedOut: boolean;
	/** The answer to state.restore: a 409 with these words, a job, no answer at all, or held until release() is called. */
	restore: { refuse: string } | { job: number } | 'lost' | 'held';
	release: () => void;
	holdRemove?: boolean;
};
const json = (status: number, body: unknown) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const running = (step: string) => ({ id: 7, step, state: 'running' });

async function fake(page: Page, over: Record<string, unknown> = {}) {
	const sent: Sent[] = [];
	const server: Server = { status: { supervised: true, name: 'panel.example.com', outside: [], unasked_servers: [], ...over }, down: false, signedOut: false, restore: { refuse: 'a backup is running' }, release: () => {} };
	await page.route(/\/healthz$/, (route) => (server.down ? route.abort() : route.fallback()));
	await page.route(/\/api\/v1\/actions\/state\./, async (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop()!;
		const body = (route.request().postDataJSON() ?? {}) as Record<string, unknown>;
		sent.push({ name, body, confirm: route.request().headers()['sd-confirm'] ?? '' });
		if (server.down) return route.abort();
		if (server.signedOut) return route.fulfill(json(401, { error: { code: 'unauthenticated', message: 'Sign in.' } }));
		let data: unknown = body.outside === false ? { ...server.status, outside: [], unasked_servers: [] } : server.status;
		if (name === 'state.restore' || name === 'state.restore_back') {
			if (server.restore === 'lost') return route.abort();
			if (server.restore === 'held') {
				await new Promise<void>((done) => (server.release = done));
				server.status.job = running('wait');
				data = { job: 7 };
			} else if ('refuse' in server.restore) return route.fulfill(json(409, { error: { code: 'conflict', message: server.restore.refuse } }));
			else {
				server.status.job = running('wait');
				data = server.restore;
			}
		}
		if (name === 'state.restore_sources') data = { storage: [], server: [copy('20261228T031500.000Z'), copy('20261227T031500.000Z')], server_dir: '/var/lib/serverdock/backups/state' };
		if (name === 'state.restore_try') {
			server.status.try = { id: 't'.repeat(32), source: body.source, name: body.name, state: 'ok', created: AT, comparison };
			data = { id: 't'.repeat(32) };
		}
		if (name === 'state.upload_begin') data = { id: 'u'.repeat(32) };
		if (name === 'state.outside_remove' && server.holdRemove) await new Promise<void>((done) => (server.release = done));
		if (name === 'state.outside_remove') {
			server.status.outside = server.status.outside.filter((o) => o.service !== body.id);
			data = { removed: 1 };
		}
		return route.fulfill(json(200, { audit: 'recorded', data }));
	});
	return { sent, server };
}
const copy = (stamp: string) => ({ name: `state-${stamp}.sdstate`, size: 1843200, at: `${stamp.slice(0, 4)}-${stamp.slice(4, 6)}-${stamp.slice(6, 8)}T03:15:00.000Z` });
/** The console lines of a server that was cut off on purpose are not problems. */
const forgetCutOff = (problems: string[]) => problems.splice(0, problems.length, ...problems.filter((p) => !p.includes('/healthz)')));
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test.describe('Restore ServerDock', () => {
	test('try first, read what changes, then confirm with the name, a code and the tick', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const { sent } = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/backups/restore`);
		await expect(page.getByRole('heading', { level: 1, name: 'Restore ServerDock' })).toBeVisible();
		await expect(page.locator('#main').getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/restore-from-s3\/$/);
		await expect(page.getByRole('radio', { name: /Storage/ })).toBeDisabled();
		await expect(page.getByRole('button', { name: 'Restore…' })).toHaveCount(0);
		await page.getByLabel('Backup passphrase').fill('correct horse battery staple');
		await page.getByRole('button', { name: 'Try it first' }).click();
		await expect(page.getByText('can be restored')).toBeVisible();
		for (const words of ['shop/new', 'shop/web', 'old-colleague', 'Would open to more people']) await expect(page.getByText(words).first()).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'the result of a practice run');

		await page.getByRole('button', { name: 'Restore…' }).click();
		const dialog = page.getByRole('dialog', { name: 'Restore ServerDock?' });
		await expect(dialog).toContainText('sudo -u serverdock serverdock state back');
		await dialog.getByLabel(/to confirm/).fill('panel.example.com');
		await dialog.getByLabel('Code from your authenticator').fill('123456');
		await dialog.getByLabel(/open to more people/).check();
		await expectNoAxeViolations(page, 'the restore dialog');
		await dialog.getByRole('button', { name: 'Restore ServerDock' }).click();
		await expect(dialog.getByRole('alert')).toContainText('A backup is running');
		const asked = sent.find((s) => s.name === 'state.restore')!;
		expect(asked.body).toMatchObject({ name: 'panel.example.com', code: '123456', open_apps: true, passphrase: 'correct horse battery staple' });
		expect(asked.confirm).toBe('panel.example.com');
	});

	test('after a restore: the notice, the result and the apps outside', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, {
			last: { id: 'abc', kind: 'restore', phase: 'done', source: 'server', backup_time: AT },
			back: { name: 'pre-restore-20261229T000000.000Z', until: '2027-01-05T00:00:00.000Z' },
			outside: [
				{ service: 2, name: 'shop/web', known: true },
				{ service: 9, name: 'shop/new', known: false }
			]
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const notice = page.getByTestId('restore-notice');
		await expect(notice).toContainText('restored from a backup');
		await notice.getByRole('link', { name: 'Check your apps' }).click();
		await expect(page.getByRole('heading', { name: 'Restored' })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Try going back (changes nothing)' })).toBeVisible();
		await expect(page.getByRole('button', { name: /Remove… shop\/new/ })).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'the page after a restore');
		await notice.getByRole('button', { name: 'Close' }).click();
		await page.reload();
		await expect(page.getByRole('heading', { name: 'Restored' })).toBeVisible();
		await expect(notice).toHaveCount(0);
	});

	const PAGE = '/settings/backups/restore';
	const three = 'sudo systemctl stop serverdock\nsudo -u serverdock serverdock state back\nsudo systemctl start serverdock';
	const heading = (page: Page) => page.getByRole('heading', { name: 'Restoring ServerDock' });
	const step = (page: Page, name: string) => page.getByRole('listitem').filter({ hasText: name });
	/** Tried, and the dialog filled in. */
	async function toDialog(page: Page) {
		await page.getByLabel('Backup passphrase').fill('correct horse battery staple');
		await page.getByRole('button', { name: 'Try it first' }).click();
		await page.getByRole('button', { name: 'Restore…' }).click();
		const dialog = page.getByRole('dialog', { name: 'Restore ServerDock?' });
		await dialog.getByLabel(/to confirm/).fill('panel.example.com');
		await dialog.getByLabel('Code from your authenticator').fill('123456');
		await dialog.getByLabel(/open to more people/).check();
		return dialog;
	}
	const confirmIn = (dialog: ReturnType<Page['getByRole']>) => dialog.getByRole('button', { name: 'Restore ServerDock' }).click();

	test('a restore under way is shown after a reload, and a short loss of the network does not hide it', async ({ page, server, admin, allow5xx, problems }) => {
		allow5xx();
		const f = await fake(page, { job: running('wait') });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await expect(heading(page)).toBeVisible();
		await expect(page.getByRole('button', { name: 'Try it first' })).toHaveCount(0);
		f.server.down = true;
		await expect(page.getByTestId('run-note')).toContainText('No connection to ServerDock. Last known step: Waiting for running jobs.');
		f.server.down = false;
		await expect(page.getByRole('status').filter({ hasText: 'The restore is still running.' })).toHaveCount(1);
		await expect(heading(page)).toBeVisible();
		await expect(page.getByRole('button', { name: 'Try it first' })).toHaveCount(0);
		await noScroll(page);
		await expectNoAxeViolations(page, 'a restore under way');
		// It failed while waiting: said so, with the focus on it, and the form is back.
		f.server.status.job = { id: 7, state: 'failed', error: 'A backup did not end. Nothing was changed.' };
		const stopped = page.getByText('The restore stopped. Nothing was changed. A backup did not end.');
		await expect(stopped).toBeVisible();
		await expect(stopped.locator('..')).toBeFocused();
		await expect(page.getByRole('button', { name: 'Try it first' })).toBeVisible();
		forgetCutOff(problems);
	});

	test('while there is no answer, no step is claimed to have happened', async ({ page, server, admin, allow5xx, problems }) => {
		allow5xx();
		const f = await fake(page, { job: running('wait') });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await expect(step(page, 'Waiting for running jobs')).toContainText('in progress');
		f.server.down = true;
		await expect(page.getByTestId('run-note')).toContainText('The restore may be running.');
		await expect(step(page, 'Checking the backup')).toContainText(', done');
		await expect(step(page, 'Waiting for running jobs')).toContainText('in progress');
		await expect(step(page, 'Restarting ServerDock')).toContainText('unknown');
		await expect(page.getByText('Waiting for ServerDock to start again.')).toHaveCount(0);
		for (const line of three.split('\n')) await expect(page.locator('pre')).toContainText(line);
		await expect(page.locator('pre')).toHaveText(three);
		forgetCutOff(problems);
	});

	test('focus and announcements: the running card, ServerDock back, and Sign in', async ({ page, server, admin, allow5xx, problems }) => {
		allow5xx();
		const f = await fake(page);
		f.server.restore = { job: 7 };
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await confirmIn(await toDialog(page));
		await expect(heading(page)).toBeFocused();
		await expect(page.getByRole('status').filter({ hasText: 'Waiting for running jobs' })).toHaveCount(1);
		f.server.status.job = running('restart');
		await expect(step(page, 'Restarting ServerDock')).toContainText('in progress');
		f.server.down = true;
		await expect(page.getByRole('status').filter({ hasText: 'ServerDock is restarting.' })).toHaveCount(1);
		f.server.down = false;
		f.server.signedOut = true;
		const link = page.getByRole('main').getByRole('link', { name: 'Sign in' });
		await expect(link).toBeFocused();
		await expect(page.getByRole('status').filter({ hasText: 'ServerDock is back. Sign in to see the result.' })).toHaveCount(1);
		// The way that is usually taken out keeps the help for somebody who cannot sign in.
		await page.context().clearCookies();
		await link.click();
		await expect(page.getByTestId('restore-help')).toContainText('2026-12-28 03:15 UTC');
		await page.getByRole('link', { name: 'Sign in again' }).click();
		await expect(page.getByTestId('restore-help')).toBeVisible();
		forgetCutOff(problems);
	});

	test('the dialog says what is lost, shows the whole way back, and cannot be cancelled once sent', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const f = await fake(page);
		f.server.restore = 'held';
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		const dialog = await toDialog(page);
		await expect(dialog.locator('p').first()).toHaveText('Everything changed in ServerDock since 2026-12-28 03:15 UTC is lost: settings, projects, accounts and passwords.');
		await expect(dialog).toContainText('For 7 days you can go back from this page.');
		await expect(dialog).toContainText('Would open to more people: shop/admin');
		await expect(dialog.locator('pre')).toHaveText(three);
		await noScroll(page);
		await confirmIn(dialog);
		await expect(dialog.getByRole('status')).toHaveText('Checking the passphrase and code…');
		await page.keyboard.press('Escape');
		await page.keyboard.press('Escape');
		await dialog.getByRole('button', { name: 'Cancel' }).click({ force: true });
		await expect(dialog).toBeVisible();
		f.server.release();
		await expect(heading(page)).toBeVisible();
	});

	test('a lost answer is not read as nothing happened', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const f = await fake(page);
		f.server.restore = 'lost';
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await confirmIn(await toDialog(page));
		await expect(heading(page)).toBeVisible();
		await expect(page.getByTestId('run-note')).toContainText('No answer. The restore may have started.');
	});

	test('a wrong code is put on its field with the focus, a wrong passphrase says where to correct it', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const f = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await page.getByRole('button', { name: 'Try it first' }).click();
		await expect(page.getByLabel('Backup passphrase')).toHaveAttribute('aria-invalid', 'true');
		const dialog = await toDialog(page);
		f.server.restore = { refuse: 'the code is wrong' };
		await confirmIn(dialog);
		await expect(dialog.getByLabel('Code from your authenticator')).toBeFocused();
		await expect(dialog.getByLabel('Code from your authenticator')).toHaveAttribute('aria-invalid', 'true');
		f.server.restore = { refuse: 'the passphrase is wrong' };
		await dialog.getByLabel('Code from your authenticator').fill('654321');
		await confirmIn(dialog);
		await expect(dialog.getByRole('alert')).toContainText('The passphrase is wrong. Cancel, correct the passphrase under "2. Which backup", and try again.');
	});

	test('a result belongs to one backup, and the run says when it is done', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, { outside: [{ service: 9, name: 'shop/new', known: false }] });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await page.getByLabel('Backup passphrase').fill('correct horse battery staple');
		await page.getByRole('button', { name: 'Try it first' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Practice run done.' })).toHaveCount(1);
		await expect(page.getByText('This result is about the backup of 2026-12-28 03:15 UTC, from this server.')).toBeVisible();
		// The practice run does not empty the list of apps outside.
		await expect(page.getByRole('button', { name: /Remove… shop\/new/ })).toBeVisible();
		await page.getByRole('radio', { name: /2026-12-27/ }).check();
		await expect(page.getByRole('button', { name: 'Restore…' })).toHaveCount(0);
		await expect(page.getByText('Try this backup first')).toBeVisible();
	});

	test('an upload shows how far it is and can be cancelled', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page);
		await page.route(/\/api\/v1\/state-archive\//, () => {}); // never answered
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await page.getByRole('radio', { name: /Upload a file/ }).check();
		await page.getByLabel('Backup file', { exact: true }).setInputFiles({ name: 'a.sdstate', mimeType: 'application/octet-stream', buffer: Buffer.alloc(3 << 20) });
		await page.getByLabel('Backup passphrase').fill('correct horse battery staple');
		await page.getByRole('button', { name: 'Try it first' }).click();
		await expect(page.getByRole('progressbar', { name: 'Upload' })).toBeVisible();
		await expect(page.getByText('of 3.0 MiB')).toBeVisible();
		await noScroll(page);
		await page.getByRole('button', { name: 'Cancel upload' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Upload cancelled.' })).toHaveCount(1);
		await expect(page.getByRole('button', { name: 'Try it first' })).toBeFocused();
		await expect(page.getByRole('progressbar')).toHaveCount(0);
	});

	test('an upload that something else answered, or that was cut off, is not told as done', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const f = await fake(page);
		let answer: 'page' | 'cut' = 'page';
		await page.route(/\/api\/v1\/state-archive\//, (route) => (answer === 'cut' ? route.abort() : route.fulfill({ status: 200, contentType: 'text/html', body: '<title>Sign in to the network</title>' })));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await page.getByRole('radio', { name: /Upload a file/ }).check();
		await page.getByLabel('Backup file', { exact: true }).setInputFiles({ name: 'a.sdstate', mimeType: 'application/octet-stream', buffer: Buffer.alloc(1024) });
		await page.getByLabel('Backup passphrase').fill('correct horse battery staple');
		for (const [kind, words] of [['page', 'the file did not arrive'], ['cut', 'Not tried']] as const) {
			answer = kind;
			await page.getByRole('button', { name: 'Try it first' }).click();
			await expect(page.getByRole('alert').filter({ hasText: words })).toBeVisible();
			await expect(page.getByText('can be restored')).toHaveCount(0);
			await expect(page.getByRole('button', { name: 'Restore…' })).toHaveCount(0);
			await expect(page.getByRole('status').filter({ hasText: 'The file is uploaded.' })).toHaveCount(0);
			await expect(page.getByRole('status').filter({ hasText: /Upload/ })).toHaveCount(0);
		}
		expect(f.sent.filter((s) => s.name === 'state.restore_try')).toHaveLength(0);
	});

	test('a practice run that failed is told as failed', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const f = await fake(page);
		await page.route(/\/api\/v1\/actions\/state\.restore_try$/, (route) => {
			f.server.status.try = { id: 't'.repeat(32), source: 'server', name: 'x', state: 'failed', error: 'The file is damaged or was changed.' };
			return route.fulfill(json(200, { audit: 'recorded', data: { id: 't'.repeat(32) } }));
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await page.getByLabel('Backup passphrase').fill('correct horse battery staple');
		await page.getByRole('button', { name: 'Try it first' }).click();
		await expect(page.getByText('The file is damaged or was changed.')).toBeVisible();
		await expect(page.getByText('Choose another backup, or check the passphrase.')).toBeVisible();
		await expect(page.getByRole('status').filter({ hasText: 'Practice run failed.' })).toHaveCount(1);
		await expect(page.getByRole('button', { name: 'Restore…' })).toHaveCount(0);
		await expect(page.getByText('can be restored')).toHaveCount(0);
	});

	test('removing keeps the focus, names the server, and going back is named plainly (focus)', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, {
			last: { id: 'abc', kind: 'restore', phase: 'done', source: 'server', backup_time: AT },
			back: { name: 'pre-restore-20261229T000000.000Z', until: '2027-01-05T00:00:00.000Z' },
			outside: [{ service: 9, name: 'shop/new', server: 'web-2', known: false }]
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await page.getByRole('button', { name: /Remove… shop\/new on web-2/ }).click();
		const dialog = page.getByRole('dialog', { name: 'Remove shop/new on web-2?' });
		await dialog.getByLabel(/to confirm/).fill('shop/new');
		await dialog.getByRole('button', { name: 'Remove', exact: true }).click();
		await expect(page.getByRole('status').filter({ hasText: 'shop/new on web-2 was removed.' })).toBeFocused();
		await expect(page.getByText('Nothing runs outside ServerDock any more.')).toBeVisible();
		await page.getByRole('button', { name: 'Try going back (changes nothing)' }).click();
		await expect(page.getByRole('heading', { name: 'Going back' })).toBeVisible();
	});

	test('an upload refused by something in between says what it answered', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page);
		await page.route(/\/api\/v1\/state-archive\//, (route) => route.fulfill({ status: 502, contentType: 'text/html', body: '<h1>Bad gateway</h1>' }));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await page.getByRole('radio', { name: /Upload a file/ }).check();
		await page.getByLabel('Backup file', { exact: true }).setInputFiles({ name: 'a.sdstate', mimeType: 'application/octet-stream', buffer: Buffer.alloc(1024) });
		await page.getByLabel('Backup passphrase').fill('correct horse battery staple');
		await page.getByRole('button', { name: 'Try it first' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'HTTP 502' })).toBeVisible();
		await expect(page.getByRole('status').filter({ hasText: /Upload/ })).toHaveCount(0);
	});

	test('going back says how to undo it and which password to use', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const f = await fake(page, {
			last: { id: 'abc', kind: 'restore', phase: 'done', source: 'server', backup_time: AT },
			back: { name: 'pre-restore-20261229T000000.000Z', until: '2027-01-05T00:00:00.000Z' }
		});
		f.server.restore = { job: 7 };
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await expect(page.getByText('some may have to be started or deployed again.')).toBeVisible();
		await page.getByRole('button', { name: 'Try going back (changes nothing)' }).click();
		await page.getByRole('button', { name: 'Go back to before the restore…' }).click();
		const dialog = page.getByRole('dialog', { name: 'Go back to before the restore?' });
		await expect(dialog).toContainText('To undo this later, use the server commands below.');
		await expect(dialog).not.toContainText('For 7 days');
		await dialog.getByLabel(/to confirm/).fill('panel.example.com');
		await dialog.getByLabel('Code from your authenticator').fill('123456');
		await dialog.getByLabel(/open to more people/).check();
		await dialog.getByRole('button', { name: 'Go back' }).click();
		await expect(heading(page)).toBeVisible();
		await page.context().clearCookies();
		await page.goto(`${server.baseURL}/signed-out?reason=ended`);
		await expect(page.getByTestId('restore-help')).toContainText('Use the password you had before the restore.');
		await expect(page.getByTestId('restore-help')).toContainText('Or undo going back.');
	});

	test('a restore that was taken back says what to do next', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, { last: { id: 'abc', kind: 'restore', phase: 'returned', source: 'server', backup_time: AT, error: 'the restore did not finish' } });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await expect(page.getByText('Try the backup again, or choose another one.')).toBeVisible();
		await expect(page.getByText('some may have to be started or deployed again.')).toHaveCount(0);
	});

	test('where nothing would start ServerDock again, the console lines are all there', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, { supervised: false });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await expect(page.locator('pre')).toHaveText('sudo systemctl stop serverdock\nsudo -u serverdock serverdock state restore FILE\nsudo systemctl start serverdock');
	});

	test('a removal under way cannot be left with Escape or Cancel', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const f = await fake(page, { outside: [{ service: 9, name: 'shop/new', known: false }] });
		f.server.holdRemove = true;
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}${PAGE}`);
		await page.getByRole('button', { name: /Remove… shop\/new/ }).click();
		const dialog = page.getByRole('dialog', { name: 'Remove shop/new?' });
		await dialog.getByLabel(/to confirm/).fill('shop/new');
		await dialog.getByRole('button', { name: 'Remove', exact: true }).click();
		await expect(dialog.getByRole('status')).toHaveText('Removing…');
		await page.keyboard.press('Escape');
		await page.keyboard.press('Escape');
		await dialog.getByRole('button', { name: 'Cancel' }).click({ force: true });
		await expect(dialog).toBeVisible();
		f.server.release();
		await expect(dialog).toBeHidden();
	});

	test('the signed-out screen says a restore happened once, and how to get in (focus)', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await signIn(page, server, admin);
		await page.context().clearCookies();
		const mark = () => page.evaluate(() => sessionStorage.setItem('sd-restore', '2026-12-28 03:15 UTC'));
		const restored = page.getByText('ServerDock was restored or restarted.');
		await page.goto(`${server.baseURL}/signed-out?reason=idle`);
		await mark();
		await page.goto(`${server.baseURL}/signed-out?reason=idle`);
		await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
		await expect(restored).toHaveCount(0);
		await mark();
		await page.goto(`${server.baseURL}/signed-out?reason=ended`);
		await expect(restored).toBeVisible();
		await expect(page.getByText('Use the password you had on 2026-12-28 03:15 UTC.')).toBeVisible();
		await expect(page.locator('pre')).toHaveText(three);
		await noScroll(page);
		await page.goto(`${server.baseURL}/login`);
		await expect(page.getByTestId('restore-help')).toBeVisible();
		await page.goto(`${server.baseURL}/signed-out?reason=ended`);
		await expect(restored).toHaveCount(0);
		await signIn(page, server, admin, 1); // a recovery code works once
		await page.goto(`${server.baseURL}/`);
		await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
		expect(await page.evaluate(() => sessionStorage.getItem('sd-restore-help'))).toBeNull();
	});
});
