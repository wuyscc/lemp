import {
	createTable,
	type RowData,
	type TableOptions,
	type TableOptionsResolved,
	type TableState,
} from "@tanstack/table-core";

/**
 * Creates a reactive TanStack table object for Svelte.
 */
export function createSvelteTable<TData extends RowData>(options: TableOptions<TData>) {
	const resolvedOptions: TableOptionsResolved<TData> = mergeObjects(
		{
			state: {},
			onStateChange() {},
			renderFallbackValue: null,
			mergeOptions: (
				defaultOptions: TableOptions<TData>,
				options: Partial<TableOptions<TData>>
			) => {
				return mergeObjects(defaultOptions, options);
			},
		},
		options
	) as unknown as TableOptionsResolved<TData>;

	const table = createTable(resolvedOptions);
	let state = $state<Partial<TableState>>(table.initialState);

	function updateOptions() {
		table.setOptions((prev) => {
			return mergeObjects(prev, options, {
				state: mergeObjects(state, options.state || {}),
				onStateChange: (updater: unknown) => {
					if (updater instanceof Function) state = updater(state);
					else state = mergeObjects(state, updater as Partial<TableState>);
					options.onStateChange?.(updater as never);
				},
			}) as unknown as TableOptionsResolved<TData>;
		});
	}

	updateOptions();

	$effect.pre(() => {
		updateOptions();
	});

	return table;
}

function mergeObjects(...sources: (object | undefined)[]): Record<string, unknown> {
	const target: Record<string, unknown> = {};
	for (const source of sources) {
		if (!source || typeof source !== "object") continue;
		const descriptors = Object.getOwnPropertyDescriptors(source);
		for (const key of Object.keys(descriptors)) {
			const desc = descriptors[key];
			if (desc.get || desc.set) {
				Object.defineProperty(target, key, desc);
			} else if (desc.value !== undefined) {
				target[key] = desc.value;
			}
		}
	}
	return target;
}
