<script lang="ts" module>
	import { type VariantProps, tv } from "tailwind-variants";

	export const alertVariants = tv({
		base: "grid grid-cols-[minmax(0,1fr)] gap-0.5 rounded-none border px-3 py-2 text-left text-xs wrap-break-word has-data-[slot=alert-action]:relative has-data-[slot=alert-action]:pr-18 has-[>svg]:grid-cols-[auto_1fr] has-[>svg]:gap-x-2.5 *:[svg]:row-span-2 *:[svg]:translate-y-0.5 *:[svg]:text-current *:[svg:not([class*='size-'])]:size-4 group/alert relative",
		variants: {
			variant: {
				default: "bg-card text-card-foreground",
				destructive: "border-destructive text-destructive",
				notice: "border-primary",
				success: "border-ok text-ok",
			},
			// bar: message on the left, action button on the right.
			layout: {
				stack: "",
				bar: "flex flex-wrap items-center justify-between gap-3",
			},
		},
		defaultVariants: {
			variant: "default",
			layout: "stack",
		},
	});

	export type AlertVariant = VariantProps<typeof alertVariants>["variant"];
	export type AlertLayout = VariantProps<typeof alertVariants>["layout"];
</script>

<script lang="ts">
	import { cn, type WithElementRef } from "#lib/utils.js";
	import type { HTMLAttributes } from "svelte/elements";

	let {
		ref = $bindable(null),
		class: className,
		variant = "default",
		layout = "stack",
		children,
		...restProps
	}: WithElementRef<HTMLAttributes<HTMLDivElement>> & {
		variant?: AlertVariant;
		layout?: AlertLayout;
	} = $props();
</script>

<div
	bind:this={ref}
	data-slot="alert"
	role="alert"
	class={cn(alertVariants({ variant, layout }), className)}
	{...restProps}
>
	{@render children?.()}
</div>
