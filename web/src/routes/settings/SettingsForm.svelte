<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import { Save } from '@lucide/svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import Field from '#lib/components/Field.svelte';
	import { toast } from '#lib/toast.js';
	import { getTimezone, setACMEEmail, setTimezone, type ACMEEmail, type Timezone } from '#lib/api/system.js';
	import type { SiteRules } from '#lib/api/rules.js';
	import type { User } from '#lib/api/auth.js';
	import { can } from '#lib/access.js';
	import { requestError } from '#lib/errors.js';
	import { acmeEmailSchema } from '#lib/schemas/sites.js';
	import { RECONCILE_DELAY_MS, reconcileTimezoneSave, timezoneSavedMessage } from '#lib/timezone-save.js';

	let { timezone, acmeEmail, siteRules, user }: { timezone: Timezone; acmeEmail: ACMEEmail; siteRules?: SiteRules; user?: User | null } = $props();
	const canEdit = $derived(can(user, 'admin'));

	// svelte-ignore state_referenced_locally
	let zone = $state(timezone.zone);
	let filter = $state('');
	let busy = $state(false);
	let error = $state('');

	// svelte-ignore state_referenced_locally
	let savedEmail = $state(acmeEmail.email);
	// svelte-ignore state_referenced_locally
	let emailInput = $state(acmeEmail.email);
	let emailBusy = $state(false);
	let emailError = $state('');

	const emailChanged = $derived(emailInput.trim() !== savedEmail);

	const shown = $derived(
		timezone.zones.filter((z) => z === zone || z.toLowerCase().includes(filter.trim().toLowerCase()))
	);

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy || zone === timezone.zone) return;
		busy = true;
		error = '';
		const selected = zone;
		try {
			let message: string;
			try {
				message = timezoneSavedMessage(selected, (await setTimezone(selected)).nginx_restarting === true);
			} catch (err) {
				const out = await reconcileTimezoneSave(
					selected,
					err,
					async () => (await getTimezone()).zone,
					() => new Promise((r) => setTimeout(r, RECONCILE_DELAY_MS))
				);
				if (!out.ok) {
					error = out.error;
					return;
				}
				message = out.message;
			}
			toast.success(message);
			await invalidateAll();
		} finally {
			busy = false;
		}
	}

	async function saveEmail(e: SubmitEvent) {
		e.preventDefault();
		if (emailBusy || !emailChanged) return;
		const trimmed = emailInput.trim();
		emailError = '';
		if (trimmed !== '' && siteRules && !acmeEmailSchema(siteRules).safeParse(trimmed).success) {
			emailError = 'Enter an email address with a lowercase domain.';
			return;
		}
		emailBusy = true;
		try {
			const res = await setACMEEmail(trimmed);
			savedEmail = res.email;
			emailInput = res.email;
			toast.success(res.email ? `Default ACME email saved (${res.email})` : 'Default ACME email cleared');
			await invalidateAll();
		} catch (err) {
			emailError = requestError(err, true);
		} finally {
			emailBusy = false;
		}
	}
</script>

<div class="grid max-w-2xl gap-5">
<div class="border bg-card p-4">
	<form onsubmit={save} novalidate class="grid gap-4">
		<h2 class="text-sm font-semibold">Timezone</h2>
		<p class="text-xs text-muted-foreground">
			Sets the server clock's zone. Log timestamps, cron schedules and backups follow it. Nginx restarts a few seconds after saving so its logs pick it up; PHP sites keep their own <code>date.timezone</code>.
		</p>
		<Field id="tz-filter" label="Search zones">
			<Input id="tz-filter" bind:value={filter} placeholder="e.g. Berlin" autocomplete="off" spellcheck="false" disabled={!canEdit} />
		</Field>
		<Field id="tz" label="Timezone" hint="Current: {timezone.zone}">
			<NativeSelect id="tz" class="w-full" bind:value={zone} disabled={!canEdit} aria-describedby="tz-hint">
				{#each shown as z (z)}<option value={z}>{z}</option>{/each}
			</NativeSelect>
		</Field>
		{#if error}<Alert.Root variant="destructive">{error}</Alert.Root>{/if}
		{#if canEdit}
			<div><Button type="submit" disabled={busy || zone === timezone.zone} class="text-xs"><Save />{busy ? 'Saving…' : 'Save'}</Button></div>
		{:else}
			<p class="text-xs text-muted-foreground">Only admins can change server settings.</p>
		{/if}
	</form>
</div>

<div class="border bg-card p-4">
	<form onsubmit={saveEmail} novalidate class="grid gap-4">
		<h2 class="text-sm font-semibold">Let’s Encrypt contact email</h2>
		<p class="text-xs text-muted-foreground">
			Default email pre-filled when issuing Let’s Encrypt certificates in the panel and shared with <code>meow ssl</code>. Leave blank to clear.
		</p>
		<Field id="acme-email" label="Contact email" error={emailError}>
			<Input id="acme-email" type="email" bind:value={emailInput} placeholder="you@example.com" autocomplete="email" spellcheck="false" disabled={!canEdit} aria-invalid={!!emailError} aria-describedby={emailError ? 'acme-email-err' : undefined} />
		</Field>
		{#if emailError}<Alert.Root variant="destructive">{emailError}</Alert.Root>{/if}
		{#if canEdit}
			<div><Button type="submit" disabled={emailBusy || !emailChanged} class="text-xs"><Save />{emailBusy ? 'Saving…' : 'Save'}</Button></div>
		{:else}
			<p class="text-xs text-muted-foreground">Only admins can change server settings.</p>
		{/if}
	</form>
</div>
</div>
