<script lang="ts">
	import './layout.css';
	import { slide } from 'svelte/transition';
	import { ModeWatcher, userPrefersMode, setMode } from 'mode-watcher';
	import { navigating, page } from '$app/state';
	import { goto, invalidateAll } from '$app/navigation';
	import { Menu, X, Sun, Moon, Monitor, LogOut, Palette, Search, Settings, Plus, ChevronDown } from '@lucide/svelte';
	import * as DropdownMenu from '#lib/components/ui/dropdown-menu/index.js';
	import CommandPalette from '#lib/components/CommandPalette.svelte';
	import MeowLogo from '#lib/components/MeowLogo.svelte';
	import { Toaster } from '#lib/components/ui/sonner/index.js';
	import { logout as apiLogout } from '#lib/api/auth.js';
	import { moreNav, nav, primaryNav } from '#lib/nav.js';
	import { schemes, setScheme, theme } from '#lib/theme.svelte.js';
	import type { LayoutProps } from './$types';
	import favicon from '#lib/assets/favicon.svg';

	let { data, children }: LayoutProps = $props();
	let open = $state(false);
	let searchOpen = $state(false);

	const active = (href: string) =>
		href === '/' ? page.url.pathname === '/' : page.url.pathname.startsWith(href);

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
{#if navigating.to !== null}
	<div class="fixed inset-x-0 top-0 z-50 h-0.5 bg-primary animate-pulse" aria-hidden="true"></div>
{/if}

{#if data.user}
	{@const cell =
		'flex h-full items-center justify-center border-l px-2.5 sm:px-3 text-muted-foreground transition-colors duration-150 hover:bg-accent hover:text-foreground'}
	<header class="sticky top-0 z-30 border-b bg-card/95 backdrop-blur-xs">
		<div class="mx-auto flex h-12 max-w-[1920px] items-stretch 2xl:border-x">
			<a href="/" class="flex shrink-0 items-center gap-2 px-3 sm:px-4 text-xs font-semibold tracking-[0.2em] whitespace-nowrap uppercase transition-opacity duration-150 hover:opacity-80">
				<MeowLogo class="size-4 text-primary" />meow
			</a>

			<nav aria-label="Main" class="hidden min-w-0 flex-1 items-stretch border-l xl:flex">
				{#each primaryNav as item}
					<a
						href={item.href}
						aria-current={active(item.href) ? 'page' : undefined}
						class="flex items-center border-r px-3 2xl:px-4 text-[11px] font-medium tracking-[0.14em] whitespace-nowrap uppercase transition-colors duration-150 aria-[current=page]:bg-foreground aria-[current=page]:text-background not-aria-[current=page]:text-muted-foreground not-aria-[current=page]:hover:bg-accent not-aria-[current=page]:hover:text-foreground"
					>
						{item.label}
					</a>
				{/each}
				<!-- Rarely used pages share one cell; it takes the active style when one of them is open. -->
				<DropdownMenu.Root>
					<DropdownMenu.Trigger
						aria-current={moreNav.some((i) => active(i.href)) ? 'page' : undefined}
						class="flex items-center gap-1 border-r px-3 2xl:px-4 text-[11px] font-medium tracking-[0.14em] whitespace-nowrap uppercase transition-colors duration-150 aria-[current=page]:bg-foreground aria-[current=page]:text-background not-aria-[current=page]:text-muted-foreground not-aria-[current=page]:hover:bg-accent not-aria-[current=page]:hover:text-foreground"
					>
						More<ChevronDown class="size-3" />
					</DropdownMenu.Trigger>
					<DropdownMenu.Content align="start" class="w-40">
						{#each moreNav as item}
							<DropdownMenu.Item onSelect={() => goto(item.href)}>{item.label}</DropdownMenu.Item>
						{/each}
					</DropdownMenu.Content>
				</DropdownMenu.Root>
			</nav>

			<div class="ml-auto flex items-stretch xl:ml-0">
				<button class={cell} aria-label="Search" type="button" onclick={() => (searchOpen = true)}><Search class="size-4" /><kbd class="hidden sm:inline-block ml-1.5 border px-1 text-[10px] leading-4 text-muted-foreground">⌘K</kbd></button>
				<DropdownMenu.Root>
					<DropdownMenu.Trigger class={cell} aria-label="Theme">
						<Palette class="size-4" />
					</DropdownMenu.Trigger>
					<DropdownMenu.Content align="end" class="w-44">
						<DropdownMenu.Label class="text-[10px] tracking-[0.14em] uppercase">Mode</DropdownMenu.Label>
						{#each modes as [m, Icon]}
							<DropdownMenu.CheckboxItem checked={userPrefersMode.current === m} onSelect={() => setMode(m)}>
								<Icon class="size-3.5" />{m}
							</DropdownMenu.CheckboxItem>
						{/each}
						<DropdownMenu.Separator />
						<DropdownMenu.Label class="text-[10px] tracking-[0.14em] uppercase">Scheme</DropdownMenu.Label>
						{#each schemes as s}
							<DropdownMenu.CheckboxItem checked={theme.scheme === s} onSelect={() => setScheme(s)}>
								{s}
							</DropdownMenu.CheckboxItem>
						{/each}
					</DropdownMenu.Content>
				</DropdownMenu.Root>
				<a href="/password" class={cell} aria-label="Account"><Settings class="size-4" /></a>
				<button onclick={logout} aria-label="Log out" class={cell}><LogOut class="size-4" /></button>
				<button
					class="{cell} xl:hidden"
					aria-label="Menu"
					aria-expanded={open}
					aria-controls="mobile-nav"
					onclick={() => (open = !open)}
				>
					{#if open}<X class="size-4" />{:else}<Menu class="size-4" />{/if}
				</button>
				<DropdownMenu.Root>
					<DropdownMenu.Trigger
						class="flex h-full items-center gap-1 bg-primary px-3 text-[11px] sm:px-4 font-medium tracking-[0.14em] text-primary-foreground uppercase hover:opacity-90"
					>
						<Plus class="size-3.5" /><span class="max-sm:sr-only">Add</span>
					</DropdownMenu.Trigger>
					<DropdownMenu.Content align="end" class="w-44">
						{#each [['/sites', 'Site'], ['/databases', 'Database'], ['/certificates', 'Certificate']] as [href, label]}
							<DropdownMenu.Item onSelect={() => goto(href)}>{label}</DropdownMenu.Item>
						{/each}
					</DropdownMenu.Content>
				</DropdownMenu.Root>
			</div>
		</div>
		{#if open}
			<nav id="mobile-nav" aria-label="Main" transition:slide={{ duration: 160 }} class="grid grid-cols-1 sm:grid-cols-2 border-t bg-card xl:hidden">
				{#each nav as item}
					<a
						href={item.href}
						onclick={() => (open = false)}
						aria-current={active(item.href) ? 'page' : undefined}
						class="flex min-h-11 items-center border-b px-4 py-3 text-[11px] font-medium tracking-[0.14em] uppercase transition-colors duration-150 sm:odd:border-r aria-[current=page]:bg-foreground aria-[current=page]:text-background not-aria-[current=page]:text-muted-foreground not-aria-[current=page]:hover:bg-accent not-aria-[current=page]:hover:text-foreground"
					>
						{item.label}
					</a>
				{/each}
			</nav>
		{/if}
	</header>
	<CommandPalette bind:open={searchOpen} />
	<main class="mx-auto w-full max-w-[1920px] px-3 py-4 sm:px-4 sm:py-5 lg:px-6 2xl:px-8 2xl:py-6">
		{#key page.url.pathname}
			<div class="animate-meow-enter">{@render children()}</div>
		{/key}
	</main>
{:else}
	{@render children()}
{/if}
<Toaster />
