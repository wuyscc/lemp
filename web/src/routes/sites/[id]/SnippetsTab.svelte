<script lang="ts">
	import { onMount } from 'svelte';
	import { Eye, Power, PowerOff, RotateCcw, Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	import Chip from '#lib/components/Chip.svelte';
	import SnippetVarsForm from '#lib/components/SnippetVarsForm.svelte';
	import { requestError } from '#lib/errors.js';
	import {
		applySiteSnippet,
		getSiteSnippets,
		initialValues,
		previewSiteSnippet,
		removeSiteSnippet,
		resetSiteVhost,
		type SiteSnippetInfo,
		type SiteSnippets,
		type SnippetPreview
	} from '#lib/api/nginx.js';
	import { checkSnippetVars } from '#lib/schemas/nginx.js';
	import type { Site } from '#lib/api/sites.js';

	let { site }: { site: Site } = $props();

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const alert = 'border border-destructive px-3 py-2 text-xs text-destructive';

	let data = $state<SiteSnippets | null>(null);
	let loadError = $state('');
	let notice = $state('');
	let busy = $state(false);

	let openName = $state('');
	let values = $state<Record<string, string>>({});
	let errors = $state<Record<string, string>>({});
	let actionError = $state('');
	let preview = $state<SnippetPreview | null>(null);
	let resetAsk = $state(false);
	const warning = $derived(data?.warning ?? '');

	async function load() {
		try {
			data = await getSiteSnippets(site.id);
			loadError = '';
		} catch (e) {
			loadError = requestError(e);
		}
	}
	onMount(load);

	function toggleOpen(s: SiteSnippetInfo) {
		if (openName === s.name) {
			openName = '';
			return;
		}
		openName = s.name;
		values = initialValues(s.vars, s.values);
		errors = {};
		actionError = notice = '';
		preview = null;
	}

	/** Only values the user filled in are sent; the helper fills defaults and returns the resolved set. */
	function body(s: SiteSnippetInfo, extra: object = {}) {
		return { vars: Object.fromEntries(Object.entries(values).filter(([, v]) => v !== '')), ...extra };
	}
	function check(s: SiteSnippetInfo): boolean {
		errors = checkSnippetVars(s.vars, values);
		return Object.keys(errors).length === 0;
	}
	async function run(fn: () => Promise<void>) {
		busy = true;
		actionError = notice = '';
		try {
			await fn();
		} catch (e) {
			actionError = requestError(e);
		} finally {
			busy = false;
		}
	}

	const runPreview = (s: SiteSnippetInfo) =>
		check(s) &&
		run(async () => {
			preview = await previewSiteSnippet(site.id, s.name, body(s));
		});

	const enable = (s: SiteSnippetInfo) =>
		check(s) &&
		run(async () => {
			const r = await applySiteSnippet(site.id, s.name, body(s));
			preview = null;
			notice = s.enabled ? `${s.title} updated.` : `${s.title} enabled.`;
			if (!r.vhost_rendered && r.warning) notice += ' The nginx config was not re-rendered; see the warning above.';
			await load();
			const fresh = data?.snippets.find((x) => x.name === s.name);
			if (fresh) values = initialValues(fresh.vars, fresh.values);
		});

	const disable = (s: SiteSnippetInfo) =>
		run(async () => {
			await removeSiteSnippet(site.id, s.name);
			preview = null;
			notice = `${s.title} disabled.`;
			openName = '';
			await load();
		});

	async function resetVhost() {
		resetAsk = false;
		await run(async () => {
			await resetSiteVhost(site.id);
			notice = "The site's nginx config was reset to the template.";
			await load();
		});
	}
</script>

{#if loadError}<p role="alert" class="{alert} mb-4">{loadError}</p>{/if}

{#if warning}
	<div role="alert" class="mb-4 grid gap-2 border border-primary px-3 py-2 text-xs">
		<p>{data?.warning_message}</p>
		{#if warning === 'vhost_user_edited'}
			<div class="flex flex-wrap items-center gap-2">
				{#if resetAsk}
					<span>This discards your hand edits to the site's nginx config.</span>
					<Button variant="outline" size="sm" disabled={busy} onclick={resetVhost} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><RotateCcw />Discard edits and reset</Button>
					<Button variant="outline" size="sm" onclick={() => (resetAsk = false)} class={btn}>Cancel</Button>
				{:else}
					<Button variant="outline" size="sm" disabled={busy} onclick={() => (resetAsk = true)} class={btn}><RotateCcw />Reset to template</Button>
					<a href="/nginx" class="text-primary hover:underline">Open in the nginx editor</a>
				{/if}
			</div>
		{/if}
	</div>
{/if}

{#if data}
	<ul class="grid gap-px border bg-border" aria-label="Snippets">
		{#each data.snippets as s (s.name)}
			{@const id = `sn-${s.name}`}
			<li class="bg-card">
				<div class="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
					<div class="min-w-0">
						<p class="flex items-center gap-2 text-sm font-medium">{s.title}{#if s.enabled}<Chip>Enabled</Chip>{/if}</p>
						<p class="text-xs text-muted-foreground">{s.description}</p>
						{#if s.drift}<p role="alert" class="mt-1 text-xs text-destructive">{s.drift_message}</p>{/if}
					</div>
					<Button variant="outline" size="sm" aria-expanded={openName === s.name} aria-controls="{id}-body" onclick={() => toggleOpen(s)} class={btn}>
						{openName === s.name ? 'Close' : s.enabled ? 'Settings' : 'Set up'}
					</Button>
				</div>
				{#if openName === s.name}
					<div id="{id}-body" class="grid gap-4 border-t px-4 py-4">
						<SnippetVarsForm vars={s.vars} bind:values {errors} prefix={id} />
						{#if actionError}
							<div role="alert" class={alert}><pre class="font-mono text-xs break-words whitespace-pre-wrap">{actionError}</pre></div>
						{/if}
						{#if preview}
							{#each preview.files as f (f.name)}
								<div class="grid gap-1">
									<span class="font-mono text-xs text-muted-foreground">{f.name}</span>
									<pre class="max-h-56 overflow-auto border bg-muted/30 p-3 font-mono text-xs">{f.content}</pre>
								</div>
							{/each}
							<p role="status" class="text-xs text-ok">nginx accepts this config{preview.output ? `: ${preview.output}` : '.'}</p>
						{/if}
						<div class="flex flex-wrap gap-2">
							<Button variant="outline" disabled={busy} onclick={() => runPreview(s)} class={btn}><Eye />Preview and test</Button>
							<Button disabled={busy} onclick={() => enable(s)} class={btn}>{#if s.enabled}<Save />Save settings{:else}<Power />Enable{/if}</Button>
							{#if s.enabled || s.drift === 'file_without_row'}
								<Button variant="outline" disabled={busy} onclick={() => disable(s)} class={btn}><PowerOff />Disable</Button>
							{/if}
						</div>
					</div>
				{/if}
			</li>
		{/each}
	</ul>
{:else if !loadError}
	<ul class="grid gap-px border bg-border" aria-busy="true" aria-label="Loading snippets">
		{#each [0, 1, 2, 3] as i (i)}
			<li class="flex items-center justify-between gap-3 bg-card px-4 py-3">
				<div class="grid gap-1.5">
					<Skeleton class="h-4 w-36" />
					<Skeleton class="h-3 w-64" />
				</div>
				<Skeleton class="h-8 w-20 shrink-0" />
			</li>
		{/each}
	</ul>
{/if}

<p role="status" class="pt-3 text-xs text-ok">{notice}</p>
