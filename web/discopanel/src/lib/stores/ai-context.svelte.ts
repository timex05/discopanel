import { untrack } from 'svelte';
import type { Server } from '$lib/proto/discopanel/v1/storage_pb';
import { ServerStatus, ModLoader } from '$lib/proto/discopanel/v1/storage_pb';

export interface AIServerContext {
	id: string;
	name: string;
	status: string;
	mc_version: string;
	mod_loader: string;
	players?: string;
	memory_mb?: number;
	port?: number;
	active_path?: string;
}

export interface AIPageContext {
	pathname: string;
	section: string;
	active_tab?: string;
	server?: AIServerContext;
}

export interface AIStarterPrompt {
	label: string;
	prompt: string;
}

const STATUS_NAMES: Record<number, string> = {
	[ServerStatus.RUNNING]: 'running',
	[ServerStatus.STOPPED]: 'stopped',
	[ServerStatus.STARTING]: 'starting',
	[ServerStatus.STOPPING]: 'stopping',
	[ServerStatus.CREATING]: 'creating',
	[ServerStatus.PROVISIONING]: 'provisioning',
	[ServerStatus.ERROR]: 'error',
	[ServerStatus.UNHEALTHY]: 'unhealthy'
};

const LOADER_NAMES: Record<number, string> = {
	[ModLoader.VANILLA]: 'Vanilla',
	[ModLoader.FORGE]: 'Forge',
	[ModLoader.FABRIC]: 'Fabric',
	[ModLoader.QUILT]: 'Quilt',
	[ModLoader.PAPER]: 'Paper',
	[ModLoader.SPIGOT]: 'Spigot',
	[ModLoader.BUKKIT]: 'Bukkit',
	[ModLoader.PURPUR]: 'Purpur',
	[ModLoader.NEOFORGE]: 'NeoForge',
	[ModLoader.PUFFERFISH]: 'Pufferfish',
	[ModLoader.FOLIA]: 'Folia',
	[ModLoader.SPONGE_VANILLA]: 'SpongeVanilla',
	[ModLoader.SPONGE_FORGE]: 'SpongeForge',
	[ModLoader.AUTO_CURSEFORGE]: 'CurseForge Modpack',
	[ModLoader.MODRINTH]: 'Modrinth Modpack'
};

function createAIContextStore() {
	let pathname = $state('/');
	let section = $state('Home');
	let activeTab = $state<string | undefined>(undefined);
	let server = $state<AIServerContext | undefined>(undefined);
	let activePath = $state<string | undefined>(undefined);

	let lastServerId: string | undefined = undefined;

	function buildServerContext(s: Server | null | undefined): AIServerContext | undefined {
		if (!s) return undefined;
		const status = STATUS_NAMES[s.status] ?? 'unknown';
		const loader = LOADER_NAMES[s.modLoader] ?? 'Minecraft';
		return {
			id: s.id,
			name: s.name,
			status,
			mc_version: s.mcVersion || '',
			mod_loader: loader,
			players: `${s.playersOnline ?? 0}/${s.maxPlayers ?? 0}`,
			memory_mb: s.memory || undefined,
			port: s.port || undefined
		};
	}

	return {
		get pathname() {
			return pathname;
		},
		get section() {
			return section;
		},
		get activeTab() {
			return activeTab;
		},
		get server() {
			return server;
		},
		get label(): string {
			const parts: string[] = [];
			if (server?.name) {
				parts.push(server.name);
				if (activeTab) {
					parts.push(activeTab.charAt(0).toUpperCase() + activeTab.slice(1));
				}
			} else if (section) {
				parts.push(section);
				if (activeTab) {
					parts.push(activeTab.charAt(0).toUpperCase() + activeTab.slice(1));
				}
			}
			return parts.join(' · ') || 'DiscoPanel';
		},
		get payload(): AIPageContext {
			return {
				pathname,
				section,
				active_tab: activeTab,
				server: server
					? {
							...server,
							active_path: activePath
						}
					: undefined
			};
		},
		get starterPrompts(): AIStarterPrompt[] {
			if (server) {
				const name = server.name;
				switch (activeTab) {
					case 'console':
						return [
							{
								label: 'Analyze recent logs',
								prompt: `Inspect the recent logs for ${name} and summarize any errors, warnings, or crash causes.`
							},
							{
								label: 'Check online players',
								prompt: `Run a command or check live status to see who is currently online on ${name}.`
							},
							{
								label: 'Performance check',
								prompt: `Check the performance report and resource health of ${name}.`
							}
						];
					case 'files':
						return [
							{
								label: 'Inspect config files',
								prompt: `List the files on ${name} and check for any notable configuration files or crash reports.`
							},
							{
								label: 'Review server.properties',
								prompt: `Read and summarize the key server.properties settings for ${name}.`
							}
						];
					case 'mods':
						return [
							{
								label: 'Audit installed mods',
								prompt: `List the installed mods on ${name} and check for missing dependencies or issues in recent logs.`
							},
							{
								label: 'Search compatible modpacks',
								prompt: `Search for popular ${server.mod_loader} modpacks compatible with Minecraft ${server.mc_version}.`
							}
						];
					case 'properties':
						return [
							{
								label: 'Explain current properties',
								prompt: `Inspect the current properties of ${name} and highlight anything worth tuning for performance or security.`
							},
							{
								label: 'Check view & simulation distance',
								prompt: `Check the current view-distance and simulation-distance on ${name} and suggest balanced values.`
							}
						];
					case 'tasks':
						return [
							{
								label: 'Review scheduled tasks',
								prompt: `List all scheduled tasks for ${name} and check their latest execution status.`
							}
						];
					default:
						return [
							{
								label: 'Server health summary',
								prompt: `Give me a quick health summary of ${name}: status, performance findings, and any recent log issues.`
							},
							{
								label: 'Check recent logs',
								prompt: `Fetch the latest logs for ${name} and highlight any errors or warnings.`
							},
							{
								label: 'Inspect backups',
								prompt: `List the available backups for ${name} and tell me when the latest backup was taken.`
							}
						];
				}
			}

			if (pathname.startsWith('/settings')) {
				return [
					{
						label: 'Run diagnostics summary',
						prompt:
							'Check the latest DiscoPanel diagnostics report and explain any warnings or failures.'
					},
					{
						label: 'Check proxy status',
						prompt: 'Inspect the proxy status, active listeners, and configured routes.'
					}
				];
			}

			return [
				{
					label: 'Overview of all servers',
					prompt: 'List all my Minecraft servers with their status, player counts, and versions.'
				},
				{
					label: 'Check panel diagnostics',
					prompt:
						'Check the latest DiscoPanel diagnostics report and highlight any warnings or issues.'
				},
				{
					label: 'Proxy & routing status',
					prompt: 'Show the current Minecraft proxy status and active hostnames.'
				}
			];
		},
		syncRoute(next: {
			pathname: string;
			section: string;
			activeTab?: string;
			server?: Server | null;
		}) {
			untrack(() => {
				pathname = next.pathname;
				section = next.section;
				activeTab = next.activeTab;
				const built = buildServerContext(next.server);
				if (built?.id !== lastServerId) {
					lastServerId = built?.id;
					activePath = undefined;
				}
				server = built;
			});
		},
		setActivePath(path: string | undefined) {
			activePath = path || undefined;
		}
	};
}

export const aiContext = createAIContextStore();
