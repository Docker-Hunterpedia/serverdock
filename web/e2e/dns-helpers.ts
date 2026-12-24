import AxeBuilder from '@axe-core/playwright';
import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, target } from './fixtures';

/** axe (with target-size and the enhanced contrast rule), no sideways scroll, and no small target. */
export async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	// With "more contrast" asked for, every text meets the enhanced ratio.
	await page.emulateMedia({ contrast: 'more' });
	const { violations } = await new AxeBuilder({ page }).withRules(['target-size', 'color-contrast-enhanced']).analyze();
	await page.emulateMedia({ contrast: null });
	expect(violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`), `target size and contrast on ${what}`).toEqual([]);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const small = await page.locator('main button:visible, main input:not([type=radio]):not([type=checkbox]):visible, dialog[open] button:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}

/** Text at twice the size: nothing may scroll sideways. */
export async function atDoubleText(page: Page, what: string) {
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	// Polled: a table swaps for cards a frame after it stops fitting.
	await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), { message: `200 % text on ${what}`, timeout: 3000 }).toBeLessThanOrEqual(0);
	await page.evaluate(() => (document.documentElement.style.fontSize = ''));
}

export const ZONE = { zone: 'example.com', state: 'ok', token_set: true, token_hint: 'ab12', ssl_mode: 'strict', checked_at: '2026-12-20T10:00:00Z', token_expires_at: '2027-03-01T00:00:00Z', records: 0, dns01_domains: [] as string[] };
export const zones = (o: Record<string, unknown> = {}) => ({ zones: [ZONE], address: { ipv4: '93.184.216.34' }, server_addresses: [], pending_deletions: [], ...o });
export const RECORD = { zone: 'example.com', type: 'A', name: 'gone.example.com', content: '93.184.216.34' };
