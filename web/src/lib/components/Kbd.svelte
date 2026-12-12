<script lang="ts">
	import { onMount } from 'svelte';
	import { detectMac, formatShortcut } from '#lib/shortcut.js';

	let { keys, class: className = '' }: { keys: string; class?: string } = $props();

	// Platform is only known in the browser; render the non-mac label until mounted.
	let mac = $state(false);
	onMount(() => {
		mac = detectMac();
	});

	const label = $derived(formatShortcut(keys, mac));
</script>

<kbd
	class="inline-flex h-5 min-w-5 items-center justify-center gap-1 border bg-muted px-1.5 font-mono text-[11px] leading-none text-muted-foreground {className}"
	aria-label={label.parts.join(' ')}
>
	{label.text}
</kbd>
