<script lang="ts">
	import { untrack, tick } from 'svelte';
	import Dialog from '../../Dialog.svelte';
	import Field from '../../Field.svelte';
	import { ui } from './ui.svelte';
	import { add, find, networksOf, remove, say, shop, stop, type Kind } from './state.svelte';

	let dialog: Dialog | undefined = $state();
	let name = $state('');
	let choice = $state('');
	let error = $state('');
	let picked: string[] = $state([]);
	const spec = $derived(ui.spec);
	const svc = $derived(spec ? find(spec.name) : undefined);

	const titles = () => {
		const n = spec?.name ?? '';
		return {
			logs: `Logs of ${n}`,
			terminal: `Terminal in ${n}`,
			'service-vars': `Variables of ${n}`,
			'service-networks': `Networks of ${n}`,
			website: 'Open website',
			stop: `Stop ${n}?`,
			delete: `Delete ${n}?`,
			create: { Application: 'New application', Database: 'New database', Compose: 'New Compose app', Template: 'Start from a template', Import: 'Import' }[n] ?? 'Create'
		}[spec?.kind ?? 'logs'];
	};

	$effect(() => {
		if (!ui.asked) return;
		untrack(() => {
			name = '';
			error = '';
			choice = spec?.name === 'Database' ? 'Postgres 17' : spec?.name === 'Template' ? 'ghost' : 'git';
			picked = shop.networks.filter((n) => n.members.includes(spec?.name ?? '')).map((n) => n.name);
			void tick().then(() => dialog?.open());
		});
	});

	const logs = $derived(
		svc?.state === 'failed'
			? ['12:04:11 starting mailer 1.1', '12:04:11 reading MAIL_HOST', '12:04:12 error: MAIL_HOST is not set', '12:04:12 exited with code 1']
			: svc?.state === 'stopped'
				? ['12:00:02 received stop signal', '12:00:03 stopped']
				: [`12:04:11 ${spec?.name} listening on port ${svc?.port || 'none'}`, '12:04:40 health check passed', '12:05:02 handled 214 requests, 0 errors']
	);

	function create(e: SubmitEvent) {
		e.preventDefault();
		const what = spec?.name;
		if (what === 'Import') return dialog?.close();
		const n = (what === 'Template' ? choice : name).trim();
		if (!/^[a-z][a-z0-9-]{0,29}$/.test(n)) return void (error = 'Use lower case letters, digits and dashes, starting with a letter.');
		if (find(n)) return void (error = `There is already a service called ${n}.`);
		const kind: Kind = what === 'Database' ? (choice.startsWith('Redis') ? 'cache' : 'database') : choice === 'git' ? 'git' : 'image';
		add(n, kind, what === 'Database' ? choice : what === 'Compose' ? 'Compose app' : what === 'Template' ? 'Template' : choice === 'git' ? 'Built from Git' : 'Image');
		dialog?.close();
	}
	function saveNetworks(e: SubmitEvent) {
		e.preventDefault();
		const n = spec!.name;
		for (const net of shop.networks) {
			const want = picked.includes(net.name);
			if (want !== net.members.includes(n)) net.members = want ? [...net.members, n] : net.members.filter((m) => m !== n);
		}
		say(`Networks of ${n} saved. They apply now, without a restart.`);
		dialog?.close();
	}
	function confirm(e: SubmitEvent) {
		e.preventDefault();
		const n = spec!.name;
		if (spec!.kind === 'stop') stop(n);
		else if (name.trim() !== n) return void (error = `Type ${n} exactly as shown.`);
		else remove(n);
		dialog?.close();
	}
</script>

<Dialog bind:this={dialog} title={titles() ?? ''} headingFirst={spec?.kind !== 'create'}>
	{#if spec?.kind === 'logs'}
		<pre class="codeblock"><code>{logs.join('\n')}</code></pre>
		<div class="actions"><button type="button" onclick={() => dialog?.close()}>Close</button></div>
	{:else if spec?.kind === 'terminal'}
		<pre class="codeblock"><code>{spec.name}:/app$</code></pre>
		<p class="note">In the preview nothing can be typed. The real terminal opens in the container.</p>
		<div class="actions"><button type="button" onclick={() => dialog?.close()}>Close</button></div>
	{:else if spec?.kind === 'service-vars'}
		{@const used = [...shop.projectVars.map((v) => ({ v, from: 'project' })), ...shop.envVars.map((v) => ({ v, from: 'environment' }))].filter((x) => x.v.usedBy.includes(spec.name))}
		{#if used.length}
			<ul class="plain" role="list">{#each used as x (x.v.name)}<li><code>{x.v.name}</code><span>from the {x.from}</span></li>{/each}</ul>
		{:else}<p>{spec.name} uses no project or environment variable.</p>{/if}
		<div class="actions"><a class="button" href="/preview/project/variables" onclick={() => dialog?.close()}>Open variables</a><button type="button" onclick={() => dialog?.close()}>Close</button></div>
	{:else if spec?.kind === 'service-networks'}
		<form onsubmit={saveNetworks}>
			<p>A service reaches the services that share a network with it.</p>
			{#each shop.networks as n (n.name)}
				<label class="chk"><input type="checkbox" value={n.name} bind:group={picked} /> <span>{n.name} <small>{n.members.join(', ') || 'empty'}</small></span></label>
			{/each}
			{#if !picked.length}<p class="note">With no network of its own, {spec.name} stays in the project network.</p>{/if}
			{#if !shop.networks.length}<p class="note">This project has no network of its own yet.</p>{/if}
			<p class="hint">Joining and leaving apply at once, without a restart.</p>
			<div class="actions"><button type="button" onclick={() => dialog?.close()}>Cancel</button><button type="submit" class="primary">Save networks</button></div>
		</form>
	{:else if spec?.kind === 'website'}
		<p>This would open <code>https://{svc?.domains.find((d) => d.on)?.name}</code> in a new tab. The preview has no real website.</p>
		<div class="actions"><button type="button" onclick={() => dialog?.close()}>Close</button></div>
	{:else if spec?.kind === 'stop'}
		<form onsubmit={confirm}>
			<p>{spec.name} stops answering until you start it again. Its data and settings stay.</p>
			{#if networksOf(spec.name).length}<p class="note">Services that use it get errors meanwhile.</p>{/if}
			<div class="actions"><button type="button" onclick={() => dialog?.close()}>Cancel</button><button type="submit" class="danger-confirm">Stop {spec.name}</button></div>
		</form>
	{:else if spec?.kind === 'delete'}
		<form onsubmit={confirm} novalidate>
			<p>This removes {spec.name}, its containers and its settings from {shop.env}. It cannot be undone.</p>
			<Field id="del-name" label="Type {spec.name} to confirm" bind:value={name} {error} />
			<div class="actions"><button type="button" onclick={() => dialog?.close()}>Cancel</button><button type="submit" class="danger-confirm">Delete {spec.name}</button></div>
		</form>
	{:else if spec?.kind === 'create'}
		<form onsubmit={create} novalidate>
			{#if spec.name === 'Import'}
				<p>Import brings apps from Dokploy, Coolify or another ServerDock. It has its own screens, which come later in this preview.</p>
				<div class="actions"><button type="button" onclick={() => dialog?.close()}>Close</button></div>
			{:else}
				{#if spec.name === 'Application'}
					<fieldset>
						<legend>Source</legend>
						<label class="chk"><input type="radio" value="git" bind:group={choice} /> Git repository</label>
						<label class="chk"><input type="radio" value="image" bind:group={choice} /> Docker image</label>
					</fieldset>
				{:else if spec.name === 'Database'}
					<div class="field"><label for="c-db">Database</label><select id="c-db" bind:value={choice}><option>Postgres 17</option><option>MariaDB 11</option><option>MongoDB 8</option><option>Redis 8</option></select></div>
				{:else if spec.name === 'Template'}
					<div class="field"><label for="c-t">Template</label><select id="c-t" bind:value={choice}><option value="ghost">Ghost, a blog</option><option value="umami">Umami, website statistics</option><option value="n8n">n8n, automation</option></select></div>
				{:else}
					<div class="field"><label for="c-c">Compose file</label><textarea id="c-c" rows="6" spellcheck="false" value={'services:\n  app:\n    image: nginx:1.29'}></textarea></div>
				{/if}
				{#if spec.name !== 'Template'}<Field id="c-name" label="Name" bind:value={name} {error} hint="Other services use this name to reach it." />{:else if error}<p class="error">{error}</p>{/if}
				<p class="note">It is added to {shop.env}. Nothing runs until you deploy it.</p>
				<div class="actions"><button type="button" onclick={() => dialog?.close()}>Cancel</button><button type="submit" class="primary">Create {spec.name.toLowerCase()}</button></div>
			{/if}
		</form>
	{/if}
</Dialog>

<style>
	.actions {
		justify-content: flex-end;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
	}
	.chk small {
		display: block;
		color: var(--faint);
	}
	fieldset {
		margin: 0 0 1rem;
		padding: 0;
		border: 0;
	}
	legend {
		padding: 0;
		font-weight: 600;
	}
	.plain {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.plain li {
		display: flex;
		justify-content: space-between;
		gap: 1rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.plain span {
		color: var(--faint);
	}
</style>
