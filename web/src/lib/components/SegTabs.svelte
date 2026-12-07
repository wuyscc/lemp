<script lang="ts">
	import * as Tabs from '#lib/components/ui/tabs/index.js';
	import type { Snippet } from 'svelte';
 let { tabs, value = $bindable(), label, disabled = false, children }: { tabs: { value: string; label: string }[]; value: string; label?: string; disabled?: boolean; children?: Snippet } =
		$props();
</script>

<Tabs.Root bind:value>
	<Tabs.List aria-label={label} class="h-auto max-w-full overflow-x-auto gap-0 rounded-none border bg-transparent p-0">
		{#each tabs as t}
			<Tabs.Trigger
				value={t.value}
				{disabled}
				class="rounded-none border-0 border-r px-3 py-1.5 text-[11px] tracking-[0.14em] uppercase last:border-r-0 data-[state=active]:bg-foreground data-[state=active]:text-background dark:data-[state=active]:bg-foreground dark:data-[state=active]:text-background"
			>
				{t.label}
			</Tabs.Trigger>
		{/each}
	</Tabs.List>
 {#each tabs as t (t.value)}
  <Tabs.Content value={t.value} class="mt-3">
   {#if value === t.value}{@render children?.()}{/if}
  </Tabs.Content>
 {/each}
</Tabs.Root>
