import { canPrefetch, minecraftVersionsCache } from '$lib/cache/panel-data';
import { loadModLoaders } from '$lib/stores/loaders';
import type { PageLoad } from './$types';

export const load: PageLoad = () => {
	if (canPrefetch()) {
		minecraftVersionsCache.prefetch();
		void loadModLoaders().catch(() => {});
	}
};
