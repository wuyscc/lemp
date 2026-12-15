<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import { onMount } from 'svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { panelForm } from '#lib/panel-form.svelte.js';
	import { File as FileIcon, Folder, FolderPlus, Link, Pencil, RefreshCw, Save, TextCursorInput, Trash2, Upload } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import { createDir, fmtDate, fmtSize, join, renameFile, type FileEntry } from '#lib/api/files.js';
	import { canEditFile, createFileFolderController, type FileFolderState } from '#lib/file-folder.js';
	import { newFolderSchema, renameSchema, MAX_EDIT_BYTES, MAX_UPLOAD_BYTES } from '#lib/schemas/files.js';
	import { btn } from '#lib/table-classes.js';

	let { siteId: selectedSite, path: selectedPath, onopen }: { siteId: number; path: string; onopen: (path: string) => void } = $props();
	// svelte-ignore state_referenced_locally
	const siteId = selectedSite;
	// svelte-ignore state_referenced_locally
	const path = selectedPath;
	const formId = $props.id();

	const controller = createFileFolderController({
		siteId,
		path,
		onChange: (next) => (view = next)
	});
	let view = $state<FileFolderState>(controller.getState());

	onMount(() => {
		void controller.reload();
		return () => controller.dispose();
	});

	const open = (e: FileEntry) => onopen(join(path, e.name));

	let picker: HTMLInputElement | undefined = $state();
	function picked(e: Event & { currentTarget: HTMLInputElement }) {
		const files = [...(e.currentTarget.files ?? [])];
		e.currentTarget.value = '';
		if (view.listing && files.length) void controller.uploadAll(files);
	}

	// --- new folder ---
	let folderOpen = $state(false);
	const folder = panelForm(newFolderSchema, {
		id: formId + '-new-folder',
		initial: { name: '' },
		refresh: controller.reload,
		submit: (d) => createDir(siteId, join(path, d.name)),
		onSuccess() {
			folderOpen = false;
		}
	});
	const { form: fForm, errors: fErrors, enhance: fEnhance, submitting: fSubmitting, reset: fReset } = folder;
	function openFolder() {
		fReset();
		folderOpen = true;
	}

	// --- rename ---
	let renaming = $state<FileEntry | null>(null);
	const rename = panelForm(renameSchema, {
		id: formId + '-rename-entry',
		initial: { name: '' },
		refresh: controller.reload,
		beforeSubmit: () => renaming !== null,
		submit: (d) => renameFile(siteId, join(path, renaming!.name), join(path, d.name)),
		onSuccess() {
			renaming = null;
		}
	});
	const { form: rForm, errors: rErrors, enhance: rEnhance, submitting: rSubmitting, reset: rReset } = rename;
	function startRename(e: FileEntry) {
		rReset({ data: { name: e.name } });
		renaming = e;
	}
</script>

{#if view.listing}
<div class="flex flex-wrap items-center gap-2 pb-3">
	<input bind:this={picker} type="file" multiple class="sr-only" tabindex="-1" aria-label="Choose files to upload" onchange={picked} />
	<Button variant="outline" class="h-9 {btn}" disabled={view.uploading} onclick={() => picker?.click()}><Upload />{view.uploading ? 'Uploading…' : 'Upload'}</Button>
	<Button variant="outline" class="h-9 {btn}" disabled={view.uploading} onclick={openFolder}><FolderPlus />New folder</Button>
	<Button variant="outline" class="h-9 {btn}" disabled={view.loading} onclick={controller.reload}><RefreshCw />Refresh</Button>
	<span class="text-xs text-muted-foreground">Uploads up to {fmtSize(MAX_UPLOAD_BYTES)} · Text editor up to {fmtSize(MAX_EDIT_BYTES)}.</span>
</div>

{/if}
{#if view.listError}<RetryMessage message={view.listError} retry={controller.reload} />{/if}
{#if view.error}
	{#if view.failedEdit}
		<RetryMessage message={view.error} retry={() => { if (view.failedEdit) void controller.edit(view.failedEdit); }} />
	{:else}
		<Alert.Root variant="destructive" class="mb-3">{view.error}</Alert.Root>
	{/if}
{/if}
{#if view.opening}
	{#key view.opening.name}<LoadingPlaceholder label={'Loading ' + view.opening.name} kind="form" class="mb-3" />{/key}
{/if}
{#if view.notice}<p role="status" class="mb-3 text-xs text-ok">{view.notice}</p>{/if}

{#if view.listing && view.listing.entries.length === 0}
	<EmptyState title="This folder is empty" description="Upload files or create a file or folder to add content here." />
{:else if view.listing}
	{#snippet fileNameCell(e: FileEntry)}
		<span class="inline-flex items-center gap-2">
			{#if e.type === 'dir'}
				<Folder class="size-4 shrink-0 text-primary" aria-label="Folder" />
				<button type="button" class="text-left hover:underline" onclick={() => open(e)}>{e.name}</button>
			{:else if e.type === 'symlink'}
				<Link class="size-4 shrink-0 text-muted-foreground" aria-label="Symbolic link" />
				<span>{e.name}</span><Chip>link</Chip>
			{:else}
				<FileIcon class="size-4 shrink-0 text-muted-foreground" aria-label="File" />
				{#if canEditFile(e)}<button type="button" class="text-left hover:underline" onclick={() => controller.edit(e)}>{e.name}</button>{:else}<span>{e.name}</span>{/if}
			{/if}
		</span>
	{/snippet}
	{#snippet fileModifiedCell(e: FileEntry)}
		<time datetime={e.modified}>{fmtDate(e.modified)}</time>
	{/snippet}
	{#snippet fileActionsCell(e: FileEntry)}
		<span class="inline-flex gap-1">
			{#if canEditFile(e)}<Button variant="outline" size="icon-sm" aria-label="Edit {e.name}" onclick={() => controller.edit(e)}><Pencil /></Button>{/if}
			{#if e.type !== 'other'}<Button variant="outline" size="icon-sm" aria-label="Rename {e.name}" onclick={() => startRename(e)}><TextCursorInput /></Button>{/if}
			<Button variant="outline" size="icon-sm" aria-label="Delete {e.name}" onclick={() => controller.startDelete(e)}><Trash2 /></Button>
		</span>
	{/snippet}
	{@const fileColumns: ColumnDef<FileEntry, unknown>[] = [
		{ id: 'name', header: 'Name', meta: { cellClass: 'font-medium' }, cell: ({ row }) => renderSnippet(fileNameCell, row.original) },
		{ id: 'size', header: 'Size', meta: { cellClass: 'text-muted-foreground' }, accessorFn: (row) => (row.type === 'dir' ? '' : fmtSize(row.size)) },
		{ id: 'modified', header: 'Modified', meta: { cellClass: 'text-muted-foreground' }, cell: ({ row }) => renderSnippet(fileModifiedCell, row.original) },
		{ id: 'mode', header: 'Mode', meta: { cellClass: 'text-muted-foreground tabular-nums' }, accessorKey: 'mode' },
		{ id: 'actions', header: 'Actions', meta: { srOnlyHeader: true, cellClass: 'text-right max-md:px-0 max-md:py-1 max-md:text-left' }, cell: ({ row }) => renderSnippet(fileActionsCell, row.original) }
	]}
	<DataTable data={view.listing.entries} columns={fileColumns} getRowId={(e) => e.name} />
	{#if view.listing.truncated}<p class="pt-2 text-xs text-muted-foreground">Only the first entries are shown.</p>{/if}
{:else if view.loading}
	<LoadingPlaceholder label="Loading files" />
{/if}

<Modal bind:open={folderOpen} title="New folder">
	<form method="POST" use:fEnhance novalidate class="grid gap-4">
		<Field id="fb-folder" label="Folder name" error={$fErrors.name} hint="Created in /{path}">
			<Input id="fb-folder" bind:value={$fForm.name} autocomplete="off" spellcheck="false" aria-invalid={$fErrors.name ? 'true' : undefined} aria-describedby="fb-folder-hint{$fErrors.name ? ' fb-folder-err' : ''}" />
		</Field>
		{#if folder.error}<Alert.Root variant="destructive">{folder.error}</Alert.Root>{/if}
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
		{#if rename.error}<Alert.Root variant="destructive">{rename.error}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (renaming = null)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$rSubmitting} class={btn}>Rename</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => view.toDelete !== null, (v) => { if (!v) controller.cancelDelete(); }} title="Delete {view.toDelete?.type === 'dir' ? 'folder' : 'file'}">
	<form class="grid gap-4" onsubmit={(e) => { e.preventDefault(); if (view.canConfirmDelete) void controller.confirmDelete(); }}>
		{#if view.needTyped}
			<Alert.Root variant="destructive">
				<Alert.Description><strong>{view.toDelete?.name}</strong> is not empty. This permanently deletes the folder and everything inside it.</Alert.Description>
			</Alert.Root>
			<Field id="fb-del-confirm" label="Type the folder name to confirm">
				<Input id="fb-del-confirm" bind:value={() => view.typed, (v) => controller.setDeleteTyped(v)} autocomplete="off" spellcheck="false" placeholder={view.toDelete?.name} />
			</Field>
		{:else}
			<p class="text-sm">Delete <strong>{view.toDelete?.name}</strong>? This cannot be undone.</p>
		{/if}
		{#if view.deleteError}<Alert.Root variant="destructive">{view.deleteError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={controller.cancelDelete} class={btn}>Cancel</Button>
			<Button type="submit" disabled={view.deleting || !view.canConfirmDelete} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />{view.needTyped ? 'Delete everything' : 'Delete'}</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => view.replace !== null, (v) => { if (!v) controller.cancelReplace(); }} title="Replace file">
	<div class="grid gap-4">
		<p class="text-sm"><strong>{view.replace?.name}</strong> already exists in this folder. Replace it? Its owner and permissions are kept.</p>
		{#if view.replaceError}<Alert.Root variant="destructive">{view.replaceError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={controller.cancelReplace} class={btn}>Cancel</Button>
			<Button disabled={view.uploading} onclick={controller.confirmReplace} class={btn}><Upload />Replace</Button>
		</div>
	</div>
</Modal>

<Modal wide busy={view.saving} bind:open={() => view.editing !== null, (v) => { if (!v) controller.closeEditor(); }} title="Edit {view.editing?.path ?? ''}">
	<div class="grid gap-3">
		<label for="fb-editor" class="sr-only">Contents of {view.editing?.path}</label>
		<Textarea id="fb-editor" bind:value={() => view.text, (v) => controller.setText(v)} disabled={view.saving} spellcheck="false" autocomplete="off" wrap="off" class="field-sizing-fixed h-[55vh] resize-none font-mono text-xs" />
		{#if view.discardWarn}<Alert.Root variant="destructive">You have unsaved changes. Close again to discard them.</Alert.Root>{/if}
		{#if view.editError}<Alert.Root variant="destructive">{view.editError}</Alert.Root>{/if}
		<div class="flex items-center justify-between gap-2">
			<span class="text-xs text-muted-foreground">{view.dirty ? 'Unsaved changes' : 'No changes'} · mode {view.editing?.mode}</span>
			<span class="flex gap-2">
				<Button variant="outline" onclick={controller.closeEditor} class={btn}>Close</Button>
				<Button disabled={view.saving || !view.dirty} onclick={controller.save} class={btn}><Save />{view.saving ? 'Saving…' : 'Save'}</Button>
			</span>
		</div>
	</div>
</Modal>
