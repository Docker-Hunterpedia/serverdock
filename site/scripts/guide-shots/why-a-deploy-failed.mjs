import { panel, press, memoryWarning, win, dialog, button, inDialog } from './_helpers.mjs';

const DEPLOY = '/services/monitoring/grafana/deploys/3';
// The status bar stays at the bottom of the window and would lie over a long page.
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const ready = async (p) => {
	await noBar(p);
	await p.getByTestId('why-fix').waitFor();
};
const raising = async (p) => {
	await ready(p);
	await p.getByTestId('why-fix').click();
	await p.getByRole('dialog').waitFor();
};
// The demo's one failed deploy ran out of memory. A download that stopped is shown for this picture only.
const stalled = async (p) => {
	await p.route('**/api/v1/actions/deploys.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data.deploy, { reason_code: 'pull_stalled', stage: 'pull', reason: 'the download of the image stopped moving' });
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('button', { name: 'Deploy again' }).waitFor();
};
const card = panel('Why it failed');

export default [
	['why-a-deploy-failed-1-home', '/', null, win, 560, [(p) => p.locator('main').getByRole('link', { name: 'monitoring/grafana' }).first()]],
	['why-a-deploy-failed-2-card', DEPLOY, ready, card, undefined, [(p) => p.getByTestId('why-sentence'), (p) => p.getByTestId('why-fix')]],
	['why-a-deploy-failed-3-confirm', DEPLOY, raising, dialog, undefined, [inDialog(/Raise the limit to/)]],
	['why-a-deploy-failed-4-link', DEPLOY, ready, card, undefined, [(p) => p.getByRole('link', { name: 'Go to its last output' })]],
	['why-a-deploy-failed-5-output', DEPLOY, ready, panel('Container log (last 40 lines)'), undefined, [button('Show full log')]],
	['why-a-deploy-failed-6-ai', DEPLOY, async (p) => (await ready(p), await press('Ask your AI')(p)), card, undefined, [button('Ask your AI'), (p) => p.getByTestId('why-question')]],
	['why-a-deploy-failed-7-again', DEPLOY, stalled, card, undefined, [button('Deploy again')]],
	['why-a-deploy-failed-memory', '/services/shop/web/settings?part=resources', async (p) => (await noBar(p), await memoryWarning(p)), panel('Resources'), undefined, [(p) => p.getByLabel('Memory limit (MB)'), (p) => p.getByText('With this limit it may be stopped').first()]],
];
