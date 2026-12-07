<script lang="ts">
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from './Field.svelte';
	import { PASSWORD_RULE } from '#lib/schemas/databases.js';

	let {
		generate = $bindable(),
		password = $bindable(),
		error,
		min,
		max,
		prefix
	}: { generate: boolean; password: string; error?: string[]; min: number; max: number; prefix: string } = $props();
</script>

<fieldset class="grid gap-3">
	<legend class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Password</legend>
	<label class="flex items-center gap-2 text-sm">
		<Checkbox bind:checked={generate} />
		Generate a password (shown once)
	</label>
	{#if !generate}
		<Field id="{prefix}-password" label="Password" {error} hint="{min}-{max} characters. {PASSWORD_RULE}">
			<Input id="{prefix}-password" type="password" bind:value={password} autocomplete="new-password" spellcheck="false" aria-invalid={error ? 'true' : undefined} aria-describedby="{prefix}-password-hint{error ? ` ${prefix}-password-err` : ''}" />
		</Field>
	{/if}
</fieldset>
