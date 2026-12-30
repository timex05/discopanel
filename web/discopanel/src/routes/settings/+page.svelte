<script lang="ts">
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import DefaultProperties from '$lib/components/default-properties.svelte';
	import { PageHeader, EmptyState, TabRail } from '$lib/components/app';
	import { Button } from '$lib/components/ui/button';
	import { Skeleton } from '$lib/components/ui/skeleton';
	import { registerRefresh } from '$lib/stores/refresh';
	import { notify } from '$lib/stores/activity.svelte';
	import { Loader2, Settings } from '@lucide/svelte';
	import type { PropertyCategory } from '$lib/proto/discopanel/v1/properties_pb';
	import { rpcClient } from '$lib/api/rpc-client';
	import { globalSettingsCache } from '$lib/cache/panel-data';
	import { createLazyComponent } from '$lib/cache/resource-cache';
	import {
		authStore,
		canReadSettings,
		canReadUsers,
		canReadRoles,
		authEnabled
	} from '$lib/stores/auth';

	const lazyNetwork = createLazyComponent(
		() => import('$lib/components/network/network-topology.svelte')
	);
	const lazyAuth = createLazyComponent(() => import('$lib/components/auth-settings.svelte'));
	const lazyLogs = createLazyComponent(() => import('$lib/components/logs-settings.svelte'));
	const lazySupport = createLazyComponent(() => import('$lib/components/support-settings.svelte'));
	const lazyUsers = createLazyComponent(() => import('$lib/components/user-settings.svelte'));
	const lazyRoles = createLazyComponent(() => import('$lib/components/role-settings.svelte'));

	const TABS = [
		{
			key: 'server-defaults',
			label: 'Server defaults',
			desc: 'Default properties applied to newly created servers'
		},
		{
			key: 'network',
			label: 'Network',
			desc: 'Live map of listeners, routes, and everything they reach'
		},
		{ key: 'auth', label: 'Auth', desc: 'Login methods, registration, and single sign-on' },
		{ key: 'logs', label: 'Logs', desc: 'Live DiscoPanel application logs' },
		{
			key: 'support',
			label: 'Support',
			desc: 'Support bundles and diagnostics for troubleshooting'
		},
		{ key: 'users', label: 'Users', desc: 'Accounts, roles, and registration invites' },
		{ key: 'roles', label: 'Roles', desc: 'Permission sets assignable to users' }
	] as const;

	const initialGlobal = globalSettingsCache.peek() ?? [];
	let globalConfig = $state<PropertyCategory[]>(initialGlobal);
	let loading = $state(initialGlobal.length === 0);
	let saving = $state(false);
	let tabPane = $state<HTMLDivElement | null>(null);
	let tabChunkTick = $state(0);
	let tabLoadError = $state<string | null>(null);
	const NetworkTab = $derived.by(() => {
		void tabChunkTick;
		return lazyNetwork.get();
	});
	const LogsTab = $derived.by(() => {
		void tabChunkTick;
		return lazyLogs.get();
	});
	const AuthTab = $derived.by(() => {
		void tabChunkTick;
		return lazyAuth.get();
	});
	const SupportTab = $derived.by(() => {
		void tabChunkTick;
		return lazySupport.get();
	});
	const UsersTab = $derived.by(() => {
		void tabChunkTick;
		return lazyUsers.get();
	});
	const RolesTab = $derived.by(() => {
		void tabChunkTick;
		return lazyRoles.get();
	});

	function preloadTab(key: string) {
		switch (key) {
			case 'network':
				lazyNetwork.preload();
				break;
			case 'auth':
				lazyAuth.preload();
				break;
			case 'logs':
				lazyLogs.preload();
				break;
			case 'support':
				lazySupport.preload();
				break;
			case 'users':
				lazyUsers.preload();
				break;
			case 'roles':
				lazyRoles.preload();
				break;
		}
	}

	function loadActiveTabChunk(tab: string) {
		let pending: Promise<unknown> | null = null;
		switch (tab) {
			case 'network':
				if (!lazyNetwork.get()) pending = lazyNetwork.load();
				break;
			case 'auth':
				if (!lazyAuth.get()) pending = lazyAuth.load();
				break;
			case 'logs':
				if (!lazyLogs.get()) pending = lazyLogs.load();
				break;
			case 'support':
				if (!lazySupport.get()) pending = lazySupport.load();
				break;
			case 'users':
				if (!lazyUsers.get()) pending = lazyUsers.load();
				break;
			case 'roles':
				if (!lazyRoles.get()) pending = lazyRoles.load();
				break;
		}
		if (!pending) {
			tabLoadError = null;
			return;
		}
		tabLoadError = null;
		pending
			.then(() => {
				tabChunkTick++;
			})
			.catch(() => {
				if (activeTab === tab) {
					tabLoadError = 'Failed to load this tab. Try reloading the page.';
				}
			});
	}

	let showSettings = $derived($canReadSettings);
	let showUsers = $derived($canReadUsers && $authEnabled);
	let showRoles = $derived($canReadRoles && $authEnabled);

	let visibleTabs = $derived(
		TABS.filter((t) => {
			if (t.key === 'users') return showUsers;
			if (t.key === 'roles') return showRoles;
			return showSettings;
		})
	);

	let defaultTab = $derived(
		showSettings ? 'server-defaults' : showUsers ? 'users' : showRoles ? 'roles' : ''
	);

	let activeTab = $derived.by(() => {
		// Redirect legacy routing tab query to network
		const raw = page.url.searchParams.get('tab');
		const requested = raw === 'routing' ? 'network' : raw;
		if (requested && visibleTabs.some((t) => t.key === requested)) return requested;
		return defaultTab;
	});

	// Reset tab scroll position and ensure lazy tab chunk is loaded on tab switch
	$effect(() => {
		loadActiveTabChunk(activeTab);
		tabPane?.scrollTo({ top: 0 });
	});

	function setTab(tab: string | undefined) {
		if (!tab || tab === activeTab) return;
		const base = resolve('/settings');
		const target = tab === defaultTab ? base : `${base}?tab=${tab}`;
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- base is resolved, only query varies
		goto(target, { noScroll: true, keepFocus: true });
	}

	async function loadGlobalSettings(silent = false) {
		if (!silent && globalConfig.length === 0) loading = true;
		try {
			globalConfig = await globalSettingsCache.load(silent);
		} catch (error) {
			notify.error('Failed to load global settings');
			console.error(error);
		} finally {
			loading = false;
		}
	}

	async function saveGlobalSettings(updates: Record<string, string>) {
		saving = true;
		try {
			const response = await rpcClient.properties.updateGlobalSettings({
				updates
			});

			globalConfig = response.categories;
			globalSettingsCache.prime(response.categories);
			notify.success('Global settings saved successfully');
		} catch (error) {
			notify.error('Failed to save global settings');
			console.error(error);
		} finally {
			saving = false;
		}
	}

	// Fetch global settings once permissions load
	let fetchedGlobal = false;
	$effect(() => {
		if (showSettings && !fetchedGlobal) {
			fetchedGlobal = true;
			loadGlobalSettings();
		}
	});

	$effect(() => {
		if (activeTab !== 'server-defaults' || !showSettings) return;
		return registerRefresh(() => loadGlobalSettings(true));
	});
</script>

<svelte:head>
	<title>Settings · DiscoPanel</title>
</svelte:head>

<div class="flex min-h-0 flex-1 flex-col">
	<TabRail tabs={visibleTabs} value={activeTab} onValueChange={setTab} onTabHover={preloadTab}>
		{#snippet header()}
			<PageHeader
				title="Settings"
				description={visibleTabs.find((t) => t.key === activeTab)?.desc ??
					'Configure DiscoPanel and default server settings'}
				class="pt-5 pb-4"
			/>
		{/snippet}
	</TabRail>

	{#if tabLoadError}
		<div class="flex h-64 flex-col items-center justify-center gap-3 text-sm text-muted-foreground">
			<p>{tabLoadError}</p>
			<Button size="sm" variant="outline" onclick={() => loadActiveTabChunk(activeTab)}>
				Retry
			</Button>
		</div>
	{:else if showSettings && activeTab === 'network'}
		{#if NetworkTab}
			<NetworkTab />
		{:else}
			<div class="flex h-64 items-center justify-center">
				<Loader2 class="size-6 animate-spin text-muted-foreground" />
			</div>
		{/if}
	{:else if showSettings && (activeTab === 'server-defaults' || activeTab === 'logs')}
		<div class="mx-auto flex min-h-0 w-full max-w-6xl flex-1 flex-col p-4 sm:p-6 2xl:max-w-7xl">
			{#if activeTab === 'server-defaults'}
				{#if loading}
					<div class="space-y-3">
						<Skeleton class="h-10 rounded-lg" />
						<Skeleton class="h-72 rounded-lg" />
					</div>
				{:else}
					<DefaultProperties categories={globalConfig} onSave={saveGlobalSettings} {saving} />
				{/if}
			{:else if LogsTab}
				<LogsTab />
			{:else}
				<div class="flex h-64 items-center justify-center">
					<Loader2 class="size-6 animate-spin text-muted-foreground" />
				</div>
			{/if}
		</div>
	{:else}
		<div bind:this={tabPane} class="min-h-0 flex-1 overflow-y-auto">
			<div class="mx-auto w-full max-w-6xl p-4 sm:p-6 2xl:max-w-7xl">
				{#if visibleTabs.length > 0}
					{#if activeTab === 'auth' && showSettings}
						{#if AuthTab}
							<AuthTab />
						{:else}
							<div class="flex h-64 items-center justify-center">
								<Loader2 class="size-6 animate-spin text-muted-foreground" />
							</div>
						{/if}
					{:else if activeTab === 'support' && showSettings}
						{#if SupportTab}
							<SupportTab />
						{:else}
							<div class="flex h-64 items-center justify-center">
								<Loader2 class="size-6 animate-spin text-muted-foreground" />
							</div>
						{/if}
					{:else if activeTab === 'users' && showUsers}
						{#if UsersTab}
							<UsersTab />
						{:else}
							<div class="flex h-64 items-center justify-center">
								<Loader2 class="size-6 animate-spin text-muted-foreground" />
							</div>
						{/if}
					{:else if activeTab === 'roles' && showRoles}
						{#if RolesTab}
							<RolesTab />
						{:else}
							<div class="flex h-64 items-center justify-center">
								<Loader2 class="size-6 animate-spin text-muted-foreground" />
							</div>
						{/if}
					{/if}
				{:else if !$authStore.isLoading}
					<div class="rounded-lg border bg-card">
						<EmptyState
							icon={Settings}
							title="No settings available"
							description="You do not have permission to view any settings sections."
						/>
					</div>
				{/if}
			</div>
		</div>
	{/if}
</div>
