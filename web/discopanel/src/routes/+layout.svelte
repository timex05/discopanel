<script lang="ts">
	import { messages, locale } from '$lib/i18n';
	import '../app.css';
	import { ModeWatcher, toggleMode, mode } from 'mode-watcher';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { resolve as resolvePath } from '$app/paths';
	import {
		SidebarProvider,
		SidebarInset,
		Sidebar,
		SidebarContent,
		SidebarGroup,
		SidebarGroupLabel,
		SidebarGroupContent,
		SidebarMenu,
		SidebarMenuItem,
		SidebarMenuButton,
		SidebarHeader,
		SidebarFooter,
		SidebarTrigger
	} from '$lib/components/ui/sidebar';
	import { Button } from '$lib/components/ui/button';
	import { Avatar, AvatarFallback } from '$lib/components/ui/avatar';
	import {
		DropdownMenu,
		DropdownMenuContent,
		DropdownMenuItem,
		DropdownMenuLabel,
		DropdownMenuSeparator,
		DropdownMenuTrigger
	} from '$lib/components/ui/dropdown-menu';
	import { get } from 'svelte/store';
	import { serversStore, activitySortedServers } from '$lib/stores/servers';
	import { systemModules } from '$lib/stores/system-modules.svelte';
	import { watchModpackUpdates } from '$lib/stores/modpack-updates.svelte';
	import { runPageRefreshers } from '$lib/stores/refresh';
	import { authStore, currentUser, canAccessSettings, authEnabled } from '$lib/stores/auth';
	import { onMount } from 'svelte';
	import {
		CommandPalette,
		StatusDot,
		ServerAvatar,
		DiscoLogo,
		StatusBar,
		PwaInstallPrompt
	} from '$lib/components/app';
	import { networkStore } from '$lib/stores/network';
	import { isStandalonePwa } from '$lib/pwa';
	import {
		House,
		Server,
		Settings,
		Package,
		User as UserIcon,
		LogOut,
		LogIn,
		FileText,
		Sun,
		Moon,
		Puzzle,
		Search,
		ChevronRight,
		RefreshCcw,
		Info,
		WifiOff
	} from '@lucide/svelte';
	import type { User } from '$lib/proto/discopanel/v1/storage_pb';
	import type { GetVersionStatusResponse } from '$lib/proto/discopanel/v1/support_pb';
	import { rpcClient, silentCallOptions } from '$lib/api/rpc-client';
	import * as Tooltip from '$lib/components/ui/tooltip/index.js';

	let { children } = $props();
	let versionStatus = $state<GetVersionStatusResponse | null>(null);

	let servers = $derived($activitySortedServers);
	let user = $derived($currentUser);
	let showSettingsNav = $derived($canAccessSettings);
	let loading = $state(true);
	let isAuthEnabled = $derived($authEnabled);
	let paletteOpen = $state(false);
	let refreshing = $state(false);

	// Keep spinner visible briefly so refresh feels responsive
	async function refresh() {
		if (refreshing) return;
		refreshing = true;
		const spin = new Promise((r) => setTimeout(r, 600));
		try {
			systemModules.refresh();
			await Promise.all([serversStore.fetchServers(true, true), runPageRefreshers(), spin]);
		} catch (error) {
			// RPC interceptor already notifies errors
			console.error('Refresh failed:', error);
		} finally {
			refreshing = false;
		}
	}

	let systemRunning = $derived(systemModules.running);
	let systemTitle = $derived(
		messages.systemModulesRunning(systemRunning.map((m) => m.name).join(', '))
	);

	let currentServerName = $derived.by(() => {
		const match = page.url.pathname.match(/^\/servers\/([^/]+)/);
		if (!match || match[1] === 'new') return null;
		return servers.find((s) => s.id === match[1])?.name ?? null;
	});

	type SectionUrl =
		| '/'
		| '/servers'
		| '/modpacks'
		| '/modules'
		| '/settings'
		| '/profile'
		| '/docs/api';

	let crumb: { section: string; detail: string | null; sectionUrl: SectionUrl } = $derived.by(
		() => {
			const path = page.url.pathname;
			if (path === '/') return { section: messages.home, detail: null, sectionUrl: '/' };
			if (path === '/servers')
				return { section: messages.servers, detail: null, sectionUrl: '/servers' };
			if (path === '/servers/new')
				return { section: messages.servers, detail: messages.newServer, sectionUrl: '/servers' };
			if (path.startsWith('/servers/'))
				return { section: messages.servers, detail: currentServerName, sectionUrl: '/servers' };
			if (path.startsWith('/modpacks'))
				return { section: messages.modpacks, detail: null, sectionUrl: '/modpacks' };
			if (path.startsWith('/modules'))
				return { section: messages.modules, detail: null, sectionUrl: '/modules' };
			if (path.startsWith('/settings'))
				return { section: messages.settings, detail: null, sectionUrl: '/settings' };
			if (path.startsWith('/profile'))
				return { section: messages.profile, detail: null, sectionUrl: '/profile' };
			if (path.startsWith('/docs/api'))
				return { section: messages.apiReference, detail: null, sectionUrl: '/docs/api' };
			return { section: messages.discoPanel, detail: null, sectionUrl: '/' };
		}
	);

	function getUserInitials(u: User) {
		if (!u) return '';
		return u.username.slice(0, 2).toUpperCase();
	}

	function getDisplayRole(u: User): string {
		if (!u?.roles?.length) return messages.noRoles;
		return u.roles[0];
	}

	async function handleLogout() {
		await authStore.logout();
	}

	let statusPollingInterval: ReturnType<typeof setInterval> | null = null;

	async function bootstrap() {
		try {
			const authStatus = await authStore.checkAuthStatus();
			loading = false;
			if (authStatus.enabled) {
				if (authStatus.firstUserSetup) {
					goto(resolvePath('/login'));
					return;
				}
				// Session already validated inside checkAuthStatus
				const state = get(authStore);
				if (!state.isAuthenticated && !state.anonymousAccessEnabled) {
					goto(resolvePath('/login'));
					return;
				}
			} else if (!authStatus.open) {
				goto(resolvePath('/login'));
				return;
			}
		} catch (err) {
			loading = false;
			console.debug(`DiscoPanel auth bootstrap error: ${err}`);
		}
	}

	function stopPolling() {
		if (statusPollingInterval) {
			clearInterval(statusPollingInterval);
			statusPollingInterval = null;
		}
	}

	let sessionKey = $derived.by(() => {
		if (loading) return null;
		if (page.url.pathname === '/login') return null;
		const auth = $authStore;
		const enabled = auth.localAuthEnabled || auth.oidcEnabled;
		if (enabled && !auth.isAuthenticated && !auth.anonymousAccessEnabled) return null;
		return auth.token ?? 'anon';
	});

	let activeSessionKey: string | null = null;

	$effect(() => {
		const key = sessionKey;
		if (key === activeSessionKey) return;
		activeSessionKey = key;
		stopPolling();
		if (key === null) return;
		// Fetch full stats once to populate sidebar statuses
		serversStore.fetchServers(false, true).catch((err) => {
			console.error('Failed to fetch initial servers:', err);
		});
		statusPollingInterval = setInterval(() => {
			serversStore.fetchServers(true);
		}, 10000);
	});

	$effect(() => {
		if (sessionKey === null) return;
		rpcClient.support
			.getVersionStatus({}, silentCallOptions)
			.then((res) => (versionStatus = res))
			.catch(() => (versionStatus = null));
	});

	// Watch for modpack updates while signed in
	$effect(() => {
		if (sessionKey === null) return;
		return watchModpackUpdates();
	});

	// Poll system modules only for settings-capable users
	$effect(() => {
		if (sessionKey === null || !showSettingsNav) {
			systemModules.stop();
			return;
		}
		systemModules.start();
		return () => systemModules.stop();
	});

	onMount(() => {
		document.documentElement.lang = locale;
		if (isStandalonePwa()) networkStore.init();
		bootstrap();
		return () => stopPolling();
	});

	// Track PWA standalone display mode changes
	let isStandalone = $state(false);

	onMount(() => {
		const mq = window.matchMedia('(display-mode: standalone)');
		const sync = () => (isStandalone = isStandalonePwa());
		sync();
		mq.addEventListener('change', sync);
		return () => mq.removeEventListener('change', sync);
	});

	// Matches app.css background colors for theme meta tags
	const THEME_COLORS = { light: '#dbdbd6', dark: '#0b0b12' } as const;

	$effect(() => {
		const isLight = mode.current === 'light';
		const color = isLight ? THEME_COLORS.light : THEME_COLORS.dark;
		document.documentElement.style.colorScheme = isLight ? 'light' : 'dark';
		document
			.querySelector<HTMLMetaElement>('meta[name="theme-color"]')
			?.setAttribute('content', color);
		document
			.querySelector<HTMLMetaElement>('meta[name="apple-mobile-web-app-status-bar-style"]')
			?.setAttribute('content', isLight ? 'default' : 'black-translucent');
	});
</script>

<svelte:head>
	<title>{messages.discoPanel}</title>
</svelte:head>

<ModeWatcher />
<StatusBar />
<PwaInstallPrompt />

{#if page.url.pathname === '/login'}
	{@render children?.()}
{:else if loading}
	<div class="flex min-h-screen items-center justify-center">
		<div class="h-8 w-8 animate-spin rounded-full border-b-2 border-primary"></div>
	</div>
{:else}
	<CommandPalette bind:open={paletteOpen} />
	<SidebarProvider>
		<Sidebar collapsible="icon">
			<SidebarHeader>
				<a
					href={resolvePath('/')}
					class="flex items-center gap-2 rounded-md px-2 py-1.5 transition-colors group-data-[collapsible=icon]:justify-center group-data-[collapsible=icon]:px-1 hover:bg-sidebar-accent"
				>
					<DiscoLogo class="size-6" />
					<span
						class="truncate font-mono text-base font-bold tracking-tight group-data-[collapsible=icon]:hidden"
						>{messages.disco}<span class="text-[#55aa55]">{messages.panel}</span></span
					>
				</a>
			</SidebarHeader>

			<SidebarContent>
				<SidebarGroup>
					<SidebarGroupContent>
						<SidebarMenu>
							<SidebarMenuItem>
								<SidebarMenuButton
									isActive={page.url.pathname === '/'}
									tooltipContent={messages.home}
								>
									{#snippet child({ props })}
										<a href={resolvePath('/')} {...props}>
											<House class="size-4" />
											<span class="group-data-[collapsible=icon]:hidden">{messages.home}</span>
										</a>
									{/snippet}
								</SidebarMenuButton>
							</SidebarMenuItem>
							<SidebarMenuItem>
								<SidebarMenuButton
									isActive={page.url.pathname.startsWith('/servers')}
									tooltipContent={messages.servers}
								>
									{#snippet child({ props })}
										<a href={resolvePath('/servers')} {...props}>
											<Server class="size-4" />
											<span class="group-data-[collapsible=icon]:hidden">{messages.servers}</span>
										</a>
									{/snippet}
								</SidebarMenuButton>
							</SidebarMenuItem>
							<SidebarMenuItem>
								<SidebarMenuButton
									isActive={page.url.pathname.startsWith('/modpacks')}
									tooltipContent={messages.modpacks}
								>
									{#snippet child({ props })}
										<a href={resolvePath('/modpacks')} {...props}>
											<Package class="size-4" />
											<span class="group-data-[collapsible=icon]:hidden">{messages.modpacks}</span>
										</a>
									{/snippet}
								</SidebarMenuButton>
							</SidebarMenuItem>
							{#if showSettingsNav}
								<SidebarMenuItem>
									<SidebarMenuButton
										isActive={page.url.pathname.startsWith('/modules')}
										tooltipContent={messages.modules}
									>
										{#snippet child({ props })}
											<a href={resolvePath('/modules')} {...props}>
												<Puzzle class="size-4" />
												<span class="group-data-[collapsible=icon]:hidden">{messages.modules}</span>
												{#if systemRunning.length > 0}
													<span
														class="ml-auto flex items-center gap-1.5 group-data-[collapsible=icon]:hidden"
														title={systemTitle}
													>
														<span class="tabular text-xs text-muted-foreground"
															>{systemRunning.length}</span
														>
														<span class="glow-ok size-2 rounded-full bg-status-ok"></span>
													</span>
												{/if}
											</a>
										{/snippet}
									</SidebarMenuButton>
								</SidebarMenuItem>
								<SidebarMenuItem>
									<SidebarMenuButton
										isActive={page.url.pathname === '/settings'}
										tooltipContent={messages.settings}
									>
										{#snippet child({ props })}
											<a href={resolvePath('/settings')} {...props}>
												<Settings class="size-4" />
												<span class="group-data-[collapsible=icon]:hidden">{messages.settings}</span
												>
											</a>
										{/snippet}
									</SidebarMenuButton>
								</SidebarMenuItem>
							{/if}
						</SidebarMenu>
					</SidebarGroupContent>
				</SidebarGroup>

				{#if servers.length > 0}
					<SidebarGroup>
						<SidebarGroupLabel class="group-data-[collapsible=icon]:hidden">
							{messages.yourServers}
						</SidebarGroupLabel>
						<SidebarGroupContent>
							<SidebarMenu>
								{#each servers as server (server.id)}
									<SidebarMenuItem>
										<SidebarMenuButton
											isActive={page.url.pathname === `/servers/${server.id}`}
											tooltipContent={server.name}
											class="group-data-[collapsible=icon]:justify-center group-data-[collapsible=icon]:p-1!"
										>
											{#snippet child({ props })}
												<a href={resolvePath(`/servers/${server.id}`)} {...props}>
													<ServerAvatar
														name={server.name}
														favicon={server.favicon}
														size="sm"
														class="size-6 group-data-[collapsible=icon]:size-6"
													/>
													<span class="truncate group-data-[collapsible=icon]:hidden"
														>{server.name}</span
													>
													<StatusDot
														status={server.status}
														class="ml-auto group-data-[collapsible=icon]:hidden"
													/>
												</a>
											{/snippet}
										</SidebarMenuButton>
									</SidebarMenuItem>
								{/each}
							</SidebarMenu>
						</SidebarGroupContent>
					</SidebarGroup>
				{/if}
			</SidebarContent>

			<SidebarFooter class="gap-1 border-t border-sidebar-border">
				{#if isAuthEnabled && user}
					<DropdownMenu>
						<DropdownMenuTrigger class="w-full">
							{#snippet child({ props })}
								<Button
									{...props}
									variant="ghost"
									class="h-auto w-full justify-start px-2 py-1.5 group-data-[collapsible=icon]:justify-center group-data-[collapsible=icon]:px-0"
								>
									<Avatar class="size-7">
										<AvatarFallback class="text-xs">{getUserInitials(user)}</AvatarFallback>
									</Avatar>
									<div class="ml-1 min-w-0 flex-1 text-left group-data-[collapsible=icon]:hidden">
										<p class="truncate text-sm leading-tight font-medium">{user.username}</p>
										<p class="truncate text-xs leading-tight text-muted-foreground capitalize">
											{getDisplayRole(user)}
										</p>
									</div>
								</Button>
							{/snippet}
						</DropdownMenuTrigger>
						<DropdownMenuContent class="w-56" align="start" side="top">
							<DropdownMenuLabel>
								<div class="flex flex-col space-y-1">
									<p class="text-sm leading-none font-medium">{user.username}</p>
									{#if user.email}
										<p class="text-xs leading-none text-muted-foreground">{user.email}</p>
									{/if}
									<p class="text-xs leading-none text-muted-foreground capitalize">
										{user.roles?.length ? user.roles.join(', ') : messages.noRoles}
									</p>
								</div>
							</DropdownMenuLabel>
							<DropdownMenuSeparator />
							<DropdownMenuItem onclick={() => goto(resolvePath('/profile'))}>
								<UserIcon class="mr-2 size-4" />
								<span>{messages.profile}</span>
							</DropdownMenuItem>
							<DropdownMenuItem onclick={() => goto(resolvePath('/docs/api'))}>
								<FileText class="mr-2 size-4" />
								<span>{messages.apiReference}</span>
							</DropdownMenuItem>
							<DropdownMenuSeparator />
							<DropdownMenuItem onclick={handleLogout}>
								<LogOut class="mr-2 size-4" />
								<span>{messages.logOut}</span>
							</DropdownMenuItem>
						</DropdownMenuContent>
					</DropdownMenu>
				{:else if isAuthEnabled && $authStore.anonymousAccessEnabled && !user}
					<Button
						variant="ghost"
						class="w-full justify-start px-2"
						onclick={() => goto(resolvePath('/login'))}
					>
						<LogIn class="size-4" />
						<span class="group-data-[collapsible=icon]:hidden">{messages.logIn}</span>
					</Button>
				{:else}
					<Button
						variant="ghost"
						class="w-full justify-start px-2 group-data-[collapsible=icon]:hidden"
						onclick={() => goto(resolvePath('/docs/api'))}
					>
						<FileText class="size-4" />
						<span>{messages.apiReference}</span>
					</Button>
				{/if}
				{#if versionStatus?.hubNotice}
					<div
						class="flex items-start gap-2 rounded-md border border-primary/25 bg-primary/10 px-2 py-1.5 text-[11px] leading-snug text-foreground group-data-[collapsible=icon]:hidden"
						role="status"
					>
						<Info class="mt-px size-3.5 shrink-0 text-primary" />
						<span class="min-w-0 wrap-break-word">{versionStatus.hubNotice}</span>
					</div>
					<Tooltip.Root>
						<Tooltip.Trigger
							class="hidden size-7 items-center justify-center text-primary group-data-[collapsible=icon]:flex"
						>
							<Info class="size-4" />
						</Tooltip.Trigger>
						<Tooltip.Content class="max-w-64">{versionStatus.hubNotice}</Tooltip.Content>
					</Tooltip.Root>
				{/if}
				<div class="flex items-center gap-1 group-data-[collapsible=icon]:flex-col">
					<span
						class="flex min-w-0 flex-1 items-center gap-1.5 pl-2 text-xs text-muted-foreground group-data-[collapsible=icon]:hidden"
					>
						<span class="truncate">{__APP_VERSION__}</span>
						{#if versionStatus?.updateAvailable}
							<Tooltip.Root>
								<Tooltip.Trigger>
									<!-- eslint-disable svelte/no-navigation-without-resolve -- external release URL -->
									<a
										href={versionStatus.releaseUrl ||
											'https://github.com/discohaus/discopanel/releases'}
										target="_blank"
										rel="noopener noreferrer"
										class="inline-flex shrink-0 items-center gap-1 rounded-full border border-status-warn/25 bg-status-warn/10 px-1.5 py-px text-[10px] font-medium text-status-warn hover:bg-status-warn/20"
									>
										<span class="size-1.5 animate-pulse rounded-full bg-status-warn"></span>
										{versionStatus.latestVersion}
									</a>
								</Tooltip.Trigger>
								<Tooltip.Content>
									{messages.updateAvailableRunning({
										latestVersion: versionStatus.latestVersion,
										currentVersion: versionStatus.currentVersion
									})}
								</Tooltip.Content>
							</Tooltip.Root>
						{/if}
					</span>
					{#if versionStatus?.updateAvailable}
						<!-- eslint-disable svelte/no-navigation-without-resolve -- external release URL -->
						<a
							href={versionStatus.releaseUrl || 'https://github.com/discohaus/discopanel/releases'}
							target="_blank"
							rel="noopener noreferrer"
							class="hidden size-7 items-center justify-center group-data-[collapsible=icon]:flex"
							title={messages.updateAvailableWithLatestVersion(versionStatus.latestVersion)}
						>
							<span class="size-2 animate-pulse rounded-full bg-status-warn"></span>
						</a>
					{/if}
					<Button
						variant="ghost"
						size="icon"
						class="size-7 text-muted-foreground"
						onclick={toggleMode}
						title={messages.toggleTheme}
					>
						{#if mode.current === 'light'}
							<Moon class="size-4" />
						{:else}
							<Sun class="size-4" />
						{/if}
					</Button>
				</div>
			</SidebarFooter>
		</Sidebar>

		<SidebarInset
			class="flex h-[calc(100svh-1.75rem-env(safe-area-inset-bottom,0px))] flex-col overflow-hidden"
		>
			<div class="page-ambient pointer-events-none absolute inset-0" aria-hidden="true"></div>
			<header
				class="relative flex shrink-0 flex-col border-b bg-background/80 pt-[env(safe-area-inset-top,0px)] backdrop-blur-sm"
			>
				{#if isStandalone}
					<div class="flex h-11 items-center gap-2 border-b px-3">
						<a
							href={resolvePath('/')}
							class="flex items-center gap-2 transition-opacity hover:opacity-80"
						>
							<DiscoLogo class="size-5" />
							<span class="font-mono text-base font-bold tracking-tight"
								>{messages.disco}<span class="text-[#55aa55]">{messages.panel}</span></span
							>
						</a>
					</div>
				{/if}
				<div class="flex h-13 shrink-0 items-center gap-2 px-3 sm:px-4">
					<SidebarTrigger
						class="-ml-1 flex size-8 shrink-0 items-center justify-center sm:size-7"
					/>
					<div
						class="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden text-sm sm:flex-initial"
					>
						<a
							class="flex min-w-0 items-center transition-opacity hover:opacity-80"
							href={resolvePath(crumb.sectionUrl)}
						>
							<span
								class={crumb.detail ? 'truncate text-muted-foreground' : 'truncate font-medium'}
							>
								{crumb.section}
							</span>
						</a>
						{#if crumb.detail}
							<ChevronRight class="size-3.5 shrink-0 text-muted-foreground/60" />
							<span class="truncate font-medium">{crumb.detail}</span>
						{/if}
					</div>
					<div class="ml-auto flex items-center gap-1.5 sm:gap-2">
						<Button
							variant="outline"
							size="icon"
							class="size-8 shrink-0 text-muted-foreground sm:hidden"
							onclick={() => (paletteOpen = true)}
							title={messages.search}
						>
							<Search class="size-3.5" />
						</Button>

						<Button
							variant="outline"
							size="sm"
							class="hidden h-8 w-44 items-center justify-start gap-2 px-2.5 text-muted-foreground sm:inline-flex md:w-60 lg:w-72"
							onclick={() => (paletteOpen = true)}
						>
							<Search class="size-3.5 shrink-0" />
							<span class="truncate">{messages.search}</span>
							<kbd
								class="pointer-events-none ml-auto hidden rounded border bg-muted px-1.5 font-mono text-[10px] font-medium lg:inline-block"
							>
								{messages.k}
							</kbd>
						</Button>

						<Button
							variant="ghost"
							size="icon"
							class="size-8 shrink-0 text-muted-foreground"
							onclick={refresh}
							disabled={refreshing}
							title={messages.refresh}
						>
							<RefreshCcw class="size-4 {refreshing ? 'animate-spin' : ''}" />
						</Button>
					</div>
				</div>
			</header>
			<main class="relative flex min-h-0 flex-1 flex-col overflow-y-auto">
				{@render children?.()}
			</main>
		</SidebarInset>
	</SidebarProvider>
{/if}

{#if isStandalone && !$networkStore.online}
	<div
		class="fixed inset-0 z-50 flex flex-col items-center justify-center bg-background/85 p-6 text-center backdrop-blur-md select-none"
		role="alert"
		aria-live="assertive"
	>
		<div
			class="relative mb-4 flex size-16 items-center justify-center rounded-2xl border border-destructive/30 bg-destructive/10 text-destructive shadow-lg"
		>
			<WifiOff class="size-8 animate-pulse" />
		</div>
		<h2 class="text-xl font-bold tracking-tight text-foreground sm:text-2xl">
			{messages.noServerConnection}
		</h2>
		<p class="mt-2 max-w-sm text-sm text-muted-foreground">
			{messages.connectionToTheDiscoPanelServerWasLostPlease}
		</p>
		<div class="mt-6 flex flex-col gap-2 sm:flex-row">
			<Button
				variant="default"
				size="default"
				class="gap-2 shadow-sm"
				disabled={$networkStore.checking}
				onclick={() => networkStore.checkConnection()}
			>
				<RefreshCcw class="size-4 {$networkStore.checking ? 'animate-spin' : ''}" />
				<span>{$networkStore.checking ? messages.checkingConnection : messages.tryAgain}</span>
			</Button>
		</div>
	</div>
{/if}
