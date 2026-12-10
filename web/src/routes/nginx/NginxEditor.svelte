<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { FlaskConical, Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { beforeNavigate } from '$app/navigation';
	import { onDestroy } from 'svelte';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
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
	const dirty = $derived(current !== null && text !== current.original);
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

<div class="grid items-start gap-4 lg:grid-cols-[16rem_minmax(0,1fr)] 2xl:grid-cols-[17rem_minmax(0,1fr)_20rem]">
	<FilesPanel {files} currentName={pendingFile ?? current?.name ?? null} {listError} onretry={reload} onopen={open} oncreate={create} />

	<div class="min-w-0">
		<Panel title={pendingFile ?? current?.name ?? 'Editor'}>
			{#if !current}
				{#if pendingFile}
					{#if fileError}
						<RetryMessage message={fileError} retry={() => { if (pendingFile) void open(pendingFile); }} />
					{:else}
						{#key pendingFile}<LoadingPlaceholder label={'Loading ' + pendingFile} kind="form" />{/key}
					{/if}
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
					<div role="group" aria-label="Editor actions" class="sticky top-14 z-[1] -mx-2 flex flex-wrap items-center justify-between gap-2 border-y bg-card px-2 py-2">
						<span role="status" class="text-xs text-muted-foreground">
							{#if saving}Saving…
							{:else if testing}Testing…
							{:else if testError}Test failed
							{:else if passed && (dirty || current.isNew)}Test passed. Ready to save.
							{:else if current.isNew}New file. Test before saving.
							{:else if dirty}Unsaved changes. Test before saving.
							{:else}No changes
							{/if}
						</span>
						<span class="flex gap-2">
							<Button variant="outline" disabled={testing || saving || tooBig} onclick={runTest} class={btn}><FlaskConical />Test</Button>
							<Button disabled={saving || !passed || (!dirty && !current.isNew)} onclick={save} class={btn}><Save />Save</Button>
						</span>
					</div>
					<label for="ng-editor" class="sr-only">Contents of {current.name}</label>
					<Textarea
						id="ng-editor"
						bind:ref={area}
						bind:value={text}
						disabled={saving}
						oninput={onedit}
						spellcheck="false"
						autocomplete="off"
						wrap="off"
						class="field-sizing-fixed h-[max(19rem,calc(100dvh-17rem))] resize-none font-mono text-xs leading-relaxed"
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
					{#if passed && testOutput && !notice}
						<pre class="wrap-anywhere whitespace-pre-wrap text-xs text-ok">{testOutput}</pre>
					{/if}
					{#if notice}<p role="status" class="text-xs text-ok">{notice}</p>{/if}

				</div>
			{/if}
		</Panel>
	</div>
	<div class="min-w-0 lg:col-start-2 2xl:col-start-auto">
		<TemplatePicker catalogue={data.catalogue} sites={data.sites} hasCurrent={current !== null && !saving} oninsert={insert} />
	</div>
</div>
