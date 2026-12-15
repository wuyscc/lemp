<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import { Globe, Mail, Save } from '@lucide/svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Combobox from '#lib/components/Combobox.svelte';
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
	let busy = $state(false);
	let error = $state('');

	// svelte-ignore state_referenced_locally
	let savedEmail = $state(acmeEmail.email);
	// svelte-ignore state_referenced_locally
	let emailInput = $state(acmeEmail.email);
	let emailBusy = $state(false);
	let emailError = $state('');

	const emailChanged = $derived(emailInput.trim() !== savedEmail);

	const zones = $derived(timezone.zones.map((value) => ({
		value,
		label: value,
		filterValue: value.replaceAll('_', ' ') + ' ' + value
	})));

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

{#if !canEdit}
	<p class="mb-4 text-sm text-muted-foreground">Only admins can change server settings.</p>
{/if}

<div class="grid max-w-5xl gap-4 lg:grid-cols-2">
	<form onsubmit={save} novalidate class="flex min-w-0 flex-col gap-5 border bg-card p-5">
		<header class="grid gap-2">
			<h2 class="flex items-center gap-2 text-sm font-semibold">
				<Globe class="size-4 text-primary" aria-hidden="true" /> Server timezone
			</h2>
			<p class="text-xs leading-relaxed text-muted-foreground">
				Sets the local time for logs, cron jobs and backups.
			</p>
		</header>
		<Field id="tz" label="Timezone" hint={zone !== timezone.zone ? 'Current: ' + timezone.zone : undefined}>
			<Combobox
				id="tz"
				value={zone}
				displayLabel={zone}
				items={zones}
				placeholder="Search by city or region…"
				emptyText="No matching timezones."
				disabled={!canEdit || busy}
				describedby={zone !== timezone.zone ? 'tz-hint' : undefined}
				onSelect={(value) => { zone = value; error = ''; }}
			/>
		</Field>
		<p class="text-xs leading-relaxed text-muted-foreground">
			Nginx restarts a few seconds after saving. PHP sites keep their own <code>date.timezone</code>.
		</p>
		{#if error}<Alert.Root variant="destructive">{error}</Alert.Root>{/if}
		{#if canEdit}
			<footer class="mt-auto flex justify-end border-t pt-4">
				<Button type="submit" disabled={busy || zone === timezone.zone} class="text-xs">
					<Save />{busy ? 'Saving…' : 'Save timezone'}
				</Button>
			</footer>
		{/if}
	</form>

	<form onsubmit={saveEmail} novalidate class="flex min-w-0 flex-col gap-5 border bg-card p-5">
		<header class="grid gap-2">
			<h2 class="flex items-center gap-2 text-sm font-semibold">
				<Mail class="size-4 text-primary" aria-hidden="true" /> Let’s Encrypt
			</h2>
			<p class="text-xs leading-relaxed text-muted-foreground">
				Sets the default contact for new certificates.
			</p>
		</header>
		<Field id="acme-email" label="Contact email" error={emailError}>
			<Input
				id="acme-email"
				type="email"
				bind:value={emailInput}
				placeholder="you@example.com"
				autocomplete="email"
				spellcheck="false"
				disabled={!canEdit || emailBusy}
				aria-invalid={!!emailError}
				aria-describedby={emailError ? 'acme-email-err' : undefined}
			/>
		</Field>
		<p class="text-xs leading-relaxed text-muted-foreground">
			The panel and <code>meow ssl</code> share this address. Clear the field and save to remove the default.
		</p>
		{#if canEdit}
			<footer class="mt-auto flex justify-end border-t pt-4">
				<Button type="submit" disabled={emailBusy || !emailChanged} class="text-xs">
					<Save />{emailBusy ? 'Saving…' : 'Save email'}
				</Button>
			</footer>
		{/if}
	</form>
</div>
