<script lang="ts">
	import './layout.css';
	import * as Dialog from '#lib/components/ui/dialog/index.js';
	import { ModeWatcher, userPrefersMode, setMode } from 'mode-watcher';
	import { navigating, page } from '$app/state';
	import { goto, invalidateAll } from '$app/navigation';
	import { Menu, Sun, Moon, Monitor, LogOut, Palette, Search, Settings, Plus } from '@lucide/svelte';
	import * as DropdownMenu from '#lib/components/ui/dropdown-menu/index.js';
	import CommandPalette from '#lib/components/CommandPalette.svelte';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import MeowLogo from '#lib/components/MeowLogo.svelte';
	import { Toaster } from '#lib/components/ui/sonner/index.js';
	import { logout as apiLogout } from '#lib/api/auth.js';
	import { nav, navGroups } from '#lib/nav.js';
	import { schemes, setScheme, theme } from '#lib/theme.svelte.js';
	import type { LayoutProps } from './$types';
	import favicon from '#lib/assets/favicon.svg';

	let { data, children }: LayoutProps = $props();
	let open = $state(false);
	let searchOpen = $state(false);
	$effect(() => {
		const desktop = matchMedia('(min-width: 64rem)');
		const closeDrawer = () => { if (desktop.matches) open = false; };
		desktop.addEventListener('change', closeDrawer);
		return () => desktop.removeEventListener('change', closeDrawer);
	});
	// These pages render their own loading placeholders as soon as their shell mounts.
	const deferredRoutes = new Set(['/backups', '/certificates', '/databases', '/files', '/logs', '/nginx', '/sites']);
	const target = $derived(navigating.to?.url.pathname);
	const pendingRoute = $derived(target && target !== page.url.pathname
		? nav.find((item) => !deferredRoutes.has(item.href) && activePath(item.href, target))
		: undefined);

	function activePath(href: string, path: string) {
		return path === href || (href !== '/' && path.startsWith(href + '/'));
	}

	const active = (href: string) =>
		activePath(href, page.url.pathname);

	async function logout() {
		await apiLogout();
		await invalidateAll();
		await goto('/login');
	}
	const modes = [
		['light', Sun],
		['dark', Moon],
		['system', Monitor]
	] as const;
</script>

<svelte:head>
	<link rel="icon" href={favicon} />
	<title>meow</title>
</svelte:head>
<ModeWatcher />
{#snippet navigation(mobile: boolean)}
	<nav aria-label="Main" class="grid gap-4 px-3 py-4">
		{#each navGroups as group}
			<div class="grid gap-0.5">
				{#if group.label}
					<p class="px-3 pb-1 text-xs font-medium text-muted-foreground">{group.label}</p>
				{/if}
				{#each group.items as item (item.href)}
					<a href={item.href}
						data-sveltekit-preload-data={item.href === '/databases' ? 'off' : undefined}
						onclick={() => { if (mobile) open = false; }}
						aria-current={active(item.href) ? 'page' : undefined}
						class="flex min-h-9 items-center border-l-2 border-transparent px-3 py-1.5 text-sm hover:bg-accent aria-[current=page]:border-primary aria-[current=page]:bg-accent aria-[current=page]:font-semibold">
						{item.label}
					</a>
				{/each}
			</div>
		{/each}
	</nav>
{/snippet}

{#if data.user}
	{@const cell = 'inline-flex min-h-9 items-center gap-2 px-2.5 text-sm text-muted-foreground hover:bg-accent hover:text-foreground'}
	<header class="sticky top-0 z-30 flex h-14 items-center gap-2 border-b bg-card px-3 sm:px-5">
		<Dialog.Root bind:open>
			<Dialog.Trigger class="{cell} lg:hidden" aria-label="Open navigation"><Menu class="size-4" /></Dialog.Trigger>
			<Dialog.Content class="inset-y-0 left-0 top-0 block h-dvh w-72 max-w-[90vw] translate-x-0 translate-y-0 overflow-y-auto rounded-none border-r bg-card p-0 sm:max-w-[90vw] lg:hidden">
				<Dialog.Title class="border-b px-6 py-4 text-base font-semibold">Navigation</Dialog.Title>
				{@render navigation(true)}
			</Dialog.Content>
		</Dialog.Root>
		<a href="/" class="flex shrink-0 items-center gap-2 pr-2 text-base font-semibold">
			<MeowLogo class="size-4 text-primary" />meow
		</a>
		<div class="ml-auto flex items-center gap-1 sm:gap-2">
			<button class={cell} aria-label="Search" type="button" onclick={() => (searchOpen = true)}>
				<Search class="size-4" /><span class="hidden sm:inline">Search</span>
			</button>
			<DropdownMenu.Root>
				<DropdownMenu.Trigger class="inline-flex min-h-9 items-center gap-1.5 bg-primary px-2.5 text-sm font-medium text-primary-foreground hover:opacity-90" aria-label="Add">
					<Plus class="size-4" /><span class="hidden sm:inline">Add</span>
				</DropdownMenu.Trigger>
				<DropdownMenu.Content align="end" class="w-44">
					{#each [['/sites', 'Site'], ['/databases', 'Database'], ['/certificates', 'Certificate']] as [href, label]}
						<DropdownMenu.Item onSelect={() => goto(href + '?add=1')}>{label}</DropdownMenu.Item>
					{/each}
				</DropdownMenu.Content>
			</DropdownMenu.Root>
			<div class="ml-1 flex items-center border-l pl-1 sm:ml-2 sm:pl-2">
				<DropdownMenu.Root>
					<DropdownMenu.Trigger class={cell} aria-label="Theme"><Palette class="size-4" /></DropdownMenu.Trigger>
					<DropdownMenu.Content align="end" class="w-44">
						<DropdownMenu.Label>Mode</DropdownMenu.Label>
						{#each modes as [m, Icon]}
							<DropdownMenu.CheckboxItem checked={userPrefersMode.current === m} onSelect={() => setMode(m)}>
								<Icon class="size-3.5" /><span class="capitalize">{m}</span>
							</DropdownMenu.CheckboxItem>
						{/each}
						<DropdownMenu.Separator />
						<DropdownMenu.Label>Scheme</DropdownMenu.Label>
						{#each schemes as s}
							<DropdownMenu.CheckboxItem checked={theme.scheme === s} onSelect={() => setScheme(s)}>
								<span class="capitalize">{s}</span>
							</DropdownMenu.CheckboxItem>
						{/each}
					</DropdownMenu.Content>
				</DropdownMenu.Root>
				<DropdownMenu.Root>
					<DropdownMenu.Trigger class={cell} aria-label="Account"><Settings class="size-4" /></DropdownMenu.Trigger>
					<DropdownMenu.Content align="end" class="w-44">
						<DropdownMenu.Item onSelect={() => goto('/password')}>Account settings</DropdownMenu.Item>
						<DropdownMenu.Item onSelect={logout}><LogOut class="size-4" />Log out</DropdownMenu.Item>
					</DropdownMenu.Content>
				</DropdownMenu.Root>
			</div>
		</div>
		{#if navigating.to !== null}
			<div class="absolute inset-x-0 bottom-0 h-0.5 bg-primary motion-safe:animate-pulse" aria-hidden="true"></div>
		{/if}
	</header>
	<CommandPalette bind:open={searchOpen} />
	<div class="mx-auto grid max-w-[1920px] lg:grid-cols-[12rem_minmax(0,1fr)]">
		<aside class="sticky top-14 hidden h-[calc(100dvh-3.5rem)] overflow-y-auto border-r bg-card lg:block">
			{@render navigation(false)}
		</aside>
		<main class="relative min-w-0 px-3 py-5 sm:px-5 lg:px-7 2xl:px-8">
			{#if pendingRoute}
				{#key target}
					<LoadingPlaceholder
						label={'Loading ' + pendingRoute.label.toLowerCase()}
						class="absolute inset-x-0 top-0 z-10 min-h-full bg-background px-3 py-5 sm:px-5 lg:px-7 2xl:px-8"
					/>
				{/key}
			{/if}
			<div inert={!!pendingRoute}>
				{@render children()}
			</div>
		</main>
	</div>
{:else}
	{@render children()}
{/if}
<Toaster />
