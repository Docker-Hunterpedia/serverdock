import { main, win, panel, dialog, button, inDialog } from './_helpers.mjs';

const menu = (p) => p.getByRole('link', { name: 'Projects', exact: true }).first();
const shop = (p) => p.locator('[data-project="shop"]');
const switcher = (name) => (p) => p.getByRole('navigation', { name: 'Where you are' }).getByRole('button', { name: new RegExp(`Environment ${name}`) });
const inSwitcher = (name) => (p) => p.getByTestId('env-switcher').getByRole('link', { name });
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });

const LIVE = { web: ['ghcr.io/example/shop-web:2.5.0', 4], api: ['ghcr.io/example/shop-api:1.9.0', 3] };
const DIFF = { from: 'shop-staging', to: 'shop', services_only_in_from: [], services_only_in_to: ['worker', 'db'], services: [{ name: 'web', variables_only_in_from: ['FEATURE_NEW_CHECKOUT'], variables_only_in_to: ['SESSION_KEY'] }] };

// The project shop with a staging environment beside production. The demo has only production, so every answer
// about the two is changed here, for one picture; what would change something is answered here too.
const staging = (then, { promote, reload = true, alone = false } = {}) => async (p) => {
	await p.route('**/api/v1/actions/*', async (r) => {
		const name = r.request().url().split('/actions/')[1];
		if (name === 'services.promote') return promote === 'other'
			? r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'other_image', message: 'the live version of shop-staging/web is from another image repository than shop/web: promoting it may replace the program. It would be deploy #4 of shop-staging/web (ghcr.io/example/shop-web:2.5.0). Send ack_other_image with deploy 4 to go on' } }) })
			: r.fulfill(json({ service: 'shop/web', deploy: 19 }));
		if (name === 'environments.diff') return r.fulfill(json(DIFF));
		const sent = r.request().postData() ?? '{}';
		const asked = JSON.parse(sent);
		const res = await r.fetch({ postData: sent.replaceAll('shop-staging', 'shop') });
		const body = await res.json().catch(() => undefined);
		if (!body) return r.fulfill({ response: res });
		const d = body.data;
		const isStaging = String(asked.project ?? asked.service ?? '').startsWith('shop-staging');
		if (d && name === 'environments.get') {
			d.project = 'shop';
			const production = d.environments[0];
			production.project = 'shop';
			production.services.forEach((s, i) => (s.deploy = s.name === 'web' ? 18 : i + 3));
			d.environments = [production, { project: 'shop-staging', environment: 'staging', server: 'local', services: Object.entries(LIVE).map(([n, [image, deploy]]) => ({ name: n, image, deploy, state: 'running' })) }];
			if (alone) d.environments.length = 1;
		}
		if (d && name === 'projects.list') {
			d.projects.find((x) => x.name === 'shop').environment = 'production';
			d.projects.push({ name: 'shop-staging', environment: 'staging', environment_of: 'shop', created_at: '2026-12-20T10:00:00Z', services: 2 });
		}
		if (d && name === 'services.list') {
			for (const s of d.services) if (s.project === 'shop') s.environment = 'production';
			d.services.push(...d.services.filter((s) => s.project === 'shop' && LIVE[s.name]).map((s) => ({ ...s, project: 'shop-staging', service: `shop-staging/${s.name}`, image_ref: LIVE[s.name][0], environment: 'staging', environment_of: 'shop', domains: [] })));
		}
		if (d && name === 'services.get') {
			d.environment = 'production';
			if (isStaging) Object.assign(d, { project: 'shop-staging', service: `shop-staging/${d.name}`, environment: 'staging', environment_of: 'shop', image_ref: LIVE[d.name][0], active_deploy: LIVE[d.name][1], domains: [] });
		}
		if (d && name === 'deploys.list' && isStaging) {
			const [image, number] = LIVE[asked.service.split('/')[1]];
			d.service = asked.service;
			d.deploys = [{ ...d.deploys[0], number, image_ref: image, status: 'succeeded', active: true, was_live: true }];
		}
		await r.fulfill({ response: res, json: body });
	});
	if (reload) await p.reload();
	await p.waitForLoadState('networkidle');
	await then?.(p);
};
// The demo's API stops when it is asked about a service it does not have. A picture of one therefore starts on
// shop/web, and goes there only when the answers are in place.
const goTo = (path, then) => async (p) => {
	await p.goto(new URL(path, p.url()).href, { waitUntil: 'networkidle' });
	await then?.(p);
};
const openSwitcher = (name) => async (p) => {
	await switcher(name)(p).click();
	await p.getByTestId('env-switcher').getByRole('link').first().waitFor();
};

const fill = async (p) => {
	await p.getByRole('button', { name: 'staging', exact: true }).click();
};
const created = async (p) => {
	await p.route('**/api/v1/actions/environments.create', (r) => r.fulfill(json({ project: 'shop-staging', environment: 'staging', environment_of: 'shop', services: ['shop-staging/web', 'shop-staging/api', 'shop-staging/db'], notes: [{ service: 'shop-staging/web', text: 'secret variable SESSION_KEY is left out' }, { service: 'shop-staging/db', text: 'POSTGRES_PASSWORD has a new password' }] })));
	await fill(p);
	await p.getByRole('button', { name: 'Add environment…' }).click();
	await p.getByRole('heading', { name: 'shop-staging was created' }).waitFor();
};
const promoteWeb = (p) => p.getByRole('button', { name: /Promote to production… shop-staging\/web/ });
const asked = async (p) => {
	await promoteWeb(p).click();
	await p.getByRole('dialog').waitFor();
};
const replace = async (p) => {
	await asked(p);
	await p.getByRole('dialog').getByRole('button', { name: 'Promote', exact: true }).click();
	await p.getByRole('dialog').getByRole('button', { name: 'Replace and deploy' }).waitFor();
};
const promoted = async (p) => {
	await asked(p);
	await p.getByRole('dialog').getByRole('button', { name: 'Promote', exact: true }).click();
	await p.getByTestId('promoted').waitFor();
};
const compared = async (p) => {
	await p.getByRole('button', { name: 'Compare', exact: true }).click();
	await p.getByTestId('diff').waitFor();
};
const deleting = async (p) => {
	await p.getByRole('button', { name: /Delete this environment/ }).click();
	await p.getByRole('dialog').getByLabel('Type shop-staging to confirm').fill('shop-staging');
};
const setBy = async (p) => {
	await p.getByText(/^Set by ServerDock/).click();
};
const PAGE = '/services/environments?project=shop';
const card = (name) => (p) => panel(name)(p);

export default [
	['environments-1-open', '/projects', null, win, 975, [menu, shop]],
	['environments-2-switcher', '/projects/shop', staging(openSwitcher('production')), win, 470, [switcher('production'), inSwitcher('Compare and promote')]],
	['environments-3-add', PAGE, staging(undefined, { alone: true }), main, 480, [(p) => p.getByRole('link', { name: 'Add an environment…' })]],
	['environments-4-form', '/services/clone?project=shop&as=environment', fill, card('New environment'), undefined, [(p) => p.getByLabel('Name of the environment'), (p) => p.getByRole('group', { name: 'Secret variables and files' }), button('Add environment…')]],
	['environments-5-created', '/services/clone?project=shop&as=environment', created, card('shop-staging was created'), undefined, [(p) => p.getByRole('link', { name: 'See the environments' })]],
	['environments-6-choose', '/projects/shop', staging(openSwitcher('production')), win, 470, [inSwitcher(/^staging/)]],
	['environments-7-sd-env', '/services/shop/web/environment', staging(goTo('/services/shop-staging/web/environment', setBy), { reload: false }), (p) => [p.locator('#env-ctx')], 235, [(p) => p.locator('#env-ctx').getByText('SD_ENV', { exact: true }).first()]],
	['environments-8-side', PAGE, staging(), card('What runs where'), undefined, [promoteWeb]],
	['environments-9-compare', PAGE, staging(compared), card('Compare variables and files'), undefined, [button('Compare'), (p) => p.getByTestId('diff')]],
	['environments-10-confirm', PAGE, staging(asked), dialog, undefined, [inDialog('Promote')]],
	['environments-11-queued', PAGE, staging(promoted), main, 380, [(p) => p.getByRole('link', { name: 'Follow deploy #19 of shop/web' })]],
	['environments-12-deploys', '/services/shop/web/deploys', staging(goTo('/services/shop-staging/web/deploys'), { reload: false }), card('Promote this version'), undefined, [(p) => p.getByLabel('Promote to'), button('Promote…')]],
	['environments-13-replace', PAGE, staging(replace, { promote: 'other' }), dialog, undefined, [inDialog('Replace and deploy')]],
	['environments-14-adopt', PAGE, async (p) => (await p.getByLabel('Project', { exact: true }).selectOption('blog'), await p.getByLabel('Name of the environment').fill('staging')), card('Use an existing project as an environment'), undefined, [(p) => p.getByLabel('Project', { exact: true }), (p) => p.getByLabel('Name of the environment'), button('Use as environment…')]],
	['environments-15-delete', PAGE, staging(), card('Delete an environment'), undefined, [button(/Delete this environment/)]],
	['environments-16-delete-confirm', PAGE, staging(deleting), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Type shop-staging to confirm')]],
];
