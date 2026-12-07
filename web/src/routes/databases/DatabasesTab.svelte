<script lang="ts">
	import { Table } from '#lib/components/ui/table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { untrack } from 'svelte';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { invalidateAll } from '$app/navigation';
	import { Plus, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import SortHeader from '#lib/components/SortHeader.svelte';
	import AdoptList from '#lib/components/AdoptList.svelte';
	import { createDbSchema } from '#lib/schemas/databases.js';
	import { adoptDbObject, createDatabase, deleteDatabase, privLabel, type Database, type DbLive, type DbServer } from '#lib/api/databases.js';
	import { formError as mapFormError, requestError } from '#lib/errors.js';

	let {
		rows,
		info,
		live,
		sort,
		ontoggle,
		createOpen = $bindable()
	}: { rows: Database[]; info: DbServer; live: DbLive | null; sort: string; ontoggle: (f: string) => void; createOpen: boolean } = $props();

	let formError = $state('');
	const defaultCharset = 'utf8mb4';
	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';

	// /db-server data is static for the page's lifetime, so the schema and defaults are built once.
	const boot = untrack(() => info);
	const schema = createDbSchema(boot);
	const { form, errors, enhance, submitting, reset } = superForm(defaults({ name: '', charset: defaultCharset, collation: boot.charsets[defaultCharset]?.[0] ?? '' }, zod4(schema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(schema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid) return;
			try {
				await createDatabase({ name: form.data.name, charset: form.data.charset, collation: form.data.collation });
			} catch (e) {
				formError = mapFormError(form, e);
				return;
			}
			createOpen = false;
			await invalidateAll();
		}
	});
	$effect(() => {
		if (createOpen)
			untrack(() => {
				reset();
				formError = '';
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
		await invalidateAll();
	}
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';

	const found = $derived(
		(live?.databases ?? [])
			.filter((d) => !d.registered && d.adoptable)
			.map((d) => ({ id: d.name, label: d.name, detail: `${d.charset} ${d.collation}` }))
	);
	async function adopt(name: string) {
		await adoptDbObject({ type: 'database', name });
		await invalidateAll();
	}
</script>

{#if rows.length > 0}
<div class="border bg-card">
	<Table class="w-full text-sm max-md:block">
		<thead class="border-b max-md:sr-only">
			<tr>
				<SortHeader field="name" label="Name" {sort} {ontoggle} />
				<SortHeader field="charset" label="Charset" {sort} {ontoggle} />
				<th scope="col" class={th}>Users</th>
				<SortHeader field="created_at" label="Created" {sort} {ontoggle} />
				<th scope="col" class={th}><span class="sr-only">Actions</span></th>
			</tr>
		</thead>
		<tbody class="max-md:block">
			{#each rows as d (d.id)}
				<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
					<td class="{td} font-medium">{d.name}</td>
					<td class={td}>{d.charset} <span class="text-muted-foreground">{d.collation}</span></td>
					<td class={td}>
						{#if d.grants.length === 0}<span class="text-muted-foreground">none</span>{:else}
							{d.grants.map((g) => `${g.user}@${g.host} (${privLabel(g.privileges)})`).join(', ')}
						{/if}
					</td>
					<td class="{td} text-muted-foreground"><span class="md:hidden">Created </span><time datetime={d.created_at}>{d.created_at.slice(0, 10)}</time></td>
					<td class="px-3 py-2 text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
						<Button variant="outline" size="icon-sm" aria-label="Delete database {d.name}" onclick={() => { confirm = ''; delError = ''; delBusy = false; toDelete = d; }}><Trash2 /></Button>
					</td>
				</tr>
			{/each}
		</tbody>
	</Table>
</div>
{/if}

<AdoptList title="Found on server, not managed" noun="database" items={found} onadopt={adopt} />

<Modal bind:open={createOpen} title="Create database">
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="db-name" label="Name" error={$errors.name} hint="1-32 characters: lowercase letters, digits and _, starting with a letter. Not test or test_*, and not a reserved name ({info.reserved_names.join(', ')}).">
			<Input id="db-name" bind:value={$form.name} autocomplete="off" spellcheck="false" aria-invalid={$errors.name ? 'true' : undefined} aria-describedby="db-name-hint{$errors.name ? ' db-name-err' : ''}" />
		</Field>
		<div class="grid gap-4 sm:grid-cols-2">
			<Field id="db-charset" label="Charset" error={$errors.charset}>
				<NativeSelect id="db-charset" class={sel} value={$form.charset} onchange={(e) => pickCharset(e.currentTarget.value)}>
					{#each charsets as c}<option value={c}>{c}</option>{/each}
				</NativeSelect>
			</Field>
			<Field id="db-collation" label="Collation" error={$errors.collation}>
				<NativeSelect id="db-collation" class={sel} bind:value={$form.collation}>
					{#each info.charsets[$form.charset] ?? [] as c}<option value={c}>{c}</option>{/each}
				</NativeSelect>
			</Field>
		</div>
		<p class="text-xs text-muted-foreground">Grant access to a database from the Users tab.</p>
		{#if formError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{formError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (createOpen = false)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button type="submit" disabled={$submitting} class="text-[11px] tracking-[0.14em] uppercase"><Plus />Create database</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete database">
	<form class="grid gap-4" onsubmit={(e) => { e.preventDefault(); if (confirm === toDelete?.name) remove(); }}>
		<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">
			This permanently deletes the database <strong>{toDelete?.name}</strong> and all of its data. Its grants are revoked. This cannot be undone.
		</p>
		<Field id="db-confirm" label="Type the database name to confirm">
			<Input id="db-confirm" bind:value={confirm} autocomplete="off" spellcheck="false" placeholder={toDelete?.name} />
		</Field>
		{#if delError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{delError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toDelete = null)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button type="submit" disabled={delBusy || confirm !== toDelete?.name} class="bg-destructive text-background text-[11px] tracking-[0.14em] uppercase hover:bg-destructive/80">
				<Trash2 />Delete database
			</Button>
		</div>
	</form>
</Modal>
