<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import * as Breadcrumb from '#lib/components/ui/breadcrumb/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { File as FileIcon, Folder, FolderPlus, Link, Pencil, RefreshCw, Save, TextCursorInput, Trash2, Upload } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import { ApiError } from '#lib/api/client.js';
	import {
		createDir,
		crumbs,
		deleteFiles,
		fmtDate,
		fmtSize,
		getFileContent,
		join,
		listFiles,
		renameFile,
		saveFileContent,
		uploadFiles,
		type FileContent,
		type FileEntry,
		type FileListing
	} from '#lib/api/files.js';
	import { newFolderSchema, renameSchema, MAX_EDIT_BYTES, MAX_UPLOAD_BYTES } from '#lib/schemas/files.js';
	import { formError, requestError } from '#lib/errors.js';

	let { siteId, domain }: { siteId: number; domain: string } = $props();

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const td = 'max-md:block max-md:px-0 max-md:py-0.5 max-md:wrap-anywhere';

	let path = $state('');
	let listing = $state<FileListing | null>(null);
	let loading = $state(false);
	let error = $state('');
	let notice = $state('');

	// Reload when the site or folder changes; a site change goes back to its root.
	let shownSite = -1;
	$effect(() => {
		if (shownSite !== siteId) {
			shownSite = siteId;
			path = '';
		}
		void load(path);
	});

	async function load(p: string) {
		loading = true;
		error = '';
		try {
			const res = await listFiles(siteId, p);
			if (p === path) listing = res;
		} catch (e) {
			listing = null;
			error = requestError(e);
		} finally {
			loading = false;
		}
	}
	const reload = () => load(path);
	const open = (e: FileEntry) => (path = join(path, e.name));

	// --- upload ---
	let picker: HTMLInputElement | undefined = $state();
	let uploading = $state(false);
	let replace = $state<File | null>(null);
	let replaceError = $state('');

	async function send(file: File, overwrite: boolean) {
		const fd = new FormData();
		fd.set('path', path);
		fd.set('overwrite', String(overwrite));
		fd.set('file', file, file.name);
		await uploadFiles(siteId, fd);
	}
	async function uploadAll(files: File[]) {
		error = notice = '';
		uploading = true;
		const failed: string[] = [];
		try {
			for (const f of files) {
				if (f.size > MAX_UPLOAD_BYTES) {
					failed.push(`${f.name}: larger than ${fmtSize(MAX_UPLOAD_BYTES)}`);
					continue;
				}
				try {
					await send(f, false);
				} catch (e) {
					if (e instanceof ApiError && e.code === 'exists') {
						replaceError = '';
						replace = f; // asks before replacing; later files wait for the next pick
						break;
					}
					failed.push(`${f.name}: ${requestError(e)}`);
				}
			}
		} finally {
			uploading = false;
		}
		if (failed.length) error = failed.join('; ');
		await reload();
	}
	function picked(e: Event & { currentTarget: HTMLInputElement }) {
		const files = [...(e.currentTarget.files ?? [])];
		e.currentTarget.value = '';
		if (files.length) void uploadAll(files);
	}
	async function confirmReplace() {
		if (!replace) return;
		uploading = true;
		replaceError = '';
		try {
			await send(replace, true);
		} catch (e) {
			replaceError = requestError(e);
			return;
		} finally {
			uploading = false;
		}
		replace = null;
		await reload();
	}

	// --- new folder ---
	let folderOpen = $state(false);
	let folderError = $state('');
	const folder = superForm(defaults({ name: '' }, zod4(newFolderSchema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(newFolderSchema),
		resetForm: false,
		async onUpdate({ form }) {
			folderError = '';
			if (!form.valid) return;
			try {
				await createDir(siteId, join(path, form.data.name));
			} catch (e) {
				folderError = formError(form, e);
				return;
			}
			folderOpen = false;
			await reload();
		}
	});
	const { form: fForm, errors: fErrors, enhance: fEnhance, submitting: fSubmitting, reset: fReset } = folder;
	function openFolder() {
		fReset();
		folderError = '';
		folderOpen = true;
	}

	// --- rename ---
	let renaming = $state<FileEntry | null>(null);
	let renameError = $state('');
	const rename = superForm(defaults({ name: '' }, zod4(renameSchema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(renameSchema),
		resetForm: false,
		async onUpdate({ form }) {
			renameError = '';
			if (!form.valid || !renaming) return;
			try {
				await renameFile(siteId, join(path, renaming.name), join(path, form.data.name));
			} catch (e) {
				renameError = formError(form, e);
				return;
			}
			renaming = null;
			await reload();
		}
	});
	const { form: rForm, errors: rErrors, enhance: rEnhance, submitting: rSubmitting, reset: rReset } = rename;
	function startRename(e: FileEntry) {
		rReset({ data: { name: e.name } });
		renameError = '';
		renaming = e;
	}

	// --- delete: plain confirm first; a non-empty folder then needs its name typed ---
	let toDelete = $state<FileEntry | null>(null);
	let typed = $state('');
	let needTyped = $state(false);
	let busy = $state(false);
	let deleteError = $state('');
	function startDelete(e: FileEntry) {
		toDelete = e;
		typed = '';
		needTyped = false;
		deleteError = '';
	}
	async function remove() {
		if (!toDelete) return;
		busy = true;
		deleteError = '';
		try {
			const q = new URLSearchParams({ path: join(path, toDelete.name) });
			if (needTyped) q.set('recursive', 'true');
			await deleteFiles(siteId, q.toString());
		} catch (e) {
			if (e instanceof ApiError && e.code === 'not_empty') needTyped = true;
			else deleteError = requestError(e);
			return;
		} finally {
			busy = false;
		}
		toDelete = null;
		await reload();
	}

	// --- editor ---
	let editing = $state<FileContent | null>(null);
	let text = $state('');
	let saving = $state(false);
	let editError = $state('');
	let discardWarn = $state(false);
	const dirty = $derived(editing !== null && text !== editing.content);

	async function edit(e: FileEntry) {
		error = notice = '';
		try {
			const res = await getFileContent(siteId, join(path, e.name));
			text = res.content;
			editError = '';
			discardWarn = false;
			editing = res;
		} catch (err) {
			error = err instanceof ApiError && err.code === 'binary' ? `${e.name} is not a text file and cannot be edited.` : requestError(err);
		}
	}
	async function save() {
		if (!editing) return;
		saving = true;
		editError = '';
		try {
			await saveFileContent(siteId, editing.path, text);
		} catch (e) {
			editError = requestError(e);
			return;
		} finally {
			saving = false;
		}
		editing = { ...editing, content: text };
		discardWarn = false;
		notice = `Saved ${editing.path}`;
		await reload();
	}
	// The first close with unsaved changes only warns; closing again discards them.
	function closeEditor() {
		if (dirty && !discardWarn) {
			discardWarn = true;
			return;
		}
		editing = null;
	}
	const canEdit = (e: FileEntry) => e.type === 'file' && e.size <= MAX_EDIT_BYTES;
	const sel = $derived(crumbs(path));
</script>

{#snippet crumb(name: string, to: string, current: boolean, cls: string)}
	<Breadcrumb.Item class="min-w-0">
		<Breadcrumb.Link class="text-left wrap-anywhere hover:text-primary {cls}">
			{#snippet child({ props })}
				<button type="button" class={props.class} data-slot="breadcrumb-link" aria-current={current ? 'page' : undefined} onclick={() => (path = to)}>{name}</button>
			{/snippet}
		</Breadcrumb.Link>
	</Breadcrumb.Item>
{/snippet}

<Breadcrumb.Root aria-label="Folder" class="pb-3">
	<Breadcrumb.List class="gap-1 sm:gap-1">
		{@render crumb(domain, '', sel.length === 0, sel.length === 0 ? 'font-medium text-foreground' : 'font-medium')}
		{#each sel as c, i (c.path)}
			<Breadcrumb.Separator />
			{@render crumb(c.name, c.path, i === sel.length - 1, i === sel.length - 1 ? 'font-medium text-foreground' : '')}
		{/each}
	</Breadcrumb.List>
</Breadcrumb.Root>

<div class="flex flex-wrap items-center gap-2 pb-3">
	<input bind:this={picker} type="file" multiple class="sr-only" tabindex="-1" aria-label="Choose files to upload" onchange={picked} />
	<Button variant="outline" class="h-9 {btn}" disabled={uploading} onclick={() => picker?.click()}><Upload />{uploading ? 'Uploading…' : 'Upload'}</Button>
	<Button variant="outline" class="h-9 {btn}" onclick={openFolder}><FolderPlus />New folder</Button>
	<Button variant="outline" class="h-9 {btn}" disabled={loading} onclick={reload}><RefreshCw />Refresh</Button>
	<span class="text-xs text-muted-foreground">Uploads up to {fmtSize(MAX_UPLOAD_BYTES)}; the editor opens text files up to {fmtSize(MAX_EDIT_BYTES)}.</span>
</div>

{#if error}<Alert.Root variant="destructive" class="mb-3">{error}</Alert.Root>{/if}
{#if notice}<p role="status" class="mb-3 text-xs text-ok">{notice}</p>{/if}

{#if listing && listing.entries.length === 0}
	<div class="border bg-card p-8 text-center text-sm">This folder is empty.</div>
{:else if listing}
	<div class="border bg-card">
		<Table.Root class="max-md:block">
			<Table.Header class="max-md:sr-only">
				<Table.Row>
					<Table.Head>Name</Table.Head>
					<Table.Head>Size</Table.Head>
					<Table.Head>Modified</Table.Head>
					<Table.Head>Mode</Table.Head>
					<Table.Head><span class="sr-only">Actions</span></Table.Head>
				</Table.Row>
			</Table.Header>
			<Table.Body class="max-md:block">
				{#each listing.entries as e (e.name)}
					<Table.Row class="max-md:block max-md:p-3">
						<Table.Cell class="{td} font-medium">
							<span class="inline-flex items-center gap-2">
								{#if e.type === 'dir'}
									<Folder class="size-4 shrink-0 text-primary" aria-label="Folder" />
									<button type="button" class="text-left hover:underline" onclick={() => open(e)}>{e.name}</button>
								{:else if e.type === 'symlink'}
									<Link class="size-4 shrink-0 text-muted-foreground" aria-label="Symbolic link" />
									<span>{e.name}</span><Chip>link</Chip>
								{:else}
									<FileIcon class="size-4 shrink-0 text-muted-foreground" aria-label="File" />
									{#if canEdit(e)}<button type="button" class="text-left hover:underline" onclick={() => edit(e)}>{e.name}</button>{:else}<span>{e.name}</span>{/if}
								{/if}
							</span>
						</Table.Cell>
						<Table.Cell class="{td} text-muted-foreground">{e.type === 'dir' ? '' : fmtSize(e.size)}</Table.Cell>
						<Table.Cell class="{td} text-muted-foreground"><time datetime={e.modified}>{fmtDate(e.modified)}</time></Table.Cell>
						<Table.Cell class="{td} text-muted-foreground tabular-nums">{e.mode}</Table.Cell>
						<Table.Cell class="text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
							<span class="inline-flex gap-1">
								{#if canEdit(e)}<Button variant="outline" size="icon-sm" aria-label="Edit {e.name}" onclick={() => edit(e)}><Pencil /></Button>{/if}
								{#if e.type !== 'other'}<Button variant="outline" size="icon-sm" aria-label="Rename {e.name}" onclick={() => startRename(e)}><TextCursorInput /></Button>{/if}
								<Button variant="outline" size="icon-sm" aria-label="Delete {e.name}" onclick={() => startDelete(e)}><Trash2 /></Button>
							</span>
						</Table.Cell>
					</Table.Row>
				{/each}
			</Table.Body>
		</Table.Root>
	</div>
	{#if listing.truncated}<p class="pt-2 text-xs text-muted-foreground">Only the first entries are shown.</p>{/if}
{:else if loading}
	<div class="grid gap-px border bg-border" aria-busy="true" aria-label="Loading files">
		{#each [0, 1, 2, 3, 4] as i (i)}
			<div class="flex items-center justify-between gap-4 bg-card px-3 py-2.5">
				<div class="flex items-center gap-2">
					<Skeleton class="size-4 shrink-0" />
					<Skeleton class="h-4 w-40" />
				</div>
				<div class="hidden items-center gap-6 md:flex">
					<Skeleton class="h-3.5 w-14" />
					<Skeleton class="h-3.5 w-24" />
					<Skeleton class="h-3.5 w-12" />
				</div>
				<Skeleton class="h-7 w-20" />
			</div>
		{/each}
	</div>
{/if}

<Modal bind:open={folderOpen} title="New folder">
	<form method="POST" use:fEnhance novalidate class="grid gap-4">
		<Field id="fb-folder" label="Folder name" error={$fErrors.name} hint="Created in /{path}">
			<Input id="fb-folder" bind:value={$fForm.name} autocomplete="off" spellcheck="false" aria-invalid={$fErrors.name ? 'true' : undefined} aria-describedby="fb-folder-hint{$fErrors.name ? ' fb-folder-err' : ''}" />
		</Field>
		{#if folderError}<Alert.Root variant="destructive">{folderError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (folderOpen = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$fSubmitting} class={btn}><FolderPlus />Create</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => renaming !== null, (v) => { if (!v) renaming = null; }} title="Rename">
	<form method="POST" use:rEnhance novalidate class="grid gap-4">
		<Field id="fb-rename" label="New name" error={$rErrors.name} hint="Renaming {renaming?.name}. Same folder only; an existing name is never replaced.">
			<Input id="fb-rename" bind:value={$rForm.name} autocomplete="off" spellcheck="false" aria-invalid={$rErrors.name ? 'true' : undefined} aria-describedby="fb-rename-hint{$rErrors.name ? ' fb-rename-err' : ''}" />
		</Field>
		{#if renameError}<Alert.Root variant="destructive">{renameError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (renaming = null)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$rSubmitting} class={btn}>Rename</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete {toDelete?.type === 'dir' ? 'folder' : 'file'}">
	<form class="grid gap-4" onsubmit={(e) => { e.preventDefault(); if (!needTyped || typed === toDelete?.name) void remove(); }}>
		{#if needTyped}
			<Alert.Root variant="destructive">
				<Alert.Description><strong>{toDelete?.name}</strong> is not empty. This permanently deletes the folder and everything inside it.</Alert.Description>
			</Alert.Root>
			<Field id="fb-del-confirm" label="Type the folder name to confirm">
				<Input id="fb-del-confirm" bind:value={typed} autocomplete="off" spellcheck="false" placeholder={toDelete?.name} />
			</Field>
		{:else}
			<p class="text-sm">Delete <strong>{toDelete?.name}</strong>? This cannot be undone.</p>
		{/if}
		{#if deleteError}<Alert.Root variant="destructive">{deleteError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toDelete = null)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={busy || (needTyped && typed !== toDelete?.name)} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />{needTyped ? 'Delete everything' : 'Delete'}</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => replace !== null, (v) => { if (!v) replace = null; }} title="Replace file">
	<div class="grid gap-4">
		<p class="text-sm"><strong>{replace?.name}</strong> already exists in this folder. Replace it? Its owner and permissions are kept.</p>
		{#if replaceError}<Alert.Root variant="destructive">{replaceError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (replace = null)} class={btn}>Cancel</Button>
			<Button disabled={uploading} onclick={confirmReplace} class={btn}><Upload />Replace</Button>
		</div>
	</div>
</Modal>

<Modal wide bind:open={() => editing !== null, (v) => { if (!v) closeEditor(); }} title="Edit {editing?.path ?? ''}">
	<div class="grid gap-3">
		<label for="fb-editor" class="sr-only">Contents of {editing?.path}</label>
		<Textarea id="fb-editor" bind:value={text} spellcheck="false" autocomplete="off" wrap="off" class="field-sizing-fixed h-[55vh] resize-none font-mono text-xs" />
		{#if discardWarn}<Alert.Root variant="destructive">You have unsaved changes. Close again to discard them.</Alert.Root>{/if}
		{#if editError}<Alert.Root variant="destructive">{editError}</Alert.Root>{/if}
		<div class="flex items-center justify-between gap-2">
			<span class="text-xs text-muted-foreground">{dirty ? 'Unsaved changes' : 'No changes'} · mode {editing?.mode}</span>
			<span class="flex gap-2">
				<Button variant="outline" onclick={closeEditor} class={btn}>Close</Button>
				<Button disabled={saving || !dirty} onclick={save} class={btn}><Save />{saving ? 'Saving…' : 'Save'}</Button>
			</span>
		</div>
	</div>
</Modal>
