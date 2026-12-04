<script lang="ts">
	import './layout.css';
	import { ModeWatcher, userPrefersMode, setMode } from 'mode-watcher';
	import { page } from '$app/state';
	import { goto, invalidateAll } from '$app/navigation';
	import { Menu, X, Sun, Moon, Monitor, LogOut, Palette, Search, Settings, Plus, ChevronDown } from '@lucide/svelte';
	import * as DropdownMenu from '#lib/components/ui/dropdown-menu/index.js';
	import CommandPalette from '#lib/components/CommandPalette.svelte';
	import { api } from '#lib/api.js';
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
		await api('POST', 'auth/logout');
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
	<title>meow-lemp</title>
</svelte:head>
<ModeWatcher />

{#if data.user}
	{@const cell =
		'flex h-full items-center justify-center border-l px-3 text-muted-foreground hover:bg-accent hover:text-foreground'}
	<header class="border-b bg-card">
		<div class="mx-auto flex h-12 max-w-7xl items-stretch border-x">
			<a href="/" class="flex shrink-0 items-center gap-2 px-4 text-xs font-semibold tracking-[0.2em] whitespace-nowrap uppercase">
				<span class="size-3 bg-primary" aria-hidden="true"></span>meow-lemp
			</a>

			<nav aria-label="Main" class="hidden min-w-0 flex-1 items-stretch border-l xl:flex">
				{#each primaryNav as item}
					<a
						href={item.href}
						aria-current={active(item.href) ? 'page' : undefined}
						class="flex items-center border-r px-3 text-[11px] font-medium tracking-[0.14em] whitespace-nowrap uppercase aria-[current=page]:bg-foreground aria-[current=page]:text-background not-aria-[current=page]:text-muted-foreground not-aria-[current=page]:hover:bg-accent not-aria-[current=page]:hover:text-foreground"
					>
						{item.label}
					</a>
				{/each}
				<!-- Rarely used pages share one cell; it takes the active style when one of them is open. -->
				<DropdownMenu.Root>
					<DropdownMenu.Trigger
						aria-current={moreNav.some((i) => active(i.href)) ? 'page' : undefined}
						class="flex items-center gap-1 border-r px-3 text-[11px] font-medium tracking-[0.14em] whitespace-nowrap uppercase aria-[current=page]:bg-foreground aria-[current=page]:text-background not-aria-[current=page]:text-muted-foreground not-aria-[current=page]:hover:bg-accent not-aria-[current=page]:hover:text-foreground"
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
				<button class={cell} aria-label="Search" type="button" onclick={() => (searchOpen = true)}><Search class="size-4" /></button>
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
			<nav id="mobile-nav" aria-label="Main" class="grid border-t xl:hidden">
				{#each nav as item}
					<a
						href={item.href}
						onclick={() => (open = false)}
						aria-current={active(item.href) ? 'page' : undefined}
						class="border-b px-4 py-3 text-[11px] font-medium tracking-[0.14em] uppercase last:border-b-0 aria-[current=page]:bg-foreground aria-[current=page]:text-background not-aria-[current=page]:text-muted-foreground"
					>
						{item.label}
					</a>
				{/each}
			</nav>
		{/if}
	</header>
	<CommandPalette bind:open={searchOpen} />
	<main class="mx-auto max-w-7xl p-4">{@render children()}</main>
{:else}
	{@render children()}
{/if}
