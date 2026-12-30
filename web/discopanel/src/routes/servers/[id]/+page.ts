import { canPrefetch, dockerImagesCache } from '$lib/cache/panel-data';
import type { PageLoad } from './$types';

export const load: PageLoad = () => {
	if (canPrefetch()) {
		dockerImagesCache.prefetch();
	}
};
