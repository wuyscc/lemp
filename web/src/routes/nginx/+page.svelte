<script lang="ts">
	import { FilePlus, FlaskConical, Save, FileText, Eye, TextCursorInput } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import Field from '#lib/components/Field.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import SnippetVarsForm from '#lib/components/SnippetVarsForm.svelte';
	import { api, ApiError } from '#lib/api.js';
	import { requestError } from '#lib/databases.js';
	import { fmtSize } from '#lib/files.js';
	import { initialValues, STATE_LABEL, type NginxFile, type NginxFileContent, type SnippetPreview } from '#lib/nginx.js';
	import { checkSnippetVars, MAX_NGINX_BYTES, newNginxFileSchema, nginxContentSchema } from '#lib/schemas/nginx.js';

	let { data } = $props();

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const alert = 'border border-destructive px-3 py-2 text-xs text-destructive';

	// svelte-ignore state_referenced_locally
	let files = $state<NginxFile[]>(data.files);
	let listError = $state('');

	async function reload() {
		try {
			files = await api<NginxFile[]>('GET', 'nginx/files');
			listError = '';
		} catch (e) {
			listError = requestError(e);
		}
	}

	// --- editor ---
	let current = $state<{ name: string; original: string; state: NginxFile['state']; isNew: boolean } | null>(null);
	let text = $state('');
	let area = $state<HTMLTextAreaElement | null>(null);
	/** The content that passed the last test; Save is enabled only while the editor still holds it. */
	let tested = $state<string | null>(null);
	let testError = $state('');
	let testOutput = $state('');
	let saveError = $state('');
	let notice = $state('');
	let testing = $state(false);
	let saving = $state(false);
	let loadingFile = $state(false);
	let discardFor = $state<string | null>(null); // the file the user tried to switch to with unsaved changes
	const dirty = $derived(current !== null && text !== current.original);
	const passed = $derived(current !== null && tested !== null && tested === text);
	const tooBig = $derived(!nginxContentSchema.safeParse(text).success);

	function resetResults() {
		tested = null;
		testError = testOutput = saveError = notice = '';
		discardFor = null;
	}

	/** The first switch with unsaved changes only warns; choosing again discards them. */
	function guard(target: string): boolean {
		if (dirty && discardFor !== target) {
			discardFor = target;
			return false;
		}
		return true;
	}

	async function open(name: string) {
		if (current?.name === name || !guard(name)) return;
		loadingFile = true;
		try {
			const f = await api<NginxFileContent>('GET', `nginx/files/content?name=${encodeURIComponent(name)}`);
			current = { name, original: f.content, state: f.state, isNew: false };
			text = f.content;
			resetResults();
		} catch (e) {
			listError = e instanceof ApiError && e.code === 'not_text' ? `${name} is not a text file.` : requestError(e);
		} finally {
			loadingFile = false;
		}
	}

	let newName = $state('');
	let newError = $state('');
	function createFile(e: Event) {
		e.preventDefault();
		const r = newNginxFileSchema.safeParse({ name: newName.trim() });
		if (!r.success) {
			newError = r.error.issues[0].message;
			return;
		}
		const name = r.data.name;
		if (files.some((f) => f.name === name)) {
			newError = 'a file with this name exists; open it from the list';
			return;
		}
		if (!guard(name)) return;
		current = { name, original: '', state: '', isNew: true };
		text = '';
		newName = newError = '';
		resetResults();
	}

	function onedit() {
		// Any edit invalidates a passed test.
		tested = null;
		testOutput = saveError = notice = '';
		discardFor = null;
	}

	async function runTest() {
		if (!current) return;
		testing = true;
		testError = testOutput = saveError = notice = '';
		const content = text;
		try {
			const r = await api<{ ok: boolean; output: string }>('POST', 'nginx/files/test', { name: current.name, content });
			tested = content;
			testOutput = r.output;
		} catch (e) {
			tested = null;
			testError = e instanceof ApiError ? e.message : requestError(e);
		} finally {
			testing = false;
		}
	}

	async function save() {
		if (!current || !passed) return;
		saving = true;
		saveError = notice = '';
		const content = text;
		try {
			const r = await api<NginxFileContent>('PUT', 'nginx/files/content', { name: current.name, content });
			// The helper may mark a panel-rendered file as user-edited (it adds a header line).
			current = { name: current.name, original: r.content, state: r.state, isNew: false };
			text = r.content;
			tested = r.content;
			notice = `Saved ${current.name}; nginx was reloaded.`;
			await reload();
		} catch (e) {
			saveError = e instanceof ApiError ? e.message : requestError(e);
			tested = null;
		} finally {
			saving = false;
		}
	}

	// --- template picker ---
	const catalogue = $derived(data.catalogue);
	let pickName = $state('');
	let pickDomain = $state('');
	let pickValues = $state<Record<string, string>>({});
	let pickErrors = $state<Record<string, string>>({});
	let pickError = $state('');
	let preview = $state<SnippetPreview | null>(null);
	let previewing = $state(false);
	const picked = $derived(catalogue.find((s) => s.name === pickName));
	// svelte-ignore state_referenced_locally
	pickDomain = data.sites[0]?.domain ?? 'example.com';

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
			preview = await api<SnippetPreview>('POST', 'nginx/snippets/preview', { domain: pickDomain, name: picked.name, vars });
		} catch (e) {
			preview = null;
			pickError = e instanceof ApiError ? e.message : requestError(e);
		} finally {
			previewing = false;
		}
	}

	/** Inserts at the cursor (or the end when the editor was never focused). */
	function insert(snippet: string) {
		if (!current) return;
		const at = area?.selectionStart ?? text.length;
		const to = area?.selectionEnd ?? at;
		const pre = text.slice(0, at);
		text = pre + (pre === '' || pre.endsWith('\n') ? '' : '\n') + snippet + text.slice(to);
		onedit();
	}

	$effect(() => {
		if (!dirty) return;
		const warn = (e: BeforeUnloadEvent) => e.preventDefault();
		window.addEventListener('beforeunload', warn);
		return () => window.removeEventListener('beforeunload', warn);
	});
</script>

<svelte:head><title>Nginx · meow-lemp</title></svelte:head>

<PageHeader title="Nginx" subtitle="Edit site and snippet configs. Every change is tested in a copy first; nginx's own errors are shown here." />

{#if data.error}
	<HelperUnavailable />
{:else}
	<div class="grid gap-4 lg:grid-cols-[18rem_1fr]">
		<Panel title="Files" count={files.length}>
			<div class="grid gap-3">
				{#if listError}<p role="alert" class={alert}>{listError}</p>{/if}
				{#if files.length === 0}
					<p class="text-xs text-muted-foreground">No editable nginx files yet.</p>
				{:else}
					<ul class="grid gap-px border bg-border" aria-label="nginx files">
						{#each files as f (f.name)}
							<li class="bg-card">
								<button
									type="button"
									onclick={() => open(f.name)}
									aria-current={current?.name === f.name ? 'true' : undefined}
									class="flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-xs hover:bg-accent aria-[current=true]:bg-accent"
								>
									<span class="flex min-w-0 items-center gap-2"><FileText class="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" /><span class="truncate font-mono">{f.name}</span></span>
									<span class="shrink-0 text-muted-foreground">{fmtSize(f.size)}</span>
								</button>
								{#if f.state}<p class="px-3 pb-2 text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{STATE_LABEL[f.state] ?? f.state}</p>{/if}
							</li>
						{/each}
					</ul>
				{/if}
				{#if discardFor}<p role="alert" class={alert}>You have unsaved changes. Choose again to discard them.</p>{/if}
				<form onsubmit={createFile} class="grid gap-2 border-t pt-3" novalidate>
					<Field id="ng-new" label="New file" error={newError} hint="NAME.conf or snippets/NAME.conf">
						<Input id="ng-new" bind:value={newName} placeholder="snippets/extra.conf" autocomplete="off" spellcheck="false" class="font-mono text-xs" aria-invalid={!!newError} />
					</Field>
					<div><Button type="submit" variant="outline" class={btn}><FilePlus />Create</Button></div>
				</form>
			</div>
		</Panel>

		<div class="grid min-w-0 gap-4">
			<Panel title={current ? current.name : 'Editor'}>
				{#if !current}
					<p class="text-sm text-muted-foreground">{loadingFile ? 'Loading…' : 'Pick a file from the list, or create one.'}</p>
				{:else}
					<div class="grid gap-3">
						{#if current.state}<div><Chip>{STATE_LABEL[current.state] ?? current.state}</Chip></div>{/if}
						{#if current.state === 'managed'}
							<p role="status" class="border border-primary px-3 py-2 text-xs">
								The panel renders this file from the site's settings. Saving your edit marks it as edited by hand: later site saves leave it alone, and new snippets are not added to it. You can reset it to the template on the site's Snippets tab.
							</p>
						{/if}
						<label for="ng-editor" class="sr-only">Contents of {current.name}</label>
						<Textarea
							id="ng-editor"
							bind:ref={area}
							bind:value={text}
							oninput={onedit}
							spellcheck="false"
							autocomplete="off"
							wrap="off"
							class="field-sizing-fixed h-[50vh] resize-none font-mono text-xs"
						/>
						{#if tooBig}<p role="alert" class={alert}>The file is over {fmtSize(MAX_NGINX_BYTES)}.</p>{/if}
						{#if testError}
							<div role="alert" class={alert}>
								<p class="pb-1 font-medium">nginx rejected this config</p>
								<pre class="font-mono text-xs break-words whitespace-pre-wrap">{testError}</pre>
							</div>
						{/if}
						{#if saveError}
							<div role="alert" class={alert}><pre class="font-mono text-xs break-words whitespace-pre-wrap">{saveError}</pre></div>
						{/if}
						{#if passed && !notice}
							<p role="status" class="text-xs text-ok">Test passed{testOutput ? ': ' : '.'}<span class="font-mono">{testOutput}</span> Save to apply it.</p>
						{/if}
						{#if notice}<p role="status" class="text-xs text-ok">{notice}</p>{/if}
						<div class="flex flex-wrap items-center justify-between gap-2">
							<span class="text-xs text-muted-foreground">{dirty ? 'Unsaved changes' : current.isNew ? 'New file, not saved yet' : 'No changes'}</span>
							<span class="flex gap-2">
								<Button variant="outline" disabled={testing || tooBig} onclick={runTest} class={btn}><FlaskConical />{testing ? 'Testing…' : 'Test'}</Button>
								<Button disabled={saving || !passed || (!dirty && !current.isNew)} onclick={save} class={btn}><Save />{saving ? 'Saving…' : 'Save'}</Button>
							</span>
						</div>
						{#if !passed && (dirty || current.isNew)}<p class="text-xs text-muted-foreground">Run the test first: Save unlocks when nginx accepts this exact content.</p>{/if}
					</div>
				{/if}
			</Panel>

			<Panel title="Insert a template">
				<div class="grid gap-4">
					<div class="grid gap-4 sm:grid-cols-2">
						<Field id="ng-tpl" label="Template" hint={picked?.description}>
							<select id="ng-tpl" class={sel} value={pickName} onchange={(e) => pickSnippet(e.currentTarget.value)}>
								<option value="">Choose…</option>
								{#each catalogue as s (s.name)}<option value={s.name}>{s.title}</option>{/each}
							</select>
						</Field>
						<Field id="ng-dom" label="Render for site" hint="Names the snippet's files and zones; nothing is written.">
							<select id="ng-dom" class={sel} bind:value={pickDomain}>
								{#each data.sites as s (s.id)}<option value={s.domain}>{s.domain}</option>{/each}
								{#if data.sites.length === 0}<option value="example.com">example.com</option>{/if}
							</select>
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
									<Button size="sm" variant="outline" disabled={!current} onclick={() => insert(f.content)} class={btn}><TextCursorInput />Insert in editor</Button>
								</div>
								<pre class="max-h-56 overflow-auto border bg-muted/30 p-3 font-mono text-xs">{f.content}</pre>
							</div>
						{/each}
						<p role="status" class="text-xs text-ok">nginx accepts this snippet{preview.output ? `: ${preview.output}` : '.'}</p>
						{#if !current}<p class="text-xs text-muted-foreground">Open or create a file to insert into.</p>{/if}
					{/if}
				</div>
			</Panel>
		</div>
	</div>
{/if}
