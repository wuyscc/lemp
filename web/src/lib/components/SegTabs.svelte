<script lang="ts">
	import * as Tabs from '#lib/components/ui/tabs/index.js';
	let { tabs, value = $bindable() }: { tabs: { value: string; label: string }[]; value: string } =
		$props();
</script>

<Tabs.Root bind:value>
	<Tabs.List class="h-auto gap-0 rounded-none border bg-transparent p-0">
		{#each tabs as t}
			<Tabs.Trigger
				value={t.value}
				class="rounded-none border-0 border-r px-3 py-1.5 text-[11px] tracking-[0.14em] uppercase last:border-r-0 data-[state=active]:bg-foreground data-[state=active]:text-background dark:data-[state=active]:bg-foreground dark:data-[state=active]:text-background"
			>
				{t.label}
			</Tabs.Trigger>
		{/each}
	</Tabs.List>
</Tabs.Root>
