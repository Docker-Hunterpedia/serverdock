import { execFileSync } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { callAction, expect, letTheAccountAge, signIn, test } from './fixtures';
import { DOCKER_SOCKET, TEST_APP_IMAGE, startServer, uniqueProject } from './server';

// Plan 0055 S3, real Docker: a new version that needs more memory than the app's limit fails beside the live one, the
// button raises the limit and runs that new version, not the old live one.
test.use({ storageState: { cookies: [], origins: [] } });

const REPO = `${TEST_APP_IMAGE.split('/')[0]}/sd-whyfailed`;

/** Builds and pushes a tiny web app; `before` runs before it listens. */
function push(tag: string, before: string) {
	const dir = mkdtempSync(join(tmpdir(), 'sdwhy-'));
	try {
		writeFileSync(join(dir, 'start.sh'), `${before}\nexec httpd -f -p 8080 -h /tmp\n`);
		writeFileSync(join(dir, 'Dockerfile'), 'FROM busybox:1.37.0\nCOPY start.sh /start.sh\nCMD ["sh", "/start.sh"]\n');
		const image = `${REPO}:${tag}`;
		execFileSync('docker', ['build', '-q', '-t', image, dir], { stdio: 'ignore' });
		execFileSync('docker', ['push', '-q', image], { stdio: 'ignore' });
		return image;
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
}

test('out of memory: Raise the limit runs the version that failed', async ({ page, allow5xx }) => {
	test.setTimeout(300_000);
	allow5xx();
	const small = push('small', ':');
	// Holds about 90 MB while it starts: too much for 64 MB, enough room in 128 MB.
	const big = push('big', "x=$(head -c 45000000 /dev/zero | tr '\\0' a) || exit 137\nunset x");
	const server = await startServer({ dockerSocket: DOCKER_SOCKET, allowLoopbackRegistry: true });
	try {
		const admin = await server.firstRun();
		await letTheAccountAge();
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const project = uniqueProject();
		const service = `${project}/web`;
		type Get = { deploy: { status: string; image_ref: string; reason_code?: string; active: boolean }; config?: { memory_mb?: number } };
		const get = (number: number) => callAction<Get>(page, server, 'deploys.get', { service, number });
		const ends = (number: number) => expect.poll(async () => (await get(number)).deploy.status, { timeout: 180_000 }).toMatch(/succeeded|failed/);

		await callAction(page, server, 'services.create', { project, name: 'web', image_ref: small, container_port: 8080, deploy: true });
		await ends(1);
		await callAction(page, server, 'services.set_resources', { service, memory_mb: 64, no_new_privileges: false });
		await callAction(page, server, 'services.deploy', { service, image_ref: big });
		await ends(2);
		const failed = await get(2);
		expect([failed.deploy.status, failed.deploy.reason_code]).toEqual(['failed', 'oom']);

		await page.goto(`${server.baseURL}/services/${service}/deploys/2`);
		await expect(page.getByTestId('why-sentence')).toHaveText('The app stopped because it reached its 64 MB memory limit.');
		await page.getByTestId('why-fix').click();
		await expect(page.getByRole('dialog')).toContainText(`Deploys ${big} again.`);
		await page.getByRole('dialog').getByRole('button', { name: 'Raise the limit to 128 MB' }).click();
		await expect(page).toHaveURL(new RegExp(`/services/${service}/deploys/3$`));
		await expect(page.getByTestId('deploy-status')).toContainText('Live', { timeout: 180_000 });
		const now = await get(3);
		expect([now.deploy.image_ref, now.deploy.active, now.config?.memory_mb]).toEqual([big, true, 128]);
	} finally {
		await server.stop();
	}
});
