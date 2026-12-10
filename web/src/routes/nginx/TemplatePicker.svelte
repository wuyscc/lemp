<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { onMount } from 'svelte';
	import { ChevronDown, Eye, TextCursorInput } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import Field from '#lib/components/Field.svelte';
	import SnippetVarsForm from '#lib/components/SnippetVarsForm.svelte';
	import { requestError } from '#lib/errors.js';
	import { initialValues, previewSnippet, type SnippetInfo, type SnippetPreview } from '#lib/api/nginx.js';
	import type { Site } from '#lib/api/sites.js';
	import { checkSnippetVars } from '#lib/schemas/nginx.js';

	let {
		catalogue,
		sites,
		hasCurrent,
		oninsert
	}: {
		catalogue: SnippetInfo[];
		sites: Site[];
		hasCurrent: boolean;
		oninsert: (snippet: string) => void;
	} = $props();

	const btn = 'text-xs';
	let expanded = $state(false);
	onMount(() => {
		const wide = matchMedia('(min-width: 96rem)');
		const sync = () => (expanded = wide.matches);
		sync();
		wide.addEventListener('change', sync);
		return () => wide.removeEventListener('change', sync);
	});

	let pickName = $state('');
	// svelte-ignore state_referenced_locally
	let pickDomain = $state(sites[0]?.domain ?? 'example.com');
	let pickValues = $state<Record<string, string>>({});
	let pickErrors = $state<Record<string, string>>({});
	let pickError = $state('');
	let preview = $state<SnippetPreview | null>(null);
	let previewing = $state(false);
	const picked = $derived(catalogue.find((s) => s.name === pickName));

	function pickSnippet(name: string) {
		pickName = name;
		preview = null;
		pickError = '';
		pickErrors = {};
		const s = catalogue.find((x) => x.name === name);
		pickValues = s ? initialValues(s.vars) : {};
	}

	async function runPreview() {
		if (!picked) return;
		pickError = '';
		pickErrors = checkSnippetVars(picked.vars, pickValues);
		if (Object.keys(pickErrors).length) return;
		previewing = true;
		try {
			const vars = Object.fromEntries(Object.entries(pickValues).filter(([, v]) => v !== ''));
			preview = await previewSnippet({ domain: pickDomain, name: picked.name, vars });
		} catch (e) {
			preview = null;
			pickError = requestError(e);
		} finally {
			previewing = false;
		}
	}
</script>

<details bind:open={expanded} class="group/templates border bg-card">
	<summary class="flex cursor-pointer list-none items-center justify-between gap-2 px-4 py-3 text-sm font-semibold hover:bg-accent focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
		Insert a template
		<ChevronDown class="size-4 text-muted-foreground group-open/templates:rotate-180" aria-hidden="true" />
	</summary>
	<div class="grid gap-4 border-t p-4">
		<div class="grid gap-4 sm:grid-cols-2 2xl:grid-cols-1">
			<Field id="ng-tpl" label="Template" hint={picked?.description}>
				<NativeSelect id="ng-tpl" class="w-full" value={pickName} onchange={(e) => pickSnippet(e.currentTarget.value)}>
					<option value="">Choose…</option>
					{#each catalogue as s (s.name)}<option value={s.name}>{s.title}</option>{/each}
				</NativeSelect>
			</Field>
			<Field id="ng-dom" label="Render for site" hint="The site name is used in the preview.">
				<NativeSelect id="ng-dom" class="w-full" bind:value={pickDomain}>
					{#each sites as s (s.id)}<option value={s.domain}>{s.domain}</option>{/each}
					{#if sites.length === 0}<option value="example.com">example.com</option>{/if}
				</NativeSelect>
			</Field>
		</div>
		{#if picked}
			<SnippetVarsForm vars={picked.vars} bind:values={pickValues} errors={pickErrors} prefix="ng-v" />
			{#if pickError}
				<Alert.Root variant="destructive"><pre class="font-mono text-xs break-words whitespace-pre-wrap">{pickError}</pre></Alert.Root>
			{/if}
			<div><Button variant="outline" disabled={previewing} onclick={runPreview} class={btn}><Eye />{previewing ? 'Rendering…' : 'Preview'}</Button></div>
		{/if}
		{#if preview}
			{#each preview.files as f (f.name)}
				<div class="grid min-w-0 gap-2">
					<div class="flex flex-wrap items-center justify-between gap-2">
						<span class="wrap-anywhere font-mono text-xs text-muted-foreground">{f.name}</span>
						<Button size="sm" variant="outline" disabled={!hasCurrent} onclick={() => oninsert(f.content)} class={btn}><TextCursorInput />Insert in editor</Button>
					</div>
					<pre class="max-h-56 overflow-auto border bg-muted/30 p-3 font-mono text-xs">{f.content}</pre>
				</div>
			{/each}
			<p role="status" class="text-xs text-ok">nginx accepts this snippet{preview.output ? `: ${preview.output}` : '.'}</p>
			{#if !hasCurrent}<p class="text-xs text-muted-foreground">Open or create a file to insert into.</p>{/if}
		{/if}
	</div>
</details>
