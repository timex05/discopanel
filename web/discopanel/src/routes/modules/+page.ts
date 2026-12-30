import { canPrefetch, moduleTemplatesCache } from '$lib/cache/panel-data';
import type { PageLoad } from './$types';

export const load: PageLoad = () => {
	if (canPrefetch()) {
		moduleTemplatesCache.prefetch();
	}
};
