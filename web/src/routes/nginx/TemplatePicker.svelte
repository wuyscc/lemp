<script lang="ts">
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { Eye, TextCursorInput } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import Panel from '#lib/components/Panel.svelte';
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

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const alert = 'border border-destructive px-3 py-2 text-xs text-destructive';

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

<Panel title="Insert a template">
	<div class="grid gap-4">
		<div class="grid gap-4 sm:grid-cols-2">
			<Field id="ng-tpl" label="Template" hint={picked?.description}>
				<NativeSelect id="ng-tpl" class={sel} value={pickName} onchange={(e) => pickSnippet(e.currentTarget.value)}>
					<option value="">Choose…</option>
					{#each catalogue as s (s.name)}<option value={s.name}>{s.title}</option>{/each}
				</NativeSelect>
			</Field>
			<Field id="ng-dom" label="Render for site" hint="Names the snippet's files and zones; nothing is written.">
				<NativeSelect id="ng-dom" class={sel} bind:value={pickDomain}>
					{#each sites as s (s.id)}<option value={s.domain}>{s.domain}</option>{/each}
					{#if sites.length === 0}<option value="example.com">example.com</option>{/if}
				</NativeSelect>
			</Field>
		</div>
		{#if picked}
			<SnippetVarsForm vars={picked.vars} bind:values={pickValues} errors={pickErrors} prefix="ng-v" />
			{#if pickError}
				<div role="alert" class={alert}><pre class="font-mono text-xs break-words whitespace-pre-wrap">{pickError}</pre></div>
			{/if}
			<div><Button variant="outline" disabled={previewing} onclick={runPreview} class={btn}><Eye />{previewing ? 'Rendering…' : 'Preview'}</Button></div>
		{/if}
		{#if preview}
			{#each preview.files as f (f.name)}
				<div class="grid gap-2">
					<div class="flex flex-wrap items-center justify-between gap-2">
						<span class="font-mono text-xs text-muted-foreground">{f.name}</span>
						<Button size="sm" variant="outline" disabled={!hasCurrent} onclick={() => oninsert(f.content)} class={btn}><TextCursorInput />Insert in editor</Button>
					</div>
					<pre class="max-h-56 overflow-auto border bg-muted/30 p-3 font-mono text-xs">{f.content}</pre>
				</div>
			{/each}
			<p role="status" class="text-xs text-ok">nginx accepts this snippet{preview.output ? `: ${preview.output}` : '.'}</p>
			{#if !hasCurrent}<p class="text-xs text-muted-foreground">Open or create a file to insert into.</p>{/if}
		{/if}
	</div>
</Panel>
