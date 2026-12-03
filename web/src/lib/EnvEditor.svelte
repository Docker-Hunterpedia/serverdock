<script lang="ts">
	// The editable variable rows (plan 0005 step 13, build spec in docs/design/README.md): a table from 1024 px
	// and stacked cards below, both from the same markup. Used by Service > Environment and by New service.
	//
	// What it never does: put a saved secret's value in the page (there is none: env_get does not return it),
	// move focus on Reveal, or keep a secret anywhere but in its own row while it is being typed.
	import { tick, type Snippet } from 'svelte';
	import { MULTILINE_PASTE, blankRow, envFieldId, isKept, type EnvRow, type RowErrors } from './env';

	type Props = {
		rows: EnvRow[];
		/** Prefix of every id in this editor (two editors never share a page, but ids stay unique anyway). */
		idp: string;
		caption: string;
		errors: Record<number, RowErrors>;
		showTyped: boolean;
		/** Revealed values by variable name (the page owns them). Absent: Reveal is not offered (New service). */
		revealed?: Record<string, string>;
		onreveal?: (r: EnvRow) => void;
		onhide?: (r: EnvRow) => void;
		oncopy?: (r: EnvRow) => void;
		/** Something was edited: the page clears what it said about the last save. */
		onedit: () => void;
		/** Said in the page's status region ("Removed X"). */
		say: (message: string) => void;
		/** A field problem found here (a refused paste). */
		onfielderror: (key: number, field: 'name' | 'value', text: string) => void;
		/** A row was edited: its own error goes away. */
		onclearerror: (key: number, field: 'name' | 'value') => void;
		/** A saved secret is being replaced or its edit undone: a shown value is hidden first. */
		onreplace?: (r: EnvRow) => void;
		addLabel?: string;
		/** Buttons that sit beside Add (Save variables). */
		children?: Snippet;
	};
	let { rows = $bindable(), idp, caption, errors, showTyped = $bindable(), revealed, onreveal, onhide, oncopy, onedit, say, onfielderror, onclearerror, onreplace, addLabel = 'Add variable', children }: Props = $props();

	const id = (r: EnvRow, part: string) => `${idp}-${part}-${r.key}`;
	const nth = (r: EnvRow) => rows.indexOf(r) + 1;
	const isShown = (r: EnvRow) => revealed !== undefined && r.name in revealed;
	const multiline = (v: string) => /[\r\n]/.test(v);
	const masked = (r: EnvRow) => r.secret && !showTyped;
	const describe = (r: EnvRow, f: 'name' | 'value') => (errors[r.key]?.[f] ? envFieldId(idp, r.key, f) + '-error' : undefined);

	async function add() {
		const row = blankRow();
		rows = [...rows, row];
		onedit();
		await tick();
		document.getElementById(id(row, 'name'))?.focus();
	}

	async function remove(r: EnvRow) {
		onreplace?.(r); // a value that was shown is forgotten with its row
		const at = rows.indexOf(r);
		rows = rows.filter((x) => x !== r);
		onedit();
		say(`Removed ${r.name || `variable ${at + 1}`}. Not saved yet.`);
		await tick();
		// Focus stays where the user was working: the Remove button now at this place, else the one before, else Add.
		const next = rows[at] ?? rows[at - 1];
		(next ? document.getElementById(id(next, 'remove')) : document.getElementById(`${idp}-add`))?.focus();
	}

	async function replace(r: EnvRow) {
		onreplace?.(r);
		r.replacing = true;
		r.value = '';
		onedit();
		await tick();
		document.getElementById(id(r, 'val'))?.focus();
	}
	async function keep(r: EnvRow) {
		r.replacing = false;
		r.secret = true;
		r.value = '';
		onclearerror(r.key, 'value');
		onedit();
		await tick();
		document.getElementById(id(r, 'replace'))?.focus();
	}

	function toggleSecret(r: EnvRow, on: boolean) {
		r.secret = on;
		// A saved secret made plain has no value to keep: a value has to be typed.
		if (r.saved && r.wasSecret && !on && !r.replacing) {
			onreplace?.(r);
			r.replacing = true;
			r.value = '';
		}
		onclearerror(r.key, 'value');
		onedit();
	}

	function input(r: EnvRow, field: 'name' | 'value', e: Event) {
		const v = (e.currentTarget as HTMLInputElement | HTMLTextAreaElement).value;
		if (field === 'name') r.name = v;
		else r.value = v;
		onclearerror(r.key, field);
		onedit();
	}

	/** A one-line field would drop the line breaks of a pasted value, and so change it silently: refuse the paste, and say so. */
	function paste(r: EnvRow, e: ClipboardEvent) {
		const t = e.clipboardData?.getData('text') ?? '';
		if (!/[\r\n]/.test(t.replace(/[\r\n]+$/, ''))) return;
		e.preventDefault();
		onfielderror(r.key, 'value', MULTILINE_PASTE);
	}
</script>

{#if rows.length > 0}
<table class="rt env">
	<caption>{caption}</caption>
	<thead>
		<tr>
			<th scope="col">Name</th>
			<th scope="col">Value</th>
			<th scope="col" class="c-secret">Secret</th>
			<th scope="col"><span class="sr">Actions</span></th>
		</tr>
	</thead>
	<tbody>
		{#each rows as r (r.key)}
			{@const shown = isShown(r)}
			{@const label = r.name || `new variable ${nth(r)}`}
			<tr data-var={r.name || undefined}>
				{#if r.saved}
					<th scope="row" data-label="Name"><code>{r.name}</code></th>
				{:else}
					<td class="namecell" data-label="Name">
						<label class="sr" for={id(r, 'name')}>Name of new variable {nth(r)}</label>
						<input
							id={id(r, 'name')}
							type="text"
							class="mono"
							value={r.name}
							oninput={(e) => input(r, 'name', e)}
							autocomplete="off"
							spellcheck="false"
							autocapitalize="none"
							aria-invalid={errors[r.key]?.name ? 'true' : undefined}
							aria-describedby={describe(r, 'name')}
						/>
						{#if errors[r.key]?.name}<p id="{envFieldId(idp, r.key, 'name')}-error" class="error"><span aria-hidden="true">▲</span> {errors[r.key].name}</p>{/if}
					</td>
				{/if}

				<td class="val full" data-label="Value">
					{#if isKept(r)}
						{#if shown}
							<label class="vlabel" for={id(r, 'val')}>Value of {r.name} (read-only, shown)</label>
							<div class="shownval">
								{#if multiline(revealed![r.name])}
									<textarea id={id(r, 'val')} class="mono" readonly rows="4" spellcheck="false" autocomplete="off" value={revealed![r.name]}></textarea>
								{:else}
									<input id={id(r, 'val')} type="text" class="mono" readonly spellcheck="false" autocomplete="off" value={revealed![r.name]} />
								{/if}
								<div class="row"><button type="button" onclick={() => oncopy?.(r)}>Copy<span class="sr"> {r.name}</span></button></div>
								<p class="hint" id={id(r, 'copy-hint')}>Clipboard history apps may keep a copy of what you copy here. Typing the value into your app is safer.</p>
								<p class="hint"><span aria-hidden="true">◆</span> Shown until you choose Hide or leave this page. Never stored in the browser.</p>
							</div>
						{:else}
							<span class="hiddenval">
								<span><span aria-hidden="true">●●●●●●●●</span> Hidden</span>
								<button type="button" class="link" id={id(r, 'replace')} onclick={() => replace(r)}>Replace<span class="sr"> {r.name}</span></button>
							</span>
						{/if}
					{:else if r.replacing}
						<label class="vlabel" for={id(r, 'val')}>{r.secret ? `New value of ${r.name}` : `Value of ${r.name}`}</label>
						<input
							id={id(r, 'val')}
							type={masked(r) ? 'password' : 'text'}
							class="mono"
							value={r.value}
							oninput={(e) => input(r, 'value', e)}
							onpaste={(e) => paste(r, e)}
							autocomplete={r.secret ? 'new-password' : 'off'}
							spellcheck="false"
							autocapitalize="none"
							aria-invalid={errors[r.key]?.value ? 'true' : undefined}
							aria-describedby={[describe(r, 'value'), id(r, 'replace-hint')].filter(Boolean).join(' ')}
						/>
						{#if errors[r.key]?.value}<p id="{envFieldId(idp, r.key, 'value')}-error" class="error"><span aria-hidden="true">▲</span> {errors[r.key].value}</p>{/if}
						<button type="button" class="link" id={id(r, 'keep')} onclick={() => keep(r)}>Keep the saved value<span class="sr"> of {r.name}</span></button>
						<p class="hint" id={id(r, 'replace-hint')}>The saved value is replaced when you save. Keep the saved value brings the old state back.</p>
					{:else}
						<label class="sr" for={id(r, 'val')}>Value of {label}</label>
						{#if r.saved && multiline(r.value)}
							<textarea id={id(r, 'val')} class="mono" rows="4" spellcheck="false" value={r.value} oninput={(e) => input(r, 'value', e)} aria-invalid={errors[r.key]?.value ? 'true' : undefined} aria-describedby={describe(r, 'value')}></textarea>
						{:else}
							<input
								id={id(r, 'val')}
								type={masked(r) ? 'password' : 'text'}
								class="mono"
								value={r.value}
								oninput={(e) => input(r, 'value', e)}
								onpaste={(e) => paste(r, e)}
								autocomplete={r.secret ? 'new-password' : 'off'}
								spellcheck="false"
								autocapitalize="none"
								aria-invalid={errors[r.key]?.value ? 'true' : undefined}
								aria-describedby={describe(r, 'value')}
							/>
						{/if}
						{#if errors[r.key]?.value}<p id="{envFieldId(idp, r.key, 'value')}-error" class="error"><span aria-hidden="true">▲</span> {errors[r.key].value}</p>{/if}
					{/if}
				</td>

				<td class="secret" data-label="Secret">
					<!-- The visible word is "Secret"; the name adds which variable (it starts with the visible word). -->
					<label class="chk">
						<input type="checkbox" aria-label="Secret: {label}" checked={r.secret} onchange={(e) => toggleSecret(r, e.currentTarget.checked)} />
						<span aria-hidden="true">Secret</span>
					</label>
				</td>

				<td class="acts-c nolabel">
					<div class="acts">
						{#if revealed && isKept(r)}
							<!-- One button for both: the node keeps the keyboard focus through Reveal and Hide, so focus never has to be moved. -->
							<button type="button" id={id(r, 'reveal')} onclick={() => (shown ? onhide?.(r) : onreveal?.(r))}>{shown ? 'Hide' : 'Reveal'}<span class="sr"> {r.name}</span></button>
						{/if}
						<button type="button" id={id(r, 'remove')} onclick={() => remove(r)}>Remove<span class="sr"> {label}</span></button>
					</div>
				</td>
			</tr>
		{/each}
	</tbody>
</table>

<div class="typed">
	<label class="chk"><input type="checkbox" id="{idp}-showtyped" bind:checked={showTyped} /> Show typed values</label>
	<p class="hint" id="{idp}-showtyped-hint">A new value is masked while Secret is ticked and plain text when it is not. Show typed values shows what you typed in new rows; it needs no code and never shows saved secrets.</p>
</div>
{/if}

<div class="actions add">
	<button type="button" id="{idp}-add" onclick={add}>{addLabel}</button>
	{@render children?.()}
</div>

<style>
	table {
		width: 100%;
		border-collapse: collapse;
		margin: 0 0 1rem;
	}
	caption {
		text-align: left;
		font-weight: 700;
		padding: 0.5rem 0;
	}
	th,
	td {
		text-align: left;
		vertical-align: top;
		padding: 0.5rem 0.75rem;
		border-bottom: 1px solid var(--border);
		overflow-wrap: break-word;
	}
	thead th {
		background: var(--surface);
	}
	code {
		overflow-wrap: anywhere;
	}
	input[type='text'],
	input[type='password'],
	textarea {
		display: block;
		width: 100%;
		min-width: 0;
		min-height: var(--target);
		padding: 0.5rem 0.75rem;
		font: inherit;
		color: var(--text);
		background: var(--bg);
		border: 2px solid var(--border);
		border-radius: 0.5rem;
	}
	input.mono,
	textarea.mono {
		font-family: var(--mono);
		font-size: 0.9375rem;
	}
	input[aria-invalid='true'],
	textarea[aria-invalid='true'] {
		border-color: var(--danger);
	}
	input[readonly],
	textarea[readonly] {
		background: var(--surface);
	}
	.error {
		margin: 0.375rem 0 0;
		color: var(--danger);
		font-weight: 600;
	}
	.vlabel {
		display: block;
		font-weight: 600;
		margin-bottom: 0.25rem;
	}
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		padding: 0 0.25rem;
		font-weight: 400;
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.hiddenval {
		display: inline-flex;
		align-items: center;
		gap: 0.25rem 0.5rem;
		min-height: var(--target);
		flex-wrap: wrap;
	}
	.shownval {
		display: grid;
		gap: 0.5rem;
	}
	.shownval .row {
		display: flex;
		gap: 0.5rem;
		flex-wrap: wrap;
	}
	.shownval .hint,
	td .hint {
		margin: 0;
	}
	td > button.link {
		display: block;
	}
	.acts {
		display: flex;
		flex-wrap: wrap;
		gap: 0.25rem;
	}
	.typed {
		margin: 0 0 0.5rem;
	}
	.typed .hint {
		margin: 0 0 0 2rem;
		max-width: 40rem;
	}
	.add {
		margin-top: 0;
	}
	/* Cards below 1024 px: with the side navigation only about 480 px of content is left at 768 px, which broke the editable rows. */
	@media (max-width: 63.99rem) {
		table,
		tbody,
		tr,
		th,
		td,
		caption {
			display: block;
		}
		thead {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip-path: inset(50%);
		}
		tr {
			border: 1px solid var(--border);
			border-radius: 0.5rem;
			padding: 0.75rem 1rem;
			background: var(--surface);
			margin: 0 0 0.75rem;
		}
		th,
		td {
			border: 0;
			padding: 0.25rem 0;
		}
		tbody th[scope='row'] {
			font-weight: 700;
			margin: 0 0 0.25rem;
		}
		td::before,
		th[data-label]::before {
			content: attr(data-label);
			display: block;
			color: var(--muted);
			font-weight: 400;
		}
		td.secret::before,
		td.acts-c::before {
			display: none;
		}
		.acts {
			flex-direction: row;
		}
	}
	@media (min-width: 64rem) {
		th[scope='row'],
		td.namecell {
			width: 9.5rem;
		}
		th.c-secret,
		td.secret {
			width: 5.5rem;
		}
		td.acts-c {
			width: 6.5rem;
		}
		.acts {
			flex-direction: column;
			align-items: stretch;
		}
		.chk {
			padding: 0;
		}
	}
</style>
