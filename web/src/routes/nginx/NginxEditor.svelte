<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { FilePlus, FileText, FlaskConical, LayoutTemplate, Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { beforeNavigate } from '$app/navigation';
	import { onDestroy } from 'svelte';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import Kbd from '#lib/components/Kbd.svelte';
	import { isNginxDirty, isSaveShortcut } from '#lib/nginx-files.js';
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

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();

	const btn = 'text-xs';

	let files = $derived<NginxFile[]>(data.files);
	let listError = $state('');
	let listRequest = 0;

	async function reload() {
		const request = ++listRequest;
		listError = '';
		try {
			const result = await listNginxFiles();
			if (request === listRequest) files = result;
		} catch (e) {
			if (request === listRequest) listError = requestError(e);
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
	let pendingFile = $state<string | null>(null);
	let fileError = $state('');
	let fileRequest = 0;
	const dirty = $derived(isNginxDirty(current, text));
	let creating = $state(false);
	let templatesOpen = $state(false);
	const passed = $derived(current !== null && tested !== null && tested === text);
	const tooBig = $derived(!nginxContentSchema.safeParse(text).success);

	function resetResults() {
		tested = null;
		testError = testOutput = saveError = notice = '';
	}

	const confirmDiscard = () => window.confirm('Discard unsaved Nginx changes?');
	beforeNavigate((navigation) => {
		if (dirty && (navigation.willUnload || !confirmDiscard())) navigation.cancel();
	});
	onDestroy(() => { ++fileRequest; ++listRequest; });

	function select(): boolean {
		if (saving || (dirty && !confirmDiscard())) return false;
		current = null;
		text = '';
		testing = false;
		fileError = '';
		resetResults();
		return true;
	}

	async function open(name: string) {
		if (current?.name === name || !select()) return;
		const request = ++fileRequest;
		pendingFile = name;
		try {
			const f = await getNginxFileContent(name);
			if (request !== fileRequest) return;
			current = { name, original: f.content, state: f.state, isNew: false };
			text = f.content;
			pendingFile = null;
		} catch (e) {
			if (request !== fileRequest) return;
			fileError = e instanceof ApiError && e.code === 'not_text' ? `${name} is not a text file.` : requestError(e);
		}
	}

	function create(name: string): boolean {
		if (!select()) return false;
		++fileRequest;
		pendingFile = null;
		current = { name, original: '', state: '', isNew: true };
		return true;
	}

	function onedit() {
		// Any edit invalidates a passed test.
		resetResults();
	}

	async function runTest() {
		if (!current || testing || saving) return;
		const request = fileRequest;
		testing = true;
		testError = testOutput = saveError = notice = '';
		const content = text;
		try {
			const r = await testNginxFile(current.name, content);
			if (request !== fileRequest || content !== text) return;
			tested = content;
			testOutput = r.output;
		} catch (e) {
			if (request !== fileRequest || content !== text) return;
			tested = null;
			testError = requestError(e);
		} finally {
			if (request === fileRequest) testing = false;
		}
	}

	async function save() {
		if (!current || !passed || saving) return;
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

	/** Cmd/Ctrl+S: the gate still applies, so an untested edit is tested first and saved only if nginx accepts it. */
	async function onkeydown(e: KeyboardEvent) {
		if (!isSaveShortcut(e)) return;
		e.preventDefault();
		if (!current || saving || testing || (!dirty && !current.isNew)) return;
		if (!passed) await runTest();
		await save();
	}

	/** Inserts at the cursor (or the end when the editor was never focused). */
	function insert(snippet: string) {
		if (!current || saving) return;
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

<PageHeader title="Nginx" subtitle="Edit site and snippet configurations. Test changes before applying them." />

<div class="grid items-start gap-4 lg:grid-cols-[17rem_minmax(0,1fr)]">
	<FilesPanel {files} currentName={pendingFile ?? current?.name ?? null} dirtyName={dirty && current ? current.name : null} {listError} bind:creating onretry={reload} onopen={open} oncreate={create} />

	<section aria-label="Editor" class="flex min-w-0 flex-col border bg-card">
		{#if !current}
			{#if pendingFile}
				<div class="border-b px-4 py-2"><h2 class="font-mono text-sm font-semibold wrap-anywhere">{pendingFile}</h2></div>
				<div class="p-4">
					{#if fileError}
						<RetryMessage message={fileError} retry={() => { if (pendingFile) void open(pendingFile); }} />
					{:else}
						{#key pendingFile}<LoadingPlaceholder label={'Loading ' + pendingFile} kind="form" />{/key}
					{/if}
				</div>
			{:else}
				<EmptyState bare icon={FileText} level={2} title="Open a file to edit it" description="Pick a file from the list. Changes are tested with nginx before they are saved.">
					{#snippet actions()}
						<Button onclick={() => (creating = true)} class="text-xs"><FilePlus />New snippet</Button>
					{/snippet}
				</EmptyState>
			{/if}
		{:else}
			<div role="group" aria-label="Editor actions" class="sticky top-14 z-[1] flex flex-wrap items-center justify-between gap-2 border-b bg-card px-3 py-2">
				<div class="flex min-w-0 items-center gap-2">
					<h2 class="min-w-0 font-mono text-sm font-semibold wrap-anywhere">{current.name}</h2>
					{#if dirty}
						<span class="flex shrink-0 items-center gap-1 text-xs text-muted-foreground"><span class="size-2 rounded-full bg-primary" aria-hidden="true"></span>Unsaved</span>
					{:else if current.isNew}
						<Chip>New</Chip>
					{/if}
					{#if current.state}<Chip>{STATE_LABEL[current.state] ?? current.state}</Chip>{/if}
				</div>
				<span class="flex flex-wrap gap-2">
					<Button variant="outline" disabled={saving} onclick={() => (templatesOpen = true)} class={btn}><LayoutTemplate />Insert template</Button>
					<Button variant="outline" disabled={testing || saving || tooBig} onclick={runTest} class={btn}><FlaskConical />Test config</Button>
					<Button disabled={saving || !passed || (!dirty && !current.isNew)} onclick={save} class={btn}><Save />Save <Kbd keys="mod+s" /></Button>
				</span>
			</div>
			<div class="grid gap-3 p-3">
				<p role="status" class="text-xs text-muted-foreground">
					{#if saving}Saving…
					{:else if testing}Testing…
					{:else if testError}Test failed
					{:else if passed && (dirty || current.isNew)}Test passed. Ready to save.
					{:else if current.isNew}New file. Test before saving.
					{:else if dirty}Unsaved changes. Test before saving.
					{:else}No changes
					{/if}
				</p>
				{#if current.state === 'managed'}
					<Alert.Root role="status" variant="notice">
						The panel renders this file from the site's settings. Saving your edit marks it as edited by hand: later site saves leave it alone, and new snippets are not added to it. You can reset it to the template on the site's Snippets tab.
					</Alert.Root>
				{/if}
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
				<label for="ng-editor" class="sr-only">Contents of {current.name}</label>
				<Textarea
					id="ng-editor"
					bind:ref={area}
					bind:value={text}
					disabled={saving}
					oninput={onedit}
					{onkeydown}
					spellcheck="false"
					autocomplete="off"
					wrap="off"
					class="field-sizing-fixed h-[max(19rem,calc(100dvh-18rem))] resize-none font-mono text-xs leading-relaxed"
				/>
				{#if passed && testOutput && !notice}
					<pre class="wrap-anywhere whitespace-pre-wrap text-xs text-ok">{testOutput}</pre>
				{/if}
				{#if notice}<p role="status" class="text-xs text-ok">{notice}</p>{/if}
			</div>
		{/if}
	</section>
</div>

<TemplatePicker catalogue={data.catalogue} sites={data.sites} hasCurrent={current !== null && !saving} bind:open={templatesOpen} oninsert={insert} />
