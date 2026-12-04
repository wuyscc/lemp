<script lang="ts">
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { invalidateAll } from '$app/navigation';
	import { KeyRound, RefreshCw, ShieldCheck, ShieldOff } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from '#lib/components/Field.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import QrCode from '#lib/components/QrCode.svelte';
	import RecoveryCodes from '#lib/components/RecoveryCodes.svelte';
	import { api } from '#lib/api.js';
	import { dbFormError, requestError } from '#lib/databases.js';
	import { disableSchema, enableSchema, regenSchema } from '#lib/schemas/security.js';
	import type { TotpStatus } from '#lib/security.js';

	let { status }: { status: TotpStatus } = $props();

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	let codes = $state<string[] | null>(null);

	// ---- setup ----
	let setupOpen = $state(false);
	let setup = $state<{ secret: string; uri: string } | null>(null);
	let setupError = $state('');
	const sf = superForm(defaults({ code: '' }, zod4(enableSchema)), {
		SPA: true,
		validators: zod4Client(enableSchema),
		resetForm: false,
		async onUpdate({ form }) {
			setupError = '';
			if (!form.valid) return;
			try {
				const r = await api<{ recovery_codes: string[] }>('POST', 'auth/2fa/enable', form.data);
				codes = r.recovery_codes;
			} catch (e) {
				setupError = dbFormError(form, e);
				return;
			}
			setupOpen = false;
			setup = null;
			await invalidateAll();
		}
	});
	const { form: sForm, errors: sErrors, enhance: sEnhance, submitting: sSubmitting, reset: sReset } = sf;
	async function openSetup() {
		setupError = '';
		setup = null;
		sReset({ data: { code: '' } });
		setupOpen = true;
		try {
			setup = await api<{ secret: string; uri: string }>('POST', 'auth/2fa/setup');
		} catch (e) {
			setupError = requestError(e);
		}
	}

	// ---- disable ----
	let disableOpen = $state(false);
	let disableError = $state('');
	const df = superForm(defaults({ password: '', code: '' }, zod4(disableSchema)), {
		SPA: true,
		validators: zod4Client(disableSchema),
		resetForm: false,
		async onUpdate({ form }) {
			disableError = '';
			if (!form.valid) return;
			try {
				await api('POST', 'auth/2fa/disable', form.data);
			} catch (e) {
				disableError = dbFormError(form, e);
				return;
			}
			disableOpen = false;
			await invalidateAll();
		}
	});
	const { form: dForm, errors: dErrors, enhance: dEnhance, submitting: dSubmitting, reset: dReset } = df;

	// ---- regenerate recovery codes ----
	let regenOpen = $state(false);
	let regenError = $state('');
	const rf = superForm(defaults({ code: '' }, zod4(regenSchema)), {
		SPA: true,
		validators: zod4Client(regenSchema),
		resetForm: false,
		async onUpdate({ form }) {
			regenError = '';
			if (!form.valid) return;
			try {
				const r = await api<{ recovery_codes: string[] }>('POST', 'auth/2fa/recovery/regenerate', form.data);
				codes = r.recovery_codes;
			} catch (e) {
				regenError = dbFormError(form, e);
				return;
			}
			regenOpen = false;
			await invalidateAll();
		}
	});
	const { form: rForm, errors: rErrors, enhance: rEnhance, submitting: rSubmitting, reset: rReset } = rf;
</script>

<Panel title="Two-factor authentication">
	<div class="grid gap-3 text-sm">
		<div class="flex items-center gap-2">
			<span class="size-1.5 {status.enabled ? 'bg-ok' : 'bg-destructive'}" aria-hidden="true"></span>
			{status.enabled ? 'Enabled' : 'Disabled'}
			{#if status.enabled}<Chip>{status.recovery_remaining} recovery {status.recovery_remaining === 1 ? 'code' : 'codes'} left</Chip>{/if}
		</div>
		<p class="text-xs text-muted-foreground">
			{status.enabled
				? 'Signing in needs a 6-digit code from your authenticator app, or a recovery code.'
				: 'Add a second step to sign in with an authenticator app (TOTP).'}
		</p>
		<div class="flex flex-wrap gap-2">
			{#if status.enabled}
				<Button variant="outline" class={btn} onclick={() => { disableError = ''; dReset({ data: { password: '', code: '' } }); disableOpen = true; }}><ShieldOff />Disable</Button>
				<Button variant="outline" class={btn} onclick={() => { regenError = ''; rReset({ data: { code: '' } }); regenOpen = true; }}><RefreshCw />New recovery codes</Button>
			{:else}
				<Button class={btn} onclick={openSetup}><ShieldCheck />Enable 2FA</Button>
			{/if}
		</div>
	</div>
</Panel>

<Modal bind:open={setupOpen} title="Enable two-factor authentication">
	<form method="POST" use:sEnhance novalidate class="grid gap-4">
		<p class="text-xs text-muted-foreground">Scan the QR code with an authenticator app, then enter the 6-digit code it shows. 2FA is not active until you do.</p>
		{#if setup}
			<div class="flex flex-wrap items-start gap-4">
				<QrCode value={setup.uri} />
				<div class="grid min-w-0 flex-1 gap-1.5 text-xs">
					<span class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Or enter this key</span>
					<code class="block border bg-background px-2 py-1.5 text-sm break-all select-all">{setup.secret}</code>
					<span class="text-muted-foreground">Time-based, SHA-1, 6 digits, 30 seconds.</span>
				</div>
			</div>
		{:else if !setupError}
			<p class="text-xs text-muted-foreground">Preparing…</p>
		{/if}
		<Field id="en-code" label="Code" error={$sErrors.code}>
			<Input id="en-code" name="code" inputmode="numeric" autocomplete="one-time-code" maxlength={7} bind:value={$sForm.code} aria-invalid={$sErrors.code ? 'true' : undefined} disabled={!setup} />
		</Field>
		{#if setupError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{setupError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" class={btn} onclick={() => (setupOpen = false)}>Cancel</Button>
			<Button type="submit" class={btn} disabled={$sSubmitting || !setup}><KeyRound />Verify and enable</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={disableOpen} title="Disable two-factor authentication">
	<form method="POST" use:dEnhance novalidate class="grid gap-4">
		<p class="text-xs text-muted-foreground">Confirm with your password and a current code or an unused recovery code.</p>
		<Field id="dis-pw" label="Password" error={$dErrors.password}>
			<Input id="dis-pw" name="password" type="password" autocomplete="current-password" bind:value={$dForm.password} aria-invalid={$dErrors.password ? 'true' : undefined} />
		</Field>
		<Field id="dis-code" label="Code or recovery code" error={$dErrors.code}>
			<Input id="dis-code" name="code" autocomplete="one-time-code" bind:value={$dForm.code} aria-invalid={$dErrors.code ? 'true' : undefined} />
		</Field>
		{#if disableError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{disableError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" class={btn} onclick={() => (disableOpen = false)}>Cancel</Button>
			<Button type="submit" variant="destructive" class={btn} disabled={$dSubmitting}>Disable 2FA</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={regenOpen} title="New recovery codes">
	<form method="POST" use:rEnhance novalidate class="grid gap-4">
		<p class="text-xs text-muted-foreground">This replaces all existing recovery codes. Enter a current 6-digit code to continue.</p>
		<Field id="rg-code" label="Code" error={$rErrors.code}>
			<Input id="rg-code" name="code" inputmode="numeric" autocomplete="one-time-code" maxlength={7} bind:value={$rForm.code} aria-invalid={$rErrors.code ? 'true' : undefined} />
		</Field>
		{#if regenError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{regenError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" class={btn} onclick={() => (regenOpen = false)}>Cancel</Button>
			<Button type="submit" class={btn} disabled={$rSubmitting}>Generate</Button>
		</div>
	</form>
</Modal>

<RecoveryCodes bind:codes />
