import { hostMemoryCache, proxyStatusCache } from '$lib/cache/panel-data';
import type { PageLoad } from './$types';

export const load: PageLoad = () => {
	hostMemoryCache.prefetch();
	proxyStatusCache.prefetch();
};
