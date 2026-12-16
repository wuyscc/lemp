<script lang="ts">
	import { Button } from '#lib/components/ui/button/index.js';
	import Panel from '#lib/components/Panel.svelte';
	import Field from '#lib/components/Field.svelte';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import { requestError } from '#lib/errors.js';
	import {
		configureProbeMonitor, handleProbeFinding, loadProbeMonitor,
		type ProbeMonitorStatus
	} from '#lib/api/host-security.js';

	let current = $state<ProbeMonitorStatus | null>(null);
	let mode = $state<ProbeMonitorStatus['config']['mode']>('off');
	let reputation = $state(false);
	let allow = $state('');
	let offset = $state(0);
	let busy = $state(false);
	let error = $state('');

	function reset(status: ProbeMonitorStatus) {
		current = status;
		mode = status.config.mode;
		reputation = status.config.reputation;
		allow = status.config.allow.join('\n');
		offset = 0;
	}
	async function run(action: () => Promise<void>) {
		busy = true;
		error = '';
		try { await action(); }
		catch (e) { error = requestError(e); }
		finally { busy = false; }
	}
	function refresh(page: number) {
		void run(async () => {
			const status = await loadProbeMonitor(page);
			if (!current) reset(status);
			else {
				current = status;
				offset = page;
			}
		});
	}
	function save(event: SubmitEvent) {
		event.preventDefault();
		void run(async () => reset(await configureProbeMonitor({
			mode, reputation, allow: allow.split(/\s+/).filter(Boolean)
		})));
	}
	function handle(id: string, action: 'dismiss' | 'block' | 'unblock') {
		void run(async () => {
			await handleProbeFinding(id, action);
			current = await loadProbeMonitor(offset);
		});
	}
	const localTime = (stamp: string) => new Date(stamp).toLocaleString();

	$effect(() => { refresh(0); });
</script>

<Panel title="Probe monitoring">
	<div class="space-y-4">
		{#if current}
			<form class="grid max-w-xl gap-3" onsubmit={save}>
				<Field id="probe-monitor-mode" label="Monitoring mode">
					<select id="probe-monitor-mode" bind:value={mode} disabled={busy} class="h-9 rounded border bg-background px-2 text-sm">
						<option value="off">Off</option>
						<option value="report">Report only</option>
						<option value="active" disabled={current.proxy}>Active blocking</option>
					</select>
				</Field>
				{#if current.proxy}
					<p class="text-xs text-muted-foreground">Proxy and CDN connections support report-only monitoring.</p>
				{/if}
				<label class="flex items-center gap-2 text-sm">
					<input type="checkbox" bind:checked={reputation} disabled={busy} />
					Use Spamhaus DROP, SANS DShield, FireHOL Level 1, and blocklist.de to corroborate probes
				</label>
				<Field id="probe-monitor-allow" label="Allowlist" hint="Enter IP addresses or CIDRs, one per line.">
					<Textarea id="probe-monitor-allow" bind:value={allow} disabled={busy} rows={3} />
				</Field>
				<div><Button type="submit" disabled={busy}>Save monitoring settings</Button></div>
			</form>

			{#if current.last_run}<p class="text-xs text-muted-foreground">Last run {localTime(current.last_run)}</p>{/if}
			{#if current.error}<p class="text-sm text-destructive" role="alert">{current.error}</p>{/if}
			{#if current.uncovered.length}
				<p class="text-sm text-muted-foreground">Uncovered sites: {current.uncovered.join(', ')}</p>
			{/if}
			{#if current.feeds.length}
				<ul class="space-y-1 text-xs text-muted-foreground">
					{#each current.feeds as feed (feed.name)}
						<li>{feed.name} · {feed.error || (feed.updated.startsWith('0001-') ? 'Awaiting first update' : localTime(feed.updated))}</li>
					{/each}
				</ul>
			{/if}
			{#if current.blocks.length}
				<ul class="space-y-1 text-xs">
					{#each current.blocks as block (block.address)}
						<li>{block.address} · Block expires {localTime(block.until)}</li>
					{/each}
				</ul>
			{/if}
			<div class="flex items-center justify-between gap-2 border-t pt-4">
				<h3 class="text-sm font-semibold">Findings</h3>
				<Button variant="outline" size="sm" disabled={busy} onclick={() => refresh(offset)}>Refresh</Button>
			</div>
			{#if current.findings.length === 0}
				<p class="text-sm text-muted-foreground">No findings on this page.</p>
			{:else}
				<ul class="divide-y border">
					{#each current.findings as finding (finding.id)}
						{@const blocked = current.blocks.some((block) => block.address === finding.address)}
						<li class="flex flex-wrap items-center justify-between gap-3 px-3 py-2">
							<div class="min-w-0 text-sm">
								<p class="wrap-anywhere">{finding.site} · {finding.address}</p>
								<p class="text-xs text-muted-foreground">
									{finding.rule.replaceAll('-', ' ')} · {finding.count} requests · {localTime(finding.last_seen)}
									{#if finding.possible_exposure} · Possible exposure{/if}
									{#if finding.dismissed} · Dismissed{/if}
									{#if finding.sources?.length} · {finding.sources.join(', ')}{/if}
								</p>
							</div>
							<div class="flex flex-wrap gap-1.5">
								{#if !finding.dismissed}
									<Button variant="outline" size="sm" disabled={busy} onclick={() => handle(finding.id, 'dismiss')}>Dismiss</Button>
								{/if}
								{#if blocked}
									<Button variant="outline" size="sm" disabled={busy} onclick={() => handle(finding.id, 'unblock')}>Unblock</Button>
								{:else if current.config.mode === 'active' && !current.proxy}
									<Button variant="outline" size="sm" disabled={busy} onclick={() => handle(finding.id, 'block')}>Block for 1 hour</Button>
								{/if}
							</div>
						</li>
					{/each}
				</ul>
			{/if}
			{#if offset > 0 || current.more}
				<div class="flex gap-2">
					<Button variant="outline" size="sm" disabled={busy || offset === 0} onclick={() => refresh(offset - 50)}>Previous</Button>
					<Button variant="outline" size="sm" disabled={busy || !current?.more} onclick={() => refresh(offset + 50)}>Next</Button>
				</div>
			{/if}
		{:else if busy}
			<p class="text-sm text-muted-foreground">Loading probe monitoring…</p>
		{:else}
			<Button variant="outline" onclick={() => refresh(0)}>Retry</Button>
		{/if}
		{#if error}<p class="text-sm text-destructive" role="alert">{error}</p>{/if}
	</div>
</Panel>
