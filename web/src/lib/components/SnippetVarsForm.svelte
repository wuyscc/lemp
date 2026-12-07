<script lang="ts">
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import Field from '#lib/components/Field.svelte';
	import { Input } from '#lib/components/ui/input/index.js';
	import type { SnippetVar } from '#lib/schemas/nginx.js';

	/** Typed inputs for a snippet's variables; values are strings, as on the wire. */
	let {
		vars,
		values = $bindable(),
		errors,
		prefix
	}: { vars: SnippetVar[]; values: Record<string, string>; errors: Record<string, string>; prefix: string } = $props();

	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const hint = (v: SnippetVar) =>
		[v.help, v.kind === 'int' ? `${v.min} to ${v.max}` : '', v.default && v.kind !== 'bool' ? `default ${v.default}` : '']
			.filter(Boolean)
			.join(' · ');
</script>

{#if vars.length === 0}
	<p class="text-xs text-muted-foreground">This snippet has no settings.</p>
{:else}
	<div class="grid gap-4 sm:grid-cols-2">
		{#each vars as v (v.name)}
			{@const id = `${prefix}-${v.name}`}
			<Field {id} label={v.label + (v.required ? ' *' : '')} error={errors[v.name]} hint={hint(v)}>
				{#if v.kind === 'bool'}
					<NativeSelect {id} class={sel} bind:value={values[v.name]} aria-invalid={!!errors[v.name]}>
						<option value="true">On</option>
						<option value="false">Off</option>
					</NativeSelect>
				{:else if v.kind === 'enum'}
					<NativeSelect {id} class={sel} bind:value={values[v.name]} aria-invalid={!!errors[v.name]}>
						{#each v.options ?? [] as o}<option value={o}>{o}</option>{/each}
					</NativeSelect>
				{:else}
					<Input
						{id}
						bind:value={values[v.name]}
						type="text"
						inputmode={v.kind === 'int' ? 'numeric' : undefined}
						autocomplete="off"
						spellcheck="false"
						aria-invalid={!!errors[v.name]}
						aria-describedby={errors[v.name] ? `${id}-err` : v.help ? `${id}-hint` : undefined}
						class="font-mono text-xs"
					/>
				{/if}
			</Field>
		{/each}
	</div>
{/if}
