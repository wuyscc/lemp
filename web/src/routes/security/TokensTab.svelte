<script lang="ts">
	import EmptyState from '#lib/components/EmptyState.svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { untrack } from 'svelte';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { invalidateAll } from '$app/navigation';
	import { Check, Copy, Plus, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import { formError, requestError } from '#lib/errors.js';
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

	let {
		tokens,
		createOpen = $bindable(false)
	}: {
		tokens: ApiToken[];
		createOpen?: boolean;
	} = $props();

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const td = 'max-md:block max-md:px-0 max-md:py-0.5 max-md:wrap-anywhere';

	let actionError = $state('');
	let createError = $state('');
	let created = $state<CreatedToken | null>(null);
	let copied = $state(false);
	let copyFailed = $state(false);

	const initial = { name: '', scope: 'read' as 'read' | 'write', expires_in_days: 90 };
	const tf = superForm(defaults(initial, zod4(tokenSchema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(tokenSchema),
		resetForm: false,
		async onUpdate({ form }) {
			createError = '';
			if (!form.valid) return;
			try {
				created = await createToken(form.data);
			} catch (e) {
				createError = formError(form, e);
				return;
			}
			copied = copyFailed = false;
			createOpen = false;
			await invalidateAll();
		}
	});
	const { form, errors, enhance, submitting, reset } = tf;

	$effect(() => {
		if (createOpen) {
			untrack(() => {
				createError = '';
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
		busy = true;
		actionError = '';
		try {
			await revokeToken(toRevoke.id);
		} catch (e) {
			actionError = requestError(e);
			return;
		} finally {
			busy = false;
		}
		toRevoke = null;
		await invalidateAll();
	}
</script>

{#if actionError}<Alert.Root variant="destructive" class="mb-4">{actionError}</Alert.Root>{/if}

{#if tokens.length === 0}
	<EmptyState title="No API tokens yet" description="Create a token to let scripts and CI call the panel API without a login.">
		{#snippet actions()}<Button onclick={() => (createOpen = true)}><Plus />Create token</Button>{/snippet}
	</EmptyState>
{:else}
	<div class="border bg-card">
		<Table.Root class="max-md:block">
			<Table.Header class="max-md:sr-only">
				<Table.Row>
					<Table.Head>Name</Table.Head>
					<Table.Head>Token</Table.Head>
					<Table.Head>Scope</Table.Head>
					<Table.Head>Created</Table.Head>
					<Table.Head>Last used</Table.Head>
					<Table.Head>Expires</Table.Head>
					<Table.Head><span class="sr-only">Actions</span></Table.Head>
				</Table.Row>
			</Table.Header>
			<Table.Body class="max-md:block">
				{#each tokens as t (t.id)}
					{@const state = tokenState(t)}
					<Table.Row class="max-md:block max-md:p-3">
						<Table.Cell class="{td} font-medium">
							{t.name}
							{#if state !== 'active'}<Chip>{state}</Chip>{/if}
						</Table.Cell>
						<Table.Cell class="{td} text-xs"><code>{t.prefix}…</code></Table.Cell>
						<Table.Cell class="{td} text-xs">{SCOPE_LABEL[t.scope]}</Table.Cell>
						<Table.Cell class="{td} text-xs text-muted-foreground">{stamp(t.created_at)}</Table.Cell>
						<Table.Cell class="{td} text-xs text-muted-foreground">{t.last_used_at ? stamp(t.last_used_at) : 'Never'}</Table.Cell>
						<Table.Cell class="{td} text-xs text-muted-foreground">{t.expires_at ? stamp(t.expires_at) : 'Never'}</Table.Cell>
						<Table.Cell class="text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
							{#if state === 'active'}
								<Button variant="outline" size="icon-sm" aria-label="Revoke token {t.name}" onclick={() => { actionError = ''; toRevoke = t; }}><Trash2 /></Button>
							{/if}
						</Table.Cell>
					</Table.Row>
				{/each}
			</Table.Body>
		</Table.Root>
	</div>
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
		{#if createError}<Alert.Root variant="destructive">{createError}</Alert.Root>{/if}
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
