<script lang="ts">
	import type { Snippet } from 'svelte';
	import { Badge } from '#lib/components/ui/badge/index.js';
	let { children }: { children: Snippet } = $props();
</script>

<Badge variant="outline" class="h-auto rounded-none px-1.5 text-[10px] tracking-[0.14em] uppercase">
	{@render children()}
</Badge>
