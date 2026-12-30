import { canPrefetch, hostMemoryCache, proxyStatusCache } from '$lib/cache/panel-data';
import type { PageLoad } from './$types';

export const load: PageLoad = () => {
	if (canPrefetch()) {
		hostMemoryCache.prefetch();
		proxyStatusCache.prefetch();
	}
};
