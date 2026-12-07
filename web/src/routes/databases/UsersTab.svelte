<script lang="ts">
	import { Table } from '#lib/components/ui/table/index.js';
	import { untrack } from 'svelte';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { invalidateAll } from '$app/navigation';
	import { KeyRound, Plus, ShieldCheck, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import SortHeader from '#lib/components/SortHeader.svelte';
	import PasswordFields from '#lib/components/PasswordFields.svelte';
	import AdoptList from '#lib/components/AdoptList.svelte';
	import GrantsEditor from '#lib/components/GrantsEditor.svelte';
	import SecretDialog from '#lib/components/SecretDialog.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { createUserSchema, setPasswordSchema } from '#lib/schemas/databases.js';
	import {
		adoptDbObject,
		createDbUser,
		deleteDbUser,
		privLabel,
		resetDbUserPassword,
		updateDbUserGrants,
		type Database,
		type DBUser,
		type DbLive,
		type DbServer
	} from '#lib/api/databases.js';
	import { formError as mapFormError, requestError } from '#lib/errors.js';

	let {
		rows,
		options,
		info,
		live,
		sort,
		ontoggle,
		createOpen = $bindable()
	}: { rows: DBUser[]; options: Database[]; info: DbServer; live: DbLive | null; sort: string; ontoggle: (f: string) => void; createOpen: boolean } = $props();

	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';
	const btn = 'text-[11px] tracking-[0.14em] uppercase';

	// A generated password is held here only until its dialog closes.
	let secret = $state<{ user: string; password: string } | null>(null);
	const grantsBody = (v: Record<number, string>) =>
		Object.entries(v).map(([id, privileges]) => ({ database_id: Number(id), privileges }));

	// --- create ---
	let formError = $state('');
	let newGrants = $state<Record<number, string>>({});
	// /db-server data is static for the page's lifetime, so schemas and defaults are built once.
	const boot = untrack(() => info);
	const createSchema = createUserSchema(boot, boot);
	const create = superForm(defaults({ name: '', host: boot.hosts[0] ?? 'localhost', generate: true, password: '' }, zod4(createSchema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(createSchema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid) return;
			const d = form.data;
			let u: DBUser;
			try {
				u = await createDbUser({
					name: d.name,
					host: d.host,
					...(d.generate ? { generate_password: true } : { password: d.password }),
					grants: grantsBody(newGrants)
				});
			} catch (e) {
				formError = mapFormError(form, e);
				return;
			}
			create.form.update((f) => ({ ...f, password: '' }), { taint: false });
			if (u.password) secret = { user: `${u.name}@${u.host}`, password: u.password };
			createOpen = false;
			await invalidateAll();
		}
	});
	const { form: cf, errors: ce, enhance: cenhance, submitting: csub } = create;
	$effect(() => {
		if (createOpen)
			untrack(() => {
				create.reset();
				newGrants = {};
				formError = '';
			});
	});

	$effect(() => {
		if (!createOpen) untrack(() => ($cf.password = ''));
	});

	// --- change password ---
	let pwUser = $state<DBUser | null>(null);
	let pwError = $state('');
	const pwSchema = setPasswordSchema(boot);
	const pw = superForm(defaults({ generate: true, password: '' }, zod4(pwSchema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(pwSchema),
		resetForm: false,
		async onUpdate({ form }) {
			pwError = '';
			if (!form.valid || !pwUser) return;
			const d = form.data;
			let u: DBUser;
			try {
				u = await resetDbUserPassword(pwUser.id, d.generate ? { generate_password: true } : { password: d.password });
			} catch (e) {
				pwError = mapFormError(form, e);
				return;
			}
			pw.form.update((f) => ({ ...f, password: '' }), { taint: false });
			if (u.password) secret = { user: `${u.name}@${u.host}`, password: u.password };
			pwUser = null;
			await invalidateAll();
		}
	});
	const { form: pf, errors: pe, enhance: penhance, submitting: psub } = pw;
	$effect(() => {
		if (pwUser === null) untrack(() => ($pf.password = ''));
	});
	function openPassword(u: DBUser) {
		pw.reset();
		pwError = '';
		pwUser = u;
	}

	// --- grants ---
	let grantUser = $state<DBUser | null>(null);
	let grants = $state<Record<number, string>>({});
	let grantError = $state('');
	let grantBusy = $state(false);
	function openGrants(u: DBUser) {
		grants = Object.fromEntries(u.grants.map((g) => [g.database_id, g.privileges]));
		grantError = '';
		grantBusy = false;
		grantUser = u;
	}
	async function saveGrants() {
		if (!grantUser || grantBusy) return;
		grantBusy = true;
		grantError = '';
		try {
			await updateDbUserGrants(grantUser.id, grantsBody(grants));
		} catch (e) {
			grantError =
				e instanceof ApiError && e.fields.length
					? `${e.message}: ${e.fields.map((f) => `${f.field} ${f.message}`).join('; ')}`
					: requestError(e);
			return;
		} finally {
			grantBusy = false;
		}
		grantUser = null;
		await invalidateAll();
	}

	// --- adopt ---
	const found = $derived(
		(live?.users ?? [])
			.filter((u) => !u.registered && u.adoptable)
			.map((u) => ({ id: `${u.user}@${u.host}`, label: `${u.user}@${u.host}`, detail: '', user: u }))
	);
	async function adopt(id: string) {
		const u = found.find((f) => f.id === id)?.user;
		if (!u) return;
		await adoptDbObject({ type: 'user', name: u.user, host: u.host });
		await invalidateAll();
	}

	// --- delete ---
	let toDelete = $state<DBUser | null>(null);
	let delBusy = $state(false);
	let delError = $state('');
	async function remove() {
		if (!toDelete) return;
		delBusy = true;
		delError = '';
		try {
			await deleteDbUser(toDelete.id);
		} catch (e) {
			delError = requestError(e);
			return;
		} finally {
			delBusy = false;
		}
		toDelete = null;
		await invalidateAll();
	}
</script>

{#if rows.length > 0}
<div class="border bg-card">
	<Table class="w-full text-sm max-md:block">
		<thead class="border-b max-md:sr-only">
			<tr>
				<SortHeader field="name" label="User" {sort} {ontoggle} />
				<SortHeader field="host" label="Host" {sort} {ontoggle} />
				<th scope="col" class={th}>Databases</th>
				<SortHeader field="updated_at" label="Updated" {sort} {ontoggle} />
				<th scope="col" class={th}><span class="sr-only">Actions</span></th>
			</tr>
		</thead>
		<tbody class="max-md:block">
			{#each rows as u (u.id)}
				<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
					<td class="{td} font-medium">{u.name}</td>
					<td class={td}><span class="text-muted-foreground md:hidden">Host </span>{u.host}</td>
					<td class={td}>
						{#if u.grants.length === 0}<span class="text-muted-foreground">none</span>{:else}
							{u.grants.map((g) => `${g.database} (${privLabel(g.privileges)})`).join(', ')}
						{/if}
					</td>
					<td class="{td} text-muted-foreground"><span class="md:hidden">Updated </span><time datetime={u.updated_at}>{u.updated_at.slice(0, 10)}</time></td>
					<td class="px-3 py-2 text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
						<span class="inline-flex gap-1">
							<Button variant="outline" size="icon-sm" aria-label="Grants for {u.name}@{u.host}" onclick={() => openGrants(u)}><ShieldCheck /></Button>
							<Button variant="outline" size="icon-sm" aria-label="Change password for {u.name}@{u.host}" onclick={() => openPassword(u)}><KeyRound /></Button>
							<Button variant="outline" size="icon-sm" aria-label="Delete user {u.name}@{u.host}" onclick={() => { delError = ''; delBusy = false; toDelete = u; }}><Trash2 /></Button>
						</span>
					</td>
				</tr>
			{/each}
		</tbody>
	</Table>
</div>
{/if}

<AdoptList title="Found on server, not managed" noun="user" items={found} onadopt={adopt} />

<Modal bind:open={createOpen} title="Create database user">
	<form method="POST" use:cenhance novalidate class="grid gap-4">
		<Field id="user-name" label="Username" error={$ce.name} hint="1-32 characters: lowercase letters, digits and _, starting with a letter. Not a reserved name ({info.reserved_names.join(', ')}).">
			<Input id="user-name" bind:value={$cf.name} autocomplete="off" spellcheck="false" aria-invalid={$ce.name ? 'true' : undefined} aria-describedby="user-name-hint{$ce.name ? ' user-name-err' : ''}" />
		</Field>
		<Field id="user-host" label="Allowed host" error={$ce.host} hint="Enter the connecting server’s IP address or hostname.">
   <Input id="user-host" bind:value={$cf.host} list="db-host-suggestions" spellcheck="false" />
   <datalist id="db-host-suggestions">{#each info.hosts as host}<option value={host}></option>{/each}</datalist>
  </Field>
		<PasswordFields bind:generate={$cf.generate} bind:password={$cf.password} error={$ce.password} min={info.password.min} max={info.password.max} prefix="new-user" />
		<GrantsEditor databases={options} bind:value={newGrants} privileges={info.privileges} privilegeList={info.privilege_list} prefix="new-grant" />
		{#if formError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{formError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (createOpen = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$csub} class={btn}><Plus />Create user</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => pwUser !== null, (v) => { if (!v) pwUser = null; }} title="Change password">
	<form method="POST" use:penhance novalidate class="grid gap-4">
		<p class="text-sm">New password for <strong>{pwUser?.name}@{pwUser?.host}</strong></p>
		<PasswordFields bind:generate={$pf.generate} bind:password={$pf.password} error={$pe.password} min={info.password.min} max={info.password.max} prefix="chg-user" />
		{#if pwError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{pwError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (pwUser = null)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$psub} class={btn}><KeyRound />Change password</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => grantUser !== null, (v) => { if (!v) grantUser = null; }} title="Database grants" busy={grantBusy} wide>
	<div class="grid gap-4">
		<p class="text-sm">Database access for <strong>{grantUser?.name}@{grantUser?.host}</strong>. Saving replaces all of this user's grants.</p>
		<GrantsEditor databases={options} bind:value={grants} privileges={info.privileges} privilegeList={info.privilege_list} prefix="grant-{grantUser?.id}" />
		{#if grantError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{grantError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" disabled={grantBusy} onclick={() => (grantUser = null)} class={btn}>Cancel</Button>
			<Button disabled={grantBusy} onclick={saveGrants} class={btn}>Save grants</Button>
		</div>
	</div>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete database user">
	<div class="grid gap-4">
		<p class="text-sm">Delete the user <strong>{toDelete?.name}@{toDelete?.host}</strong>? Its grants are removed and it can no longer connect. The databases are not deleted.</p>
		{#if delError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{delError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toDelete = null)} class={btn}>Cancel</Button>
			<Button disabled={delBusy} onclick={remove} class="bg-destructive text-background {btn} hover:bg-destructive/80"><Trash2 />Delete user</Button>
		</div>
	</div>
</Modal>

<SecretDialog bind:secret />
