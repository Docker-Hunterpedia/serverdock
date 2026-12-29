import { expect, expectNoAxeViolations, signIn, test } from './fixtures';

// Plan 0043, E: IPv6 for apps is shown on the server's page, with the reason when it was refused. It has no switch.
test.use({ storageState: { cookies: [], origins: [] } });

test('the server page says whether apps have IPv6, and why not', async ({ page, server, admin, allow5xx }) => {
	allow5xx(); // what can be freed is asked of Docker, which this server does not have
	let ipv6: object | undefined;
	await page.route('**/api/v1/actions/servers.get', async (route) => {
		const res = await route.fetch();
		const body = (await res.json()) as { data: { app_ipv6?: object } };
		body.data.app_ipv6 = ipv6;
		await route.fulfill({ response: res, json: body });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/servers/local`);
	const card = page.getByTestId('server-status');
	const value = card.locator('dt:text-is("IPv6 for apps") + dd');
	await expect(value).toContainText('Not reported as on');
	await expect(value).toContainText('Visitors need none of it.');
	await expect(value.getByRole('button')).toHaveCount(0);

	ipv6 = { on: false, reason: "Docker's firewall is switched off" };
	await page.reload();
	await expect(value).toContainText('Off, although it was asked for.');
	await expect(value).toContainText("Docker's firewall is switched off");

	ipv6 = { on: true, warning: 'a later check failed' };
	await page.reload();
	await expect(value).toContainText('On');
	await expect(value).toContainText('a later check failed');
	await expectNoAxeViolations(page, 'the server page with IPv6');
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
});
