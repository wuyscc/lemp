<script lang="ts">
	import EmptyState from '#lib/components/EmptyState.svelte';
	import type { ColumnDef } from '@tanstack/table-core';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import Combobox from '#lib/components/Combobox.svelte';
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
	import { clockTime, dayOf, filterEntries, humanBytes, looksLikeAccessLog, parseAccessLine, statusClass, type AccessEntry, type StatusClass } from '#lib/access-log.js';
	import { GROUP_LABEL, LINE_CHOICES, MAX_BUFFER, MAX_QUERY } from '#lib/format.js';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	let logs = $derived(data.logs);
	const groups = $derived(
		(Object.keys(GROUP_LABEL) as LogFile['group'][])
			.map((g) => ({ group: g, files: logs.filter((l: LogFile) => l.group === g) }))
			.filter((g) => g.files.length > 0)
	);

	const comboboxGroups = $derived(
		groups.map((g) => ({
			key: g.group,
			label: GROUP_LABEL[g.group],
			items: g.files.map((f) => ({
				value: f.id,
				label: f.label,
				filterValue: `${GROUP_LABEL[g.group]} ${f.label} ${f.id}`
			}))
		}))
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
	// Access logs in the meow_json format get a table with filters; the raw text stays one click away.
	let mode = $state<'table' | 'raw'>('table');
	let statusF = $state<StatusClass>('all');
	let methodF = $state('');
	const structured = $derived(looksLikeAccessLog(rows));
	const entries = $derived(structured ? rows.map(parseAccessLine).filter((e): e is AccessEntry => e !== null) : []);
	const methods = $derived([...new Set(entries.map((e) => e.method).filter(Boolean))].sort());
	const shownEntries = $derived(filterEntries(entries, statusF, methodF));
	const showTable = $derived(structured && mode === 'table');
	const STATUS_TONE: Record<string, string> = { '2xx': 'text-ok', '3xx': 'text-muted-foreground', '4xx': 'text-primary', '5xx': 'text-destructive', other: '' };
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
	<EmptyState title="No log files found" description="Nginx, site, PHP-FPM and database logs appear here once they exist.">
		{#snippet actions()}
			<Button variant="outline" disabled={refreshing} onclick={refreshLogs}>Refresh log list</Button>
			{#if refreshError}<p role="alert" class="text-xs text-destructive">{refreshError}</p>{/if}
		{/snippet}
	</EmptyState>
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
			<Combobox
				id="log-file"
				value={id}
				displayLabel={selected?.label ?? 'Choose a log file…'}
				muted={!selected}
				placeholder="Filter log files…"
				emptyText="No matching log files."
				groups={comboboxGroups}
				contentClass="w-(--bits-popover-anchor-width) min-w-60 p-0"
				listClass="max-h-72"
				onSelect={(next) => {
					id = next;
					refreshError = '';
				}}
			/>
		</div>
		<div class="grid gap-1.5">
			<label for="log-lines" class={label}>Lines</label>
			<NativeSelect id="log-lines" class="w-28" bind:value={lines}>
				{#each LINE_CHOICES as n}<option value={n}>{n}</option>{/each}
			</NativeSelect>
		</div>
		<div class="grid min-w-0 flex-1 basis-36 gap-1.5 sm:max-w-md">
			<label for="log-q" class={label}>Search</label>
			<div class="relative">
				<Search class="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" aria-hidden="true" />
				<Input id="log-q" type="search" bind:value={query} class="pl-8" maxlength={MAX_QUERY} placeholder="Find text in the log" autocomplete="off" spellcheck="false" />
			</div>
		</div>
		<Button type="submit" variant="outline" class="text-xs"><Search />Search</Button>
		<Button variant={follow ? 'default' : 'outline'} aria-pressed={follow} disabled={!id || missing}
			onclick={() => (follow = !follow)} class="text-xs">
			<Radio />{follow ? 'Stop following' : 'Follow'}
		</Button>
	</form>

	{#if missing}
		<EmptyState title={`${selected?.label ?? 'This log'} is unavailable`} description="The file is missing or unreadable. Refresh the log list to check for it again.">
			{#snippet actions()}
				<Button variant="outline" disabled={refreshing} onclick={refreshLogs}>Refresh log list</Button>
				{#if refreshError}<p role="alert" class="text-xs text-destructive">{refreshError}</p>{/if}
			{/snippet}
		</EmptyState>
	{:else if error}
		<div class="border bg-card px-4 py-2"><RetryMessage message={error} retry={() => retryCount++} /></div>
	{/if}

	{#if !id}
		<EmptyState title="Choose a log file" description="Pick a log from the list above to view its output." />
	{:else if result?.key === key}
		<div class="relative border bg-card">
			<!-- A scrollable region must be keyboard-focusable. -->
			<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
			{#if structured}
				<div class="flex flex-wrap items-end gap-3 border-b p-3">
					<div class="grid gap-1.5">
						<label for="log-view" class={label}>View</label>
						<NativeSelect id="log-view" class="w-28" bind:value={mode}>
							<option value="table">Table</option>
							<option value="raw">Raw</option>
						</NativeSelect>
					</div>
					{#if showTable}
						<div class="grid gap-1.5">
							<label for="log-status" class={label}>Status</label>
							<NativeSelect id="log-status" class="w-28" bind:value={statusF}>
								{#each ['all', '2xx', '3xx', '4xx', '5xx'] as s}<option value={s}>{s === 'all' ? 'All' : s}</option>{/each}
							</NativeSelect>
						</div>
						<div class="grid gap-1.5">
							<label for="log-method" class={label}>Method</label>
							<NativeSelect id="log-method" class="w-28" bind:value={methodF}>
								<option value="">All</option>
								{#each methods as m}<option value={m}>{m}</option>{/each}
							</NativeSelect>
						</div>
					{/if}
				</div>
			{/if}
			{#if showTable}
				<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
				<div bind:this={view} tabindex="0" role="region" aria-label="Log output" aria-busy={loading} class="h-[max(16rem,calc(100dvh-22rem))] overflow-auto pb-12">
					{#if shownEntries.length === 0}
						<p class="p-3 text-xs text-muted-foreground">No lines match the filters.</p>
					{:else}
						{#snippet logTimeCell({ entry, index }: { entry: AccessEntry; index: number })}
							<span title={entry.time}>{#if index === 0 || dayOf(entry.time) !== dayOf(shownEntries[index - 1].time)}<span class="mr-1">{dayOf(entry.time)}</span>{/if}{clockTime(entry.time)}</span>
						{/snippet}
						{#snippet logStatusCell(e: AccessEntry)}
							<span class={STATUS_TONE[statusClass(e.status)]}>{e.status}</span>
						{/snippet}
						{@const logColumns: ColumnDef<AccessEntry, unknown>[] = [
							{ id: 'time', header: 'Time', meta: { headClass: 'px-3 py-1.5', cellClass: 'px-3 py-1 whitespace-nowrap tabular-nums text-muted-foreground' }, cell: ({ row }) => renderSnippet(logTimeCell, { entry: row.original, index: row.index }) },
							{ id: 'status', header: 'Status', meta: { headClass: 'px-2 py-1.5', cellClass: 'px-2 py-1 font-medium tabular-nums' }, cell: ({ row }) => renderSnippet(logStatusCell, row.original) },
							{ id: 'method', header: 'Method', meta: { headClass: 'px-2 py-1.5', cellClass: 'px-2 py-1' }, accessorKey: 'method' },
							{ id: 'host', header: 'Host', meta: { headClass: 'px-2 py-1.5', cellClass: 'px-2 py-1 wrap-anywhere' }, accessorKey: 'host' },
							{ id: 'uri', header: 'Path', meta: { headClass: 'px-2 py-1.5', cellClass: 'px-2 py-1 font-mono wrap-anywhere' }, accessorKey: 'uri' },
							{ id: 'bytes', header: 'Size', meta: { headClass: 'px-2 py-1.5 text-right', cellClass: 'px-2 py-1 text-right whitespace-nowrap tabular-nums' }, accessorFn: (row) => humanBytes(row.bytes) },
							{ id: 'seconds', header: 'Time taken', meta: { headClass: 'px-3 py-1.5 text-right', cellClass: 'px-3 py-1 text-right whitespace-nowrap tabular-nums' }, accessorFn: (row) => `${(row.seconds * 1000).toFixed(0)} ms` }
						]}
						<DataTable
							data={shownEntries}
							columns={logColumns}
							bordered={false}
							responsive={false}
							stickyHeader
							tableClass="text-xs"
							rowClass={() => 'align-top'}
							rowTitle={(e) => `${e.ip} · ${e.agent}${e.referer && e.referer !== '-' ? ' · ' + e.referer : ''}`}
						/>
					{/if}
				</div>
			{:else}
			<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
			<pre bind:this={view} tabindex="0" aria-label="Log output" aria-busy={loading}
				class="h-[max(16rem,calc(100dvh-18rem))] overflow-auto p-3 pb-12 text-xs leading-relaxed whitespace-pre-wrap wrap-anywhere">{#if rows.length === 0}<span class="text-muted-foreground">{q ? 'No matching lines.' : 'The log is empty.'}</span>{:else}{rows.join('\n')}{/if}</pre>
			{/if}
			<Button variant="outline" size="icon-sm" aria-label="Scroll to bottom" onclick={toBottom} class="absolute right-3 bottom-3 bg-card"><ArrowDown /></Button>
		</div>
		<p class="pt-2 text-xs text-muted-foreground">{showTable ? `${shownEntries.length} of ${rows.length}` : rows.length} {rows.length === 1 ? 'line' : 'lines'}{q ? ` matching “${q}”` : ''}{follow && live ? ' · Live' : follow && !error ? ' · Connecting…' : ''}</p>
	{:else if !missing && (loading || !error)}
		{#key key}<LoadingPlaceholder label="Loading log output" kind="log" />{/key}
	{/if}
{/if}
