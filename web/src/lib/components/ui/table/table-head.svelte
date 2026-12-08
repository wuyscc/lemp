<script lang="ts">
	import { cn, type WithElementRef } from "#lib/utils.js";
	import type { HTMLThAttributes } from "svelte/elements";

	let {
		ref = $bindable(null),
		class: className,
		children,
		...restProps
	}: WithElementRef<HTMLThAttributes> = $props();
</script>

<th bind:this={ref} data-slot="table-head" scope="col" class={cn("text-muted-foreground px-3 py-2 text-left align-middle text-[10px] font-medium tracking-[0.14em] uppercase [&:has([role=checkbox])]:pr-0", className)} {...restProps}>
	{@render children?.()}
</th>
