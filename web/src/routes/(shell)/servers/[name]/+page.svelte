<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	let address: AddressForm | undefined = $state();
	import ActionRow from '../../../../lib/ActionRow.svelte';
	import Empty from '../../../../lib/Empty.svelte';
	import Donut from '../../../../lib/Donut.svelte';
	import RefreshButton from '../../../../lib/RefreshButton.svelte';
	import { unknownOutcome } from '../../../../lib/api';
	import { unlessLost } from '../../../../lib/labels';
	// One server (plan 0031 D12): its status and facts, what needs attention, the projects and services on it, and the actions:
	// Check now, Re-enroll, New token and Revoke. The status line is updated only by load and Check now; nothing polls.
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { goto, beforeNavigate } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, tick } from 'svelte';
	import AddressForm from '../../../../lib/AddressForm.svelte';
	import { isAdmin } from '../../../../lib/me.svelte';
	import TunnelCard from '../../../../lib/TunnelCard.svelte';
	import { serverAddrs } from '../../../../lib/domainflow.svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import FreeSpace from '../../../../lib/host/FreeSpace.svelte';
	import { canFree, free, readFree } from '../../../../lib/host/freeing.svelte';
	import { readServices, sizeOf } from '../../../../lib/host/jobs';
	import { readOwn, srv } from '../../../../lib/host/current.svelte';
	import FormDialog from '../../../../lib/FormDialog.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import ServerEnroll from '../../../../lib/ServerEnroll.svelte';
	import StateBadge from '../../../../lib/StateBadge.svelte';
	import { ApiError, runAction, signedOutReason } from '../../../../lib/api';
	import { removalLines, DNS_CHECK_STAYS, listZones, recordText, type Schemas, type Zones } from '../../../../lib/dns';
	import { cpusText } from '../../../../lib/builds';
	import { agentShape, canUpgrade, certDaysLeft, certNote, getServer, lastUpgradeText, reasonLines, size, statusMark, syncText, type ServerDetail, type SyncResult } from '../../../../lib/servers';
	import { getHost } from '../../../../lib/overview';
	import { listServices, loadErrorMessage, servicePath, type Service } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';

	const name = $derived(page.params.name ?? '');
	let s: ServerDetail | undefined = $state();
	let services: Service[] | undefined = $state();
	let notFound = $state(false);
	let loadError: string | null = $state(null);
	let status = $state('');
	let alert: string | null = $state(null);
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	/** The server this page removed, with the lost tunnels that went with it. */
	let removed: { name: string; lost: string[] } | undefined = $state();
	let enroll: ServerEnroll | undefined = $state();
	let ctrl: AbortController | undefined;
	let loadedName = '';
	/** The entered public addresses; absent: they could not be read. */
	let zones: Zones | undefined = $state();
	/** What the revoke said about the server's DNS records. */
	let revoked: { records: string[]; notice: string } | undefined = $state();

	async function load(announce = false, quiet = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		const n = name;
		listZones(c.signal).then(
			(z) => c === ctrl && (zones = z),
			() => {}
		);
		try {
			const [d, list] = await Promise.all([getServer(n, c.signal), listServices(c.signal).catch((e) => (e instanceof DOMException && e.name === 'AbortError' ? Promise.reject(e) : undefined))]);
			if (c !== ctrl) return;
			const before = s?.status;
			srv.s = s = d;
			services = list?.filter((x) => x.server === (d.kind === 'local' ? 'local' : d.name));
			notFound = false;
			loadError = null;
			// The head says the state, so the first read is not announced: only Refresh is.
			if (!quiet) status = !announce ? '' : `${d.kind === 'local' ? 'This server' : d.name}: ${statusMark(d.status).word}.${d.last_seen_at ? ` Last seen ${absolute(d.last_seen_at)}.` : ''}${before === undefined || before === d.status ? ' Updated: no change in its status.' : ` Updated: its status was ${statusMark(before).word}, now ${statusMark(d.status).word}.`}`;
		} catch (e) {
			if (c !== ctrl) return;
			if (e instanceof ApiError && e.status === 404) {
				notFound = true;
				status = '';
				s = undefined;
				return;
			}
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) {
				loadError = msg;
				status = '';
			}
		}
	}
	$effect(() => {
		const n = name;
		if (n === loadedName) return;
		loadedName = n;
		s = undefined;
		services = undefined;
		status = 'Loading the server…';
		alert = null;
		revoked = undefined;
		removed = undefined;
		void load();
	});
	// A confirmation that is open names this server: it goes when the page moves on.
	beforeNavigate(() => confirmDialog?.close());
	onDestroy(() => {
		ctrl?.abort();
		clearTimeout(cpuTimer);
	});

	const local = $derived(s?.kind === 'local');
	const label = $derived(local ? 'This server' : (s?.name ?? name));
	const mark = $derived(s ? statusMark(s.status, !!s.token_expires_at && new Date(s.token_expires_at).getTime() <= Date.now()) : undefined);
	const shownError = $derived(alert ?? (loadError ? `Status unknown: could not load this server. ${loadError}` : null));
	const reasons = $derived(s ? reasonLines(label, s) : []);
	const canCheck = $derived(!!s && !local && (s.status === 'connected' || s.status === 'syncing' || s.status === 'sync_failed' || s.status === 'offline' || s.status === 'too_old' || s.status === 'instance_changed'));
	// What only this server says about itself: its figures, and what a button here can put right. Each is read softly: one
	// that cannot be read is not shown, and the Check page says so.
	let failed: string[] = $state([]);
	let space: FreeSpace | undefined = $state();
	const own = $derived(local && isAdmin());
	const host = $derived(srv.host);
	const pct = (part: number, all: number) => `${Math.round((part / all) * 100)} %`;
	const apps = $derived((services ?? []).filter((x) => x.state !== 'not_deployed'));
	const exited = $derived(apps.filter((x) => x.state === 'exited'));
	const usage = $derived.by(() => {
		const h = host;
		if (!h) return [];
		const out: { name: string; value: string; detail: string; share?: number }[] = [];
		if (typeof h.cpu_used_pct === 'number') out.push({ name: 'CPU', value: `${Math.round(h.cpu_used_pct)} %`, share: h.cpu_used_pct, detail: h.cpu_count ? `${h.cpu_count} ${h.cpu_count === 1 ? 'core' : 'cores'}` : '' });
		else out.push(cpuAgain ? { name: 'CPU', value: 'Unknown', detail: 'could not be measured' } : { name: 'CPU', value: '…', detail: 'measured after 15 seconds' });
		if (h.mem_total_bytes && typeof h.mem_available_bytes === 'number') out.push({ name: 'Memory', value: sizeOf(h.mem_total_bytes - h.mem_available_bytes), share: (1 - h.mem_available_bytes / h.mem_total_bytes) * 100, detail: `of ${sizeOf(h.mem_total_bytes)}` });
		if (h.disk_total_bytes && typeof h.disk_free_bytes === 'number') out.push({ name: 'Disk', value: pct(h.disk_total_bytes - h.disk_free_bytes, h.disk_total_bytes), share: (1 - h.disk_free_bytes / h.disk_total_bytes) * 100, detail: `${sizeOf(h.disk_free_bytes)} free` });
		if (h.load_avg) out.push({ name: 'Load', value: h.load_avg[1].toFixed(2), detail: 'last 5 minutes' });
		if (services) {
			const running = apps.filter((x) => x.state === 'running').length;
			out.push({ name: 'Apps', value: String(running), detail: running === apps.length ? 'all running' : `running, ${apps.length - running} not` });
		}
		return out;
	});
	// The first answer has no CPU figure yet. It is read once more, when the page said it would be there.
	let cpuAgain = $state(false);
	let cpuTimer: ReturnType<typeof setTimeout> | undefined;
	$effect(() => {
		if (!own || cpuTimer !== undefined || !srv.host || typeof srv.host.cpu_used_pct === 'number') return;
		cpuTimer = setTimeout(async () => {
			await getHost(ctrl?.signal).then(
				(h) => Object.assign(srv, { host: h, hostAt: Date.now() }),
				() => {}
			);
			cpuAgain = true;
		}, 15_000);
	});
	const images = $derived(free.items.find((i) => i.id === 'images'));
	const security = $derived(srv.updates?.state === 'on' ? srv.updates.security : 0);
	const restartNeeded = $derived(srv.updates?.state === 'on' && srv.updates.restart_needed === 'on');
	const canImages = $derived(own && !!images && canFree(images) && (images.bytes ?? 0) > 0);
	const todo = $derived(reasons.length + exited.length + (own ? failed.length + (security ? 1 : 0) + (restartNeeded ? 1 : 0) + (canImages ? 1 : 0) : 0));
	let asked = false;
	$effect(() => {
		if (!own || asked || (!srv.jobs && !srv.jobsError)) return;
		asked = true;
		void readFree(ctrl?.signal);
		void readFailed();
	});
	async function readFailed() {
		if (srv.jobs?.state !== 'on') return void (failed = []);
		failed = await readServices().then(
			(u) => u.services.filter((x) => x.active === 'failed').map((x) => x.name),
			() => []
		);
	}
	const refresh = () => {
		if (own) void readOwn().then(() => Promise.all([readFree(), readFailed()]));
		return load(true);
	};
	$effect(() => void (srv.gone = !!removed || notFound));
	const projectsOf = $derived([...new Set((services ?? []).map((x) => x.project))]);

	/** `short` leads the hub's own message ("The agent on X was not upgraded"). */
	async function fail(err: unknown, short: string) {
		if (!(err instanceof ApiError)) throw err;
		if (err.status === 401) {
			await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
			return;
		}
		status = '';
		alert = unlessLost(err.code, `${short}: `, err.code === 'network' ? unknownOutcome('use Refresh to see its status') : err.message.replace(/^[a-z_.]+:\s*/i, ''));
		await tick();
		alerts?.focus();
	}

	/** Check now: the sync, then the page is read again. The result says only what the check found. */
	async function checkNow() {
		if (!s || busy) return;
		const n = s.name;
		busy = true;
		alert = null;
		status = `Checking ${n}…`;
		try {
			const out = await runAction<SyncResult>('servers.sync', { name: n });
			await load(false, true);
			status = syncText(n, out) + (s?.status && s.status !== 'connected' ? ` Status: ${statusMark(s.status).word}.` : '');
		} catch (err) {
			await fail(err, `${n} was not checked`);
		} finally {
			busy = false;
		}
	}

	/** Upgrade agent: the hub sends only its own version; the agent downloads, verifies and swaps its program. */
	async function upgrade() {
		if (!s || busy) return;
		const n = s.name;
		const edge = s.caps?.includes('proxy/1');
		const ok = await confirmDialog?.ask({
			title: `Upgrade the agent on ${n}?`,
			lines: [
				`Upgrades the agent on ${n} to ${s.hub_version ?? 'this server’s version'}. Its connection drops for a few seconds.${edge ? ` On an edge server its sites are unreachable for those seconds.` : ''}`,
				`Deploys and changes on ${n} wait while the agent downloads and checks the new program, which can take a few minutes. They wait again until it is back and checked.`,
				'The agent checks the signed release itself and puts the old program back if the new one cannot start or cannot reach this server within five minutes, unless the old version is below the security floor: then it keeps the new one.'
			],
			confirm: `Upgrade ${n}`
		});
		if (!ok) {
			status = `Cancelled. The agent on ${n} was not upgraded.`;
			return;
		}
		busy = true;
		alert = null;
		status = `Asking the agent on ${n} to upgrade…`;
		try {
			const out = await runAction<{ name: string; from: string; to: string; upgrading_until: string; accepted: boolean }>('servers.upgrade_agent', { name: n });
			await load(false, true);
			// What is known, in a few words; the details are in "Needs attention".
			status = out.accepted ? `Upgrade accepted: ${out.from} to ${out.to}. Use Refresh to see how it went.` : `Upgrade sent to ${out.name}, but it did not answer, so the outcome is not known yet. Use Refresh to see how it went.`;
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			await fail(err, `The agent on ${n} was not upgraded`);
		} finally {
			busy = false;
		}
	}

	/** Renew now: the hub refuses with a reason (409) when it cannot; the reason is shown as it is. */
	async function renew() {
		if (!s || busy) return;
		const n = s.name;
		busy = true;
		alert = null;
		status = `Renewing the certificate of ${n}…`;
		try {
			const out = await runAction<{ name: string; installed: boolean }>('servers.renew', { name: n });
			await load(false, true);
			status = out.installed ? `A new certificate was installed on ${out.name}. It starts using it the next time it connects.` : `The certificate of ${out.name} was not renewed, and no reason was given. Use Refresh to see its status.`;
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			await fail(err, `The certificate of ${n} was not renewed`);
		} finally {
			busy = false;
		}
	}

	/** The records of the domains whose services run on this server; undefined: they could not be read. */
	type DomainRecords = NonNullable<Schemas['DomainsListOutput']['domains'][number]['records']>;

	/** ServerDock's records of the services here, and whether one of their names is proved by a DNS check. */
	async function recordsHere(): Promise<{ records: DomainRecords; dns01: boolean } | undefined> {
		if (!services) return undefined;
		const refs = services.map((x) => x.service);
		try {
			const list = await runAction<Schemas['DomainsListOutput']>('domains.list');
			const here = list.domains.filter((d) => refs.includes(d.service));
			return { records: here.flatMap((d) => d.records ?? []), dns01: here.some((d) => d.challenge === 'dns') };
		} catch (e) {
			if (e instanceof ApiError && e.status === 401) throw e;
			return undefined;
		}
	}

	/** The records are read before the dialog opens: a second press meanwhile does nothing. */
	let reading = false;
	async function revoke() {
		if (!s || busy || reading) return;
		const n = s.name;
		let records: DomainRecords | undefined;
		let dns01 = false;
		reading = true;
		try {
			const here = await recordsHere();
			records = here?.records;
			dns01 = here?.dns01 ?? false;
		} catch (e) {
			return void (await fail(e, `${n} was not revoked`));
		} finally {
			reading = false;
		}
		// A record changed outside ServerDock is not deleted, so it is not offered for that.
		const goes = (records ?? []).filter((r) => r.state !== 'changed_outside');
		const ok = await confirmDialog?.ask({
			title: `Revoke ${n}?`,
			lines: [
				`${n} is disconnected now and its certificate is refused from then on. To bring it back, add it again and enroll it with a new token.`,
				s.projects > 0
					? `${s.projects} ${s.projects === 1 ? 'project' : 'projects'} with ${s.services} ${s.services === 1 ? 'service' : 'services'} run on it. They keep running there, unmanaged: ServerDock can no longer deploy, restart or change them.`
					: 'No project runs on it.',
				...(records === undefined
					? ['ServerDock could not read the DNS records that point at this server.']
					: [...(goes.length ? [`ServerDock's DNS records that point at it: ${goes.map(recordText).join('; ')}.`] : []), ...removalLines(records, true)]),
				...(dns01 ? [DNS_CHECK_STAYS(n)] : []),
				`A certificate of your own authority that was installed there stays: ${n} keeps a working key and certificate until the certificate ends. If the server was taken over, revoke the certificate at your own authority.`
			],
			...(records === undefined || goes.length
				? { check: { label: 'Also delete these DNS records at Cloudflare', hint: 'Unchecked: they stay and keep sending visitors to this server. Records made by hand always stay.' } }
				: {}),
			confirm: `Revoke ${n}`,
			danger: true
		});
		if (!ok) {
			status = `Cancelled. ${n} was not revoked.`;
			return;
		}
		try {
			const del = !!confirmDialog?.checked();
			const out = await runAction<Schemas['ServersRevokeOutput']>('servers.revoke', { name: n, ...(del ? { delete_dns: true } : {}) });
			revoked = out.dns_records?.length || out.dns_notice ? { records: out.dns_records ?? [], notice: out.dns_notice ?? '' } : undefined;
			await load();
			status = `Revoked ${out.name}.${out.disconnected ? ' Its connection was closed.' : ''}`;
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			await fail(err, `${n} was not revoked`);
		}
	}

	/** A revoked server's row goes; nothing is sent to the machine. */
	async function removeServer() {
		if (!s || busy || reading) return;
		const n = s.name;
		const at = name;
		const r = await formDialog?.ask({
			title: `Remove ${n}?`,
			lines: [
				`${n} is taken off the list of servers. Nothing is sent to that machine.`,
				'Its containers, volumes and certificate keys stay on it. Remove them there.',
				'ServerDock forgets its address, its registry permissions and its certificates. The history keeps its name.',
			],
			label: `Type ${n} to confirm`,
			value: '',
			match: n,
			invalid: `Type ${n} exactly as shown, then choose Remove ${n}.`,
			confirm: `Remove ${n}`,
			confirmHint: `Remove ${n} works once the name above matches exactly.`,
			danger: true
		});
		if (!r?.ok || s?.name !== n) {
			status = `Cancelled. ${n} was not removed.`;
			return;
		}
		busy = true;
		alert = null;
		status = `Removing ${n}…`;
		try {
			const out = await runAction<Schemas['ServersRemoveOutput']>('servers.remove', { name: n }, undefined, n);
			// Another server's page by now: the late answer is not about it.
			if (name !== at) return;
			ctrl?.abort();
			removed = { name: out.name, lost: out.lost_tunnels ?? [] };
			revoked = undefined;
			status = `Removed ${out.name}.`;
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			status = '';
			await fail(err, `${n} was not removed`);
		} finally {
			busy = false;
		}
	}

	/** A revoked server's records are still at Cloudflare until somebody deletes them: the same revoke, asked again. */
	async function deleteRecords() {
		if (!s || busy || reading) return;
		const n = s.name;
		reading = true;
		let records: DomainRecords | undefined;
		try {
			records = (await recordsHere())?.records;
		} catch (e) {
			return void (await fail(e, 'No record was deleted'));
		} finally {
			reading = false;
		}
		const ok = await confirmDialog?.ask({
			title: `Delete the DNS records of ${n}?`,
			lines: [
				`ServerDock deletes the DNS records it made that point at ${n}. Records made by hand stay.`,
				...removalLines(records ?? []),
			],
			confirm: 'Delete the records',
			danger: true
		});
		if (!ok) {
			status = 'Cancelled. No record was deleted.';
			return;
		}
		busy = true;
		alert = null;
		revoked = undefined;
		status = `Asking Cloudflare to delete the DNS records of ${n}…`;
		try {
			const out = await runAction<Schemas['ServersRevokeOutput']>('servers.revoke', { name: n, delete_dns: true, dns_only: true });
			revoked = out.dns_records?.length || out.dns_notice ? { records: out.dns_records ?? [], notice: out.dns_notice ?? '' } : undefined;
			await load(false, true);
			status = revoked ? `Asked Cloudflare to delete the DNS records of ${n}: see below.` : `No DNS record points at ${n}.`;
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			if (err instanceof ApiError && err.code === 'not_revoked') await load(false, true);
			await fail(err, 'No record was deleted');
		} finally {
			busy = false;
		}
	}

	/** What the address form says: focus goes to it, because the button that asked may be gone. */
	async function said(t: string) {
		status = '';
		await tick();
		status = t;
		await tick();
		alerts?.focusStatus();
	}

	const unknown = (why: string) => `Unknown: ${why}`;
	const offlineWhy = 'not connected, so nothing was read just now';
</script>

<svelte:head>
	<title>{label} · Servers · ServerDock</title>
</svelte:head>

<ConfirmDialog bind:this={confirmDialog} />
<FormDialog bind:this={formDialog} />

{#if removed}
	<PageHeading>{removed.name} was removed</PageHeading>
	<Alerts error={shownError} {status} bind:this={alerts} />
	{#if removed.lost.length}
		<p>These tunnels were recorded as lost and went with it. They may still exist at Cloudflare: delete them there.</p>
		<ul>{#each removed.lost as t (t)}<li>{t}</li>{/each}</ul>
	{/if}
	<p><a class="button" href="/servers">Back to Servers</a></p>
{:else if notFound}
	<Empty>
		<PageHeading>Server not found</PageHeading>
		<p>There is no server called <code>{name}</code>. It may have been removed.</p>
		<p><a class="button" href="/servers">Back to Servers</a></p>
	</Empty>
{:else}
	<Alerts error={shownError} {status} bind:this={alerts} />
	{#if revoked}
		<div class="revoked" data-testid="revoked-records">
			{#if revoked.notice}<p><StatusIcon name="info" /> {revoked.notice}</p>{/if}
			{#if revoked.records.length}<ul>{#each revoked.records as r (r)}<li>{r}</li>{/each}</ul>{/if}
		</div>
	{/if}

	{#if loadError}
		<p><button type="button" onclick={() => load(true)}>Try again</button></p>
	{:else if !s}
		<p class="note">Loading the server…</p>
	{:else}
		{#if own && usage.length}
			<dl class="strip usage" data-testid="server-usage">
				{#each usage as u (u.name)}
					<div><dt>{u.name}</dt><dd><span class="fig">{#if u.share !== undefined}<Donut pct={u.share} />{' '}{/if}{u.value}</span><span class="small">{u.detail}</span></dd></div>
				{/each}
			</dl>
		{/if}
		{#if todo > 0}
			<div class="stack">
				<Card id="attention" title="Needs attention" testid="server-attention" landmark={false}>
					<ul class="todo" role="list">
						{#each reasons as r (r)}<li><StatusIcon name={s.status === 'instance_changed' ? 'error' : 'warn'} /> <span>{r}</span></li>{/each}
						{#each exited as x (x.service)}<li><StatusIcon name="error" /> <span><b>{x.service}</b> has exited.</span> <a class="button line-button" href={servicePath(x)}>Open app<span class="sr"> {x.service}</span></a></li>{/each}
						{#if own}
							{#each failed as f (f)}<li><StatusIcon name="error" /> <span><b>{f}</b> failed to run.</span> <a class="button line-button" href="/servers/local/logs?unit={encodeURIComponent(f)}">View log<span class="sr"> of {f}</span></a></li>{/each}
							{#if restartNeeded}<li><StatusIcon name="warn" /> <span>Installed updates start working after a restart.</span> <a class="button line-button" href="/servers/local/updates?restart">Restart server</a></li>{/if}
							{#if security}<li><StatusIcon name="warn" /> <span>{security} security {security === 1 ? 'update is' : 'updates are'} waiting.</span> <a class="button line-button" href="/servers/local/updates">See updates</a></li>{/if}
							{#if canImages}<li><StatusIcon name="info" /> <span>Unused images use up to {sizeOf(images?.bytes)}.</span> <button type="button" class="line-button" onclick={() => space?.clean('images')}>Free {sizeOf(images?.bytes)}</button></li>{/if}
						{/if}
					</ul>
				</Card>
			</div>
		{/if}
		{#if own}<FreeSpace bind:this={space} />{/if}

		<div class="duo">
		<Card id="status" title="Status" testid="server-status" landmark={false}>
			{#snippet actions()}<RefreshButton onclick={refresh} />{/snippet}
			<dl class="kv">
				<dt>Connection</dt>
				<dd>
					{mark?.word}{#if s.connected && s.connected_since}<span class="sl">since {absolute(s.connected_since)}</span>{/if}
				</dd>
				{#if !local}
					<dt>Docker there</dt>
					<dd><a href="/docker?server={encodeURIComponent(s.name)}">What it holds, and what the panel may remove</a></dd>
					<dt>Checked</dt>
					<dd>{s.last_seen_at ? absolute(s.last_seen_at) : unknown('it has not been seen yet')}</dd>
					<dt>Agent</dt>
					<dd>
						{#if s.agent_version}
							{s.agent_version}<span class="sl">this server: {s.hub_version ?? 'unknown'}</span>{#if s.status === 'too_old'}{' '}<strong>Upgrade it.</strong>{/if}
						{:else}{unknown(s.status === 'pending' ? 'it has not enrolled yet' : offlineWhy)}{/if}
					</dd>
					{#if s.caps?.length}<dt>Role</dt><dd>{agentShape(s.caps)}</dd>{/if}
					{#if s.last_upgrade}<dt>Last upgrade</dt><dd>{lastUpgradeText(s.last_upgrade)}</dd>{/if}
					<dt>Processor</dt>
					<dd>{s.arch ? s.arch : unknown('not read from it yet')}</dd>
					<dt>Builder</dt>
					<dd data-testid="server-builder">
						{#if s.builder && !s.connected}
							On when last read. It is not connected, so a build for it fails.
						{:else if s.builder}
							On: {s.builder.memory_mb} MB of memory, {cpusText(s.builder.cpus_milli)} CPUs, {s.builder.cache_mb} MB of build cache
						{:else if !s.caps?.length}{unknown('not read from it yet')}
						{:else if !s.caps.includes('image/1')}Off: its agent is too old to be a builder. Upgrade it.
						{:else}Off. To turn it on, run on {s.name} as root: <code>serverdock-agent builder on</code>{/if}
					</dd>
					<dt>Docker</dt>
					<dd>{s.docker_version ? s.docker_version : unknown(s.status === 'pending' ? 'it has not enrolled yet' : 'not read from it yet')}</dd>
					<dt>Free disk</dt>
					<dd>{s.docker_root_free_bytes ? `${size(s.docker_root_free_bytes)} where Docker keeps its data` : unknown('not read from it yet')}</dd>
					<dt>Clock</dt>
					<dd>{s.clock_offset_s === null || s.clock_offset_s === undefined ? unknown('measured at each check while it is connected') : `${s.clock_offset_s > 0 ? '+' : ''}${s.clock_offset_s.toFixed(1)} s from this server`}</dd>
					<dt>Certificate</dt>
					<dd>
						{#if s.cert_not_after}
							{const note = $derived(certNote(s))}
							<span>Expires {absolute(s.cert_not_after)}.</span>
							{#if s.renewed_at}<span class="sl">Last renewed {absolute(s.renewed_at)}.</span>{/if}
							{#if note}
								<span class="sl" data-testid="cert-note">
									{#if note.warn}<StatusIcon name="warn" /> <strong>{note.text}</strong>{:else}<StatusIcon name="info" /> <span>{note.text}</span>{/if}
								</span>
							{/if}
							{#if s.address_changed_at}<span class="sl">It last connected from a new address on {absolute(s.address_changed_at)}.</span>{/if}
						{:else}None{/if}
					</dd>
					<dt>Enrolled</dt>
					<dd>{s.enrolled_at ? `${absolute(s.enrolled_at)}${s.enrolled_from ? ` from ${s.enrolled_from}` : ''}` : 'Not yet'}</dd>
					<dt>Instance id</dt>
					<dd>{#if s.instance_id}<code>{s.instance_id}</code>{:else}{unknown('recorded at the first check')}{/if}</dd>
					<dt>App network</dt>
					<dd>{#if s.app_subnet}<code>{s.app_subnet}</code>{:else}{unknown('chosen at the first deploy')}{/if}</dd>
					<dt>Routes saved</dt>
					<dd>{s.proxy_state ? (s.proxy_state === 'saved' ? 'Yes, on the server' : s.proxy_state) : unknown('the agent has not said')}</dd>
					{#if s.caps?.length}<dt>Can do</dt><dd>{s.caps.join(', ')}</dd>{/if}
				{:else}
					<dt>ServerDock</dt>
					<dd>{s.hub_version ?? 'unknown'}</dd>
				{/if}
				<dt>IPv6 for apps</dt>
				<dd>
					<!-- absent: not switched on there, an older agent, or not checked yet -->
					{#if s.app_ipv6?.on}On{#if s.app_ipv6.warning}<span class="sl"><StatusIcon name="warn" /> <bdi>{s.app_ipv6.warning}</bdi></span>{/if}
					{:else if s.app_ipv6?.reason}<StatusIcon name="warn" /> Off, although it was asked for.<span class="sl"><bdi>{s.app_ipv6.reason}</bdi></span>
					{:else}Not reported as on<span class="sl">It is for apps that call out over IPv6, and is switched on where {local ? 'ServerDock' : 'the agent'} starts. Visitors need none of it.</span>{/if}
				</dd>
				<dt>Projects</dt>
				<dd>{s.projects}</dd>
				<dt>Services</dt>
				<dd>{s.services}</dd>
			</dl>
			{#if !local}
				<div class="rows">
				{#if canCheck}
					<ActionRow name="Connection check">
						Reads this server again through its agent.
						{#snippet action()}<button type="button" onclick={checkNow} aria-disabled={busy ? 'true' : undefined}>Check now</button>{/snippet}
					</ActionRow>
				{/if}
				{#if canUpgrade(s)}
					<ActionRow name="Agent upgrade">
						Installs this panel’s version of the agent there. Apps keep running.
						{#snippet action()}<button type="button" onclick={upgrade} aria-disabled={busy ? 'true' : undefined}>Upgrade agent<span class="sr"> on {s?.name}</span></button>{/snippet}
					</ActionRow>
				{/if}
				{#if s.state === 'enrolled' && s.caps?.includes('identity/1') && (certDaysLeft(s) ?? -1) >= 0}
					<ActionRow name="Agent certificate">
						Issues a new certificate for the agent’s connection.
						{#snippet action()}<button type="button" onclick={renew} aria-disabled={busy ? 'true' : undefined}>Renew certificate<span class="sr"> of {s?.name}</span></button>{/snippet}
					</ActionRow>
				{/if}
				{#if s.state === 'enrolled'}
					<ActionRow name="Connect it again">
						Makes a one-time token to enrol the server again.
						{#snippet action()}<button type="button" onclick={() => enroll?.open(s?.name, true)}>Re-enroll<span class="sr"> {s?.name}</span></button>{/snippet}
					</ActionRow>
				{:else}
					<ActionRow name="Enrollment token">
						Makes a new one-time token to connect the server.
						{#snippet action()}<button type="button" onclick={() => enroll?.open(s?.name, false)}>New token<span class="sr"> for {s?.name}</span></button>{/snippet}
					</ActionRow>
				{/if}
				{#if s.state !== 'revoked'}
					<ActionRow name="Revoke this server">
						The panel cuts it off. Its apps keep running, unmanaged.
						{#snippet action()}<button type="button" class="danger-confirm" onclick={revoke}>Revoke<span class="sr"> {s?.name}</span></button>{/snippet}
					</ActionRow>
				{:else}
					<ActionRow name="DNS records">
						Removes the records ServerDock made for its domains.
						{#snippet action()}<button type="button" onclick={deleteRecords}>Delete its DNS records<span class="sr"> of {s?.name}</span></button>{/snippet}
					</ActionRow>
					<ActionRow name="Remove from the list">
						Takes the server out of this panel.
						{#snippet action()}<button type="button" class="danger-confirm" onclick={removeServer} aria-disabled={busy ? 'true' : undefined}>Remove<span class="sr"> {s?.name}</span></button>{/snippet}
					</ActionRow>
				{/if}
				</div>
			{/if}
		</Card>

		<!-- One column of two short cards beside the long Status card. -->
		<div>
		{#if zones}
			<Card id="address" title="Public address" landmark={false}>
				{#snippet actions()}<button type="button" onclick={() => address?.open()}>Change address<span class="sr"> of {local ? 'this server' : s?.name}</span></button>{/snippet}
				<p class="hint">What ServerDock's DNS records of this server's domains point at.</p>
				{#if local}
					<AddressForm bind:this={address} ipv4={zones.address.ipv4} ipv6={zones.address.ipv6} known={{ addrs: serverAddrs.list, from: 'what the last Check DNS saw' }} onsay={(t) => void said(t)} onsaved={() => load(false, true)} />
				{:else}
					{const a = $derived(zones.server_addresses.find((x) => x.server === s?.name))}
					<AddressForm bind:this={address} server={s.name} ipv4={a?.ipv4} ipv6={a?.ipv6} known={{ addrs: s.enrolled_from ? [s.enrolled_from] : [], from: 'the address it enrolled from' }} onsay={(t) => void said(t)} onsaved={() => load(false, true)} />
				{/if}
			</Card>
		{/if}
		{#if isAdmin()}
			<Card id="tunnel" title="Cloudflare tunnel" landmark={false}>
				{#key s.name}<TunnelCard server={local ? undefined : s.name} onsay={(t) => void said(t)} />{/key}
			</Card>
		{/if}
		</div>
		</div>

		<Card id="apps" title="Projects and services on this server" testid="server-apps" landmark={false}>
			{#if services === undefined}
				<p class="note">Services could not be read. Use Refresh to try again.</p>
			{:else if services.length === 0}
				<p class="note">Nothing runs here yet. {local ? '' : 'Choose this server in New service to put a project on it.'}</p>
			{:else}
				<p class="hint">{projectsOf.length} {projectsOf.length === 1 ? 'project' : 'projects'}, {services.length} {services.length === 1 ? 'service' : 'services'}.</p>
				<ResponsiveTable
					caption="Services on this server"
					hideCaption
					columns={[
						{ key: 'service', label: 'Service' },
						{ key: 'state', label: 'State', phone: 'state' }
					]}
					rows={services}
					rowKey={(x) => x.service}
					rowLabel={(x) => x.service}
					empty=""
				>
					{#snippet phone(x)}
						<Line>
							{#snippet name()}<a href={servicePath(x)}>{x.service}</a>{/snippet}
							{#snippet badge()}<StateBadge state={x.state} instances={x.instances} />{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(x, key)}
						{#if key === 'service'}<a href={servicePath(x)}>{x.service}</a>
						{:else}<StateBadge state={x.state} instances={x.instances} />{/if}
					{/snippet}
				</ResponsiveTable>
			{/if}
		</Card>
	{/if}
{/if}

<ServerEnroll bind:this={enroll} onadded={() => load()} />

<style>
	.rows {
		margin-top: 0.875rem;
		border-top: 1px solid var(--line);
		padding-top: 0.75rem;
	}
	.revoked {
		max-width: 44rem;
		overflow-wrap: anywhere;
	}
	/* Five figures: one row when there is room; in two columns the last one takes the whole row. */
	.usage {
		grid-template-columns: repeat(auto-fit, minmax(9rem, 1fr));
	}
	.usage .small {
		display: block;
	}
	@media (max-width: 62rem) {
		.usage {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
		.usage > :last-child:nth-child(odd) {
			grid-column: 1 / -1;
		}
	}
	.todo {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.todo li {
		display: grid;
		grid-template-columns: 1rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
	.todo li:first-child {
		padding-top: 0;
	}
	.todo li:last-child {
		padding-bottom: 0;
		border-bottom: 0;
	}
	.todo a.button,
	.todo button {
		min-width: 8rem;
	}
	@media (max-width: 56.24rem) {
		.todo li {
			grid-template-columns: 1rem minmax(0, 1fr);
		}
		.todo li > :nth-child(3) {
			grid-column: 2;
			justify-self: start;
		}
	}
	.sl {
		display: block;
		color: var(--muted);
		font-size: 0.875rem;
	}
	/* A phone: 16 px above and below each line, the button 12 px under the words. */
	@media (max-width: 56.24rem) {
		:global(.panel-body:has(> .todo)) {
			padding-block: 0;
		}
		.todo li,
		.todo li:first-child,
		.todo li:last-child {
			align-items: start;
			gap: 0.75rem 0.625rem;
			padding: 1rem 0;
			line-height: 1.4;
		}
		.todo li > :global(:first-child) {
			margin-top: 0.0625rem;
		}
	}
</style>
