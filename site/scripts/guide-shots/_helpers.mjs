// What the pictures of the guides share. One file here for each guide, with the name of the guide.

// A card is the nearest box with a border around its heading.
export const panel = (...names) => (p) => names.map((name) => p.getByRole('heading', { name, exact: true }).locator('xpath=ancestor-or-self::*[@data-card][1]'));
export const markCards = () => {
	for (const h of document.querySelectorAll('h2, h3')) {
		let e = h.parentElement;
		while (e && !(parseFloat(getComputedStyle(e).borderLeftWidth) > 0 && parseFloat(getComputedStyle(e).borderBottomWidth) > 0)) e = e.parentElement;
		e?.setAttribute('data-card', '');
	}
};
export const dialog = (p) => [p.locator('dialog[open]')];
export const main = (p) => [p.locator('main')];
// The pages before the sign-in: their one card.
export const authCard = (p) => [p.locator('main h1').locator('xpath=ancestor::main[1]')];
export const press = (name, role = 'button') => (p) => p.getByRole(role, { name }).first().click();

// An update on offer: the demo itself has none, so that no other picture shows the button.
export const offerUpdate = (then) => async (p) => {
	await p.route('**/api/v1/actions/system.maintenance', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { backup: { passphrase_set: true, daily_on: true, local_only: false, directory: '/var/lib/serverdock/backups/state', archives: [], stale: false }, update: { current: '0.3.0', latest: '0.4.0', newer: true, check_on: true, stale_file: false, releases_url: 'https://github.com/Docker-Hunterpedia/serverdock/releases', self_update: true, checked_at: new Date().toISOString(), news: ['Run server tasks with buttons, without SSH.', 'Check the whole server and fix what is wrong.'] }, attention: [] } }) }));
	await p.reload();
	await p.getByRole('button', { name: 'Update to 0.4.0' }).waitFor();
	await then?.(p);
};

// A push missed while ServerDock was down: the demo itself has none.
export const missedPush = async (p) => {
	await p.route('**/api/v1/actions/services.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		body.data.push_check = { checked_at: '2026-12-30T10:02:00Z', host: 'git.example.com', branch: 'main', commit: 'a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0', running: 'f0e1d2c3b4a5968778695a4b3c2d1e0f12345678' };
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByTestId('newer-commit').waitFor();
};

// A limit below what the app used: the demo's own apps have none, so that no other picture shows the warning.
export const memoryWarning = async (p) => {
	await p.route('**/api/v1/actions/services.get', async (r) => {
		const res = await r.fetch();
		const out = await res.json();
		Object.assign(out.data, { memory_mb: 256, recent_memory_mb: 412, warnings: [{ code: 'memory_below_use', message: 'The limit is 256 MB, and this app used up to 412 MB on 28 December. With this limit it may be stopped for using too much memory.' }] });
		await r.fulfill({ response: res, json: out });
	});
	await p.reload();
	await p.getByText('With this limit it may be stopped').waitFor();
};

// The firewall in a given state, for this picture only: the demo's own is shared by all pictures.
export const firewall = (over, then) => async (p) => {
	await p.route('**/api/v1/actions/host.firewall', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		const d = Object.assign(body.data, over);
		const on = d.on || d.state === 'waiting';
		for (const x of d.ports) x.reach = !on || x.owner !== 'other' || d.keep.includes(`${x.proto}/${x.port}`) ? 'open' : 'closed';
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('heading', { name: 'What can be reached from the internet' }).waitFor();
	await then?.(p);
};
export const OFF = { state: 'off', on: false };
export const WAITING = { state: 'waiting', on: false, change_id: 'c'.repeat(32), seconds_left: 52, can_keep: true };
export const button = (name) => (p) => p.getByRole('button', { name }).first();
export const inDialog = (name) => (p) => p.getByRole('dialog').getByRole('button', { name });
// The whole window, with the menu: for "where is this page".
export const win = (p) => [p.locator('body')];

export const link = (name) => (p) => p.getByRole('link', { name, exact: true }).first();

// An answer changed for one picture only: the demo's own is shared by all pictures.
export const answered = (action, change, then) => async (p) => {
	await p.route(`**/api/v1/actions/${action}`, async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		change(body.data);
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.locator('h1').first().waitFor();
	await then?.(p);
};
