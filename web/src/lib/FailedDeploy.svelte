<script lang="ts">
	// The card "Why it failed" of a failed deploy (plan 0055, D2 to D4). It reads the app once for a failed deploy, and
	// again on each click, so that a button never acts on what has changed since.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, untrack } from 'svelte';
	import Alerts from './Alerts.svelte';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import WhyCard from './WhyCard.svelte';
	import { ApiError, runAction, signedOutReason } from './api';
	import { listBuilds, shortCommit } from './builds';
	import { overriddenNotice } from './configfile';
	import { buildQueued } from './flow.svelte';
	import { unlessLost } from './labels';
	import { closed, isAdmin, usesServerFolder } from './me.svelte';
	import { cannotStart, deployPath, getDocker, getService, listDeploys, mutationMessage, sentence, servicePath, strategyConsequence, type DeployGet, type QueuedDeploy, type Service, type SetResourcesInput } from './services';
	import { builtHere } from './versions';
	import { againCall, whyFailed, type Again, type DeployInput } from './whyfailed';

	let { data, project, name, stale }: { data: DeployGet; project: string; name: string; stale: boolean } = $props();
	const d = $derived(data.deploy);
	const ref = $derived(`${project}/${name}`);

	let service: Service | undefined = $state();
	let newest: boolean | undefined = $state();
	let hostMB: number | undefined = $state();
	let busy = $state(false);
	let failure: string | null = $state(null);
	let status = $state('');
	let dialog: ConfirmDialog | undefined = $state();
	let alerts: Alerts | undefined = $state();
	let gone = false;
	onDestroy(() => (gone = true));

	const facts = (s: Service | undefined, isNewest: boolean | undefined, host: number | undefined): DeployInput => ({
		project,
		name,
		deploy: d,
		limitMB: data.config?.memory_mb,
		fileKeys: data.config_file?.keys,
		service: s,
		newest: isNewest,
		hostMB: host,
		admin: isAdmin(),
		folder: !isAdmin() && usesServerFolder(s),
		noStart: cannotStart(s, isAdmin()),
		open: (href) => !closed(href)
	});
	const why = $derived(whyFailed(facts(service, newest, hostMB)));

	/** The app, its newest deploy and this server's memory, as they are now; undefined when the app cannot be read. */
	async function read() {
		const [s, list, docker] = await Promise.all([
			getService(ref),
			listDeploys(ref),
			isAdmin() && d.reason_code === 'oom' && data.config?.memory_mb ? getDocker().catch(() => undefined) : Promise.resolve(undefined)
		]);
		return { s, newest: !list.some((x) => x.number > d.number), host: docker?.mem_total_mb };
	}
	function show(r: { s: Service; newest: boolean; host?: number }) {
		service = r.s;
		newest = r.newest;
		hostMB = r.host;
	}
	onMount(() => {
		// Without an answer no button is offered; the sentence and the question stand.
		void untrack(read).then((r) => !gone && show(r), () => {});
	});

	async function say(text: string) {
		status = '';
		failure = text;
		await Promise.resolve();
		alerts?.focus();
	}
	async function signedOut(e: unknown): Promise<boolean> {
		if (!(e instanceof ApiError)) throw e;
		if (e.status !== 401) return false;
		await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
		return true;
	}

	/** What the request that runs the failed version again will do, in words, and the request. */
	async function plan(call: Again, s: Service): Promise<{ lines: string[]; send: () => Promise<void> }> {
		const toDeploy = async (q: QueuedDeploy) => void (await goto(deployPath(project, name, q.deploy)));
		if (call === 'redeploy') {
			const live = s.active_deploy ?? undefined;
			return { lines: [`Redeploys the live version, deploy #${live}, as the failed redeploy did.`], send: async () => toDeploy(await runAction<QueuedDeploy>('services.redeploy', { service: ref, ...(live ? { deploy: live } : {}) })) };
		}
		if (call === 'deploy') {
			const lines = builtHere(s.image_ref)
				? ['Deploys the newest upload of the app again.']
				: [`Deploys ${s.image_ref} again.`, ...(d.image_ref && d.image_ref !== s.image_ref ? [`The saved image was changed since: the failed deploy used ${d.image_ref}.`] : [])];
			return { lines, send: async () => toDeploy(await runAction<QueuedDeploy>('services.deploy', { service: ref })) };
		}
		const branch = s.git?.branch ?? '';
		let commit: string | undefined;
		let line = `This builds the newest commit of ${branch}, which may differ from the one that failed.`;
		// A member may not name a commit (a fork's code would get the app's secrets).
		if (isAdmin()) {
			commit = (await listBuilds(ref)).find((b) => b.deploy === d.number && b.source !== 'upload')?.commit || undefined;
			line = commit ? `Builds commit ${shortCommit(commit)}, the one that failed, and deploys it when the build succeeds.` : `The commit that failed is not known, so this builds the newest commit of ${branch}.`;
		}
		return {
			lines: [line],
			send: async () => {
				const b = await runAction<{ build: number }>('builds.start', { service: ref, ...(commit ? { commit } : {}) });
				Object.assign(buildQueued, { service: ref, build: b.build });
				await goto(`${servicePath({ project, name })}/builds`);
			}
		};
	}

	function safety(s: Service): string {
		if (!s.active_deploy) return 'No version of the app is live now.';
		if (d.app_safe === 'no') return 'The previous version is not serving now.';
		const then = strategyConsequence(s.effective_strategy || s.strategy);
		return d.app_safe === 'yes' ? then : `ServerDock cannot say whether the app is running now. ${then}`;
	}

	async function run() {
		if (busy || stale || !why.fix) return;
		busy = true;
		failure = null;
		status = '';
		try {
			await act(why.fix);
		} catch (e) {
			if (!(await signedOut(e))) await say(mutationMessage(e as ApiError));
		} finally {
			busy = false;
		}
	}

	async function act(fix: 'raise' | 'deploy') {
		let now = await read();
		if (gone) return;
		show(now);
		const i = facts(now.s, now.newest, now.host);
		const offer = whyFailed(i);
		const call = againCall(i);
		if (offer.fix !== fix || !call) {
			await say('The app has changed, so nothing was started. Look at what this page offers now.');
			return;
		}
		const todo = await plan(call, now.s);
		if (gone) return;
		const to = offer.toMB?.toLocaleString('en-US');
		const ok = await dialog?.ask(
			fix === 'raise'
				? { title: `Raise the limit of ${ref} to ${to} MB?`, lines: [`${ref} may use up to ${to} MB of memory, and is ${call === 'git' ? 'built and deployed' : 'deployed'} again.`, ...todo.lines, safety(now.s)], confirm: `Raise the limit to ${to} MB` }
				: { title: `Deploy ${ref} again?`, lines: [...todo.lines, safety(now.s)], confirm: 'Deploy again' }
		);
		if (!ok || gone) return;
		if (fix === 'deploy') {
			status = 'Request sent, waiting for the answer…';
			await todo.send();
			return;
		}
		// The service takes its limits as one set: what is not changed here is read again and sent back.
		now = await read();
		if (gone) return;
		show(now);
		if (whyFailed(facts(now.s, now.newest, now.host)).fix !== 'raise') {
			await say('The app has changed, so nothing was saved. Look at what this page offers now.');
			return;
		}
		const input: SetResourcesInput = { service: ref, memory_mb: offer.toMB, no_new_privileges: !!now.s.no_new_privileges, ...(now.s.cpus_milli ? { cpus_milli: now.s.cpus_milli } : {}) };
		status = 'Saving the limit…';
		let notice: string | undefined;
		try {
			notice = (await runAction<{ notice?: string }>('services.set_resources', input)).notice;
		} catch (e) {
			if (!(await signedOut(e))) await say(unlessLost((e as ApiError).code, 'Nothing was saved: ', mutationMessage(e as ApiError)));
			return;
		}
		// serverdock.toml sets the limit after all: deploying would not apply what was saved.
		if (overriddenNotice(notice).includes('memory')) {
			await say(overriddenNotice(notice));
			return;
		}
		status = 'The limit is saved. Request sent, waiting for the answer…';
		try {
			await todo.send();
		} catch (e) {
			if (await signedOut(e)) return;
			const lost = (e as ApiError).code === 'network';
			await say(`The limit is saved${lost ? '. ' : `, but the ${call === 'git' ? 'build' : 'deploy'} was not started: `}${mutationMessage(e as ApiError)}`);
			await read().then(show, () => {});
		}
	}
</script>

<ConfirmDialog bind:this={dialog} />

<div class="stack">
	<Card id="why" title="Why it failed" landmark={false} testid="why-failed">
		<Alerts error={failure} {status} bind:this={alerts} />
		<WhyCard {why} reason={d.reason ? sentence(d.reason) : 'No reason was recorded.'} reasonTestid="deploy-reason" {busy} {stale} onfix={run} />
	</Card>
</div>
