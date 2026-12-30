import { get } from 'svelte/store';
import { rpcClient, silentCallOptions } from '$lib/api/rpc-client';
import { authStore } from '$lib/stores/auth';
import { ActionType, ResourceType } from '$lib/proto/discopanel/options/v1/options_pb';
import { createResourceCache } from '$lib/cache/resource-cache';

const authScope = () => authStore.getToken();

/** Returns true only when auth bootstrap has settled and the caller can issue API requests. */
export function canPrefetch(
	resource?: ResourceType,
	action?: ActionType,
	objectId?: string
): boolean {
	const state = get(authStore);
	if (state.isLoading) return false;
	const authActive = state.localAuthEnabled || state.oidcEnabled;
	if (!authActive) return true;
	if (!state.isAuthenticated && !state.anonymousAccessEnabled) return false;
	if (resource === undefined || action === undefined) return true;
	return authStore.hasPermission(resource, action, objectId);
}

export const dockerImagesCache = createResourceCache(
	() => rpcClient.minecraft.getDockerImages({}, silentCallOptions),
	{ ttlMs: 5 * 60_000, getScope: authScope, canPrefetch: () => canPrefetch() }
);

export const minecraftVersionsCache = createResourceCache(
	() => rpcClient.minecraft.getMinecraftVersions({}, silentCallOptions),
	{ ttlMs: 5 * 60_000, getScope: authScope, canPrefetch: () => canPrefetch() }
);

export const hostMemoryCache = createResourceCache(
	() => rpcClient.server.getHostMemory({}, silentCallOptions),
	{
		ttlMs: 30_000,
		getScope: authScope,
		canPrefetch: () => canPrefetch(ResourceType.SERVERS, ActionType.READ, '*')
	}
);

export const proxyStatusCache = createResourceCache(
	() => rpcClient.proxy.getProxyStatus({}, silentCallOptions),
	{
		ttlMs: 10_000,
		getScope: authScope,
		canPrefetch: () => canPrefetch(ResourceType.PROXY, ActionType.READ, '*')
	}
);

export const proxyListenersCache = createResourceCache(
	() => rpcClient.proxy.getProxyListeners({}, silentCallOptions),
	{
		ttlMs: 30_000,
		getScope: authScope,
		canPrefetch: () => canPrefetch(ResourceType.PROXY, ActionType.READ, '*')
	}
);

export const moduleTemplatesCache = createResourceCache(
	() => rpcClient.module.listModuleTemplates({}, silentCallOptions),
	{
		ttlMs: 60_000,
		getScope: authScope,
		canPrefetch: () => canPrefetch(ResourceType.MODULE_TEMPLATES, ActionType.READ, '*')
	}
);

export const globalSettingsCache = createResourceCache(
	() => rpcClient.properties.getGlobalSettings({}, silentCallOptions).then((r) => r.categories),
	{
		ttlMs: 60_000,
		getScope: authScope,
		canPrefetch: () => canPrefetch(ResourceType.SETTINGS, ActionType.READ, '*')
	}
);
