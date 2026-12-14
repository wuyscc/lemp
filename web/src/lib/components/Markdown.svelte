<script lang="ts">
	import { parseMarkdown, type MarkdownInline } from '#lib/markdown.js';

	let { source }: { source: string } = $props();
	const blocks = $derived(parseMarkdown(source));
</script>

{#snippet renderInlines(inlines: MarkdownInline[])}
	{#each inlines as node}
		{#if node.type === 'text'}
			{node.value}
		{:else if node.type === 'code'}
			<code class="bg-muted px-1 py-0.5 font-mono text-[11px]">{node.value}</code>
		{:else if node.type === 'strong'}
			<strong class="font-semibold text-foreground">{@render renderInlines(node.children)}</strong>
		{:else if node.type === 'em'}
			<em>{@render renderInlines(node.children)}</em>
		{:else if node.type === 'link'}
			<a class="text-primary underline underline-offset-4" href={node.href} target="_blank" rel="noopener noreferrer">{node.label}</a>
		{/if}
	{/each}
{/snippet}

<div class="space-y-3 text-xs leading-relaxed text-foreground wrap-anywhere">
	{#each blocks as block}
		{#if block.type === 'heading'}
			{#if block.level === 1}
				<h1 class="border-b pb-1 text-sm font-semibold text-foreground">{@render renderInlines(block.inlines)}</h1>
			{:else if block.level === 2}
				<h2 class="border-b pb-1 text-sm font-semibold text-foreground">{@render renderInlines(block.inlines)}</h2>
			{:else if block.level === 3}
				<h3 class="text-xs font-semibold text-foreground">{@render renderInlines(block.inlines)}</h3>
			{:else}
				<h4 class="text-xs font-medium text-muted-foreground">{@render renderInlines(block.inlines)}</h4>
			{/if}
		{:else if block.type === 'list'}
			{#if block.ordered}
				<ol class="list-decimal space-y-1 pl-4 text-muted-foreground">
					{#each block.items as item}
						<li>{@render renderInlines(item)}</li>
					{/each}
				</ol>
			{:else}
				<ul class="list-disc space-y-1 pl-4 text-muted-foreground">
					{#each block.items as item}
						<li>{@render renderInlines(item)}</li>
					{/each}
				</ul>
			{/if}
		{:else if block.type === 'code'}
			<pre class="overflow-x-auto border bg-muted/50 p-2 font-mono text-[11px]">{block.text}</pre>
		{:else if block.type === 'quote'}
			<blockquote class="border-l-2 border-muted-foreground/40 pl-3 text-muted-foreground">{@render renderInlines(block.inlines)}</blockquote>
		{:else if block.type === 'hr'}
			<hr class="border-border" />
		{:else}
			<p class="text-muted-foreground">{@render renderInlines(block.inlines)}</p>
		{/if}
	{/each}
</div>
