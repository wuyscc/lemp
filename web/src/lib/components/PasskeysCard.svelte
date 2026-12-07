<script lang="ts">
	import { onMount } from 'svelte';
	import { invalidateAll } from '$app/navigation';
	import { Fingerprint, KeyRound, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import { stamp } from '#lib/api/backups.js';
	import { ApiError } from '#lib/api/client.js';
	import { deletePasskey, type Passkey } from '#lib/api/security.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.svelte.js';
	import { isWebAuthnSupported, registerPasskey } from '#lib/webauthn.js';

	let { passkeys = [] }: { passkeys: Passkey[] } = $props();

	const btn = 'text-[11px] tracking-[0.14em] uppercase';

	let supported = $state(false);
	onMount(() => {
		supported = isWebAuthnSupported();
	});

	let name = $state('');
	let registering = $state(false);

	let deleteTarget = $state<Passkey | null>(null);
	let deleting = $state(false);

	async function handleRegister(e: SubmitEvent) {
		e.preventDefault();
		if (registering || !supported) return;
		registering = true;
		try {
			await registerPasskey(name);
			name = '';
			toast.success('Passkey registered');
			await invalidateAll();
		} catch (err) {
			toast.error(err instanceof ApiError ? requestError(err) : err instanceof Error ? err.message : 'Failed to register passkey');
		} finally {
			registering = false;
		}
	}

	async function confirmDelete() {
		if (!deleteTarget || deleting) return;
		deleting = true;
		try {
			await deletePasskey(deleteTarget.id);
			deleteTarget = null;
			toast.success('Passkey removed');
			await invalidateAll();
		} catch (err) {
			toast.error(requestError(err));
		} finally {
			deleting = false;
		}
	}
</script>

<Panel title="Passkeys" count={passkeys.length}>
	<div class="grid gap-4 text-sm">
		<p class="text-xs text-muted-foreground">
			Use a hardware security key or device biometrics (Touch ID, Face ID, Windows Hello) as a second factor when signing in.
		</p>

		{#if passkeys.length > 0}
			<ul class="grid gap-2">
				{#each passkeys as p (p.id)}
					<li class="flex items-center justify-between gap-3 border px-3 py-2">
						<span class="flex min-w-0 items-center gap-2.5">
							<KeyRound class="size-4 shrink-0 text-muted-foreground" />
							<span class="min-w-0">
								<span class="block truncate font-medium">{p.name}</span>
								<span class="block text-xs text-muted-foreground">
									Added {stamp(p.created_at)} UTC · {p.last_used_at ? `Last used ${stamp(p.last_used_at)} UTC` : 'Never used'}
								</span>
							</span>
						</span>
						<Button
							variant="outline"
							size="icon-sm"
							aria-label="Remove passkey {p.name}"
							onclick={() => (deleteTarget = p)}
						>
							<Trash2 />
						</Button>
					</li>
				{/each}
			</ul>
		{:else}
			<p class="text-xs text-muted-foreground">No passkeys registered yet.</p>
		{/if}

		{#if supported}
			<form onsubmit={handleRegister} class="flex flex-wrap items-center gap-2">
				<Input
					bind:value={name}
					placeholder="Passkey name (e.g. MacBook Touch ID)"
					aria-label="Passkey name"
					maxlength={64}
					disabled={registering}
					class="min-w-48 flex-1"
				/>
				<Button type="submit" variant="outline" disabled={registering} class={btn}>
					<Fingerprint />{registering ? 'Waiting for passkey…' : 'Register passkey'}
				</Button>
			</form>
		{:else}
			<p class="text-xs text-muted-foreground">
				Passkeys require a WebAuthn-compatible browser over HTTPS (or localhost).
			</p>
		{/if}
	</div>
</Panel>

<Modal
	bind:open={() => deleteTarget !== null, (v) => {
		if (!v && !deleting) deleteTarget = null;
	}}
	title="Remove passkey"
>
	{#if deleteTarget}
		<div class="grid gap-4 text-sm">
			<p class="text-xs text-muted-foreground">
				Remove <span class="font-medium text-foreground">{deleteTarget.name}</span>? It will no longer work as a second factor when signing in.
			</p>
			<div class="flex justify-end gap-2">
				<Button variant="outline" class={btn} disabled={deleting} onclick={() => (deleteTarget = null)}>Cancel</Button>
				<Button variant="destructive" class={btn} disabled={deleting} onclick={confirmDelete}>
					{deleting ? 'Removing…' : 'Remove'}
				</Button>
			</div>
		</div>
	{/if}
</Modal>
