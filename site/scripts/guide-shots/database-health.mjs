import { answered, button, dialog, inDialog, link, main, panel, press, win } from './_helpers.mjs';

// The demo's database has slow queries on already: these pictures show it before that.
const OFF = (d) => {
	d.slow = { state: 'off', can_turn_on: true };
	delete d.reading.slow;
};

export default [
	['database-health-1-open', '/databases', null, win, 620, [link('Databases'), (p) => p.locator('main').getByRole('link', { name: 'shop/db' }).first()]],
	['database-health-2-health', '/databases/shop/db', null, win, 420, [link('Health')]],
	['database-health-page', '/databases/shop/db/health', null, main, 1048, [button('Read again')]],
	['database-health-found', '/databases/shop/db/health', null, panel('What we found')],
	['database-health-texts', '/databases/shop/db/health', async (p) => {
		await press('Show query texts')(p);
		await p.getByRole('columnheader', { name: 'Text' }).waitFor();
	}, panel('Slow queries'), undefined, [button('Show query texts')]],
	['database-health-reset', '/databases/shop/db/health', press(/Start again from zero/), dialog, undefined, [inDialog('Start again from zero')]],
	['database-health-turn-off', '/databases/shop/db/health', press(/Turn off slow queries/), dialog, undefined, [inDialog('Turn off')]],
	['database-health-turn-on', '/databases/shop/db/health', answered('databases.health', OFF), panel('Slow queries'), undefined, [button(/Turn on slow queries/)]],
	['database-health-turn-on-confirm', '/databases/shop/db/health', answered('databases.health', OFF, press(/Turn on slow queries/)), dialog, undefined, [inDialog('Turn on')]],
	['database-health-slow', '/databases/shop/db/health', null, panel('Slow queries'), undefined, [button('Show query texts'), button(/Turn off slow queries/)]]
];
