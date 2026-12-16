<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { invalidateAll } from '$app/navigation';
	import { FileCheck2, Play, RefreshCw, RotateCw, Square, X } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import { can } from '#lib/access.js';
	import Chip from '#lib/components/Chip.svelte';
	import ServiceBadge from '#lib/components/ServiceBadge.svelte';
	import { runAction } from '#lib/run-action.js';
	import { serviceAction, testServiceConfig, type Service, type ServiceAction } from '#lib/api/system.js';
	import { toast } from '#lib/toast.js';
	import { btn } from '#lib/table-classes.js';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	let busy = $state<string | null>(null); // "unit action"
	let error = $state('');
	let toStop = $state<Service | null>(null);
	let refreshing = $state(false);
	let testResult = $state<{ service: Service; ok: boolean; output: string } | null>(null);

	const KIND = {
		nginx: 'Web server', 'php-fpm': 'PHP-FPM', database: 'Database', ssh: 'SSH',
		firewall: 'Firewall', fail2ban: 'Fail2ban', clamav: 'Antivirus', certbot: 'Certificates', panel: 'Panel'
	} as const;
	const settings = {
		ssh: '/settings?tab=ssh', firewall: '/security?tab=firewall', fail2ban: '/security?tab=fail2ban',
		clamav: '/security?tab=clamav', certbot: '/settings'
	} as Partial<Record<Service['kind'], string>>;

	const managed = $derived(data.services.filter((s) => !s.read_only));
	const observed = $derived(data.services.filter((s) => s.read_only));
	const activeCount = $derived(data.services.filter((s) => s.status === 'active').length);
	const inactiveCount = $derived(data.services.filter((s) => s.status === 'inactive').length);
	const failedCount = $derived(data.services.filter((s) => s.status === 'failed').length);
	const otherCount = $derived(data.services.length - activeCount - inactiveCount - failedCount);

	async function run(s: Service, action: ServiceAction) {
		error = '';
		// 'always': a failed restart or stop can still have changed the unit's state.
		await runAction(() => serviceAction(s.unit, action), {
			busy: (b) => (busy = b ? `${s.unit} ${action}` : null),
			errorPrefix: `${s.name}: `,
			onError: (m) => {
				error = m;
				toast.error(m);
			},
			onSuccess: () => {
				toStop = null;
				toast.success(`${s.name} ${action}ed`);
			},
			invalidate: 'always'
		});
	}
	async function testConfig(s: Service) {
		error = '';
		await runAction(() => testServiceConfig(s.unit), {
			busy: (b) => (busy = b ? `${s.unit} test` : null),
			errorPrefix: `${s.name}: `,
			onError: (m) => {
				error = m;
				toast.error(m);
			},
			onSuccess: (res) => {
				testResult = { service: s, ok: res.ok, output: res.output };
				if (res.ok) toast.success(`${s.name} config test passed`);
				else toast.error(`${s.name} config test failed`);
			},
			invalidate: 'never'
		});
	}
	async function refresh() {
		refreshing = true;
		try {
			await invalidateAll();
		} finally {
			refreshing = false;
		}
	}
	const isBusy = (s: Service) => busy?.startsWith(`${s.unit} `) ?? false;
	const rowClass = (s: Service) => (s.status === 'failed' ? 'bg-destructive/5' : undefined);
</script>

<PageHeader title="Services" subtitle="Stack services, security tools, and scheduled tasks">
	<Button variant="outline" onclick={refresh} disabled={refreshing} class="h-9 {btn}"><RefreshCw class={refreshing ? 'animate-spin' : ''} />Refresh</Button>
</PageHeader>

{#if error}<Alert.Root variant="destructive" class="mb-4">{error}</Alert.Root>{/if}

{#if testResult}
	<Alert.Root role={undefined} class="mb-4 gap-1.5 p-3 {testResult.ok ? 'border-ok/50' : 'border-destructive'}">
		<div class="flex items-center justify-between gap-2">
			<div class="flex items-center gap-2 text-[10px] tracking-[0.14em] uppercase">
				<span class="font-medium">{testResult.service.name} ({testResult.service.unit}) config test</span>
				<span class={testResult.ok ? 'text-ok' : 'text-destructive'}>{testResult.ok ? 'OK' : 'Failed'}</span>
			</div>
			<button
				type="button"
				onclick={() => (testResult = null)}
				aria-label="Dismiss config test output"
				class="flex size-5 items-center justify-center text-muted-foreground hover:text-foreground"
			>
				<X class="size-3.5" />
			</button>
		</div>
		<pre class="max-h-48 overflow-auto whitespace-pre-wrap break-all font-mono text-[11px] text-muted-foreground">{testResult.output || (testResult.ok ? 'Syntax OK' : 'Test failed with no output')}</pre>
	</Alert.Root>
{/if}

{#if data.error}
	<HelperUnavailable />
{:else}
	{#snippet serviceNameCell(s: Service)}
		<div class="flex flex-col gap-0.5 leading-tight">
			<span class="font-medium text-foreground">{s.name}</span>
			<code class="font-mono text-[11px] text-muted-foreground">{s.unit}</code>
		</div>
	{/snippet}
	{#snippet serviceTypeCell(s: Service)}
		<Chip>{KIND[s.kind]}</Chip>
	{/snippet}
	{#snippet serviceStatusCell(s: Service)}
		<ServiceBadge status={s.status} />
	{/snippet}
	{#snippet managedActionsCell(s: Service)}
		<div class="inline-flex items-center justify-end gap-1.5 whitespace-nowrap max-md:mt-1 max-md:flex-wrap max-md:justify-start">
			{#if s.test_config}
				<Button
					variant="outline"
					size="sm"
					title="Test configuration"
					disabled={isBusy(s)}
					onclick={() => testConfig(s)}
					class="h-7 px-2 {btn}"
				>
					<FileCheck2 />{busy === `${s.unit} test` ? 'Testing…' : 'Test'}
				</Button>
			{/if}
			{#if s.status !== 'active'}
				<Button variant="outline" size="sm" disabled={isBusy(s)} onclick={() => run(s, 'start')} class="h-7 px-2 {btn}">
					<Play />Start
				</Button>
			{/if}
			<Button variant="outline" size="sm" disabled={isBusy(s)} onclick={() => run(s, 'restart')} class="h-7 px-2 {btn}">
				<RotateCw />Restart
			</Button>
			{#if s.status === 'active'}
				<Button variant="outline" size="sm" disabled={isBusy(s)} onclick={() => run(s, 'reload')} class="h-7 px-2 {btn}">
					<RefreshCw />Reload
				</Button>
				<Button
					variant="outline"
					size="sm"
					disabled={isBusy(s)}
					onclick={() => { error = ''; toStop = s; }}
					class="h-7 px-2 hover:border-destructive/50 hover:text-destructive {btn}"
				>
					<Square />Stop
				</Button>
			{/if}
		</div>
	{/snippet}
	{#snippet observedActionsCell(s: Service)}
		{#if settings[s.kind] && (s.kind !== 'clamav' || can(data.user, 'admin'))}
			<a class="text-xs text-primary underline-offset-4 hover:underline focus-visible:underline" href={settings[s.kind]}>
				Open settings →
			</a>
		{:else}
			<span class="text-xs text-muted-foreground">—</span>
		{/if}
	{/snippet}
	{@const managedColumns: ColumnDef<Service, unknown>[] = [
		{ id: 'service', header: 'Service', cell: ({ row }) => renderSnippet(serviceNameCell, row.original) },
		{ id: 'type', header: 'Type', cell: ({ row }) => renderSnippet(serviceTypeCell, row.original) },
		{ id: 'status', header: 'Status', cell: ({ row }) => renderSnippet(serviceStatusCell, row.original) },
		{ id: 'actions', header: 'Actions', meta: { srOnlyHeader: true, cellClass: 'text-right max-md:px-0 max-md:py-1 max-md:text-left' }, cell: ({ row }) => renderSnippet(managedActionsCell, row.original) }
	]}
	{@const observedColumns: ColumnDef<Service, unknown>[] = [
		{ id: 'service', header: 'Service', cell: ({ row }) => renderSnippet(serviceNameCell, row.original) },
		{ id: 'type', header: 'Type', cell: ({ row }) => renderSnippet(serviceTypeCell, row.original) },
		{ id: 'status', header: 'Status', cell: ({ row }) => renderSnippet(serviceStatusCell, row.original) },
		{ id: 'actions', header: 'Actions', meta: { srOnlyHeader: true, cellClass: 'text-right max-md:px-0 max-md:py-1 max-md:text-left' }, cell: ({ row }) => renderSnippet(observedActionsCell, row.original) }
	]}

	<div class="space-y-6">
		<div class="flex flex-wrap items-center gap-3 border bg-card px-3 py-2 text-xs">
			<span class="inline-flex items-center gap-1.5 text-muted-foreground">
				<span class="size-2 rounded-full bg-ok" aria-hidden="true"></span>
				<strong class="font-medium text-foreground tabular-nums">{activeCount}</strong> active
			</span>
			<span class="inline-flex items-center gap-1.5 text-muted-foreground">
				<span class="size-2 rounded-full bg-muted-foreground/50" aria-hidden="true"></span>
				<strong class="font-medium text-foreground tabular-nums">{inactiveCount}</strong> inactive
			</span>
			{#if failedCount > 0}
				<Badge variant="destructive" class="gap-1.5">
					<span class="size-1.5 rounded-full bg-destructive" aria-hidden="true"></span>
					<span class="tabular-nums">{failedCount}</span> failed
				</Badge>
			{/if}
			{#if otherCount > 0}
				<span class="inline-flex items-center gap-1.5 text-muted-foreground">
					<strong class="font-medium text-foreground tabular-nums">{otherCount}</strong> other
				</span>
			{/if}
		</div>

		{#if managed.length > 0}
			<section class="space-y-2">
				<div class="flex items-center justify-between gap-2">
					<h2 class="text-sm font-semibold">Stack services</h2>
					<span class="text-xs text-muted-foreground tabular-nums">{managed.length}</span>
				</div>
				<DataTable data={managed} columns={managedColumns} getRowId={(s) => s.unit} {rowClass} />
			</section>
		{/if}

		{#if observed.length > 0}
			<section class="space-y-2">
				<div class="flex items-center justify-between gap-2">
					<h2 class="text-sm font-semibold">System &amp; security</h2>
					<span class="text-xs text-muted-foreground tabular-nums">{observed.length}</span>
				</div>
				<DataTable data={observed} columns={observedColumns} getRowId={(s) => s.unit} {rowClass} />
			</section>
		{/if}
	</div>
{/if}

<Modal bind:open={() => toStop !== null, (v) => { if (!v) toStop = null; }} title="Stop service">
	<div class="grid gap-4">
		<p class="text-sm">
			Stop <strong>{toStop?.name}</strong> ({toStop?.unit})?
			{#if toStop?.kind === 'nginx'}All sites go offline, and this panel too if it is served through nginx.{:else if toStop?.kind === 'database'}Sites that use the database will fail until it is started again.{:else}Sites using this PHP version return errors until it is started again.{/if}
		</p>
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toStop = null)} class={btn}>Cancel</Button>
			<Button disabled={busy !== null} onclick={() => toStop && run(toStop, 'stop')} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Square />{busy ? 'Stopping…' : 'Stop service'}</Button>
		</div>
	</div>
</Modal>
