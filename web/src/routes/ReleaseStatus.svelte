<script lang="ts">
	import { onMount } from 'svelte';
	import { navigating } from '$app/state';
	import { Popover } from 'bits-ui';
	import { ChevronDown, RefreshCw } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { getReleaseStatus, checkRelease, type ReleaseStatus } from '#lib/api/system.js';

	const interval = 12 * 60 * 60 * 1000;
	let open = $state(false);
	$effect(() => { if (navigating.to) open = false; });
	let release = $state<ReleaseStatus>();
	let loading = $state(true);
	let checking = $state(false);
	let failed = $state(false);
	let mounted = false;
	let timer: ReturnType<typeof setTimeout>;
	let nextCheck = 0;

	function schedule() {
		clearTimeout(timer);
		if (!mounted || document.hidden || loading || checking) return;
		timer = setTimeout(() => void check('if_due'), Math.max(0, nextCheck - Date.now()));
	}

	function apply(result: ReleaseStatus) {
		const previous = release;
		release = result.check_failed && !result.checked_at && previous?.checked_at && previous.current === result.current
			? { ...previous, check_failed: true, next_check_at: result.next_check_at, server_time: result.server_time }
			: result;
		failed = result.check_failed;
		// Use the server timestamps to schedule the interval, keeping the local
		// clock from repeatedly retrying if it is ahead of the server.
		const remaining = result.next_check_at ? Date.parse(result.next_check_at) - Date.parse(result.server_time) : 0;
		nextCheck = Date.now() + Math.max(0, remaining || 0);
	}

	async function check(mode: 'if_due' | 'force') {
		if (!mounted || checking || loading) return;
		clearTimeout(timer);
		checking = true;
		try {
			const result = await checkRelease(mode);
			if (!mounted) return;
			apply(result);
		} catch {
			if (!mounted) return;
			failed = true;
			nextCheck = Date.now() + interval;
		} finally {
			if (mounted) {
				checking = false;
				schedule();
			}
		}
	}

	onMount(() => {
		mounted = true;
		void getReleaseStatus()
			.then((result) => { if (mounted) apply(result); })
			.catch(() => {
				if (!mounted) return;
				failed = true;
				nextCheck = Date.now() + interval;
			})
			.finally(() => {
				if (!mounted) return;
				loading = false;
				schedule();
			});
		document.addEventListener('visibilitychange', schedule);
		return () => {
			mounted = false;
			clearTimeout(timer);
			document.removeEventListener('visibilitychange', schedule);
		};
	});

	const statusText = $derived(release?.status === 'update_available' ? 'Update available'
		: release?.status === 'up_to_date' ? 'Up to date'
		: release?.status === 'ahead' ? 'Running a newer version'
		: release?.status === 'development' ? 'Development build'
		: '');
</script>

<Popover.Root bind:open>
	<Popover.Trigger aria-label={`Meow release status ${release?.current ?? ''}${release?.status === 'update_available' ? ', update available' : ''}`}
		class="inline-flex min-h-9 min-w-0 items-center gap-1 px-1 text-xs text-muted-foreground hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring sm:gap-1.5 sm:px-2">
		<span class="truncate font-mono">{release?.current ?? 'Version'}</span>
		<ChevronDown class="size-3 shrink-0" aria-hidden="true" />
		{#if release?.status === 'update_available'}
			<span class="shrink-0 whitespace-nowrap border border-primary/40 bg-primary/10 px-1 py-0.5 text-primary">
				<span class="sm:hidden">Update</span><span class="hidden sm:inline">Update available</span>
			</span>
		{/if}
	</Popover.Trigger>
	<Popover.Portal>
		<Popover.Content align="start" sideOffset={8} aria-label="Meow release status"
			class="z-50 grid w-80 max-w-[calc(100vw-1rem)] gap-3 border bg-popover p-4 text-sm text-popover-foreground shadow-md">
			<dl class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1.5" aria-live="polite">
				<dt class="text-muted-foreground">Installed version</dt>
				<dd class="wrap-anywhere font-mono">{release?.current ?? (loading ? 'Loading…' : 'Unavailable')}</dd>
				<dt class="text-muted-foreground">Release status</dt>
				<dd class:text-primary={release?.status === 'update_available'}>{statusText || 'Waiting for a check'}</dd>
				<dt class="text-muted-foreground">Last successful check</dt>
				<dd>{#if release?.checked_at}<time datetime={release.checked_at}>{new Date(release.checked_at).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })}</time>{:else}—{/if}</dd>
				{#if release?.status === 'update_available'}
					<dt class="text-muted-foreground">Latest release</dt>
					<dd class="font-mono">{release.latest}</dd>
				{/if}
			</dl>
			{#if release?.status === 'update_available'}
				<div class="grid gap-1 text-xs">
					{#if release.release_url}<a class="text-primary underline underline-offset-4" href={release.release_url} target="_blank" rel="noreferrer">Release notes</a>{/if}
					<code>sudo meow update</code>
				</div>
			{/if}
			{#if failed}<p role="status" class="text-xs text-destructive">Could not check for updates. Try again below.</p>{/if}
			<Button variant="outline" class="justify-self-start" disabled={loading || checking} onclick={() => check('force')}>
				<RefreshCw class={checking ? 'motion-safe:animate-spin' : undefined} />{checking ? 'Checking…' : 'Check for updates'}
			</Button>
		</Popover.Content>
	</Popover.Portal>
</Popover.Root>
