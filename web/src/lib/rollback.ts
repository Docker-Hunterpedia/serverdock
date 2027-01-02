// The Roll back dialog's text (plan 0005 step 14): it names the environment version the rollback will run
// (a rollback takes its target's variables) and warns when that differs from the variables now, or when the
// target ran with none; the config files the same way (plan 0038 E). Three reads, on demand, when the dialog is about to open; nothing is polled.
import { runAction } from './api';
import { ROLLBACK_LOCKED } from './lock';
import { hasShape, shapeWords, type Shape } from './processes';
import type { EnvGet } from './env';
import { getDeploy, getService, rollbackConsequence } from './services';
import { registryHost } from './versions';

export type RollbackSpec = { title: string; lines: string[]; warnings: string[]; confirm: string };

export async function rollbackSpec(ref: string, target: { number: number; image_ref?: string; strategy?: string; rollback?: string; schema_ahead?: number }, fallbackStrategy: string, known?: Shape & { lock?: unknown }): Promise<RollbackSpec> {
	const n = target.number;
	// The target's env version (what its snapshot froze) and the current one: if either read fails, the dialog says so and the server still decides.
	const [t, c, files, today] = await Promise.all([
		getDeploy(ref, n).then(
			(d) => ({ ok: true as const, version: d.config?.env_version ?? 0, files: d.config?.file_version ?? 0 }),
			() => ({ ok: false as const, version: 0, files: 0 })
		),
		runAction<EnvGet>('services.env_get', { service: ref }).then(
			(e) => ({ ok: true as const, version: e.version, lost: e.lost }),
			() => ({ ok: false as const, version: 0, lost: false })
		),
		runAction<{ version: number }>('services.files_get', { service: ref }).then(
			(f) => f.version,
			() => -1
		),
		// The service's copies and workers now; a page that has them passes them in.
		known ?? getService(ref).catch(() => undefined)
	]);
	const lines = [
		`Starts a new deploy that runs the image of deploy #${n} (${target.image_ref ?? 'unknown'}) with the settings it had then. The deploy history keeps every deploy; this one is added as a new rollback.`,
		today && 'static' in today && today.static ? 'The site serves as it does now until the files of that version are published.' : rollbackConsequence(target.strategy || fallbackStrategy, n),
		'Only deploys that were once live can be rolled back to. If the image is no longer on this server, the rollback fails and the live version keeps serving.'
	];
	const warnings: string[] = [];
	if (today && 'lock' in today && today.lock) lines.push(ROLLBACK_LOCKED);
	// The server's words for a rollback past a release step (internal/deploy/release.go).
	const ahead = target.schema_ahead;
	if (ahead) warnings.push(`${ahead} ${ahead === 1 ? 'release' : 'releases'} after #${n} ran a command that may have changed the database. A rollback doesn't undo that. Version #${n} must work with the database as it is now.`);
	// A rollback takes the old image, not the old set of containers (plan 0043): say which set runs it.
	if (!today) warnings.push('ServerDock could not check the copies and workers. A rollback runs the ones the service has now, not the ones that version had.');
	else if (hasShape(today)) lines.push(`It runs with the copies and workers saved now, not the ones that version had: ${shapeWords(today)}. If that image does not have a worker's command, the deploy fails and says so.`);
	// A deleted image that has a digest is pulled again: say so, with where from (a rollback that cannot pull it is not offered).
	if (target.rollback === 'pull_again') lines.push(`Its image was deleted from this server. It will be pulled again from ${registryHost(target.image_ref ?? '')} by digest; this fails if the registry no longer has it, and the live version keeps serving.`);
	if (!t.ok || !c.ok) {
		warnings.push('ServerDock could not check which variables this rollback runs with. If they differ from the ones now, the rollback brings back the variables of deploy #' + n + ', including secrets you replaced since.');
	} else if (t.version > 0) {
		lines.push(`It runs with environment version ${t.version}${t.version === c.version ? ', the version in use now' : ''}.`);
		if (t.version !== c.version) {
			warnings.push(
				c.version > 0
					? `Version ${t.version} differs from the current variables (version ${c.version}). This brings back the variables of version ${t.version}, including secrets you replaced since.`
					: `Version ${t.version} is not the current state: this service has no saved variables now. This brings back the variables of version ${t.version}, including secrets.`
			);
		}
	} else if (c.version > 0) {
		// Whether a record exists or not, only the fact is said: no cause is claimed for it.
		warnings.push(`Deploy #${n} ran with no variables of its own. This rollback starts the app with none of your current variables (version ${c.version}), and it may not start. Your saved variables are not changed.`);
	}
	if (t.ok && t.files !== files) {
		const ran = t.files ? `config files version ${t.files}, which may include secrets you replaced since` : 'no config files';
		warnings.push(files < 0 ? `ServerDock could not check the config files. The rollback runs with ${ran}.` : `The rollback runs with ${ran}, not with the files saved now${files ? ` (version ${files})` : ''}. Your saved files are not changed.`);
	}
	return { title: `Roll back ${ref} to #${n}?`, lines, warnings, confirm: `Roll back to #${n}` };
}
