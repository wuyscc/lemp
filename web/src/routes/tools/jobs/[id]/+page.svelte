<script lang="ts">
	import { tick } from 'svelte';
	import { ArrowDown, ArrowLeft, Check, Copy, Download } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import JobStateBadge from '#lib/components/JobStateBadge.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import SecretDialog from '#lib/components/SecretDialog.svelte';
	import { api, ApiError } from '#lib/api/client.js';
	import type { Site } from '#lib/api/sites.js';
	import { duration, toolLabel, type ToolJobStatus } from '#lib/api/tools.js';

	let { data } = $props();

	const MAX_OUTPUT = 512 * 1024;
	const POLL_MS = 1000;
	/** Jobs that create a site with `meow site add`: the panel adopts it afterwards through the import endpoint. */
	const SITE_TOOLS = ['wp_install', 'laravel_new'];

	let job = $state<ToolJobStatus | null>(null);
	let output = $state('');
	let dropped = $state(false);
	let error = $state('');
	let gone = $state(false);
	let secret = $state<{ user: string; password: string; items: { label: string; value: string }[] } | null>(null);
	let copied = $state(false);
	let view: HTMLElement | undefined = $state();
	let now = $state(Date.now());

	let importing = $state(false);
	let imported = $state<Site | null>(null);
	let importError = $state('');

	async function toBottom() {
		await tick();
		if (view) view.scrollTop = view.scrollHeight;
	}

	async function importSite() {
		if (!job?.domain || importing) return;
		importing = true;
		importError = '';
		try {
			imported = (await api<Site[]>('POST', 'sites/import', { domains: [job.domain] }))[0];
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
		let cancelled = false;
		job = null;
		output = '';
		dropped = gone = false;
		error = importError = '';
		imported = null;
		(async () => {
			let offset = 0;
			let sawRunning = false;
			while (!cancelled) {
				try {
					const r = await api<ToolJobStatus>('GET', `tools/jobs/${id}?offset=${offset}`);
					if (cancelled) return;
					error = '';
					const stick = !view || view.scrollHeight - view.scrollTop - view.clientHeight < 40;
					if (r.truncated) dropped = true;
					output = (output + r.output).slice(-MAX_OUTPUT);
					offset = r.next_offset;
					const { secrets, ...info } = r;
					job = info as ToolJobStatus;
					if (stick) toBottom();
					if (r.state === 'running') sawRunning = true;
					else {
						if (secrets?.length) secret = { user: '', password: '', items: secrets };
						if (r.state === 'ok' && sawRunning && r.domain && SITE_TOOLS.includes(r.tool)) importSite();
						return;
					}
				} catch (e) {
					if (cancelled) return;
					if (e instanceof ApiError && e.status === 404) {
						gone = true;
						return;
					}
					error = e instanceof ApiError ? e.message : 'Lost the connection to the panel; retrying.';
				}
				await new Promise((r) => setTimeout(r, POLL_MS));
			}
		})();
		return () => {
			cancelled = true;
		};
	});

	// The elapsed time ticks while the job runs.
	$effect(() => {
		if (job?.state !== 'running') return;
		const t = setInterval(() => (now = Date.now()), 1000);
		return () => clearInterval(t);
	});
	const elapsed = $derived.by(() => {
		void now; // re-evaluated every second while the job runs
		return job ? duration(job.started_at, job.state === 'running' ? null : job.finished_at) : '';
	});

	async function copy() {
		try {
			await navigator.clipboard.writeText(output);
			copied = true;
			setTimeout(() => (copied = false), 2000);
		} catch {
			error = 'Could not copy. Select the output and copy it manually.';
		}
	}
</script>

<svelte:head><title>{job ? toolLabel(data.tools, job.tool) : 'Job'} · Tools · meow</title></svelte:head>

<PageHeader title={job ? toolLabel(data.tools, job.tool) : 'Tool job'} subtitle={job?.domain}>
	<Button variant="outline" href="/tools" class="h-9 text-[11px] tracking-[0.14em] uppercase"><ArrowLeft />Tools</Button>
</PageHeader>

{#if gone}
	<div role="alert" class="border bg-card p-8 text-center text-sm">
		<p>The helper no longer knows this job. Jobs are kept in memory only and are forgotten when the helper restarts.</p>
		<Button variant="outline" href="/tools" class="mt-4 h-9 text-[11px] tracking-[0.14em] uppercase">Back to Tools</Button>
	</div>
{:else}
	<Panel title="Output">
		<div class="grid gap-3">
			<div class="flex flex-wrap items-center justify-between gap-3 text-xs">
				<div class="flex flex-wrap items-center gap-x-4 gap-y-1" aria-live="polite">
					{#if job}
						<JobStateBadge state={job.state} />
						<span class="text-muted-foreground">{elapsed}</span>
						{#if job.state !== 'running'}<span class="text-muted-foreground">exit code {job.exit_code}</span>{/if}
					{:else}
						<span class="text-muted-foreground">Loading…</span>
					{/if}
				</div>
				<Button variant="outline" size="sm" onclick={copy} disabled={!output} class="text-[11px] tracking-[0.14em] uppercase">
					{#if copied}<Check />Copied{:else}<Copy />Copy output{/if}
				</Button>
			</div>

			{#if error}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{error}</p>{/if}
			{#if job?.state === 'timeout'}
				<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">The job ran longer than 30 minutes and was stopped.</p>
			{/if}

			<div class="relative border bg-background">
				<!-- A scrollable region must be keyboard-focusable. -->
				<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
				<pre
					bind:this={view}
					tabindex="0"
					aria-label="Job output"
					aria-busy={job?.state === 'running'}
					class="h-[55vh] overflow-auto p-3 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-all md:text-xs">{#if dropped}<span class="text-muted-foreground">[earlier output was dropped]
</span>{/if}{#if output === ''}<span class="text-muted-foreground">{job?.state === 'running' || !job ? 'Waiting for output…' : 'The job printed nothing.'}</span>{:else}{output}{/if}</pre>
				<Button variant="outline" size="icon-sm" aria-label="Scroll to bottom" onclick={toBottom} class="absolute right-3 bottom-3 bg-card"><ArrowDown /></Button>
			</div>

			{#if job && SITE_TOOLS.includes(job.tool) && job.state === 'ok' && job.domain}
				<div role="status" class="flex flex-wrap items-center justify-between gap-3 border px-3 py-2 text-sm">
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
				</div>
			{/if}
		</div>
	</Panel>
{/if}

<SecretDialog bind:secret />
