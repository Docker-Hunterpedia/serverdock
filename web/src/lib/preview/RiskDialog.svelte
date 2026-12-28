<script lang="ts" module>
	export type Risk = {
		/** Names the action and the server. */
		title: string;
		happens: string;
		/** What stays as it is. */
		keeps?: string;
		/** The button: it repeats the action. */
		confirm: string;
		/** false: a plain question, no code. */
		code?: boolean;
		/** A name that must be typed exactly. */
		typed?: string;
		danger?: boolean;
		/** Exact rules or commands to read first. */
		lines?: string[];
	};
</script>

<script lang="ts">
	// The one dialog for a risky action (S7): what happens, what does not, and a code from the authenticator app.
	import { tick } from 'svelte';
	import Dialog from '../Dialog.svelte';
	import Field from '../Field.svelte';
	import OtpInput from '../OtpInput.svelte';

	let dialog: Dialog | undefined = $state();
	let spec: Risk = $state({ title: '', happens: '', confirm: '' });
	let code = $state('');
	let typed = $state('');
	let codeError = $state('');
	let typedError = $state('');
	let codeEl: HTMLInputElement | undefined = $state();
	let typedEl: HTMLInputElement | undefined = $state();
	let answer: ((ok: boolean) => void) | undefined;
	const uid = $props.id();
	const needsCode = $derived(spec.code !== false);

	export function ask(r: Risk): Promise<boolean> {
		answer?.(false);
		spec = r;
		code = typed = codeError = typedError = '';
		dialog?.open();
		return new Promise((res) => (answer = res));
	}
	async function submit(e: SubmitEvent) {
		e.preventDefault();
		typedError = spec.typed && typed.trim() !== spec.typed ? `Type ${spec.typed} exactly as shown.` : '';
		codeError = needsCode && code.length !== 6 ? 'Enter the 6 digits from your authenticator app.' : '';
		if (typedError || codeError) {
			await tick();
			(typedError ? typedEl : codeEl)?.focus();
			return;
		}
		const res = answer;
		answer = undefined;
		dialog?.close();
		res?.(true);
	}
	function closed() {
		code = '';
		answer?.(false);
		answer = undefined;
	}
</script>

<Dialog bind:this={dialog} title={spec.title} onclose={closed} headingFirst>
	<form onsubmit={submit} novalidate>
		<p>{spec.happens}</p>
		{#if spec.keeps}<p class="note">{spec.keeps}</p>{/if}
		{#if spec.lines}<pre class="codeblock"><code>{spec.lines.join('\n')}</code></pre>{/if}
		{#if spec.typed}<Field id="{uid}-name" label="Type {spec.typed} to confirm" bind:value={typed} bind:el={typedEl} error={typedError} />{/if}
		{#if needsCode}
			<div class="otp-wrap"><OtpInput id="{uid}-code" label="6-digit code" bind:value={code} bind:el={codeEl} invalid={!!codeError} describedby="{uid}-code-msg" /></div>
			<p id="{uid}-code-msg" class={codeError ? 'error center' : 'hint center'}>{codeError || 'From your authenticator app. In this preview any 6 digits work.'}</p>
		{/if}
		<div class="actions">
			<button type="button" onclick={() => dialog?.close()}>Cancel</button>
			<button type="submit" class={spec.danger ? 'danger-confirm' : 'primary'}>{spec.confirm}</button>
		</div>
	</form>
</Dialog>

<style>
	.otp-wrap {
		max-width: 22rem;
		margin: 0 auto;
	}
	.otp-wrap :global(label) {
		text-align: center;
	}
	.otp-wrap :global(.field) {
		margin: 0;
	}
	.center {
		margin: 0.5rem 0 0;
		text-align: center;
	}
	pre {
		white-space: pre-wrap;
	}
	.actions {
		justify-content: flex-end;
	}
</style>
