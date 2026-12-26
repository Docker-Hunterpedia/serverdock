import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockServices } from './seed';

// Plan 0044, D6: adopting running containers. Every answer of the panel is mocked: nothing here reaches Docker.
test.use({ storageState: { cookies: [], origins: [] } });

const AT = '2026-12-25T10:00:00Z';
const id = (c: string) => c.repeat(64);
const container = (c: string, name: string, over: object = {}) => ({ id: id(c), name, image: 'img:1', state: 'running', status: 'Up 3 days', created: AT, ports: [], managed: { class: 'foreign' }, ...over });
const info = (total: number) => ({ total });
const inventory = {
	sampled_at: AT,
	containers: [container('a', 'old-web-1', { compose_project: 'old', compose_service: 'web' }), container('b', 'old-db-1', { compose_project: 'old', compose_service: 'db' })],
	images: [], volumes: [], networks: [],
	containers_info: info(2), images_info: info(0), volumes_info: info(0), networks_info: info(0),
	cleanup: {}
};
const UNREACHED = 'Published ports are not carried over: nobody outside reaches the new app until you add a domain or a public port.';
const service = (over: object) => ({ container_id: id('a'), container: 'old-web-1', name: 'web', adopted: true, running: true, image: 'nginx:1.27', changed_files: 0, ...over });
const plan = (over: object = {}) => ({
	project: 'shop', source: 'old', ready: true, digest: 'd'.repeat(64),
	services: [
		service({
			commands: [{ field: 'command', args: ['serve', '--token=(not shown)'], hidden: [{ arg: 1, part: 0, name: '--token' }] }],
			variables: [{ name: 'DATABASE_URL', state: 'secret' }, { name: 'DEBUG', state: 'short' }],
			ports: [{ container_port: 80, protocol: 'tcp', host_port: 8080, web_address: true, ports_card: true }],
			mounts: [{ source: 'old_data', target: '/var/lib/a-rather-long-folder-name/data', kind: 'volume', new_volume: 'data', bytes: 24_000_000 }],
			confirm: [{ key: 'read_only', text: 'The new container will not have this protection: a read-only root' }]
		}),
		service({ container_id: id('b'), container: 'old-db-1', name: 'db', image: 'postgres:17' })
	],
	not_carried: [UNREACHED, 'The old containers, volumes, folders, images and networks stay as they are. Nothing is deleted.'],
	downtime: { limit_min: 30, copy_bytes: 24_000_000, text: `The app is down from the first stop until the new one runs, at most 30 minutes; after that it goes back by itself. ${UNREACHED}` },
	by_hand: ['docker update --restart=always old-db-1', 'docker start old-db-1'],
	...over
});
const adoption = (state: string, stage: string, over: object = {}) => ({
	id: 1, project: 'shop', source: 'old', state, stage, working: ['queued', 'creating', 'stopping', 'copying', 'starting', 'returning'].includes(state), limit_min: 30,
	created_at: AT, stopped_at: AT, finished_at: state === 'adopted' || state === 'returned' ? AT : undefined,
	services: [{ container: 'old-web-1', service: 'shop/web', deployed: state === 'adopted', was_running: true }, { container: 'old-db-1', service: 'shop/db', deployed: state === 'adopted', was_running: true }],
	actions: state === 'adopted' || state === 'attention' ? ['go_back', 'close'] : state === 'returned' ? ['close'] : state === 'returning' ? [] : ['go_back'],
	...over
});

const noHorizontalScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const shot = async (page: Page, name: string) => {
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-${name}.png`, fullPage: true });
};

test('a refused dry run says what blocks it, and offers no start', async ({ page, server, admin }) => {
	await mockServices(page, []);
	await mockAction(page, 'docker.inventory', inventory);
	await mockAction(page, 'adopt.list', { adoptions: [] });
	await mockAction(page, 'adopt.plan', plan({ ready: false, services: [service({ adopted: false, refused: [{ field: 'privileged', reason: 'a privileged container cannot be adopted' }] })] }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/docker/containers`);
	await page.getByRole('link', { name: 'Adopt running containers' }).click();
	await expect(page.getByRole('heading', { level: 1, name: 'Adopt running containers' })).toBeVisible();
	await page.getByRole('button', { name: /^Check (again|what would happen)$/ }).click();
	await expect(page.getByRole('alert')).toContainText('Choose what to adopt first.');
	await page.getByRole('checkbox', { name: /Compose project old/ }).check();
	await page.getByRole('button', { name: /^Check (again|what would happen)$/ }).click();
	await expect(page.getByRole('heading', { name: 'It cannot be adopted as it is' })).toBeFocused();
	await expect(page.getByText('a privileged container cannot be adopted')).toBeVisible();
	await expect(page.getByRole('button', { name: /^Adopt / })).toHaveCount(0);
	await expectNoAxeViolations(page, 'adopt, refused');
	await noHorizontalScroll(page);
	await shot(page, 'refused');
});

test('the dry run, its questions, the typed name, a fresh code and the progress', async ({ page, server, admin }) => {
	test.slow();
	await mockServices(page, []);
	await mockAction(page, 'docker.inventory', inventory);
	await mockAction(page, 'adopt.list', { adoptions: [] });
	await mockAction(page, 'adopt.plan', plan());
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/adopt`);
	await page.getByRole('checkbox', { name: /Compose project old/ }).check();
	await page.getByRole('button', { name: /^Check (again|what would happen)$/ }).click();
	await expect(page.getByRole('heading', { name: 'What adopting shop would do' })).toBeFocused();
	await expect(page.getByText(UNREACHED).first()).toBeVisible();
	await expect(page.getByText('Commands are stored readable')).toBeVisible();
	await expectNoAxeViolations(page, 'adopt, dry run');
	await noHorizontalScroll(page);
	await shot(page, 'dry-run');

	// Nothing is sent while a question is open, and each one is a link to its field.
	await page.getByRole('button', { name: 'Adopt shop…' }).click();
	await expect(page.getByRole('alert')).toContainText('answers are missing. Nothing was changed.');
	// The open points are marked at their fields.
	const protection = page.getByRole('checkbox', { name: /old-web-1: .*a read-only root/ });
	await expect(protection).toHaveAttribute('aria-invalid', 'true');
	await expect(protection).toHaveAccessibleDescription('Not answered yet.');
	await expect(page.getByLabel('Variable for the hidden text after --token in argument 2')).toHaveAttribute('aria-invalid', 'true');
	await expect(page.getByRole('radio', { name: 'Leave it out' })).toHaveAccessibleDescription('Choose one of the two.');
	await expectNoAxeViolations(page, 'adopt, open points');
	expect((await page.getByRole('alert').getByRole('link').first().boundingBox())!.height).toBeGreaterThanOrEqual(36); // --target: 44 px, 36 with a fine pointer on a wide screen
	await page.getByRole('alert').getByRole('link', { name: /name the variable for the hidden text/ }).click();
	await expect(page.getByLabel('Variable for the hidden text after --token in argument 2')).toBeFocused();
	await page.getByLabel('Variable for the hidden text after --token in argument 2').fill('API_TOKEN');
	await page.getByRole('checkbox', { name: /What the command of old-web-1 still shows/ }).check();
	await page.getByRole('radio', { name: 'Leave it out' }).check();
	await page.getByRole('checkbox', { name: /a read-only root/ }).check();
	await page.getByLabel('Port of old-web-1 that a domain will reach').selectOption('80');
	await expect(protection).not.toHaveAttribute('aria-invalid', 'true');
	// A change that makes the plan old is said at once, and beside the button.
	await page.getByRole('checkbox', { name: /Leave old-db-1 alone/ }).check();
	await expect(page.getByRole('status').filter({ hasText: 'Something changed since this check.' })).toBeVisible();
	await expect(page.getByRole('button', { name: 'Adopt shop…' })).toHaveAccessibleDescription('Something changed since this check. Check again.');
	// The answer of a new check is not wiped when the plan is fresh again.
	for (const change of ['check', 'uncheck'] as const) {
		if (change === 'uncheck') await page.getByRole('checkbox', { name: /Leave old-db-1 alone/ }).uncheck();
		await page.getByRole('button', { name: 'Check again', exact: true }).click();
		await expect(page.getByRole('status').filter({ hasText: 'It can be adopted. Read what would happen.' })).toBeVisible();
	}

	// The start: the name, then a fresh code.
	let fresh = false;
	const sent: { body: Record<string, unknown>; confirm?: string }[] = [];
	await page.route('**/api/v1/auth/reauth', (r) => ((fresh = true), r.fulfill({ status: 200, contentType: 'application/json', body: '{}' })));
	await page.route('**/api/v1/actions/adopt.start', (r) => {
		if (!fresh) return r.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ error: { code: 'mfa_required', message: 'fresh two-factor confirmation required' } }) });
		sent.push({ body: r.request().postDataJSON() as Record<string, unknown>, confirm: r.request().headers()['sd-confirm'] });
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { adoption: 1, job: 2 } }) });
	});
	// A start that is refused because things changed leads to the check.
	await page.route('**/api/v1/actions/adopt.start', (r) => r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'what runs here changed since the check: check again' } }) }), { times: 1 });
	await page.getByRole('button', { name: 'Adopt shop…' }).click();
	await page.getByRole('dialog', { name: 'Adopt shop?' }).getByLabel('Type shop to confirm').fill('shop');
	await page.getByRole('button', { name: 'Stop the old app and adopt' }).click();
	await page.getByRole('alert').getByRole('link', { name: 'Check again' }).click();
	await expect(page.getByRole('button', { name: 'Check again', exact: true })).toBeFocused();
	await page.getByRole('button', { name: 'Adopt shop…' }).click();
	const dialog = page.getByRole('dialog', { name: 'Adopt shop?' });
	await expect(dialog).toContainText(UNREACHED);
	await expect(dialog).toContainText('Adopting stops these containers: old-web-1, old-db-1.');
	await expectNoAxeViolations(page, 'adopt, confirmation');
	await dialog.getByLabel('Type shop to confirm').fill('shop');
	await page.unroute('**/api/v1/actions/adopt.list');
	await mockAction(page, 'adopt.list', { adoptions: [adoption('copying', 'Copying the data: 0 of 1 done')] });
	await dialog.getByRole('button', { name: 'Stop the old app and adopt' }).click();
	const code = page.getByRole('dialog', { name: 'Confirm it is you' });
	await code.getByLabel('Code from your authenticator').fill('123456');
	await code.getByRole('button', { name: 'Adopt' }).click();

	await expect(page).toHaveURL(`${server.baseURL}/adopt/shop`);
	expect(sent).toHaveLength(1);
	expect(sent[0].confirm).toBe('shop');
	expect(sent[0].body).toMatchObject({
		project: 'shop', digest: 'd'.repeat(64),
		move: [{ container: id('a'), field: 'command', arg: 1, part: 0, variable: 'API_TOKEN', plain: false }],
		no_secret: [{ container: id('a'), field: 'command' }],
		variables: [{ container: id('a'), name: 'DEBUG', choice: 'leave' }],
		confirm: [{ container: id('a'), key: 'read_only', target: '' }],
		web: [{ container: id('a'), port: 80 }]
	});
	await expect(page.getByTestId('stage')).toHaveText('Copying the data: 0 of 1 done');
	await expect(page.getByText('You can leave this page')).toBeVisible();
	await expect(page.getByText(/taken over|Adopted on/)).toHaveCount(0);
	await expectNoAxeViolations(page, 'adopt, running');
	await noHorizontalScroll(page);
	await shot(page, 'running');

	// It goes on: the page reads it again and says the new state once.
	await page.unroute('**/api/v1/actions/adopt.list');
	await mockAction(page, 'adopt.list', { adoptions: [adoption('adopted', 'The new app runs; the old containers are stopped and kept')] });
	await expect(page.getByText('Adopted on 2026-12-25 10:00 UTC.')).toBeVisible();
	await expect(page.getByRole('status').filter({ hasText: 'The new app runs' })).toBeVisible();
	await expect(page.getByRole('link', { name: 'Add a domain to shop/web' })).toHaveAttribute('href', '/services/shop/web/domains/new');
	await expect(page.getByRole('link', { name: 'Public port of shop/web' })).toBeVisible();
	await expectNoAxeViolations(page, 'adopt, adopted');
	await noHorizontalScroll(page);
	await shot(page, 'adopted');
});

test('attention: go back, also when a container is gone; then the case is closed', async ({ page, server, admin }) => {
	await mockServices(page, []);
	await mockAction(page, 'adopt.list', { adoptions: [adoption('attention', 'Waits for you: the old app may be stopped', { reason: 'it could not be started', by_hand_file: '/var/lib/serverdock/adoptions/1.txt' })] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/adopt/shop`);
	await expect(page.getByRole('button', { name: 'Keep the new apps…' })).toBeVisible();
	await expect(page.getByText('it could not be started')).toBeVisible();
	await expect(page.getByText('/var/lib/serverdock/adoptions/1.txt')).toBeVisible();
	await expectNoAxeViolations(page, 'adopt, attention');
	await noHorizontalScroll(page);
	await shot(page, 'attention');

	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/adopt.go_back', (r) => {
		const body = r.request().postDataJSON() as { accept_gone?: boolean };
		sent.push(body);
		return body.accept_gone
			? r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { job: 3 } }) })
			: r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'these old containers no longer exist and would not run again: old-db-1. Send accept_gone to go back all the same' } }) });
	});
	await page.getByRole('button', { name: 'Go back to the old app…' }).click();
	let dialog = page.getByRole('dialog', { name: 'Go back to the old app of shop?' });
	await expect(dialog).toContainText('its data of 2026-12-25 10:00 UTC');
	await dialog.getByLabel('Type shop to confirm').fill('shop');
	await dialog.getByRole('button', { name: 'Go back' }).click();
	dialog = page.getByRole('dialog', { name: 'Go back although containers are gone?' });
	await expect(dialog).toContainText('would not run again: old-db-1.');
	await expect(dialog).not.toContainText('accept_gone');
	await dialog.getByLabel('Type shop to confirm').fill('shop');
	await page.unroute('**/api/v1/actions/adopt.list');
	await mockAction(page, 'adopt.list', { adoptions: [adoption('returned', 'The old app is not fully back, these containers are gone: old-db-1', { reason: 'kept volume data' })] });
	await dialog.getByRole('button', { name: 'Go back all the same' }).click();
	await expect(page.getByTestId('stage')).toContainText('not fully back');
	await expect(page.getByRole('status').filter({ hasText: 'kept volume data' })).toBeVisible();
	expect(sent).toEqual([{ project: 'shop' }, { project: 'shop', accept_gone: true }]);
	await expect(page.getByText('Why, and what was kept: kept volume data')).toBeVisible();

	const closed: unknown[] = [];
	await page.route('**/api/v1/actions/adopt.close', (r) => {
		closed.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: {} }) });
	});
	await page.getByRole('button', { name: 'I have dealt with it…' }).click();
	dialog = page.getByRole('dialog', { name: 'Close the case of shop?' });
	await dialog.getByLabel('Type shop to confirm').fill('shop');
	await page.unroute('**/api/v1/actions/adopt.list');
	await mockAction(page, 'adopt.list', { adoptions: [adoption('returned', 'The old app is not fully back, these containers are gone: old-db-1', { actions: [] })] });
	await dialog.getByRole('button', { name: 'I have dealt with it' }).click();
	await expect(page.getByRole('button', { name: 'I have dealt with it…' })).toHaveCount(0);
	expect(closed).toEqual([{ project: 'shop', state: 'returned' }]);
	// The button is gone: the focus is on what became of it.
	await expect(page.getByTestId('stage')).toBeFocused();
});

test('Finish answers the question that was asked: an adoption that is another by then is not closed', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockAction(page, 'adopt.list', { adoptions: [adoption('adopted', 'Adopted')] });
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/adopt.close', async (r) => {
		sent.push(r.request().postDataJSON());
		await mockAction(page, 'adopt.list', { adoptions: [adoption('attention', 'Needs attention')] });
		return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'state_changed', message: 'the adoption is attention now' } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/adopt/shop`);
	await page.getByRole('button', { name: 'Finish…' }).click();
	const ask = page.getByRole('dialog', { name: 'Finish the adoption of shop?' });
	await ask.getByLabel('Type shop to confirm').fill('shop');
	await ask.getByRole('button', { name: 'Finish' }).click();
	await expect(page.getByRole('alert')).toContainText('the adoption is attention now');
	await expect(page.getByRole('button', { name: 'Keep the new apps…' })).toBeVisible();
	expect(sent).toEqual([{ project: 'shop', state: 'adopted' }]);
});

test('a tick belongs to its statement: a new one is not ticked by its place', async ({ page, server, admin }) => {
	await mockServices(page, []);
	await mockAction(page, 'docker.inventory', inventory);
	await mockAction(page, 'adopt.list', { adoptions: [] });
	const root = { key: 'read_only', text: 'The new container will not have this protection: a read-only root' };
	const readBy = { key: 'read_by', target: '/data', names: ['backup'], text: 'These read this folder and will only see the old data' };
	await mockAction(page, 'adopt.plan', plan({ services: [service({ confirm: [root] })] }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/adopt`);
	await page.getByRole('checkbox', { name: /Compose project old/ }).check();
	await page.getByRole('button', { name: /^Check (again|what would happen)$/ }).click();
	await page.getByRole('checkbox', { name: /a read-only root/ }).check();

	await page.unroute('**/api/v1/actions/adopt.plan');
	await mockAction(page, 'adopt.plan', plan({ services: [service({ confirm: [readBy, root] })] }));
	await page.getByRole('button', { name: /^Check (again|what would happen)$/ }).click();
	await expect(page.getByRole('checkbox', { name: /These read this folder/ })).not.toBeChecked();
	await expect(page.getByRole('checkbox', { name: /a read-only root/ })).toBeChecked();

	// The same question about another reader is asked again.
	await page.getByRole('checkbox', { name: /These read this folder/ }).check();
	await page.unroute('**/api/v1/actions/adopt.plan');
	await mockAction(page, 'adopt.plan', plan({ services: [service({ confirm: [{ ...readBy, names: ['backup', 'sync'] }, root] })] }));
	await page.getByRole('button', { name: /^Check (again|what would happen)$/ }).click();
	await expect(page.getByRole('checkbox', { name: /backup, sync/ })).not.toBeChecked();

	// A time that is no number of minutes is refused at the field, not replaced.
	await page.getByLabel('Longest time the app may be down').fill('60 min');
	await page.getByRole('button', { name: /^Check (again|what would happen)$/ }).click();
	await expect(page.getByRole('alert')).toContainText('from 1 to 360');
	await expect(page.getByLabel('Longest time the app may be down')).toHaveAttribute('aria-invalid', 'true');
});

test('the containers named: those that run, or all of a stack where none does', async ({ page, server, admin }) => {
	await mockServices(page, []);
	await mockAction(page, 'adopt.list', { adoptions: [] });
	const stack = (c: string, name: string, state: string, of: string) => container(c, name, { state, compose_project: of, compose_service: name });
	await mockAction(page, 'docker.inventory', { ...inventory, containers: [stack('c', 'migrate', 'exited', 'one'), stack('a', 'web', 'running', 'one'), stack('b', 'db', 'exited', 'two'), stack('d', 'worker', 'created', 'two')], containers_info: info(4) });
	const asked: string[][] = [];
	await page.route('**/api/v1/actions/adopt.plan', (r) => {
		asked.push((r.request().postDataJSON() as { containers: string[] }).containers);
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: plan({ services: [service({ changed_files: -1 })] }) }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/adopt`);
	await page.getByRole('checkbox', { name: /Compose project one/ }).check();
	await page.getByRole('button', { name: /^Check (again|what would happen)$/ }).click();
	await expect(page.getByText('Whether files changed inside the container is not known')).toBeVisible();
	await page.getByRole('checkbox', { name: /Compose project one/ }).uncheck();
	await page.getByRole('checkbox', { name: /Compose project two/ }).check();
	await page.getByRole('button', { name: /^Check (again|what would happen)$/ }).click();
	await expect.poll(() => asked).toEqual([[id('a')], [id('b'), id('d')]]);
});

test('Docker cannot be read: the adoptions keep their links, and nothing is called empty', async ({ page, server, admin }) => {
	await mockServices(page, []);
	await mockAction(page, 'adopt.list', { adoptions: [adoption('attention', 'Waits for you: the old app may be stopped')] });
	await mockAction(page, 'docker.inventory', { ...inventory, containers: [], containers_info: { total: 0, failed: true } });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/adopt`);
	await expect(page.getByRole('link', { name: 'shop' })).toBeVisible();
	await expect(page.getByText('The list of containers could not be read.')).toBeVisible();
	await expect(page.getByText('There is no container')).toHaveCount(0);
});

test('a lost connection is tried again; a lost answer stays said while the page follows; closed', async ({ page, server, admin, problems, allow5xx }) => {
	allow5xx();
	await mockServices(page, []);
	await signIn(page, server, admin);
	let reads = 0;
	let now = adoption('adopted', 'The new app runs; the old containers are stopped and kept');
	await page.route('**/api/v1/actions/adopt.list', (r) => (++reads === 1 ? r.abort() : r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { adoptions: [now] } }) })));
	await page.goto(`${server.baseURL}/adopt/shop`);
	await expect(page.getByTestId('stage')).toHaveText('The new app runs; the old containers are stopped and kept');

	// The answer to "go back" is lost, though the server took it.
	await page.route('**/api/v1/actions/adopt.go_back', (r) => ((now = adoption('returning', 'Bringing the old app back')), r.abort()));
	await page.getByRole('button', { name: 'Go back to the old app…' }).click();
	const dialog = page.getByRole('dialog', { name: 'Go back to the old app of shop?' });
	await dialog.getByLabel('Type shop to confirm').fill('shop');
	await dialog.getByRole('button', { name: 'Go back' }).click();
	await expect(page.getByTestId('stage')).toHaveText('Bringing the old app back');
	await expect(page.getByRole('button', { name: 'Go back to the old app…' })).toHaveCount(0);
	const before = reads;
	await expect.poll(() => reads).toBeGreaterThan(before + 1);
	await expect(page.getByRole('alert')).toContainText('may or may not have gone through');
	await expectNoAxeViolations(page, 'adopt, returning');
	await noHorizontalScroll(page);

	// Reading fails: the old stage is not left to look current.
	await page.route('**/api/v1/actions/adopt.list', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: { code: 'internal', message: 'the database is busy' } }) }), { times: 1 });
	await expect(page.getByText(/Last read at .* UTC; it may have changed since/)).toBeVisible();

	now = adoption('closed', 'Finished', { working: false, actions: [] });
	await expect(page.getByTestId('stage')).toHaveText('Finished');
	await expect(page.getByRole('button', { name: 'Finish…' })).toHaveCount(0);
	await expect(page.getByText('Last read at')).toHaveCount(0);
	// The requests made to fail on purpose are the only console errors.
	for (let i = problems.length - 1; i >= 0; i--) if (/ERR_FAILED|Failed to load resource/.test(problems[i])) problems.splice(i, 1);
});

test('a tab nobody sees does not ask; seen again it reads at once', async ({ page, server, admin }) => {
	await mockServices(page, []);
	await signIn(page, server, admin);
	let reads = 0;
	await page.route('**/api/v1/actions/adopt.list', (r) => (reads++, r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { adoptions: [adoption('copying', 'Copying the data: 0 of 1 done')] } }) })));
	await page.goto(`${server.baseURL}/adopt/shop`);
	await expect.poll(() => reads).toBeGreaterThan(1);
	const show = (hidden: boolean) =>
		page.evaluate((hidden) => {
			Object.defineProperty(document, 'hidden', { configurable: true, get: () => hidden });
			document.dispatchEvent(new Event('visibilitychange'));
		}, hidden);
	await show(true);
	await page.waitForTimeout(500); // one that was under way arrives
	const before = reads;
	await page.waitForTimeout(4500); // two rounds of the poll
	expect(reads).toBe(before);
	await show(false);
	await expect.poll(() => reads, { timeout: 1500 }).toBeGreaterThan(before);
});

test('while nothing was read yet the tries slow down', async ({ page, server, admin, problems }) => {
	await mockServices(page, []);
	await signIn(page, server, admin);
	let reads = 0;
	await page.route('**/api/v1/actions/adopt.list', (r) => (reads++, r.abort()));
	await page.goto(`${server.baseURL}/adopt/shop`);
	await expect(page.getByText('It could not be read. Trying again.')).toBeVisible();
	await page.waitForTimeout(7000); // at 0, 2 and 6 seconds; at a steady 2 it would be four
	expect(reads).toBeGreaterThanOrEqual(2);
	expect(reads).toBeLessThanOrEqual(3);
	// The requests that were cut on purpose are the only console errors.
	for (let i = problems.length - 1; i >= 0; i--) if (/ERR_FAILED|Failed to load resource/.test(problems[i])) problems.splice(i, 1);
});
