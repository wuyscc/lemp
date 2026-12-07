<script lang="ts">
	import { onMount } from 'svelte';
	import { Code, Database, Server, Cpu, MemoryStick, HardDrive, Activity, Clock } from '@lucide/svelte';
	import { api, apiList } from '#lib/api/client.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import StatCard from '#lib/components/StatCard.svelte';
	import Panel from '#lib/components/Panel.svelte';

	import Chip from '#lib/components/Chip.svelte';
	import ServiceBadge from '#lib/components/ServiceBadge.svelte';
	import { daysText, STATUS_DOT, STATUS_LABEL, type Cert } from '#lib/api/certs.js';
	import type { AuditEntry } from '#lib/api/security.js';
	import { failedJobs, type BackupJob } from '#lib/api/backups.js';
	import type { Incident, MonitoringStatus } from '#lib/api/monitoring.js';
	import { bytes, pct, uptime, type Metrics, type Service } from '#lib/api/system.js';

	let { data } = $props();
	type Env = { os: string; family: string; db: { engine: string; service: string }; php: string[] };
	let env = $state<Env | null>(null);
	let failed = $state(false);
	let certs = $state<Cert[] | null>(null);
	let certsFailed = $state(false);
	let audit = $state<AuditEntry[] | null>(null);
	let auditFailed = $state(false);
	let backupJobs = $state<BackupJob[]>([]);
	let incidents = $state<Incident[]>([]);
	const failedBackups = $derived(failedJobs(backupJobs));
	const lapsing = $derived((certs ?? []).filter((c) => c.status !== 'valid'));
	const noTotp = $derived(data.user !== null && !data.user.totp_enabled);
	const expired = $derived(lapsing.filter((c) => c.status === 'expired').length);

	const POLL_MS = 5000;
	let metrics = $state<Metrics | null>(null);
	let metricsFailed = $state(false);
	let services = $state<Service[] | null>(null);
	let servicesFailed = $state(false);
	const memPct = $derived(metrics?.mem ? pct(metrics.mem.used, metrics.mem.total) : undefined);
	const diskPct = $derived(metrics?.disk ? pct(metrics.disk.used, metrics.disk.total) : undefined);
	const fmt = (n: number | null | undefined) => (n == null ? undefined : n.toFixed(0));

	onMount(() => {
		let stopped = false;
		let busy = false;
		async function refresh() {
			if (busy) return;
			busy = true;
			const [m, s] = await Promise.allSettled([api<Metrics>('GET', 'system/metrics'), api<Service[]>('GET', 'services')]);
			busy = false;
			if (stopped) return;
			metricsFailed = m.status === 'rejected';
			if (m.status === 'fulfilled') metrics = m.value;
			servicesFailed = s.status === 'rejected';
			if (s.status === 'fulfilled') services = s.value;
			api<MonitoringStatus>('GET', 'monitoring/status').then((m) => !stopped && (incidents = m.open_incidents), () => {});
		}
		refresh();
		const timer = setInterval(refresh, POLL_MS);
		api<Env>('GET', 'system/env').then((e) => (env = e), () => (failed = true));
		// Sorted by expiry, soonest first; the API caps a page at 100 certificates.
		apiList<Cert>('certificates?sort=not_after&per_page=100').then((r) => (certs = r.data), () => (certsFailed = true));
		apiList<AuditEntry>('security/audit?sort=-ts&per_page=8').then((r) => (audit = r.data), () => (auditFailed = true));
		apiList<BackupJob>('backups/jobs?per_page=100').then((r) => (backupJobs = r.data), () => {});
		return () => {
			stopped = true;
			clearInterval(timer);
		};
	});
</script>

<PageHeader title="Dashboard" subtitle="Server overview">
	<span class="flex items-center gap-2 border px-2.5 py-1 text-[11px]">
		<span class="size-1.5 {failed || metricsFailed ? 'bg-destructive' : 'bg-ok animate-meow-pulse'}" aria-hidden="true"></span>
		{failed || metricsFailed ? 'Unavailable' : 'Connected'}
	</span>
</PageHeader>

<div class="grid gap-px border bg-border sm:grid-cols-2 lg:grid-cols-4 2xl:grid-cols-8">
	<StatCard label="PHP versions" icon={Code} value={env?.php.length} caption={env?.php.join(', ')} />
	<StatCard label="Database" icon={Database} value={env?.db.engine} caption={env?.db.service} />
	<StatCard label="System" icon={Server} value={env?.family} caption={env?.os} />
	<StatCard label="CPU" icon={Cpu} value={fmt(metrics?.cpu_percent)} unit="%" meter={metrics?.cpu_percent ?? 0} caption={metrics?.cores ? `${metrics.cores} ${metrics.cores === 1 ? 'core' : 'cores'}` : undefined} />
	<StatCard label="RAM" icon={MemoryStick} value={fmt(memPct)} unit="%" meter={memPct ?? 0} caption={metrics?.mem ? `${bytes(metrics.mem.used)} / ${bytes(metrics.mem.total)}${metrics.swap && metrics.swap.total > 0 ? ` · swap ${bytes(metrics.swap.used)} / ${bytes(metrics.swap.total)}` : ''}` : undefined} />
	<StatCard label="Disk" icon={HardDrive} value={fmt(diskPct)} unit="%" meter={diskPct ?? 0} caption={metrics?.disk ? `${bytes(metrics.disk.used)} / ${bytes(metrics.disk.total)}` : undefined} />
	<StatCard label="Load" icon={Activity} value={metrics?.load?.[0].toFixed(2)} caption={metrics?.load ? `5m ${metrics.load[1].toFixed(2)} · 15m ${metrics.load[2].toFixed(2)}` : undefined} />
	<StatCard label="Uptime" icon={Clock} value={metrics?.uptime_seconds == null ? undefined : uptime(metrics.uptime_seconds)} />
</div>

<div class="mt-6 grid gap-6 md:grid-cols-2 2xl:grid-cols-4">
	<Panel title="Services" href="/services" linkLabel="Manage">
		{#if servicesFailed && services === null}
			<p role="alert" class="text-xs text-destructive">Could not load services.</p>
		{:else if services === null}
			<p class="text-xs text-muted-foreground">Loading…</p>
		{:else}
			<ul class="grid gap-2 text-sm">
				{#each services as s (s.unit)}
					<li class="flex items-center justify-between gap-3">
						<span class="truncate">{s.name}</span>
						<ServiceBadge status={s.status} />
					</li>
				{/each}
			</ul>
		{/if}
	</Panel>
	<Panel title="Certificates" href="/certificates" linkLabel="All certificates">
		{#if certsFailed}
			<p role="alert" class="text-xs text-destructive">Could not load certificates.</p>
		{:else if certs === null}
			<p class="text-xs text-muted-foreground">Loading…</p>
		{:else if certs.length === 0}
			<p class="text-xs text-muted-foreground">No certificates yet.</p>
		{:else}
			<ul class="grid gap-2 text-sm">
				{#each certs.slice(0, 5) as c (c.domain)}
					<li class="flex items-center justify-between gap-3">
						<span class="flex min-w-0 items-center gap-2">
							<span class="size-1.5 shrink-0 {STATUS_DOT[c.status]}" aria-hidden="true"></span>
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
	<Panel title="Needs attention" count={incidents.length + lapsing.length + failedBackups.length + (noTotp ? 1 : 0) || undefined}>
		{#if incidents.length > 0 || lapsing.length > 0 || failedBackups.length > 0 || noTotp}
			<ul class="grid gap-2 text-sm">
				{#each incidents as i (i.id)}
					<li>
						<a href="/monitoring" class="text-primary underline-offset-4 hover:underline">{i.message}</a>
					</li>
				{/each}
				{#if lapsing.length > 0}
					<li>
						<a href="/certificates" class="text-primary underline-offset-4 hover:underline">
							{expired > 0 ? `${expired} expired, ` : ''}{lapsing.length - expired} expiring in under 14 days
						</a>
					</li>
				{/if}
				{#if failedBackups.length > 0}
					<li>
						<a href="/backups?tab=runs&status=failed" class="text-primary underline-offset-4 hover:underline">
							Last backup failed: {failedBackups.map((j) => j.domain).join(', ')}
						</a>
					</li>
				{/if}
				{#if noTotp}
					<li>
						<a href="/security" class="text-primary underline-offset-4 hover:underline">Two-factor authentication is off for your account</a>
					</li>
				{/if}
			</ul>
		{:else}
			<p class="text-xs text-muted-foreground">{certs === null ? 'Loading…' : 'Nothing needs attention.'}</p>
		{/if}
	</Panel>
	<Panel title="Recent activity" href="/security?tab=audit" linkLabel="All activity">
		{#if auditFailed}
			<p role="alert" class="text-xs text-destructive">Could not load activity.</p>
		{:else if audit === null}
			<p class="text-xs text-muted-foreground">Loading…</p>
		{:else if audit.length === 0}
			<p class="text-xs text-muted-foreground">No activity yet.</p>
		{:else}
			<ul class="grid gap-2 text-sm">
				{#each audit as a (a.id)}
					<li class="flex items-center justify-between gap-3">
						<span class="min-w-0">
							<span class="block truncate"><span class="text-muted-foreground">{a.method}</span> {a.path}</span>
							<span class="block truncate text-xs text-muted-foreground">{new Date(a.ts).toLocaleString()} · {a.username || 'unknown'}</span>
						</span>
						<span class="shrink-0 border px-1.5 py-0.5 text-[10px] tabular-nums {a.status >= 400 ? 'border-destructive text-destructive' : 'border-ok text-ok'}">{a.status}</span>
					</li>
				{/each}
			</ul>
		{/if}
	</Panel>
</div>
