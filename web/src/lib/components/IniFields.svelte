<script lang="ts">
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from './Field.svelte';
	import type { IniForm } from '#lib/schemas/php.js';
	import type { PhpInfo } from '#lib/api/php.js';

	let {
		ini = $bindable(),
		errors,
        current = {},
		limits,
		prefix
	}: {
		ini: IniForm;
		errors?: Partial<Record<string, string[]>>;
        current?: Record<string, string>;
		limits: PhpInfo['ini_limits'];
		prefix: string;
	} = $props();
	const keys = $derived(Object.keys(limits));
	const range = (k: string) => {
		const l = limits[k];
		return l ? `${l.min} to ${l.max}${l.unit ? ' ' + l.unit : ''}. Blank keeps the default.` : 'Blank keeps the default.';
	};
</script>

<div class="grid gap-4 sm:grid-cols-2">
	{#each keys as k}
		<Field id="{prefix}-{k}" label={k} error={errors?.[k]} hint={`Current value: ${current[k] ?? 'Unavailable'}. ${range(k)}`}>
			<Input
				id="{prefix}-{k}"
				type="number"
				inputmode="numeric"
				bind:value={ini[k]}
				aria-invalid={errors?.[k] ? 'true' : undefined}
				aria-describedby="{prefix}-{k}-hint{errors?.[k] ? ` ${prefix}-${k}-err` : ''}"
			/>
		</Field>
	{/each}
</div>
