export interface LazyComponent<T> {
	readonly current: T | undefined;
	load(): Promise<T>;
	preload(): void;
}

export function createLazyComponent<T>(loader: () => Promise<{ default: T }>): LazyComponent<T> {
	let loaded = $state.raw<T | undefined>(undefined);
	let pending: Promise<T> | undefined;

	function load(): Promise<T> {
		if (loaded) return Promise.resolve(loaded);
		if (pending) return pending;
		pending = loader()
			.then((mod) => {
				loaded = mod.default;
				return loaded;
			})
			.finally(() => {
				pending = undefined;
			});
		return pending;
	}

	return {
		get current() {
			return loaded;
		},
		load,
		preload() {
			if (!loaded && !pending) {
				void load().catch(() => {});
			}
		}
	};
}
