import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { panel, dialog, win, main, button, inDialog } from './_helpers.mjs';

// The demo has no catalog: these pictures answer with the real one of the repository. Nothing reaches the demo.
const zip = fileURLToPath(new URL('../../../templates/community.zip', import.meta.url));
const unzip = (name) => execFileSync('unzip', ['-p', zip, name], { maxBuffer: 8 << 20 });

// The tested templates, as their template.toml has them. Check this list when templates/ changes.
const tested = [
	['actual', 'Actual', '1', '26.12.0-alpine', 'A budget you keep yourself', 'Productivity', true],
	['gitea', 'Gitea', '1', '1.27.1-rootless', 'Git repositories with issues and pull requests', 'Development', true],
	['listmonk', 'listmonk', '2', 'v6.2.0', 'Newsletters and mailing lists', 'Communication', false, 'postgres'],
	['ntfy', 'ntfy', '1', 'v2.39.0', 'Sends notifications to your phone and desktop', 'Communication', true],
	['umami', 'Umami', '2', '3.5.1', 'Website statistics without cookies', 'Analytics', false, 'postgres'],
	['uptime-kuma', 'Uptime Kuma', '1', '2.5.13', 'Checks that your sites answer, and tells you when they do not', 'Monitoring', false],
	['vaultwarden', 'Vaultwarden', '1', '1.38.0', 'A password manager for the Bitwarden apps', 'Security', true],
	['wordpress', 'WordPress', '1', '7.2.0-apache', 'Websites and blogs', 'Websites', false, 'mysql']
].map(([id, name, version, app_version, summary, category, https, engine]) => ({ id, name, version, app_version, summary, category, origin: 'serverdock', logo: true, needs: { https }, ...(engine ? { databases: [{ service: 'db', engine }] } : {}) }));

let list;
const catalog = () => {
	if (!list) {
		const community = JSON.parse(unzip('index.json')).templates.filter((e) => !tested.some((t) => t.id === e.id));
		list = [...tested, ...community].sort((a, b) => (a.id < b.id ? -1 : 1));
	}
	return { templates: list, installed: [{ project: 'status', template: 'uptime-kuma', version: '1', account: 'unclaimed' }] };
};

const kuma = { ...tested[5], homepage: 'https://uptime.kuma.pet', source: 'https://github.com/louislam/uptime-kuma', licence: 'MIT', docs: ['https://github.com/louislam/uptime-kuma/blob/2.5.13/README.md'], web: { service: 'uptime-kuma', port: 3001 }, first_account: { kind: 'setup', note: "The first visitor makes the administrator's account." }, images: [{ service: 'uptime-kuma', image: 'ghcr.io/louislam/uptime-kuma:2.5.13' }], volumes: ['data'] };
const ghost = { id: 'ghost', name: 'Ghost', version: '1', app_version: '6-alpine', origin: 'community', logo: true, summary: 'Ghost is an open-source publishing platform for blogs, newsletters, and paid memberships.', category: 'Websites', homepage: 'https://ghost.org/', source: 'https://github.com/TryGhost/Ghost', docs: ['https://ghost.org/docs/'], web: { service: 'ghost', port: 2368 }, needs: { https: true }, first_account: { kind: 'setup', note: 'ServerDock has not checked this app: who can sign in first, and whether it starts with a default password, is not known. A site login stays in front of it until you say the account is yours. Open the app, make your account or change any default password, then press "The account is claimed"; only then remove the site login. An app that signs in with the same request header as the site login cannot be used behind it.' }, images: [{ service: 'db', image: 'mysql:8.0' }, { service: 'ghost', image: 'ghost:6-alpine' }], volumes: ['db', 'ghost'], generated: ['DATABASE_CONNECTION_PASSWORD'] };

const status = (account, over) => ({ project: 'status', template: 'uptime-kuma', name: 'Uptime Kuma', account, installed: '1', available: '1', databases: [], missing: [], web: 'status/uptime-kuma', note: "The first visitor makes the administrator's account.", states: [{ service: 'status/uptime-kuma', deploy: 'live', live: true, domain: 'status.example.com', login: 'owner' }], ...over });
const check = { project: 'status', template: 'uptime-kuma', account: 'claimed', installed: '1', available: '2', ok: true, digest: 'd'.repeat(64), databases: [], env_files: [], missing: [], new_images: [], notes: [], ports: [], problems: [], states: [], services: [{ service: 'status/uptime-kuma', exists: true, image: 'ghcr.io/louislam/uptime-kuma:2.5.14', changes: [{ setting: 'image', app: 'ghcr.io/louislam/uptime-kuma:2.5.13', file: 'ghcr.io/louislam/uptime-kuma:2.5.14', kind: 'change' }] }] };

const json = (data) => (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data }) });
const answers = (routes, then) => async (p) => {
	await p.route('**/api/v1/templates/*/logo', (r) => r.fulfill({ contentType: 'image/webp', body: unzip(`${new URL(r.request().url()).pathname.split('/').at(-2)}/logo.webp`) }));
	await p.route('**/api/v1/actions/templates.list', json(catalog()));
	for (const [name, d] of Object.entries(routes)) await p.route(`**/api/v1/actions/${name}`, json(d));
	await p.reload({ waitUntil: 'networkidle' });
	await then?.(p);
};
const zones = { zones: [{ zone: 'example.com', state: 'ok' }], address: { ipv4: '203.0.113.10' } };
const filled = (extra) => async (p) => {
	await p.getByLabel("New project's name").fill('status');
	await p.getByRole('textbox', { name: /^Domain/ }).fill('status.example.com');
	await p.getByRole('button', { name: 'Generate a password' }).click();
	await extra?.(p);
};
const install = (then) => answers({ 'templates.get': kuma, 'dns.zones_list': zones }, filled(then));
const label = (name) => (p) => p.getByLabel(name, { exact: true });
const card = (title) => (p) => [p.getByRole('heading', { name: title, exact: true }).locator('xpath=ancestor-or-self::*[@data-card][1]')];

export default [
	['templates-1-menu', '/templates', answers({}), win, 760, [(p) => p.getByRole('link', { name: 'Templates', exact: true }).first(), (p) => p.getByRole('searchbox')]],
	['templates-2-search', '/templates', answers({}, (p) => p.getByRole('searchbox').fill('uptime')), main, 620, [(p) => p.getByRole('searchbox'), (p) => p.getByRole('link', { name: 'Uptime Kuma' }).locator('xpath=ancestor::li[1]')]],
	['templates-3-project', '/templates/uptime-kuma', install(), card('Your new project'), 275, [label("New project's name"), (p) => p.getByRole('textbox', { name: /^Domain/ })]],
	['templates-4-login', '/templates/uptime-kuma', install(), (p) => [p.getByRole('group', { name: 'Site login in front of the app' })], undefined, [button('Generate a password'), button('Copy the password')]],
	['templates-5-install', '/templates/uptime-kuma', install(), (p) => [p.getByRole('checkbox', { name: /Create the DNS record/ }).locator('xpath=ancestor::label[1]'), p.getByRole('button', { name: 'Install Uptime Kuma' }), p.locator('#t-create-h')], undefined, [(p) => p.getByRole('checkbox', { name: /Create the DNS record/ }), (p) => p.getByRole('checkbox', { name: 'Deploy now' }), button('Install Uptime Kuma')]],
	['templates-6-claim', '/templates/installed/status', answers({ 'templates.status': status('unclaimed') }), main, 620, [button('The account is claimed')]],
	['templates-7-confirm', '/templates/installed/status', answers({ 'templates.status': status('unclaimed') }, (p) => p.getByRole('button', { name: 'The account is claimed' }).click()), dialog, undefined, [inDialog('Claim status')]],
	['templates-8-claimed', '/templates/installed/status', answers({ 'templates.status': status('claimed') }), main, 620, [(p) => p.getByText(/^Claimed\./)]],
	['templates-update-1', '/templates/installed/status', answers({ 'templates.status': status('claimed', { available: '2' }) }), card('Update'), undefined, [button('Check for changes')]],
	['templates-update-2', '/templates/installed/status', answers({ 'templates.status': status('claimed', { available: '2' }), 'templates.update_check': check }, async (p) => {
		await p.getByRole('button', { name: 'Check for changes' }).click();
		await p.getByRole('heading', { name: 'What the update changes' }).waitFor();
	}), card('Update'), undefined, [button('Update')]],
	['templates-community', '/templates/ghost', answers({ 'templates.get': ghost }), card('The first account'), undefined]
];
