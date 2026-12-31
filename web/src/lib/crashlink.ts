// Where the output of a crash can be read (plan 0069, D7): a link is offered only where the lines can be.

type App = {
	project: string;
	name: string;
	/** A static site has no output. */
	static?: unknown;
	oom?: { live?: boolean; deploy?: number; logs_from?: string; logs_until?: string } | null;
};
export type OutputLink = { href: string; text: string };

const path = (s: App) => `/services/${encodeURIComponent(s.project)}/${encodeURIComponent(s.name)}`;

/** The app's Logs tab, where live output is first: ServerDock stores no time of an exit. */
export const openLink = (s: App): OutputLink | undefined => (s.static ? undefined : { href: `${path(s)}/logs`, text: 'Open its output' });

/** For a memory kill: the time around it in the live version, else the deploy it happened in. */
export function oomLink(s: App): OutputLink | undefined {
	if (!s.oom) return;
	const { logs_from: since, logs_until: until, live, deploy } = s.oom;
	if (!live) return deploy ? { href: `${path(s)}/deploys/${deploy}#log`, text: `See the output of deploy #${deploy}` } : undefined;
	if (s.static) return;
	if (!since || !until) return openLink(s);
	return { href: `${path(s)}/logs?${new URLSearchParams({ since, until })}#search`, text: 'See the output before it' };
}
