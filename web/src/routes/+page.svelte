<script lang="ts">
	import { Table } from '#lib/components/ui/table/index.js';
	import { onMount } from 'svelte';
	import { Code, Database, Server, Cpu, MemoryStick, HardDrive, Activity, Clock } from '@lucide/svelte';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import StatCard from '#lib/components/StatCard.svelte';
	import Panel from '#lib/components/Panel.svelte';

	import Chip from '#lib/components/Chip.svelte';
	import ServiceBadge from '#lib/components/ServiceBadge.svelte';
	import { daysText, listCerts, STATUS_LABEL, type Cert } from '#lib/api/certs.js';
	import { listAudit, type AuditEntry } from '#lib/api/security.js';
	import { failedJobs, listBackupJobs, type BackupJob } from '#lib/api/backups.js';
	import { getMonitoringStatus, type Incident } from '#lib/api/monitoring.js';
	import { listSites, type Site } from '#lib/api/sites.js';
	import { getEnv, getMetrics, listServices, type Env, type Metrics, type Service } from '#lib/api/system.js';
	import { bytes, pct, uptime } from '#lib/format.js';
	import { CERT_STATUS_DOT, RUN_STATUS_DOT } from '#lib/status.js';

	let { data } = $props();
	let env = $state<Env | null>(null);
	let failed = $state(false);
	let sites = $state<Site[] | null>(null);
	let sitesFailed = $state(false);
	let certs = $state<Cert[] | null>(null);
	let certsFailed = $state(false);
	let audit = $state<AuditEntry[] | null>(null);
	let auditFailed = $state(false);
	let backupJobs = $state<BackupJob[] | null>(null);
	let backupJobsFailed = $state(false);
	let incidents = $state<Incident[]>([]);
	const failedBackups = $derived(failedJobs(backupJobs ?? []));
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
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';

	onMount(() => {
		let stopped = false;
		let busy = false;
		async function refresh() {
			if (busy) return;
			busy = true;
			const [m, s] = await Promise.allSettled([getMetrics(), listServices()]);
			busy = false;
			if (stopped) return;
			metricsFailed = m.status === 'rejected';
			if (m.status === 'fulfilled') metrics = m.value;
			servicesFailed = s.status === 'rejected';
			if (s.status === 'fulfilled') services = s.value;
			getMonitoringStatus().then((m) => !stopped && (incidents = m.open_incidents), () => {});
		}
		refresh();
		const timer = setInterval(refresh, POLL_MS);
		getEnv().then((e) => (env = e), () => (failed = true));
		listSites('sort=domain&per_page=8').then((r) => (sites = r.data), () => (sitesFailed = true));
		// Sorted by expiry, soonest first; the API caps a page at 100 certificates.
		listCerts('sort=not_after&per_page=100').then((r) => (certs = r.data), () => (certsFailed = true));
		listAudit('sort=-ts&per_page=8').then((r) => (audit = r.data), () => (auditFailed = true));
		listBackupJobs('per_page=100').then((r) => (backupJobs = r.data), () => (backupJobsFailed = true));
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

<div class="grid grid-cols-1 gap-px border bg-border sm:grid-cols-2 lg:grid-cols-4 2xl:grid-cols-8">
	<StatCard label="PHP versions" icon={Code} value={env?.php.length} caption={env?.php.join(', ')} />
	<StatCard label="Database" icon={Database} value={env?.db.engine} caption={env?.db.service} />
	<StatCard label="System" icon={Server} value={env?.family} caption={env?.os} />
	<StatCard label="CPU" icon={Cpu} value={fmt(metrics?.cpu_percent)} unit="%" meter={metrics?.cpu_percent ?? 0} caption={metrics?.cores ? `${metrics.cores} ${metrics.cores === 1 ? 'core' : 'cores'}` : undefined} />
	<StatCard label="RAM" icon={MemoryStick} value={fmt(memPct)} unit="%" meter={memPct ?? 0} caption={metrics?.mem ? `${bytes(metrics.mem.used)} / ${bytes(metrics.mem.total)}${metrics.swap && metrics.swap.total > 0 ? ` · swap ${bytes(metrics.swap.used)} / ${bytes(metrics.swap.total)}` : ''}` : undefined} />
	<StatCard label="Disk" icon={HardDrive} value={fmt(diskPct)} unit="%" meter={diskPct ?? 0} caption={metrics?.disk ? `${bytes(metrics.disk.used)} / ${bytes(metrics.disk.total)}` : undefined} />
	<StatCard label="Load" icon={Activity} value={metrics?.load?.[0].toFixed(2)} caption={metrics?.load ? `5m ${metrics.load[1].toFixed(2)} · 15m ${metrics.load[2].toFixed(2)}` : undefined} />
	<StatCard label="Uptime" icon={Clock} value={metrics?.uptime_seconds == null ? undefined : uptime(metrics.uptime_seconds)} />
</div>

<div class="mt-6 grid grid-cols-1 gap-6 md:grid-cols-2 2xl:grid-cols-4">
	<Panel title="Services" href="/services" linkLabel="Manage">
		{#if servicesFailed && services === null}
			<p role="alert" class="text-xs text-destructive">Could not load services.</p>
		{:else if services === null}
			<div class="grid gap-2.5" aria-busy="true" aria-label="Loading services">
				{#each [0, 1, 2, 3] as i (i)}
					<div class="flex items-center justify-between gap-3">
						<Skeleton class="h-4 w-28" />
						<Skeleton class="h-4 w-14" />
					</div>
				{/each}
			</div>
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
		{#if sitesFailed}
			<p role="alert" class="text-xs text-destructive">Could not load sites.</p>
		{:else if sites === null}
			<div class="grid gap-2.5" aria-busy="true" aria-label="Loading sites">
				{#each [0, 1, 2, 3] as i (i)}
					<div class="flex items-center justify-between gap-3">
						<Skeleton class="h-4 w-36" />
						<Skeleton class="h-4 w-12" />
					</div>
				{/each}
			</div>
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
		{#if certsFailed}
			<p role="alert" class="text-xs text-destructive">Could not load certificates.</p>
		{:else if certs === null}
			<div class="grid gap-2.5" aria-busy="true" aria-label="Loading certificates">
				{#each [0, 1, 2, 3] as i (i)}
					<div class="flex items-center justify-between gap-3">
						<Skeleton class="h-4 w-32" />
						<Skeleton class="h-4 w-16" />
					</div>
				{/each}
			</div>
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

	<Panel title="Needs attention" count={incidents.length + lapsing.length + failedBackups.length + (noTotp ? 1 : 0) || undefined}>
		{#if incidents.length > 0 || lapsing.length > 0 || failedBackups.length > 0 || noTotp}
			<ul class="grid grid-cols-1 gap-2 text-sm">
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
		{:else if certs === null}
			<div class="grid gap-2" aria-busy="true" aria-label="Checking alerts">
				<Skeleton class="h-4 w-44" />
				<Skeleton class="h-4 w-32" />
			</div>
		{:else}
			<p class="text-xs text-muted-foreground">Nothing needs attention.</p>
		{/if}
	</Panel>

	<Panel title="Recent backups" href="/backups" linkLabel="All backups">
		{#if backupJobsFailed}
			<p role="alert" class="text-xs text-destructive">Could not load backups.</p>
		{:else if backupJobs === null}
			<div class="grid gap-2.5" aria-busy="true" aria-label="Loading backups">
				{#each [0, 1, 2, 3] as i (i)}
					<div class="flex items-center justify-between gap-3">
						<Skeleton class="h-4 w-32" />
						<Skeleton class="h-4 w-20" />
					</div>
				{/each}
			</div>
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
		{#if env === null && metrics === null}
			<div class="grid gap-2.5" aria-busy="true" aria-label="Loading system info">
				{#each [0, 1, 2, 3, 4, 5] as i (i)}
					<div class="flex items-center justify-between gap-3">
						<Skeleton class="h-3.5 w-20" />
						<Skeleton class="h-3.5 w-28" />
					</div>
				{/each}
			</div>
		{:else}
			<dl class="grid gap-2 text-xs">
				<div class="flex items-center justify-between gap-3">
					<dt class="text-muted-foreground">Swap</dt>
					<dd class="tabular-nums">{metrics?.swap && metrics.swap.total > 0 ? `${bytes(metrics.swap.used)} / ${bytes(metrics.swap.total)}` : 'None'}</dd>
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

	<div class="md:col-span-2">
		<Panel title="Recent activity" href="/security?tab=audit" linkLabel="All activity">
			{#if auditFailed}
				<p role="alert" class="text-xs text-destructive">Could not load activity.</p>
			{:else if audit === null}
				<div class="grid gap-3" aria-busy="true" aria-label="Loading activity">
					{#each [0, 1, 2, 3] as i (i)}
						<div class="flex items-center justify-between gap-3">
							<div class="grid gap-1">
								<Skeleton class="h-4 w-48" />
								<Skeleton class="h-3 w-36" />
							</div>
							<Skeleton class="h-5 w-9 shrink-0" />
						</div>
					{/each}
				</div>
			{:else if audit.length === 0}
				<p class="text-xs text-muted-foreground">No activity yet.</p>
			{:else}
				<Table class="w-full text-sm max-md:block">
					<thead class="border-b max-md:sr-only">
						<tr>
							<th scope="col" class={th}>Request</th>
							<th scope="col" class={th}>Actor</th>
							<th scope="col" class={th}>IP</th>
							<th scope="col" class={th}>Time</th>
							<th scope="col" class="{th} text-right">Status</th>
						</tr>
					</thead>
					<tbody class="max-md:block">
						{#each audit as a (a.id)}
							<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:py-2.5">
								<td class="{td} max-w-xs truncate"><span class="text-muted-foreground">{a.method}</span> {a.path}</td>
								<td class="{td} text-xs">{a.username || 'unknown'}</td>
								<td class="{td} text-xs text-muted-foreground tabular-nums">{a.ip || '—'}</td>
								<td class="{td} text-xs text-muted-foreground whitespace-nowrap">{new Date(a.ts).toLocaleString()}</td>
								<td class="{td} md:text-right">
									<span class="inline-block border px-1.5 py-0.5 text-[10px] tabular-nums {a.status >= 400 ? 'border-destructive text-destructive' : 'border-ok text-ok'}">{a.status}</span>
								</td>
							</tr>
						{/each}
					</tbody>
				</Table>
			{/if}
		</Panel>
	</div>
</div>
