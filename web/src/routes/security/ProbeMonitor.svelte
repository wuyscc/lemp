<script lang="ts">
	import { untrack } from 'svelte';
	import type { ColumnDef } from '@tanstack/table-core';
	import { ChevronDown, ChevronRight, RefreshCw, Save, Shield, ShieldAlert, ShieldCheck } from '@lucide/svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import DataTable from '#lib/components/DataTable.svelte';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import Field from '#lib/components/Field.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import { toast } from '#lib/toast.js';
	import type { ProbeFinding, ProbeMonitorStatus, ProbePolicy as ProbePolicyType } from '#lib/api/host-security.js';
	import {
		createProbeMonitorController,
		feedDotClass,
		feedStatusText,
		MODE_LABEL,
		MODE_VARIANT,
		PROBE_PAGE_SIZE,
		type ProbeBlock
	} from '#lib/probe-monitor.js';
	import ProbePolicy from './ProbePolicy.svelte';

	let {
		initial = null,
		policy = null,
		editable = true,
		refreshPolicy
	}: {
		initial?: ProbeMonitorStatus | null;
		policy?: ProbePolicyType | null;
		editable?: boolean;
		refreshPolicy?: () => Promise<void>;
	} = $props();

	const controller = createProbeMonitorController({
		initial: untrack(() => initial),
		onChange: (next) => {
			pm = next;
		}
	});
	let pm = $state(controller.state);

	$effect(() => {
		controller.hydrate(initial);
	});

	$effect(() => {
		void controller.ensureLoaded();
	});

	const localTime = (stamp: string) => new Date(stamp).toLocaleString();

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (await controller.save()) {
			toast.success('Probe monitoring settings saved');
		}
	}

	async function dismissVisible() {
		const count = await controller.dismissVisible();
		if (count > 0) {
			toast.success(`Dismissed ${count} finding${count === 1 ? '' : 's'}`);
		}
	}
</script>

<div class="space-y-4">
	{#if pm.current}
		{@const current = pm.current}
		<div class="border bg-card p-3 space-y-2">
			<div class="flex flex-wrap items-center justify-between gap-2">
				<div class="flex flex-wrap items-center gap-2.5 text-xs">
					<span class="flex items-center gap-1.5 font-medium">
						Monitoring:
						<Badge variant={MODE_VARIANT[current.config.mode]}>{MODE_LABEL[current.config.mode]}</Badge>
					</span>
					{#if current.last_run}
						<span class="text-muted-foreground">Last run {localTime(current.last_run)}</span>
					{/if}
					{#if current.feeds.length}
						<button
							type="button"
							class="inline-flex items-center gap-1.5 rounded px-1.5 py-0.5 text-xs text-muted-foreground hover:bg-muted hover:text-foreground"
							aria-expanded={pm.feedsExpanded}
							onclick={() => controller.toggleFeedsExpanded()}
						>
							<span class="size-2 rounded-full {pm.feedSummaryDot}" aria-hidden="true"></span>
							<span>Feeds: {pm.feedsOkCount}/{current.feeds.length} ok</span>
							{#if pm.feedsExpanded}<ChevronDown class="size-3.5" />{:else}<ChevronRight class="size-3.5" />{/if}
						</button>
					{/if}
					<span class="text-muted-foreground">
						{current.blocks.length} active block{current.blocks.length === 1 ? '' : 's'}
					</span>
				</div>
				{#if current.uncovered.length}
					<span class="text-xs text-amber-600 dark:text-amber-400">
						Uncovered sites: {current.uncovered.join(', ')}
					</span>
				{/if}
			</div>

			{#if pm.feedsExpanded && current.feeds.length}
				<ul class="grid gap-1.5 border-t pt-2 text-xs text-muted-foreground sm:grid-cols-2 lg:grid-cols-3">
					{#each current.feeds as feed (feed.name)}
						<li class="flex items-center gap-2">
							<span class="size-2 shrink-0 rounded-full {feedDotClass(feed)}" aria-hidden="true"></span>
							<span class="font-medium text-foreground">{feed.name}</span>
							<span class="truncate">{feedStatusText(feed, localTime)}</span>
						</li>
					{/each}
				</ul>
			{/if}
		</div>

		{#if current.error}<Alert.Root variant="destructive">{current.error}</Alert.Root>{/if}
		{#if pm.error}<Alert.Root variant="destructive">{pm.error}</Alert.Root>{/if}

		<div class="flex flex-wrap items-center gap-1 border-b pb-2" role="tablist" aria-label="Probe monitoring sections">
			<Button
				type="button"
				role="tab"
				aria-selected={pm.section === 'findings'}
				size="sm"
				variant={pm.section === 'findings' ? 'default' : 'ghost'}
				onclick={() => controller.setSection('findings')}
			>
				Findings ({pm.undismissedCount})
			</Button>
			<Button
				type="button"
				role="tab"
				aria-selected={pm.section === 'blocks'}
				size="sm"
				variant={pm.section === 'blocks' ? 'default' : 'ghost'}
				onclick={() => controller.setSection('blocks')}
			>
				Active blocks ({current.blocks.length})
			</Button>
			<Button
				type="button"
				role="tab"
				aria-selected={pm.section === 'settings'}
				size="sm"
				variant={pm.section === 'settings' ? 'default' : 'ghost'}
				onclick={() => controller.setSection('settings')}
			>
				Settings
			</Button>
		</div>

		{#if pm.section === 'findings'}
			<div class="flex flex-wrap items-center justify-between gap-3">
				<div class="flex flex-wrap items-center gap-3">
					<Input
						type="search"
						bind:value={() => pm.query, (v) => controller.setQuery(v)}
						placeholder="Filter IP, site, or rule…"
						aria-label="Filter findings"
						class="h-8 w-56"
					/>
					<label for="probe-hide-dismissed" class="flex items-center gap-2 text-xs">
						<Checkbox
							id="probe-hide-dismissed"
							bind:checked={() => pm.hideDismissed, (v) => controller.setHideDismissed(v)}
						/>
						Hide dismissed
					</label>
					<label for="probe-exposure-only" class="flex items-center gap-2 text-xs">
						<Checkbox
							id="probe-exposure-only"
							bind:checked={() => pm.exposureOnly, (v) => controller.setExposureOnly(v)}
						/>
						Possible exposure
					</label>
				</div>
				<div class="flex flex-wrap items-center gap-2">
					{#if pm.visibleUndismissedCount > 0}
						<Button
							type="button"
							variant="outline"
							size="sm"
							disabled={pm.busy || pm.dismissingAll}
							onclick={dismissVisible}
						>
							{pm.dismissingAll ? 'Dismissing…' : `Dismiss visible (${pm.visibleUndismissedCount})`}
						</Button>
					{/if}
					<Button variant="outline" size="sm" disabled={pm.busy} onclick={() => controller.refresh(pm.offset)}>
						<RefreshCw class={pm.busy ? 'animate-spin' : ''} />
						Refresh
					</Button>
				</div>
			</div>

			{#if current.findings.length === 0}
				<EmptyState
					icon={ShieldCheck}
					title="No probe findings on this page"
					description={current.config.mode === 'off'
						? 'Probe monitoring is currently turned off. Enable Report only or Active blocking in Settings to inspect Nginx probe logs.'
						: 'No matching probes have been recorded for this page.'}
				>
					{#snippet actions()}
						{#if current.config.mode === 'off'}
							<Button type="button" size="sm" onclick={() => controller.setSection('settings')}>Open settings</Button>
						{/if}
					{/snippet}
				</EmptyState>
			{:else if pm.visibleFindings.length === 0}
				<div class="flex flex-wrap items-center justify-between gap-2 border border-dashed bg-card px-4 py-6 text-sm text-muted-foreground">
					<span>No findings match the current filters on this page.</span>
					<Button type="button" variant="outline" size="sm" onclick={() => controller.resetFilters()}>Reset filters</Button>
				</div>
			{:else}
				{#snippet ipCell(f: ProbeFinding)}
					<div class="flex flex-wrap items-center gap-1.5">
						<code class="font-mono text-xs">{f.address}</code>
						{#if pm.blockedAddresses.has(f.address)}
							<Badge variant="destructive">Blocked</Badge>
						{/if}
					</div>
				{/snippet}
				{#snippet siteCell(f: ProbeFinding)}
					<span class="text-sm wrap-anywhere">{f.site}</span>
				{/snippet}
				{#snippet ruleCell(f: ProbeFinding)}
					<span class="text-xs text-muted-foreground">{f.rule.replaceAll('-', ' ')}</span>
				{/snippet}
				{#snippet signalsCell(f: ProbeFinding)}
					<div class="flex flex-wrap gap-1">
						{#if f.possible_exposure}
							<Badge variant="destructive">Possible exposure</Badge>
						{/if}
						{#if f.sources?.length}
							{#each f.sources as source (source)}
								<Badge variant="secondary">{source}</Badge>
							{/each}
						{/if}
						{#if f.dismissed}
							<Badge variant="outline">Dismissed</Badge>
						{/if}
						{#if !f.possible_exposure && !f.sources?.length && !f.dismissed}
							<span class="text-xs text-muted-foreground">—</span>
						{/if}
					</div>
				{/snippet}
				{#snippet lastSeenCell(f: ProbeFinding)}
					<span class="text-xs text-muted-foreground whitespace-nowrap">{localTime(f.last_seen)}</span>
				{/snippet}
				{#snippet actionsCell(f: ProbeFinding)}
					{@const blocked = pm.blockedAddresses.has(f.address)}
					<div class="flex justify-end gap-1.5">
						{#if !f.dismissed}
							<Button variant="outline" size="sm" disabled={pm.busy} onclick={() => controller.handle(f.id, 'dismiss')}>Dismiss</Button>
						{/if}
						{#if blocked}
							<Button variant="outline" size="sm" disabled={pm.busy} onclick={() => controller.handle(f.id, 'unblock')}>Unblock</Button>
						{:else if current.config.mode === 'active' && !current.proxy}
							<Button variant="outline" size="sm" disabled={pm.busy} onclick={() => controller.handle(f.id, 'block')}>Block 1h</Button>
						{/if}
					</div>
				{/snippet}
				{@const findingColumns: ColumnDef<ProbeFinding, unknown>[] = [
					{ id: 'address', header: 'IP', cell: ({ row }) => renderSnippet(ipCell, row.original) },
					{ id: 'site', header: 'Site', cell: ({ row }) => renderSnippet(siteCell, row.original) },
					{ id: 'rule', header: 'Rule', cell: ({ row }) => renderSnippet(ruleCell, row.original) },
					{ id: 'count', header: 'Hits', meta: { headClass: 'text-right', cellClass: 'text-right tabular-nums' }, accessorKey: 'count' },
					{ id: 'signals', header: 'Signals', cell: ({ row }) => renderSnippet(signalsCell, row.original) },
					{ id: 'last_seen', header: 'Last seen', cell: ({ row }) => renderSnippet(lastSeenCell, row.original) },
					{ id: 'actions', header: 'Actions', meta: { headClass: 'text-right', srOnlyHeader: true }, cell: ({ row }) => renderSnippet(actionsCell, row.original) }
				]}
				<DataTable
					data={pm.visibleFindings}
					columns={findingColumns}
					responsive={false}
					stickyHeader={true}
					getRowId={(f) => f.id}
					class="max-h-[520px] overflow-auto"
				/>
			{/if}

			<div class="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
				<span>
					Showing {pm.visibleFindings.length} of {current.findings.length} on page {pm.pageNumber}
				</span>
				{#if pm.offset > 0 || current.more}
					<div class="flex gap-2">
						<Button variant="outline" size="sm" disabled={pm.busy || pm.offset === 0} onclick={() => controller.refresh(pm.offset - PROBE_PAGE_SIZE)}>
							Previous
						</Button>
						<Button variant="outline" size="sm" disabled={pm.busy || !current.more} onclick={() => controller.refresh(pm.offset + PROBE_PAGE_SIZE)}>
							Next
						</Button>
					</div>
				{/if}
			</div>
		{:else if pm.section === 'blocks'}
			{#if current.blocks.length === 0}
				<EmptyState
					icon={Shield}
					title="No active probe blocks"
					description="Temporary 1-hour blocks added automatically in Active blocking mode or manually from Findings appear here."
				/>
			{:else}
				{#snippet blockIpCell(b: ProbeBlock)}
					<code class="font-mono text-xs">{b.address}</code>
				{/snippet}
				{#snippet blockUntilCell(b: ProbeBlock)}
					<span class="text-xs text-muted-foreground whitespace-nowrap">{localTime(b.until)}</span>
				{/snippet}
				{#snippet blockActionCell(b: ProbeBlock)}
					{@const match = current.findings.find((f) => f.address === b.address)}
					<div class="flex justify-end">
						{#if match}
							<Button variant="outline" size="sm" disabled={pm.busy} onclick={() => controller.handle(match.id, 'unblock')}>
								Unblock
							</Button>
						{:else}
							<span class="text-xs text-muted-foreground">—</span>
						{/if}
					</div>
				{/snippet}
				{@const blockColumns: ColumnDef<ProbeBlock, unknown>[] = [
					{ id: 'address', header: 'IP address', cell: ({ row }) => renderSnippet(blockIpCell, row.original) },
					{ id: 'until', header: 'Block expires', cell: ({ row }) => renderSnippet(blockUntilCell, row.original) },
					{ id: 'actions', header: 'Actions', meta: { headClass: 'text-right', srOnlyHeader: true }, cell: ({ row }) => renderSnippet(blockActionCell, row.original) }
				]}
				<DataTable
					data={current.blocks}
					columns={blockColumns}
					responsive={false}
					stickyHeader={true}
					getRowId={(b) => b.address}
					class="max-h-[520px] overflow-auto"
				/>
			{/if}
		{:else}
			<div class="grid gap-4">
				<Panel title="Probe monitoring">
					<form class="grid max-w-xl gap-3" onsubmit={save}>
						<Field id="probe-monitor-mode" label="Monitoring mode">
							<NativeSelect
								id="probe-monitor-mode"
								bind:value={() => pm.mode, (v) => controller.setMode(v)}
								disabled={pm.busy}
							>
								<option value="off">Off</option>
								<option value="report">Report only</option>
								<option value="active" disabled={current.proxy}>Active blocking</option>
							</NativeSelect>
						</Field>
						{#if current.proxy}
							<p class="text-xs text-muted-foreground">Proxy and CDN connections support report-only monitoring.</p>
						{/if}
						<label for="probe-monitor-reputation" class="flex items-center gap-2 text-sm">
							<Checkbox
								id="probe-monitor-reputation"
								bind:checked={() => pm.reputation, (v) => controller.setReputation(v)}
								disabled={pm.busy}
							/>
							Use Spamhaus DROP, SANS DShield, FireHOL Level 1, and blocklist.de to corroborate probes
						</label>
						<Field id="probe-monitor-allow" label="Allowlist" hint="Enter IP addresses or CIDRs, one per line.">
							<Textarea
								id="probe-monitor-allow"
								bind:value={() => pm.allow, (v) => controller.setAllow(v)}
								disabled={pm.busy}
								rows={3}
								class="font-mono text-xs"
							/>
						</Field>
						<div>
							<Button type="submit" disabled={pm.busy}>
								<Save />
								{pm.busy ? 'Saving…' : 'Save monitoring settings'}
							</Button>
						</div>
					</form>
				</Panel>
				{#if policy && refreshPolicy}
					<ProbePolicy initial={policy} {editable} refresh={refreshPolicy} />
				{/if}
			</div>
		{/if}
	{:else if pm.busy}
		<p class="text-sm text-muted-foreground">Loading probe monitoring…</p>
	{:else if pm.error}
		<Alert.Root variant="destructive" class="flex items-center justify-between gap-3">
			<span>{pm.error}</span>
			<Button variant="outline" size="sm" onclick={() => controller.refresh(0)}>Retry</Button>
		</Alert.Root>
	{:else}
		<EmptyState
			icon={ShieldAlert}
			title="Probe monitoring unavailable"
			description="Could not load probe monitoring status."
		>
			{#snippet actions()}
				<Button variant="outline" size="sm" onclick={() => controller.refresh(0)}>Retry</Button>
			{/snippet}
		</EmptyState>
	{/if}
</div>
