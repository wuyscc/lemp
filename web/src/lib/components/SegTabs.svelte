<script lang="ts">
	import * as Tabs from '#lib/components/ui/tabs/index.js';
	import type { Snippet } from 'svelte';

	let {
		tabs, value = $bindable(), label, disabled = false, manual = false, children, panel
	}: {
		tabs: { value: string; label: string }[];
		value: string;
		label?: string;
		disabled?: boolean;
		manual?: boolean;
		children?: Snippet;
		panel?: Snippet<[string]>;
	} = $props();

	let visited = $state<string[]>([]);
	$effect(() => {
		if (panel && !visited.includes(value)) visited = [...visited, value];
	});
</script>

<Tabs.Root bind:value activationMode={manual ? 'manual' : 'automatic'} class="min-w-0">
	<Tabs.List aria-label={label} class="w-full max-w-full justify-start gap-1 overflow-x-auto rounded-none border-b bg-transparent px-0 py-1 group-data-horizontal/tabs:h-auto">
		{#each tabs as t (t.value)}
			<Tabs.Trigger
				value={t.value}
				{disabled}
				class="h-9 flex-none rounded-none border-0 border-b-2 border-transparent px-3 text-xs text-muted-foreground hover:bg-accent hover:text-foreground focus-visible:outline-offset-[-2px] data-active:border-b-primary data-active:bg-transparent data-active:text-foreground data-active:font-semibold dark:data-active:border-b-primary dark:data-active:bg-transparent dark:data-active:text-foreground"
			>
				{t.label}
			</Tabs.Trigger>
		{/each}
	</Tabs.List>
	{#each tabs as t (t.value)}
		<Tabs.Content value={t.value} class="mt-3 data-inactive:hidden focus-visible:outline-2 focus-visible:outline-ring">
			{#if panel && (value === t.value || visited.includes(t.value))}
				{@render panel(t.value)}
			{:else if !panel && value === t.value}
				{@render children?.()}
			{/if}
		</Tabs.Content>
	{/each}
</Tabs.Root>
