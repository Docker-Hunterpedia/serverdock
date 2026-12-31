// The demo's firewall shows the screens of a change: waiting with Keep, kept, taken back.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { SERVER_READS } from './demo-server.mjs';

const read = () => SERVER_READS['host.firewall']();
const set = (body) => SERVER_READS['host.firewall_set'](body);

test('the demo firewall is turned off, then on with Keep, and taken back', () => {
	set({ on: false, ssh: 'everybody', addresses: [], keep: [] });
	assert.equal(read().state, 'off');
	set({ on: true, ssh: 'everybody', addresses: [], keep: [] });
	assert.equal(read().state, 'waiting');
	assert.ok(read().can_keep && read().seconds_left > 0);
	assert.equal(read().ports.find((p) => p.port === 6379).reach, 'closed');
	SERVER_READS['host.firewall_back']();
	assert.equal(read().state, 'off');
	set({ on: true, ssh: 'these', addresses: ['198.51.100.7'], keep: ['tcp/6379'] });
	SERVER_READS['host.firewall_keep']();
	assert.equal(read().state, 'on');
	assert.equal(read().ports.find((p) => p.port === 22).reach, 'limited');
	assert.equal(read().ports.find((p) => p.port === 6379).reach, 'open');
});

test('with DEMO_UFW=1 the demo has ufw on until the takeover is kept', async () => {
	process.env.DEMO_UFW = '1';
	const { SERVER_READS: demo } = await import('./demo-server.mjs?ufw');
	const state = () => demo['host.firewall']();
	assert.ok(state().ufw && state().state === 'off');
	demo['host.firewall_set']({ on: true, ssh: 'everybody', addresses: [], keep: [], replace_ufw: true });
	demo['host.firewall_back']();
	assert.ok(state().ufw);
	demo['host.firewall_set']({ on: true, ssh: 'everybody', addresses: [], keep: [], replace_ufw: true });
	demo['host.firewall_keep']();
	assert.ok(!state().ufw && state().state === 'on');
	delete process.env.DEMO_UFW;
});
