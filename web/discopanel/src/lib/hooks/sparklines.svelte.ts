import { getAbortSignal, untrack } from 'svelte';
import { rpcClient, silentCallOptions } from '$lib/api/rpc-client';
import type { ServerSparkline } from '$lib/proto/discopanel/v1/server_pb';
import { type Server, ServerStatus } from '$lib/proto/discopanel/v1/storage_pb';

const BATCH_SIZE = 128;

export function retainSparklines(
	current: Record<string, ServerSparkline>,
	activeIds: readonly string[]
): Record<string, ServerSparkline> {
	const next: Record<string, ServerSparkline> = {};
	let kept = 0;
	for (const id of activeIds) {
		if (!Object.hasOwn(current, id) || Object.hasOwn(next, id)) continue;
		const entry = current[id];
		if (entry) {
			next[id] = entry;
			kept++;
		}
	}
	return kept === Object.keys(current).length ? current : next;
}

export function mergeSparklineBatch(
	current: Record<string, ServerSparkline>,
	batch: readonly string[],
	incoming: Record<string, ServerSparkline>
): Record<string, ServerSparkline> {
	const next = { ...current };
	for (const id of batch) {
		if (Object.hasOwn(incoming, id) && incoming[id]) {
			next[id] = incoming[id];
		} else {
			delete next[id];
		}
	}
	return next;
}

export function createSparklines(servers: () => Server[]) {
	let series = $state.raw<Record<string, ServerSparkline>>({});

	// Ignore fresh server objects and sort changes on each status poll.
	const running = $derived(
		JSON.stringify(
			servers()
				.filter((server) => server.status === ServerStatus.RUNNING)
				.map((server) => server.id)
				.sort()
		)
	);

	$effect(() => {
		const ids: string[] = JSON.parse(running);
		const signal = getAbortSignal();
		series = retainSparklines(
			untrack(() => series),
			ids
		);
		for (let i = 0; i < ids.length; i += BATCH_SIZE) {
			const batch = ids.slice(i, i + BATCH_SIZE);
			rpcClient.server
				.getServerSparklines({ serverIds: batch }, { ...silentCallOptions, signal })
				.then((response) => {
					if (!signal.aborted) {
						series = mergeSparklineBatch(
							untrack(() => series),
							batch,
							response.series
						);
					}
				})
				.catch(() => {
					// History is optional. Keep existing sparklines and live stats available.
				});
		}
	});

	return (id: string) => series[id]?.points;
}
