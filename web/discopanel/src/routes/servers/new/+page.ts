import {
	canPrefetch,
	dockerImagesCache,
	hostMemoryCache,
	minecraftVersionsCache,
	proxyListenersCache,
	proxyStatusCache
} from '$lib/cache/panel-data';
import { loadModLoaders } from '$lib/stores/loaders';
import type { PageLoad } from './$types';

export const load: PageLoad = () => {
	if (canPrefetch()) {
		minecraftVersionsCache.prefetch();
		dockerImagesCache.prefetch();
		proxyStatusCache.prefetch();
		proxyListenersCache.prefetch();
		hostMemoryCache.prefetch();
		void loadModLoaders().catch(() => {});
	}
};
