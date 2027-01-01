import { panel, win, dialog, button, inDialog } from './_helpers.mjs';

const JOBS = '/services/shop/web/jobs';
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
// The status bar stays at the bottom of the window and would lie over a long page.
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const field = (p) => p.locator('#dc-before');
const top = (p) => [p.locator('main')];

// The save is answered here, so nothing reaches the demo.
const saved = async (p) => {
	await p.route('**/api/v1/actions/services.set_deploy_commands', async (r) => {
		const res = await r.fetch({ url: r.request().url().replace('set_deploy_commands', 'get'), postData: JSON.stringify({ service: 'shop/web' }) });
		const body = await res.json();
		await r.fulfill(json({ service: body.data }));
	});
	await p.getByRole('button', { name: 'Save commands' }).click();
	await p.getByText('Saved. The next deploy uses these commands.').first().waitFor();
	await p.evaluate(() => scrollTo(0, 0));
};
// A version with a migration after it: the demo's own say nothing, so that the warning is in this picture only.
const rollback = async (p) => {
	await p.route('**/api/v1/actions/deploys.list', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		const d = body.data.deploys.find((x) => x.number === 17);
		d.schema_ahead = 1;
		await r.fulfill({ response: res, json: body });
	});
	// Nor do they have variables or files: without these the question lists two warnings that are not about migrations.
	await p.route('**/api/v1/actions/services.env_get', (r) => r.fulfill(json({ version: 0, variables: [] })));
	await p.route('**/api/v1/actions/services.files_get', (r) => r.fulfill(json({ version: 0, files: [] })));
	await p.reload();
	await p.getByRole('button', { name: 'Roll back to #17' }).click();
	await p.getByRole('dialog').waitFor();
};

// The demo lists the command after the health check; ServerDock runs it before the new version starts.
const inOrder = async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/deploys.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		const stages = body.data.stages;
		const [before] = stages.splice(stages.findIndex((s) => s.stage === 'before_deploy'), 1);
		stages.splice(stages.findIndex((s) => s.stage === 'start'), 0, before);
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByText('Command before going live').first().waitFor();
};

export default [
	['migrations-1-open', '/projects/shop/grid', null, win, 900, [(p) => p.locator('main [data-service="web"]').first()]],
	['migrations-2-jobs', '/services/shop/web', null, win, 640, [(p) => p.getByRole('link', { name: 'Jobs', exact: true })]],
	['migrations-3-command', JOBS, noBar, panel('Before and after a deploy'), undefined, [field, (p) => p.locator('#dc-beforeS'), button('Save commands')]],
	['migrations-4-saved', JOBS, saved, top, 430, [(p) => p.getByText('Saved. The next deploy uses these commands.').first()]],
	['migrations-5-deploy', '/services/shop/web', null, top, 300, [(p) => p.getByRole('button', { name: 'Deploy', exact: true }).first()]],
	['migrations-6-details', '/services/shop/web/deploys', null, panel('Deploys'), 330, [(p) => p.getByRole('link', { name: 'Details of deploy #18' })]],
	['migrations-7-stage', '/services/shop/web/deploys/18', inOrder, top, 940, [(p) => p.getByText('Command before going live').first(), (p) => p.getByRole('button', { name: /Show output/ }).first()]],
	['migrations-8-once', JOBS, async (p) => (await noBar(p), await p.locator('#once-command').fill('npm run migrate'), await p.getByRole('button', { name: 'Run command' }).scrollIntoViewIfNeeded()), panel('Run a command once'), undefined, [(p) => p.locator('#once-command'), button('Run command')]],
	['migrations-9-rollback', '/services/shop/web/deploys', rollback, dialog, undefined, [(p) => p.locator('dialog[open] .warn').first(), inDialog('Roll back to #17')]],
];
