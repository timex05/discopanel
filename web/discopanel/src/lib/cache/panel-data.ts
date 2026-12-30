import { get } from 'svelte/store';
import { rpcClient, silentCallOptions } from '$lib/api/rpc-client';
import { authStore } from '$lib/stores/auth';
import { createResourceCache } from '$lib/cache/resource-cache';

const authScope = () => authStore.getToken();

/** Returns true only when auth bootstrap has settled and the caller can issue API requests. */
export function canPrefetch(): boolean {
	const state = get(authStore);
	if (state.isLoading) return false;
	return (
		state.isAuthenticated ||
		state.anonymousAccessEnabled ||
		(!state.localAuthEnabled && !state.oidcEnabled)
	);
}

export const dockerImagesCache = createResourceCache(
	() => rpcClient.minecraft.getDockerImages({}, silentCallOptions),
	{ ttlMs: 5 * 60_000, getScope: authScope }
);

export const minecraftVersionsCache = createResourceCache(
	() => rpcClient.minecraft.getMinecraftVersions({}, silentCallOptions),
	{ ttlMs: 5 * 60_000, getScope: authScope }
);

export const hostMemoryCache = createResourceCache(
	() => rpcClient.server.getHostMemory({}, silentCallOptions),
	{ ttlMs: 30_000, getScope: authScope }
);

export const proxyStatusCache = createResourceCache(
	() => rpcClient.proxy.getProxyStatus({}, silentCallOptions),
	{ ttlMs: 10_000, getScope: authScope }
);

export const proxyListenersCache = createResourceCache(
	() => rpcClient.proxy.getProxyListeners({}, silentCallOptions),
	{ ttlMs: 30_000, getScope: authScope }
);

export const moduleTemplatesCache = createResourceCache(
	() => rpcClient.module.listModuleTemplates({}, silentCallOptions),
	{ ttlMs: 60_000, getScope: authScope }
);

export const globalSettingsCache = createResourceCache(
	() => rpcClient.properties.getGlobalSettings({}, silentCallOptions).then((r) => r.categories),
	{ ttlMs: 60_000, getScope: authScope }
);
