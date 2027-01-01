import { panel, dialog, button, win } from './_helpers.mjs';

// The demo has no alerts and cannot send: the answers are given here, for these pictures only.
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const PAGE = '/settings/notifications';
const CHANNEL = { name: 'team-chat', kind: 'telegram', enabled: true, has_secret: true, settings: { chat_id: '-100123' }, deploys: true, last_sent_at: '2026-12-26T01:00:00Z', updated_at: '2026-12-06T00:00:00Z' };
const alert = (kind, title, at, over = {}) => ({ kind, title, count: 1, first_at: at, last_at: at, last_sent_at: at, send_state: 'sent', sent_to: ['team-chat'], suppressed: 0, handled: false, needs_action: true, ...over });
const ALERTS = { alerts: [alert('deploy_failed', 'Deploy of monitoring/grafana failed', '2026-12-26T09:12:00Z'), alert('disk_low', 'Disk space is low on this server', '2026-12-25T22:00:00Z', { resolved_at: '2026-12-26T03:00:00Z' })] };

const at = (answers = {}, then) => async (p) => {
	const all = { 'notify.list': { channels: [CHANNEL] }, 'alerts.recent': ALERTS, ...answers };
	for (const [name, data] of Object.entries(all)) await p.route(`**/api/v1/actions/${name}`, (r) => r.fulfill(json(data)));
	await p.goto(new URL(PAGE, p.url()).href, { waitUntil: 'networkidle' });
	await p.locator('h1').first().waitFor();
	await p.waitForTimeout(500);
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await then?.(p);
};
const form = (fill) => async (p) => {
	await p.getByRole('button', { name: 'Add channel', exact: true }).click();
	const d = p.getByRole('dialog');
	await d.getByLabel('Telegram').check();
	await d.getByLabel('Name', { exact: true }).fill('ops');
	await d.getByLabel('Chat id').fill('-100123');
	await fill?.(d);
};
// One part of the long window: from one element of it to another.
const part = (...of) => (p) => of.map((f) => f(p.getByRole('dialog')));
const radio = (d) => d.getByRole('group', { name: 'Kind' });
const group = (name) => (d) => d.getByRole('group', { name });
const field = (label) => (d) => d.getByLabel(label, { exact: true });

export default [
	['notifications-1-open', '/', at(), win, 960, [(p) => p.locator('a[href="/settings/notifications"]').first()]],
	['notifications-2-add', '/', at(), panel('Channels'), undefined, [button('Add channel')]],
	['notifications-3-kind', '/', at({}, form()), part(radio, (d) => d.getByText('A short name for this channel, for example ops.')), undefined, [(p) => p.getByRole('dialog').locator('label', { hasText: 'Telegram' }), (p) => p.getByRole('dialog').getByLabel('Name', { exact: true })]],
	['notifications-4-details', '/', at({}, form()), part(field('Chat id'), (d) => d.getByText('From BotFather. Stored encrypted.')), undefined, [(p) => p.getByRole('dialog').getByLabel('Chat id'), (p) => p.getByRole('dialog').getByLabel('Bot token')]],
	['notifications-5-apps', '/', at({}, form((d) => d.getByRole('group', { name: 'Only for these projects' }).getByLabel('shop').check())), part(group('Only for these projects'), group('And for these apps')), undefined, [(p) => p.getByRole('dialog').getByRole('group', { name: 'Only for these projects' }).locator('label', { hasText: 'shop' })]],
	['notifications-6-save', '/', at({}, form()), part(group('Deploy messages'), (d) => d.getByRole('button', { name: 'Add channel', exact: true })), undefined, [(p) => p.getByRole('dialog').getByRole('button', { name: 'Add channel', exact: true })]],
	['notifications-7-test', '/', at(), panel('Channels'), undefined, [button(/^Send test/)]],
	['notifications-8-sent', '/', at({ 'notify.test': { name: 'team-chat', delivered: true } }, async (p) => {
		await p.getByRole('button', { name: /^Send test/ }).click();
		await p.getByText(/Test sent to team-chat/).first().waitFor();
	}), (p) => [p.getByText(/Test sent to team-chat/).first(), ...panel('Channels')(p)], undefined, [(p) => p.getByText(/Test sent to team-chat/).first()]],
	['notifications-9-recent', '/', at({}, (p) => p.waitForTimeout(2500)), panel('Recent alerts'), undefined, []],
	['notifications-edit', '/', at({}, (p) => p.getByRole('button', { name: /^Edit/ }).click()), part((d) => d.getByLabel('Name', { exact: true }), (d) => d.getByLabel('Chat id')), undefined, [(p) => p.getByRole('dialog').getByLabel(/Replace the saved/)]],
];
