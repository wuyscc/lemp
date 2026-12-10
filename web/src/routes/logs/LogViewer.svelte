<script lang="ts">
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { tick } from 'svelte';
	import { ArrowDown, Radio, Search } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { requestError } from '#lib/errors.js';
	import { listLogs, tailLog, type LogFile } from '#lib/api/system.js';
	import { GROUP_LABEL, LINE_CHOICES, MAX_BUFFER, MAX_QUERY } from '#lib/format.js';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	let logs = $derived(data.logs);
	const groups = $derived(
		(Object.keys(GROUP_LABEL) as LogFile['group'][])
			.map((g) => ({ group: g, files: logs.filter((l: LogFile) => l.group === g) }))
			.filter((g) => g.files.length > 0)
	);

	let id = $derived(data.logs[0]?.id ?? '');
	let lines = $state(200);
	let query = $state(''); // text box
	let q = $state(''); // committed search
	let follow = $state(false);
	let result = $state<{ key: string; rows: string[] }>();
	let retryCount = $state(0);
	const key = $derived(JSON.stringify([id, q, lines]));
	const rows = $derived(result?.key === key ? result.rows : []);
	let loading = $state(false);
	let error = $state('');
	let missing = $state(false);
	let refreshing = $state(false);
	let refreshError = $state('');
	const selected = $derived(logs.find((log) => log.id === id));
	let live = $state(false);
	let view: HTMLElement | undefined = $state();

	async function refreshLogs() {
		refreshing = true;
		refreshError = '';
		try {
			logs = await listLogs();
			if (!id) id = logs[0]?.id ?? '';
			else if (!logs.some((log) => log.id === id)) id = '';
			if (id) retryCount++;
		} catch (e) {
			refreshError = requestError(e);
		} finally {
			refreshing = false;
		}
	}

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
		const requestedKey = key;
		void retryCount;
		error = '';
		missing = false;
		live = false;
		loading = !!file;
		if (!file) {
			result = undefined;
			return;
		}
		let cancelled = false;
		let es: EventSource | undefined;
		const current = () => !cancelled && requestedKey === key;
		const qs = new URLSearchParams({ lines: String(n) });
		if (search) qs.set('q', search);
		tailLog(file, qs.toString())
			.then((r) => {
				if (!current()) return;
				result = { key: requestedKey, rows: r.lines };
				toBottom();
				if (!following) return;
				const sq = search ? `?${new URLSearchParams({ q: search })}` : '';
				es = new EventSource(`/api/v1/logs/${encodeURIComponent(file)}/stream${sq}`);
				es.addEventListener('ready', () => { if (current()) live = true; });
				es.addEventListener('lines', (ev) => {
					if (!current()) return;
					const stick = !view || view.scrollHeight - view.scrollTop - view.clientHeight < 40;
					result = { key: requestedKey, rows: [...rows, ...(JSON.parse((ev as MessageEvent).data) as string[])].slice(-MAX_BUFFER) };
					if (stick) toBottom();
				});
				es.addEventListener('fail', () => {
					if (!current()) return;
					error = 'The log can no longer be followed.';
					live = false;
					es?.close();
				});
				es.onerror = () => {
					if (!current()) return;
					live = false;
					// CLOSED means the browser gave up (e.g. session expired); otherwise it reconnects.
					if (es?.readyState === EventSource.CLOSED) error = 'Lost the connection to the log stream.';
				};
			})
			.catch((e) => {
				if (!current()) return;
				if (e instanceof ApiError && e.status === 404 && e.code === 'not_found') {
					missing = true;
					result = undefined;
				} else error = requestError(e);
			})
			.finally(() => {
				if (current()) loading = false;
			});
		return () => {
			cancelled = true;
			es?.close();
		};
	});

	const label = 'text-xs font-medium text-muted-foreground';
</script>

<svelte:head><title>Logs · meow</title></svelte:head>

<PageHeader title="Logs" subtitle="Nginx, site, PHP-FPM, and database logs." />

{#if logs.length === 0}
	<div class="grid justify-items-start gap-3 border bg-card p-4 text-sm">
		<p>No log files found.</p>
		<Button variant="outline" disabled={refreshing} onclick={refreshLogs}>Refresh log list</Button>
		{#if refreshError}<p role="alert" class="text-xs text-destructive">{refreshError}</p>{/if}
	</div>
{:else}
	<form
		role="search"
		class="flex flex-wrap items-end gap-3 border border-b-0 bg-card p-3"
		onsubmit={(e) => {
			e.preventDefault();
			q = query.trim();
		}}
	>
		<div class="grid min-w-0 basis-full gap-1.5 sm:min-w-48 sm:max-w-sm sm:flex-1">
			<label for="log-file" class={label}>Log file</label>
			<NativeSelect id="log-file" class="w-full" bind:value={id} onchange={() => (refreshError = '')}>
				{#if !id}<option value="" disabled>Choose a log file</option>{/if}
				{#each groups as g (g.group)}
					<optgroup label={GROUP_LABEL[g.group]}>
						{#each g.files as f (f.id)}<option value={f.id}>{f.label}</option>{/each}
					</optgroup>
				{/each}
			</NativeSelect>
		</div>
		<div class="grid gap-1.5">
			<label for="log-lines" class={label}>Lines</label>
			<NativeSelect id="log-lines" class="w-28" bind:value={lines}>
				{#each LINE_CHOICES as n}<option value={n}>{n}</option>{/each}
			</NativeSelect>
		</div>
		<div class="grid min-w-0 flex-1 basis-36 gap-1.5 sm:max-w-md">
			<label for="log-q" class={label}>Search</label>
			<Input id="log-q" type="search" bind:value={query} maxlength={MAX_QUERY} placeholder="Find text in the log" autocomplete="off" spellcheck="false" />
		</div>
		<Button type="submit" variant="outline" class="text-xs"><Search />Search</Button>
		<Button variant={follow ? 'default' : 'outline'} aria-pressed={follow} disabled={!id || missing}
			onclick={() => (follow = !follow)} class="text-xs">
			<Radio />{follow ? 'Stop following' : 'Follow'}
		</Button>
	</form>

	{#if missing}
		<div class="grid justify-items-start gap-3 border bg-card p-4 text-sm">
			<p role="status">{selected?.label ?? 'This log'} is unavailable. Refresh the log list to check for it again.</p>
			<Button variant="outline" disabled={refreshing} onclick={refreshLogs}>Refresh log list</Button>
			{#if refreshError}<p role="alert" class="text-xs text-destructive">{refreshError}</p>{/if}
		</div>
	{:else if error}
		<div class="border bg-card px-4 py-2"><RetryMessage message={error} retry={() => retryCount++} /></div>
	{/if}

	{#if !id}
		<p class="border bg-card p-4 text-sm text-muted-foreground">Choose a log file to view its output.</p>
	{:else if result?.key === key}
		<div class="relative border bg-card">
			<!-- A scrollable region must be keyboard-focusable. -->
			<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
			<pre bind:this={view} tabindex="0" aria-label="Log output" aria-busy={loading}
				class="h-[max(16rem,calc(100dvh-18rem))] overflow-auto p-3 pb-12 text-xs leading-relaxed whitespace-pre-wrap wrap-anywhere">{#if rows.length === 0}<span class="text-muted-foreground">{q ? 'No matching lines.' : 'The log is empty.'}</span>{:else}{rows.join('\n')}{/if}</pre>
			<Button variant="outline" size="icon-sm" aria-label="Scroll to bottom" onclick={toBottom} class="absolute right-3 bottom-3 bg-card"><ArrowDown /></Button>
		</div>
		<p class="pt-2 text-xs text-muted-foreground">{rows.length} {rows.length === 1 ? 'line' : 'lines'}{q ? ` matching “${q}”` : ''}{follow && live ? ' · Live' : follow && !error ? ' · Connecting…' : ''}</p>
	{:else if !missing && (loading || !error)}
		{#key key}<LoadingPlaceholder label="Loading log output" kind="log" />{/key}
	{/if}
{/if}
