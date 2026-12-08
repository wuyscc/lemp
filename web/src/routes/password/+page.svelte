<script lang="ts">
	import { untrack } from 'svelte';
	import { defaults, setError, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { goto, invalidateAll } from '$app/navigation';
	import { KeyRound, Eye, EyeOff, Check, Circle, ShieldCheck, ShieldAlert, UserPen } from '@lucide/svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Label } from '#lib/components/ui/label/index.js';
	import { changePassword, changeUsername } from '#lib/api/auth.js';
	import { ApiError } from '#lib/api/client.js';
	import { passwordSchema, usernameSchema } from '#lib/schemas/auth.js';

	let { data } = $props();
	let formError = $state('');
	let userError = $state('');
	let userSuccess = $state('');
	let showUserPw = $state(false);
	let show = $state<Record<'current' | 'new' | 'confirm', boolean>>({
		current: false,
		new: false,
		confirm: false
	});

	const { form, errors, enhance, submitting } = superForm(defaults(zod4(passwordSchema)), {
		SPA: true,
		validators: zod4Client(passwordSchema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid) return;
			try {
				await changePassword({ current: form.data.current, new: form.data.new });
			} catch (e) {
				if (!(e instanceof ApiError)) throw e;
				if (e.fields.length) for (const f of e.fields) setError(form, f.field as 'current' | 'new', f.message);
				else formError = e.message;
				return;
			}
			await invalidateAll();
			await goto('/');
		}
	});

	const {
		form: userForm,
		errors: userErrors,
		enhance: userEnhance,
		submitting: userSubmitting
	} = superForm(defaults({ username: untrack(() => data.user?.username ?? ''), current: '' }, zod4(usernameSchema)), {
		SPA: true,
		validators: zod4Client(usernameSchema),
		resetForm: false,
		async onUpdate({ form }) {
			userError = '';
			userSuccess = '';
			if (!form.valid) return;
			try {
				await changeUsername({
					username: form.data.username,
					current: form.data.current
				});
			} catch (e) {
				if (!(e instanceof ApiError)) throw e;
				if (e.fields.length) for (const f of e.fields) setError(form, f.field as 'username' | 'current', f.message);
				else userError = e.message;
				return;
			}
			$userForm.current = '';
			userSuccess = `Username updated to ${form.data.username}.`;
			await invalidateAll();
		}
	});

	const hasLength = $derived($form.new.length >= 12);
	const hasMixedCase = $derived(/[a-z]/.test($form.new) && /[A-Z]/.test($form.new));
	const hasNumOrSym = $derived(/[0-9]/.test($form.new) || /[^A-Za-z0-9]/.test($form.new));
	const matches = $derived($form.confirm.length > 0 && $form.new === $form.confirm);

	const strength = $derived.by(() => {
		if (!$form.new) return 0;
		let score = 0;
		if (hasLength) score++;
		if ($form.new.length >= 16) score++;
		if (hasMixedCase) score++;
		if (hasNumOrSym) score++;
		return score;
	});

	const strengthLabel = $derived(
		['', 'Weak', 'Fair', 'Good', 'Strong'][strength]
	);

	const strengthColor = $derived(
		['bg-muted', 'bg-destructive', 'bg-amber-500', 'bg-primary', 'bg-ok'][strength]
	);

	const fields = [
		['current', 'Current password', 'current-password'],
		['new', 'New password', 'new-password'],
		['confirm', 'Confirm new password', 'new-password']
	] as const;
</script>

<svelte:head><title>Change password · meow</title></svelte:head>

<PageHeader title="Change password" subtitle="Choose a new password for your account" />

<div class="grid gap-6 lg:grid-cols-12">
	<form method="POST" use:enhance novalidate class="border bg-card lg:col-span-7 xl:col-span-6">
		<div class="flex items-center justify-between border-b px-4 py-2.5">
			<span class="text-[11px] font-medium tracking-[0.14em] uppercase">Credentials</span>
			<KeyRound class="size-3.5 text-muted-foreground" aria-hidden="true" />
		</div>
		<div class="grid gap-5 p-4 sm:p-6">
			{#if data.user?.must_change}
				<p role="status" class="border border-primary bg-primary/10 px-3 py-2.5 text-xs">
					You must set a new password before continuing.
				</p>
			{/if}

			{#each fields as [name, label, ac]}
				<div class="grid gap-1.5">
					<Label for={name} class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{label}</Label>
					<div class="relative">
						<Input
							id={name}
							{name}
							type={show[name] ? 'text' : 'password'}
							autocomplete={ac}
							bind:value={$form[name]}
							class="pr-10"
							aria-invalid={$errors[name] ? 'true' : undefined}
							aria-describedby={$errors[name] ? `${name}-err` : undefined}
						/>
						<button
							type="button"
							onclick={() => (show[name] = !show[name])}
							aria-label={show[name] ? `Hide ${label.toLowerCase()}` : `Show ${label.toLowerCase()}`}
							class="absolute inset-y-0 right-0 flex w-9 items-center justify-center text-muted-foreground transition-colors duration-150 hover:text-foreground"
						>
							{#if show[name]}<EyeOff class="size-4" />{:else}<Eye class="size-4" />{/if}
						</button>
					</div>
					{#if $errors[name]}<p id="{name}-err" class="text-xs text-destructive">{$errors[name]}</p>{/if}
				</div>
			{/each}

			<div class="grid gap-2.5 border bg-background/60 p-3">
				<div class="flex items-center justify-between text-[11px]">
					<span class="tracking-[0.12em] text-muted-foreground uppercase">Strength</span>
					<span class="font-medium {strength >= 4 ? 'text-ok' : strength >= 2 ? 'text-foreground' : 'text-muted-foreground'}">
						{strengthLabel || 'Enter a new password'}
					</span>
				</div>
				<div class="grid grid-cols-4 gap-1.5" aria-hidden="true">
					{#each [1, 2, 3, 4] as seg}
						<span class="h-1 transition-colors duration-200 {strength >= seg ? strengthColor : 'bg-muted'}"></span>
					{/each}
				</div>
				<ul class="mt-1 grid gap-1.5 text-xs sm:grid-cols-2">
					{#each [
						[hasLength, 'At least 12 characters'],
						[hasMixedCase, 'Upper & lowercase letters'],
						[hasNumOrSym, 'Number or symbol'],
						[matches, 'Passwords match']
					] as [ok, text]}
						<li class="flex items-center gap-2 transition-colors duration-150 {ok ? 'text-ok' : 'text-muted-foreground'}">
							{#if ok}
								<Check class="size-3.5 shrink-0" aria-hidden="true" />
							{:else}
								<Circle class="size-3 shrink-0 opacity-60" aria-hidden="true" />
							{/if}
							<span>{text}</span>
						</li>
					{/each}
				</ul>
			</div>

			{#if formError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{formError}</p>{/if}

			<div class="flex flex-col gap-2 sm:flex-row sm:items-center">
				<Button type="submit" disabled={$submitting} class="h-9 text-[11px] sm:flex-1 tracking-[0.14em] uppercase transition-opacity duration-150">
					<KeyRound />{$submitting ? 'Updating…' : 'Update password'}
				</Button>
				{#if !data.user?.must_change}
					<a
						href="/"
						class="flex h-9 items-center justify-center border px-4 text-[11px] tracking-[0.14em] text-muted-foreground uppercase transition-colors duration-150 hover:bg-accent hover:text-foreground"
					>
						Cancel
					</a>
				{/if}
			</div>
		</div>
	</form>

	<div class="grid content-start gap-6 lg:col-span-5 xl:col-span-6">
		{#if !data.user?.must_change}
			<form method="POST" use:userEnhance novalidate class="border bg-card">
				<div class="flex items-center justify-between border-b px-4 py-2.5">
					<span class="text-[11px] font-medium tracking-[0.14em] uppercase">Change username</span>
					<UserPen class="size-3.5 text-muted-foreground" aria-hidden="true" />
				</div>
				<div class="grid gap-4 p-4 sm:p-5">
					<div class="grid gap-1.5">
						<Label for="new-username" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Username</Label>
						<Input
							id="new-username"
							name="username"
							type="text"
							autocomplete="username"
							bind:value={$userForm.username}
							aria-invalid={$userErrors.username ? 'true' : undefined}
							aria-describedby={$userErrors.username ? 'new-username-err' : undefined}
						/>
						{#if $userErrors.username}<p id="new-username-err" class="text-xs text-destructive">{$userErrors.username}</p>{/if}
					</div>
					<div class="grid gap-1.5">
						<Label for="username-current-pw" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Current password</Label>
						<div class="relative">
							<Input
								id="username-current-pw"
								name="current"
								type={showUserPw ? 'text' : 'password'}
								autocomplete="current-password"
								bind:value={$userForm.current}
								class="pr-10"
								aria-invalid={$userErrors.current ? 'true' : undefined}
								aria-describedby={$userErrors.current ? 'username-current-pw-err' : undefined}
							/>
							<button
								type="button"
								onclick={() => (showUserPw = !showUserPw)}
								aria-label={showUserPw ? 'Hide current password' : 'Show current password'}
								class="absolute inset-y-0 right-0 flex w-9 items-center justify-center text-muted-foreground transition-colors duration-150 hover:text-foreground"
							>
								{#if showUserPw}<EyeOff class="size-4" />{:else}<Eye class="size-4" />{/if}
							</button>
						</div>
						{#if $userErrors.current}<p id="username-current-pw-err" class="text-xs text-destructive">{$userErrors.current}</p>{/if}
					</div>
					{#if userError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{userError}</p>{/if}
					{#if userSuccess}<p role="status" class="border border-ok bg-ok/10 px-3 py-2 text-xs text-ok">{userSuccess}</p>{/if}
					<Button type="submit" disabled={$userSubmitting} class="h-9 text-[11px] tracking-[0.14em] uppercase">
						<UserPen />{$userSubmitting ? 'Updating…' : 'Update username'}
					</Button>
				</div>
			</form>
		{/if}

		<Panel title="Account summary">
			<dl class="grid gap-3 text-xs">
				<div class="flex items-center justify-between gap-4 border-b pb-2.5">
					<dt class="tracking-[0.12em] text-muted-foreground uppercase">Username</dt>
					<dd class="font-medium">{data.user?.username ?? '—'}</dd>
				</div>
				<div class="flex items-center justify-between gap-4">
					<dt class="tracking-[0.12em] text-muted-foreground uppercase">Two-factor auth</dt>
					<dd class="flex items-center gap-1.5 font-medium">
						{#if data.user?.totp_enabled}
							<ShieldCheck class="size-3.5 text-ok" aria-hidden="true" />
							<span class="text-ok">Enabled</span>
						{:else}
							<ShieldAlert class="size-3.5 text-primary" aria-hidden="true" />
							<a href="/security" class="text-primary underline-offset-4 hover:underline">Not enabled</a>
						{/if}
					</dd>
				</div>
			</dl>
		</Panel>

		<Panel title="Password guidelines">
			<ul class="grid gap-2 text-xs text-muted-foreground">
				<li>Use a unique passphrase of 12 or more characters that you do not reuse on other servers.</li>
				<li>Updating your password replaces your current credentials immediately across new sign-ins.</li>
			</ul>
		</Panel>
	</div>
</div>
