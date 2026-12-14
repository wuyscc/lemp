<script lang="ts" generics="TData">
	import type { Snippet } from 'svelte';
	import { ArrowDown, ArrowUp, ArrowUpDown } from '@lucide/svelte';
	import {
		getCoreRowModel,
		getSortedRowModel,
		type ColumnDef,
		type SortingState
	} from '@tanstack/table-core';
	import { createSvelteTable, FlexRender } from '#lib/components/ui/data-table/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { td } from '#lib/table-classes.js';
	import { cn } from '#lib/utils.js';

	type DataTableColumnMeta = {
		headClass?: string;
		cellClass?: string;
		sortField?: string;
		srOnlyHeader?: boolean;
	};

	let {
		data,
		columns,
		getRowId,
		bordered = true,
		responsive = true,
		stickyHeader = false,
		sortable = false,
		sort = '',
		onSort,
		rowClass,
		rowTitle,
		isExpanded,
		expandedRow,
		class: className = '',
		tableClass = ''
	}: {
		data: TData[];
		// eslint-disable-next-line @typescript-eslint/no-explicit-any
		columns: ColumnDef<TData, any>[];
		getRowId?: (row: TData, index: number) => string;
		bordered?: boolean;
		responsive?: boolean;
		stickyHeader?: boolean;
		sortable?: boolean;
		sort?: string;
		onSort?: (field: string) => void;
		rowClass?: (row: TData, index: number) => string | undefined;
		rowTitle?: (row: TData, index: number) => string | undefined;
		isExpanded?: (row: TData, index: number) => boolean;
		expandedRow?: Snippet<[TData]>;
		class?: string;
		tableClass?: string;
	} = $props();

	let sorting = $state<SortingState>([]);

	const table = createSvelteTable({
		get data() {
			return data;
		},
		get columns() {
			return columns;
		},
		getRowId: (row, index) => getRowId?.(row, index) ?? String(index),
		getCoreRowModel: getCoreRowModel(),
		getSortedRowModel: getSortedRowModel(),
		state: {
			get sorting() {
				return sorting;
			}
		},
		onSortingChange: (updater) => {
			sorting = typeof updater === 'function' ? updater(sorting) : updater;
		}
	});
</script>

<div class={cn(bordered && 'border bg-card', className)}>
	<Table.Root class={cn(responsive && 'max-md:block', tableClass)}>
		<Table.Header class={cn(responsive && 'max-md:sr-only', stickyHeader && 'sticky top-0 z-10 bg-card')}>
			{#each table.getHeaderGroups() as headerGroup (headerGroup.id)}
				<Table.Row>
					{#each headerGroup.headers as header (header.id)}
						{@const meta = (header.column.columnDef.meta ?? {}) as DataTableColumnMeta}
						{@const serverField = meta.sortField}
						{@const clientSortable = sortable && header.column.getCanSort()}
						{@const clientDir = clientSortable ? header.column.getIsSorted() : false}
						<Table.Head
							aria-sort={serverField
								? sort === serverField
									? 'ascending'
									: sort === `-${serverField}`
										? 'descending'
										: 'none'
								: clientDir === 'asc'
									? 'ascending'
									: clientDir === 'desc'
										? 'descending'
										: undefined}
							class={cn((serverField || clientSortable) && 'p-0', meta.headClass)}
						>
							{#if !header.isPlaceholder}
								{#if serverField && onSort}
									<button
										type="button"
										onclick={() => onSort(serverField)}
										class="flex w-full items-center gap-1 px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase hover:text-foreground focus-visible:-outline-offset-2"
									>
										<FlexRender content={header.column.columnDef.header} context={header.getContext()} />
										{#if sort === serverField}<ArrowUp class="size-3" />{:else if sort === `-${serverField}`}<ArrowDown class="size-3" />{/if}
									</button>
								{:else if clientSortable}
									<button
										type="button"
										onclick={header.column.getToggleSortingHandler()}
										class="flex w-full items-center gap-1 px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase hover:text-foreground focus-visible:-outline-offset-2"
									>
										<FlexRender content={header.column.columnDef.header} context={header.getContext()} />
										{#if clientDir === 'asc'}<ArrowUp class="size-3" />{:else if clientDir === 'desc'}<ArrowDown class="size-3" />{:else}<ArrowUpDown class="size-3 opacity-35" />{/if}
									</button>
								{:else if meta.srOnlyHeader}
									<span class="sr-only"><FlexRender content={header.column.columnDef.header} context={header.getContext()} /></span>
								{:else}
									<FlexRender content={header.column.columnDef.header} context={header.getContext()} />
								{/if}
							{/if}
						</Table.Head>
					{/each}
				</Table.Row>
			{/each}
		</Table.Header>
		<Table.Body class={cn(responsive && 'max-md:block')}>
			{#each table.getRowModel().rows as row, i (row.id)}
				<Table.Row
					class={cn(responsive && 'max-md:block max-md:p-3', rowClass?.(row.original, i))}
					title={rowTitle?.(row.original, i)}
				>
					{#each row.getVisibleCells() as cell (cell.id)}
						{@const meta = (cell.column.columnDef.meta ?? {}) as DataTableColumnMeta}
						<Table.Cell class={cn(responsive ? td : '', meta.cellClass)}>
							<FlexRender content={cell.column.columnDef.cell} context={cell.getContext()} />
						</Table.Cell>
					{/each}
				</Table.Row>
				{#if expandedRow && isExpanded?.(row.original, i)}
					{@render expandedRow(row.original)}
				{/if}
			{/each}
		</Table.Body>
	</Table.Root>
</div>
