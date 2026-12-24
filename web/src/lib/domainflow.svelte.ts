import type { RecordResultOut } from './dns';

// A message that one Domains page leaves for the next (a domain was added, a certificate was
// uploaded). The next page takes it once, says it in its one status region and clears it.
// Never anything from a form: no key, no certificate, no code.
export const domainNotice = $state<{ message?: string; records?: RecordResultOut }>({});
export function takeDomainNotice(): string {
	const m = domainNotice.message ?? '';
	delete domainNotice.message;
	return m;
}

/** This server's public addresses, learned from the last Check DNS in this tab (never stored). Reactive, so the hints update. */
export const serverAddrs = $state<{ list: string[] }>({ list: [] });
/** What a removal or a change did to the DNS records, for the next page to show (once). */
export function takeRecordResult(): RecordResultOut | undefined {
	const r = domainNotice.records;
	delete domainNotice.records;
	return r;
}
