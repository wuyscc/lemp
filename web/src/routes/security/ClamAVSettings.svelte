<script lang="ts">
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from '#lib/components/Field.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import SitePicker from '#lib/components/SitePicker.svelte';
	import type { SiteSelectionPage } from '#lib/site-selection.svelte.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';
	import { getClamAV, setClamAV, startClamAVInstall, startClamAVScan, startClamAVUpdate, type ClamAVStatus } from '#lib/api/host-security.js';

	let { initial, sites }: { initial: ClamAVStatus; sites: SiteSelectionPage } = $props();
	let current = $derived(initial);
	let daily = $derived(current.config.daily);
	let time = $derived(`${String(current.config.hour).padStart(2, '0')}:${String(current.config.minute).padStart(2, '0')}`);
	let interserver = $derived(current.config.interserver);
	let lmd = $derived(current.config.lmd);
	let pickedDomain = $state('');
	let busy = $state(false);
	let error = $state('');
	let refreshPending = $state(false);
	const jobs = $derived(current.jobs ?? []);
	const running = $derived(jobs.some((job) => job.state === 'running'));
	const actionsDisabled = $derived(busy || running || refreshPending);
	const installRunning = $derived(jobs.some((job) => job.kind === 'install' && job.state === 'running'));
	const updateRunning = $derived(jobs.some((job) => job.kind === 'update' && job.state === 'running'));
	const scanRunning = $derived(jobs.some((job) => (job.kind === 'scan' || job.kind === 'daily') && job.state === 'running'));
	const changed = $derived(daily !== current.config.daily || interserver !== current.config.interserver ||
		lmd !== current.config.lmd || time !== `${String(current.config.hour).padStart(2, '0')}:${String(current.config.minute).padStart(2, '0')}`);
	const feedNames: Record<string, string> = { talos: 'Cisco Talos', interserver: 'InterServer', lmd: 'Linux Malware Detect' };
	const jobNames = { install: 'Installation', update: 'Signature update', scan: 'Site scan', daily: 'Daily update and scan' };

	$effect(() => {
		if (!running && !refreshPending) return;
		let live = true;
		let checking = false;
		const id = setInterval(async () => {
			if (checking || busy) return;
			checking = true;
			try {
				const status = await getClamAV();
				if (live && !busy) {
					current = status;
					refreshPending = false;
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
			switch (action) {
				case 'install':
					await startClamAVInstall();
					break;
				case 'update':
					await startClamAVUpdate();
					break;
				case 'scan':
					await startClamAVScan(pickedDomain);
					break;
			}
			refreshPending = true;
			current = await getClamAV();
			refreshPending = false;
		} catch (err) {
			error = requestError(err);
		} finally {
			busy = false;
		}
	}

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (!changed || actionsDisabled || !/^\d{2}:\d{2}$/.test(time)) return;
		const [hour, minute] = time.split(':').map(Number);
		busy = true;
		error = '';
		try {
			current = await setClamAV({ daily, hour, minute, interserver, lmd });
			toast.success('ClamAV settings saved');
		} catch (err) {
			error = requestError(err);
		} finally {
			busy = false;
		}
	}
</script>

<div class="grid gap-4">
	<Panel title="ClamAV">
		{#if !current.installed}
			<p class="mb-3 text-sm text-muted-foreground">
				Install ClamAV from the distribution package repository to scan managed sites.
			</p>
			<Button disabled={actionsDisabled} onclick={() => dispatch('install')}>
				{installRunning ? 'Installing…' : 'Install ClamAV'}
			</Button>
		{:else}
			<div class="flex flex-wrap items-center justify-between gap-2 text-sm">
				<p class="text-muted-foreground">{current.version || 'ClamAV is installed.'}</p>
				<Button variant="outline" disabled={actionsDisabled} onclick={() => dispatch('update')}>
					{updateRunning ? 'Updating…' : 'Update signatures'}
				</Button>
			</div>
			<dl class="my-4 grid gap-3 sm:grid-cols-3">
				{#each current.feeds ?? [] as feed (feed.id)}
					<div class="rounded border p-3 text-sm">
						<dt class="font-medium">{feedNames[feed.id] ?? feed.id}</dt>
						<dd class="mt-1 text-muted-foreground">{feed.status} · {feed.signed ? 'Signed' : 'Unsigned'}</dd>
						{#if feed.updated_at}<dd class="text-xs text-muted-foreground">Updated {new Date(feed.updated_at).toLocaleString()}</dd>{/if}
						{#if feed.checked_at}<dd class="text-xs text-muted-foreground">Checked {new Date(feed.checked_at).toLocaleString()}</dd>{/if}
						{#if feed.error}<dd class="text-xs text-destructive">{feed.error}</dd>{/if}
					</div>
				{/each}
			</dl>
			<form onsubmit={save} class="space-y-3 border-t pt-3">
				<div class="flex flex-col gap-2 text-sm">
					<label class="flex items-center gap-2"><input type="checkbox" bind:checked={interserver} disabled={actionsDisabled} /> Include InterServer definitions</label>
					<label class="flex items-center gap-2"><input type="checkbox" bind:checked={lmd} disabled={actionsDisabled} /> Include Linux Malware Detect definitions</label>
					<label class="flex items-center gap-2"><input type="checkbox" bind:checked={daily} disabled={actionsDisabled} /> Scan all managed sites daily</label>
				</div>
				<p class="text-xs text-muted-foreground">Optional third-party definitions are unsigned. Results are reported without deleting or quarantining files.</p>
				<Field id="clamav-time" label="Daily scan time" hint="Uses the server’s time zone.">
					<Input id="clamav-time" type="time" required bind:value={time} disabled={!daily || actionsDisabled} class="w-fit" />
				</Field>
				<Button type="submit" disabled={actionsDisabled || !changed}>Save ClamAV settings</Button>
			</form>
		{/if}
		{#if jobs.length}
			<ul class="mt-3 space-y-1 text-sm text-muted-foreground" aria-live="polite">
				{#each jobs as job (job.kind)}
					<li class:text-destructive={job.state === 'failed' || job.state === 'interrupted'}>
						{jobNames[job.kind]} {job.state}{#if job.at} · {new Date(job.at).toLocaleString()}{/if}
					</li>
				{/each}
			</ul>
		{/if}
		{#if error}<p class="mt-3 text-sm text-destructive" role="alert">{error}</p>{/if}
	</Panel>

	{#if current.installed}
		<Panel title="Site scans">
			<div class="mb-4 flex flex-wrap items-end gap-2">
				<div class="w-64 max-w-full">
					<Field id="clamav-site" label="Site">
						<SitePicker id="clamav-site" initial={sites} value={pickedDomain} byDomain emptyLabel="All sites" onpick={(v) => (pickedDomain = v)} disabled={actionsDisabled} />
					</Field>
				</div>
				<Button disabled={actionsDisabled} onclick={() => dispatch('scan')}>{scanRunning ? 'Scanning…' : 'Scan now'}</Button>
			</div>
			{#if current.reports?.length}
				<ul class="divide-y rounded border">
					{#each current.reports as report, i (`${report.domain}-${report.at}-${i}`)}
						<li class="p-3 text-sm">
							<div class="flex flex-wrap items-baseline justify-between gap-2">
								<strong>{report.domain}</strong>
								<span class="capitalize text-muted-foreground">{report.status} · {new Date(report.at).toLocaleString()}</span>
							</div>
							{#if report.error}<p class="mt-1 text-xs text-destructive">{report.error}</p>{/if}
							{#if report.findings?.length}
								<details class="mt-2">
									<summary class="cursor-pointer">{report.findings.length} findings</summary>
									<ul class="mt-1 list-disc space-y-1 pl-5">
										{#each report.findings as finding}<li class="break-all font-mono text-xs">{finding}</li>{/each}
									</ul>
								</details>
							{/if}
						</li>
					{/each}
				</ul>
			{:else}
				<p class="text-sm text-muted-foreground">No scans have been reported yet.</p>
			{/if}
		</Panel>
	{/if}
</div>
