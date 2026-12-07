<script lang="ts">
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { tick } from 'svelte';
	import { ArrowDown, Radio, Search } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import { requestError } from '#lib/errors.js';
	import { tailLog, type LogFile } from '#lib/api/system.js';
	import { GROUP_LABEL, LINE_CHOICES, MAX_BUFFER, MAX_QUERY } from '#lib/format.js';

	let { data } = $props();
	const groups = $derived(
		(Object.keys(GROUP_LABEL) as LogFile['group'][])
			.map((g) => ({ group: g, files: data.logs.filter((l: LogFile) => l.group === g) }))
			.filter((g) => g.files.length > 0)
	);

	let id = $state('');
	let lines = $state(200);
	let query = $state(''); // text box
	let q = $state(''); // committed search
	let follow = $state(false);
	let rows = $state<string[]>([]);
	let loading = $state(false);
	let error = $state('');
	let live = $state(false);
	let view: HTMLElement | undefined = $state();

	$effect(() => {
		if (!id && data.logs.length > 0) id = data.logs[0].id;
	});

	async function toBottom() {
		await tick();
		if (view) view.scrollTop = view.scrollHeight;
	}

	// Loads the tail, then (when following) streams new lines. Re-runs and
	// cleans up when the file, search, line count or follow toggle changes.
	$effect(() => {
		const file = id;
		const search = q;
		const n = lines;
		const following = follow;
		if (!file) return;
		let cancelled = false;
		let es: EventSource | undefined;
		loading = true;
		error = '';
		live = false;
		const qs = new URLSearchParams({ lines: String(n) });
		if (search) qs.set('q', search);
		tailLog(file, qs.toString())
			.then((r) => {
				if (cancelled) return;
				rows = r.lines;
				toBottom();
				if (!following) return;
				const sq = search ? `?${new URLSearchParams({ q: search })}` : '';
				es = new EventSource(`/api/v1/logs/${encodeURIComponent(file)}/stream${sq}`);
				es.addEventListener('ready', () => (live = true));
				es.addEventListener('lines', (ev) => {
					const stick = !view || view.scrollHeight - view.scrollTop - view.clientHeight < 40;
					rows = [...rows, ...(JSON.parse((ev as MessageEvent).data) as string[])].slice(-MAX_BUFFER);
					if (stick) toBottom();
				});
				es.addEventListener('fail', () => {
					error = 'The log can no longer be followed.';
					live = false;
					es?.close();
				});
				es.onerror = () => {
					live = false;
					// CLOSED means the browser gave up (e.g. session expired); otherwise it reconnects.
					if (es?.readyState === EventSource.CLOSED) error = 'Lost the connection to the log stream.';
				};
			})
			.catch((e) => {
				if (!cancelled) {
					rows = [];
					error = requestError(e);
				}
			})
			.finally(() => {
				if (!cancelled) loading = false;
			});
		return () => {
			cancelled = true;
			es?.close();
		};
	});

	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const label = 'text-[10px] tracking-[0.14em] text-muted-foreground uppercase';
</script>

<svelte:head><title>Logs · meow</title></svelte:head>

<PageHeader title="Logs" subtitle="nginx, site, PHP-FPM and database logs">
	<Button variant={follow ? 'default' : 'outline'} aria-pressed={follow} disabled={!id} onclick={() => (follow = !follow)} class="h-9 text-[11px] tracking-[0.14em] uppercase">
		<Radio />{follow ? (live ? 'Following' : 'Connecting…') : 'Follow'}
	</Button>
</PageHeader>

{#if data.error}
	<HelperUnavailable />
{:else if data.logs.length === 0}
	<div class="border bg-card p-8 text-center text-sm">No log files found.</div>
{:else}
	<form
		role="search"
		class="flex flex-wrap items-end gap-3 pb-4"
		onsubmit={(e) => {
			e.preventDefault();
			q = query.trim();
		}}
	>
		<div class="grid min-w-48 flex-1 gap-1.5 sm:max-w-xs">
			<label for="log-file" class={label}>Log file</label>
			<NativeSelect id="log-file" class={sel} bind:value={id}>
				{#each groups as g (g.group)}
					<optgroup label={GROUP_LABEL[g.group]}>
						{#each g.files as f (f.id)}<option value={f.id}>{f.label}</option>{/each}
					</optgroup>
				{/each}
			</NativeSelect>
		</div>
		<div class="grid gap-1.5">
			<label for="log-lines" class={label}>Lines</label>
			<NativeSelect id="log-lines" class="{sel} w-28" bind:value={lines}>
				{#each LINE_CHOICES as n}<option value={n}>{n}</option>{/each}
			</NativeSelect>
		</div>
		<div class="grid min-w-48 flex-1 gap-1.5 sm:max-w-sm">
			<label for="log-q" class={label}>Search</label>
			<Input id="log-q" type="search" bind:value={query} maxlength={MAX_QUERY} placeholder="text to find" autocomplete="off" spellcheck="false" />
		</div>
		<Button type="submit" variant="outline" class="h-9 text-[11px] tracking-[0.14em] uppercase"><Search />Search</Button>
	</form>

	{#if error}<p role="alert" class="mb-4 border border-destructive px-3 py-2 text-xs text-destructive">{error}</p>{/if}

	<div class="relative border bg-card">
		<!-- A scrollable region must be keyboard-focusable. -->
		<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
		<pre
			bind:this={view}
			tabindex="0"
			aria-label="Log output"
			aria-busy={loading}
			class="h-[60vh] overflow-auto p-3 text-[11px] leading-relaxed whitespace-pre-wrap break-all md:text-xs">{#if rows.length === 0 && loading}<span class="grid gap-2">{#each ['w-3/4', 'w-5/6', 'w-2/3', 'w-4/5', 'w-1/2', 'w-11/12', 'w-3/5', 'w-4/6'] as w, i (i)}<Skeleton class="h-3.5 {w}" />{/each}</span>{:else if rows.length === 0}<span class="text-muted-foreground">{q ? 'No matching lines.' : 'The log is empty.'}</span>{:else}{rows.join('\n')}{/if}</pre>
		<Button variant="outline" size="icon-sm" aria-label="Scroll to bottom" onclick={toBottom} class="absolute right-3 bottom-3 bg-card"><ArrowDown /></Button>
	</div>
	<p class="pt-2 text-xs text-muted-foreground">{rows.length} {rows.length === 1 ? 'line' : 'lines'}{q ? ` matching “${q}”` : ''}</p>
{/if}
