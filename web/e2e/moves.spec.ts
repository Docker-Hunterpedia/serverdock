import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockServiceDetail, serviceFixture } from './seed';
import type { Page } from '@playwright/test';

// Plan 0046 A: moving an app to another server, its plan, progress and stop. All answers are mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const noSideways = (page: Page) => expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const alert = (page: Page) => page.getByRole('alert').filter({ hasText: /\S/ });
const status = (page: Page) => page.getByRole('status').filter({ hasText: /\S/ });
const SERVERS = { enabled: true, servers: [{ name: 'local', kind: 'local', status: 'connected' }, { name: 'web-2', kind: 'agent', status: 'connected' }] };
const plan = (over: object = {}) => ({
	plan: 'p1',
	service: 'shop/api',
	from: 'local',
	to: 'web-2',
	project: 'shop-2',
	can_keep_name: true,
	ready: true,
	blocks: [],
	ticks: [{ key: 'a_key_of_tomorrow', text: 'DATABASE_URL names db, which stays.' }],
	volumes: ['data', 'cache'],
	volume_bytes: { data: 3_200_000_000 },
	free_bytes: 40_000_000_000,
	image: 'web-2 pulls registry.example.com/shop/api@sha256:abc',
	outage: 'The app is down while its data goes from local to web-2.',
	stays: ['deploy history, builds, logs'],
	...over
});
const move = (state: string, over: object = {}) => ({ id: 7, mode: 'move', from: 'shop/api', to: 'shop-2/api', from_server: 'local', to_server: 'web-2', state, created_at: '2026-12-20T10:00:00Z', max_down_min: 30, ...over });

async function mockMoveForm(page: Page, moves: object[] = []) {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api' }));
	await mockAction(page, 'servers.list', SERVERS);
	await mockAction(page, 'moves.list', { moves });
}

test('from Settings: the plan as the server gives it, every tick, the typed name, then the move is followed', async ({ page, server, admin }) => {
	await mockMoveForm(page);
	const planned: Record<string, unknown>[] = [];
	await page.route('**/api/v1/actions/moves.plan', (r) => {
		const input = r.request().postDataJSON() as Record<string, unknown>;
		planned.push(input);
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: plan({ stays: ['deploy history, builds, logs', 'the token for commit statuses stays in the panel: commit statuses go on for the new app'], ...(input.keep_name ? { ticks: [], blocks: ['a job of one of the two projects is running'], ready: false } : {}) }) }) });
	});
	const moved: { body: unknown; confirm: string | undefined }[] = [];
	await page.route('**/api/v1/actions/moves.move', (r) => {
		moved.push({ body: r.request().postDataJSON(), confirm: r.request().headers()['sd-confirm'] });
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { move: 7, service: 'shop-2/api', deploy: 1, job: 3 } }) });
	});
	await mockAction(page, 'moves.get', move('preparing', { deploy: 1 }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/settings?part=delete`);
	await page.getByTestId('move-section').getByRole('link', { name: 'Move to another server…' }).click();
	await expect(page.getByRole('heading', { level: 1, name: 'Move shop/api' })).toBeVisible();
	await page.getByRole('button', { name: 'Show the plan' }).click();
	await expect(page.getByText('Choose a server.')).toBeVisible();
	expect(planned).toEqual([]);
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await page.getByRole('button', { name: 'Show the plan' }).click();
	const card = page.getByTestId('move-plan');
	await expect(card).toContainText('The new app is shop-2/api.');
	// The token of commit statuses reaches no server: nothing says that it goes there.
	await expect(card.getByTestId('move-goes')).toHaveCount(0);
	await expect(card).not.toContainText('Secrets that go to');
	await expect(card).toContainText('commit statuses go on for the new app');
	await expect(card).toContainText('data: 3.2 GB');
	await expect(card).toContainText('cache: ◌ size not read');
	await expect(card).toContainText('Free on web-2: 40 GB.');
	await expect(card).toContainText('deploy history, builds, logs');
	await noSideways(page);
	await expectNoAxeViolations(page, 'move plan');
	// The name goes along only if asked, and the plan is read again with it.
	await card.getByRole('checkbox', { name: 'Keep the name shop for the new project' }).check();
	await expect(card.getByTestId('move-blocks')).toContainText('a job of one of the two projects is running');
	await expect(card).toContainText('The new app takes the name shop/api; the old one is then called shop-2/api.');
	await expect(card.getByRole('button', { name: 'Move the app…' })).toHaveCount(0);
	// A change of the form throws the plan away.
	await page.getByLabel('New project name (optional)').fill('shop-web');
	await expect(card).toHaveCount(0);
	await page.getByRole('button', { name: 'Show the plan' }).click();
	await card.getByRole('button', { name: 'Move the app…' }).click();
	await expect(card.getByRole('alert')).toContainText('Tick each point');
	await card.getByRole('checkbox', { name: 'DATABASE_URL names db, which stays.' }).check();
	await card.getByRole('button', { name: 'Move the app…' }).click();
	const dialog = page.getByRole('dialog', { name: 'Move shop/api to web-2?' });
	await expect(dialog.getByRole('button', { name: 'Move', exact: true })).toHaveAttribute('aria-disabled', 'true');
	await dialog.getByLabel('Type shop/api to confirm').fill('shop/api');
	expect(moved).toEqual([]);
	await dialog.getByRole('button', { name: 'Move', exact: true }).click();
	await expect(page).toHaveURL(/\/moves\/7$/);
	await expect(page.getByTestId('move-state')).toContainText('Getting ready. The app still runs on this server.');
	await expect(page.getByRole('link', { name: 'Follow deploy #1 of the new app' })).toHaveAttribute('href', '/services/shop-2/api/deploys/1');
	expect(planned.at(-1)).toEqual({ service: 'shop/api', server: 'web-2', project: 'shop-web' });
	expect(moved).toEqual([{ body: { service: 'shop/api', server: 'web-2', project: 'shop-web', plan: 'p1', accept: ['a_key_of_tomorrow'] }, confirm: 'shop/api' }]);
});

test('a plan that cannot be made is said; a move that is not over is followed, not started again', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockMoveForm(page);
	await page.route('**/api/v1/actions/moves.plan', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unavailable', message: 'web-2 is not connected.' } }) }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/move`);
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await page.getByRole('button', { name: 'Show the plan' }).click();
	await expect(alert(page)).toContainText('No plan: web-2 is not connected.');
	await mockAction(page, 'moves.list', { moves: [move('running')] });
	await page.reload();
	await expect(page.getByTestId('move-open')).toContainText('A move of this app is not over.');
	await expect(page.getByTestId('move-open').getByRole('link', { name: 'Follow it' })).toHaveAttribute('href', '/moves/7');
	await expect(page.getByLabel('Server', { exact: true })).toHaveCount(0);
});

test('progress is read while the move is open, said once when it changes, and it can be stopped', async ({ page, server, admin }) => {
	let state = move('running', { stopped_at: '2026-12-20T10:01:00Z', deploy: 1 });
	let reads = 0;
	await page.route('**/api/v1/actions/moves.get', (r) => {
		reads++;
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: state }) });
	});
	const stopped: unknown[] = [];
	await page.route('**/api/v1/actions/moves.cancel', (r) => {
		stopped.push(r.request().postDataJSON());
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { move: 7, status: 'cancelling' } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	const card = page.getByTestId('move-state');
	await expect(card).toContainText('Moving: the app is down. The app was stopped on this server');
	await noSideways(page);
	await expectNoAxeViolations(page, 'move running');
	await card.getByRole('button', { name: 'Stop the move…' }).click();
	const dialog = page.getByRole('dialog', { name: 'Stop the move?' });
	await expect(dialog).toContainText('once that server is connected');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	expect(stopped).toEqual([]);
	await card.getByRole('button', { name: 'Stop the move…' }).click();
	await dialog.getByRole('button', { name: 'Stop the move' }).click();
	await expect(status(page)).toContainText('Stopping: it ends at its next safe point.');
	expect(stopped).toEqual([{ move: 7 }]);
	state = move('failed', { reason: 'cancelled', stopped_at: '2026-12-20T10:01:00Z', finished_at: '2026-12-20T10:03:00Z' });
	await expect(card).toContainText('Not moved. The move ended without switching the app to web-2.', { timeout: 15_000 });
	await expect(status(page)).toContainText('Not moved.');
	await expect(card.getByTestId('move-reason')).toHaveText('cancelled');
	await expect(card.getByRole('button')).toHaveCount(0);
	// What matters most then: whether the app comes back, and where.
	await expect(card.getByTestId('move-after')).toContainText('It was stopped for the copy. ServerDock starts it on this server again, once that server is connected.', { ignoreCase: true });
	await expect(card.getByRole('link', { name: 'See how shop/api is now' })).toHaveAttribute('href', '/services/shop/api');
	// The button that was there is gone: the state's heading has the focus.
	await expect(card.getByText('Not moved.', { exact: true })).toBeFocused();
	const after = reads;
	await page.waitForTimeout(3500);
	expect(reads).toBe(after);
});

test('a switched move says how long the app was down and what the old server keeps', async ({ page, server, admin }) => {
	await mockAction(page, 'moves.get', move('switched', { stopped_at: '2026-12-20T10:01:00Z', up_at: '2026-12-20T10:06:02Z', bytes: 3_200_000_000 }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	const card = page.getByTestId('move-state');
	await expect(card).toContainText('Moved. The app was switched to web-2. This server keeps its data, variables and files.');
	await expect(card).toContainText('5 min 2 s');
	await expect(card).toContainText('3.2 GB');
	await expect(card.getByRole('link')).toHaveCount(0);
	await noSideways(page);
});

test('an app a failed move left behind says so and offers no deploy', async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop-2', name: 'api', active_deploy: null, move_left: 'from a move that failed, will be removed when web-1 is back' }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop-2/api`);
	await expect(page.getByTestId('move-left')).toContainText('This app is from a move that failed, will be removed when web-1 is back.');
	await expect(page.getByRole('button', { name: /^(Deploy|Redeploy|Restart)$/ })).toHaveCount(0);
	await expect(page.getByRole('navigation', { name: 'Service sections' }).getByRole('link')).toHaveText(['General', 'Deploys', 'Settings']);
	await expect(page.getByTestId('card-kept')).toContainText('It has no volumes.');
	await noSideways(page);
	await expectNoAxeViolations(page, 'left by a failed move');
	await page.goto(`${server.baseURL}/services/shop-2/api/environment`);
	await expect(page.getByTestId('kept-gone')).toContainText('a move that failed left it behind');
	await expect(page.getByTestId('kept-gone')).toBeFocused();
	await page.goto(`${server.baseURL}/services/shop-2/api/settings?part=delete`);
	await expect(page.getByRole('button', { name: 'Delete service' })).toBeVisible();
});

test('a question about one move goes when the address shows another, and nothing is stopped', async ({ page, server, admin }) => {
	await page.route('**/api/v1/actions/moves.get', (r) => {
		const n = (r.request().postDataJSON() as { move: number }).move;
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: n === 8 ? move('switched', { id: 8 }) : move('running') }) });
	});
	const stopped: unknown[] = [];
	await page.route('**/api/v1/actions/moves.cancel', (r) => {
		stopped.push(r.request().postDataJSON());
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { move: 7, status: 'cancelling' } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	await expect(page.getByTestId('move-state')).toContainText('Moving');
	// A link of the app's own, so that the page changes as it does in use: without a reload.
	await page.evaluate(() => {
		const a = document.createElement('a');
		a.href = '/moves/8';
		a.textContent = 'other';
		document.querySelector('main')!.append(a);
		a.click();
	});
	const card = page.getByTestId('move-state');
	await expect(card).toContainText('Moved.');
	await page.goBack();
	await expect(card).toContainText('Moving');
	await page.getByRole('button', { name: 'Stop the move…' }).click();
	const dialog = page.getByRole('dialog', { name: 'Stop the move?' });
	await expect(dialog).toBeVisible();
	await page.goForward();
	await expect(card).toContainText('Moved.');
	await expect(page.getByRole('dialog')).toHaveCount(0);
	expect(stopped).toEqual([]);
});

/** moves.plan that answers only when told to. */
async function heldPlans(page: Page) {
	const asked: Record<string, unknown>[] = [];
	const answer: (() => Promise<void>)[] = [];
	await page.route('**/api/v1/actions/moves.plan', (r) => {
		const input = r.request().postDataJSON() as Record<string, unknown>;
		asked.push(input);
		answer.push(() => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: plan({ to: input.server, ticks: [], plan: `p-${input.server}-${!!input.keep_name}` }) }) }).catch(() => undefined));
	});
	return { asked, answer };
}
const SERVERS3 = { enabled: true, servers: [...SERVERS.servers, { name: 'web-3', kind: 'agent', status: 'connected' }] };
async function sentMoves(page: Page) {
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/moves.move', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { move: 7, service: 'shop-2/api', deploy: 1, job: 3 } }) });
	});
	await mockAction(page, 'moves.get', move('preparing'));
	return sent;
}
async function confirmMove(page: Page, to: string) {
	await page.getByRole('button', { name: 'Move the app…' }).click();
	const dialog = page.getByRole('dialog', { name: `Move shop/api to ${to}?` });
	await dialog.getByLabel('Type shop/api to confirm').fill('shop/api');
	await dialog.getByRole('button', { name: 'Move', exact: true }).click();
}

test('an answer for a form that has changed since is dropped, and what is sent is what was planned', async ({ page, server, admin }) => {
	await mockMoveForm(page);
	await mockAction(page, 'servers.list', SERVERS3);
	const { answer } = await heldPlans(page);
	const sent = await sentMoves(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/move`);
	const select = page.getByLabel('Server', { exact: true });
	const show = page.getByRole('button', { name: 'Show the plan' });
	await select.selectOption('web-2');
	await show.click();
	await expect.poll(() => answer.length).toBe(1);
	await select.selectOption('web-3');
	await answer[0]();
	await expect(page.getByTestId('move-plan')).toHaveCount(0);
	await show.click();
	await expect.poll(() => answer.length).toBe(2);
	await answer[1]();
	await confirmMove(page, 'web-3');
	await expect.poll(() => sent).toEqual([{ service: 'shop/api', server: 'web-3', plan: 'p-web-3-false', accept: [] }]);
});

test('“Keep the name” changed while the plan is read: the old plan cannot be used', async ({ page, server, admin }) => {
	await mockMoveForm(page);
	const { answer } = await heldPlans(page);
	const sent = await sentMoves(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/move`);
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await page.getByRole('button', { name: 'Show the plan' }).click();
	await expect.poll(() => answer.length).toBe(1);
	await answer[0]();
	const keep = page.getByRole('checkbox', { name: 'Keep the name shop for the new project' });
	await keep.check();
	await expect.poll(() => answer.length).toBe(2);
	await expect(page.getByRole('button', { name: 'Move the app…' })).toHaveCount(0);
	await keep.uncheck();
	await expect.poll(() => answer.length).toBe(3);
	await answer[2]();
	await answer[1](); // late: of the kept name
	await confirmMove(page, 'web-2');
	await expect.poll(() => sent).toEqual([{ service: 'shop/api', server: 'web-2', plan: 'p-web-2-false', accept: [] }]);
});

test('a plan that changed is read again, the ticks are empty, and the sentence that says so has the focus', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockMoveForm(page);
	let n = 0;
	await page.route('**/api/v1/actions/moves.plan', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: plan({ plan: `p${++n}` }) }) }));
	await page.route('**/api/v1/actions/moves.move', (r) => r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'plan_changed', message: 'The plan has changed: read it again' } }) }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/move`);
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await page.getByRole('button', { name: 'Show the plan' }).click();
	const tick = page.getByRole('checkbox', { name: 'DATABASE_URL names db, which stays.' });
	await tick.check();
	await confirmMove(page, 'web-2');
	const why = page.getByTestId('plan-changed');
	await expect(why).toContainText('Nothing was moved: The plan has changed');
	await expect(why).toBeFocused();
	await expect(tick).not.toBeChecked();
	expect(n).toBe(2);
});

test('going down is said, and reading stops when the move cannot be read any more', async ({ page, server, admin }) => {
	let state: object = move('running', { step: 'Waiting for web-2' });
	let gone = false;
	let reads = 0;
	await page.route('**/api/v1/actions/moves.get', (r) => {
		reads++;
		return gone
			? r.fulfill({ status: 404, contentType: 'application/json', body: JSON.stringify({ error: { code: 'not_found', message: 'no move 7' } }) })
			: r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: state }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	await expect(page.getByTestId('move-step')).toHaveText('Waiting for web-2.');
	state = move('running', { stopped_at: '2026-12-20T10:01:00Z' });
	await expect(status(page)).toContainText('Moving: the app is down.', { timeout: 15_000 });
	gone = true;
	await expect(status(page)).toContainText('Status unknown: no move 7', { timeout: 15_000 });
	const after = reads;
	await page.waitForTimeout(3500);
	expect(reads).toBe(after);
});

test('the list of moves names both apps as they are now and leads to each move', async ({ page, server, admin }) => {
	await mockAction(page, 'servers.list', SERVERS);
	await mockAction(page, 'moves.list', { moves: [move('switched', { id: 8, from: 'shop-old/api', from_was: 'shop/api' }), move('failed', { to: '', to_was: 'shop-2/api', reason: 'cancelled' })] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/servers`);
	await page.getByRole('link', { name: 'Moves of apps' }).click();
	const list = page.getByTestId('moves-list');
	await expect(list.getByRole('link', { name: 'Move #8: shop-old/api to shop-2/api' })).toHaveAttribute('href', '/moves/8');
	await expect(list.getByRole('link', { name: 'Move #7: shop/api to shop-2/api (deleted)' })).toBeVisible();
	await expect(list).toContainText('Not moved. this server to web-2');
	await expect(list).toContainText('cancelled');
	await expect(page.getByText(/Read at \d/)).toBeVisible();
	await noSideways(page);
	await expectNoAxeViolations(page, 'moves list');
});

test('going back: what is left behind is read first, every tick and the typed name are sent with that plan', async ({ page, server, admin }) => {
	const backPlan = (p: string) => ({ plan: p, move: 7, service: 'shop/api', moved: 'shop-2/api', from: 'web-2', to: 'local', ready: true, blocks: [], notes: ['What was changed on web-2 stays there.'], ticks: [{ key: 'changed', text: `Left behind: variables (${p}).` }] });
	let n = 0;
	let state = move('switched');
	await page.route('**/api/v1/actions/moves.get', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: state }) }));
	await page.route('**/api/v1/actions/moves.back_plan', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: backPlan(`b${++n}`) }) }));
	const sent: { body: unknown; confirm: string | undefined }[] = [];
	await page.route('**/api/v1/actions/moves.go_back', (r) => {
		sent.push({ body: r.request().postDataJSON(), confirm: r.request().headers()['sd-confirm'] });
		if (sent.length === 1) return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'plan_changed', message: 'The plan has changed: read it again' } }) });
		state = move('returning');
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { move: 7, service: 'shop/api', deploy: 2, job: 4, notice: 'The new app stays as it is.' } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	const card = page.getByTestId('go-back');
	await card.getByRole('button', { name: 'Show what going back would do' }).click();
	await expect(card.getByTestId('back-notes')).toContainText('stays there');
	const confirm = async () => {
		await card.getByRole('button', { name: 'Go back…' }).click();
		const dialog = page.getByRole('dialog', { name: 'Give shop/api back to this server?' });
		await dialog.getByLabel('Type shop/api to confirm').fill('shop/api');
		await dialog.getByRole('button', { name: 'Go back', exact: true }).click();
	};
	await card.getByRole('button', { name: 'Go back…' }).click();
	await expect(card.getByRole('alert')).toContainText('Tick each point');
	expect(sent).toEqual([]);
	await card.getByRole('checkbox', { name: 'Left behind: variables (b1).' }).check();
	await noSideways(page);
	await expectNoAxeViolations(page, 'go back plan');
	await confirm();
	await expect(card.getByTestId('back-changed')).toContainText('Nothing was changed: The plan has changed');
	await expect(card.getByTestId('back-changed')).toBeFocused();
	await expect(card.getByRole('checkbox', { name: 'Left behind: variables (b2).' })).not.toBeChecked();
	await card.getByRole('checkbox', { name: 'Left behind: variables (b2).' }).check();
	await confirm();
	await expect(page.getByTestId('move-state')).toContainText('Going back.');
	await expect(page.getByTestId('back-note')).toHaveText('The new app stays as it is.');
	await expect(status(page)).toContainText('Going back was started. The new app stays as it is.');
	await expect(card).toHaveCount(0);
	expect(sent.at(-1)).toEqual({ body: { service: 'shop/api', plan: 'b2', accept: ['changed'] }, confirm: 'shop/api' });
});

test('a new block at the move reads the plan again; without a plan nothing says it was read', async ({ page, server, admin }) => {
	await mockMoveForm(page);
	let n = 0;
	await page.route('**/api/v1/actions/moves.plan', (r) => {
		n++;
		if (n === 4) return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'the app is being moved' } }) });
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: plan({ ticks: [], ...(n === 2 ? { ready: false, blocks: ['a job is running'] } : {}) }) }) });
	});
	await page.route('**/api/v1/actions/moves.move', (r) => r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'a job is running' } }) }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/move`);
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	const card = page.getByTestId('move-plan');
	const confirm = async () => {
		await page.getByRole('button', { name: 'Show the plan' }).click();
		await card.getByRole('button', { name: 'Move the app…' }).click();
		const dialog = page.getByRole('dialog');
		await dialog.getByLabel('Type shop/api to confirm').fill('shop/api');
		await dialog.getByRole('button', { name: 'Move', exact: true }).click();
	};
	await confirm();
	await expect(card.getByTestId('move-blocks')).toContainText('a job is running');
	await expect(page.getByTestId('plan-changed')).toContainText('was read again');
	await confirm();
	await expect(alert(page)).toContainText('No plan: the app is being moved');
	await expect(page.getByTestId('plan-changed')).toHaveCount(0);
	await expect(card).toHaveCount(0);
});

const DOMAINS = [
	{ name: 'shop.example.com', certificate: 'proved over DNS: it can be ordered before the record changes', record: 'changed by ServerDock after the switch' },
	{ name: 'a-rather-long-subdomain-of-the-shop.example.com', certificate: 'ordered once the record points to web-2; until then visitors get an error', record: 'change it yourself after the switch, to 192.0.2.7' },
	{ name: 'intern.example.com', certificate: 'the certificate made on web-2', record: 'change it yourself after the switch' }
];
const planOut = (over: object) => ({ plan: 'p1', service: 'shop/api', from: 'local', to: 'web-2', project: 'shop-2', can_keep_name: false, ready: true, blocks: [], ticks: [], volumes: [], domains: [], covered_names: [], image: '', outage: 'A few minutes.', stays: [], ...over });

test('the plan says for each domain what its certificate and record take; covered names are sent back', async ({ page, server, admin }) => {
	await mockMoveForm(page);
	await mockAction(page, 'moves.plan', planOut({ domains: DOMAINS, covered_names: ['other.example.com'] }));
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/moves.move', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { move: 7, service: 'shop-2/api', deploy: 1, job: 3 } }) });
	});
	await mockAction(page, 'moves.get', move('preparing'));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/move`);
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await page.getByRole('button', { name: 'Show the plan' }).click();
	const card = page.getByTestId('move-plan');
	await expect(card).toContainText('These go with the app to web-2.');
	await expect(card).toContainText('Change it yourself after the switch, to 192.0.2.7');
	await expect(card).toContainText('The certificate made on web-2');
	await expect(card).toContainText('get the maintenance page there, not the app');
	await noSideways(page);
	await expectNoAxeViolations(page, 'plan with domains');
	await card.getByRole('button', { name: 'Move the app…' }).click();
	await expect(card.getByRole('alert')).toContainText('Tick each point');
	await card.getByLabel(/names on other servers: other\.example\.com/).check();
	await card.getByRole('button', { name: 'Move the app…' }).click();
	const dialog = page.getByRole('dialog', { name: 'Move shop/api to web-2?' });
	await dialog.getByLabel('Type shop/api to confirm').fill('shop/api');
	await dialog.getByRole('button', { name: 'Move', exact: true }).click();
	await expect.poll(() => sent).toEqual([{ service: 'shop/api', server: 'web-2', plan: 'p1', accept: [], accept_names: ['other.example.com'] }]);
});

test('an own certificate that cannot go blocks the move, with the way out', async ({ page, server, admin }) => {
	await mockMoveForm(page);
	await mockAction(page, 'moves.plan', planOut({ ready: false, blocks: ['own.example.com: its certificate\u2019s key does not leave the server it is on'], domains: [{ name: 'own.example.com', certificate: 'none', record: 'change it yourself after the switch' }] }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/move`);
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await page.getByRole('button', { name: 'Show the plan' }).click();
	const card = page.getByTestId('move-plan');
	await expect(card).toContainText('None on web-2, so this is blocked.');
	await expect(card.getByRole('button', { name: 'Move the app…' })).toHaveCount(0);
	await noSideways(page);
});

test('after the switch the domains whose DNS has not changed are named', async ({ page, server, admin }) => {
	await mockAction(page, 'moves.get', move('switched', { waiting_names: ['shop.example.com'], waiting_reason: 'shop.example.com: the DNS account refused the change' }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	const card = page.getByTestId('move-waiting');
	await expect(card).toContainText('not seen these domains lead to web-2 yet');
	await expect(card.getByRole('listitem')).toHaveText(['shop.example.com']);
	await expect(card.getByTestId('waiting-reason')).toHaveText('shop.example.com: the DNS account refused the change');
	await expect(card).toContainText('neither of the two apps can be deleted');
	await noSideways(page);
	await expectNoAxeViolations(page, 'DNS still open');
});

test('after going back the waiting names are said for the server the app returned to', async ({ page, server, admin }) => {
	await mockAction(page, 'moves.get', move('returned', { waiting_names: ['shop.example.com'] }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	const card = page.getByTestId('move-waiting');
	await expect(card).toContainText('not seen these domains lead to this server yet');
	await expect(card).toContainText('still leads to web-2 get the maintenance page there');
});

test('a moved app leads to its move, where going back is', async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', state: 'moved', move_id: 7 }));
	await mockAction(page, 'moves.get', move('switched'));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await page.getByRole('link', { name: 'See move #7, or go back' }).click();
	await expect(page).toHaveURL(/\/moves\/7$/);
	await expect(page.getByTestId('go-back')).toBeVisible();
});

test('an app held after a restore leads to its move', async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', restore_held: true, move_id: 7 }));
	await mockAction(page, 'moves.get', move('switched', { reason_code: 'restored', reason: 'ServerDock was restored while this app was moved.' }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await page.getByRole('link', { name: 'See the move of this app' }).click();
	await expect(page.getByTestId('move-reason')).toContainText('was restored');
	await expect(page.getByTestId('go-back')).toBeVisible();
});

test('a move that a restore ended claims nothing about where the app runs', async ({ page, server, admin }) => {
	const cut = move('failed', { reason_code: 'restored', reason: 'ServerDock was restored while this move was under way', stopped_at: '2026-12-20T10:01:00Z' });
	await mockAction(page, 'moves.get', cut);
	await mockAction(page, 'moves.list', { moves: [cut] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	const card = page.getByTestId('move-state');
	await expect(card).toContainText('Not known. ServerDock was restored while this move was under way. The app may run on web-2 with newer data: check there first.');
	await expect(card).not.toContainText('Not moved');
	await expect(card.getByTestId('move-after')).toHaveCount(0);
	await page.getByRole('link', { name: 'All moves' }).click();
	await expect(page.getByTestId('moves-list')).toContainText('Not known. this server to web-2');
});

test('a plan of the way back that is about another move cannot be confirmed', async ({ page, server, admin }) => {
	await mockAction(page, 'moves.get', move('switched'));
	await mockAction(page, 'moves.back_plan', { plan: 'b1', move: 9, service: 'shop/api', ready: true, blocks: [], notes: [], ticks: [] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	await page.getByRole('button', { name: 'Show what going back would do' }).click();
	await expect(alert(page)).toContainText('the answer is about move #9, not this one');
	await expect(page.getByRole('button', { name: 'Go back…' })).toHaveCount(0);
});

test('a copy: its own settings, plan, question and words; the original is not moved', async ({ page, server, admin }) => {
	await mockMoveForm(page);
	const planned: unknown[] = [];
	await page.route('**/api/v1/actions/moves.plan', (r) => {
		planned.push(r.request().postDataJSON());
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: plan({ can_copy: true, goes: ['API_KEY'], variables: 3, secrets: 1, files: 0, ticks: [{ key: 'runs_twice', text: 'The copy runs beside the original.' }], outage: 'shop/api keeps running on local.' }) }) });
	});
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/moves.copy', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { move: 7, service: 'shop-2/api', deploy: 1, job: 3 } }) });
	});
	await mockAction(page, 'moves.get', move('done', { mode: 'copy' }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/move`);
	await page.getByRole('radio', { name: 'Copy it there; this one keeps running' }).check();
	await expect(page.getByLabel('Give up after (minutes of outage)')).toHaveCount(0);
	await page.getByRole('radio', { name: 'Leave them out, and list their names' }).check();
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await page.getByRole('button', { name: 'Show the plan' }).click();
	const card = page.getByTestId('move-plan');
	await expect(card.getByTestId('move-counts')).toHaveText('Variables: 3, of them secret: 1. Config files: 0.');
	await expect(card).toContainText('Secrets that go to web-2, and what else holds some:');
	await expect(card.getByTestId('move-goes')).toHaveText('API_KEY');
	await expect(card.getByRole('checkbox', { name: /Keep the name/ })).toHaveCount(0);
	await noSideways(page);
	await expectNoAxeViolations(page, 'copy plan');
	await card.getByRole('checkbox', { name: 'The copy runs beside the original.' }).check();
	await card.getByRole('button', { name: 'Copy the app…' }).click();
	const dialog = page.getByRole('dialog', { name: 'Copy shop/api to web-2?' });
	await expect(dialog).toContainText('Secret variables and files are left out.');
	await dialog.getByRole('button', { name: 'Copy', exact: true }).click();
	await expect(page).toHaveURL(/\/moves\/7$/);
	await expect(page.getByRole('heading', { level: 1, name: 'Copy of an app' })).toBeVisible();
	await expect(page.getByTestId('move-state')).toContainText('Copied. A copy was made on web-2. The original on this server was not stopped or changed.');
	await expect(page.getByTestId('go-back')).toHaveCount(0);
	expect(planned).toEqual([{ service: 'shop/api', server: 'web-2', mode: 'copy', secrets: 'names' }]);
	expect(sent).toEqual([{ service: 'shop/api', server: 'web-2', secrets: 'names', plan: 'p1', accept: ['runs_twice'] }]);
});

test('where copying is not possible the choice goes and says why', async ({ page, server, admin }) => {
	await mockMoveForm(page);
	await mockAction(page, 'moves.plan', plan({ can_copy: false }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/move`);
	await page.getByRole('radio', { name: 'Copy it there; this one keeps running' }).check();
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await page.getByRole('button', { name: 'Show the plan' }).click();
	await expect(alert(page)).toContainText('This ServerDock cannot copy apps, only move them.');
	await expect(page.getByRole('radio', { name: /there/ })).toHaveCount(0);
	await expect(page.getByTestId('move-plan')).toHaveCount(0);
});

test('going back with the new server away: no maintenance page is promised, covered names are sent', async ({ page, server, admin }) => {
	await mockAction(page, 'moves.get', move('switched'));
	await mockAction(page, 'moves.back_plan', { plan: 'b1', move: 7, service: 'shop/api', from: 'web-2', to: 'local', ready: true, blocks: [], notes: [], ticks: [{ key: 'server_away', text: 'web-2 cannot be asked to stop the app.' }], domains: [{ name: 'shop.example.com', certificate: 'the stored certificate', record: 'change it yourself after the switch' }], covered_names: ['other.example.com'] });
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/moves.go_back', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { move: 7, service: 'shop/api', deploy: 2, job: 4, notice: '' } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	const card = page.getByTestId('go-back');
	await card.getByRole('button', { name: 'Show what going back would do' }).click();
	await expect(card).toContainText('web-2 cannot be told now');
	await expect(card).not.toContainText('get the maintenance page');
	await noSideways(page);
	await expectNoAxeViolations(page, 'go back with domains');
	await card.getByRole('checkbox', { name: 'web-2 cannot be asked to stop the app.' }).check();
	await card.getByRole('checkbox', { name: /names on other servers: other\.example\.com/ }).check();
	await card.getByRole('button', { name: 'Go back…' }).click();
	const dialog = page.getByRole('dialog');
	await dialog.getByLabel('Type shop/api to confirm').fill('shop/api');
	await dialog.getByRole('button', { name: 'Go back', exact: true }).click();
	await expect.poll(() => sent).toEqual([{ service: 'shop/api', plan: 'b1', accept: ['server_away'], accept_names: ['other.example.com'] }]);
});

test('a lost answer speaks of what was sent, also when the choice was changed meanwhile', async ({ page, server, admin }) => {
	await mockMoveForm(page);
	await mockAction(page, 'moves.plan', plan({ can_copy: true, ticks: [] }));
	let drop = () => {};
	await page.route('**/api/v1/actions/moves.copy', (r) => void (drop = () => void r.abort()));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/move`);
	await page.getByRole('radio', { name: 'Copy it there; this one keeps running' }).check();
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await page.getByRole('button', { name: 'Show the plan' }).click();
	await page.getByRole('button', { name: 'Copy the app…' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Copy', exact: true }).click();
	await expect(status(page)).toContainText('Asking for the copy…');
	await page.getByRole('radio', { name: 'Move the app there' }).check();
	drop();
	await expect(alert(page)).toContainText('The copy may or may not have started');
});

test('a switch that leaves DNS open says so when it is announced', async ({ page, server, admin }) => {
	let state = move('running');
	await page.route('**/api/v1/actions/moves.get', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: state }) }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/moves/7`);
	await expect(page.getByTestId('move-state')).toContainText('Moving.');
	state = move('switched', { waiting_names: ['shop.example.com'] });
	await expect(status(page)).toContainText('Some domains still need a DNS change, see below.', { timeout: 15_000 });
});
