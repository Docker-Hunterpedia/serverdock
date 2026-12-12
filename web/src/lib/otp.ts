// The one-time code of the sign-in and setup screens (plan 0025 D8): a plain module so a node test can load it.

/** What a person typed or pasted, as the code: spaces and anything else that is not a digit are dropped, at most 6 digits. */
export function normaliseCode(s: string): string {
	return s.replace(/\D/g, '').slice(0, 6);
}
