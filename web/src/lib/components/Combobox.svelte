<script lang="ts" module>
	export type ComboboxItem = {
		value: string;
		label: string;
		/** Optional string matched by Command's built-in filter; defaults to `value`. */
		filterValue?: string;
	};

	export type ComboboxGroup = {
		key?: string;
		label: string;
		items: ComboboxItem[];
	};
</script>

<script lang="ts">
	import { tick, type Snippet } from 'svelte';
	import { Check, ChevronsUpDown } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Command from '#lib/components/ui/command/index.js';
	import * as Popover from '#lib/components/ui/popover/index.js';
	import { cn } from '#lib/utils.js';

	let {
		id,
		value,
		displayLabel,
		muted = false,
		placeholder = 'Search…',
		emptyText = 'No matches.',
		showEmpty = true,
		items = [],
		groups = [],
		onSelect,
		shouldFilter = true,
		query,
		onQueryChange,
		disabled = false,
		invalid = false,
		describedby,
		triggerClass,
		contentClass = 'w-(--bits-popover-anchor-width) min-w-56 p-0',
		listClass = 'max-h-60',
		listFooter
	}: {
		id?: string;
		value: string;
		displayLabel: string;
		muted?: boolean;
		placeholder?: string;
		emptyText?: string;
		showEmpty?: boolean;
		items?: ComboboxItem[];
		groups?: ComboboxGroup[];
		onSelect: (value: string) => void;
		shouldFilter?: boolean;
		query?: string;
		onQueryChange?: (query: string) => void;
		disabled?: boolean;
		invalid?: boolean;
		describedby?: string;
		triggerClass?: string;
		contentClass?: string;
		listClass?: string;
		listFooter?: Snippet;
	} = $props();

	let open = $state(false);
	let triggerRef = $state<HTMLButtonElement | null>(null);

	function choose(next: string) {
		onSelect(next);
		open = false;
		void tick().then(() => triggerRef?.focus());
	}
</script>

<Popover.Root bind:open>
	<Popover.Trigger bind:ref={triggerRef}>
		{#snippet child({ props })}
			<Button
				{...props}
				{id}
				variant="outline"
				role="combobox"
				aria-expanded={open}
				aria-invalid={invalid || undefined}
				aria-describedby={describedby}
				{disabled}
				class={cn(
					'w-full justify-between font-normal',
					muted && 'text-muted-foreground',
					invalid && 'border-destructive',
					triggerClass
				)}
			>
				<span class="truncate">{displayLabel}</span>
				<ChevronsUpDown class="ml-2 size-3.5 shrink-0 opacity-50" aria-hidden="true" />
			</Button>
		{/snippet}
	</Popover.Trigger>
	<Popover.Content class={contentClass} align="start">
		<Command.Root {shouldFilter}>
			{#if onQueryChange}
				<Command.Input
					{placeholder}
					value={query ?? ''}
					oninput={(event: Event & { currentTarget: HTMLInputElement }) => onQueryChange(event.currentTarget.value)}
				/>
			{:else}
				<Command.Input {placeholder} />
			{/if}
			<Command.List class={listClass}>
				{#if shouldFilter || showEmpty}
					<Command.Empty>{emptyText}</Command.Empty>
				{/if}
				{#if groups.length > 0}
					{#each groups as group (group.key ?? group.label)}
						<Command.Group heading={group.label}>
							{#each group.items as item (item.value)}
								<Command.Item value={item.filterValue ?? item.value} onSelect={() => choose(item.value)}>
									<Check class={cn('mr-2 size-3.5 shrink-0', value !== item.value && 'text-transparent')} aria-hidden="true" />
									<span class="truncate">{item.label}</span>
								</Command.Item>
							{/each}
						</Command.Group>
					{/each}
				{:else if items.length > 0}
					<Command.Group>
						{#each items as item (item.value)}
							<Command.Item value={item.filterValue ?? item.value} onSelect={() => choose(item.value)}>
								<Check class={cn('mr-2 size-3.5 shrink-0', value !== item.value && 'text-transparent')} aria-hidden="true" />
								<span class="truncate">{item.label}</span>
							</Command.Item>
						{/each}
					</Command.Group>
				{/if}
				{@render listFooter?.()}
			</Command.List>
		</Command.Root>
	</Popover.Content>
</Popover.Root>
