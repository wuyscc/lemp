<script lang="ts">
	import * as Tabs from '#lib/components/ui/tabs/index.js';
	import type { Snippet } from 'svelte';
 let { tabs, value = $bindable(), label, disabled = false, children }: { tabs: { value: string; label: string }[]; value: string; label?: string; disabled?: boolean; children?: Snippet } =
		$props();
</script>

<Tabs.Root bind:value>
	<Tabs.List aria-label={label} class="max-w-full justify-start gap-0 overflow-x-auto rounded-none border bg-transparent p-0 group-data-horizontal/tabs:h-auto">
		{#each tabs as t}
			<Tabs.Trigger
				value={t.value}
				{disabled}
				class="h-8 flex-none rounded-none border-0 border-r px-3 text-[11px] tracking-[0.14em] uppercase last:border-r-0 data-active:bg-foreground data-active:text-background dark:data-active:bg-foreground dark:data-active:text-background data-active:hover:text-background dark:data-active:hover:text-background"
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
