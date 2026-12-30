import { dockerImagesCache } from '$lib/cache/panel-data';
import type { PageLoad } from './$types';

export const load: PageLoad = () => {
	dockerImagesCache.prefetch();
};
