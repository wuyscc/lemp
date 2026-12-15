<script lang="ts">
	import { goto } from '$app/navigation';
	import { Clock, Download, ExternalLink, Play, Plus, RefreshCw, Save, ShieldAlert, ShieldCheck, X } from '@lucide/svelte';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Switch } from '#lib/components/ui/switch/index.js';
	import ClamAVReports from '#lib/components/ClamAVReports.svelte';
	import Field from '#lib/components/Field.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import SitePicker from '#lib/components/SitePicker.svelte';
	import type { SiteSelectionPage } from '#lib/site-selection.svelte.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';
	import { clamAVJobHref, getClamAV, setClamAV, startClamAVInstall, startClamAVScan, startClamAVUpdate, type ClamAVConfig, type ClamAVJob, type ClamAVScanTime, type ClamAVStatus } from '#lib/api/host-security.js';

	const maxScanTimes = 12;
	const hours24 = Array.from({ length: 24 }, (_, i) => i);
	const minutes60 = Array.from({ length: 60 }, (_, i) => i);
	const pad2 = (n: number) => String(n).padStart(2, '0');
	function configTimes(cfg: ClamAVConfig): ClamAVScanTime[] {
		if (cfg.times?.length) return cfg.times.map((t) => ({ hour: t.hour, minute: t.minute }));
		return [{ hour: cfg.hour, minute: cfg.minute }];
	}
	function sameTimes(a: ClamAVScanTime[], b: ClamAVScanTime[]): boolean {
		return a.length === b.length && a.every((t, i) => t.hour === b[i].hour && t.minute === b[i].minute);
	}

	let { initial, sites }: { initial: ClamAVStatus; sites: SiteSelectionPage } = $props();
	let current = $derived(initial);
	let daily = $derived(current.config.daily);
	let times = $derived(configTimes(current.config));
	let interserver = $derived(current.config.interserver);
	let lmd = $derived(current.config.lmd);
	let pickedDomain = $state('');
	let busy = $state(false);
	let error = $state('');
	const jobs = $derived(current.jobs ?? []);
	const running = $derived(jobs.some((job) => job.state === 'running'));
	const actionsDisabled = $derived(busy || running);
	const installRunning = $derived(jobs.some((job) => job.kind === 'install' && job.state === 'running'));
	const updateRunning = $derived(jobs.some((job) => job.kind === 'update' && job.state === 'running'));
	const scanRunning = $derived(jobs.some((job) => (job.kind === 'scan' || job.kind === 'daily') && job.state === 'running'));
	const changed = $derived(daily !== current.config.daily || interserver !== current.config.interserver ||
		lmd !== current.config.lmd || !sameTimes(times, configTimes(current.config)));
	const feedNames: Record<string, string> = { talos: 'Cisco Talos', interserver: 'InterServer', lmd: 'Linux Malware Detect' };
	const jobNames: Record<ClamAVJob['kind'], string> = {
		install: 'Installation',
		update: 'Signature update',
		scan: 'Site scan',
		daily: 'Daily update and scan'
	};

	function jobDotClass(state: ClamAVJob['state']): string {
		if (state === 'completed') return 'bg-ok';
		if (state === 'running') return 'animate-pulse bg-primary';
		return 'bg-destructive';
	}

	function feedDotClass(status: string, enabled: boolean, err?: string): string {
		if (err) return 'bg-destructive';
		if (!enabled) return 'bg-muted-foreground/50';
		return status === 'current' ? 'bg-ok' : 'bg-amber-500';
	}

	$effect(() => {
		if (!running) return;
		let live = true;
		let checking = false;
		const id = setInterval(async () => {
			if (checking || busy) return;
			checking = true;
			try {
				const status = await getClamAV();
				if (live && !busy) {
					current = status;
					error = '';
				}
			} catch (err) {
				if (live) error = requestError(err);
			} finally {
				checking = false;
			}
		}, 3000);
		return () => { live = false; clearInterval(id); };
	});

	async function dispatch(action: 'install' | 'update' | 'scan') {
		if (actionsDisabled) return;
		error = '';
		busy = true;
		try {
			const { job } = await (action === 'scan' ? startClamAVScan(pickedDomain) :
				action === 'install' ? startClamAVInstall() : startClamAVUpdate());
			await goto(clamAVJobHref(job));
		} catch (err) {
			error = requestError(err);
		} finally {
			busy = false;
		}
	}

	function addTime() {
		if (actionsDisabled || times.length >= maxScanTimes) return;
		const last = times[times.length - 1] ?? { hour: 3, minute: 0 };
		times = [...times, { hour: (last.hour + 12) % 24, minute: last.minute }];
	}

	function removeTime(index: number) {
		if (actionsDisabled || times.length <= 1) return;
		times = times.filter((_, i) => i !== index);
	}

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (!changed || actionsDisabled || times.length === 0) return;
		const primary = times[0];
		busy = true;
		error = '';
		try {
			current = await setClamAV({ daily, hour: primary.hour, minute: primary.minute, times, interserver, lmd });
			toast.success('ClamAV settings saved');
		} catch (err) {
			error = requestError(err);
		} finally {
			busy = false;
		}
	}
</script>

<div class="grid gap-4">
	{#if !current.installed}
		<Panel title="ClamAV">
			<p class="mb-3 text-sm text-muted-foreground">
				Install ClamAV from the distribution package repository to scan managed sites.
			</p>
			<Button disabled={actionsDisabled} onclick={() => dispatch('install')}>
				<Download />{installRunning ? 'Installing…' : 'Install ClamAV'}
			</Button>
			{#if error}<p class="mt-3 text-sm text-destructive" role="alert">{error}</p>{/if}
		</Panel>
	{:else}
		<Panel title="Signature feeds">
			<div class="mb-4 flex flex-wrap items-center justify-between gap-3">
				<div class="flex items-center gap-2 text-xs text-muted-foreground">
					<ShieldCheck class="size-4 text-ok" />
					<span class="font-mono">{current.version || 'ClamAV installed'}</span>
				</div>
				<Button variant="outline" size="sm" disabled={actionsDisabled} onclick={() => dispatch('update')}>
					<RefreshCw class={updateRunning ? 'animate-spin' : ''} />{updateRunning ? 'Updating…' : 'Update signatures'}
				</Button>
			</div>

			<dl class="grid gap-3 sm:grid-cols-3">
				{#each current.feeds ?? [] as feed (feed.id)}
					<div class="flex flex-col justify-between gap-2 border bg-muted/20 p-3 text-sm">
						<div class="flex items-start justify-between gap-2">
							<dt class="font-medium">{feedNames[feed.id] ?? feed.id}</dt>
							<Badge variant={feed.signed ? 'secondary' : 'outline'} class="rounded-none text-[10px] uppercase tracking-wider">
								{feed.signed ? 'Signed' : 'Unsigned'}
							</Badge>
						</div>
						<dd class="flex items-center gap-1.5 text-xs text-muted-foreground">
							<span class="size-1.5 shrink-0 {feedDotClass(feed.status, feed.enabled, feed.error)}" aria-hidden="true"></span>
							<span class="capitalize">{feed.enabled ? feed.status : 'disabled'}</span>
						</dd>
						<div class="space-y-0.5 text-[11px] tabular-nums text-muted-foreground">
							{#if feed.updated_at}<div>Updated {new Date(feed.updated_at).toLocaleString()}</div>{/if}
							{#if feed.checked_at}<div>Checked {new Date(feed.checked_at).toLocaleString()}</div>{/if}
						</div>
						{#if feed.error}<dd class="text-xs text-destructive">{feed.error}</dd>{/if}
					</div>
				{/each}
			</dl>
		</Panel>

		<Panel title="Schedule & definitions">
			<form onsubmit={save} class="space-y-5">
				<div class="space-y-3 border bg-muted/20 p-3.5">
					<div class="flex flex-wrap items-center justify-between gap-3">
						<label for="clamav-daily" class="flex cursor-pointer items-start gap-3">
							<Switch id="clamav-daily" bind:checked={daily} disabled={actionsDisabled} class="mt-0.5" />
							<span class="space-y-0.5">
								<span class="block text-sm font-medium">Scan all managed sites daily</span>
								<span class="block text-xs text-muted-foreground">
									Updates signatures and runs a report-only scan across active isolated sites in the server’s time zone (24h).
								</span>
							</span>
						</label>
						<Button type="button" variant="outline" size="sm" disabled={!daily || actionsDisabled || times.length >= maxScanTimes} onclick={addTime}>
							<Plus />Add time
						</Button>
					</div>

					<div class="flex flex-wrap items-center gap-2 pl-11">
						{#each times as slot, i (i)}
							<div class="inline-flex items-center gap-1 border bg-background px-2 py-1 font-mono text-sm tabular-nums">
								<Clock class="mr-1 size-3.5 text-muted-foreground" />
								<label for={`clamav-hour-${i}`} class="sr-only">Scan hour {i + 1}</label>
								<select
									id={`clamav-hour-${i}`}
									class="bg-transparent outline-none disabled:opacity-50"
									bind:value={slot.hour}
									disabled={!daily || actionsDisabled}
								>
									{#each hours24 as h (h)}
										<option value={h}>{pad2(h)}</option>
									{/each}
								</select>
								<span class="text-muted-foreground">:</span>
								<label for={`clamav-minute-${i}`} class="sr-only">Scan minute {i + 1}</label>
								<select
									id={`clamav-minute-${i}`}
									class="bg-transparent outline-none disabled:opacity-50"
									bind:value={slot.minute}
									disabled={!daily || actionsDisabled}
								>
									{#each minutes60 as m (m)}
										<option value={m}>{pad2(m)}</option>
									{/each}
								</select>
								{#if times.length > 1}
									<button
										type="button"
										class="ml-1 text-muted-foreground hover:text-destructive disabled:opacity-50"
										aria-label={`Remove scan time ${pad2(slot.hour)}:${pad2(slot.minute)}`}
										disabled={!daily || actionsDisabled}
										onclick={() => removeTime(i)}
									>
										<X class="size-3.5" />
									</button>
								{/if}
							</div>
						{/each}
					</div>
				</div>

				<div class="space-y-2.5">
					<p class="text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase">Optional third-party definitions</p>
					<div class="grid gap-2 sm:grid-cols-2">
						<label for="clamav-interserver" class="flex cursor-pointer items-center gap-2.5 border px-3 py-2.5 text-sm transition-colors hover:bg-muted/20">
							<Checkbox id="clamav-interserver" bind:checked={interserver} disabled={actionsDisabled} />
							<span>Include InterServer definitions</span>
						</label>
						<label for="clamav-lmd" class="flex cursor-pointer items-center gap-2.5 border px-3 py-2.5 text-sm transition-colors hover:bg-muted/20">
							<Checkbox id="clamav-lmd" bind:checked={lmd} disabled={actionsDisabled} />
							<span>Include Linux Malware Detect definitions</span>
						</label>
					</div>
					<p class="flex items-center gap-1.5 text-xs text-muted-foreground">
						<ShieldAlert class="size-3.5 shrink-0" />
						<span>Optional third-party definitions are unsigned. Findings are reported without deleting or quarantining files.</span>
					</p>
				</div>

				<div class="flex flex-wrap items-center justify-between gap-3 border-t pt-3">
					<Button type="submit" disabled={actionsDisabled || !changed}><Save />Save ClamAV settings</Button>
					{#if changed}
						<span class="text-xs text-muted-foreground">Unsaved changes</span>
					{/if}
				</div>
			</form>
			{#if error}<p class="mt-3 text-sm text-destructive" role="alert">{error}</p>{/if}
		</Panel>

		<Panel title="Site scans & reports" count={current.reports?.length ?? 0}>
			<div class="mb-4 flex flex-wrap items-end gap-2">
				<div class="w-64 max-w-full">
					<Field id="clamav-site" label="Site">
						<SitePicker id="clamav-site" initial={sites} value={pickedDomain} byDomain emptyLabel="All sites" onpick={(v) => (pickedDomain = v)} disabled={actionsDisabled} />
					</Field>
				</div>
				<Button disabled={actionsDisabled} onclick={() => dispatch('scan')}><Play />{scanRunning ? 'Scanning…' : 'Scan now'}</Button>
			</div>

			{#if current.reports?.length}
				<ClamAVReports reports={current.reports} />
			{:else}
				<div class="border border-dashed p-4 text-sm text-muted-foreground">
					No scan reports recorded yet. Run a site scan above or wait for the daily scan; per-site summaries and expandable findings appear here once a scan completes.
				</div>
			{/if}

			{#if jobs.length}
				<div class="mt-5 border-t pt-4">
					<p class="mb-2 text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase">Recent jobs</p>
					<ul class="divide-y border text-sm" aria-live="polite">
						{#each jobs as job (job.kind)}
							<li class="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
								<span class="flex items-center gap-2">
									<span class="size-1.5 shrink-0 {jobDotClass(job.state)}" aria-hidden="true"></span>
									<span class="font-medium">{jobNames[job.kind]}</span>
									<span class="text-xs capitalize {job.state === 'failed' || job.state === 'interrupted' ? 'text-destructive' : 'text-muted-foreground'}">
										{job.state}
									</span>
								</span>
								<span class="flex items-center gap-3 text-xs tabular-nums text-muted-foreground">
									{#if job.at}<span>{new Date(job.at).toLocaleString()}</span>{/if}
									{#if job.id}
										<a class="inline-flex items-center gap-1 text-primary hover:underline" href={clamAVJobHref(job.id)} aria-label={'View ' + jobNames[job.kind] + ' output'}>
											View output<ExternalLink class="size-3" />
										</a>
									{/if}
								</span>
							</li>
						{/each}
					</ul>
				</div>
			{/if}
		</Panel>
	{/if}
</div>
