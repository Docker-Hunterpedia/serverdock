// A message that one Domains page leaves for the next (a domain was added, a certificate was
// uploaded). The next page takes it once, says it in its one status region and clears it.
// Never anything from a form: no key, no certificate, no code.
export const domainNotice = $state<{ message?: string }>({});
export function takeDomainNotice(): string {
	const m = domainNotice.message ?? '';
	delete domainNotice.message;
	return m;
}
