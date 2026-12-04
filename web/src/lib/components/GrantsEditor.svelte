<script lang="ts">
	import { PRIV_LABEL, type Database } from '#lib/databases.js';

	/** value maps database id to a privilege preset; a database that is absent has no grant. */
	let {
		databases,
		value = $bindable(),
		privileges,
		prefix
	}: { databases: Database[]; value: Record<number, string>; privileges: string[]; prefix: string } = $props();
	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	function set(id: number, p: string) {
		const next = { ...value };
		if (p) next[id] = p;
		else delete next[id];
		value = next;
	}
</script>

<fieldset class="grid gap-2">
	<legend class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Access to databases</legend>
	{#if databases.length === 0}
		<p class="text-xs text-muted-foreground">No databases yet.</p>
	{:else}
		<div class="max-h-60 divide-y overflow-y-auto border">
			{#each databases as d (d.id)}
				<div class="grid items-center gap-2 p-2 sm:grid-cols-[1fr_12rem]">
					<label for="{prefix}-{d.id}" class="truncate text-sm">{d.name}</label>
					<select id="{prefix}-{d.id}" class={sel} value={value[d.id] ?? ''} onchange={(e) => set(d.id, e.currentTarget.value)}>
						<option value="">No access</option>
						{#each privileges as p}<option value={p}>{PRIV_LABEL[p] ?? p}</option>{/each}
					</select>
				</div>
			{/each}
		</div>
	{/if}
</fieldset>
