export interface ResourceCacheOptions {
	ttlMs: number;
	getScope?: () => string | null;
	now?: () => number;
}

export interface CachedResource<T> {
	peek(): T | undefined;
	load(force?: boolean): Promise<T>;
	prefetch(): void;
	prime(value: T): void;
	invalidate(): void;
}

export function createResourceCache<T>(
	fetcher: () => Promise<T>,
	options: ResourceCacheOptions
): CachedResource<T> {
	const getScope = options.getScope ?? (() => null);
	const now = options.now ?? (() => Date.now());
	const ttlMs = options.ttlMs;

	let cached: { scope: string | null; value: T; expiresAt: number } | undefined;
	let pending: { scope: string | null; promise: Promise<T> } | undefined;
	let seq = 0;
	let appliedSeq = 0;

	function currentCached(scope: string | null) {
		return cached && cached.scope === scope ? cached : undefined;
	}

	function load(force = false): Promise<T> {
		const scope = getScope();
		const hit = currentCached(scope);
		if (!force && hit && now() < hit.expiresAt) {
			return Promise.resolve(hit.value);
		}
		if (!force && pending && pending.scope === scope) {
			return pending.promise;
		}

		const reqSeq = ++seq;
		const promise = fetcher()
			.then((value) => {
				if (scope === getScope() && reqSeq > appliedSeq) {
					appliedSeq = reqSeq;
					cached = { scope, value, expiresAt: now() + ttlMs };
				}
				return value;
			})
			.finally(() => {
				if (pending?.promise === promise) {
					pending = undefined;
				}
			});

		pending = { scope, promise };
		return promise;
	}

	return {
		peek() {
			return currentCached(getScope())?.value;
		},
		load,
		prefetch() {
			const scope = getScope();
			const hit = currentCached(scope);
			if (hit && now() < hit.expiresAt) return;
			if (pending && pending.scope === scope) return;
			void load(false).catch(() => {});
		},
		prime(value: T) {
			const scope = getScope();
			appliedSeq = ++seq;
			cached = { scope, value, expiresAt: now() + ttlMs };
			if (pending?.scope === scope) pending = undefined;
		},
		invalidate() {
			appliedSeq = ++seq;
			cached = undefined;
			pending = undefined;
		}
	};
}

export interface LazyComponent<T> {
	get(): T | undefined;
	load(): Promise<T>;
	preload(): void;
}

export function createLazyComponent<T>(loader: () => Promise<{ default: T }>): LazyComponent<T> {
	let loaded: T | undefined;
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
		get() {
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
