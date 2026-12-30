import { get } from 'svelte/store';
import { canReadSettings } from '$lib/stores/auth';
import { canPrefetch, globalSettingsCache } from '$lib/cache/panel-data';
import type { PageLoad } from './$types';

export const load: PageLoad = () => {
	if (canPrefetch() && get(canReadSettings)) {
		globalSettingsCache.prefetch();
	}
};
