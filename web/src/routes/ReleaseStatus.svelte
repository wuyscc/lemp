<script lang="ts">
	import { onMount } from 'svelte';
	import { RefreshCw } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { getReleaseStatus, checkRelease, type ReleaseStatus } from '#lib/api/system.js';

	const interval = 12 * 60 * 60 * 1000;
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
		release = result;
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
		: '');
</script>

<section aria-labelledby="meow-version" class="mb-5 flex flex-wrap items-start justify-between gap-3 border bg-card px-4 py-3">
	<div class="min-w-0">
		<h2 id="meow-version" class="flex flex-wrap items-baseline gap-x-2 text-sm font-semibold">
			Meow version
			<span class="wrap-anywhere font-mono font-normal text-primary">{release?.current ?? (loading ? 'Loading…' : 'Unavailable')}</span>
		</h2>
		<div aria-live="polite" class="mt-1 flex flex-wrap items-baseline gap-x-4 gap-y-1 text-xs text-muted-foreground">
			{#if release?.latest}
				<span>Latest release <span class="text-foreground">{release.latest}</span></span>
				{#if statusText}<span class={release.status === 'update_available' ? 'text-primary' : undefined}>{statusText}</span>{/if}
				{#if release.checked_at}
					<span>{failed ? 'Last successful check' : 'Last checked'} <time datetime={release.checked_at}>{new Date(release.checked_at).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })}</time></span>
				{/if}
			{:else if !failed && !checking && !loading}
				<span>Waiting for the first update check</span>
			{/if}
			{#if checking}<span>Checking for updates…</span>{/if}
			{#if failed}<span class="text-destructive">Could not check for updates.</span>{/if}
		</div>
		{#if release?.status === 'update_available' && release.release_url}
			<p class="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs">
				<a class="text-primary underline underline-offset-4" href={release.release_url} target="_blank" rel="noreferrer">Release notes</a>
				<span class="text-muted-foreground">Install with <code class="text-foreground">sudo meow update</code></span>
			</p>
		{/if}
	</div>
	<Button variant="outline" disabled={loading || checking} onclick={() => check('force')}>
		<RefreshCw class={checking ? 'motion-safe:animate-spin' : undefined} />Check for updates
	</Button>
</section>
