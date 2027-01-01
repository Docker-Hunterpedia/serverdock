import { button, dialog, inDialog, markCards, panel, win } from './_helpers.mjs';

// The states below are for these pictures only: the demo's own database is not changed and nothing is sent.
const answer = (p, action, data) => p.route(`**/api/v1/actions/${action}`, (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) }));
const facts = [
	'The database is down from the start of the upgrade to its end. A new backup is made first, so it takes longer than the try.',
	'The volume of version 17 is kept: going back to it is possible until it is removed.',
	'If the upgrade fails, version 17 starts again on its unchanged volume.',
	'PostgreSQL 18 reports a change blocked by ON DELETE or ON UPDATE RESTRICT with error code 23001 instead of 23503: an app that looks for the code must know both.',
];
const checked = (over) => ({ service: 'shop/db', from: '17', to: '18', image: 'postgres:18', problems: [], losses: ['user or role: reporting', 'server setting: work_mem'], facts, ...over });
const passed = { tried_at: '2026-12-26T09:12:00Z', try: { id: 1, state: 'passed', started_at: '2026-12-26T09:04:00Z', finished_at: '2026-12-26T09:12:00Z', detail: '14 tables were read back.' } };
const before = { version: '17', upgrade_to: '18' };
const after = { version: '18', image: 'postgres:18', undo_to: '17', undo_since: '2026-12-26T10:00:00Z', undo_notes: ['Everything written since 2026-12-26 is in the volume of version 18, which is kept, not in that of version 17.', 'The password of the app\'s user (and MySQL\'s root) in that volume is set to the stored one before it starts.', 'Everything else in it is as it was then: users removed since come back with the passwords they had, rights taken away since come back, and its own access rules and server settings (pg_hba.conf, ALTER SYSTEM) apply again.'] };

// The database's page with the database in a given state.
const database = (state, check, then) => async (p) => {
	await p.route('**/api/v1/actions/databases.list', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data.databases.find((d) => d.service === 'shop/db'), state);
		await r.fulfill({ response: res, json: body });
	});
	if (check) await answer(p, 'databases.upgrade_check', check);
	await p.reload();
	await p.getByRole('heading', { name: 'Version' }).waitFor();
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	if (check) {
		await p.getByRole('button', { name: 'Check what an upgrade would do' }).click();
		await p.getByRole('heading', { name: /An upgrade is/ }).waitFor();
	}
	await p.evaluate(markCards);
	await then?.(p);
};
const tick = async (p) => {
	for (const box of await p.locator('[id^="up-loss-"]').all()) await box.check();
};
const oldVolume = async (p) => {
	await answer(p, 'volumes.list', { service: 'shop/db', target: true, volumes: [{ name: 'data', mount_path: '/var/lib/postgresql', database: 'postgres', mode: 'stop', schedule: '0 3 * * *', timezone: 'UTC', keep: 7, next_run: '2026-12-27T03:00:00Z', spares: [{ id: 3, state: 'kept', reason: 'upgrade', since: '2026-12-26T10:00:00Z', size_bytes: 524288000, size_at: '2026-12-26T10:00:00Z' }] }] });
	await p.reload();
	await p.getByTestId('spare').waitFor();
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await p.getByTestId('spare').scrollIntoViewIfNeeded();
};

export default [
	['database-upgrades-1-open', '/databases', null, win, 620, [(p) => p.getByRole('link', { name: 'Databases', exact: true }).first(), (p) => p.locator('main').getByRole('link', { name: 'shop/db' }).first()]],
	['database-upgrades-2-check', '/databases/shop/db', database(before), panel('Version'), undefined, [button('Check what an upgrade would do')]],
	['database-upgrades-3-blocked', '/databases/shop/db', database(before, checked({ losses: [], problems: ['there is no usable backup target: none is saved'] })), panel('Version'), undefined, [(p) => p.locator('ul.plain')]],
	['database-upgrades-4-try', '/databases/shop/db', database(before, checked(), tick), panel('Version'), undefined, [button('Try it (no downtime)'), (p) => p.locator('fieldset').filter({ hasText: 'These will not come along' })]],
	['database-upgrades-5-upgrade', '/databases/shop/db', database(before, checked(passed), tick), panel('Version'), undefined, [(p) => p.getByText('A try of version 18 passed on'), button('Upgrade to version 18')]],
	['database-upgrades-6-confirm', '/databases/shop/db', database(before, checked(passed), async (p) => {
		await tick(p);
		await p.getByRole('button', { name: 'Upgrade to version 18' }).click();
		await p.getByRole('dialog').getByRole('textbox').fill('shop/db');
	}), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('textbox'), inDialog('Upgrade to version 18')]],
	['database-upgrades-7-running', '/databases/shop/db', database({ ...before, upgrade: { kind: 'upgrade', state: 'running', version: '18', deploy: 2 } }), panel('Version'), undefined, [(p) => p.getByRole('link', { name: 'Follow deploy #2' })]],
	['database-upgrades-8-back', '/databases/shop/db', database(after), panel('Version'), undefined, [button('Go to version 17')]],
	['database-upgrades-9-back-confirm', '/databases/shop/db', database(after, null, async (p) => {
		await p.getByRole('button', { name: 'Go to version 17' }).click();
		await p.getByRole('dialog').getByRole('textbox').fill('shop/db');
	}), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('textbox'), inDialog('Go to version 17')]],
	['database-upgrades-10-delete', '/services/shop/db?section=storage', oldVolume, (p) => [p.getByTestId('volume')], undefined, [(p) => p.getByTestId('spare').getByRole('button', { name: /^Delete/ })]],
];
