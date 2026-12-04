<script lang="ts">
	import { defaults, setError, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { goto, invalidateAll } from '$app/navigation';
	import { KeyRound } from '@lucide/svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Label } from '#lib/components/ui/label/index.js';
	import { api, ApiError } from '#lib/api.js';
	import { passwordSchema } from '#lib/schemas/auth.js';

	let { data } = $props();
	let formError = $state('');

	const { form, errors, enhance, submitting } = superForm(defaults(zod4(passwordSchema)), {
		SPA: true,
		validators: zod4Client(passwordSchema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid) return;
			try {
				await api('POST', 'auth/password', { current: form.data.current, new: form.data.new });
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
</script>

<svelte:head><title>Change password · meow-lemp</title></svelte:head>

<PageHeader title="Change password" subtitle="Choose a new password for your account" />
<form method="POST" use:enhance novalidate class="w-full max-w-sm border bg-card">
	<div class="grid gap-4 p-4">
		{#if data.user?.must_change}
			<p role="status" class="border border-primary px-3 py-2 text-xs">You must set a new password before continuing.</p>
		{/if}
		{#each [['current', 'Current password', 'current-password'], ['new', 'New password', 'new-password'], ['confirm', 'Confirm new password', 'new-password']] as const as [name, label, ac]}
			<div class="grid gap-1.5">
				<Label for={name} class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{label}</Label>
				<Input
					id={name}
					{name}
					type="password"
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
			<KeyRound />Update password
		</Button>
	</div>
</form>
