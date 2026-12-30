<script lang="ts">
	// The card "Why it failed" of a failed deploy (plan 0055, D2 to D4a). It reads the app once for a failed deploy, and
	// again on each click and after the dialog, so that a button never acts on what has changed since.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, untrack } from 'svelte';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import WhyCard from './WhyCard.svelte';
	import { ApiError, runAction, signedOutReason } from './api';
	import { listBuilds, shortCommit, type BuildItem } from './builds';
	import { overriddenNotice } from './configfile';
	import { buildQueued } from './flow.svelte';
	import { unlessLost } from './labels';
	import { closed, isAdmin, usesServerFolder } from './me.svelte';
	import { ADMIN_STOPPED, alsoStarts, wantedStopped } from './power';
	import { cannotStart, deployPath, getDocker, getService, listDeploys, mutationMessage, sentence, servicePath, strategyConsequence, type DeployGet, type QueuedDeploy, type Service, type SetResourcesInput } from './services';
	import { builtHere } from './versions';
	import { again, whyFailed, type DeployInput, type Plan } from './whyfailed';

	// `announce` and `say` are the page's own status and alert: the card adds no live region of its own for them.
	type Props = { data: DeployGet; project: string; name: string; stale: boolean;
		/** Why the buttons do nothing while the page is stale. */
		staleWhy: string; announce: (text: string) => unknown; say: (error: string) => Promise<void> };
	let { data, project, name, stale, staleWhy, announce, say }: Props = $props();
	const d = $derived(data.deploy);
	const ref = $derived(`${project}/${name}`);

	let service: Service | undefined = $state();
	let newest: boolean | undefined = $state();
	let hostMB: number | undefined = $state();
	let builds: BuildItem[] | undefined = $state();
	let busy = $state(false);
	let dialog: ConfirmDialog | undefined = $state();
	let gone = false;
	onDestroy(() => (gone = true));

	type Read = { s: Service; newest: boolean; host?: number; builds?: BuildItem[] };
	const facts = (r: Partial<Read>): DeployInput => ({
		project,
		name,
		deploy: d,
		limitMB: data.config?.memory_mb,
		fileKeys: data.config_file?.keys,
		lowered: data.config_file?.lowered,
		changesData: data.changes_data,
		hasCommands: !!data.commands?.length,
		service: r.s,
		newest: r.newest,
		hostMB: r.host,
		builds: r.builds,
		admin: isAdmin(),
		folder: !isAdmin() && usesServerFolder(r.s),
		noStart: cannotStart(r.s, isAdmin()),
		startRefused: !isAdmin() && r.s?.stop?.by_admin ? ADMIN_STOPPED : undefined,
		open: (href) => !closed(href)
	});
	const why = $derived(whyFailed(facts({ s: service, newest, host: hostMB, builds })));

	/** The app, its newest deploy, its builds and this server's memory, as they are now; throws when they cannot be read. */
	async function read(): Promise<Read> {
		const [s, list, docker] = await Promise.all([
			getService(ref),
			listDeploys(ref),
			isAdmin() && d.reason_code === 'oom' && data.config?.memory_mb ? getDocker().catch(() => undefined) : Promise.resolve(undefined)
		]);
		return { s, newest: !list.some((x) => x.number > d.number), host: docker?.mem_total_mb, builds: s.git || builtHere(s.image_ref) ? await listBuilds(ref) : undefined };
	}
	function show(r: Read) {
		service = r.s;
		newest = r.newest;
		hostMB = r.host;
		builds = r.builds;
	}
	onMount(() => {
		// Without an answer no button is offered; the sentence and the question stand.
		void untrack(read).then((r) => !gone && show(r), () => {});
	});

	async function signedOut(e: unknown): Promise<boolean> {
		if (!(e instanceof ApiError)) throw e;
		if (e.status !== 401) return false;
		await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
		return true;
	}

	/** What the request that runs the failed version again will do, in words, and the request. */
	function todo(p: Plan, s: Service): { lines: string[]; warnings?: string[]; send: () => Promise<void> } {
		const toDeploy = async (q: QueuedDeploy) => void (await goto(deployPath(project, name, q.deploy)));
		if (p.call === 'redeploy') {
			const live = s.active_deploy ?? undefined;
			return { lines: [`Redeploys the live version, deploy #${live}, as the failed redeploy did.`], send: async () => toDeploy(await runAction<QueuedDeploy>('services.redeploy', { service: ref, ...(live ? { deploy: live } : {}) })) };
		}
		if (p.call === 'deploy') {
			const lines = [builtHere(s.image_ref) ? 'Deploys the newest upload of the app again.' : `Deploys ${s.image_ref} again.`];
			return { lines, send: async () => toDeploy(await runAction<QueuedDeploy>('services.deploy', { service: ref })) };
		}
		const commit = p.commit;
		const lines = [`Builds commit ${shortCommit(commit)}, the one that failed, and deploys it when the build succeeds.`];
		// A build started here stops the ones that wait or run: that is said, never done in silence.
		const warnings = [];
		if (p.pending.length) {
			const [one, ...more] = p.pending.map((n) => `#${n}`);
			const named = more.length ? `Builds ${[one, ...more.slice(0, -1)].join(', ')} and ${more.at(-1)} are waiting or running. This cancels them` : `Build ${one} is waiting or running. This cancels it`;
			warnings.push(`${named}: commit ${shortCommit(commit)} goes live, not a newer one.`);
		}
		return {
			lines,
			warnings,
			send: async () => {
				const b = await runAction<{ build: number }>('builds.start', { service: ref, commit });
				Object.assign(buildQueued, { service: ref, build: b.build });
				await goto(`${servicePath({ project, name })}/builds`);
			}
		};
	}

	/** Wanted stopped and down: after a Stop that failed the app still runs. */
	const down = (s: Service) => wantedStopped(s) && s.state !== 'stop_failed';

	function safety(s: Service): string {
		if (!s.active_deploy) return 'No version of the app is live now.';
		// Nothing of a stopped app serves, so there is nothing to say about the previous version.
		if (down(s)) return alsoStarts(s)[0];
		const then = strategyConsequence(s.effective_strategy || s.strategy);
		if (d.app_safe === 'yes') return then;
		return `${d.app_safe === 'no' ? 'The previous version was not serving when this deploy ended.' : 'ServerDock cannot say whether the app is running now.'} ${then}`;
	}

	/** Everything a dialog was about: when any of it changed, nothing is started. */
	function about(r: Read): string {
		const i = facts(r);
		const w = whyFailed(i);
		const p = again(i);
		return JSON.stringify([w.fix, w.toMB, p.call, p.commit, p.pending, r.s.image_ref, r.s.active_deploy, down(r.s)]);
	}

	async function run() {
		if (busy || stale || !why.fix) return;
		busy = true;
		try {
			await act(why.fix);
		} catch (e) {
			if (!(await signedOut(e))) await say(mutationMessage(e as ApiError));
		} finally {
			busy = false;
		}
	}

	/** A read before anything is sent: a failure here has started nothing, and is said so. */
	async function check(): Promise<Read | undefined> {
		void announce('Checking the app…');
		try {
			return await read();
		} catch (e) {
			if (!(await signedOut(e))) await say('Could not check the app, so nothing was started. Try again.');
		}
	}

	async function act(fix: 'raise' | 'deploy') {
		let now = await check();
		if (!now || gone) return;
		show(now);
		const offer = whyFailed(facts(now));
		const p = again(facts(now));
		if (offer.fix !== fix || !p.call) {
			await say('The app has changed, so nothing was started. Look at what this page offers now.');
			return;
		}
		const shown = about(now);
		const { lines, warnings, send } = todo(p, now.s);
		void announce('');
		const to = offer.toMB?.toLocaleString('en-US');
		const ok = await dialog?.ask(
			fix === 'raise'
				? { title: `Raise the limit of ${ref} to ${to} MB?`, warnings, lines: [`${ref} may use up to ${to} MB of memory, and is ${p.call === 'git' ? 'built and deployed' : 'deployed'} again.`, ...lines, safety(now.s)], confirm: `Raise the limit to ${to} MB` }
				: { title: `Deploy ${ref} again?`, warnings, lines: [...lines, safety(now.s)], confirm: 'Deploy again' }
		);
		if (!ok || gone) return;
		now = await check();
		if (!now || gone) return;
		show(now);
		if (about(now) !== shown) {
			await say('The app has changed, so nothing was started. Look at what this page offers now.');
			return;
		}
		if (fix === 'deploy') {
			void announce('Request sent, waiting for the answer…');
			await send();
			return;
		}
		// The service takes its limits as one set: what is not changed here is sent back as just read.
		const limits = (memory: number | undefined): SetResourcesInput => ({ service: ref, memory_mb: memory, no_new_privileges: !!now.s.no_new_privileges, ...(now.s.cpus_milli ? { cpus_milli: now.s.cpus_milli } : {}) });
		const before = now.s.memory_mb;
		const was = `${before?.toLocaleString('en-US')} MB`;
		void announce('Saving the limit…');
		let notice: string | undefined;
		try {
			notice = (await runAction<{ notice?: string }>('services.set_resources', limits(offer.toMB))).notice;
		} catch (e) {
			if (!(await signedOut(e))) await say(unlessLost((e as ApiError).code, 'Nothing was saved: ', mutationMessage(e as ApiError)));
			return;
		}
		/** The deploy did not start: the limit goes back to what it was, and the page says which of the two it is. */
		const putBack = async (why: string) => {
			try {
				await runAction('services.set_resources', limits(before));
				await say(`${why} The limit is back at ${was}.`);
			} catch (e) {
				if (await signedOut(e)) return;
				await say(`${why} The limit is saved at ${to} MB and could not be put back: check Settings › Resources.`);
			}
			await read().then(show, () => {});
		};
		// serverdock.toml sets the limit after all: deploying would not apply what was saved.
		if (overriddenNotice(notice).includes('memory')) {
			await putBack(`Nothing was started. ${overriddenNotice(notice)}`);
			return;
		}
		void announce('The limit is saved. Request sent, waiting for the answer…');
		try {
			await send();
		} catch (e) {
			if (await signedOut(e)) return;
			const msg = mutationMessage(e as ApiError).replace(/[.\s]*$/, '.');
			// A lost answer: whether it started is not known, so the new limit stays.
			if ((e as ApiError).code === 'network') await say(`The limit is saved. ${msg}`);
			else await putBack(`The ${p.call === 'git' ? 'build' : 'deploy'} was not started: ${msg}`);
		}
	}
</script>

<ConfirmDialog bind:this={dialog} />

<div class="stack">
	<Card id="why" title="Why it failed" landmark={false} testid="why-failed">
		<WhyCard {why} reason={d.reason ? sentence(d.reason) : 'No reason was recorded.'} reasonTestid="deploy-reason" {busy} {stale} {staleWhy} onfix={run} />
	</Card>
</div>
