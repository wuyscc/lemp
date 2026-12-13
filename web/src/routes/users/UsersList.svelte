<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { untrack } from 'svelte';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { invalidate } from '$app/navigation';
	import { Ban, CircleCheck, KeyRound, Plus, Trash2, UserRound } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import Chip from '#lib/components/Chip.svelte';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import Field from '#lib/components/Field.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import PasswordFields from '#lib/components/PasswordFields.svelte';
	import SecretDialog from '#lib/components/SecretDialog.svelte';
	import { formError as mapFormError, requestError } from '#lib/errors.js';
	import { stamp } from '#lib/api/backups.js';
	import { toast } from '#lib/toast.js';
	import type { Role, User } from '#lib/api/auth.js';
	import { can } from '#lib/access.js';
	import {
		createUser,
		deleteUser,
		isLastAdmin,
		resetUserPassword,
		ROLE_HELP,
		ROLES,
		updateUser,
		type ManagedUser
	} from '#lib/api/users.js';
	import {
		createPanelUserSchema,
		PANEL_PASSWORD_MAX,
		PANEL_PASSWORD_MIN,
		resetPanelPasswordSchema
	} from '#lib/schemas/users.js';

	let { users, me }: { users: ManagedUser[]; me: User | null } = $props();

	const td = 'max-md:block max-md:px-0 max-md:py-0.5 max-md:wrap-anywhere';
	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const refresh = () => invalidate('app:users');
	const canManage = $derived(can(me, 'admin'));

	// A generated password is held here only until its dialog closes.
	let secret = $state<{ user: string; password: string } | null>(null);

	// --- create ---
	let createOpen = $state(false);
	let createError = $state('');
	const createInitial = { username: '', role: 'operator' as Role, generate: true, password: '' };
	const create = superForm(defaults(createInitial, zod4(createPanelUserSchema)), {
		SPA: true,
		invalidateAll: false,
		dataType: 'json',
		validators: zod4Client(createPanelUserSchema),
		resetForm: false,
		async onUpdate({ form }) {
			createError = '';
			if (!form.valid) return;
			const d = form.data;
			let u: ManagedUser & { password?: string };
			try {
				u = await createUser({ username: d.username, role: d.role, ...(d.generate ? {} : { password: d.password }) });
			} catch (e) {
				createError = mapFormError(form, e);
				return;
			}
			create.form.update((f) => ({ ...f, password: '' }), { taint: false });
			if (u.password) secret = { user: u.username, password: u.password };
			else toast.success(`Added ${u.username}`);
			createOpen = false;
			await refresh();
		}
	});
	const { form: cf, errors: ce, enhance: cenhance, submitting: csub } = create;
	$effect(() => {
		if (createOpen)
			untrack(() => {
				create.reset({ data: createInitial });
				createError = '';
			});
		else untrack(() => ($cf.password = ''));
	});

	// --- role ---
	let roleUser = $state<ManagedUser | null>(null);
	let roleValue = $state<Role>('viewer');
	let roleError = $state('');
	let roleBusy = $state(false);
	function openRole(u: ManagedUser) {
		roleUser = u;
		roleValue = u.role;
		roleError = '';
	}
	async function saveRole(e: SubmitEvent) {
		e.preventDefault();
		if (!roleUser || roleBusy) return;
		roleBusy = true;
		roleError = '';
		try {
			await updateUser(roleUser.id, { role: roleValue });
		} catch (err) {
			roleError = requestError(err);
			return;
		} finally {
			roleBusy = false;
		}
		toast.success(`${roleUser.username} is now ${roleValue}`);
		roleUser = null;
		await refresh();
	}

	// --- disable / enable ---
	let toggleUser = $state<ManagedUser | null>(null);
	let toggleError = $state('');
	let toggleBusy = $state(false);
	async function toggle() {
		if (!toggleUser || toggleBusy) return;
		const disabled = !toggleUser.disabled;
		toggleBusy = true;
		toggleError = '';
		try {
			await updateUser(toggleUser.id, { disabled });
		} catch (err) {
			toggleError = requestError(err);
			return;
		} finally {
			toggleBusy = false;
		}
		toast.success(`${toggleUser.username} ${disabled ? 'disabled' : 'enabled'}`);
		toggleUser = null;
		await refresh();
	}

	// --- reset password ---
	let pwUser = $state<ManagedUser | null>(null);
	let pwError = $state('');
	const pw = superForm(defaults({ generate: true, password: '' }, zod4(resetPanelPasswordSchema)), {
		SPA: true,
		invalidateAll: false,
		dataType: 'json',
		validators: zod4Client(resetPanelPasswordSchema),
		resetForm: false,
		async onUpdate({ form }) {
			pwError = '';
			if (!form.valid || !pwUser) return;
			const d = form.data;
			let out: { password?: string };
			try {
				out = await resetUserPassword(pwUser.id, d.generate ? {} : { password: d.password });
			} catch (e) {
				pwError = mapFormError(form, e);
				return;
			}
			pw.form.update((f) => ({ ...f, password: '' }), { taint: false });
			if (out.password) secret = { user: pwUser.username, password: out.password };
			else toast.success(`Password reset for ${pwUser.username}`);
			pwUser = null;
			await refresh();
		}
	});
	const { form: pf, errors: pe, enhance: penhance, submitting: psub } = pw;
	$effect(() => {
		if (pwUser === null) untrack(() => ($pf.password = ''));
	});
	function openPassword(u: ManagedUser) {
		pw.reset();
		pwError = '';
		pwUser = u;
	}

	// --- delete ---
	let toDelete = $state<ManagedUser | null>(null);
	let delBusy = $state(false);
	let delError = $state('');
	async function remove() {
		if (!toDelete || delBusy) return;
		delBusy = true;
		delError = '';
		try {
			await deleteUser(toDelete.id);
		} catch (e) {
			delError = requestError(e);
			return;
		} finally {
			delBusy = false;
		}
		toast.success(`Deleted ${toDelete.username}`);
		toDelete = null;
		await refresh();
	}
</script>

<PageHeader title="Users" subtitle="Who can sign in to the panel and what each person may do">
	{#if canManage}
		<Button onclick={() => (createOpen = true)} class={btn}><Plus />Add user</Button>
	{/if}
</PageHeader>

{#if users.length === 0}
	<EmptyState icon={UserRound} title="No panel users"
		description="Add a user to let another person sign in. Pick a role to decide what they may change.">
		{#snippet actions()}
			<Button onclick={() => (createOpen = true)} class={btn}><Plus />Add user</Button>
		{/snippet}
	</EmptyState>
{:else}
	<div class="border bg-card">
		<Table.Root class="max-md:block">
			<Table.Header class="max-md:sr-only">
				<Table.Row>
					<Table.Head>Username</Table.Head>
					<Table.Head>Role</Table.Head>
					<Table.Head>2FA</Table.Head>
					<Table.Head>Status</Table.Head>
					<Table.Head>Created</Table.Head>
					<Table.Head><span class="sr-only">Actions</span></Table.Head>
				</Table.Row>
			</Table.Header>
			<Table.Body class="max-md:block">
				{#each users as u (u.id)}
					{@const self = u.id === me?.id}
					{@const last = isLastAdmin(u, users)}
					<Table.Row class="max-md:block max-md:p-3 {u.disabled ? 'text-muted-foreground' : ''}">
						<Table.Cell class="{td} font-medium">
							{u.username}
							{#if self}<span class="text-xs font-normal text-muted-foreground">(you)</span>{/if}
						</Table.Cell>
						<Table.Cell class={td}><Chip>{u.role}</Chip></Table.Cell>
						<Table.Cell class="{td} text-xs">
							{#if u.totp_enabled || (u.passkey_count ?? 0) > 0}
								{[u.totp_enabled ? 'Code' : '', (u.passkey_count ?? 0) > 0 ? `${u.passkey_count} passkey${u.passkey_count === 1 ? '' : 's'}` : ''].filter(Boolean).join(', ')}
							{:else}
								<span class="text-muted-foreground">Off</span>
							{/if}
						</Table.Cell>
						<Table.Cell class="{td} text-xs">
							{#if u.disabled}<Chip>disabled</Chip>{:else if u.must_change}Must change password{:else}Active{/if}
						</Table.Cell>
						<Table.Cell class="{td} text-xs text-muted-foreground">{stamp(u.created_at)}</Table.Cell>
						<Table.Cell class="text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
							{#if canManage}
								<div class="inline-flex flex-wrap gap-1.5">
									<Button variant="outline" size="sm" class={btn} onclick={() => openRole(u)}
										disabled={last} title={last ? 'The panel needs at least one enabled admin' : undefined}>Role</Button>
									<Button variant="outline" size="icon-sm" aria-label="Reset password for {u.username}" title="Reset password"
										disabled={self} onclick={() => openPassword(u)}><KeyRound /></Button>
									<Button variant="outline" size="icon-sm" aria-label="{u.disabled ? 'Enable' : 'Disable'} {u.username}" title={u.disabled ? 'Enable' : 'Disable'}
										disabled={self || last} onclick={() => { toggleError = ''; toggleUser = u; }}>
										{#if u.disabled}<CircleCheck />{:else}<Ban />{/if}
									</Button>
									<Button variant="outline" size="icon-sm" aria-label="Delete {u.username}" title="Delete"
										disabled={self || last} onclick={() => { delError = ''; toDelete = u; }}><Trash2 /></Button>
								</div>
							{/if}
						</Table.Cell>
					</Table.Row>
				{/each}
			</Table.Body>
		</Table.Root>
	</div>
{/if}

<p class="pt-3 text-xs text-muted-foreground">
	New users must change their password at first sign-in. The panel always keeps one enabled admin, and you cannot disable or delete your own account.
</p>

{#snippet roleHelp()}
	<ul class="grid gap-1 text-xs text-muted-foreground">
		{#each ROLES as r (r)}<li><strong class="font-medium text-foreground">{r}</strong>: {ROLE_HELP[r]}</li>{/each}
	</ul>
{/snippet}

<Modal bind:open={createOpen} title="Add user" busy={$csub}>
	<form method="POST" use:cenhance novalidate class="grid gap-4">
		<Field id="nu-name" label="Username" error={$ce.username}>
			<Input id="nu-name" bind:value={$cf.username} maxlength={64} autocomplete="off" spellcheck="false" aria-invalid={$ce.username ? 'true' : undefined} />
		</Field>
		<Field id="nu-role" label="Role" error={$ce.role}>
			<NativeSelect id="nu-role" class="w-full" bind:value={$cf.role}>
				{#each ROLES as r (r)}<option value={r}>{r}</option>{/each}
			</NativeSelect>
		</Field>
		{@render roleHelp()}
		<PasswordFields prefix="nu" bind:generate={$cf.generate} bind:password={$cf.password} error={$ce.password}
			min={PANEL_PASSWORD_MIN} max={PANEL_PASSWORD_MAX} rule="" />
		{#if createError}<Alert.Root variant="destructive">{createError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" class={btn} onclick={() => (createOpen = false)}>Cancel</Button>
			<Button type="submit" class={btn} disabled={$csub}>Add user</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => roleUser !== null, (v) => { if (!v) roleUser = null; }} title="Change role" busy={roleBusy}>
	<form onsubmit={saveRole} class="grid gap-4">
		<Field id="ur-role" label="Role for {roleUser?.username}">
			<NativeSelect id="ur-role" class="w-full" bind:value={roleValue}>
				{#each ROLES as r (r)}<option value={r}>{r}</option>{/each}
			</NativeSelect>
		</Field>
		{@render roleHelp()}
		{#if roleUser?.id === me?.id && roleValue !== 'admin'}
			<Alert.Root>You will lose access to users and server settings as soon as you save.</Alert.Root>
		{/if}
		{#if roleError}<Alert.Root variant="destructive">{roleError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" class={btn} onclick={() => (roleUser = null)}>Cancel</Button>
			<Button type="submit" class={btn} disabled={roleBusy || roleValue === roleUser?.role}>Save</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => toggleUser !== null, (v) => { if (!v) toggleUser = null; }} title={toggleUser?.disabled ? 'Enable user' : 'Disable user'} busy={toggleBusy}>
	<div class="grid gap-4">
		{#if toggleUser?.disabled}
			<p class="text-sm">Let <strong>{toggleUser?.username}</strong> sign in again? API tokens revoked when they were disabled stay revoked.</p>
		{:else}
			<p class="text-sm">Disable <strong>{toggleUser?.username}</strong>? They are signed out at once, cannot sign in, and their API tokens are revoked.</p>
		{/if}
		{#if toggleError}<Alert.Root variant="destructive">{toggleError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" class={btn} onclick={() => (toggleUser = null)}>Cancel</Button>
			<Button variant={toggleUser?.disabled ? 'default' : 'destructive'} class={btn} disabled={toggleBusy} onclick={toggle}>
				{toggleUser?.disabled ? 'Enable' : 'Disable'}
			</Button>
		</div>
	</div>
</Modal>

<Modal bind:open={() => pwUser !== null, (v) => { if (!v) pwUser = null; }} title="Reset password" busy={$psub}>
	<form method="POST" use:penhance novalidate class="grid gap-4">
		<p class="text-sm">Set a new password for <strong>{pwUser?.username}</strong>. They are signed out and must change it at their next sign-in.</p>
		<PasswordFields prefix="rp" bind:generate={$pf.generate} bind:password={$pf.password} error={$pe.password}
			min={PANEL_PASSWORD_MIN} max={PANEL_PASSWORD_MAX} rule="" />
		{#if pwError}<Alert.Root variant="destructive">{pwError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" class={btn} onclick={() => (pwUser = null)}>Cancel</Button>
			<Button type="submit" class={btn} disabled={$psub}>Reset password</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete user" busy={delBusy}>
	<div class="grid gap-4">
		<p class="text-sm">Delete <strong>{toDelete?.username}</strong>? Their sessions, API tokens and second factors are removed, and sites they own fall back to admins. This cannot be undone. Disable the user instead to keep the account.</p>
		{#if delError}<Alert.Root variant="destructive">{delError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" class={btn} onclick={() => (toDelete = null)}>Cancel</Button>
			<Button variant="destructive" class={btn} disabled={delBusy} onclick={remove}>Delete</Button>
		</div>
	</div>
</Modal>

<SecretDialog bind:secret />
