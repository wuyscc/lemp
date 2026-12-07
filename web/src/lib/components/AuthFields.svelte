<script lang="ts">
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from './Field.svelte';

	let {
		enabled = $bindable(),
		user = $bindable(),
		password = $bindable(),
		errors,
		hadAuth = false,
		prefix = 'auth'
	}: {
		enabled: boolean;
		user: string;
		password: string;
		errors?: { auth_user?: string[]; auth_password?: string[] };
		hadAuth?: boolean;
		prefix?: string;
	} = $props();
</script>

<fieldset class="grid gap-3">
	<legend class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Basic auth</legend>
	<label class="flex items-center gap-2 text-sm">
		<Checkbox bind:checked={enabled} />
		Require a username and password
	</label>
	{#if enabled}
		<div class="grid gap-3 sm:grid-cols-2">
			<Field id="{prefix}-user" label="Username" error={errors?.auth_user}>
				<Input id="{prefix}-user" bind:value={user} autocomplete="off" spellcheck="false" aria-invalid={errors?.auth_user ? 'true' : undefined} aria-describedby={errors?.auth_user ? `${prefix}-user-err` : undefined} />
			</Field>
			<Field id="{prefix}-password" label="Password" error={errors?.auth_password} hint={hadAuth ? 'Leave blank to keep the current password.' : '8 to 72 bytes.'}>
				<Input id="{prefix}-password" type="password" bind:value={password} autocomplete="new-password" aria-invalid={errors?.auth_password ? 'true' : undefined} aria-describedby="{prefix}-password-hint{errors?.auth_password ? ` ${prefix}-password-err` : ''}" />
			</Field>
		</div>
	{/if}
</fieldset>
