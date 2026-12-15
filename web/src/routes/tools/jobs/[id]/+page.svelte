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
	import { duration } from '#lib/api/tools.js';
	import { createJobConsoleController } from '#lib/job-console.js';
	import { wwwSkippedMessage } from '#lib/www.js';

	let { data } = $props();
	const controller = createJobConsoleController({
		onChange: (next) => {
			consoleState = next;
		}
	});
	let consoleState = $state(controller.state);
	let copyError = $state('');
	let copied = $state(false);
	let view: HTMLElement | undefined = $state();
	let now = $state(Date.now());

	async function toBottom() {
		await tick();
		if (view) view.scrollTop = view.scrollHeight;
	}

	$effect(() => {
		const pending = data.tools;
		let active = true;
		void pending.then((items) => {
			if (active) controller.setTools(items);
		});
		return () => {
			active = false;
		};
	});

	$effect(() => {
		const reference = data.reference;
		copyError = '';
		void controller.start(reference);
		return () => {
			controller.cancel();
		};
	});

	$effect.pre(() => {
		void consoleState.output;
		if (!view || view.scrollHeight - view.scrollTop - view.clientHeight < 40) {
			toBottom();
		}
	});

	// The elapsed time ticks while the job runs.
	$effect(() => {
		if (consoleState.job?.state !== 'running') return;
		const t = setInterval(() => (now = Date.now()), 1000);
		return () => clearInterval(t);
	});
	const elapsed = $derived.by(() => {
		void now; // re-evaluated every second while the job runs
		return consoleState.job
			? duration(consoleState.job.started_at, consoleState.job.state === 'running' ? null : consoleState.job.finished_at)
			: '';
	});

	const { back, title, upgrade } = $derived(consoleState.presentation);

	async function copy() {
		copyError = '';
		try {
			await navigator.clipboard.writeText(consoleState.output);
			copied = true;
			setTimeout(() => (copied = false), 2000);
		} catch {
			copyError = 'Could not copy. Select the output and copy it manually.';
		}
	}
</script>

<svelte:head><title>{title} · meow</title></svelte:head>

<PageHeader {title} subtitle={consoleState.subtitle}>
	{#if consoleState.scan}<Button variant="outline" href="#scan-report" class="h-9">Scan report</Button>{/if}
	<Button variant="outline" href={back.href} class="h-9 text-[11px] tracking-[0.14em] uppercase"><ArrowLeft />{back.label}</Button>
</PageHeader>

{#if consoleState.outputExpired}
	<Alert.Root class="justify-items-center gap-4 p-8 text-center text-sm">
		<p>Output is no longer available for this job.</p>
		<Button variant="outline" href={back.href} class="h-9 text-[11px] tracking-[0.14em] uppercase">Back to {back.label}</Button>
	</Alert.Root>
{:else}
	<Panel title="Output">
		<div class="grid gap-3">
			<div class="flex flex-wrap items-center justify-between gap-3 text-xs">
				<div class="flex flex-wrap items-center gap-x-4 gap-y-1" aria-live="polite">
					{#if consoleState.job}
						<JobStateBadge state={consoleState.job.state} />
						<span class="text-muted-foreground">{elapsed}</span>
						{#if consoleState.job.state !== 'running' && consoleState.job.exit_code >= 0}<span class="text-muted-foreground">exit code {consoleState.job.exit_code}</span>{/if}
					{:else}
						<Skeleton class="h-5 w-20" />
						<Skeleton class="h-4 w-14" />
					{/if}
				</div>
				<Button variant="outline" size="sm" onclick={copy} disabled={!consoleState.output} class="text-[11px] tracking-[0.14em] uppercase">
					{#if copied}<Check />Copied{:else}<Copy />Copy output{/if}
				</Button>
			</div>

			{#if consoleState.pollError || copyError}<Alert.Root variant="destructive">{consoleState.pollError || copyError}</Alert.Root>{/if}
			{#if consoleState.job?.error_code === 'interrupted'}
				<Alert.Root variant="destructive">The ClamAV job stopped before it could finish.</Alert.Root>
			{/if}
			{#if consoleState.pollResult?.kind === 'timeout'}
				<Alert.Root variant="destructive">{upgrade ? 'The panel stopped following the upgrade after 3 hours. It keeps running on the server.' : 'The job ran longer than 30 minutes and was stopped.'}</Alert.Root>
			{/if}
			{#if upgrade && consoleState.job?.error_code === 'busy'}
				<Alert.Root variant="destructive">An install, <code>meow update</code> or another package upgrade is running, so nothing was upgraded. Try again after it finishes.</Alert.Root>
			{/if}

			<div class="relative border bg-background">
				<!-- A scrollable region must be keyboard-focusable. -->
				<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
				<pre
					bind:this={view}
					tabindex="0"
					aria-label="Job output"
					aria-busy={consoleState.job?.state === 'running'}
					class="h-[55vh] overflow-auto p-3 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-all md:text-xs">{#if consoleState.truncated && consoleState.reference.adapter === 'tools'}<span class="text-muted-foreground">[earlier output was dropped]
</span>{/if}{#if consoleState.output === '' && !consoleState.job}<span class="grid gap-2">{#each ['w-2/3', 'w-4/5', 'w-1/2', 'w-3/4', 'w-5/6'] as w, i (i)}<Skeleton class="h-3.5 {w}" />{/each}</span>{:else if consoleState.output === ''}<span class="text-muted-foreground">{consoleState.job?.state === 'running' ? 'Waiting for output…' : 'The job printed nothing.'}</span>{:else}{consoleState.output}{/if}</pre>
				<Button variant="outline" size="icon-sm" aria-label="Scroll to bottom" onclick={toBottom} class="absolute right-3 bottom-3 bg-card"><ArrowDown /></Button>
			</div>


		</div>
	</Panel>
{/if}

{#if consoleState.scan}
	<div id="scan-report" class="mt-4 scroll-mt-4">
		<Panel title="Scan report">
			{#if consoleState.scan.reports?.length}
				<ClamAVReports reports={consoleState.scan.reports} />
				<p class="mt-2 text-sm text-muted-foreground">ClamAV history keeps the latest 100 site reports for up to 30 days.</p>
			{:else}
				<p class="text-sm text-muted-foreground">
					{consoleState.scan.state === 'running' ? 'Reports will appear here as each site finishes.' : 'No site reports are available for this scan.'}
				</p>
			{/if}
		</Panel>
	</div>
{/if}

{#if consoleState.siteWatcherError}
	<div class="mt-4">
		<RetryMessage message={consoleState.siteWatcherError} retry={controller.retrySiteWatcher} />
	</div>
{/if}

{#if consoleState.site && !consoleState.httpsSetup}
	<Alert.Root role="status" layout="bar" class="mt-4 text-sm">
		<p>{consoleState.site.error || (consoleState.site.state === 'pending' ? 'Waiting for the site to finish installing…' : consoleState.site.site_id ? 'Site is ready.' : 'Site was removed.')}</p>
		{#if consoleState.site.site_id}
			<Button variant="outline" size="sm" href="/sites/{consoleState.site.site_id}">Open site</Button>
		{/if}
	</Alert.Root>
{/if}

{#if consoleState.httpsSetup}
	<Alert.Root role="status" layout="bar" class="mt-4 text-sm">
		<div class="grid gap-1">
			<p>{consoleState.httpsSetup.error || HTTPS_STEP[consoleState.httpsSetup.state] || 'Site installed'}</p>
			{#if consoleState.httpsSetup.www_skipped}<p>{wwwSkippedMessage(consoleState.job?.domain, true)}</p>{/if}
		</div>
		{#if consoleState.httpsSetup.site_id}
			<Button variant="outline" size="sm" href="/sites/{consoleState.httpsSetup.site_id}?tab=network">Open site HTTPS settings</Button>
		{/if}
	</Alert.Root>
{/if}

<SecretDialog bind:secret={() => consoleState.secret, (v) => controller.setSecret(v)} />
