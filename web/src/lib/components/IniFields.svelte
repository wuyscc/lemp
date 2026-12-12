<script lang="ts">
	import { RotateCcw } from '@lucide/svelte';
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

<div class="grid gap-x-6 gap-y-5 sm:grid-cols-2">
	{#each keys as k (k)}
		{@const unit = iniUnit(k, limits[k])}
		{@const err = errors?.[k]?.[0]}
		{@const overridden = showInherited && ini[k] != null}
		<div class="grid content-start gap-1.5">
			<div class="flex items-baseline justify-between gap-2">
				<label for="{prefix}-{k}" class="font-mono text-xs font-medium">{k}</label>
				{#if showInherited}
					<span class="text-[10px] tracking-[0.14em] uppercase {overridden ? 'text-primary' : 'text-muted-foreground'}">{overridden ? 'Overridden' : 'Inherited'}</span>
				{/if}
			</div>
			<div class="flex h-9 items-stretch border bg-background focus-within:border-ring focus-within:ring-1 focus-within:ring-ring/50 {err ? 'border-destructive' : ''}">
				<input
					id="{prefix}-{k}"
					type="number"
					inputmode="numeric"
					bind:value={ini[k]}
					placeholder={iniPlaceholder(current[k])}
					aria-invalid={err ? 'true' : undefined}
					aria-describedby="{prefix}-{k}-hint{err ? ` ${prefix}-${k}-err` : ''}"
					class="min-w-0 flex-1 bg-transparent px-2.5 text-sm tabular-nums outline-none placeholder:text-muted-foreground/60 [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
				/>
				{#if ini[k] != null}
					<button type="button" aria-label="Reset {k} to default" title="Reset to default" onclick={() => (ini[k] = null)}
						class="flex w-8 shrink-0 items-center justify-center text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:outline-ring">
						<RotateCcw class="size-3.5" aria-hidden="true" />
					</button>
				{/if}
				{#if unit}
					<span class="flex min-w-9 shrink-0 items-center justify-center border-l bg-muted/40 px-2 text-xs text-muted-foreground" aria-hidden="true">{unit}</span>
				{/if}
			</div>
			<p id="{prefix}-{k}-hint" class="text-xs text-muted-foreground">
				{#if showInherited}
					Inherited: <span class="font-mono text-foreground">{current[k] == null ? 'unavailable' : iniPlaceholder(current[k]) + (unit ? ' ' + unit : '')}</span> ·
				{/if}
				{iniRange(k, limits[k])}{#if !showInherited && current[k] == null} · current value unavailable{/if}
			</p>
			{#if err}<p id="{prefix}-{k}-err" class="text-xs text-destructive">{err}</p>{/if}
		</div>
	{/each}
</div>
