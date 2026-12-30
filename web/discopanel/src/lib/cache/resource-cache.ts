export interface ResourceCacheOptions {
	ttlMs: number;
	getScope?: () => string | null;
	canPrefetch?: () => boolean;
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
	const allowPrefetch = options.canPrefetch ?? (() => true);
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
		if (force) {
			// Prevent older in-flight responses from repopulating cached before this forced load settles.
			appliedSeq = reqSeq - 1;
			if (hit) cached = { ...hit, expiresAt: 0 };
		}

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
			if (!allowPrefetch()) return;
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
