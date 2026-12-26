<script lang="ts">
	// "Create project": a name, then the project's empty board. The server has no empty projects: a project is saved with its
	// first service, and this says so.
	import { goto } from '$app/navigation';
	import Dialog from './Dialog.svelte';
	import Field from './Field.svelte';
	import { newProjectPath, projectPath } from './nav';

	let { taken }: { taken: string[] } = $props();
	let dialog: Dialog | undefined = $state();
	let name = $state('');
	let error = $state('');
	export const open = () => dialog?.open();

	function submit(e: SubmitEvent) {
		e.preventDefault();
		const n = name.trim();
		if (!/^[a-z][a-z0-9-]{0,29}$/.test(n) || n.endsWith('-')) error = 'Use 1 to 30 lowercase letters, digits or -, starting with a letter.';
		else if (taken.includes(n)) error = `There is already a project called ${n}.`;
		if (error) return void document.getElementById('np-name')?.focus();
		dialog?.close();
		void goto(newProjectPath(n));
	}
</script>

<Dialog bind:this={dialog} title="Create project" describedby="np-lead" onclose={() => ([name, error] = ['', ''])}>
	<form novalidate onsubmit={submit} oninput={() => (error = '')}>
		<p id="np-lead">A project holds the services that belong together, such as an app, its API and its database. They reach each other by name.</p>
		<Field id="np-name" label="Project name" bind:value={name} {error} autocomplete="off" hint="For example shop. It is saved with its first service, which you add next." />
		{#if taken.includes(name.trim())}<p><a href={projectPath(name.trim())}>Open {name.trim()}</a></p>{/if}
		<div class="actions">
			<button type="submit" class="primary">Create project</button>
			<button type="button" onclick={() => dialog?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>
