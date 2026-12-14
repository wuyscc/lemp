<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { onMount } from 'svelte';
	import { Code, Database, Server, Cpu, MemoryStick, HardDrive, Activity, Clock, ChevronDown, PackageCheck } from '@lucide/svelte';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import StatCard from '#lib/components/StatCard.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import { readPreference, writePreference } from '#lib/preferences.js';

	import Chip from '#lib/components/Chip.svelte';
	import ServiceBadge from '#lib/components/ServiceBadge.svelte';
	import { daysText, listCerts, STATUS_LABEL, type Cert } from '#lib/api/certs.js';
	import { listAudit, type AuditEntry } from '#lib/api/security.js';
	import { failedJobs, listBackupJobs, type BackupJob } from '#lib/api/backups.js';
	import { getMonitoringStatus, type MonitoringStatus } from '#lib/api/monitoring.js';
	import { listSites, type Site } from '#lib/api/sites.js';
	import { getEnv, getMetrics, getPackageStatus, getSystemPackageStatus, listServices, type Env, type Metrics, type PackageStatus, type Service } from '#lib/api/system.js';
	import { dashboardUpdates } from '#lib/package-updates.js';
	import { bytes, pct, uptime } from '#lib/format.js';
	import { CERT_STATUS_DOT, RUN_STATUS_DOT } from '#lib/status.js';

	let { data } = $props();
	const attentionKey = $derived(data.user ? 'meow-attention-' + data.user.id : '');
	let attentionOpen = $state(true);
	$effect(() => {
		attentionOpen = readPreference(attentionKey) !== 'closed';
	});
	function toggleAttention() {
		attentionOpen = !attentionOpen;
		if (attentionKey) writePreference(attentionKey, attentionOpen ? 'open' : 'closed');
	}
	type Check<T> = { value: T | null; failed: boolean };

	const dashboardData = $state({
		env: { value: null, failed: false } as Check<Env>,
		metrics: { value: null, failed: false } as Check<Metrics>,
		services: { value: null, failed: false } as Check<Service[]>,
		sites: { value: null, failed: false } as Check<Site[]>,
		certs: { value: null, failed: false } as Check<Cert[]>,
		audit: { value: null, failed: false } as Check<AuditEntry[]>,
		backupJobs: { value: null, failed: false } as Check<BackupJob[]>,
		monitoring: { value: null, failed: false } as Check<MonitoringStatus>,
		packages: { value: null, failed: false } as Check<{ lemp: PackageStatus | null; system: PackageStatus | null }>
	});
	const env = $derived(dashboardData.env.value);
	const metrics = $derived(dashboardData.metrics.value);
	const services = $derived(dashboardData.services.value);
	const sites = $derived(dashboardData.sites.value);
	const certs = $derived(dashboardData.certs.value);
	const audit = $derived(dashboardData.audit.value);
	const backupJobs = $derived(dashboardData.backupJobs.value);
	const packageLine = $derived(dashboardData.packages.value ? dashboardUpdates(dashboardData.packages.value.lemp, dashboardData.packages.value.system) : null);
	const incidents = $derived(dashboardData.monitoring.failed ? [] : dashboardData.monitoring.value?.open_incidents ?? []);
	const failingChecks = $derived(dashboardData.monitoring.failed ? [] : (dashboardData.monitoring.value?.checks ?? [])
		.filter((check) => check.status === 'failing' && !incidents.some((incident) => incident.key === check.key)));
	const unknownChecks = $derived(!dashboardData.monitoring.failed && (dashboardData.monitoring.value?.checks ?? []).some((check) => check.status === 'unknown'));

	const failedBackups = $derived(dashboardData.backupJobs.failed ? [] : failedJobs(backupJobs ?? []));
	const lapsing = $derived(dashboardData.certs.failed ? [] : (certs ?? []).filter((c) => c.status !== 'valid'));
	const failedServices = $derived(dashboardData.services.failed ? [] : (services ?? []).filter((s) => s.status === 'failed' || s.status === 'unknown'));
	const noTotp = $derived(data.user !== null && !data.user.totp_enabled);
	const expired = $derived(lapsing.filter((c) => c.status === 'expired').length);
	const checks = [
		{ key: 'monitoring', label: 'Monitoring', href: '/monitoring' },
		{ key: 'services', label: 'Services', href: '/services' },
		{ key: 'certs', label: 'Certificates', href: '/certificates' },
		{ key: 'backupJobs', label: 'Backups', href: '/backups' }
	] as const;
	const unavailable = $derived(checks.filter(({ key }) => dashboardData[key].failed));
	const monitoringOff = $derived(!dashboardData.monitoring.failed && dashboardData.monitoring.value?.enabled === false);
	const monitoringStarting = $derived(!dashboardData.monitoring.failed && !!dashboardData.monitoring.value?.enabled && !dashboardData.monitoring.value.last_run);
	const resourcesUnavailable = $derived(dashboardData.env.failed || dashboardData.metrics.failed);
	const checking = $derived(checks.some(({ key }) => dashboardData[key].value === null && !dashboardData[key].failed)
		|| monitoringStarting || (!env && !dashboardData.env.failed) || (!metrics && !dashboardData.metrics.failed));
	const attention = $derived(incidents.length + failingChecks.length + lapsing.length + failedBackups.length + failedServices.length + Number(noTotp));
	const displayedAttention = $derived(attention + unavailable.length + Number(resourcesUnavailable) + Number(monitoringOff) + Number(unknownChecks));
	const memPct = $derived(metrics?.mem ? pct(metrics.mem.used, metrics.mem.total) : undefined);
	const diskPct = $derived(metrics?.disk ? pct(metrics.disk.used, metrics.disk.total) : undefined);
	const fmt = (n: number | null | undefined) => (n == null ? undefined : n.toFixed(0));

	const busy = new Set<keyof typeof dashboardData>();

	async function load<T>(key: keyof typeof dashboardData, check: Check<T>, request: () => Promise<T>) {
		if (busy.has(key)) return;
		busy.add(key);
		try {
			check.value = await request();
			check.failed = false;
		} catch {
			check.failed = true;
		} finally {
			busy.delete(key);
		}
	}

	async function allPages<T>(request: (page: number) => Promise<{ data: T[]; meta: { total_pages: number } }>) {
		const first = await request(1);
		const remaining = await Promise.all(Array.from({ length: Math.max(0, first.meta.total_pages - 1) }, (_, i) => request(i + 2)));
		return [first, ...remaining].flatMap((result) => result.data);
	}

	const requests = {
		env: () => load('env', dashboardData.env, getEnv),
		metrics: () => load('metrics', dashboardData.metrics, getMetrics),
		services: () => load('services', dashboardData.services, listServices),
		sites: () => load('sites', dashboardData.sites, async () => (await listSites('sort=domain&per_page=8')).data),
		certs: () => load('certs', dashboardData.certs, () => allPages((page) => listCerts(`sort=not_after&per_page=100&page=${page}`))),
		audit: () => load('audit', dashboardData.audit, async () => (await listAudit('sort=-ts&per_page=8')).data),
		backupJobs: () => load('backupJobs', dashboardData.backupJobs, () => allPages((page) => listBackupJobs(`per_page=100&page=${page}`))),
		monitoring: () => load('monitoring', dashboardData.monitoring, getMonitoringStatus),
		packages: () => load('packages', dashboardData.packages, async () => {
			const [lemp, system] = await Promise.all([getPackageStatus().catch(() => null), getSystemPackageStatus().catch(() => null)]);
			if (!lemp && !system) throw new Error('package status unavailable');
			return { lemp, system };
		})
	};

	onMount(() => {
		Object.values(requests).forEach((request) => void request());
		const timer = setInterval(() => {
			if (document.hidden) return;
			void requests.metrics();
			void requests.services();
			void requests.monitoring();
		}, 5000);
		return () => clearInterval(timer);
	});
</script>

<PageHeader title="Dashboard">
	<span class="flex items-center gap-2 border px-2.5 py-1 text-xs">
		<span class="size-1.5 {dashboardData.env.failed || dashboardData.metrics.failed ? 'bg-destructive' : env && metrics ? 'bg-ok' : 'bg-muted-foreground'}" aria-hidden="true"></span>
		{dashboardData.env.failed || dashboardData.metrics.failed ? 'Unavailable' : env && metrics ? 'Connected' : 'Checking connection'}
	</span>
</PageHeader>


<section aria-labelledby="attention-heading" class="mb-6 border border-l-2 border-l-primary bg-card">
	<h2 id="attention-heading">
		<button type="button" class="flex w-full items-center justify-between gap-3 px-4 py-2.5 text-left text-sm font-semibold hover:bg-accent focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-ring"
			aria-expanded={attentionOpen} aria-controls="attention-content" onclick={toggleAttention}>
			<span>Needs attention <span class="ml-2 font-normal text-muted-foreground" aria-label={displayedAttention + ' issues'}>{displayedAttention}</span></span>
			<span class="flex items-center gap-2 text-xs font-normal text-muted-foreground">
				{attentionOpen ? 'Hide details' : 'Show details'}
				<ChevronDown class="size-4 {attentionOpen ? 'rotate-180' : ''}" aria-hidden="true" />
			</span>
		</button>
	</h2>
	<div id="attention-content" hidden={!attentionOpen} class="space-y-2 border-t p-4">
		{#if attention}
			<ul class="grid gap-2 text-sm">
				{#each incidents as incident (incident.id)}
					<li><a href="/monitoring" class="text-primary underline-offset-4 hover:underline">{incident.message}</a></li>
				{/each}
				{#each failingChecks as check (check.key)}
					<li><a href="/monitoring" class="text-primary underline-offset-4 hover:underline">{check.name} check failed</a></li>
				{/each}
				{#each failedServices as service (service.unit)}
					<li><a href="/services" class="text-primary underline-offset-4 hover:underline">{service.name} · {service.status}</a></li>
				{/each}
				{#if lapsing.length}
					<li><a href="/certificates" class="text-primary underline-offset-4 hover:underline">{expired} expired, {lapsing.length - expired} expiring in under 14 days</a></li>
				{/if}
				{#if failedBackups.length}
					<li><a href="/backups?tab=runs&status=failed" class="text-primary underline-offset-4 hover:underline">Last backup failed for {failedBackups.map((job) => job.domain).join(', ')}</a></li>
				{/if}
				{#if noTotp}
					<li><a href="/security" class="text-primary underline-offset-4 hover:underline">Two-factor authentication is off for your account</a></li>
				{/if}
			</ul>
		{/if}
		{#each unavailable as check (check.key)}
			<RetryMessage message={check.label + ' check unavailable'} retry={requests[check.key]} />
		{/each}
		{#if resourcesUnavailable}
			<p class="py-2 text-sm"><a href="#resource-metrics" class="text-primary underline-offset-4 hover:underline">Resource checks unavailable</a></p>
		{/if}
		{#if monitoringOff}
			<p class="py-2 text-sm"><a href="/monitoring" class="text-primary underline-offset-4 hover:underline">Monitoring is off</a></p>
		{/if}
		{#if unknownChecks}
			<RetryMessage message="Some monitoring checks are unavailable." retry={requests.monitoring} />
		{/if}
		{#if checking}
			<p class="text-sm text-muted-foreground">Checking server health</p>
		{:else if !attention && unavailable.length === 0 && !unknownChecks && !resourcesUnavailable && !monitoringOff}
			<p class="text-sm text-ok">Healthy. Nothing needs attention.</p>
		{/if}
	</div>
</section>

<h2 id="resource-metrics" class="mb-3 scroll-mt-16 text-lg font-semibold">Resource metrics</h2>
{#if dashboardData.metrics.failed}<RetryMessage message="Could not load resource metrics." retry={requests.metrics} />{/if}
{#if metrics === null && !dashboardData.metrics.failed}
	<LoadingPlaceholder label="Loading resource metrics" kind="cards" />
{:else if metrics}
	<div class="grid grid-cols-1 gap-px border bg-border sm:grid-cols-2 xl:grid-cols-5">
		<StatCard label="CPU" icon={Cpu} value={fmt(metrics?.cpu_percent) ?? null} unit="%" meter={metrics?.cpu_percent ?? undefined} caption={metrics?.cores ? `${metrics.cores} ${metrics.cores === 1 ? 'core' : 'cores'}` : undefined} />
		<StatCard label="RAM" icon={MemoryStick} value={fmt(memPct) ?? null} unit="%" meter={memPct} caption={metrics?.mem ? `${bytes(metrics.mem.used)} / ${bytes(metrics.mem.total)}${metrics.swap && metrics.swap.total > 0 ? ` · swap ${bytes(metrics.swap.used)} / ${bytes(metrics.swap.total)}` : ''}` : undefined} />
		<StatCard label="Disk" icon={HardDrive} value={fmt(diskPct) ?? null} unit="%" meter={diskPct} caption={metrics?.disk ? `${bytes(metrics.disk.used)} / ${bytes(metrics.disk.total)}` : undefined} />
		<StatCard label="Load" icon={Activity} value={metrics?.load?.[0].toFixed(2) ?? null} caption={metrics?.load ? `5m ${metrics.load[1].toFixed(2)} · 15m ${metrics.load[2].toFixed(2)}` : undefined} />
		<StatCard label="Uptime" icon={Clock} value={metrics?.uptime_seconds == null ? null : uptime(metrics.uptime_seconds)} />
	</div>
{/if}

{#if dashboardData.env.failed}<RetryMessage message="Could not load system information." retry={requests.env} />{/if}
{#if env === null && !dashboardData.env.failed}
	<LoadingPlaceholder label="Loading system information" kind="cards" class="mt-3" />
{:else if env}
	<div class="mt-3 grid grid-cols-1 gap-px border bg-border sm:grid-cols-3">
		<StatCard label="PHP versions" icon={Code} value={env?.php.length ?? null} caption={env?.php.join(', ')} />
		<StatCard label="Database" icon={Database} value={env?.db.engine ?? null} caption={env?.db.service} />
		<StatCard label="System" icon={Server} value={env?.family ?? null} caption={env?.os} />
	</div>
{/if}

{#if packageLine || dashboardData.packages.failed}
	<a href={packageLine?.href ?? '/updates'} class="mt-3 flex flex-wrap items-center justify-between gap-x-4 gap-y-1 border bg-card px-4 py-2.5 text-sm hover:bg-accent focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-ring">
		<span class="flex min-w-0 items-center gap-2">
			<PackageCheck class="size-4 shrink-0 {packageLine?.pending ? 'text-primary' : 'text-muted-foreground'}" aria-hidden="true" />
			{packageLine?.text ?? 'Package updates are unavailable'}
		</span>
		<span class="text-xs text-primary">{packageLine?.pending ? 'Review updates' : 'Open updates'}</span>
	</a>
{/if}

<div class="mt-6 grid grid-cols-1 gap-6 md:grid-cols-2 2xl:grid-cols-4">
	<Panel title="Services" href="/services" linkLabel="Manage">
		{#if dashboardData.services.failed}<RetryMessage message="Could not load services." retry={requests.services} />{/if}
		{#if services === null}
			{#if !dashboardData.services.failed}<LoadingPlaceholder label="Loading services" />{/if}
		{:else}
			<ul class="grid grid-cols-1 gap-2 text-sm">
				{#each services as s (s.unit)}
					<li class="flex items-center justify-between gap-3">
						<span class="truncate">{s.name}</span>
						<ServiceBadge status={s.status} />
					</li>
				{/each}
			</ul>
		{/if}
	</Panel>

	<Panel title="Sites" href="/sites" linkLabel="All sites">
		{#if dashboardData.sites.failed}<RetryMessage message="Could not load sites." retry={requests.sites} />{/if}
		{#if sites === null}
			{#if !dashboardData.sites.failed}<LoadingPlaceholder label="Loading sites" />{/if}
		{:else if sites.length === 0}
			<p class="text-xs text-muted-foreground">No sites yet.</p>
		{:else}
			<ul class="grid grid-cols-1 gap-2 text-sm">
				{#each sites as s (s.id)}
					<li class="flex items-center justify-between gap-3">
						<a href="/sites/{s.id}" class="flex min-w-0 items-center gap-2 hover:text-primary hover:underline underline-offset-4">
							<span class="size-1.5 shrink-0 {s.status === 'active' ? 'bg-ok' : 'bg-muted-foreground'}" aria-hidden="true"></span>
							<span class="truncate">{s.domain}</span>
						</a>
						<Chip>{s.php_version ? `PHP ${s.php_version}` : 'Static'}</Chip>
					</li>
				{/each}
			</ul>
		{/if}
	</Panel>

	<Panel title="Certificates" href="/certificates" linkLabel="All certificates">
		{#if dashboardData.certs.failed}<RetryMessage message="Could not load certificates." retry={requests.certs} />{/if}
		{#if certs === null}
			{#if !dashboardData.certs.failed}<LoadingPlaceholder label="Loading certificates" />{/if}
		{:else if certs.length === 0}
			<p class="text-xs text-muted-foreground">No certificates yet.</p>
		{:else}
			<ul class="grid grid-cols-1 gap-2 text-sm">
				{#each certs.slice(0, 5) as c (c.domain)}
					<li class="flex items-center justify-between gap-3">
						<span class="flex min-w-0 items-center gap-2">
							<span class="size-1.5 shrink-0 {CERT_STATUS_DOT[c.status]}" aria-hidden="true"></span>
							<span class="truncate">{c.domain}</span>
						</span>
						<span class="flex shrink-0 items-center gap-2 text-xs text-muted-foreground">
							<span class="tabular-nums">{daysText(c)}</span>
							<Chip>{STATUS_LABEL[c.status]}</Chip>
						</span>
					</li>
				{/each}
			</ul>
		{/if}
	</Panel>

	<Panel title="Recent backups" href="/backups" linkLabel="All backups">
		{#if dashboardData.backupJobs.failed}<RetryMessage message="Could not load backups." retry={requests.backupJobs} />{/if}
		{#if backupJobs === null}
			{#if !dashboardData.backupJobs.failed}<LoadingPlaceholder label="Loading backups" />{/if}
		{:else if backupJobs.length === 0}
			<p class="text-xs text-muted-foreground">No backup jobs yet.</p>
		{:else}
			<ul class="grid grid-cols-1 gap-2 text-sm">
				{#each backupJobs.slice(0, 6) as j (j.id)}
					<li class="flex items-center justify-between gap-3">
						<span class="flex min-w-0 items-center gap-2">
							<span class="size-1.5 shrink-0 {j.last_run ? RUN_STATUS_DOT[j.last_run.status] : 'bg-muted-foreground'}" aria-hidden="true"></span>
							<span class="truncate">{j.domain}</span>
						</span>
						<span class="shrink-0 text-xs text-muted-foreground tabular-nums">
							{j.last_run ? new Date(j.last_run.started_at).toLocaleDateString() : j.schedule}
						</span>
					</li>
				{/each}
			</ul>
		{/if}
	</Panel>

	<Panel title="System & resources">
		{#if env || metrics}
			<dl class="grid gap-2 text-xs">
				<div class="flex items-center justify-between gap-3">
					<dt class="text-muted-foreground">Swap</dt>
					<dd class="tabular-nums">{metrics?.swap && metrics.swap.total > 0 ? `${bytes(metrics.swap.used)} / ${bytes(metrics.swap.total)}` : metrics ? 'None' : 'Unavailable'}</dd>
				</div>
				<div class="flex items-center justify-between gap-3">
					<dt class="text-muted-foreground">Load (1m / 5m / 15m)</dt>
					<dd class="tabular-nums">{metrics?.load ? metrics.load.map((l) => l.toFixed(2)).join(' · ') : '—'}</dd>
				</div>
				<div class="flex items-center justify-between gap-3">
					<dt class="text-muted-foreground">CPU cores</dt>
					<dd class="tabular-nums">{metrics?.cores ?? '—'}</dd>
				</div>
				<div class="flex items-center justify-between gap-3">
					<dt class="text-muted-foreground">OS</dt>
					<dd class="truncate">{env?.os ?? '—'}</dd>
				</div>
				<div class="flex items-center justify-between gap-3">
					<dt class="text-muted-foreground">PHP versions</dt>
					<dd class="truncate">{env?.php.length ? env.php.join(', ') : '—'}</dd>
				</div>
				<div class="flex items-center justify-between gap-3">
					<dt class="text-muted-foreground">Database</dt>
					<dd class="truncate">{env?.db ? `${env.db.engine} (${env.db.service})` : '—'}</dd>
				</div>
			</dl>
		{/if}
	</Panel>

	<div class="min-w-0 md:col-span-2 2xl:col-span-3">
		<Panel title="Recent activity" href="/security?tab=audit" linkLabel="All activity">
			{#if dashboardData.audit.failed}<RetryMessage message="Could not load activity." retry={requests.audit} />{/if}
			{#if audit === null}
				{#if !dashboardData.audit.failed}<LoadingPlaceholder label="Loading activity" />{/if}
			{:else if audit.length === 0}
				<p class="text-xs text-muted-foreground">No activity yet.</p>
			{:else}
				{#snippet auditRequestCell(a: AuditEntry)}
					<span class="text-muted-foreground">{a.method}</span> {a.path}
				{/snippet}
				{#snippet auditStatusCell(a: AuditEntry)}
					<span class="inline-block border px-1.5 py-0.5 text-[10px] tabular-nums {a.status >= 400 ? 'border-destructive text-destructive' : 'border-ok text-ok'}">{a.status}</span>
				{/snippet}
				{@const auditColumns: ColumnDef<AuditEntry, unknown>[] = [
					{ id: 'request', header: 'Request', meta: { cellClass: 'wrap-anywhere' }, cell: ({ row }) => renderSnippet(auditRequestCell, row.original) },
					{ id: 'actor', header: 'Actor', meta: { cellClass: 'text-xs' }, accessorFn: (row) => row.username || 'unknown' },
					{ id: 'ip', header: 'IP', meta: { cellClass: 'text-xs text-muted-foreground tabular-nums' }, accessorFn: (row) => row.ip || '—' },
					{ id: 'time', header: 'Time', meta: { cellClass: 'text-xs text-muted-foreground whitespace-nowrap' }, accessorFn: (row) => new Date(row.ts).toLocaleString() },
					{ id: 'status', header: 'Status', meta: { headClass: 'text-right', cellClass: 'md:text-right' }, cell: ({ row }) => renderSnippet(auditStatusCell, row.original) }
				]}
				<DataTable data={audit} columns={auditColumns} bordered={false} getRowId={(a) => String(a.id)} rowClass={() => 'max-md:py-2.5'} />
			{/if}
		</Panel>
	</div>
</div>

