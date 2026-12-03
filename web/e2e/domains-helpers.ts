import type { Page } from '@playwright/test';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

/** A domain as domains.list shows it (the fields the UI reads), with the state's copy. */
export type FakeDomain = Record<string, unknown> & { name: string; state: string };
export const msg = (code: string, heading: string, happened: string, todo: string) => ({ code, heading, happened, todo });
export const dom = (o: FakeDomain): Record<string, unknown> => ({ service: 'shop/api', source: 'automatic', ...o });

/** Fakes one action's answer (the UI is what is under test; the server's own answers are tested in Go). */
export async function mockAction(page: Page, name: string, data: unknown, status = 200, count?: { n: number }) {
	await page.route(`**/api/v1/actions/${name}`, (r) => {
		if (count) count.n++;
		if (status === 200) return r.fulfill({ status, contentType: 'application/json', body: JSON.stringify({ data }) });
		return r.fulfill({ status, contentType: 'application/json', body: JSON.stringify(data) });
	});
}
export const mockDomains = (page: Page, domains: FakeDomain[], extra: Record<string, unknown> = {}, count?: { n: number }) =>
	mockAction(page, 'domains.list', { domains: domains.map(dom), ...extra }, 200, count);
export const refusal = (code: string, message: string) => ({ error: { code, message, request_id: 'r' } });

export const PANEL_IDLE = { applied: true, trusted: false, trusted_for_redirects: false, keep_ip: false, keep_ip_source: 'none', dropped_events: 0 };

/** A throwaway ECDSA certificate and key for `name` (openssl), as PEM text. The key is a test value only. */
export function makeCert(name: string, days = 90, extra: string[] = []): { chain: string; key: string } {
	const dir = mkdtempSync(join(tmpdir(), 'sdcert-'));
	try {
		const r = spawnSync('openssl', ['req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:P-256', '-nodes', '-subj', `/CN=${name}`, '-addext', `subjectAltName=DNS:${name}`, '-addext', 'extendedKeyUsage=serverAuth', '-addext', 'basicConstraints=critical,CA:FALSE', '-days', String(days), '-keyout', join(dir, 'k.pem'), '-out', join(dir, 'c.pem'), ...extra], { encoding: 'utf8' });
		if (r.status !== 0) throw new Error('openssl: ' + r.stderr);
		return { chain: readFileSync(join(dir, 'c.pem'), 'utf8'), key: readFileSync(join(dir, 'k.pem'), 'utf8') };
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
}
