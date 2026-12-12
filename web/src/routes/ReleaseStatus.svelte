<script lang="ts">
	import { onDestroy, onMount } from 'svelte';
	import { navigating } from '$app/state';
	import { Popover } from 'bits-ui';
	import { Check, ChevronDown, Copy, RefreshCw } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { releaseHeadline, serverNow, updateCommand } from '#lib/release-status.js';
	import { relativeTime } from '#lib/package-updates.js';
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
		receivedAt = Date.now();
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

	const headline = $derived(releaseHeadline(release, failed));
	let receivedAt = $state(Date.now());
	let now = $state(Date.now());
	$effect(() => {
		if (!open) return;
		now = Date.now();
		const t = setInterval(() => (now = Date.now()), 30_000);
		return () => clearInterval(t);
	});
	let copied = $state(false);
	let copyFailed = $state(false);
	let copyTimer: ReturnType<typeof setTimeout>;
	let commandEl = $state<HTMLElement>();
	onDestroy(() => clearTimeout(copyTimer));
	function selectCommand() {
		if (!commandEl) return false;
		const range = document.createRange();
		range.selectNodeContents(commandEl);
		const sel = getSelection();
		sel?.removeAllRanges();
		sel?.addRange(range);
		return true;
	}
	async function copyCommand() {
		let ok = false;
		try {
			await navigator.clipboard.writeText(updateCommand);
			ok = true;
		} catch {
			// Plain-HTTP origins have no clipboard API; select the text and try the legacy copy.
			try { ok = selectCommand() && document.execCommand('copy'); } catch { ok = false; }
		}
		if (!ok) selectCommand();
		copied = ok;
		copyFailed = !ok;
		clearTimeout(copyTimer);
		copyTimer = setTimeout(() => { copied = false; copyFailed = false; }, ok ? 2000 : 6000);
	}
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
			class="z-50 grid w-80 min-w-64 max-w-[calc(100vw-1rem)] gap-3 border bg-popover p-4 text-sm text-popover-foreground shadow-md">
			<div class="grid gap-1">
				<p aria-live="polite" class="flex items-center gap-2 font-medium {headline.tone === 'update' ? 'text-primary' : headline.tone === 'error' ? 'text-destructive' : ''}">
					<span class="size-2 shrink-0 {headline.tone === 'ok' ? 'bg-ok' : headline.tone === 'update' ? 'bg-primary' : headline.tone === 'error' ? 'bg-destructive' : 'bg-muted-foreground'}" aria-hidden="true"></span>
					{headline.text}
				</p>
				<p class="font-mono text-xs text-muted-foreground">{release?.current ?? (loading ? 'Loading…' : 'Version unavailable')}</p>
				<p class="whitespace-nowrap text-xs text-muted-foreground">
					{#if release?.checked_at}Checked <time datetime={release.checked_at} title={new Date(release.checked_at).toLocaleString()}>{relativeTime(release.checked_at, serverNow(release.server_time, receivedAt, now))}</time>{:else}Not checked yet{/if}
				</p>
			</div>
			{#if release?.status === 'update_available'}
				<div class="grid gap-2">
					<div class="flex items-center justify-between gap-2 border bg-muted px-2 py-1.5">
						<code bind:this={commandEl} class="font-mono text-xs">{updateCommand}</code>
						<button type="button" class="inline-flex size-7 shrink-0 items-center justify-center text-muted-foreground hover:bg-accent hover:text-foreground focus-visible:outline-2 focus-visible:outline-ring"
							aria-label={copied ? 'Copied' : 'Copy update command'} title={copied ? 'Copied' : 'Copy'} onclick={copyCommand}>
							{#if copied}<Check class="size-3.5" />{:else}<Copy class="size-3.5" />{/if}
						</button>
					</div>
					{#if copyFailed}<p role="status" class="text-xs text-destructive">Copy failed: select the command and copy it.</p>{/if}
					{#if release.release_url}<a class="text-xs text-primary underline underline-offset-4" href={release.release_url} target="_blank" rel="noreferrer">Release notes</a>{/if}
				</div>
			{/if}
			<Button variant="outline" class="w-full" disabled={loading || checking} onclick={() => check('force')}>
				<RefreshCw class={checking ? 'motion-safe:animate-spin' : undefined} />{checking ? 'Checking…' : 'Check for updates'}
			</Button>
		</Popover.Content>
	</Popover.Portal>
</Popover.Root>
