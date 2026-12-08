<script lang="ts">
	import { FieldSet, FieldLegend } from '#lib/components/ui/field/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { Plus, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from './Field.svelte';
	import type { Redirect } from '#lib/schemas/sites.js';

	type Errs = { from?: string[]; to?: string[]; code?: string[] }[] & { _errors?: string[] };
	let { redirects = $bindable(), maxRedirects, errors, prefix = 'redirect' }: { redirects: Redirect[]; maxRedirects: number; errors?: Errs; prefix?: string } = $props();
</script>

<FieldSet class="gap-3">
	<FieldLegend variant="label" class="mb-1.5 text-muted-foreground uppercase tracking-[0.14em] data-[variant=label]:text-[10px]">Redirects</FieldLegend>
	{#if redirects.length === 0}<p class="text-xs text-muted-foreground">No redirects.</p>{/if}
	{#each redirects as r, i}
		<div class="grid gap-3 border p-3 sm:grid-cols-[1fr_1fr_10rem_auto] sm:items-start">
			<Field id="{prefix}-{i}-from" label="From path" error={errors?.[i]?.from}>
				<Input id="{prefix}-{i}-from" bind:value={r.from} placeholder="/old" autocomplete="off" spellcheck="false" aria-invalid={errors?.[i]?.from ? 'true' : undefined} aria-describedby={errors?.[i]?.from ? `${prefix}-${i}-from-err` : undefined} />
			</Field>
			<Field id="{prefix}-{i}-to" label="To" error={errors?.[i]?.to}>
				<Input id="{prefix}-{i}-to" bind:value={r.to} placeholder="/new or https://example.org/new" autocomplete="off" spellcheck="false" aria-invalid={errors?.[i]?.to ? 'true' : undefined} aria-describedby={errors?.[i]?.to ? `${prefix}-${i}-to-err` : undefined} />
			</Field>
			<Field id="{prefix}-{i}-code" label="Code" error={errors?.[i]?.code}>
				<NativeSelect id="{prefix}-{i}-code" class="w-full" value={r.code} onchange={(e) => (r.code = +e.currentTarget.value as 301 | 302)}>
					<option value={301}>301 permanent</option>
					<option value={302}>302 temporary</option>
				</NativeSelect>
			</Field>
			<Button variant="outline" size="icon" class="sm:mt-5" aria-label="Remove redirect {i + 1}" onclick={() => (redirects = redirects.filter((_, j) => j !== i))}>
				<Trash2 />
			</Button>
		</div>
	{/each}
	{#if errors?._errors}<p class="text-xs text-destructive">{errors._errors[0]}</p>{/if}
	<div>
		<Button variant="outline" size="sm" disabled={redirects.length >= maxRedirects} onclick={() => (redirects = [...redirects, { from: '', to: '', code: 301 }])}>
			<Plus />Add redirect
		</Button>
	</div>
</FieldSet>
