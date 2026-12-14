<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { untrack } from 'svelte';
	import { panelForm } from '#lib/panel-form.svelte.js';
	import { Check, Copy, Plus, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import { runAction } from '#lib/run-action.js';
	import { stamp } from '#lib/api/backups.js';
	import { tokenSchema } from '#lib/schemas/security.js';
	import {
		copyText,
		createToken,
		EXPIRY_CHOICES,
		revokeToken,
		SCOPE_LABEL,
		tokenState,
		type ApiToken,
		type CreatedToken
	} from '#lib/api/security.js';
	import { btn } from '#lib/table-classes.js';

	let {
		tokens,
		createOpen = $bindable(false)
	}: {
		tokens: ApiToken[];
		createOpen?: boolean;
	} = $props();

	let actionError = $state('');
	let created = $state<CreatedToken | null>(null);
	let copied = $state(false);
	let copyFailed = $state(false);

	const initial = { name: '', scope: 'read' as 'read' | 'write', expires_in_days: 90 };
	const tf = panelForm(tokenSchema, {
		initial,
		submit: (d) => createToken(d),
		onSuccess(r) {
			created = r;
			copied = copyFailed = false;
			createOpen = false;
		}
	});
	const { form, errors, enhance, submitting, reset } = tf;

	$effect(() => {
		if (createOpen) {
			untrack(() => {
				reset({ data: initial });
			});
		}
	});

	async function copyToken() {
		copied = await copyText(created!.token);
		copyFailed = !copied;
	}

	let toRevoke = $state<ApiToken | null>(null);
	let busy = $state(false);
	async function revoke() {
		if (!toRevoke) return;
		const id = toRevoke.id;
		actionError = '';
		await runAction(() => revokeToken(id), {
			busy: (b) => (busy = b),
			onError: (m) => (actionError = m),
			onSuccess: () => (toRevoke = null)
		});
	}
</script>

{#if actionError}<Alert.Root variant="destructive" class="mb-4">{actionError}</Alert.Root>{/if}

{#if tokens.length === 0}
	<EmptyState title="No API tokens yet" description="Create a token to let scripts and CI call the panel API without a login.">
		{#snippet actions()}<Button onclick={() => (createOpen = true)}><Plus />Create token</Button>{/snippet}
	</EmptyState>
{:else}
	{#snippet tokenNameCell(t: ApiToken)}
		{@const state = tokenState(t)}
		{t.name}
		{#if state !== 'active'}<Chip variant={state === 'revoked' ? 'bad' : 'muted'}>{state}</Chip>{/if}
	{/snippet}
	{#snippet tokenPrefixCell(t: ApiToken)}
		<code>{t.prefix}…</code>
	{/snippet}
	{#snippet tokenActionsCell(t: ApiToken)}
		{#if tokenState(t) === 'active'}
			<Button variant="outline" size="icon-sm" aria-label="Revoke token {t.name}" onclick={() => { actionError = ''; toRevoke = t; }}><Trash2 /></Button>
		{/if}
	{/snippet}
	{@const tokenColumns: ColumnDef<ApiToken, unknown>[] = [
		{ id: 'name', header: 'Name', meta: { cellClass: 'font-medium' }, cell: ({ row }) => renderSnippet(tokenNameCell, row.original) },
		{ id: 'token', header: 'Token', meta: { cellClass: 'text-xs' }, cell: ({ row }) => renderSnippet(tokenPrefixCell, row.original) },
		{ id: 'scope', header: 'Scope', meta: { cellClass: 'text-xs' }, accessorFn: (row) => SCOPE_LABEL[row.scope] },
		{ id: 'created', header: 'Created', meta: { cellClass: 'text-xs text-muted-foreground' }, accessorFn: (row) => stamp(row.created_at) },
		{ id: 'last_used', header: 'Last used', meta: { cellClass: 'text-xs text-muted-foreground' }, accessorFn: (row) => (row.last_used_at ? stamp(row.last_used_at) : 'Never') },
		{ id: 'expires', header: 'Expires', meta: { cellClass: 'text-xs text-muted-foreground' }, accessorFn: (row) => (row.expires_at ? stamp(row.expires_at) : 'Never') },
		{ id: 'actions', header: 'Actions', meta: { srOnlyHeader: true, cellClass: 'text-right max-md:px-0 max-md:py-1 max-md:text-left' }, cell: ({ row }) => renderSnippet(tokenActionsCell, row.original) }
	]}
	<DataTable data={tokens} columns={tokenColumns} getRowId={(t) => String(t.id)} />
{/if}

<p class="pt-3 text-xs text-muted-foreground">
	Send a token as <code>Authorization: Bearer lemp_…</code>. Read tokens can only use GET. Tokens cannot manage passwords, 2FA, sessions or other tokens.
</p>

<Modal bind:open={createOpen} title="Create API token">
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="tk-name" label="Name" error={$errors.name}>
			<Input id="tk-name" name="name" bind:value={$form.name} maxlength={64} aria-invalid={$errors.name ? 'true' : undefined} />
		</Field>
		<Field id="tk-scope" label="Access" error={$errors.scope}>
			<NativeSelect id="tk-scope" class="w-full" bind:value={$form.scope}>
				<option value="read">Read only (GET)</option>
				<option value="write">Read and write</option>
			</NativeSelect>
		</Field>
		<Field id="tk-exp" label="Expires" error={$errors.expires_in_days}>
			<NativeSelect id="tk-exp" class="w-full" bind:value={$form.expires_in_days}>
				{#each EXPIRY_CHOICES as [v, l]}<option value={v}>{l}</option>{/each}
			</NativeSelect>
		</Field>
		{#if tf.error}<Alert.Root variant="destructive">{tf.error}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" class={btn} onclick={() => (createOpen = false)}>Cancel</Button>
			<Button type="submit" class={btn} disabled={$submitting}>Create</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => created !== null, (v) => { if (!v) created = null; }} title="API token created">
	<div class="grid gap-4">
		<Alert.Root variant="destructive">This token is shown only once. It is stored hashed and cannot be shown again. Copy it now.</Alert.Root>
		<p class="text-sm">Token <strong>{created?.name}</strong> ({created ? SCOPE_LABEL[created.scope] : ''})</p>
		<code class="block border bg-background px-3 py-2 text-sm break-all select-all">{created?.token}</code>
		{#if copyFailed}<p role="alert" class="text-xs text-destructive">Could not copy. Select the token and copy it manually.</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={copyToken} class={btn}>
				{#if copied}<Check />Copied{:else}<Copy />Copy{/if}
			</Button>
			<Button onclick={() => (created = null)} class={btn}>Done</Button>
		</div>
	</div>
</Modal>

<Modal bind:open={() => toRevoke !== null, (v) => { if (!v) toRevoke = null; }} title="Revoke token">
	<div class="grid gap-4">
		<p class="text-sm">Revoke <strong>{toRevoke?.name}</strong>? Anything using it stops working immediately. This cannot be undone.</p>
		{#if actionError}<Alert.Root variant="destructive">{actionError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" class={btn} onclick={() => (toRevoke = null)}>Cancel</Button>
			<Button variant="destructive" class={btn} disabled={busy} onclick={revoke}>Revoke</Button>
		</div>
	</div>
</Modal>
