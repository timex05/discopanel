import { getAbortSignal } from 'svelte';
import { rpcClient, silentCallOptions } from '$lib/api/rpc-client';
import type { ServerSparkline } from '$lib/proto/discopanel/v1/server_pb';
import { type Server, ServerStatus } from '$lib/proto/discopanel/v1/storage_pb';

const BATCH_SIZE = 128;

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
		series = {};
		for (let i = 0; i < ids.length; i += BATCH_SIZE) {
			rpcClient.server
				.getServerSparklines(
					{ serverIds: ids.slice(i, i + BATCH_SIZE) },
					{ ...silentCallOptions, signal }
				)
				.then((response) => {
					if (!signal.aborted) series = { ...series, ...response.series };
				})
				.catch(() => {
					// History is optional. Keep the live stats available.
				});
		}
	});

	return (id: string) => series[id]?.points;
}
