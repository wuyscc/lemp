<script lang="ts" generics="T extends object">
	import { invalidateAll } from '$app/navigation';
	import type { Snippet } from 'svelte';
	import type { PageRequest } from '#lib/page-request.js';
	import { requestState, type RequestState } from '#lib/request-state.svelte.js';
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
		children: Snippet<[T, RequestState<T>]>;
	} = $props();

	const state = requestState(() => ({ request, identity }));
	const error = $derived(state.result?.error);
</script>

{#if !state.value && title}<PageHeader {title} {subtitle} />{/if}
{#if error}<RetryMessage message={error} {retry} />{/if}
{#if state.value}
	{#if state.refreshing}<p role="status" class="mb-2 text-xs text-muted-foreground">Updating…</p>{/if}
	<div aria-busy={!state.result}>{@render children(state.value, state)}</div>
{:else if !error}
	{#key identity}<LoadingPlaceholder {label} {kind} />{/key}
{/if}
