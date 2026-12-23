<script lang="ts">
	// Adding the authenticator app (setup and joining): the QR code, the same key as text, and the code it shows.
	import type { Enrollment } from './api';
	import OtpInput from './OtpInput.svelte';
	import Qr from './Qr.svelte';
	type Props = { enrollment: Enrollment; username: string; code: string; error?: string; submit: string; oncopy: (text: string, what: string) => void };
	let { enrollment, username, code = $bindable(), error, submit, oncopy }: Props = $props();
	const grouped = $derived(enrollment.secret.replace(/\s/g, '').replace(/(.{4})/g, '$1 ').trim());
</script>

<p>Any app that shows 6-digit codes works, including most password managers.</p>
<div class="enroll">
	<Qr text={enrollment.otpauth_uri} label="QR code for your authenticator app. It holds the same key as the text below." />
	<ol class="howto">
		<li>In your app, add an account and scan this QR code.</li>
		<li>Can't scan? Type the key below instead.</li>
		<li>Enter the 6-digit code the app shows.</li>
	</ol>
</div>
<p id="key-label" class="hint">Setup key for {username}</p>
<div class="codeblock" role="group" aria-labelledby="key-label">
	<code>{grouped}</code>
	<button type="button" onclick={() => oncopy(enrollment.secret, 'Key')}>Copy key</button>
</div>
<p class="hint">Clipboard history apps may keep a copy of what you copy here. Typing the key into your app is safer.</p>
<p>
	On this device? <a href={enrollment.otpauth_uri}>Open in authenticator app on this device</a>
</p>
<OtpInput id="code" label="Code from your authenticator" bind:value={code} invalid={!!error} describedby={error ? 'code-error code-hint' : 'code-hint'} />
{#if error}<p id="code-error" class="error center">{error}</p>{/if}
<p id="code-hint" class="hint center">Nothing is sent until you press {submit}.</p>

<style>
	.enroll {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr);
		gap: 1rem;
		align-items: start;
	}
	.howto {
		display: grid;
		gap: 0.5rem;
		padding-left: 1.25rem;
		margin: 0;
	}
	@media (max-width: 30rem) {
		.enroll {
			grid-template-columns: 1fr;
		}
	}
</style>
