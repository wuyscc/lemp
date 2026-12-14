<script lang="ts">
	import type { Snippet } from 'svelte';
	import { Badge } from '#lib/components/ui/badge/index.js';

	export type ChipVariant = 'default' | 'ok' | 'warn' | 'bad' | 'muted';

	const TONES: Record<ChipVariant, string> = {
		default: '',
		ok: 'border-ok/40 bg-ok/15 text-ok',
		warn: 'border-primary/40 bg-primary/15 text-primary',
		bad: 'border-destructive/40 bg-destructive/15 text-destructive',
		muted: 'border-border bg-muted/50 text-muted-foreground'
	};

	let { variant = 'default', children }: { variant?: ChipVariant; children: Snippet } = $props();
</script>

<Badge variant="outline" class="h-auto rounded-none px-1.5 text-[10px] tracking-[0.14em] uppercase {TONES[variant]}">
	{@render children()}
</Badge>
