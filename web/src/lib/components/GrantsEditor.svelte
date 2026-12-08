<script lang="ts">
	import * as Field from '#lib/components/ui/field/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { isPreset, joinPrivList, parsePrivList, PRIV_LABEL, type Database } from '#lib/api/databases.js';

	/**
	 * value maps database id to a grant: a preset name or a comma separated list
	 * of allowed privileges; a database that is absent has no grant. With
	 * privilegeList, "Custom" shows a checklist next to the presets.
	 */
	let {
		databases,
		value = $bindable(),
		privileges,
		privilegeList = [],
		prefix
	}: { databases: Database[]; value: Record<number, string>; privileges: string[]; privilegeList?: string[]; prefix: string } = $props();
	const CUSTOM = '__custom';
	// Rows switched to Custom before any box is ticked (they have no value yet).
	let customRows = $state<Record<number, boolean>>({});
	const isCustom = (id: number) => customRows[id] || (!!value[id] && !isPreset(value[id], privileges));
	function set(id: number, p: string) {
		const next = { ...value };
		if (p) next[id] = p;
		else delete next[id];
		value = next;
	}
	function choose(id: number, p: string) {
		if (p === CUSTOM) {
			customRows[id] = true;
			if (isPreset(value[id] ?? '', privileges)) set(id, '');
			return;
		}
		customRows[id] = false;
		set(id, p);
	}
	function toggle(id: number, priv: string, on: boolean) {
		const cur = parsePrivList(value[id] ?? '', privileges);
		set(id, joinPrivList(on ? [...cur, priv] : cur.filter((x) => x !== priv), privilegeList));
	}
</script>

<Field.Set class="gap-2">
	<Field.Legend variant="label" class="mb-1.5 text-muted-foreground uppercase tracking-[0.14em] data-[variant=label]:text-[10px]">Access to databases</Field.Legend>
	{#if databases.length === 0}
		<p class="text-xs text-muted-foreground">No databases yet.</p>
	{:else}
		<div class="max-h-60 divide-y overflow-y-auto border">
			{#each databases as d (d.id)}
				<div class="grid items-center gap-2 p-2 sm:grid-cols-[1fr_12rem]">
					<label for="{prefix}-{d.id}" class="truncate text-sm">{d.name}</label>
					<NativeSelect id="{prefix}-{d.id}" class="w-full" value={isCustom(d.id) ? CUSTOM : (value[d.id] ?? '')} onchange={(e) => choose(d.id, e.currentTarget.value)}>
						<option value="">No access</option>
						{#each privileges as p}<option value={p}>{PRIV_LABEL[p] ?? p}</option>{/each}
						{#if privilegeList.length > 0}<option value={CUSTOM}>Custom privileges</option>{/if}
					</NativeSelect>
					{#if privilegeList.length > 0 && isCustom(d.id)}
						<fieldset class="grid grid-cols-2 gap-x-3 gap-y-1 sm:col-span-2" aria-label="Privileges on {d.name}">
							{#each privilegeList as p}
								<label class="flex items-center gap-2 text-xs">
									<Checkbox checked={parsePrivList(value[d.id] ?? '', privileges).includes(p)} onCheckedChange={(checked) => toggle(d.id, p, checked)} />
									{p}
								</label>
							{/each}
						</fieldset>
					{/if}
				</div>
			{/each}
		</div>
	{/if}
</Field.Set>
