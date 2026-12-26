import { spawnSync } from 'node:child_process';
import { callAction, expect, expectNoAxeViolations, letTheAccountAge, signIn, test, waitForDeploy } from './fixtures';
import { DOCKER_SOCKET, TEST_APP_IMAGE, startServer, uniqueProject } from './server';

// Plan 0038, track F, with real containers: a promoted version runs the exact image of the other service with the
// target's own variables, and a cloned project deploys on its own, with an empty volume.
test.use({ storageState: { cookies: [], origins: [] } });

const docker = (...args: string[]) => spawnSync('docker', ['-H', `unix://${DOCKER_SOCKET}`, ...args], { encoding: 'utf8' }).stdout.trim();

test('Promote a version, then clone the project and deploy the copy', async ({ page, allow5xx }) => {
	test.setTimeout(420_000);
	allow5xx();
	const server = await startServer({ dockerSocket: DOCKER_SOCKET, allowLoopbackRegistry: true });
	const shop = uniqueProject();
	const staging = `${shop}-s`;
	const copy = `${shop}-c`;
	try {
		const admin = await server.firstRun();
		await letTheAccountAge();
		await signIn(page, server, admin);
		const create = (project: string, mode: string) =>
			callAction(page, server, 'services.create', { project, name: 'web', image_ref: TEST_APP_IMAGE, container_port: 8080, deploy: true, drain_s: 10, stop_grace_s: 2, env: [{ name: 'MODE', value: mode }] });
		await create(staging, 'staging');
		await create(shop, 'production');
		await waitForDeploy(server, `${staging}/web`, 1);
		await waitForDeploy(server, `${shop}/web`, 1);
		const container = (project: string) => {
			const [svc] = server.query<{ id: number }>('SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?', project);
			return docker('ps', '-q', '--filter', `label=serverdock.instance=${server.installId()}`, '--filter', `label=serverdock.service=${svc.id}`);
		};
		const inside = (project: string, cmd: string) => docker('exec', container(project), 'sh', '-c', cmd);
		const image = (project: string) => docker('inspect', '-f', '{{.Image}}', container(project));

		await page.goto(`${server.baseURL}/services/${staging}/web/deploys`);
		const card = page.getByRole('region', { name: 'Promote this version' });
		await card.getByLabel('Promote to').selectOption(`${shop}/web`);
		await card.getByRole('button', { name: 'Promote…' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Promote' }).click();
		await card.getByRole('link', { name: `Follow deploy #2 of ${shop}/web` }).click();
		await waitForDeploy(server, `${shop}/web`, 2);
		expect(image(shop)).toBe(image(staging));
		expect(inside(shop, 'echo $MODE')).toBe('production');

		// The original gets a volume with data; the copy's is another, empty one.
		await callAction(page, server, 'services.set_volumes', { service: `${shop}/web`, volumes: [{ kind: 'volume', name: 'data', target: '/data' }] });
		await callAction(page, server, 'services.redeploy', { service: `${shop}/web` });
		await waitForDeploy(server, `${shop}/web`, 3);
		inside(shop, 'echo original > /data/f');
		await page.goto(`${server.baseURL}/services/clone?project=${shop}`);
		await page.getByLabel('Name of the new project').fill(copy);
		await page.getByRole('button', { name: 'Clone…' }).click();
		await expect(page.getByRole('heading', { name: `${copy} was created` })).toBeVisible();
		await expect(page.locator('main')).toContainText('volume data starts empty');
		await expectNoAxeViolations(page, 'the result of the clone');
		expect(container(copy)).toBe(''); // nothing runs until it is deployed
		await callAction(page, server, 'services.deploy', { service: `${copy}/web` });
		await waitForDeploy(server, `${copy}/web`, 1);
		expect(inside(copy, 'echo $MODE; ls /data')).toBe('production');
		expect(inside(shop, 'cat /data/f')).toBe('original');
	} finally {
		await server.stop();
	}
});
