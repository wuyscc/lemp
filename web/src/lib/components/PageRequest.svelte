<script lang="ts" generics="T extends object">
	import { invalidateAll } from '$app/navigation';
	import type { Snippet } from 'svelte';
	import type { PageRequest } from '#lib/page-request.js';
	import LoadingPlaceholder, { type LoadingKind } from './LoadingPlaceholder.svelte';
	import PageHeader from './PageHeader.svelte';
	import RetryMessage from './RetryMessage.svelte';

	let {
		request, label, kind, identity = '', retry = invalidateAll, title, subtitle, children
	}: {
		request: PageRequest<T>;
		label: string;
		kind?: LoadingKind;
		identity?: string;
		retry?: () => void;
		title?: string;
		subtitle?: string;
		children: Snippet<[T]>;
	} = $props();

	let loaded = $state.raw<{ identity: string; value: T }>();
	let settled = $state.raw<{ request: PageRequest<T>; identity: string; error: string | null }>();
	let slow = $state(false);
	const shown = $derived(loaded?.identity === identity ? loaded : undefined);
	const complete = $derived(settled?.request === request && settled.identity === identity);
	const error = $derived(complete ? settled?.error : undefined);

	$effect(() => {
		const pending = request;
		const selection = identity;
		let current = true;
		const isCurrent = () => current && pending === request && selection === identity;
		slow = false;
		const timer = setTimeout(() => {
			if (isCurrent()) slow = true;
		}, 150);
		void pending.then((result) => {
			clearTimeout(timer);
			if (!isCurrent()) return;
			if (result.ok) loaded = { identity: selection, value: result.value };
			settled = { request: pending, identity: selection, error: result.error };
		});
		return () => { current = false; clearTimeout(timer); };
	});
</script>

{#if !shown && title}<PageHeader {title} {subtitle} />{/if}
{#if error}<RetryMessage message={error} {retry} />{/if}
{#if shown}
	{#if !complete && slow}<p role="status" class="mb-2 text-xs text-muted-foreground">Updating…</p>{/if}
	<div aria-busy={!complete}>{@render children(shown.value)}</div>
{:else if !error}
	{#key identity}<LoadingPlaceholder {label} {kind} />{/key}
{/if}
