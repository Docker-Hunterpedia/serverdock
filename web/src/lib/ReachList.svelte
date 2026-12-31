<script lang="ts">
	// The addresses of a service, to copy (plan 0051, the approved screen): from the internet, and from the other
	// services of its project. It says only what the service itself says.
	import { appAddress, type Service } from './services';

	let { svc, name }: { svc: Service; name: string } = $props();
	const internet = $derived([...(svc.domains ?? []).map((d) => `https://${d.unicode || d.name}`), ...(svc.public_port ? [appAddress(svc.public_port)] : [])]);
	const inside = $derived(!svc.static && svc.container_port ? `${svc.database ? '' : 'http://'}${svc.dns_name ?? name}:${svc.container_port}` : '');
	let status = $state('');
	async function copy(text: string) {
		status = '';
		try {
			await navigator.clipboard.writeText(text);
			status = `Copied ${text}.`;
		} catch {
			status = `The browser did not let it be copied: ${text}`;
		}
	}
</script>

{#snippet address(text: string)}
	<span class="addr"><code>{text}</code><button type="button" onclick={() => copy(text)}>Copy<span class="sr"> {text}</span></button></span>
{/snippet}

<h3>Who can reach this app</h3>
<dl>
	<dt>Internet</dt>
	<dd>{#each internet as a (a)}{@render address(a)}{:else}No domain and no public port. Published ports and access from outside are not listed here.{/each}</dd>
	<dt>Services in this project</dt>
	<dd>
		{#if inside}{@render address(inside)}{:else}No port is set for it.{/if}
		<!-- The address says where, not who: networks decide that (plan 0053). -->
		{#if !svc.static}<span>Which of them reach it: <a href="/projects/{encodeURIComponent(svc.project)}/networks">Networks of {svc.project}</a>.</span>{/if}
	</dd>
</dl>
<p class="hint" role="status">{status}</p>

<style>
	h3 {
		margin: 0.75rem 0 0.25rem;
		font-size: 0.875rem;
	}
	dl {
		margin: 0;
	}
	dt {
		color: var(--faint);
	}
	dd {
		display: grid;
		gap: 0.25rem;
		margin: 0 0 0.5rem;
		min-width: 0;
	}
	.addr {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.75rem;
		overflow-wrap: anywhere;
		min-width: 0;
	}
	code {
		min-width: 0;
		overflow-wrap: anywhere;
	}
</style>
