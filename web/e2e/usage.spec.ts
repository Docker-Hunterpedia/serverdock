import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction } from './domains-helpers';
import { seedHistory } from './seed';

// Plan 0011 (M8): the Usage card on a service's page. The figures come from metrics.service; the
// collector itself is tested in Go (internal/metrics) with cgroup fixtures for both drivers.
test.use({ storageState: { cookies: [], origins: [] } });

const pt = (i: number, cpu: number | null, mem: number | null) => ({ t: new Date(Date.UTC(2026, 11, 10, 10, i)).toISOString(), cpu_pct: cpu, mem_bytes: mem });

test('figures as text, unknown never as 0, the period switch, no polling', async ({ page, server, admin }) => {
	seedHistory(server);
	await signIn(page, server, admin);
	const seen: string[] = [];
	await page.route('**/api/v1/actions/metrics.service', (r) => {
		const range = (r.request().postDataJSON() as { range: string }).range;
		seen.push(range);
		const data =
			range === '24h'
				? { service: 'shop/api', range, step_s: 60, collected: true, points: [], note: 'No samples yet: the service has not run in this period, or ServerDock started less than 15 seconds ago.' }
				: { service: 'shop/api', range, step_s: 15, collected: true, points: [pt(0, 2.5, 50 << 20), pt(1, null, null), pt(2, 7.5, 70 << 20)], latest: pt(2, null, 70 << 20), mem_limit_bytes: 256 << 20 };
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data }) });
	});
	await page.goto(`${server.baseURL}/services/shop/api`);
	const card = page.getByTestId('usage-card');
	await expect(card.getByRole('heading', { level: 2, name: 'Usage' })).toBeVisible();
	await expect(card.getByText('lowest 2.5 %, average 5.0 %, highest 7.5 %')).toBeVisible();
	await expect(card.getByRole('button', { name: 'Last hour' })).toHaveAttribute('aria-pressed', 'true');
	await expectNoAxeViolations(page, 'service page with usage');
	// large text on the narrowest phone: the charts and their words stay inside the page
	await page.setViewportSize({ width: 320, height: 568 });
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
	await page.evaluate(() => (document.documentElement.style.fontSize = ''));
	await page.setViewportSize({ width: 1280, height: 800 });
	await card.getByRole('button', { name: 'Last 24 hours' }).click();
	await expect(card.getByText('No samples yet')).toBeVisible();
	await expect(card.getByRole('button', { name: 'Last 24 hours' })).toHaveAttribute('aria-pressed', 'true');
	await expect(card.getByRole('button', { name: 'Last 24 hours' })).toHaveText('●Last 24 hours');
	await expect(card.getByTestId('usage-status')).toHaveText(/^Usage updated for last/);
	const n = seen.length;
	await page.waitForTimeout(16_000);
	expect(seen.length, 'the card does not poll').toBe(n);
});

test('a failed read says unknown', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	seedHistory(server);
	await signIn(page, server, admin);
	await mockAction(page, 'metrics.service', { error: { code: 'unavailable', message: 'The collector is not running.', request_id: 'r' } }, 503);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await expect(page.getByTestId('usage-card').getByText('Usage unknown: The collector is not running.')).toBeVisible();
});
