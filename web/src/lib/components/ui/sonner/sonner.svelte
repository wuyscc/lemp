<script lang="ts">
	import { mode } from "mode-watcher";
	import { Toaster as Sonner, type ToasterProps as SonnerProps } from "svelte-sonner";
	import Loader2Icon from '@lucide/svelte/icons/loader-2';
	import CircleCheckIcon from '@lucide/svelte/icons/circle-check';
	import OctagonXIcon from '@lucide/svelte/icons/octagon-x';
	import InfoIcon from '@lucide/svelte/icons/info';
	import TriangleAlertIcon from '@lucide/svelte/icons/triangle-alert';

	let { ...restProps }: SonnerProps = $props();
</script>

<!-- `!` beats the library's unlayered styles. pointer-events keeps toasts usable over an open dialog. -->
<Sonner
	theme={mode.current}
	class="toaster group font-sans!"
	style="--normal-bg: var(--color-popover); --normal-text: var(--color-popover-foreground); --normal-border: var(--color-border);"
	position="bottom-right"
	offset={16}
	duration={4500}
	closeButton
	closeButtonAriaLabel="Dismiss notification"
	expand
	visibleToasts={9}
	gap={8}
	toastOptions={{
		classes: {
			toast: "cn-toast pointer-events-auto items-start! rounded-lg! border-l-2! p-2.5! leading-relaxed",
			content: "flex-1",
			title: "font-normal!",
			closeButton:
				"static! order-last transform-none! rounded-none! border-0! bg-transparent! text-muted-foreground! hover:text-foreground!",
			success: "border-l-ok! [&_[data-icon]]:text-ok",
			error: "border-l-destructive! [&_[data-icon]]:text-destructive",
			info: "border-l-primary! [&_[data-icon]]:text-primary",
		},
	}}
	{...restProps}
>
	{#snippet loadingIcon()}
		<Loader2Icon class="size-4 animate-spin" />
	{/snippet}
	{#snippet successIcon()}
		<CircleCheckIcon class="size-4" />
	{/snippet}
	{#snippet errorIcon()}
		<OctagonXIcon class="size-4" />
	{/snippet}
	{#snippet infoIcon()}
		<InfoIcon class="size-4" />
	{/snippet}
	{#snippet warningIcon()}
		<TriangleAlertIcon class="size-4" />
	{/snippet}
</Sonner>
