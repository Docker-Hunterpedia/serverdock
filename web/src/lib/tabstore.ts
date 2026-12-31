// What a tab keeps across a sign-out or a reload (sessionStorage). A browser that blocks storage throws on every use:
// the note is then not kept, and nothing else breaks.
export function tabGet(key: string): string | null {
	try {
		return sessionStorage.getItem(key);
	} catch {
		return null;
	}
}
export function tabSet(key: string, value: string) {
	try {
		sessionStorage.setItem(key, value);
	} catch {
		// Not kept.
	}
}
export function tabRemove(key: string) {
	try {
		sessionStorage.removeItem(key);
	} catch {
		// There was nothing to remove.
	}
}
