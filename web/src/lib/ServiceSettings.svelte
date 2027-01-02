<script lang="ts">
	import ActionRow from './ActionRow.svelte';
	import { previewNumber } from './previews';
	import StatusIcon from './StatusIcon.svelte';
	import GuideLink from './GuideLink.svelte';
	import { docUrl } from './site';
	import { canStart, canStop, stopWord, wantedStopped } from './power';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onMount, tick, untrack } from 'svelte';
	import { ApiError, changedSince, runAction } from './api';
	import Alerts from './Alerts.svelte';
	import AutoUpdateSection from './AutoUpdateSection.svelte';
	import ConfigFileForm from './ConfigFileForm.svelte';
	import { getConfigFile, mark, type ConfigFile } from './configfile';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Field from './Field.svelte';
	import FormDialog from './FormDialog.svelte';
	import PortsSection from './PortsSection.svelte';
	import StaticSiteForm from './StaticSiteForm.svelte';
	import ProcessesForm from './ProcessesForm.svelte';
	import ResourcesForm from './ResourcesForm.svelte';
	import VolumeBackups from './VolumeBackups.svelte';
	import StorageForm from './StorageForm.svelte';
	import { deletionRecords } from './dns';
	import { listNotice } from './flow.svelte';
	import { builtHere } from './versions';
	import { lastServiceLines } from './sharedvars';
	import type { components } from './api-types';
	import { isAdmin } from './me.svelte';
	import ReachList from './ReachList.svelte';
	import { useService } from './servicectx.svelte';
	import MoveSection from './MoveSection.svelte';
	import { PORT_FIREWALL,
		isKept,
		getDocker,
		getService,
		servicePath,
		stopFirstReason,
		SEC6_DOCS_URL,
		appAddress,
		intField,
		listServices,
		mutationMessage,
		panelHost,
		sharesPanelDraft,
		type DeleteOutput,
		type DockerInfo,
		type ServiceChange,
		type UpdateInput
	} from './services';

	import DomainState from './DomainState.svelte';
	import { filterSettings } from './settingsfilter';

	type SharedSets = components['schemas']['ProjectsVariablesOutput'];

	const ctx = useService();
	// The sub-page is only rendered once the service is loaded, so these start from it.
	const first = ctx.service!;
	/** The service as saved now (not as it was when this page opened): every comparison uses it. */
	const current = $derived(ctx.service ?? first);

	let confirmDialog: ConfirmDialog | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	// The host's totals (memory, CPUs) for the Resources form: a convenience; without them the form still works and the server checks.
	let docker: DockerInfo | undefined = $state();
	// serverdock.toml: what it set is marked beside the saved values.
	let config: ConfigFile | undefined = $state();
	let configFailed = $state(false);
	const from = (key: string) => mark(config, key);
	let root: HTMLElement | undefined = $state();
	let query = $state('');
	// A jump from the list of sections shows everything again: a hidden section cannot be jumped to.
	$effect(() => {
		if (page.url.hash) untrack(() => (query = ''));
	});
	let matches = $state(0);
	/** Only kept: Delete is all there is to set. */
	const kept = $derived(isKept(ctx.service));
	onMount(() => {
		if (!first.database && !isKept(first))
			void getConfigFile(ctx.ref).then(
				(c) => (config = c),
				() => (configFailed = true)
			);
		if (!isKept(first)) void getDocker().then(
			(d) => (docker = d),
			() => undefined
		);
		// A link to one setting (a failed deploy, "Try again", an old Settings address) lands on it.
		if (location.hash)
			void tick().then(() => {
				const at = document.getElementById(location.hash.slice(1));
				const heading = at?.matches('[data-part]') ? at.querySelector('h2') : at;
				if (!heading) return;
				heading.tabIndex = -1;
				heading.scrollIntoView({ block: 'start' });
				heading.focus({ preventScroll: true });
			});
	});
	// Sections load their own rows, so the filter runs again when they arrive.
	$effect(() => {
		const el = root;
		const q = query;
		if (!el) return;
		matches = filterSettings(el, q);
		const seen = new MutationObserver(() => (matches = filterSettings(el, q)));
		seen.observe(el, { childList: true, subtree: true });
		return () => seen.disconnect();
	});

	// ---- the service's settings (services.update) -------------------------------
	let containerPort = $state(first.container_port ? String(first.container_port) : '');
	let healthKind = $state(first.health.kind);
	let healthPath = $state(first.health.path || '/');
	let timeoutS = $state(String(first.health.timeout_s));
	let passes = $state(String(first.health.passes));
	let strategy = $state(first.strategy);
	// A writable mount forces stop-first (the server decides: effective_strategy). The saved setting is not touched: removing the mount brings blue-green back.
	const forced = $derived((current.volumes ?? []).some((m) => !m.read_only) && (current.effective_strategy ?? 'stop_first') === 'stop_first');
	const shownStrategy = $derived(forced ? 'stop_first' : strategy);
	/** A click or arrow key that checks the forced Blue-green radio is undone at once: Stop-first stays checked. */
	function pickStrategy(v: 'blue_green' | 'stop_first') {
		if (forced && v === 'blue_green') {
			const sf = document.getElementById('st-radio-sf') as HTMLInputElement | null;
			const bg = document.getElementById('st-radio-bg') as HTMLInputElement | null;
			if (sf) sf.checked = true;
			if (bg) bg.checked = false;
			// Said where it is read: the click had no effect, and why.
			fStatus = 'Blue-green is not available: a writable mount forces stop-first.';
			return;
		}
		strategy = v;
	}
	let drainS = $state(String(first.drain_s));
	let graceS = $state(String(first.stop_grace_s));
	let keepVersions = $state(String(first.keep_versions));
	let fErrors: Record<string, string> = $state({});
	let fSummary: string | null = $state(null);
	let fLinks: { id: string; text: string }[] = $state([]);
	let fStatus = $state('');
	let fBusy = $state(false);
	let fAlerts: Alerts | undefined = $state();

	const FIELDS: Record<string, string> = {
		containerPort: 'Port your app listens on',
		healthPath: 'Health check path',
		timeoutS: 'Health timeout',
		passes: 'Health passes',
		drainS: 'Drain time',
		graceS: 'Stop grace',
		keepVersions: 'Versions kept for rollback'
	};
	const idOf = (k: string) => `s-${k}`;

	async function failForm(summary: string, errs: Record<string, string>) {
		fErrors = errs;
		fSummary = summary;
		fLinks = Object.keys(errs).map((k) => ({ id: idOf(k), text: `${FIELDS[k]}: ${errs[k]}` }));
		fStatus = '';
		await tick();
		fAlerts?.focus();
	}
	function clearError(e: Event) {
		const id = (e.target as HTMLElement | null)?.id ?? '';
		const k = id.replace(/^s-/, '');
		if (k in fErrors) {
			const { [k]: _gone, ...rest } = fErrors;
			fErrors = rest;
		}
	}

	async function saveFields(e: SubmitEvent) {
		e.preventDefault();
		if (fBusy) return;
		fStatus = '';
		const errs: Record<string, string> = {};
		const cp = intField(containerPort, 1, 65535);
		if (cp === 'bad') errs.containerPort = 'Enter a port from 1 to 65535.';
		else if (cp === undefined && current.container_port) errs.containerPort = 'The port cannot be removed here. Enter a port, or create a new service for a worker.';
		const t = intField(timeoutS, 5, 600);
		if (t === 'bad' || t === undefined) errs.timeoutS = 'Enter a number of seconds from 5 to 600.';
		const pa = intField(passes, 1, 10);
		if (pa === 'bad' || pa === undefined) errs.passes = 'Enter a number from 1 to 10.';
		const dr = intField(drainS, 10, 300);
		if (dr === 'bad' || dr === undefined) errs.drainS = 'Enter a number of seconds from 10 to 300.';
		const gr = intField(graceS, 0, 300);
		if (gr === 'bad' || gr === undefined) errs.graceS = 'Enter a number of seconds from 0 to 300.';
		const kv = intField(keepVersions, 1, 10);
		if (kv === 'bad' || kv === undefined) errs.keepVersions = 'Enter a whole number from 1 to 10.';
		if (healthKind !== 'running' && cp === undefined) errs.containerPort = 'This health check needs the port your app listens on. Fill it in, or choose "Stays running".';
		if (healthKind === 'http' && !/^\/\S{0,255}$/.test(healthPath.trim())) errs.healthPath = 'Enter a path that starts with /, for example /health.';
		if (Object.keys(errs).length) {
			await failForm(Object.keys(errs).length === 1 ? 'One setting needs fixing before it can be saved.' : `${Object.keys(errs).length} settings need fixing before they can be saved.`, errs);
			return;
		}
		const input: UpdateInput = {
			service: ctx.ref,
			strategy,
			drain_s: dr as number,
			stop_grace_s: gr as number,
			health: { kind: healthKind, ...(healthKind === 'http' ? { path: healthPath.trim() } : {}), timeout_s: t as number, passes: pa as number }
		};
		if (typeof cp === 'number' && cp !== current.container_port) input.container_port = cp;
		// Sent only when changed, so a write token that leaves it alone is never refused for it. Lowering it removes images at the next cleanup.
		if (typeof kv === 'number' && kv !== current.keep_versions) input.keep_versions = kv;
		fBusy = true;
		fErrors = {};
		fSummary = null;
		fLinks = [];
		try {
			const out = await runAction<ServiceChange>('services.update', input);
			ctx.service = out.service;
			keepVersions = String(out.service.keep_versions);
			fStatus = out.notice || 'Saved. Deploy to apply.';
		} catch (err) {
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await ctx.fail(err);
				return;
			}
			await failForm(mutationMessage(err), {});
		} finally {
			fBusy = false;
		}
	}

	// ---- the image repository (services.set_source) ----------------------------
	let image = $state(builtHere(first.image_ref) ? '' : first.image_ref);
	let iError = $state('');
	let iSummary: string | null = $state(null);
	let iStatus = $state('');
	let iBusy = $state(false);
	let iAlerts: Alerts | undefined = $state();
	const focusField = (id: string) => document.getElementById(id)?.focus();

	async function saveSource(e: SubmitEvent) {
		e.preventDefault();
		if (iBusy) return;
		iStatus = '';
		iSummary = null;
		iError = '';
		if (!image.trim()) {
			iError = 'Enter the image to run, for example registry.example.com/shop/api:2.4.';
			iSummary = 'The image repository was not changed. Fix the field below and try again.';
			await tick();
			focusField('s-image');
			return;
		}
		iBusy = true;
		try {
			const out = await runAction<ServiceChange>('services.set_source', { service: ctx.ref, image_ref: image.trim() });
			ctx.service = out.service;
			image = builtHere(out.service.image_ref) ? '' : out.service.image_ref;
			iStatus = out.notice || 'Saved. Deploy to apply.';
		} catch (err) {
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await ctx.fail(err);
				return;
			}
			if (err.status === 400 || err.status === 409) {
				iError = mutationMessage(err).replace(/^[a-z_.]+:\s*/i, '');
				iSummary = 'The image repository was not changed. Fix the field below and try again.';
				await tick();
				focusField('s-image');
			} else {
				iSummary = mutationMessage(err);
				await tick();
				iAlerts?.focus();
			}
		} finally {
			iBusy = false;
		}
	}

	// ---- the public port (services.set_public_port, services.retry_port) --------
	let publicPort = $state(first.public_port ? String(first.public_port) : '');
	let pError = $state('');
	let pSummary: string | null = $state(null);
	let pStatus = $state('');
	let pNotice = $state(''); // the last result was "not applied": its reason stays in the alert, and Try again stays offered
	let pAlerts: Alerts | undefined = $state();
	const svc = $derived(current);
	const typedPort = $derived(/^\d+$/.test(publicPort.trim()) ? Number(publicPort.trim()) : null);
	// Try again is for what the server says is waiting: a route error, a stale proxy, routes not ready, or a result that was not applied.
	const canRetry = $derived(!!svc.route_error || svc.routes_stale || (!!svc.public_port && !svc.routes_ready) || !!pNotice);

	async function report(out: ServiceChange, applied: string) {
		ctx.service = out.service;
		publicPort = out.service.public_port ? String(out.service.public_port) : '';
		pNotice = out.applied ? '' : (out.notice || 'Saved, but not applied yet. Use Try again.');
		await tick();
		if (out.applied) {
			pSummary = null;
			pStatus = applied;
			// The button that was pressed may be gone (Stop exposing, Try again): focus stays on the form.
			focusField('s-publicPort');
		} else {
			pStatus = '';
			pSummary = pNotice; // the whole reason, once, in the alert that takes focus
			await tick();
			pAlerts?.focus();
		}
	}
	/**
	 * A port change reloads the proxy that also serves this panel, so the answer can be
	 * lost on the way. Then the saved state is read back instead of guessing: `want` is
	 * the public port the change should have left (null: cleared).
	 */
	async function portFailure(err: unknown, want?: number | null) {
		if (!(err instanceof ApiError)) throw err;
		if (err.status === 401) {
			await ctx.fail(err);
			return;
		}
		if (err.code === 'network' && want !== undefined) {
			try {
				const now = await getService(ctx.ref);
				ctx.service = now;
				publicPort = now.public_port ? String(now.public_port) : '';
				const read = now.public_port ? appAddress(now.public_port) : 'not exposed';
				if ((now.public_port ?? null) === want) {
					pNotice = `The connection dropped while the proxy reloaded. ServerDock reads the public port as ${read}, as you asked, but cannot confirm that the proxy applied it. Use Try again, then check that the app answers.`;
				} else {
					pNotice = `The connection dropped before the answer arrived. ServerDock still reads the public port as ${read}, so the change has not been saved (yet). Use Refresh in a moment before trying again.`;
				}
				pSummary = pNotice;
				pStatus = '';
				await tick();
				pAlerts?.focus();
				return;
			} catch {
				/* the server cannot be read either: say so below */
			}
		}
		if (err.status === 400 || err.status === 409) {
			pError = mutationMessage(err).replace(/^[a-z_.]+:\s*/i, '');
			pSummary = 'The public port was not changed. Fix the field below and try again.';
			await tick();
			focusField('s-publicPort');
			return;
		}
		pSummary = mutationMessage(err);
		await tick();
		pAlerts?.focus();
	}

	async function savePort(e: SubmitEvent) {
		e.preventDefault();
		if (!ctx.idle()) return;
		pStatus = '';
		pSummary = null;
		pError = '';
		const ref = ctx.ref;
		const n = intField(publicPort, 1024, 65535);
		if (n === undefined) {
			pError = svc.public_port ? 'Enter a port, or use "Stop exposing" to make the app private.' : 'Enter a port from 1024 to 65535.';
		} else if (n === 'bad' || n === 80 || n === 443) pError = 'Enter a port from 1024 to 65535 (not 80 or 443).';
		else if (!svc.container_port && !svc.static && !((svc.git || builtHere(svc.image_ref)) && svc.active_deploy)) pError = 'A public port needs the port your app listens on. Set it under Service settings first.';
		else if (n === svc.public_port) pError = `The app is already exposed on port ${n}.`;
		if (pError) {
			pSummary = 'The public port was not changed. Fix the field below and try again.';
			await tick();
			focusField('s-publicPort');
			return;
		}
		const port = n as number;
		const old = svc.public_port;
		const ok = await confirmDialog?.ask({
			title: old ? `Change the public port of ${ref} to ${port}?` : `Expose ${ref} on port ${port}?`,
			lines: [
				`Applied now: exposes the app on the internet at ${appAddress(port)}. ${PORT_FIREWALL}`,
				...(old ? [`It is no longer reachable at ${appAddress(old)}.`] : []),
				'The app is served over plain HTTP on the same address as this panel. Browsers share cookies by host name, not by port.'
			],
			confirm: old ? `Change to port ${port}` : `Expose on port ${port}`
		});
		if (!ok) {
			pStatus = 'Cancelled. The public port was not changed.';
			return;
		}
		const end = ctx.begin('');
		if (!end) return;
		pStatus = 'Sending the change to the proxy…';
		try {
			const out = await runAction<ServiceChange>('services.set_public_port', { service: ref, public_port: port });
			await report(out, `Applied now: the app is exposed at ${appAddress(port)}.`);
		} catch (err) {
			await portFailure(err, port);
		} finally {
			end();
		}
	}

	async function clearPort() {
		if (!svc.public_port || !ctx.idle()) return;
		pStatus = '';
		pSummary = null;
		pError = '';
		const ref = ctx.ref;
		const old = svc.public_port;
		const ok = await confirmDialog?.ask({
			title: `Stop exposing ${ref}?`,
			lines: [`Applied now: the app is no longer reachable at ${appAddress(old)}. It keeps running, and other apps on the server can still reach it.`],
			confirm: 'Stop exposing'
		});
		if (!ok) {
			pStatus = 'Cancelled. The public port was not changed.';
			return;
		}
		const end = ctx.begin('');
		if (!end) return;
		pStatus = 'Sending the change to the proxy…';
		try {
			const out = await runAction<ServiceChange>('services.set_public_port', { service: ref, clear: true });
			await report(out, `Applied now: the app is no longer reachable at ${appAddress(old)}.`);
		} catch (err) {
			await portFailure(err, null);
		} finally {
			end();
		}
	}

	async function tryAgain() {
		const end = ctx.begin('');
		if (!end) return;
		pStatus = 'Asking the proxy to apply the saved routes again…';
		pSummary = null;
		pError = '';
		try {
			const out = await runAction<ServiceChange>('services.retry_port', { service: ctx.ref });
			await report(out, 'Applied now: the proxy matches the saved routes.');
			await ctx.load(false);
		} catch (err) {
			await portFailure(err);
		} finally {
			end();
		}
	}

	// ---- delete (services.delete) -----------------------------------------------
	let dStatus = $state('');
	let dSummary: string | null = $state(null);
	let dAlerts: Alerts | undefined = $state();
	const deleteAgain = $derived(svc.needs_attention === 'delete_confirm_again' || svc.needs_attention === 'delete_interrupted');

	/** The records are read before the dialog opens: a second press meanwhile does nothing. */
	let reading = false;
	async function deleteService(why?: string) {
		if (reading || !ctx.idle()) return;
		dStatus = '';
		dSummary = null;
		const ref = ctx.ref;
		const project = ctx.project;
		const label = deleteAgain ? 'Delete service again' : 'Delete service';
		// Every volume the delete removes when the box is ticked: the ones the service has now and the detached ones (the server lists both).
		const vols = (svc.volumes ?? []).filter((m) => m.kind === 'volume');
		const detached = (svc.detached_volumes ?? []).filter((d) => !vols.some((v) => v.name === d.name));
		const items = [...vols.map((v) => `${v.name}, at ${v.target}`), ...detached.map((d) => `${d.name} (detached: removed from the service earlier, data still on this server)`)];
		const hasBinds = (svc.volumes ?? []).some((m) => m.kind === 'bind');
		const n = items.length;
		// A preview's volumes always go with its services: there is nothing to choose.
		const preview = previewNumber(svc.environment) > 0;
		let dns: Awaited<ReturnType<typeof deletionRecords>>;
		reading = true;
		let variables: string[] = [];
		try {
			dns = await deletionRecords([ref]);
			// Only the last service takes variables along; a list that cannot be read adds nothing.
			variables = await listServices()
				.then(async (all) => (all.filter((s) => s.project === project).length > 1 ? [] : lastServiceLines(await runAction<SharedSets>('projects.variables', { project }), !!svc.environment_of)))
				.catch(() => []);
		} catch (e) {
			return void (await ctx.fail(e));
		} finally {
			reading = false;
		}
		if (ctx.ref !== ref) return;
		const r = await formDialog?.ask({
			title: `Delete ${ref}?`,
			lines: [
				...(why ? [why] : []),
				`This stops and removes the containers of ${ref}, so the app goes offline, and deletes its deploy history and logs. Anything stored inside its containers is lost. If it is the last service in project ${project}, the project goes too. This cannot be undone.`,
				...dns.lines,
				...variables,
				'Queued and running deploys of this service are cancelled when the delete is queued.'
			],
			option: dns.option,
			...(n > 0 && preview
				? { list: { heading: 'This preview service has volumes, and they are deleted with it:', items, after: 'The data cannot be recovered.' } }
				: n > 0
				? {
						list: { heading: 'This service has volumes:', items, after: 'Folders on this server that are mounted into the service (bind mounts) are never deleted.' },
						check: {
							label: 'Also delete these volumes and their data',
							hint: 'Unchecked: the volumes stay on this server and the result lists them as kept.',
							warning: `The data in ${n === 1 ? 'this volume' : n === 2 ? 'both volumes' : `all ${n} volumes`} is deleted and cannot be recovered.`,
							confirmChecked: `Delete ${ref} and its volumes`,
							titleChecked: `Delete ${ref} and its data?`
						}
					}
				: hasBinds
					? { after: ['Folders on this server that are mounted into the service (bind mounts) are never deleted.'] }
					: {}),
			label: `Type ${ref} to confirm`,
			value: '',
			confirm: n > 0 ? (preview ? `Delete ${ref} and its volumes` : `Delete ${ref}, keep volumes`) : label,
			match: ref,
			invalid: `Type ${ref} exactly as shown, then choose ${n > 0 ? 'the Delete button' : label}.`,
			confirmHint: `${n > 0 ? 'The Delete button' : label} works once the name above matches exactly.`,
			danger: true
		});
		if (!r?.ok || ctx.ref !== ref) {
			dStatus = 'Cancelled. Nothing was deleted.';
			return;
		}
		const deleteVolumes = n > 0 && (preview || r.checked);
		const end = ctx.begin('');
		if (!end) return;
		let changed = '';
		dStatus = 'Delete request sent, waiting for the answer…';
		try {
			// The exact target goes in SD-Confirm.
			const out = await runAction<DeleteOutput>('services.delete', { service: ref, ...(deleteVolumes ? { delete_volumes: true, volumes: [...vols, ...detached].map((v) => v.name!) } : {}), ...(r.option ? { keep_dns: true } : {}) }, undefined, ref);
			listNotice.message = `Delete of ${ref} queued. It runs in the background and the service leaves this list when it is done${out.flagged ? ' (a running deploy was told to stop first)' : ''}${out.cancelled ? `; ${out.cancelled} queued ${out.cancelled === 1 ? 'job was' : 'jobs were'} cancelled` : ''}. If it is still listed after a few minutes, open it and use Delete again.`;
			listNotice.job = out.job;
			listNotice.ref = ref;
			await goto('/services');
		} catch (err) {
			dStatus = '';
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await ctx.fail(err);
				return;
			}
			changed = changedSince(err);
			if (changed) await ctx.load(false);
			else dSummary = mutationMessage(err);
			await tick();
			dAlerts?.focus();
		} finally {
			end();
		}
		if (changed && ctx.ref === ref) await deleteService(changed);
	}
</script>

<ConfirmDialog bind:this={confirmDialog} />
<FormDialog bind:this={formDialog} />

<!-- Every section is shown; the filter hides what does not match, so nothing typed is lost. -->
<div class="settings" bind:this={root}>
	{#if !kept}
	<div class="field">
		<label for="settings-filter">Filter settings</label>
		<input id="settings-filter" type="search" bind:value={query} autocomplete="off" />
	</div>
	<p class="sr" role="status">{query.trim() ? `${matches} ${matches === 1 ? 'section matches' : 'sections match'}.` : ''}</p>
	{#if query.trim() && !matches}<p class="note">No setting has those words.</p>{/if}

	<div data-part="source" data-title="Source and updates" id="part-source">
		<section aria-labelledby="h-source">
			<h2 id="h-source">Image repository</h2>
			<p class="note">Where the image comes from. To deploy another tag or digest of the same repository, use Deploy instead.</p>
			<Alerts error={iSummary} status={iStatus} bind:this={iAlerts} />
			<form novalidate onsubmit={saveSource} data-hold={iBusy} oninput={() => { iError = ''; iSummary = null; }}>
				<Field id="s-image" label="Image" bind:value={image} error={iError} hint="{builtHere(svc.image_ref) ? 'Empty, because this app is built here. ' : ''}Any repository or registry. It is used by the next deploy; nothing changes until you deploy." />
				<div class="actions"><button type="submit" aria-disabled={iBusy ? 'true' : undefined}>{iBusy ? 'Saving…' : 'Change image repository'}</button><span class="inline" aria-hidden="true">{iStatus}</span></div>
			</form>
		</section>
		<AutoUpdateSection {ctx} />
		{#if !ctx.service?.database && !svc.static}<ConfigFileForm {ctx} bind:info={config} failed={configFailed} />{/if}
	</div>

	<div data-part="network" data-title="Networking" id="part-network">
		<section aria-labelledby="h-domains">
			<h2 id="h-domains" tabindex="-1">Domains</h2>
			{#if svc.domains?.length}
				<ul role="list">
					{#each svc.domains as dom (dom.name)}<li>{dom.unicode || dom.name} <DomainState domain={dom} /></li>{/each}
				</ul>
			{:else}
				<p class="note">No domain yet.</p>
			{/if}
			<ReachList svc={svc} name={ctx.name} />
			<p><a href="{servicePath(svc)}/domains">Domains and DNS check</a>{#if !svc.database}{' · '}<a href="{servicePath(svc)}/protection">Protection</a>{/if}</p>
		</section>
		<section aria-labelledby="h-port" id="port">
			<h2 id="h-port" tabindex="-1">Public port</h2>
			<p class="note">{svc.public_port ? `Exposed at ${appAddress(svc.public_port)} (plain HTTP).` : 'It has no public port.'} A change here is applied at once, after you confirm.</p>
			{#if svc.route_error}
				<p class="banner" data-testid="port-route-error"><StatusIcon name="error" /> Route problem: {svc.route_error}</p>
			{/if}
			{#if svc.public_port && !svc.routes_ready}
				<p class="note"><span aria-hidden="true">◌</span> Routes are not served yet: ServerDock is still reading the container list.</p>
			{/if}
			<div data-testid={pNotice ? 'port-notice' : undefined}><Alerts error={pSummary} status={pStatus} bind:this={pAlerts} /></div>
			<form novalidate onsubmit={savePort} oninput={() => { pError = ''; pSummary = null; }}>
				<Field
					id="s-publicPort"
					label="Public port"
					bind:value={publicPort}
					inputmode="numeric"
					error={pError}
					describedby="port-sec6"
					hint={typedPort
						? `Exposes the app on the internet at http://${panelHost()}:${typedPort}. ${PORT_FIREWALL}`
						: `A public port exposes the app on the internet at this server's address. ${PORT_FIREWALL} 1024 to 65535, not 80 or 443.`}
				/>
				<p id="port-sec6" class="hint sec6">
					<StatusIcon name="warn" />
					{sharesPanelDraft(typedPort)}
					<a href={SEC6_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a>
				</p>
				<div class="actions">
					{#if !ctx.changeRefusal}<button type="submit" class="primary" aria-disabled={ctx.busy ? 'true' : undefined}>{svc.public_port ? 'Change public port' : 'Expose on this port'}</button>{/if}
					{#if svc.public_port}<button type="button" onclick={clearPort} aria-disabled={ctx.busy ? 'true' : undefined}>Stop exposing</button>{/if}
					{#if canRetry}<button type="button" onclick={tryAgain} aria-disabled={ctx.busy ? 'true' : undefined}>Try again</button>{/if}
					<span class="inline" aria-hidden="true">{pStatus}</span>
				</div>
				{#if ctx.changeRefusal}<p class="hint" data-testid="moved-reason">{ctx.changeRefusal}</p>{/if}
			</form>
		</section>
		{#if ctx.service?.database}
			<section aria-label="Access from outside"><p class="note">To reach this database from outside, use <a href="/databases/{ctx.ref}#access">Access from outside</a> on its page.</p></section>
		{:else if !svc.static && (!svc.server || svc.server === 'local')}
			<PortsSection {ctx} />
		{/if}
		{#if !svc.static}
			<section aria-labelledby="h-network">
				<h2 id="h-network" tabindex="-1">Network</h2>
				<p data-testid="network-text">Other services in project {ctx.project} reach this service at <code>{svc.dns_name ?? ctx.name}</code>. During a blue-green deploy, the name also answers from the new version until the old one stops.</p>
				<p class="hint">Services in other projects cannot reach it. Its public port, if any, is set under Public port.</p>
			</section>
		{/if}
	</div>

	<div data-part="general" data-title="Deploy" id="part-general">
		{#if svc.static}
			<StaticSiteForm {ctx} {config} />
		{:else}
		<section aria-labelledby="h-fields">
			<h2 id="h-fields" tabindex="-1" data-subpage>Service settings</h2>
			<p class="note">Changes are saved now and used by the next deploy.</p>
			{#if configFailed}<p class="note">Could not check which of these serverdock.toml sets. Reload the page to try again.</p>{/if}
			<Alerts error={fSummary} links={fLinks} status={fStatus} bind:this={fAlerts} />
			<form novalidate onsubmit={saveFields} data-hold={fBusy} oninput={clearError}>
				<Field id={idOf('containerPort')} label="Port your app listens on" bind:value={containerPort} inputmode="numeric" error={fErrors.containerPort} hint={`Where the app listens inside its container. A port can be changed here, not removed.${from('app.port')}`} />
				<fieldset aria-describedby={from('health.path') ? 'st-health-file' : undefined}>
					<legend>Health check</legend>
					<div class="choices">
						<label class="choice"><input type="radio" name="health" value="tcp" bind:group={healthKind} /> TCP: the port accepts connections</label>
						<label class="choice"><input type="radio" name="health" value="http" bind:group={healthKind} /> HTTP: a path answers with success</label>
						<label class="choice"><input type="radio" name="health" value="running" bind:group={healthKind} /> Stays running: no port check</label>
					</div>
					{#if from('health.path')}<p id="st-health-file" class="hint">The config file sets an HTTP check.{from('health.path')}</p>{/if}
					{#if healthKind === 'http'}
						<Field id={idOf('healthPath')} label="Health check path" bind:value={healthPath} error={fErrors.healthPath} hint="Starts with /, for example /health." />
					{/if}
					<Field id={idOf('timeoutS')} label="Health timeout (seconds)" bind:value={timeoutS} inputmode="numeric" error={fErrors.timeoutS} hint={`How long the new version has to become healthy. 5 to 600.${from('health.timeout')}`} />
					<Field id={idOf('passes')} label="Health passes" bind:value={passes} inputmode="numeric" error={fErrors.passes} hint={`Consecutive passing checks needed. 1 to 10.${from('health.passes')}`} />
				</fieldset>
				<fieldset aria-describedby={forced ? 'st-why' : undefined}>
					<legend>Strategy</legend>
					<div class="choices">
						<div class="choice">
							<input type="radio" id="st-radio-bg" name="strategy" value="blue_green" aria-describedby={forced ? 'st-bg st-why' : 'st-bg'} aria-disabled={forced ? 'true' : undefined} checked={shownStrategy === 'blue_green'} onchange={() => pickStrategy('blue_green')} onclick={(e) => { if (forced) { e.preventDefault(); pickStrategy('blue_green'); } }} />
							<label for="st-radio-bg" class={{ disabled: forced }}>Blue-green</label>
							<p id="st-bg" class="hint">Starts the new version beside the old one and switches when it is healthy. The app stays up.</p>
						</div>
						<div class="choice">
							<input type="radio" id="st-radio-sf" name="strategy" value="stop_first" aria-describedby="st-sf" checked={shownStrategy === 'stop_first'} onchange={() => pickStrategy('stop_first')} />
							<label for="st-radio-sf">Stop-first</label>
							<p id="st-sf" class="hint">Stops the old version, then starts the new one. The app is briefly down, and only one version ever runs.</p>
						</div>
					</div>
					{#if from('app.strategy')}<p class="hint">{from('app.strategy')}</p>{/if}
					{#if forced}<p id="st-why" class="hint forced" data-testid="strategy-forced-why"><span aria-hidden="true">◆</span> {stopFirstReason(current.volumes)}</p>{/if}
				</fieldset>
				<Field id={idOf('drainS')} label="Drain time (seconds)" bind:value={drainS} inputmode="numeric" error={fErrors.drainS} hint={`Blue-green: how long the old version keeps finishing requests. 10 to 300.${from('app.drain')}`} />
				<Field id={idOf('graceS')} label="Stop grace (seconds)" bind:value={graceS} inputmode="numeric" error={fErrors.graceS} hint={`How long a stopping container may take before it is killed. 0 to 300.${from('app.stop_grace')}`} />
				<Field id={idOf('keepVersions')} label="Versions kept for rollback" bind:value={keepVersions} inputmode="numeric" error={fErrors.keepVersions} hint="1 to 10. The live version is always kept. Lowering this removes older images at the next cleanup; versions built from git cannot be pulled again." />
				<div class="actions"><button type="submit" class="primary" aria-disabled={fBusy ? 'true' : undefined}>{fBusy ? 'Saving…' : 'Save settings'}</button><span class="inline" aria-hidden="true">{fStatus}</span></div>
			</form>
		</section>
		{/if}
		{#if !svc.lock}
		<section aria-labelledby="h-lock" data-testid="lock-setting">
			<h2 id="h-lock">Deploy lock</h2>
			<ActionRow name="Keep the live version">
				While locked, nothing deploys this service: no push and no button.
				{#snippet action()}<button type="button" onclick={() => ctx.askLock?.()} aria-disabled={ctx.busy ? 'true' : undefined}>Lock deploys…</button>{/snippet}
			</ActionRow>
		</section>
		{/if}
	</div>

	{#if !svc.static}
		<div data-part="resources" data-title="Resources and copies" id="part-resources">
			<ResourcesForm {ctx} {docker} {from} />
			{#if !ctx.service?.database}<ProcessesForm {ctx} {docker} {from} />{/if}
		</div>

		<div data-part="storage" data-title="Volumes and backups" id="part-storage">
			<StorageForm {ctx} {docker} />
			<VolumeBackups {ctx} />
		</div>
	{/if}

	{#if !svc.static || svc.static.dir.startsWith('/')}
	<div data-part="schedules" data-title="Schedules" id="part-schedules">
		<section aria-labelledby="h-schedules">
			<h2 id="h-schedules" tabindex="-1">Schedules</h2>
			<p>Run a command now or on a schedule: <a href="{servicePath(svc)}/jobs">Jobs and commands</a>.</p>
		</section>
	</div>
	{/if}
	{/if}

	<div data-part="delete" data-title="Danger zone" id="part-delete">
		{#if !kept && !ctx.service?.database}
			<MoveSection project={ctx.project} name={ctx.name} server={svc.server ?? ''} />
		{/if}
		<section aria-labelledby="h-danger" class="danger">
			<div class="dhead">
				<h2 id="h-danger">Danger zone</h2>
				{#if !kept && (canStop(svc, isAdmin()) || canStart(svc, isAdmin()))}<GuideLink href={docUrl('guides/stop-and-start/')} about="stopping and starting" />{/if}
			</div>
			{#if svc.needs_attention === 'delete_confirm_again'}<p><StatusIcon name="warn" /> A delete of this service was queued and did not run: the sign-in that queued it had ended. Nothing was deleted. Deploys and restarts that were queued were cancelled, and a deploy that was running was stopped or, if it had already switched, finished early. The service was left as it was.</p>{/if}
			{#if !kept && (canStop(svc, isAdmin()) || canStart(svc, isAdmin()))}
				{#if canStart(svc, isAdmin())}
					<ActionRow name="Start service">
						{ctx.ref} is stopped, or was asked to stop; this runs it again.
						{#snippet action()}<button type="button" onclick={() => ctx.start?.()} aria-disabled={ctx.busy ? 'true' : undefined}>Start service</button>{/snippet}
					</ActionRow>
				{/if}
				{#if canStop(svc, isAdmin())}
					<ActionRow name="Stop service">
						{ctx.ref} stops answering until you start it again; nothing is deleted.
						{#snippet action()}<button type="button" onclick={() => ctx.stop?.()} aria-disabled={ctx.busy ? 'true' : undefined}>{stopWord(svc)} service</button>{/snippet}
					</ActionRow>
				{/if}
			{/if}
			<Alerts error={dSummary} status={dStatus} bind:this={dAlerts} />
			<ActionRow name="Delete service">
				Removes the containers, deploy history and logs of {ctx.ref} for good; its volumes stay unless you choose to delete them.
				{#snippet action()}<button type="button" class="danger-confirm" onclick={() => deleteService()} aria-disabled={ctx.busy ? 'true' : undefined}>{deleteAgain ? 'Delete again' : 'Delete service'}</button>{/snippet}
			</ActionRow>
		</section>
	</div>
</div>

<style>
	/* The head of the Danger zone: its heading, and the guide at the end. */
	.dhead {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 1rem;
		margin-bottom: 0.25rem;
	}
	.dhead h2 {
		margin: 0;
		font-size: 0.9375rem;
	}
	.settings :global([hidden]) {
		display: none !important;
	}
	[data-part] {
		scroll-margin-top: 5rem;
	}
	/* the public port's address has no spaces to wrap at (320 px with 200 % text) */
	/* a long service name has no place to wrap (320 px) */
	.settings {
		overflow-wrap: anywhere;
	}
	#port {
		overflow-wrap: anywhere;
		min-width: 0;
	}
	.inline {
		align-self: center;
		color: var(--muted);
	}
	.choice label.disabled {
		color: var(--muted);
		cursor: not-allowed;
	}
	.choice input[aria-disabled='true'] {
		opacity: 0.55;
		cursor: not-allowed;
	}
	.forced {
		margin: 0.5rem 0 0;
	}
</style>
