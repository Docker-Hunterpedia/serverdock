// What the pages say about shared variables (plan 0051). Free of the app's imports, so node can test it
// (scripts/sharedvars.test.mjs).

/** The names a refused environment copy asks to accept: the server lists them between ": " and ";". */
export function acceptNames(message: string): string[] {
	const found = /through these project variables: ([A-Za-z0-9_, ]+); name them in accept_shared/.exec(message);
	return found ? found[1].split(', ').filter(Boolean) : [];
}

type Sets = { scopes?: { scope: string; variables?: { name: string }[] | null }[] | null };

const many = (n: number) => `${n} shared ${n === 1 ? 'variable' : 'variables'}`;

/** What a delete of a project row's last service adds: its variables go with it, or stay. `environment` says the row is one. */
export function lastServiceLines(sets: Sets | undefined, environment: boolean): string[] {
	const count = (scope: string) => sets?.scopes?.find((s) => s.scope === scope)?.variables?.length ?? 0;
	const own = count('environment');
	const project = environment ? 0 : count('project');
	if (environment) return own ? [`The environment goes with its last service, and its ${many(own)} with it.`] : [];
	return own + project
		? [`The project has ${many(own + project)}. They go with its last service, unless it has environments and a deploy used them: then the project stays, empty.`]
		: [];
}
