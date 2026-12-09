<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { tick } from 'svelte';
	import { ArrowDown, ArrowLeft, Check, Copy, Download } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	import JobStateBadge from '#lib/components/JobStateBadge.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import SecretDialog from '#lib/components/SecretDialog.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { HTTPS_STEP, importSites, pendingHTTPS, type Site } from '#lib/api/sites.js';
	import { duration, getToolHTTPS, toolLabel, type ToolHTTPS } from '#lib/api/tools.js';
	import { createJobPoller } from '#lib/jobs.svelte.js';

	let { data } = $props();

	/** Jobs that create a site with `meow site add`: the panel adopts it afterwards through the import endpoint. */
	const SITE_TOOLS = ['wp_install', 'laravel_new'];

	const poller = createJobPoller();
	const pollError = $derived(poller.result?.kind === 'error' ? poller.result.message : '');
	let sawRunning = $state(false);
	let copyError = $state('');
	let secret = $state<{ user: string; password: string; items: { label: string; value: string }[] } | null>(null);
	let copied = $state(false);
	let view: HTMLElement | undefined = $state();
	let now = $state(Date.now());

	let importing = $state(false);
	let imported = $state<Site | null>(null);
	let importError = $state('');
 let httpsSetup = $state<ToolHTTPS | null>();

	async function toBottom() {
		await tick();
		if (view) view.scrollTop = view.scrollHeight;
	}

	async function importSite() {
		if (!poller.job?.domain || importing) return;
		importing = true;
		importError = '';
		try {
			imported = (await importSites([poller.job.domain]))[0];
		} catch (e) {
			importError = e instanceof ApiError ? e.message : 'Import failed';
		} finally {
			importing = false;
		}
	}

	// Polls with the previous next_offset until the job ends. The final response may carry the
	// credentials the job generated; they are shown once and then dropped.
	$effect(() => {
		const id = data.id;
		sawRunning = false;
		copyError = '';
		importError = '';
		imported = null;
		secret = null;
		let active = true;
		let timer: ReturnType<typeof setTimeout> | undefined;
		httpsSetup = undefined;
		async function refreshHTTPS() {
			try {
				const setup = await getToolHTTPS(id);
				if (!active) return;
				httpsSetup = setup;
				if (setup && pendingHTTPS(setup.state)) timer = setTimeout(refreshHTTPS, 2000);
			} catch {
				if (active) timer = setTimeout(refreshHTTPS, 4000);
			}
		}
		const initialHTTPS = refreshHTTPS();
		void poller.start(id).then(async (result) => {
			await initialHTTPS;
			if (!active || result.kind === 'cancelled') return;
			if (poller.secrets?.length) secret = { user: '', password: '', items: poller.secrets };
			if (result.kind === 'ok' && httpsSetup === null && sawRunning && result.status.domain && SITE_TOOLS.includes(result.status.tool)) {
				void importSite();
			}
		});
		return () => {
			active = false;
			clearTimeout(timer);
			poller.cancel();
		};
	});

	$effect(() => {
		if (poller.job?.state === 'running') sawRunning = true;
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

<svelte:head><title>{poller.job ? toolLabel(data.tools, poller.job.tool) : 'Job'} · Tools · meow</title></svelte:head>

<PageHeader title={poller.job ? toolLabel(data.tools, poller.job.tool) : 'Tool job'} subtitle={poller.job?.domain}>
	<Button variant="outline" href="/tools" class="h-9 text-[11px] tracking-[0.14em] uppercase"><ArrowLeft />Tools</Button>
</PageHeader>

{#if poller.result?.kind === 'gone'}
	<Alert.Root class="justify-items-center gap-4 p-8 text-center text-sm">
		<p>Installer output is no longer available for this job.</p>
		<Button variant="outline" href="/tools" class="h-9 text-[11px] tracking-[0.14em] uppercase">Back to Tools</Button>
	</Alert.Root>
{:else}
	<Panel title="Output">
		<div class="grid gap-3">
			<div class="flex flex-wrap items-center justify-between gap-3 text-xs">
				<div class="flex flex-wrap items-center gap-x-4 gap-y-1" aria-live="polite">
					{#if poller.job}
						<JobStateBadge state={poller.job.state} />
						<span class="text-muted-foreground">{elapsed}</span>
						{#if poller.job.state !== 'running'}<span class="text-muted-foreground">exit code {poller.job.exit_code}</span>{/if}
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
			{#if poller.result?.kind === 'timeout'}
				<Alert.Root variant="destructive">The job ran longer than 30 minutes and was stopped.</Alert.Root>
			{/if}

			<div class="relative border bg-background">
				<!-- A scrollable region must be keyboard-focusable. -->
				<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
				<pre
					bind:this={view}
					tabindex="0"
					aria-label="Job output"
					aria-busy={poller.job?.state === 'running'}
					class="h-[55vh] overflow-auto p-3 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-all md:text-xs">{#if poller.truncated}<span class="text-muted-foreground">[earlier output was dropped]
</span>{/if}{#if poller.output === '' && !poller.job}<span class="grid gap-2">{#each ['w-2/3', 'w-4/5', 'w-1/2', 'w-3/4', 'w-5/6'] as w, i (i)}<Skeleton class="h-3.5 {w}" />{/each}</span>{:else if poller.output === ''}<span class="text-muted-foreground">{poller.job?.state === 'running' ? 'Waiting for output…' : 'The job printed nothing.'}</span>{:else}{poller.output}{/if}</pre>
				<Button variant="outline" size="icon-sm" aria-label="Scroll to bottom" onclick={toBottom} class="absolute right-3 bottom-3 bg-card"><ArrowDown /></Button>
			</div>

			{#if (!httpsSetup || httpsSetup.state === 'failed' && !httpsSetup.site_id) && poller.job && SITE_TOOLS.includes(poller.job.tool) && poller.job.state === 'ok' && poller.job.domain}
				<Alert.Root role="status" layout="bar" class="text-sm">
					{#if imported}
						<p>{imported.domain} is in the panel.</p>
						<Button variant="outline" href="/sites/{imported.id}" class="h-9 text-[11px] tracking-[0.14em] uppercase">Open site</Button>
					{:else}
						<p>
							{importing ? 'Adding the new site to the panel…' : 'The installer created this site. Import it to manage it here.'}
							{#if importError}<span class="text-destructive"> {importError}</span>{/if}
						</p>
						<Button variant="outline" disabled={importing} onclick={importSite} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Download />Import into panel</Button>
					{/if}
				</Alert.Root>
			{/if}
		</div>
	</Panel>
{/if}

{#if httpsSetup}
	<Alert.Root role="status" layout="bar" class="mt-4 text-sm">
		<p>{httpsSetup.error || HTTPS_STEP[httpsSetup.state] || 'Site installed'}</p>
		{#if httpsSetup.site_id}
			<Button variant="outline" size="sm" href="/sites/{httpsSetup.site_id}?tab=network">Open site HTTPS settings</Button>
		{/if}
	</Alert.Root>
{/if}

<SecretDialog bind:secret />
