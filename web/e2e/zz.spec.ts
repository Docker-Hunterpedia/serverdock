import { signIn, test } from './fixtures';
import { mockServices, serviceFixture } from './seed';
test.use({ storageState: { cookies: [], origins: [] } });
test('measure', async ({ page, server, admin }) => {
	test.setTimeout(120000);
	await signIn(page, server, admin);
	const out: string[] = [];
	await mockServices(page, [
		serviceFixture({ project: 'shop', name: 'web', state: 'running', public_port: 8080, active_deploy: 1 }),
		serviceFixture({ project: 'shop', name: 'worker', state: 'exited', container_port: null, image_ref: 'registry.example.com/shop/worker:2.4.1' })
	]);
	for (const css of ['', 'th[scope="row"]{min-inline-size:12ch}']) for (const w of [768, 800, 820, 834, 860, 900, 960, 1024]) {
		await page.setViewportSize({ width: w, height: 900 });
		await page.goto(`${server.baseURL}/services`);
		await page.waitForSelector('table:visible');
		if (css) await page.addStyleTag({ content: css });
		out.push(`${css ? '12ch' : 'head'}-`+`${w}:${await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)}`);
	}
	console.log('ZZMEAS ' + out.join(' '));
});
