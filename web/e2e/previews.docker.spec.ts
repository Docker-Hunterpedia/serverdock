import { createHmac, randomUUID } from 'node:crypto';
import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, letTheAccountAge, nextCode, signIn, test } from './fixtures';
import { seedService } from './seed';
import { DOCKER_SOCKET, TEST_APP_IMAGE, startServer, uniqueProject, type Admin, type TestServer } from './server';

// Plan 0045 F: the preview screens against the real server, real Docker and signed Gitea events, with nothing
// faked in the browser. The services run an image from the local registry, so no preview builds anything.
test.use({ storageState: { cookies: [], origins: [] } });

const REPO = 'https://git.example.net/acme/app';
const sha = (c: string) => c.repeat(40);
/** A certificate authority that is not there: no test asks a real one for these names. */
const OPTIONS = { dockerSocket: DOCKER_SOCKET, allowLoopbackRegistry: true, extraArgs: ['--acme-directory', 'https://127.0.0.1:9/directory'] };

/** Sends a signed pull_request event of pull request `number`, branch feature onto main; `fork` is another repository. */
function gitea(server: TestServer, path: string, secret: string) {
	return async (action: string, number: number, commit: string, fork = false) => {
		const repo = (id: number) => ({ id, full_name: 'acme/app', html_url: REPO, clone_url: `${REPO}.git` });
		const side = (ref: string, s: string, id: number) => ({ ref, sha: s, repo_id: id, repo: repo(id) });
		const body = JSON.stringify({
			action, number,
			pull_request: { number, user: { login: 'ada', type: 'User' }, head: side('feature', commit, fork ? 2 : 1), base: side('main', sha('0'), 1), updated_at: new Date().toISOString() },
			repository: repo(1), sender: { login: 'ada' }
		});
		const res = await server.api.post(path, {
			data: Buffer.from(body),
			headers: { 'Content-Type': 'application/json', 'X-Gitea-Event': 'pull_request', 'X-Gitea-Delivery': randomUUID(), 'X-Gitea-Signature': createHmac('sha256', secret).update(body).digest('hex') }
		});
		expect(res.ok(), `the webhook answered ${res.status()}: ${await res.text()}`).toBe(true);
	};
}

/** Sets previews up in the form and answers the webhook's path and secret, read from the page. */
async function setUp(page: Page, server: TestServer, admin: Admin, project: string, forks?: string) {
	await page.goto(`${server.baseURL}/services/previews?project=${project}`);
	await page.getByRole('button', { name: 'Set up previews' }).click();
	const form = page.getByTestId('card-preview-settings');
	await form.getByLabel('Git host').selectOption('gitea');
	await form.getByLabel('Repository').fill(REPO);
	await form.getByLabel('Domain for previews').fill('pr-previews.example.org');
	if (forks) {
		await form.getByRole('checkbox', { name: /^Previews for pull requests from forks/ }).check();
		await form.getByRole('combobox', { name: /server/i }).selectOption(forks);
	}
	await form.getByRole('button', { name: 'Save settings' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	const box = page.getByTestId('preview-secret');
	await expect(step.or(box)).toBeVisible();
	if (await step.isVisible()) {
		server.sql('UPDATE users SET totp_last_counter = 0');
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Save settings' }).click();
	}
	const secret = (await box.locator('code').innerText()).trim();
	const path = /\/api\/v1\/hooks\/[^\s?]+/.exec(await page.getByTestId('preview-hook').innerText())![0];
	await box.getByRole('checkbox', { name: 'I have saved the secret' }).check();
	await box.getByRole('button', { name: 'Hide the secret' }).click();
	return gitea(server, path, secret);
}

/** Reads the list again until the card says `text`. */
const listSays = (page: Page, text: string, timeout = 180_000) =>
	expect(async () => {
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByTestId('card-previews').getByText(new RegExp(`^\\W*${text}\\s*$`)).filter({ visible: true }).first()).toBeVisible({ timeout: 2000 });
	}).toPass({ timeout });

test('a preview of an own branch: made, ready, on its own pages, rebuilt and removed', async ({ page, allow5xx }) => {
	test.setTimeout(420_000);
	allow5xx();
	const server = await startServer(OPTIONS);
	try {
		const admin = await server.firstRun();
		await letTheAccountAge();
		await signIn(page, server, admin);
		const project = uniqueProject();
		// A preview copies what runs, so the original is deployed first.
		await page.goto(`${server.baseURL}/services/new`);
		await page.getByLabel('Project').fill(project);
		await page.getByLabel('Name', { exact: true }).fill('web');
		await page.getByLabel('Image', { exact: true }).fill(TEST_APP_IMAGE);
		await page.getByLabel('Port your app listens on (optional)').fill('8080');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect
			.poll(() => server.query<{ status: string }>(`SELECT status FROM deploys`)[0]?.status, { timeout: 180_000 })
			.toBe('succeeded');
		// The original has an address, so its preview gets one of its own. A row only: no certificate is asked for it.
		server.sql(`INSERT INTO domains(name, kind, service_id, created_at) SELECT ?, 'app', id, ? FROM services WHERE name = 'web'`,
			`app-${project}.original.example.com`, new Date().toISOString());

		const send = await setUp(page, server, admin, project);
		await send('opened', 1, sha('1'));
		await listSays(page, 'Ready');
		const card = page.getByTestId('card-previews');
		await expect(card).toContainText(`pr-1-web-${project}.pr-previews.example.org`);
		await expectNoAxeViolations(page, 'previews, a real ready preview');

		await card.getByRole('link', { name: /^web\s+of pull request 1$/ }).filter({ visible: true }).click();
		await expect(page.getByTestId('preview-line')).toContainText(`Preview of ${project}, pull request 1.`);
		await page.getByTestId('preview-line').getByRole('link', { name: project }).click();

		const deployed = () =>
			server.query<{ n: number }>(
				`SELECT count(*) AS n FROM deploys d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = 'web' AND d.status = 'succeeded'`,
				`${project}-pr-1`
			)[0].n;
		const before = deployed();
		await card.getByRole('button', { name: 'Rebuild pull request 1' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Rebuild' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'is being made again' })).toBeVisible();
		await expect.poll(deployed, { timeout: 180_000 }).toBe(before + 1);
		await listSays(page, 'Ready');

		await card.getByRole('button', { name: 'Remove pull request 1' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Remove preview' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Removal of the preview' })).toBeVisible();
		await listSays(page, 'Closed');
		expect(server.query(`SELECT 1 FROM projects WHERE name = ?`, `${project}-pr-1`)).toEqual([]);
	} finally {
		await server.stop();
	}
});

// The server for forks is a row only: nothing answers for it. Approving is the panel's part, and is real.
test("a fork's commit is approved for the commit that was looked at, and a newer one is asked for again", async ({ page, allow5xx }) => {
	test.setTimeout(180_000);
	allow5xx();
	const server = await startServer(OPTIONS);
	try {
		const admin = await server.firstRun();
		await letTheAccountAge();
		await signIn(page, server, admin);
		const project = uniqueProject();
		seedService(server, { project, name: 'web', image: TEST_APP_IMAGE, containerPort: 8080 });
		server.sql(
			`INSERT INTO servers(name, state, cert_serial, cert_sha256, created_at, updated_at, info_json) VALUES ('forks1', 'enrolled', 'forks1', 'x', ?, ?, ?)`,
			new Date().toISOString(), new Date().toISOString(),
			JSON.stringify({ caps: ['deploy/1', 'proxy/1', 'build/1', 'image/1'], docker_id: 'another-machine', mem_bytes: 4 * 1024 ** 3 })
		);
		const send = await setUp(page, server, admin, project, 'forks1');
		await send('opened', 2, sha('2'), true);
		await listSays(page, 'Waiting for approval', 30_000);

		await page.getByTestId('card-previews').getByRole('button', { name: 'Approve pull request 2' }).click();
		const dialog = page.getByRole('dialog', { name: 'Approve this commit' });
		for (const text of [sha('2'), 'the start commands of its services, copied from the project', 'the other previews on that server, which run beside it', 'the local network of the server forks1'])
			await expect(dialog.getByTestId('approve-facts')).toContainText(text);
		await send('synchronized', 2, sha('3'), true);
		server.sql('UPDATE users SET totp_last_counter = 0');
		const code = dialog.getByLabel('Code from your authenticator');
		await code.fill(nextCode(admin));
		await dialog.getByRole('button', { name: 'Approve this commit' }).click();
		await expect(dialog).toContainText('There is a newer commit than the one you looked at.');
		await expect(dialog).toContainText(sha('3'));
		await expectNoAxeViolations(page, 'previews, a real newer commit');
		server.sql('UPDATE users SET totp_last_counter = 0');
		await code.fill(nextCode(admin));
		await dialog.getByRole('button', { name: 'Approve this commit' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Approved 3333333 of pull request 2.' })).toBeVisible();
		expect(server.query(`SELECT approved_sha FROM previews`)).toEqual([{ approved_sha: sha('3') }]);
	} finally {
		await server.stop();
	}
});
