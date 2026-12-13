<script lang="ts">
	import { FieldSet, FieldLegend } from '#lib/components/ui/field/index.js';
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
		prefix,
		rule = PASSWORD_RULE
	}: { generate: boolean; password: string; error?: string[]; min: number; max: number; prefix: string; rule?: string } = $props();
</script>

<FieldSet class="gap-3">
	<FieldLegend variant="label" class="mb-1.5 text-muted-foreground uppercase tracking-[0.14em] data-[variant=label]:text-[10px]">Password</FieldLegend>
	<label class="flex items-center gap-2 text-sm">
		<Checkbox bind:checked={generate} />
		Generate a password (shown once)
	</label>
	{#if !generate}
		<Field id="{prefix}-password" label="Password" {error} hint="{min}-{max} characters.{rule ? ` ${rule}` : ''}">
			<Input id="{prefix}-password" type="password" bind:value={password} autocomplete="new-password" spellcheck="false" aria-invalid={error ? 'true' : undefined} aria-describedby="{prefix}-password-hint{error ? ` ${prefix}-password-err` : ''}" />
		</Field>
	{/if}
</FieldSet>
