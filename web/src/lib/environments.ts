// Environments in the SPA (plan 0039, D): the pure parts, so node can test them (scripts/environments.test.mjs).
// An environment is a project: `environment` is its name and `environment_of` its production project.

export const PRODUCTION = 'production';

/** The rules of environments.create and .set for a new name. The server decides; this only answers sooner. */
export function environmentNameError(name: string): string {
	if (!/^[a-z]([a-z0-9-]{0,18}[a-z0-9])?$/.test(name)) return 'Use 1 to 20 lowercase letters, digits or -, starting with a letter and not ending in -.';
	if (name === PRODUCTION || name === 'preview' || /^pr-\d+$/.test(name)) return `${name} is a reserved name. Choose another, such as staging.`;
	return '';
}

export const projectNameError = (name: string) => (/^[a-z]([a-z0-9-]{0,28}[a-z0-9])?$/.test(name) ? '' : 'Use 1 to 30 lowercase letters, digits or -, starting with a letter and not ending in -.');

/** A preview of a pull request is a project too, but it has its own page: it is not offered as an environment. */
export const isPreview = (environment: string) => /^pr-[1-9][0-9]*$/.test(environment);

export type ProjectRef = { name: string; environment: string; environment_of: string; title?: string };

/** The projects that can become an environment of `of`: they stand alone and have no environments of their own. */
export function adoptable(projects: ProjectRef[], of: string): string[] {
	const parents = new Set(projects.map((p) => p.environment_of).filter(Boolean));
	return projects.filter((p) => !p.environment_of && p.name !== of && !parents.has(p.name)).map((p) => p.name);
}

export type DiffService = { name: string; variables_only_in_from: string[] | null; files_only_in_from: string[] | null };

const SHOWN = 10;
/** "A, B and 3 more": a dialog stays readable with a hundred names; Compare lists them all. */
function some(names: string[]): string {
	if (names.length <= SHOWN) return names.join(', ');
	return `${names.slice(0, SHOWN).join(', ')} and ${names.length - SHOWN} more`;
}

/** What the target of a promote lacks that the source has, by name: "production has no variable MAIL_KEY". */
export function missingLines(diff: { services: DiffService[] | null }, service: string, target: string): string[] {
	const s = (diff.services ?? []).find((x) => x.name === service);
	const out: string[] = [];
	const vars = s?.variables_only_in_from ?? [];
	const files = s?.files_only_in_from ?? [];
	if (vars.length) out.push(`${target} has no ${vars.length === 1 ? 'variable' : 'variables'} ${some(vars)}.`);
	if (files.length) out.push(`${target} has no config ${files.length === 1 ? 'file' : 'files'} at ${some(files)}.`);
	return out;
}

/** The alert channels that list only this project or apps of it: without it they get only the alerts about the server. */
export function onlyChannels(channels: { name: string; projects?: string[] | null; apps?: string[] | null }[], project: string): string[] {
	return channels
		.filter((c) => {
			const listed = [...(c.projects ?? []).map((p) => `${p}/`), ...(c.apps ?? [])];
			return listed.length > 0 && listed.every((x) => x.startsWith(`${project}/`));
		})
		.map((c) => c.name);
}

/** The server's 409 names the API field to send; a person has a button for it. */
export const withoutApiHint = (message: string) => message.replace(/\.?\s*Send ack_other_image(?: with deploy \d+)? to go on\.?\s*$/, '.');

/** The line under an environment's name; there is no description of its own. */
export const environmentLine = (name: string) => `${name.charAt(0).toUpperCase()}${name.slice(1)} environment`;

/** The names offered by a button when an environment is added. */
export const QUICK_NAMES = ['dev', 'staging', 'test'];
