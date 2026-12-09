<script lang="ts" generics="T extends object">
	import { invalidateAll } from '$app/navigation';
	import type { Snippet } from 'svelte';
	import type { PageRequest } from '#lib/page-request.js';
	import LoadingPlaceholder from './LoadingPlaceholder.svelte';
	import RetryMessage from './RetryMessage.svelte';

	let {
		request, label, kind, identity = '', retry = invalidateAll, children
	}: {
		request: PageRequest<T>;
		label: string;
		kind?: 'table' | 'cards' | 'form';
		identity?: string;
		retry?: () => void;
		children: Snippet<[T]>;
	} = $props();
	let loaded = $state.raw<{ identity: string; value: T }>();
	let failed = $state.raw<{ request: PageRequest<T>; message: string }>();
	const shown = $derived(loaded?.identity === identity ? loaded : undefined);
	const error = $derived(failed?.request === request ? failed.message : undefined);

	$effect(() => {
		const pending = request;
		const selection = identity;
		let current = true;
		void pending.then((result) => {
			if (!current) return;
			if (result.ok) loaded = { identity: selection, value: result.value };
			else failed = { request: pending, message: result.error };
		});
		return () => { current = false; };
	});
</script>

{#if error}<RetryMessage message={error} {retry} />{/if}
{#if shown}
	{@render children(shown.value)}
{:else if !error}
	{#key identity}<LoadingPlaceholder {label} {kind} />{/key}
{/if}
