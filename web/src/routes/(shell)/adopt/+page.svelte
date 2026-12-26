<script lang="ts">
	// Adopt running containers (plan 0044, D6): choose what runs, read what would happen (adopt.plan changes nothing),
	// answer its questions, and start with the project's name typed and a fresh code. The server judges everything;
	// this page only shows its words and sends answers that name places, never values.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, runAction, setStepUpHandler, withStepUp, Cancelled } from '../../../lib/api';
	import { fieldWord, COMMANDS_READABLE, size, type Adoption, type Plan, type PlanService, type StartInput } from '../../../lib/adopt';
	import { readInventory, type Container } from '../../../lib/docker';
	import { loadErrorMessage } from '../../../lib/services';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import Field from '../../../lib/Field.svelte';
	import FormDialog from '../../../lib/FormDialog.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import StepUpDialog from '../../../lib/StepUpDialog.svelte';

	let alerts: Alerts | undefined = $state();
	let dialog: FormDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let alert: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);

	let adoptions: Adoption[] = $state([]);
	let containers: Container[] | undefined = $state();
	let unread = $state(false);

	let chosen: Record<string, boolean> = $state({});
	let project = $state('');
	let limit = $state('30');
	let leave: Record<string, boolean> = $state({});
	let names: Record<string, string> = $state({});
	let plan: Plan | undefined = $state();
	let plannedFor = $state('');

	// The answers, by place. Only those of the plan on screen are sent.
	let noSecret: Record<string, boolean> = $state({});
	let move: Record<string, string> = $state({});
	let plain: Record<string, boolean> = $state({});
	let short: Record<string, 'plain' | 'leave'> = $state({});
	let web: Record<string, string> = $state({});
	let ticked: Record<string, boolean> = $state({});

	async function failed(e: unknown) {
		const msg = await loadErrorMessage(e);
		if (msg !== undefined) alert = msg;
	}
	// Two reads of their own: when Docker cannot be read, the adoptions still have their links.
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(`to adopt ${project.trim()}`, 'Adopt'));
		runAction<{ adoptions: Adoption[] }>('adopt.list', {}).then((list) => (adoptions = list.adoptions), failed);
		readInventory(true).then(
			(inv) => {
				if (inv.containers_info.failed) unread = true;
				else containers = inv.containers.filter((c) => c.managed.class === 'foreign' || c.managed.class === 'other_install');
			},
			(e) => ((unread = true), failed(e))
		);
	});
	onDestroy(() => setStepUpHandler(undefined));

	// One choice per Compose project (the server takes the whole project), and one per other container.
	const groups = $derived.by(() => {
		const by = new Map<string, Container[]>();
		for (const c of containers ?? []) {
			const k = c.compose_project ? `Compose project ${c.compose_project}` : c.name;
			by.set(k, [...(by.get(k) ?? []), c]);
		}
		return [...by].map(([label, list]) => ({ label, list }));
	});

	// A container named by its id counts as asked for: name those that run, and all of a stack where none does.
	const asked = (list: Container[]) => {
		const up = list.filter((c) => ['running', 'restarting', 'paused'].includes(c.state));
		return (up.length ? up : list).map((c) => c.id);
	};
	const planInput = () => ({
		containers: groups.filter((g) => chosen[g.label]).flatMap((g) => asked(g.list)),
		leave: Object.keys(leave).filter((id) => leave[id]),
		project: project.trim(),
		names: Object.entries(names).filter(([, n]) => n.trim()).map(([container, name]) => ({ container, name: name.trim() })),
		limit_min: Number(limit)
	});
	const stale = $derived(plan !== undefined && plannedFor !== JSON.stringify({ ...planInput(), project: project.trim() || plan.project }));

	const STALE = 'Something changed since this check. Check again.';
	// Said once when the plan goes stale: the sentence at its top may be far off screen.
	let wasStale = false;
	$effect(() => {
		// Only its own message is cleared: a new check has just said its result.
		if (stale !== wasStale) status = stale ? STALE : status === STALE ? '' : status;
		wasStale = stale;
	});

	/** After an Adopt that was refused, the open points are marked until they are answered. */
	let tried = $state(false);
	const open = $derived(new Set(tried ? answers().open.map((o) => o.id) : []));
	const marked = (id: string) => (open.has(id) ? { 'aria-invalid': 'true' as const, 'aria-describedby': `${id}-error` } : {});
	let limitError = $state('');

	async function refuse(message: string, at: { id: string; text: string }[] = []) {
		alert = message;
		links = at;
		status = '';
		await tick();
		alerts?.focus();
	}

	async function check(e?: SubmitEvent) {
		e?.preventDefault();
		if (busy) return;
		alert = null;
		links = [];
		tried = false;
		limitError = '';
		const input = planInput();
		if (!input.containers.length) return refuse('Choose what to adopt first.', groups.length ? [{ id: 'pick-0', text: 'Go to the list' }] : []);
		if (!/^\d+$/.test(limit.trim()) || Number(limit) < 1 || Number(limit) > 360) {
			limitError = 'A number of minutes from 1 to 360.';
			return refuse('The longest time down is a number of minutes from 1 to 360. Nothing was checked.', [{ id: 'a-limit', text: 'Go to the field' }]);
		}
		busy = true;
		status = 'Checking. Nothing is changed…';
		const was = project;
		try {
			plan = await runAction<Plan>('adopt.plan', input);
			if (project === was) project = plan.project; // what was typed meanwhile stays
			plannedFor = JSON.stringify({ ...input, project: plan.project });
			status = plan.ready ? 'It can be adopted. Read what would happen.' : 'It cannot be adopted as it is. Nothing was changed.';
			await tick();
			document.getElementById('plan-title')?.focus();
		} catch (err) {
			await refuse(err instanceof ApiError ? err.message : 'The check could not run.');
		} finally {
			busy = false;
		}
	}

	const at = (...parts: (string | number)[]) => parts.join('-');
	const adopted = (s: PlanService) => s.adopted && !leave[s.container_id];
	/** A tick belongs to what it says, not to its place: a statement that changed is asked again. */
	const statement = (id: string, d: NonNullable<PlanService['confirm']>[number]) => JSON.stringify([id, d.key, d.target ?? '', d.names ?? []]);

	/** The answers for the plan on screen, and what is still open. */
	function answers() {
		const out: Required<Pick<StartInput, 'confirm' | 'no_secret' | 'move' | 'variables' | 'web'>> = { confirm: [], no_secret: [], move: [], variables: [], web: [] };
		const open: { id: string; text: string }[] = [];
		for (const s of plan?.services ?? []) {
			if (!adopted(s)) continue;
			const id = s.container_id;
			for (const [i, d] of (s.confirm ?? []).entries()) {
				if (ticked[statement(id, d)]) out.confirm!.push({ container: id, key: d.key, target: d.target ?? '' });
				else open.push({ id: at(id, 't', i), text: `${s.container}: tick "${d.text}"` });
			}
			for (const c of s.commands ?? []) {
				const k = at(id, c.field);
				if (noSecret[k]) out.no_secret!.push({ container: id, field: c.field });
				else open.push({ id: at(k, 'ns'), text: `${s.container}: say that the ${fieldWord(c.field)} holds no secret` });
				for (const [arg] of c.args.entries()) {
					const hidden = (c.hidden ?? []).filter((h) => h.arg === arg);
					const places = hidden.length ? hidden.map((h) => h.part) : [-1];
					for (const part of places) {
						const m = at(k, arg, part);
						const variable = (move[m] ?? '').trim();
						if (variable) out.move!.push({ container: id, field: c.field, arg, ...(part < 0 ? {} : { part }), variable, plain: !!plain[m] });
						else if (part >= 0) open.push({ id: m, text: `${s.container}: name the variable for the hidden text in argument ${arg + 1} of the ${fieldWord(c.field)}` });
					}
				}
			}
			for (const v of s.variables ?? []) {
				if (v.state !== 'short') continue;
				const k = at(id, 'v', v.name);
				if (short[k]) out.variables!.push({ container: id, name: v.name, choice: short[k] });
				else open.push({ id: at(k, 'plain'), text: `${s.container}: choose what becomes of ${v.name}` });
			}
			if (web[id]) out.web!.push({ container: id, port: Number(web[id]) });
		}
		return { out, open };
	}

	async function adopt() {
		if (busy || !plan?.ready) return;
		if (stale) return refuse(`${STALE} Nothing was changed.`, [{ id: 'check-again', text: 'Check again' }]);
		const { out, open: missing } = answers();
		tried = missing.length > 0;
		if (tried) return refuse(`${missing.length} ${missing.length === 1 ? 'answer is' : 'answers are'} missing. Nothing was changed.`, missing);
		alert = null;
		links = [];
		const name = plan.project;
		const r = await dialog!.ask({
			title: `Adopt ${name}?`,
			lines: [`Adopting stops these containers: ${plan.services.filter(adopted).map((s) => s.container).join(', ')}.`, plan.downtime.text, 'The old containers are stopped and kept. Nothing is deleted. Commands are stored readable.', 'Your next step is a fresh authenticator code, if the last one is older than 5 minutes.'],
			label: `Type ${name} to confirm`,
			value: '',
			match: name,
			invalid: `Type ${name} exactly as shown.`,
			confirm: 'Stop the old app and adopt',
			confirmHint: 'The button works once the name above matches exactly.',
			danger: true
		});
		if (!r.ok) {
			status = 'Cancelled. Nothing was changed.';
			return;
		}
		busy = true;
		status = 'Sending…';
		try {
			await withStepUp(() => runAction('adopt.start', { ...planInput(), project: name, digest: plan!.digest, ...out }, undefined, name));
			await goto(`/adopt/${encodeURIComponent(name)}`);
		} catch (err) {
			if (err instanceof Cancelled) status = 'Cancelled. Nothing was changed.';
			else {
				const msg = err instanceof ApiError ? err.message : 'It could not be started.';
				await refuse(msg, /check again/i.test(msg) ? [{ id: 'check-again', text: 'Check again' }] : []);
			}
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>Adopt running containers · ServerDock</title>
</svelte:head>

<nav aria-label="Breadcrumb"><ol class="crumbs"><li><a href="/docker/containers">Docker</a></li><li aria-current="page">Adopt</li></ol></nav>
<div class="head">
	<div>
		<PageHeading>Adopt running containers</PageHeading>
		<p class="sub">Take over an app that already runs on this server. Its data is copied into new volumes; the old containers are stopped and kept. Nothing is deleted.</p>
	</div>
</div>

<div class="errors"><Alerts error={alert} {links} {status} bind:this={alerts} /></div>

<div class="stack narrow">
	{#if adoptions.length}
		<Card id="past" title="Adoptions">
			<ul class="plainlist" role="list">
				{#each adoptions as a (a.id)}
					<li><a href="/adopt/{a.project}">{a.project}</a> (from {a.source}): {a.stage}</li>
				{/each}
			</ul>
		</Card>
	{/if}

	<Card id="find" title="What runs here">
		{#if containers === undefined}
			<p>{unread ? 'The list of containers could not be read.' : 'Reading Docker…'}</p>
		{:else if !groups.length}
			<p>There is no container that ServerDock does not manage already.</p>
		{:else}
			<form onsubmit={check} novalidate data-hold={busy}>
				<fieldset class="picks">
					<legend>Choose an app or a stack</legend>
					{#each groups as g, i (g.label)}
						<label class="chk"><input type="checkbox" id="pick-{i}" bind:checked={chosen[g.label]} /> <span>{g.label}: {g.list.map((c) => `${c.name} (${c.state}, ${c.image})`).join(', ')}</span></label>
					{/each}
				</fieldset>
				<Field id="a-project" label="New project's name (optional before the check)" bind:value={project} autocomplete="off" />
				<Field id="a-limit" label="Longest time the app may be down, in minutes (1 to 360)" bind:value={limit} inputmode="numeric" autocomplete="off" error={limitError} />
				<div class="actions"><button type="submit" id="check-again" class="primary" aria-disabled={busy ? 'true' : undefined}>{plan ? 'Check again' : 'Check what would happen'}</button></div>
			</form>
		{/if}
	</Card>

	{#if plan}
		<section class="panel" aria-labelledby="plan-title">
			<div class="pad">
				<h2 id="plan-title" tabindex="-1">{plan.ready ? `What adopting ${plan.project} would do` : 'It cannot be adopted as it is'}</h2>
				{#if stale}<p><strong>{STALE}</strong></p>{/if}
				<p><strong>{plan.downtime.text}</strong></p>
				<p>{COMMANDS_READABLE}</p>
				{#each plan.warnings ?? [] as w (w)}<p><strong>Warning:</strong> {w}</p>{/each}
				{#if plan.refused?.length}
					<h3>What blocks it</h3>
					<ul>{#each plan.refused as f, i (i)}<li><code>{f.field}</code>: {f.reason}</li>{/each}</ul>
				{/if}

				{#each plan.services as s (s.container_id)}
					{@const id = s.container_id}
					<section class="svc" aria-labelledby="{id}-h">
						<h3 id="{id}-h">{s.container}{s.name && s.name !== s.container ? ` becomes ${plan.project}/${s.name}` : ''}</h3>
						<p>{s.running ? 'Running' : 'Stopped'}. Image <code>{s.image ?? 'not read'}</code>{s.changed_files < 0 ? '. Whether files changed inside the container is not known; such files are not copied' : s.changed_files > 0 ? `. ${s.changed_files}${s.changed_files_more ? ' or more' : ''} files changed inside the container are not copied` : ''}.</p>
						{#if s.refused?.length}
							<h4>What blocks it</h4>
							<ul>{#each s.refused as f, i (i)}<li><code>{f.field}</code>: {f.reason}</li>{/each}</ul>
						{/if}
						<label class="chk"><input type="checkbox" bind:checked={leave[id]} /> <span>Leave {s.container} alone (then check again)</span></label>
						{#if s.name_needed || names[id] !== undefined}
							<Field id="{id}-name" label="Name of the service made from {s.container}" bind:value={() => names[id] ?? '', (v) => (names[id] = v)} autocomplete="off" hint="Then check again." />
						{/if}
						{#if adopted(s)}
							{#if s.mounts?.length}
								<h4>Data that is copied</h4>
								<ul>{#each s.mounts as m (m.target)}<li><code>{m.source}</code> at <code>{m.target}</code>: {m.kind === 'file' ? 'a config file' : `${m.kind}, ${size(m.bytes)}${m.new_volume ? `, into the new volume ${m.new_volume}` : ''}`}</li>{/each}</ul>
							{/if}
							{#if s.variables?.length}
								<p>Variables, stored as secrets: {s.variables.filter((v) => v.state === 'secret').map((v) => v.name).join(', ') || 'none'}.{#if s.variables.some((v) => v.state === 'from_image')}{' '}Set by the image, so left out: {s.variables.filter((v) => v.state === 'from_image').map((v) => v.name).join(', ')}.{/if}</p>
								{#each s.variables.filter((v) => v.state === 'short') as v (v.name)}
									<fieldset>
										<legend>{s.container}: {v.name} is under 8 characters, too short to be a secret</legend>
										<label class="chk"><input type="radio" id={at(id, 'v', v.name, 'plain')} name={at(id, 'v', v.name)} value="plain" {...marked(at(id, 'v', v.name, 'plain'))} bind:group={short[at(id, 'v', v.name)]} /> <span>Store it in plain text</span></label>
										<label class="chk"><input type="radio" name={at(id, 'v', v.name)} value="leave" {...marked(at(id, 'v', v.name, 'plain'))} bind:group={short[at(id, 'v', v.name)]} /> <span>Leave it out</span></label>
										{#if open.has(at(id, 'v', v.name, 'plain'))}<p class="error" id="{at(id, 'v', v.name, 'plain')}-error">Choose one of the two.</p>{/if}
									</fieldset>
								{/each}
							{/if}
							{#each s.commands ?? [] as c (c.field)}
								{@const k = at(id, c.field)}
								<fieldset>
									<legend>{s.container}: {fieldWord(c.field)}{c.shell ? ' (a shell line)' : ''}</legend>
									<ol class="args">{#each c.args as arg, n (n)}<li><code>{arg}</code></li>{/each}</ol>
									{#each c.args as _, arg (arg)}
										{@const hidden = (c.hidden ?? []).filter((h) => h.arg === arg)}
										{#each hidden.length ? hidden : [{ arg, part: -1, name: '' }] as h (h.part)}
											{@const m = at(k, arg, h.part)}
											<Field id={m} label={h.part < 0 ? `Move argument ${arg + 1} to a variable named (optional)` : `Variable for the hidden text${h.name ? ` after ${h.name}` : ''} in argument ${arg + 1}`} bind:value={() => move[m] ?? '', (v) => (move[m] = v)} autocomplete="off" error={open.has(m) ? 'Name the variable for the hidden text.' : undefined} />
											{#if move[m]?.trim()}<label class="chk"><input type="checkbox" bind:checked={plain[m]} /> <span>That text is under 8 characters: store it as a plain variable</span></label>{/if}
										{/each}
									{/each}
									<label class="chk"><input type="checkbox" id={at(k, 'ns')} bind:checked={noSecret[k]} {...marked(at(k, 'ns'))} /> <span>What the {fieldWord(c.field)} of {s.container} still shows holds no secret</span></label>
									{#if open.has(at(k, 'ns'))}<p class="error" id="{at(k, 'ns')}-error">Not answered yet.</p>{/if}
								</fieldset>
							{/each}
							{#if s.ports?.length}
								<h4>Published ports, not carried over</h4>
								<ul>{#each s.ports as p, i (i)}<li>{p.host_ip ? `${p.host_ip}:` : ''}{p.host_port || 'no port'} to container port {p.container_port}/{p.protocol}{p.ports_card ? '; you can open it on the service’s Ports card' : ''}.{#if p.warning}{' '}<strong>{p.warning}</strong>{/if}</li>{/each}</ul>
								{#if s.ports.some((p) => p.web_address)}
									<div class="field">
										<label for="{id}-web">Port of {s.container} that a domain will reach</label>
										<select id="{id}-web" bind:value={() => web[id] ?? '', (v) => (web[id] = v)}>
											<option value="">None: not public</option>
											{#each s.ports.filter((p) => p.web_address) as p, i (i)}<option value={String(p.container_port)}>{p.container_port}</option>{/each}
										</select>
									</div>
								{/if}
							{/if}
							{#each s.confirm ?? [] as d, i (i)}
								<label class="chk"><input type="checkbox" id={at(id, 't', i)} bind:checked={ticked[statement(id, d)]} {...marked(at(id, 't', i))} /> <span>{s.container}: {d.text}{d.target ? `: ${d.target}` : ''}{d.names?.length ? ` (${d.names.join(', ')})` : ''}</span></label>
								{#if open.has(at(id, 't', i))}<p class="error" id="{at(id, 't', i)}-error">Not answered yet.</p>{/if}
							{/each}
						{/if}
						{#if s.notes?.length}<ul>{#each s.notes as f, i (i)}<li><code>{f.field}</code>: {f.reason}</li>{/each}</ul>{/if}
					</section>
				{/each}

				<!-- A container the person leaves alone is no longer in the plan: its tick stays here, to take back. -->
				{#each (containers ?? []).filter((c) => leave[c.id] && !plan!.services.some((s) => s.container_id === c.id)) as c (c.id)}
					<label class="chk"><input type="checkbox" bind:checked={leave[c.id]} /> <span>Leave {c.name} alone (then check again)</span></label>
				{/each}
				{#if plan.left_alone?.length}
					<h3>Left alone</h3>
					<ul>{#each plan.left_alone as l (l.container)}<li>{l.container}: {l.reason}</li>{/each}</ul>
				{/if}
				{#if plan.unreachable?.length}
					<h3>Who will not reach whom</h3>
					<ul>{#each plan.unreachable as u (u)}<li>{u}</li>{/each}</ul>
				{/if}
				<h3>What stays behind</h3>
				<ul>{#each plan.not_carried as n (n)}<li>{n}</li>{/each}</ul>
				{#if plan.by_hand.length}
					<h3>The old app by hand</h3>
					<p>These start the old containers again without ServerDock.</p>
					<!-- svelte-ignore a11y_no_noninteractive_tabindex (it scrolls sideways) -->
					<pre tabindex="0" role="region" aria-label="Commands that start the old containers">{plan.by_hand.join('\n')}</pre>
				{/if}
				{#if plan.ready}
					{#if stale}<p id="stale-here">{STALE}</p>{/if}
					<div class="actions"><button type="button" class="primary" onclick={adopt} aria-disabled={busy || stale ? 'true' : undefined} aria-describedby={stale ? 'stale-here' : undefined}>Adopt {plan.project}…</button></div>
				{:else}
					<p>Nothing was changed. Deal with what blocks it, or leave a container alone, then check again.</p>
				{/if}
			</div>
		</section>
	{/if}
</div>

<FormDialog bind:this={dialog} />
<StepUpDialog bind:this={stepUp} />

<style>
	.pad {
		padding: 1rem min(1.125rem, 6vw) 1.125rem;
		overflow-wrap: anywhere;
	}
	.picks,
	fieldset {
		min-width: 0;
		margin: 0 0 1rem;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.chk input {
		flex: none;
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.chk span {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.svc {
		border-top: 1px solid var(--line);
		margin-top: 1rem;
	}
	.errors :global(li a) {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.plainlist {
		padding-left: 0;
		list-style: none;
		overflow-wrap: anywhere;
	}
	pre {
		max-width: 100%;
		overflow-x: auto;
		overflow-wrap: normal;
	}
</style>
