<script lang="ts">
	import { RotateCcw } from '@lucide/svelte';
	import Chip from '#lib/components/Chip.svelte';
	import * as InputGroup from '#lib/components/ui/input-group/index.js';
	import type { IniForm } from '#lib/schemas/php.js';
	import type { PhpInfo } from '#lib/api/php.js';
	import { iniPlaceholder, iniRange, iniUnit } from '#lib/php-ini.js';

	let {
		ini = $bindable(),
		errors,
		current = {},
		showInherited = false,
		limits,
		prefix
	}: {
		ini: IniForm;
		errors?: Partial<Record<string, string[]>>;
		current?: Record<string, string>;
		/** Show the inherited value as a line under each field and mark overrides (per-site form). */
		showInherited?: boolean;
		limits: PhpInfo['ini_limits'];
		prefix: string;
	} = $props();
	const keys = $derived(Object.keys(limits));
</script>

<div class="grid gap-3 sm:grid-cols-2">
	{#each keys as k (k)}
		{@const unit = iniUnit(k, limits[k])}
		{@const err = errors?.[k]?.[0]}
		{@const overridden = showInherited && ini[k] != null}
		{@const activeValue = current[k] == null ? 'unavailable' : iniPlaceholder(current[k]) + (unit ? ' ' + unit : '')}
		<div class="grid content-start gap-2 border bg-background p-3">
			<div class="flex items-center justify-between gap-2">
				<label for="{prefix}-{k}" class="font-mono text-xs font-medium">{k}</label>
				{#if showInherited}
					<Chip variant={overridden ? 'warn' : 'muted'}>{overridden ? 'Overridden' : 'Inherited'}</Chip>
				{:else if ini[k] != null}
					<Chip variant="warn">Custom</Chip>
				{/if}
			</div>

			<InputGroup.Root class="h-9 {err ? 'border-destructive' : ''}">
				<InputGroup.Input
					id="{prefix}-{k}"
					type="number"
					inputmode="numeric"
					bind:value={ini[k]}
					placeholder={iniPlaceholder(current[k])}
					aria-invalid={err ? 'true' : undefined}
					aria-describedby="{prefix}-{k}-hint{err ? ` ${prefix}-${k}-err` : ''}"
					class="tabular-nums [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
				/>
				{#if ini[k] != null}
					<InputGroup.Button
						type="button"
						size="icon-xs"
						aria-label="Reset {k} to default"
						title="Reset to default"
						onclick={() => (ini[k] = null)}
					>
						<RotateCcw class="size-3.5" aria-hidden="true" />
					</InputGroup.Button>
				{/if}
				{#if unit}
					<InputGroup.Addon align="inline-end" class="border-l bg-muted/40 px-2.5 text-xs text-muted-foreground">
						{unit}
					</InputGroup.Addon>
				{/if}
			</InputGroup.Root>

			<div id="{prefix}-{k}-hint" class="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-xs text-muted-foreground">
				<span>
					{showInherited ? 'Inherited' : 'Current'}:
					<span class="font-mono text-foreground">{activeValue}</span>
				</span>
				<span class="tabular-nums">{iniRange(k, limits[k])}</span>
			</div>
			{#if err}<p id="{prefix}-{k}-err" class="text-xs text-destructive">{err}</p>{/if}
		</div>
	{/each}
</div>
