<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { tick } from 'svelte';
	import { ArrowDown, ArrowLeft, Check, Copy } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	import JobStateBadge from '#lib/components/JobStateBadge.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import SecretDialog from '#lib/components/SecretDialog.svelte';
	import { HTTPS_STEP } from '#lib/api/sites.js';
	import ClamAVReports from '#lib/components/ClamAVReports.svelte';
	import { duration, getToolHTTPS, getToolSite, jobSubject, type ToolHTTPS, type ToolSite, type Tool } from '#lib/api/tools.js';
	import { describeConsoleJob, fetchConsoleJob, followsConsoleSite } from '#lib/job-console.js';
	import { createJobPoller } from '#lib/jobs.svelte.js';
	import { createToolHTTPSWatcher } from '#lib/site-https-watcher.js';
	import { wwwSkippedMessage } from '#lib/www.js';

	let { data } = $props();
	let tools = $state<Tool[]>([]);
	$effect(() => {
		const pending = data.tools;
		let active = true;
		void pending.then((items) => { if (active) tools = items; });
		return () => { active = false; };
	});

	const poller = createJobPoller((id, offset) =>
		fetchConsoleJob({ ...data.reference, id }, offset)
	);
	const pollError = $derived(poller.result?.kind === 'error' ? poller.result.message : '');
	const job = $derived(poller.job?.id === data.reference.id ? poller.job : null);
	let outputExpired = $state(false);
	let copyError = $state('');
	let secret = $state<{ user: string; password: string; items: { label: string; value: string }[] } | null>(null);
	let copied = $state(false);
	let view: HTMLElement | undefined = $state();
	let now = $state(Date.now());

	let site = $state<ToolSite | null>();
	let httpsSetup = $state<ToolHTTPS | null>();
	let siteWatcherError = $state('');
	let activeWatcher: ReturnType<typeof createToolHTTPSWatcher> | null = null;
	const presentation = $derived(describeConsoleJob(data.reference, job, tools, !!site || !!httpsSetup));
	const scan = $derived(presentation.scan ? job : null);
	const followSite = $derived(followsConsoleSite(data.reference, job?.tool, outputExpired));

	async function toBottom() {
		await tick();
		if (view) view.scrollTop = view.scrollHeight;
	}

	// The output fetch may deliver credentials once. Site and HTTPS status
	// are durable and continue to load after the helper forgets that output.
	$effect(() => {
		const id = data.reference.id;
		copyError = '';
		secret = null;
		outputExpired = false;
		let active = true;
		site = undefined;
		httpsSetup = undefined;
		siteWatcherError = '';
		void poller.start(id).then((result) => {
			if (!active || result.kind === 'cancelled') return;
			outputExpired = result.kind === 'gone';
			if (poller.secrets?.length) secret = { user: '', password: '', items: poller.secrets };
		});
		return () => {
			active = false;
			poller.cancel();
		};
	});

	$effect(() => {
		const id = data.reference.id;
		if (!followSite) return;
		let active = true;
		const watcher = createToolHTTPSWatcher({
			fetchSite: () => getToolSite(id),
			fetchHTTPS: () => getToolHTTPS(id),
			onSite: (nextSite) => {
				if (active) site = nextSite;
			},
			onHTTPS: (setup) => {
				if (active) httpsSetup = setup;
			},
			onStateChange: (status) => {
				if (active) siteWatcherError = status.error;
			}
		});
		activeWatcher = watcher;
		watcher.start();
		return () => {
			active = false;
			watcher.cancel();
			if (activeWatcher === watcher) activeWatcher = null;
		};
	});

	$effect.pre(() => {
		void poller.output;
		if (!view || view.scrollHeight - view.scrollTop - view.clientHeight < 40) {
			toBottom();
		}
	});

	// The elapsed time ticks while the job runs.
	$effect(() => {
		if (poller.job?.state !== 'running') return;
		const t = setInterval(() => (now = Date.now()), 1000);
		return () => clearInterval(t);
	});
	const elapsed = $derived.by(() => {
		void now; // re-evaluated every second while the job runs
		return poller.job ? duration(poller.job.started_at, poller.job.state === 'running' ? null : poller.job.finished_at) : '';
	});

	const { back, title, upgrade } = $derived(presentation);

	async function copy() {
		copyError = '';
		try {
			await navigator.clipboard.writeText(poller.output);
			copied = true;
			setTimeout(() => (copied = false), 2000);
		} catch {
			copyError = 'Could not copy. Select the output and copy it manually.';
		}
	}
</script>

<svelte:head><title>{title} · meow</title></svelte:head>

<PageHeader {title} subtitle={poller.job ? jobSubject(poller.job.tool, poller.job.domain) : undefined}>
	{#if scan}<Button variant="outline" href="#scan-report" class="h-9">Scan report</Button>{/if}
	<Button variant="outline" href={back.href} class="h-9 text-[11px] tracking-[0.14em] uppercase"><ArrowLeft />{back.label}</Button>
</PageHeader>

{#if poller.result?.kind === 'gone'}
	<Alert.Root class="justify-items-center gap-4 p-8 text-center text-sm">
		<p>Output is no longer available for this job.</p>
		<Button variant="outline" href={back.href} class="h-9 text-[11px] tracking-[0.14em] uppercase">Back to {back.label}</Button>
	</Alert.Root>
{:else}
	<Panel title="Output">
		<div class="grid gap-3">
			<div class="flex flex-wrap items-center justify-between gap-3 text-xs">
				<div class="flex flex-wrap items-center gap-x-4 gap-y-1" aria-live="polite">
					{#if poller.job}
						<JobStateBadge state={poller.job.state} />
						<span class="text-muted-foreground">{elapsed}</span>
						{#if poller.job.state !== 'running' && poller.job.exit_code >= 0}<span class="text-muted-foreground">exit code {poller.job.exit_code}</span>{/if}
					{:else}
						<Skeleton class="h-5 w-20" />
						<Skeleton class="h-4 w-14" />
					{/if}
				</div>
				<Button variant="outline" size="sm" onclick={copy} disabled={!poller.output} class="text-[11px] tracking-[0.14em] uppercase">
					{#if copied}<Check />Copied{:else}<Copy />Copy output{/if}
				</Button>
			</div>

			{#if pollError || copyError}<Alert.Root variant="destructive">{pollError || copyError}</Alert.Root>{/if}
			{#if poller.job?.error_code === 'interrupted'}
				<Alert.Root variant="destructive">The ClamAV job stopped before it could finish.</Alert.Root>
			{/if}
			{#if poller.result?.kind === 'timeout'}
				<Alert.Root variant="destructive">{upgrade ? 'The panel stopped following the upgrade after 3 hours. It keeps running on the server.' : 'The job ran longer than 30 minutes and was stopped.'}</Alert.Root>
			{/if}
			{#if upgrade && poller.job?.error_code === 'busy'}
				<Alert.Root variant="destructive">An install, <code>meow update</code> or another package upgrade is running, so nothing was upgraded. Try again after it finishes.</Alert.Root>
			{/if}

			<div class="relative border bg-background">
				<!-- A scrollable region must be keyboard-focusable. -->
				<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
				<pre
					bind:this={view}
					tabindex="0"
					aria-label="Job output"
					aria-busy={poller.job?.state === 'running'}
					class="h-[55vh] overflow-auto p-3 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-all md:text-xs">{#if poller.truncated && data.reference.adapter === 'tools'}<span class="text-muted-foreground">[earlier output was dropped]
</span>{/if}{#if poller.output === '' && !poller.job}<span class="grid gap-2">{#each ['w-2/3', 'w-4/5', 'w-1/2', 'w-3/4', 'w-5/6'] as w, i (i)}<Skeleton class="h-3.5 {w}" />{/each}</span>{:else if poller.output === ''}<span class="text-muted-foreground">{poller.job?.state === 'running' ? 'Waiting for output…' : 'The job printed nothing.'}</span>{:else}{poller.output}{/if}</pre>
				<Button variant="outline" size="icon-sm" aria-label="Scroll to bottom" onclick={toBottom} class="absolute right-3 bottom-3 bg-card"><ArrowDown /></Button>
			</div>


		</div>
	</Panel>
{/if}

{#if scan}
	<div id="scan-report" class="mt-4 scroll-mt-4">
		<Panel title="Scan report">
			{#if scan.reports?.length}
				<ClamAVReports reports={scan.reports} />
				<p class="mt-2 text-sm text-muted-foreground">ClamAV history keeps the latest 100 site reports for up to 30 days.</p>
			{:else}
				<p class="text-sm text-muted-foreground">
					{scan.state === 'running' ? 'Reports will appear here as each site finishes.' : 'No site reports are available for this scan.'}
				</p>
			{/if}
		</Panel>
	</div>
{/if}

{#if siteWatcherError}
	<div class="mt-4">
		<RetryMessage message={siteWatcherError} retry={() => activeWatcher?.start()} />
	</div>
{/if}

{#if site && !httpsSetup}
		<Alert.Root role="status" layout="bar" class="mt-4 text-sm">
			<p>{site.error || (site.state === 'pending' ? 'Waiting for the site to finish installing…' : site.site_id ? 'Site is ready.' : 'Site was removed.')}</p>
			{#if site.site_id}
				<Button variant="outline" size="sm" href="/sites/{site.site_id}">Open site</Button>
			{/if}
		</Alert.Root>
	{/if}

{#if httpsSetup}
	<Alert.Root role="status" layout="bar" class="mt-4 text-sm">
		<div class="grid gap-1">
			<p>{httpsSetup.error || HTTPS_STEP[httpsSetup.state] || 'Site installed'}</p>
			{#if httpsSetup.www_skipped}<p>{wwwSkippedMessage(poller.job?.domain, true)}</p>{/if}
		</div>
		{#if httpsSetup.site_id}
			<Button variant="outline" size="sm" href="/sites/{httpsSetup.site_id}?tab=network">Open site HTTPS settings</Button>
		{/if}
	</Alert.Root>
{/if}

<SecretDialog bind:secret />
