<script lang="ts">
	import { defaults, setError, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { goto, invalidateAll } from '$app/navigation';
	import { KeyRound, LogIn } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Label } from '#lib/components/ui/label/index.js';
	import { api, ApiError } from '#lib/api.js';
	import { loginSchema } from '#lib/schemas/auth.js';
	import { mfaSchema } from '#lib/schemas/security.js';

	let formError = $state('');
	// Second step: set once the password was accepted and the account has 2FA.
	let mfaToken = $state<string | null>(null);
	let recovery = $state(false);

	const { form, errors, enhance, submitting } = superForm(defaults(zod4(loginSchema)), {
		SPA: true,
		validators: zod4Client(loginSchema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid) return;
			try {
				const r = await api<{ mfa_required?: boolean; mfa_token?: string }>('POST', 'auth/login', form.data);
				if (r.mfa_required && r.mfa_token) {
					mfaToken = r.mfa_token;
					recovery = false;
					mReset({ data: { code: '' } });
					return;
				}
			} catch (e) {
				if (!(e instanceof ApiError)) throw e;
				if (e.fields.length) for (const f of e.fields) setError(form, f.field as 'username' | 'password', f.message);
				else formError = e.message;
				return;
			}
			await invalidateAll();
			await goto('/');
		}
	});

	const mf = superForm(defaults(zod4(mfaSchema)), {
		SPA: true,
		validators: zod4Client(mfaSchema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid || !mfaToken) return;
			const code = form.data.code.trim();
			try {
				await api('POST', 'auth/login/2fa', { mfa_token: mfaToken, ...(recovery ? { recovery_code: code } : { code }) });
			} catch (e) {
				if (!(e instanceof ApiError)) throw e;
				if (e.code === 'invalid_mfa_token') mfaToken = null; // expired: back to the password step
				formError = e.message;
				return;
			}
			await invalidateAll();
			await goto('/');
		}
	});
	const { form: mForm, errors: mErrors, enhance: mEnhance, submitting: mSubmitting, reset: mReset } = mf;
</script>

<svelte:head><title>Sign in · meow-lemp</title></svelte:head>

<div class="grid min-h-dvh place-items-center p-4">
	{#if mfaToken === null}
		<form method="POST" use:enhance novalidate class="w-full max-w-sm border bg-card">
			<div class="flex items-center gap-2 border-b px-4 py-3 text-xs font-semibold tracking-[0.2em] uppercase">
				<span class="size-2 bg-primary" aria-hidden="true"></span>meow-lemp
			</div>
			<div class="grid gap-4 p-4">
				{#each [['username', 'Username', 'username', 'text'], ['password', 'Password', 'current-password', 'password']] as const as [name, label, ac, type]}
					<div class="grid gap-1.5">
						<Label for={name} class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{label}</Label>
						<Input
							id={name}
							{name}
							{type}
							autocomplete={ac}
							bind:value={$form[name]}
							aria-invalid={$errors[name] ? 'true' : undefined}
							aria-describedby={$errors[name] ? `${name}-err` : undefined}
						/>
						{#if $errors[name]}<p id="{name}-err" class="text-xs text-destructive">{$errors[name]}</p>{/if}
					</div>
				{/each}
				{#if formError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{formError}</p>{/if}
				<Button type="submit" disabled={$submitting} class="h-9 text-[11px] tracking-[0.14em] uppercase">
					<LogIn />Sign in
				</Button>
			</div>
		</form>
	{:else}
		<form method="POST" use:mEnhance novalidate class="w-full max-w-sm border bg-card">
			<div class="flex items-center gap-2 border-b px-4 py-3 text-xs font-semibold tracking-[0.2em] uppercase">
				<span class="size-2 bg-primary" aria-hidden="true"></span>Two-factor sign-in
			</div>
			<div class="grid gap-4 p-4">
				<div class="grid gap-1.5">
					<Label for="code" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{recovery ? 'Recovery code' : 'Authentication code'}</Label>
					<Input
						id="code"
						name="code"
						inputmode={recovery ? 'text' : 'numeric'}
						autocomplete="one-time-code"
						bind:value={$mForm.code}
						aria-invalid={$mErrors.code ? 'true' : undefined}
						aria-describedby={$mErrors.code ? 'code-err' : undefined}
					/>
					{#if $mErrors.code}<p id="code-err" class="text-xs text-destructive">{$mErrors.code}</p>{/if}
					<p class="text-xs text-muted-foreground">{recovery ? 'Enter one of your unused recovery codes.' : 'Enter the 6-digit code from your authenticator app.'}</p>
				</div>
				{#if formError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{formError}</p>{/if}
				<Button type="submit" disabled={$mSubmitting} class="h-9 text-[11px] tracking-[0.14em] uppercase"><KeyRound />Verify</Button>
				<div class="flex justify-between text-xs">
					<button type="button" class="text-primary underline-offset-4 hover:underline" onclick={() => { recovery = !recovery; mReset({ data: { code: '' } }); formError = ''; }}>
						{recovery ? 'Use authenticator code' : 'Use a recovery code'}
					</button>
					<button type="button" class="text-muted-foreground underline-offset-4 hover:underline" onclick={() => { mfaToken = null; formError = ''; }}>Back</button>
				</div>
			</div>
		</form>
	{/if}
</div>
