<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { untrack } from 'svelte';
	import { panelForm } from '#lib/panel-form.svelte.js';
	import { invalidate } from '$app/navigation';
	import { Plus, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import AdoptList from '#lib/components/AdoptList.svelte';
	import { createDbSchema } from '#lib/schemas/databases.js';
	import { adoptDbObject, createDatabase, deleteDatabase, privLabel, type Database, type DbLive, type DbServer } from '#lib/api/databases.js';
	import { requestError } from '#lib/errors.js';

	let {
		rows,
		info,
		live,
		sort,
		ontoggle,
		createOpen = $bindable()
	}: { rows: Database[]; info: DbServer; live: DbLive | null; sort: string; ontoggle: (f: string) => void; createOpen: boolean } = $props();

	const defaultCharset = 'utf8mb4';

	// /db-server data is static for the page's lifetime, so the schema and defaults are built once.
	const boot = untrack(() => info);
	const schema = createDbSchema(boot);
	const df = panelForm(schema, {
		initial: { name: '', charset: defaultCharset, collation: boot.charsets[defaultCharset]?.[0] ?? '' },
		refresh: () => invalidate('app:database-registry'),
		submit: (d) => createDatabase({ name: d.name, charset: d.charset, collation: d.collation }),
		onSuccess() {
			createOpen = false;
		}
	});
	const { form, errors, enhance, submitting, reset } = df;
	$effect(() => {
		if (createOpen)
			untrack(() => {
				reset();
			});
	});
	const charsets = $derived(Object.keys(info.charsets));
	function pickCharset(c: string) {
		$form.charset = c;
		$form.collation = info.charsets[c]?.[0] ?? '';
	}

	let toDelete = $state<Database | null>(null);
	let confirm = $state('');
	let delBusy = $state(false);
	let delError = $state('');
	async function remove() {
		if (!toDelete) return;
		delBusy = true;
		delError = '';
		try {
			await deleteDatabase(toDelete.id, confirm);
		} catch (e) {
			delError = requestError(e);
			return;
		} finally {
			delBusy = false;
		}
		toDelete = null;
		await invalidate('app:database-registry');
	}

	const found = $derived(
		(live?.databases ?? [])
			.filter((d) => !d.registered && d.adoptable)
			.map((d) => ({ id: d.name, label: d.name, detail: `${d.charset} ${d.collation}` }))
	);
	async function adopt(name: string) {
		await adoptDbObject({ type: 'database', name });
		await invalidate('app:database-registry');
	}
</script>

{#if rows.length > 0}
	{#snippet dbCharsetCell(d: Database)}
		{d.charset} <span class="text-muted-foreground">{d.collation}</span>
	{/snippet}
	{#snippet dbSiteCell(d: Database)}
		{#if d.site}<a href="/sites/{d.site.id}" class="text-primary underline-offset-4 hover:underline">{d.site.domain}</a>{:else}<span class="text-muted-foreground">—</span>{/if}
	{/snippet}
	{#snippet dbUsersCell(d: Database)}
		{#if d.grants.length === 0}<span class="text-muted-foreground">none</span>{:else}
			{d.grants.map((g) => `${g.user}@${g.host} (${privLabel(g.privileges)})`).join(', ')}
		{/if}
	{/snippet}
	{#snippet dbCreatedCell(d: Database)}
		<span class="md:hidden">Created </span><time datetime={d.created_at}>{d.created_at.slice(0, 10)}</time>
	{/snippet}
	{#snippet dbActionsCell(d: Database)}
		<Button variant="outline" size="icon-sm" aria-label="Delete database {d.name}" onclick={() => { confirm = ''; delError = ''; delBusy = false; toDelete = d; }}><Trash2 /></Button>
	{/snippet}
	{@const columns: ColumnDef<Database, unknown>[] = [
		{ id: 'name', header: 'Name', meta: { sortField: 'name', cellClass: 'font-medium' }, accessorKey: 'name' },
		{ id: 'charset', header: 'Charset', meta: { sortField: 'charset' }, cell: ({ row }) => renderSnippet(dbCharsetCell, row.original) },
		{ id: 'site', header: 'Site', cell: ({ row }) => renderSnippet(dbSiteCell, row.original) },
		{ id: 'users', header: 'Users', cell: ({ row }) => renderSnippet(dbUsersCell, row.original) },
		{ id: 'created_at', header: 'Created', meta: { sortField: 'created_at', cellClass: 'text-muted-foreground' }, cell: ({ row }) => renderSnippet(dbCreatedCell, row.original) },
		{ id: 'actions', header: 'Actions', meta: { srOnlyHeader: true, cellClass: 'text-right max-md:px-0 max-md:py-1 max-md:text-left' }, cell: ({ row }) => renderSnippet(dbActionsCell, row.original) }
	]}
	<DataTable data={rows} {columns} getRowId={(d) => String(d.id)} {sort} onSort={ontoggle} />
{/if}

<AdoptList title="Found on server, not managed" noun="database" items={found} onadopt={adopt} />

<Modal bind:open={createOpen} title="Create database">
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="db-name" label="Name" error={$errors.name} hint="1-32 characters: lowercase letters, digits and _, starting with a letter. Not test or test_*, and not a reserved name ({info.reserved_names.join(', ')}).">
			<Input id="db-name" bind:value={$form.name} autocomplete="off" spellcheck="false" aria-invalid={$errors.name ? 'true' : undefined} aria-describedby="db-name-hint{$errors.name ? ' db-name-err' : ''}" />
		</Field>
		<div class="grid gap-4 sm:grid-cols-2">
			<Field id="db-charset" label="Charset" error={$errors.charset}>
				<NativeSelect id="db-charset" class="w-full" value={$form.charset} onchange={(e) => pickCharset(e.currentTarget.value)}>
					{#each charsets as c}<option value={c}>{c}</option>{/each}
				</NativeSelect>
			</Field>
			<Field id="db-collation" label="Collation" error={$errors.collation}>
				<NativeSelect id="db-collation" class="w-full" bind:value={$form.collation}>
					{#each info.charsets[$form.charset] ?? [] as c}<option value={c}>{c}</option>{/each}
				</NativeSelect>
			</Field>
		</div>
		<p class="text-xs text-muted-foreground">Grant access to a database from the Users tab.</p>
		{#if df.error}<Alert.Root variant="destructive">{df.error}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (createOpen = false)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button type="submit" disabled={$submitting} class="text-[11px] tracking-[0.14em] uppercase"><Plus />Create database</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete database">
	<form class="grid gap-4" onsubmit={(e) => { e.preventDefault(); if (confirm === toDelete?.name) remove(); }}>
		<Alert.Root variant="destructive">
			<Alert.Description>This permanently deletes the database <strong>{toDelete?.name}</strong> and all of its data. Its grants are revoked. This cannot be undone.</Alert.Description>
		</Alert.Root>
		<Field id="db-confirm" label="Type the database name to confirm">
			<Input id="db-confirm" bind:value={confirm} autocomplete="off" spellcheck="false" placeholder={toDelete?.name} />
		</Field>
		{#if delError}<Alert.Root variant="destructive">{delError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toDelete = null)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button type="submit" disabled={delBusy || confirm !== toDelete?.name} class="bg-destructive text-background text-[11px] tracking-[0.14em] uppercase hover:bg-destructive/80">
				<Trash2 />Delete database
			</Button>
		</div>
	</form>
</Modal>
