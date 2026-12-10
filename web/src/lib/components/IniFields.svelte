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
	const unit = (k: string) => limits[k]?.unit === 'M' ? 'MB'
		: k === 'max_execution_time' ? 'seconds'
		: limits[k]?.unit;
	const range = (k: string) => limits[k] ? `${limits[k].min}–${limits[k].max}${unit(k) ? ' ' + unit(k) : ''}` : '';
</script>

<div class="grid max-w-[38rem] gap-x-5 gap-y-4 sm:grid-cols-2 [&_[data-slot=field-label]]:tracking-normal [&_[data-slot=field-label]]:normal-case">
	{#each keys as k}
		<Field id="{prefix}-{k}" label={k} error={errors?.[k]} hint={`Current: ${current[k] ?? 'unavailable'}. ${range(k)}`}>
			<Input
				id="{prefix}-{k}"
				type="number"
				class="w-full max-w-36 tabular-nums"
				inputmode="numeric"
				bind:value={ini[k]}
				aria-invalid={errors?.[k] ? 'true' : undefined}
				aria-describedby="{prefix}-{k}-hint{errors?.[k] ? ` ${prefix}-${k}-err` : ''}"
			/>
		</Field>
	{/each}
</div>
