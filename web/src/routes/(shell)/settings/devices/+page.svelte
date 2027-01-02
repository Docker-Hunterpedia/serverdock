<script lang="ts">
	// Settings > Devices (plan 0047, 47-E): this browser first, then the person's other devices.
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Field from '../../../../lib/Field.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { ApiError, runAction } from '../../../../lib/api';
	import { isAdmin } from '../../../../lib/me.svelte';
	import { Blocked, NeedsCertificate, PROVIDERS, confirmThisBrowser, errorWords, forgetThisBrowser, guessLabel, support, switchOn, type Confirmed, type Device, type Devices, type Support } from '../../../../lib/push';
	import { absolute } from '../../../../lib/time';

	let can: Support = $state(support());
	let list: Devices | undefined = $state();
	/** This browser's subscription as the server knows it; undefined: it holds none. */
	let here: Confirmed | undefined = $state();
	let loadFailed = $state(false);
	let error: string | null = $state(null);
	let status = $state('');
	let label = $state(guessLabel());
	let labelError = $state('');
	let showNames = $state(false);
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let gone = false;
	let unknown = $state(false);

	const on = $derived(here?.state === 'on' && !!list?.devices?.some((d) => d.id === here?.id));
	/** This browser's device first. */
	const devices = $derived([...(list?.devices ?? [])].sort((a, b) => Number(b.id === here?.id) - Number(a.id === here?.id)));

	onMount(() => void load());
	onDestroy(() => {
		gone = true;
		confirmDialog?.close();
	});

	async function load() {
		loadFailed = false;
		try {
			unknown = false;
			const ask = (again = false) => confirmThisBrowser(again).catch(() => void (unknown = true));
			here = (await ask()) || undefined;
			list = await runAction<Devices>('push.devices');
			// The page asks once; a device that is gone since then is asked about again.
			if (here?.id && !list.devices?.some((d) => d.id === here?.id)) here = (await ask(true)) || undefined;
		} catch (e) {
			if (gone) return;
			loadFailed = true;
			await fail(e instanceof ApiError ? e.message : 'The devices could not be read.');
		}
	}

	async function fail(message: string) {
		status = '';
		error = message;
		await tick();
		alerts?.focus();
	}

	/** One change at a time; the list is read again after it, and the focus stays on the page. */
	async function change(saying: string, done: () => string, fn: () => Promise<unknown>) {
		if (busy) return;
		busy = true;
		error = null;
		status = saying;
		try {
			await fn();
			await load();
			if (!error) status = done();
		} catch (e) {
			if (e instanceof Blocked) {
				// A prompt that was only dismissed blocks nothing: the browser can ask again.
				can = support();
				await fail(can === 'possible' ? 'Notifications were not allowed. Nothing was changed. Press Switch on to be asked again.' : 'Your browser did not allow notifications. Nothing was changed.');
			} else if (e instanceof NeedsCertificate) {
				can = 'certificate';
				await fail('Your browser does not trust the certificate of this address. Nothing was changed.');
			} else {
				await load();
				await fail(e instanceof ApiError ? e.message : 'Your browser could not switch notifications on. Nothing was changed.');
			}
		} finally {
			busy = false;
			await tick();
			if (!gone && (!document.activeElement || document.activeElement === document.body)) document.getElementById('c-this-title')?.focus();
		}
	}

	async function turnOn(e: SubmitEvent) {
		e.preventDefault();
		labelError = label.trim() && label.trim().length <= 60 ? '' : 'A name of 1 to 60 characters.';
		if (labelError) {
			await tick();
			document.getElementById('push-label')?.focus();
		}
		if (labelError || !list?.public_key) return;
		const key = list.public_key;
		await change('Switching on…', () => 'This device gets your alerts now.', () => switchOn(key, label.trim(), showNames));
	}

	/** The box says what the server holds: also after a refusal, and when another change was still running. */
	async function names(d: Device, box: HTMLInputElement) {
		const show = box.checked;
		await change('Saving…', () => (show ? `Messages to ${d.label} name the app.` : `Messages to ${d.label} name no app.`), () => runAction('push.update', { id: d.id, show_names: show }));
		box.checked = !!list?.devices?.find((x) => x.id === d.id)?.show_names;
	}

	async function again() {
		error = null;
		await load();
		await tick();
		document.getElementById(list ? 'c-this-title' : 'load-again')?.focus();
	}

	async function test(d: Device) {
		let outcome = '';
		await change('Sending a test…', () => (outcome === 'accepted' ? `The test message to ${d.label} was accepted by ${PROVIDERS[d.provider] ?? d.provider}. It should appear on the device.` : ''), async () => {
			outcome = (await runAction<{ outcome: string }>('push.test', { id: d.id })).outcome;
		});
		if (outcome && outcome !== 'accepted') await fail(outcome === 'gone' ? `${d.label} no longer exists at its push service and was removed.` : `The test to ${d.label} did not arrive: ${errorWords(outcome)}.`);
	}

	/** After a removal the focus goes to the heading nearest the button that was used. */
	async function remove(d: Device, back = 'c-devices-title') {
		const mine = d.id === here?.id;
		// From "This device" the question says what its button said.
		const [title, confirm] = back === 'c-this-title' ? [`Switch off alerts on ${d.label}?`, 'Switch off'] : [`Remove ${d.label}?`, 'Remove device'];
		if (!(await confirmDialog?.ask({ title, lines: [`No more alerts are sent to it.${mine ? ' This is the device you are using.' : ''}`], confirm }))) return;
		await change('Removing…', () => `${d.label} was removed.`, async () => {
			await runAction('push.remove', { id: d.id });
			if (mine) await forgetThisBrowser();
		});
		if (!list?.devices?.some((x) => x.id === d.id)) document.getElementById(back)?.focus();
	}
</script>

<SettingsSection section="Devices" description="Get alerts on your phone or in a browser." />
<Alerts bind:this={alerts} {status} {error} />
<ConfirmDialog bind:this={confirmDialog} />

{#if !list}
	<p class="note">{#if loadFailed}<span aria-hidden="true">◌</span> Status unknown: the devices could not be read.{:else}Loading the devices…{/if}</p>
	{#if loadFailed}<div class="actions"><button type="button" id="load-again" onclick={() => void again()}>Try again</button></div>{/if}
{:else}
	<div class="stack narrow">
		<Card subpage id="c-this" title="This device" testid="card-this-device">
			{#if list.key_problem}
				<p class="warn"><StatusIcon name="warn" /> Messages cannot be sent: {list.key_problem}.</p>
			{:else if can === 'homescreen'}
				<p>On an iPhone or iPad, alerts work only for ServerDock on the Home Screen (iOS 16.4 or newer):</p>
				<ol>
					<li>Open this panel in Safari and tap Share.</li>
					<li>Tap "Add to Home Screen".</li>
					<li>Open ServerDock from the Home Screen, sign in, and come back to this page.</li>
				</ol>
			{:else if can === 'certificate'}
				<p>Alerts need a certificate that your browser trusts. {#if isAdmin()}<a href="/settings/panel">Set the domain of this panel</a>.{:else}An administrator can set the domain of this panel.{/if}</p>
			{:else if can === 'unsupported'}
				<p>This browser cannot receive alerts.</p>
			{:else if can === 'blocked'}
				<p><StatusIcon name="warn" /> Notifications are blocked in your browser for this site. Allow them in the browser's settings, then reload this page.</p>
			{:else if on}
				{const mine = $derived(devices.find((d) => d.id === here?.id))}
				<p><StatusIcon name="ok" /> This device gets your alerts.</p>
				{#if mine}<div class="actions"><button type="button" onclick={() => void remove(mine, 'c-this-title')}>Switch off on this device</button></div>{/if}
			{:else}
				{#if unknown}
					<p class="warn"><span aria-hidden="true">◌</span> Status unknown: whether this browser already gets your alerts could not be checked. Reload the page to check again.</p>
				{:else if here?.state === 'moved'}
					<p class="warn"><StatusIcon name="warn" /> The address of the panel changed. Switch on again.</p>
				{:else if here}
					<p class="warn"><StatusIcon name="warn" /> ServerDock no longer sends to this browser: it was removed, after a sign-out, a reset or 60 days of errors. Switch it on again.</p>
				{/if}
				<form onsubmit={turnOn} novalidate data-hold={busy}>
					<Field id="push-label" label="Name of this device" bind:value={label} error={labelError} autocomplete="off" />
					<label class="chk"><input type="checkbox" bind:checked={showNames} /> Show app names in the messages</label>
					<p class="hint">A message is read on a locked screen. Without names it says, for example, "A deploy failed".</p>
					<p class="hint">Messages go through your browser's push service (Google, Apple, Mozilla or Microsoft), encrypted: it sees the address, the time and the size. Only urgent alerts are sent.</p>
					<div class="actions"><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Switch on</button></div>
				</form>
			{/if}
		</Card>

		<Card subpage id="c-devices" title="Your devices" testid="card-devices">
			{#if devices.length === 0}
				<p>No device gets your alerts yet.</p>
			{:else}
				<ul class="devices" role="list">
					{#each devices as d (d.id)}
						<li>
							<p class="brk"><strong><bdi>{d.label}</bdi></strong>{d.id === here?.id ? ' (this device)' : ''}, through {PROVIDERS[d.provider] ?? d.provider}</p>
							<p class="hint">Added {absolute(d.created_at)}. {d.last_ok_at ? `Last message accepted ${absolute(d.last_ok_at)}.` : 'No message was accepted yet.'}</p>
							{#if d.last_error}<p class="warn"><StatusIcon name="warn" /> Last error, {absolute(d.last_error_at)}: {errorWords(d.last_error)}.</p>{/if}
							{#if d.moved}<p class="warn"><StatusIcon name="warn" /> Made on another address of the panel: switch on again on that device.</p>{/if}
							<label class="chk"><input type="checkbox" checked={d.show_names} onchange={(e) => void names(d, e.currentTarget)} /> Show app names<span class="sr"> on {d.label}</span></label>
							<div class="actions">
								<button type="button" onclick={() => void test(d)}>Send a test<span class="sr"> to {d.label}</span></button>
								<button type="button" onclick={() => void remove(d)}>Remove<span class="sr"> {d.label}</span></button>
							</div>
						</li>
					{/each}
				</ul>
			{/if}
		</Card>
	</div>
{/if}

<style>
	.devices {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.devices > li {
		border-top: 1px solid var(--field);
		padding-block: 0.5rem;
	}
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	@media (max-width: 56.24rem) {
		.devices > li:first-child {
			border-top: 0;
			padding-top: 0;
		}
	}
</style>
