<script lang="ts">
	import './layout.css';
	import * as Dialog from '#lib/components/ui/dialog/index.js';
	import { ModeWatcher, userPrefersMode, setMode } from 'mode-watcher';
	import { navigating, page } from '$app/state';
	import { goto, invalidateAll } from '$app/navigation';
	import { Menu, Sun, Moon, Monitor, LogOut, Palette, Search, Shield, UserRound, Plus, PanelLeftClose, PanelLeftOpen } from '@lucide/svelte';
	import { Tooltip } from 'bits-ui';
	import { readPreference, writePreference } from '#lib/preferences.js';
	import * as DropdownMenu from '#lib/components/ui/dropdown-menu/index.js';
	import Kbd from '#lib/components/Kbd.svelte';
	import CommandPalette from '#lib/components/CommandPalette.svelte';
	import ReleaseStatus from './ReleaseStatus.svelte';
	import MeowLogo from '#lib/components/MeowLogo.svelte';
	import { Toaster } from '#lib/components/ui/sonner/index.js';
	import { logout as apiLogout } from '#lib/api/auth.js';
	import { navFor } from '#lib/nav.js';
	import { schemes, setScheme, theme } from '#lib/theme.svelte.js';
	import type { LayoutProps } from './$types';
	import favicon from '#lib/assets/favicon.svg';

	let { data, children }: LayoutProps = $props();
	let open = $state(false);
	let searchOpen = $state(false);
	const sidebarKey = 'meow-sidebar';
	let collapsed = $state(readPreference(sidebarKey) === 'collapsed');

	function toggleSidebar() {
		collapsed = !collapsed;
		writePreference(sidebarKey, collapsed ? 'collapsed' : 'expanded');
	}
	$effect(() => {
		const desktop = matchMedia('(min-width: 64rem)');
		const closeDrawer = () => { if (desktop.matches) open = false; };
		desktop.addEventListener('change', closeDrawer);
		return () => desktop.removeEventListener('change', closeDrawer);
	});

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
	const initial = $derived((data.user?.username ?? '?').trim().charAt(0) || '?');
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
	{@const rail = !mobile && collapsed}
	{@const linkClass = 'flex min-h-9 items-center gap-2.5 border-l-2 border-transparent py-1.5 text-sm text-muted-foreground hover:bg-accent hover:text-foreground focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-ring aria-[current=page]:border-primary aria-[current=page]:bg-accent aria-[current=page]:font-semibold aria-[current=page]:text-foreground'}
	<nav aria-label="Main" class="grid gap-4 py-4 {rail ? 'px-1.5' : 'px-3'}">
		<Tooltip.Provider delayDuration={200}>
			{#each navFor(data.user?.role) as group}
				<div class="grid gap-0.5">
					{#if group.label && !rail}
						<p class="px-3 pb-1 text-xs font-medium text-muted-foreground">{group.label}</p>
					{:else if rail && group.label}
						<hr class="mx-2 mb-2 border-border" />
					{/if}
					{#each group.items as item (item.href)}
						{@const Icon = item.icon}
						{#if rail}
							<Tooltip.Root>
								<Tooltip.Trigger>
									{#snippet child({ props })}
										<a {...props} type={undefined} href={item.href}
											aria-label={item.label}
											aria-current={active(item.href) ? 'page' : undefined}
											data-sveltekit-preload-data={item.href === '/databases' ? 'off' : undefined}
											class="{linkClass} justify-center">
											<Icon class="size-4 shrink-0" aria-hidden="true" />
										</a>
									{/snippet}
								</Tooltip.Trigger>
								<Tooltip.Portal>
									<Tooltip.Content role="tooltip" side="right" sideOffset={8} class="z-50 border bg-popover px-2 py-1 text-xs text-popover-foreground">
										{item.label}
									</Tooltip.Content>
								</Tooltip.Portal>
							</Tooltip.Root>
						{:else}
							<a href={item.href}
								data-sveltekit-preload-data={item.href === '/databases' ? 'off' : undefined}
								onclick={() => { if (mobile) open = false; }}
								aria-current={active(item.href) ? 'page' : undefined}
								class="{linkClass} px-3">
								<Icon class="size-4 shrink-0" aria-hidden="true" />
								{item.label}
							</a>
						{/if}
					{/each}
				</div>
			{/each}
		</Tooltip.Provider>
	</nav>
{/snippet}

{#if data.user}
	{@const cell = 'inline-flex min-h-9 items-center gap-2 px-1.5 text-sm sm:px-2.5 text-muted-foreground hover:bg-accent hover:text-foreground'}
	<header class="sticky top-0 z-30 flex h-14 items-center gap-0.5 border-b bg-card px-1 sm:gap-2 sm:px-5">
		<Dialog.Root bind:open>
			<Dialog.Trigger class="{cell} lg:hidden" aria-label="Open navigation"><Menu class="size-4" /></Dialog.Trigger>
			<Dialog.Content class="inset-y-0 left-0 top-0 block h-dvh w-72 max-w-[90vw] translate-x-0 translate-y-0 overflow-y-auto rounded-none border-r bg-card p-0 sm:max-w-[90vw] lg:hidden">
				<Dialog.Title class="border-b px-6 py-4 text-base font-semibold">Navigation</Dialog.Title>
				{@render navigation(true)}
			</Dialog.Content>
		</Dialog.Root>
		<a href="/" class="flex shrink-0 items-center gap-1 pr-1 text-base sm:gap-2 sm:pr-2 font-semibold">
			<MeowLogo class="size-4 text-primary" />meow
		</a>
		<ReleaseStatus user={data.user} />
		<div class="ml-auto flex items-center gap-1 sm:gap-2">
			<button class={cell} aria-label="Search" aria-keyshortcuts="Control+K Meta+K" type="button" onclick={() => (searchOpen = true)}>
				<Search class="size-4" /><span class="hidden sm:inline">Search</span><Kbd keys="mod+k" class="ml-1 hidden md:inline-flex" />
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
					<DropdownMenu.Trigger class={cell} aria-label="Account menu">
						<span class="inline-flex size-6 items-center justify-center bg-primary font-mono text-xs font-semibold uppercase text-primary-foreground" aria-hidden="true">{initial}</span>
					</DropdownMenu.Trigger>
					<DropdownMenu.Content align="end" class="w-56">
						<div class="flex items-center gap-2.5 px-2 py-2">
							<span class="inline-flex size-8 shrink-0 items-center justify-center bg-primary font-mono text-sm font-semibold uppercase text-primary-foreground" aria-hidden="true">{initial}</span>
							<div class="min-w-0">
								<p class="truncate text-sm font-medium" title={data.user.username}>{data.user.username}</p>
							</div>
						</div>
						<DropdownMenu.Separator />
						<DropdownMenu.Item onSelect={() => goto('/password')}><UserRound class="size-4" />Account settings</DropdownMenu.Item>
						<DropdownMenu.Item onSelect={() => goto('/security')}><Shield class="size-4" />Security</DropdownMenu.Item>
						<DropdownMenu.Separator />
						<DropdownMenu.Item variant="destructive" onSelect={logout}><LogOut class="size-4" />Log out</DropdownMenu.Item>
					</DropdownMenu.Content>
				</DropdownMenu.Root>
			</div>
		</div>
		{#if navigating.to !== null}
			<div class="absolute inset-x-0 bottom-0 h-0.5 bg-primary motion-safe:animate-pulse" aria-hidden="true"></div>
		{/if}
	</header>
	<CommandPalette bind:open={searchOpen} role={data.user?.role} />
	<div class="grid {collapsed ? 'lg:grid-cols-[56px_minmax(0,1fr)]' : 'lg:grid-cols-[208px_minmax(0,1fr)]'}">
		<aside class="sticky top-14 hidden h-[calc(100dvh-3.5rem)] flex-col border-r bg-card lg:flex">
			<div id="desktop-sidebar" class="min-h-0 flex-1 overflow-y-auto">
				{@render navigation(false)}
			</div>
			<div class="border-t p-1.5">
<Tooltip.Provider delayDuration={200}>
					{#if collapsed}
						<Tooltip.Root>
							<Tooltip.Trigger>
								{#snippet child({ props })}
													<button {...props} type="button" class="{cell} w-full {collapsed ? 'justify-center' : ''} focus-visible:outline-2 focus-visible:outline-ring"
					aria-label={collapsed ? 'Expand sidebar' : 'Collapse sidebar'}
					aria-controls="desktop-sidebar" aria-expanded={!collapsed} onclick={toggleSidebar}>
					{#if collapsed}<PanelLeftOpen class="size-4" />{:else}<PanelLeftClose class="size-4" />Collapse{/if}
				</button>
								{/snippet}
							</Tooltip.Trigger>
							<Tooltip.Portal>
								<Tooltip.Content role="tooltip" side="right" sideOffset={8} class="z-50 border bg-popover px-2 py-1 text-xs text-popover-foreground">Expand</Tooltip.Content>
							</Tooltip.Portal>
						</Tooltip.Root>
					{:else}
										<button type="button" class="{cell} w-full {collapsed ? 'justify-center' : ''} focus-visible:outline-2 focus-visible:outline-ring"
					aria-label={collapsed ? 'Expand sidebar' : 'Collapse sidebar'}
					aria-controls="desktop-sidebar" aria-expanded={!collapsed} onclick={toggleSidebar}>
					{#if collapsed}<PanelLeftOpen class="size-4" />{:else}<PanelLeftClose class="size-4" />Collapse{/if}
				</button>
					{/if}
				</Tooltip.Provider>
			</div>
		</aside>
		<main class="relative min-w-0 px-3 py-5 sm:px-5 lg:px-7 2xl:px-8">
			{@render children()}
		</main>
	</div>
{:else}
	{@render children()}
{/if}
<Toaster />
