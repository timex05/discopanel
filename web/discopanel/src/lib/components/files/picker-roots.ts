import { messages } from '$lib/i18n';
// Browsable root definitions for the path picker
import { rpcClient } from '$lib/api/rpc-client';

// Browsable root config and emitted path prefix
export interface PickerRoot {
	id: string;
	label: string;
	context: string;
	backend: 'server' | 'host' | 'container';
	serverId?: string;
	moduleId?: string;
	resolvedPath?: string;
	emitBase?: string;
}

// Static roots or lazy loader called on open
export type RootsInput = PickerRoot[] | (() => Promise<PickerRoot[]>);

// Server data root emitting relative paths
export function serverDataRoot(
	serverId: string,
	opts: { emitBase?: string; context?: string } = {}
): PickerRoot {
	return {
		id: 'server-data',
		label: messages.serverData,
		context: opts.context ?? messages.relativeToTheServerDirectory,
		backend: 'server',
		serverId,
		emitBase: opts.emitBase
	};
}

// Root for browsing inside a container filesystem
export function containerRoot(opts: { serverId?: string; moduleId?: string }): PickerRoot {
	return {
		id: 'container',
		label: messages.containerFilesystem,
		context: messages.absolutePathInsideTheContainer,
		backend: 'container',
		serverId: opts.serverId,
		moduleId: opts.moduleId,
		resolvedPath: '/'
	};
}

// Volume source roots anchored to server path aliases
export async function volumeSourceRoots(opts: {
	serverId?: string;
	moduleId?: string;
}): Promise<PickerRoot[]> {
	const roots: PickerRoot[] = [];
	let resolved: Record<string, string> = {};
	try {
		const res = await rpcClient.module.getResolvedAliases({
			serverId: opts.serverId,
			moduleId: opts.moduleId
		});
		resolved = res.aliases;
	} catch {
		// Continue with host root if aliases fail to load
	}

	if (opts.serverId) {
		roots.push({
			id: 'server-data',
			label: messages.serverData,
			context: '{{server.data_path}}',
			backend: 'server',
			serverId: opts.serverId,
			emitBase: '{{server.data_path}}'
		});
	}

	const hostAliases: [string, string][] = [
		['{{module.data_path}}', messages.moduleData],
		['{{config.storage.data_dir}}', messages.panelData],
		['{{config.storage.backup_dir}}', messages.panelBackups]
	];
	for (const [alias, label] of hostAliases) {
		const path = resolved[alias];
		if (path) {
			roots.push({
				id: alias,
				label,
				context: alias,
				backend: 'host',
				resolvedPath: path,
				emitBase: alias
			});
		}
	}

	roots.push({
		id: 'host',
		label: messages.hostFilesystem,
		context: messages.absoluteHostPathAdminOnly,
		backend: 'host',
		resolvedPath: '/'
	});
	return roots;
}
