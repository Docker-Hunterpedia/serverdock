<script lang="ts">
	// Settings > Backups (plan 0008): the S3 target database backups go to. The secret key is sealed with the master
	// key and never shown or returned; Save keeps it unless a new one is typed. Test writes, reads and deletes a small object.
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, withStepUp } from '../../../../lib/api';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import Field from '../../../../lib/Field.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import SettingsNav from '../../../../lib/SettingsNav.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { DATABASES_DOCS_URL, type Target, type TargetInput, type TargetTest } from '../../../../lib/databases';
	import { loadErrorMessage } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';

	let target: Target | undefined = $state();
	let loadError: string | null = $state(null);
	let status = $state('');
	let alert: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let busy = $state(false);

	let endpoint = $state('');
	let region = $state('');
	let bucket = $state('');
	let prefix = $state('');
	let accessKey = $state('');
	let secretKey = $state('');
	let pathStyle = $state(true);
	let allowHTTP = $state(false);
	let allowPrivate = $state(false);
	let errors: Record<string, string> = $state({});

	function fill(t: Target) {
		endpoint = t.endpoint ?? '';
		region = t.region ?? '';
		bucket = t.bucket ?? '';
		prefix = t.prefix ?? '';
		accessKey = t.access_key ?? '';
		pathStyle = t.configured ? t.path_style : true;
		allowHTTP = t.allow_http;
		allowPrivate = t.allow_private;
		secretKey = '';
	}

	async function load() {
		try {
			target = await runAction<Target>('backups.target_get', {});
			fill(target);
			loadError = null;
		} catch (e) {
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		}
	}
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask('to save the S3 target', 'Save'));
		void load();
	});
	onDestroy(() => setStepUpHandler(undefined));

	const LABELS: Record<string, string> = { endpoint: 'Endpoint', region: 'Region', bucket: 'Bucket', prefix: 'Folder', ak: 'Access key', sk: 'Secret key' };

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const errs: Record<string, string> = {};
		const ep = endpoint.trim();
		if (!/^https?:\/\/[^/\s?#@]+\/?$/.test(ep)) errs.endpoint = 'The address only, for example https://s3.eu-central-1.amazonaws.com. No path.';
		else if (ep.startsWith('http://') && !allowHTTP) errs.endpoint = 'Use https, or tick Allow plain http for a local test service.';
		if (!/^[a-z0-9][a-z0-9-]{0,62}$/.test(region.trim())) errs.region = 'For example eu-central-1 (MinIO: us-east-1).';
		if (!/^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/.test(bucket.trim())) errs.bucket = '3 to 63 lowercase letters, digits, dots and hyphens.';
		if (prefix.trim() !== '' && !/^([A-Za-z0-9][A-Za-z0-9._-]{0,62}\/){1,4}$/.test(prefix.trim())) errs.prefix = 'Folder names ending in /, for example servers/web1/.';
		if (accessKey.trim().length < 3) errs.ak = 'Enter the access key.';
		const keep = !!target?.has_secret && secretKey === '';
		if (!keep && (secretKey.length < 8 || secretKey.length > 256)) errs.sk = 'Enter the secret key (8 to 256 characters).';
		errors = errs;
		if (Object.keys(errs).length) {
			const n = Object.keys(errs).length;
			alert = `${n} ${n === 1 ? 'problem' : 'problems'}. Nothing was saved.`;
			links = Object.keys(errs).map((k) => ({ id: `bt-${k}`, text: `${LABELS[k]}: ${errs[k]}` }));
			await tick();
			alerts?.focus();
			return;
		}
		const input: TargetInput = { endpoint: ep, region: region.trim(), bucket: bucket.trim(), prefix: prefix.trim(), access_key: accessKey.trim(), path_style: pathStyle, allow_http: allowHTTP, allow_private: allowPrivate };
		if (keep) input.keep_secret = true;
		else input.secret_key = secretKey;
		busy = true;
		alert = null;
		links = [];
		status = 'Saving…';
		try {
			target = await withStepUp(() => runAction<Target>('backups.target_set', input));
			fill(target);
			status = 'Saved. Choose Test connection to check it.';
		} catch (err) {
			status = '';
			if (err instanceof Cancelled) {
				status = 'Cancelled. Nothing was saved.';
				return;
			}
			alert = err instanceof ApiError ? err.message : 'The target could not be saved.';
			await tick();
			alerts?.focus();
		} finally {
			busy = false;
			secretKey = '';
		}
	}

	async function test() {
		if (busy) return;
		busy = true;
		alert = null;
		status = 'Testing the connection…';
		try {
			const out = await runAction<TargetTest>('backups.target_test', {});
			if (out.ok) status = out.message;
			else {
				status = '';
				alert = out.message;
				await tick();
				alerts?.focus();
			}
		} catch (err) {
			status = '';
			alert = err instanceof ApiError ? err.message : 'The test could not run.';
			await tick();
			alerts?.focus();
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>Backups · Settings · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>Settings</PageHeading>
	</div>
</div>
<SettingsNav current="backups" />

<Alerts error={alert ?? loadError} {links} {status} bind:this={alerts} />

<div class="stack">
	<Card id="target" title="S3 target for backups">
		<p>Database backups are compressed, encrypted on this server with a key sealed by the master key, uploaded to this bucket, then downloaded again and checked. Keep a copy of the master key off this server: without it no backup can be opened. <a href={DATABASES_DOCS_URL}>How backups work</a></p>
		{#if target?.configured && target.updated_at}<p class="small">Saved {absolute(target.updated_at)} UTC.</p>{/if}
		<form onsubmit={save} novalidate>
			<Field id="bt-endpoint" label="Endpoint" bind:value={endpoint} error={errors.endpoint} hint="The S3 service's address, for example https://s3.eu-central-1.amazonaws.com or your MinIO address." autocomplete="off" />
			<Field id="bt-region" label="Region" bind:value={region} error={errors.region} autocomplete="off" />
			<Field id="bt-bucket" label="Bucket" bind:value={bucket} error={errors.bucket} autocomplete="off" />
			<Field id="bt-prefix" label="Folder (optional)" bind:value={prefix} error={errors.prefix} hint="Backups go under this folder, for example servers/web1/." autocomplete="off" />
			<Field id="bt-ak" label="Access key" bind:value={accessKey} error={errors.ak} autocomplete="off" />
			<Field id="bt-sk" label="Secret key" type="password" bind:value={secretKey} error={errors.sk} autocomplete="new-password" hint={target?.has_secret ? 'A secret key is saved and never shown. Leave this empty to keep it, or type a new one.' : 'Sealed with the master key; never shown again.'} />
			<label class="chk"><input type="checkbox" bind:checked={pathStyle} aria-describedby="bt-ps-h" /> Path-style addresses</label>
			<p id="bt-ps-h" class="hint">On for MinIO and most services that are not AWS.</p>
			<label class="chk"><input type="checkbox" bind:checked={allowHTTP} aria-describedby="bt-http-h" /> Allow plain http</label>
			<p id="bt-http-h" class="hint">Only for a local test service: the keys and backups would cross the network without TLS.</p>
			<label class="chk"><input type="checkbox" bind:checked={allowPrivate} aria-describedby="bt-priv-h" /> Allow private addresses</label>
			<p id="bt-priv-h" class="hint">For a MinIO on your own network. Loopback and cloud metadata addresses are refused even then. The change is recorded in the audit log.</p>
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save</button>
				<button type="button" onclick={test} aria-disabled={busy || !target?.configured ? 'true' : undefined}>Test connection</button>
			</div>
		</form>
	</Card>
</div>

<StepUpDialog bind:this={stepUp} />

<style>
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.chk + .hint {
		margin-top: 0;
	}
</style>
