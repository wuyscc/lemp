<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { FlaskConical, Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import FilesPanel from './FilesPanel.svelte';
	import TemplatePicker from './TemplatePicker.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { requestError } from '#lib/errors.js';
	import { fmtSize } from '#lib/api/files.js';
	import {
		getNginxFileContent,
		listNginxFiles,
		saveNginxFileContent,
		STATE_LABEL,
		testNginxFile,
		type NginxFile
	} from '#lib/api/nginx.js';
	import { MAX_NGINX_BYTES, nginxContentSchema } from '#lib/schemas/nginx.js';

	let { data } = $props();

	const btn = 'text-[11px] tracking-[0.14em] uppercase';

	// svelte-ignore state_referenced_locally
	let files = $state<NginxFile[]>(data.files);
	let listError = $state('');

	async function reload() {
		try {
			files = await listNginxFiles();
			listError = '';
		} catch (e) {
			listError = requestError(e);
		}
	}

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
			const f = await getNginxFileContent(name);
			current = { name, original: f.content, state: f.state, isNew: false };
			text = f.content;
			resetResults();
		} catch (e) {
			listError = e instanceof ApiError && e.code === 'not_text' ? `${name} is not a text file.` : requestError(e);
		} finally {
			loadingFile = false;
		}
	}

	function create(name: string): boolean {
		if (!guard(name)) return false;
		current = { name, original: '', state: '', isNew: true };
		text = '';
		resetResults();
		return true;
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
			const r = await testNginxFile(current.name, content);
			tested = content;
			testOutput = r.output;
		} catch (e) {
			tested = null;
			testError = requestError(e);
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
			const r = await saveNginxFileContent(current.name, content);
			// The helper may mark a panel-rendered file as user-edited (it adds a header line).
			current = { name: current.name, original: r.content, state: r.state, isNew: false };
			text = r.content;
			tested = r.content;
			notice = `Saved ${current.name}; nginx was reloaded.`;
			await reload();
		} catch (e) {
			saveError = requestError(e);
			tested = null;
		} finally {
			saving = false;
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

<svelte:head><title>Nginx · meow</title></svelte:head>

<PageHeader title="Nginx" subtitle="Edit site and snippet configs. Every change is tested in a copy first; nginx's own errors are shown here." />

{#if data.error}
	<HelperUnavailable />
{:else}
	<div class="grid gap-4 lg:grid-cols-[18rem_1fr]">
		<FilesPanel {files} currentName={current?.name ?? null} {listError} {discardFor} onopen={open} oncreate={create} />

		<div class="grid min-w-0 gap-4">
			<Panel title={current ? current.name : 'Editor'}>
				{#if !current}
					{#if loadingFile}
						<div class="grid gap-3" aria-busy="true" aria-label="Loading file">
							<Skeleton class="h-5 w-24" />
							<Skeleton class="h-[50vh] w-full" />
						</div>
					{:else}
						<p class="text-sm text-muted-foreground">Pick a file from the list, or create one.</p>
					{/if}
				{:else}
					<div class="grid gap-3">
						{#if current.state}<div><Chip>{STATE_LABEL[current.state] ?? current.state}</Chip></div>{/if}
						{#if current.state === 'managed'}
							<Alert.Root role="status" variant="notice">
								The panel renders this file from the site's settings. Saving your edit marks it as edited by hand: later site saves leave it alone, and new snippets are not added to it. You can reset it to the template on the site's Snippets tab.
							</Alert.Root>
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
						{#if tooBig}<Alert.Root variant="destructive">The file is over {fmtSize(MAX_NGINX_BYTES)}.</Alert.Root>{/if}
						{#if testError}
							<Alert.Root variant="destructive" class="gap-1">
								<Alert.Title>nginx rejected this config</Alert.Title>
								<pre class="font-mono text-xs break-words whitespace-pre-wrap">{testError}</pre>
							</Alert.Root>
						{/if}
						{#if saveError}
							<Alert.Root variant="destructive"><pre class="font-mono text-xs break-words whitespace-pre-wrap">{saveError}</pre></Alert.Root>
						{/if}
						{#if passed && !notice}
							<p role="status" class="text-xs wrap-anywhere text-ok">Test passed{testOutput ? ': ' : '.'}<span class="font-mono">{testOutput}</span> Save to apply it.</p>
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

			<TemplatePicker catalogue={data.catalogue} sites={data.sites} hasCurrent={current !== null} oninsert={insert} />
		</div>
	</div>
{/if}
