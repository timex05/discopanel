<script lang="ts">
	import { messages } from '$lib/i18n';
	import { untrack } from 'svelte';
	import { Button } from '$lib/components/ui/button';
	import { Input } from '$lib/components/ui/input';
	import { Label } from '$lib/components/ui/label';
	import { Switch } from '$lib/components/ui/switch';
	import { Dialog, DialogContent } from '$lib/components/ui/dialog';
	import * as AlertDialog from '$lib/components/ui/alert-dialog';
	import { Select, SelectContent, SelectItem, SelectTrigger } from '$lib/components/ui/select';
	import { Checkbox } from '$lib/components/ui/checkbox';
	import { Textarea } from '$lib/components/ui/textarea';
	import {
		CollectionSection,
		ConfirmDialog,
		CopyButton,
		EventHookRowsEditor,
		InitCommandFields,
		KeyValueRowsEditor,
		LabeledInput,
		NetworkPortRowsEditor,
		SectionedDialogLayout,
		VolumeMountRowsEditor
	} from '$lib/components/app';
	import AliasHelper from '$lib/components/ui/AliasHelper.svelte';
	import DynamicIcon from '$lib/components/ui/DynamicIcon.svelte';
	import ModuleTemplateMenu from './ModuleTemplateMenu.svelte';
	import { rpcClient, rpcErrorMessage, silentCallOptions } from '$lib/api/rpc-client';
	import { notify } from '$lib/stores/activity.svelte';
	import { cn } from '$lib/utils';
	import { TONE_BADGE } from '$lib/server-status';
	import { moduleStatusMeta } from '$lib/module-status';
	import type { Server } from '$lib/proto/discopanel/v1/storage_pb';
	import type {
		ModuleTemplate,
		Module,
		ModuleConfigField,
		NetworkPort,
		ModuleDependency,
		ModuleEventHook,
		VolumeMount
	} from '$lib/proto/discopanel/v1/storage_pb';
	import type { ModulePrompt } from '$lib/proto/discopanel/v1/module_pb';
	import {
		ModuleStatus,
		ModuleConfigFieldType,
		ModuleConfigSeverity,
		ModuleProtocol,
		NetworkPortSchema,
		ModuleDependencySchema,
		ModuleEventHookSchema,
		VolumeMountSchema
	} from '$lib/proto/discopanel/v1/storage_pb';
	import { create, clone } from '@bufbuild/protobuf';
	import { containerRoot, volumeSourceRoots } from '$lib/components/files/picker-roots';
	import {
		dropEmptyPorts,
		kvToMap,
		mapToKv,
		newHook,
		newPort,
		trimVolumes
	} from '$lib/module-form';
	import type { KvRow } from '$lib/module-form';
	import { evaluateConfigField, groupedConfigFields } from '$lib/module-config';
	import type { ConfigFieldIssue } from '$lib/module-config';
	import {
		AlertTriangle,
		ArrowLeft,
		Check,
		HardDrive,
		Heart,
		Info,
		KeyRound,
		Loader2,
		Network,
		Play,
		Save,
		Settings,
		ShieldCheck,
		SlidersHorizontal,
		Trash2,
		Variable,
		Wrench,
		X
	} from '@lucide/svelte';

	interface Props {
		open: boolean;
		mode: 'create' | 'edit';
		server?: Server;
		templates?: ModuleTemplate[];
		module?: Module;
		section?: ConfigSection;
		onSuccess: () => void;
		onTemplateDeleted?: () => void;
	}

	type ConfigSection =
		| 'general'
		| 'configuration'
		| 'ports'
		| 'environment'
		| 'volumes'
		| 'advanced';

	let {
		open = $bindable(),
		mode,
		server,
		templates,
		module,
		section,
		onSuccess,
		onTemplateDeleted
	}: Props = $props();

	let step = $state<'select' | 'configure'>('select');
	let selectedTemplate = $state<ModuleTemplate | null>(null);
	let editTemplate = $state<ModuleTemplate | null>(null);
	let submitting = $state(false);
	let activeSection = $state<ConfigSection>('general');
	let configValues = $state<Record<string, string>>({});

	let name = $state('');
	let certPem = $state('');
	let keyPem = $state('');
	// Require both certificate and key when providing TLS files
	const certPairIncomplete = $derived(!!certPem.trim() !== !!keyPem.trim());
	let autoStart = $state(true);
	let followServerLifecycle = $state(true);
	let detached = $state(false);
	let memory = $state(512);
	let cpuLimit = $state(1.0);
	let uid = $state('');
	let gid = $state('');
	let initCommand = $state('');
	let initCommandDelay = $state(0);
	let restartAfterInit = $state(false);
	let logDriver = $state('');
	let startImmediately = $state(true);
	let envVars = $state<KvRow[]>([]);
	let volumes = $state<VolumeMount[]>([]);
	let ports = $state<NetworkPort[]>([]);
	let dependencies = $state<ModuleDependency[]>([]);
	let healthCheckInterval = $state(30);
	let healthCheckTimeout = $state(5);
	let healthCheckRetries = $state(3);
	let eventHooks = $state<ModuleEventHook[]>([]);
	let metadata = $state<KvRow[]>([]);
	let serverModules = $state<Module[]>([]);

	// Pending runtime input prompt from the module
	let pendingPrompt = $state<ModulePrompt | null>(null);
	let promptValue = $state('');
	let promptSubmitting = $state(false);

	let serverId = $derived(mode === 'create' ? server?.id : module?.serverId);
	let serverHosts = $derived(
		(mode === 'create' ? server?.proxyHostnames : module?.serverProxyHostnames) ?? []
	);
	let activeTemplate = $derived(mode === 'create' ? selectedTemplate : editTemplate);
	let configFields = $derived(activeTemplate?.configFields ?? []);
	// System modules restrict editing to config, network, and resources
	let systemLocked = $derived(mode === 'edit' && !module?.serverId);

	let configIssues = $derived.by(() => {
		const issues: Record<string, ConfigFieldIssue | null> = {};
		for (const field of configFields) {
			if (!field.env) continue;
			issues[field.env] = evaluateConfigField(field, configValues);
		}
		return issues;
	});
	let configDenyCount = $derived(
		Object.values(configIssues).filter((i) => i?.severity === ModuleConfigSeverity.DENY).length
	);

	let navItems = $derived.by(() => {
		const items: { id: ConfigSection; label: string; icon: typeof Settings }[] = [
			{ id: 'general', label: messages.general, icon: Settings }
		];
		if (configFields.length > 0) {
			items.push({ id: 'configuration', label: messages.configuration, icon: SlidersHorizontal });
		}
		items.push(
			{ id: 'ports', label: messages.ports, icon: Network },
			{ id: 'environment', label: messages.environment, icon: Variable },
			{ id: 'volumes', label: messages.volumes, icon: HardDrive },
			{ id: 'advanced', label: messages.advanced, icon: Wrench }
		);
		return items;
	});

	const sectionHeaders: Record<ConfigSection, { title: string; desc: string }> = {
		general: {
			title: messages.generalSettings,
			desc: messages.configureBasicModuleSettingsAndLifecycleBehavior
		},
		configuration: {
			title: messages.configuration,
			desc: messages.settingsThisModuleNeedsToRun
		},
		ports: {
			title: messages.portConfiguration,
			desc: messages.defineNetworkPortsForContainerCommunication
		},
		environment: {
			title: messages.environmentVariables,
			desc: messages.setEnvironmentVariablesForTheContainer
		},
		volumes: {
			title: messages.volumeMounts,
			desc: messages.mountHostDirectoriesIntoTheContainer
		},
		advanced: {
			title: messages.advancedSettings,
			desc: messages.dependenciesHealthChecksHooksAndMetadata
		}
	};

	// Config fields override manually added env rows
	function envPayload(): { [key: string]: string } {
		const map = kvToMap(envVars);
		for (const field of configFields) {
			if (field.env) map[field.env] = configValues[field.env] ?? '';
		}
		return map;
	}

	function selectOptionLabel(field: ModuleConfigField, value: string | undefined): string {
		const opt = field.options.find((o) => o.value === (value ?? ''));
		if (opt) return opt.label || opt.value;
		return value || messages.select;
	}

	function seedConfigValues(fields: ModuleConfigField[], overrides: { [key: string]: string }) {
		configValues = Object.fromEntries(
			fields.filter((f) => f.env).map((f) => [f.env, overrides[f.env] ?? f.defaultValue])
		);
	}

	const addEnvVar = () => (envVars = [...envVars, { key: '', value: '' }]);
	const addVolume = () => (volumes = [...volumes, create(VolumeMountSchema, {})]);
	const addPort = () => (ports = [...ports, newPort(true)]);
	const addEventHook = () => (eventHooks = [...eventHooks, newHook()]);
	const addMetadataEntry = () => (metadata = [...metadata, { key: '', value: '' }]);

	function addDependency() {
		dependencies = [
			...dependencies,
			create(ModuleDependencySchema, { moduleId: '', waitForHealthy: true, timeoutSeconds: 60 })
		];
	}
	function removeDependency(i: number) {
		dependencies = dependencies.filter((_, idx) => idx !== i);
	}

	async function loadServerModules() {
		try {
			const response = await rpcClient.module.listModules(
				{ serverId: serverId || '' },
				silentCallOptions
			);
			serverModules =
				mode === 'edit' && module
					? response.modules.filter((m) => m.id !== module.id)
					: response.modules;
		} catch {
			serverModules = [];
		}
	}

	function resetForm() {
		name = '';
		autoStart = true;
		followServerLifecycle = true;
		detached = false;
		memory = 512;
		cpuLimit = 1.0;
		uid = '';
		gid = '';
		initCommand = '';
		initCommandDelay = 0;
		restartAfterInit = false;
		logDriver = '';
		envVars = [];
		volumes = [];
		startImmediately = true;
		ports = [];
		dependencies = [];
		activeSection = 'general';
		healthCheckInterval = 30;
		healthCheckTimeout = 5;
		healthCheckRetries = 3;
		eventHooks = [];
		metadata = [];
		serverModules = [];
		configValues = {};
		editTemplate = null;
		certPem = '';
		keyPem = '';
	}

	function backToTemplates() {
		step = 'select';
		selectedTemplate = null;
	}

	async function selectTemplate(template: ModuleTemplate) {
		selectedTemplate = template;
		name = template.name;
		certPem = '';
		keyPem = '';
		await loadServerModules();
		const fieldKeys = new Set(template.configFields.map((f) => f.env));
		envVars = mapToKv(template.defaultEnv).filter((e) => !fieldKeys.has(e.key));
		seedConfigValues(template.configFields, {});
		volumes = template.defaultVolumes.map((v) => clone(VolumeMountSchema, v));
		// Keep zero host ports for backend allocation
		ports = template.ports.map((p) => clone(NetworkPortSchema, p));
		memory = template.defaultMemory;
		uid = template.defaultUid;
		gid = template.defaultGid;
		initCommand = template.defaultInitCommand;
		initCommandDelay = template.defaultInitCommandDelay;
		restartAfterInit = template.defaultRestartAfterInit;
		logDriver = '';
		eventHooks = template.defaultHooks.map((h) => clone(ModuleEventHookSchema, h));
		metadata = mapToKv(template.metadata);
		step = 'configure';
	}

	let templateToDelete = $state<ModuleTemplate | null>(null);
	let deleteTemplateOpen = $state(false);

	function handleDeleteTemplate(template: ModuleTemplate) {
		templateToDelete = template;
		deleteTemplateOpen = true;
	}

	async function confirmDeleteTemplate() {
		const template = templateToDelete;
		if (!template) return;
		try {
			await rpcClient.module.deleteModuleTemplate({ id: template.id });
			notify.success(messages.templateDeleted(template.name));
			onTemplateDeleted?.();
		} catch (error) {
			notify.error(messages.failedToDeleteTemplate(rpcErrorMessage(error, messages.unknownError)));
		}
	}

	let warnings = $state<string[]>([]);
	let warningResolve: ((proceed: boolean) => void) | null = null;

	function showWarnings(): Promise<boolean> {
		const w: string[] = [];

		const blindMinecraft = ports.some(
			(p) =>
				p.proxyEnabled &&
				p.protocol === ModuleProtocol.MINECRAFT &&
				p.hostnames.length === 0 &&
				serverHosts.length === 0
		);
		if (blindMinecraft) {
			w.push(messages.minecraftPortsRouteByHostnameWithoutOneHere);
		}

		if (ports.some((p) => p.hostPort === 0 && p.containerPort > 0)) {
			w.push(messages.portsWithoutAHostPortWillBeAuto);
		}

		if (memory < 64) {
			w.push(messages.memoryLimitIsSetToMBWhichIs(memory));
		}

		for (const field of configFields) {
			const issue = configIssues[field.env];
			if (issue && issue.severity === ModuleConfigSeverity.WARN) {
				w.push(issue.message);
			}
		}

		if (w.length === 0) return Promise.resolve(true);

		warnings = w;
		return new Promise((resolve) => {
			warningResolve = resolve;
		});
	}

	function handleWarningProceed() {
		warnings = [];
		warningResolve?.(true);
		warningResolve = null;
	}

	function handleWarningCancel() {
		warnings = [];
		warningResolve?.(false);
		warningResolve = null;
	}

	// Snapshot module on open so polling never overwrites edits
	$effect(() => {
		if (open && mode === 'edit') {
			untrack(() => {
				if (!module) return;
				name = module.name;
				autoStart = module.autoStart;
				followServerLifecycle = module.followServerLifecycle;
				detached = module.detached;
				memory = module.memory;
				cpuLimit = module.cpuLimit;
				uid = module.uid;
				gid = module.gid;
				initCommand = module.initCommand;
				initCommandDelay = module.initCommandDelay;
				restartAfterInit = module.restartAfterInit;
				logDriver = module.logDriver || '';
				envVars = mapToKv(module.envOverrides);
				volumes = module.volumeOverrides.map((v) => clone(VolumeMountSchema, v));
				ports = module.ports.map((p) => clone(NetworkPortSchema, p));
				dependencies = module.dependencies.map((d) => clone(ModuleDependencySchema, d));
				healthCheckInterval = module.healthCheckInterval || 30;
				healthCheckTimeout = module.healthCheckTimeout || 5;
				healthCheckRetries = module.healthCheckRetries || 3;
				eventHooks = module.eventHooks.map((h) => clone(ModuleEventHookSchema, h));
				metadata = mapToKv(module.metadata);
				activeSection = section ?? 'general';
				loadServerModules();
				loadEditTemplate(module);
			});
		}
	});

	// Split env rows into template config fields after loading
	async function loadEditTemplate(mod: Module) {
		editTemplate = null;
		try {
			const response = await rpcClient.module.getModuleTemplate(
				{ id: mod.templateId },
				silentCallOptions
			);
			const template = response.template ?? null;
			editTemplate = template;
			if (!template || template.configFields.length === 0) return;
			const fieldKeys = new Set(template.configFields.map((f) => f.env));
			seedConfigValues(template.configFields, mod.envOverrides);
			envVars = envVars.filter((e) => !fieldKeys.has(e.key));
		} catch {
			editTemplate = null;
		}
	}

	$effect(() => {
		if (!open) {
			step = 'select';
			selectedTemplate = null;
			deleteTemplateOpen = false;
			templateToDelete = null;
			pendingPrompt = null;
			promptValue = '';
			resetForm();
		}
	});

	// Check if module supports runtime input prompts
	let promptCapable = $derived(
		mode === 'edit' &&
			!!module &&
			module.status === ModuleStatus.RUNNING &&
			activeTemplate?.metadata?.supports_prompts === 'true'
	);

	async function pollPrompt() {
		if (!module?.id) return;
		try {
			const res = await rpcClient.module.getModulePrompt({ id: module.id }, silentCallOptions);
			const next = res.pending ? (res.prompt ?? null) : null;
			// Clear input field only when prompt changes
			if (next?.id !== pendingPrompt?.id) {
				promptValue = '';
			}
			pendingPrompt = next;
		} catch {
			pendingPrompt = null;
		}
	}

	// Poll running module for pending runtime prompts
	$effect(() => {
		if (!open || !promptCapable) {
			pendingPrompt = null;
			return;
		}
		pollPrompt();
		const timer = setInterval(pollPrompt, 4000);
		return () => clearInterval(timer);
	});

	async function submitPrompt() {
		if (!module?.id || !pendingPrompt) return;
		promptSubmitting = true;
		try {
			await rpcClient.module.answerModulePrompt({
				id: module.id,
				promptId: pendingPrompt.id,
				value: promptValue
			});
			notify.success(messages.sentToModule);
			pendingPrompt = null;
			promptValue = '';
			// Recheck for follow-up prompts after short delay
			setTimeout(pollPrompt, 1500);
		} catch (err) {
			notify.error(rpcErrorMessage(err, messages.failedToSendInput));
		} finally {
			promptSubmitting = false;
		}
	}

	async function handleSubmit() {
		if (configDenyCount > 0) {
			activeSection = 'configuration';
			notify.error(messages.fixTheHighlightedConfigurationFieldsFirst);
			return;
		}
		if (certPairIncomplete) {
			activeSection = 'general';
			notify.error(messages.pasteBothTheCertificateAndThePrivateKey);
			return;
		}
		const proceed = await showWarnings();
		if (!proceed) return;

		submitting = true;
		try {
			const portsPayload = dropEmptyPorts(ports);
			const depsPayload = dependencies.filter((d) => d.moduleId);
			const volumesPayload = trimVolumes(volumes);

			if (mode === 'create' && selectedTemplate) {
				await rpcClient.module.createModule({
					name,
					serverId: serverId || '',
					templateId: selectedTemplate.id,
					envOverrides: envPayload(),
					volumeOverrides: volumesPayload,
					memory,
					cpuLimit,
					autoStart,
					followServerLifecycle,
					detached,
					startImmediately,
					ports: portsPayload,
					dependencies: depsPayload,
					healthCheckInterval,
					healthCheckTimeout,
					healthCheckRetries,
					eventHooks,
					metadata: kvToMap(metadata),
					uid,
					gid,
					initCommand,
					initCommandDelay,
					restartAfterInit,
					logDriver,
					certPem: certPem.trim(),
					keyPem: keyPem.trim()
				});
				notify.success(messages.moduleCreated(name));
			} else if (module && systemLocked) {
				// System modules only send allowed editable fields
				await rpcClient.module.updateModule({
					id: module.id,
					envOverrides: envPayload(),
					memory,
					cpuLimit,
					ports: portsPayload,
					clearPorts: portsPayload.length === 0
				});
				notify.success(messages.moduleUpdated(module.name));
			} else if (module) {
				await rpcClient.module.updateModule({
					id: module.id,
					name,
					envOverrides: envPayload(),
					volumeOverrides: volumesPayload,
					memory,
					cpuLimit,
					autoStart,
					followServerLifecycle,
					detached,
					ports: portsPayload,
					clearPorts: portsPayload.length === 0,
					dependencies: depsPayload,
					healthCheckInterval,
					healthCheckTimeout,
					healthCheckRetries,
					eventHooks,
					metadata: kvToMap(metadata),
					uid,
					gid,
					initCommand,
					initCommandDelay,
					restartAfterInit,
					logDriver,
					// Only include TLS pair when both fields are filled
					...(certPem.trim() && keyPem.trim()
						? { certPem: certPem.trim(), keyPem: keyPem.trim() }
						: {})
				});
				notify.success(messages.moduleUpdated(name));
			}
			open = false;
			onSuccess();
		} catch (error) {
			notify.error(messages.failureReason(rpcErrorMessage(error, messages.unknownError)));
		} finally {
			submitting = false;
		}
	}
</script>

<Dialog bind:open>
	<DialogContent
		class="flex h-[85vh]! w-[95vw]! max-w-4xl! flex-col gap-0! overflow-hidden p-0!"
		showCloseButton={false}
	>
		{#if mode === 'create' && step === 'select'}
			<div class="flex h-full min-h-0 flex-col">
				<div class="flex items-start justify-between gap-4 border-b px-6 py-4">
					<div>
						<h2 class="text-lg font-semibold tracking-tight">{messages.addModule}</h2>
						<p class="mt-0.5 text-sm text-muted-foreground">
							{messages.selectAModuleTemplateToGetStarted}
						</p>
					</div>
					<Button variant="ghost" size="icon" class="size-8" onclick={() => (open = false)}>
						<X class="size-4" />
						<span class="sr-only">{messages.close}</span>
					</Button>
				</div>

				<div class="flex-1 overflow-y-auto p-6">
					<ModuleTemplateMenu
						{templates}
						onSelect={selectTemplate}
						onDelete={handleDeleteTemplate}
					/>
				</div>
			</div>
		{:else}
			<SectionedDialogLayout
				bind:activeSection
				{navItems}
				title={sectionHeaders[activeSection].title}
				description={sectionHeaders[activeSection].desc}
				onclose={() => (open = false)}
			>
				{#snippet sidebarHeader()}
					<div class="border-b p-4">
						{#if mode === 'create'}
							<button
								type="button"
								class="mb-3 flex items-center gap-1.5 text-xs text-muted-foreground transition-colors hover:text-foreground"
								onclick={backToTemplates}
							>
								<ArrowLeft class="size-3.5" />
								{messages.backToTemplates}
							</button>
						{/if}
						<div class="flex items-center gap-3">
							<div
								class="flex size-10 shrink-0 items-center justify-center rounded-lg border bg-muted/40 text-muted-foreground"
							>
								<DynamicIcon
									name={mode === 'create' ? selectedTemplate?.icon : undefined}
									class="size-5"
									fallback={messages.package}
								/>
							</div>
							<div class="min-w-0 flex-1">
								<h3 class="truncate text-sm font-semibold">
									{mode === 'create' ? selectedTemplate?.name : module?.templateName}
								</h3>
								{#if module}
									{@const meta = moduleStatusMeta(module.status)}
									<span
										class={cn(
											'mt-1 inline-flex items-center rounded-full border px-2 py-0.5 text-xs font-medium',
											TONE_BADGE[meta.tone]
										)}
									>
										{meta.label}
									</span>
								{/if}
							</div>
						</div>
					</div>
				{/snippet}

				{#snippet navExtra(id)}
					{#if id === 'configuration' && configDenyCount > 0}
						<span
							class="ml-auto rounded-full bg-destructive/15 px-1.5 py-0.5 text-[10px] font-semibold text-destructive"
						>
							{configDenyCount}
						</span>
					{/if}
				{/snippet}

				{#snippet sidebarFooter()}
					<div class="space-y-3 border-t p-4">
						{#if module?.id}
							<div>
								<div class="stat-label mb-1.5">{messages.moduleID}</div>
								<div class="flex items-center gap-1.5">
									<code
										class="min-w-0 flex-1 truncate rounded bg-muted px-2 py-1 font-mono text-xs"
									>
										{module.id}
									</code>
									<CopyButton text={module.id} label={messages.copyModuleID} class="shrink-0" />
								</div>
							</div>
						{/if}
						<div class="rounded-lg border bg-muted/30 p-3">
							<p class="text-xs font-medium">{messages.moduleAliases}</p>
							<p class="mt-1 mb-2 text-xs text-muted-foreground">
								{messages.useAliasesForDynamicValuesInAnyConfiguration}
							</p>
							<AliasHelper serverId={serverId || ''} moduleId={module?.id} showLabel />
						</div>
					</div>
				{/snippet}

				{#snippet banner()}
					{#if pendingPrompt}
						<div class="border-b border-amber-500/30 bg-amber-500/10 px-6 py-4">
							<div class="flex items-start gap-3">
								<KeyRound class="mt-0.5 size-5 shrink-0 text-amber-500" />
								<div class="min-w-0 flex-1">
									<p class="text-sm font-semibold">{pendingPrompt.title || messages.inputNeeded}</p>
									{#if pendingPrompt.message}
										<p class="mt-0.5 text-sm text-muted-foreground">{pendingPrompt.message}</p>
									{/if}
									<div class="mt-3 flex items-center gap-2">
										{#if pendingPrompt.kind === ModuleConfigFieldType.SELECT}
											<Select
												type="single"
												value={promptValue}
												onValueChange={(v) => (promptValue = v ?? '')}
											>
												<SelectTrigger class="w-64">
													{promptValue || messages.select}
												</SelectTrigger>
												<SelectContent>
													{#each pendingPrompt.options as opt (opt.value)}
														<SelectItem value={opt.value}>{opt.label || opt.value}</SelectItem>
													{/each}
												</SelectContent>
											</Select>
										{:else}
											<Input
												class="w-64"
												type={pendingPrompt.kind === ModuleConfigFieldType.PASSWORD
													? 'password'
													: 'text'}
												placeholder={pendingPrompt.placeholder}
												bind:value={promptValue}
												onkeydown={(e) => {
													if (e.key === 'Enter') submitPrompt();
												}}
											/>
										{/if}
										<Button
											size="sm"
											disabled={promptSubmitting || !promptValue}
											onclick={submitPrompt}
										>
											{#if promptSubmitting}
												<Loader2 class="size-4 animate-spin" />
											{:else}
												<Check class="size-4" />
											{/if}
											{messages.submit}
										</Button>
									</div>
								</div>
							</div>
						</div>
					{/if}

					{#if systemLocked}
						<div class="flex items-center gap-2 border-b bg-primary/4 px-6 py-2.5">
							<ShieldCheck class="size-4 shrink-0 text-primary" />
							<p class="text-xs text-muted-foreground">
								{#if configFields.length > 0}
									{messages.managedByDiscoPanelOnlyItsConfigurationNetworkSettings}
								{:else}
									{messages.managedByDiscoPanelOnlyNetworkSettingsAndResource}
								{/if}
							</p>
						</div>
					{/if}
				{/snippet}

				{#if activeSection === 'general'}
					<div class="space-y-6">
						<LabeledInput
							id="module-name"
							label={messages.moduleName}
							bind:value={name}
							placeholder={messages.enterModuleName}
							disabled={systemLocked}
							hint={messages.aUniqueIdentifierForThisModuleInstance}
						/>

						{#if activeTemplate?.certMountPath && !systemLocked}
							<div class="space-y-3">
								<h3 class="text-sm font-semibold">{messages.certificate}</h3>
								<div class="space-y-2">
									<Label for="module-cert">{messages.certificatePEM}</Label>
									<Textarea
										id="module-cert"
										bind:value={certPem}
										placeholder={messages.begincertificate}
										rows={4}
										class="font-mono text-xs"
									/>
								</div>
								<div class="space-y-2">
									<Label for="module-key">{messages.privateKeyPEM}</Label>
									<Textarea
										id="module-key"
										bind:value={keyPem}
										placeholder={messages.beginprivatekey}
										rows={4}
										class="font-mono text-xs"
									/>
								</div>
								{#if certPairIncomplete}
									<p class="text-xs text-destructive">
										{messages.pasteBothPartsTheCertificateAndThePrivate}
									</p>
								{/if}
								<p class="text-xs text-muted-foreground">
									{mode === 'create'
										? messages.optionalMountedIntoAsTlsCrtAndTls(activeTemplate.certMountPath)
										: messages.pasteANewPairToReplaceTheMounted}
								</p>
							</div>
						{/if}

						<div class="space-y-3">
							<h3 class="text-sm font-semibold">{messages.resourceLimits}</h3>
							<div class="grid gap-4 sm:grid-cols-2">
								<LabeledInput
									id="module-memory"
									label={messages.memoryMB}
									type="number"
									bind:value={memory}
									min={64}
									max={32768}
									hint={messages.minimum64MB}
								/>
								<LabeledInput
									id="module-cpu"
									label={messages.cpuLimitCores}
									type="number"
									bind:value={cpuLimit}
									min={0.1}
									max={16}
									step={0.1}
									hint={messages.fractionOfCPUCores}
								/>
							</div>
						</div>

						<div class="space-y-3">
							<h3 class="text-sm font-semibold">{messages.containerUser}</h3>
							<div class="grid gap-4 sm:grid-cols-2">
								<LabeledInput
									id="module-uid"
									label={messages.uid}
									bind:value={uid}
									placeholder={'{{host.uid}}'}
									class="font-mono"
									disabled={systemLocked}
									hint={messages.userIDOrAlias}
								/>
								<LabeledInput
									id="module-gid"
									label={messages.gid}
									bind:value={gid}
									placeholder={'{{host.gid}}'}
									class="font-mono"
									disabled={systemLocked}
									hint={messages.groupIDOrAlias}
								/>
							</div>
						</div>

						{#if systemLocked}
							<div class="space-y-3">
								<h3 class="text-sm font-semibold">{messages.lifecycleBehavior}</h3>
								<div class="flex items-start gap-2 rounded-lg border bg-card p-3">
									<ShieldCheck class="mt-0.5 size-4 shrink-0 text-muted-foreground" />
									<p class="text-xs text-muted-foreground">
										{messages.thisModuleRunsForTheWholePanelUse}
									</p>
								</div>
							</div>
						{:else}
							<div class="space-y-3">
								<h3 class="text-sm font-semibold">{messages.lifecycleBehavior}</h3>
								<div class="divide-y rounded-lg border bg-card">
									<label class="flex cursor-pointer items-center justify-between gap-4 p-3">
										<div>
											<span class="text-sm font-medium">{messages.autoStartLabel}</span>
											<p class="text-xs text-muted-foreground">
												{messages.automaticallyStartThisModuleWhenTheServerStarts}
											</p>
										</div>
										<Switch bind:checked={autoStart} />
									</label>
									<label class="flex cursor-pointer items-center justify-between gap-4 p-3">
										<div>
											<span class="text-sm font-medium">{messages.followServerLifecycle}</span>
											<p class="text-xs text-muted-foreground">
												{messages.stopThisModuleWhenTheServerStops}
											</p>
										</div>
										<Switch bind:checked={followServerLifecycle} />
									</label>
									<label class="flex cursor-pointer items-center justify-between gap-4 p-3">
										<div>
											<span class="text-sm font-medium">{messages.detachedMode}</span>
											<p class="text-xs text-muted-foreground">
												{messages.runIndependentlyOfTheServerLifecycle}
											</p>
										</div>
										<Switch bind:checked={detached} />
									</label>
								</div>
							</div>
						{/if}

						{#if mode === 'create'}
							<label
								class="flex cursor-pointer items-center justify-between gap-4 rounded-lg border border-primary/30 bg-primary/5 p-3"
							>
								<div>
									<span class="flex items-center gap-1.5 text-sm font-medium">
										<Play class="size-3.5" />
										{messages.startImmediately}
									</span>
									<p class="text-xs text-muted-foreground">
										{messages.launchTheModuleAsSoonAsItS}
									</p>
								</div>
								<Switch bind:checked={startImmediately} />
							</label>
						{/if}

						{#if module?.dataPath}
							<div class="space-y-2">
								<h3 class="text-sm font-semibold">{messages.dataPath}</h3>
								<div class="flex items-center gap-2 rounded-lg border bg-card p-3">
									<HardDrive class="size-4 shrink-0 text-muted-foreground" />
									<code class="min-w-0 flex-1 truncate font-mono text-xs">
										{module.dataPath}
									</code>
									<CopyButton
										text={module.dataPath}
										label={messages.copyDataPath}
										class="shrink-0"
									/>
								</div>
							</div>
						{/if}
					</div>
				{:else if activeSection === 'configuration'}
					<div class="space-y-6">
						{#each groupedConfigFields(configFields) as [group, fields] (group)}
							<div class="space-y-4">
								{#if group}
									<h3 class="text-sm font-semibold">{group}</h3>
								{/if}
								{#each fields as field (field.env)}
									{@const issue = configIssues[field.env]}
									{@const issueBorder =
										issue?.severity === ModuleConfigSeverity.DENY
											? 'border-destructive'
											: issue
												? 'border-status-warn'
												: ''}
									<div class="space-y-1.5">
										{#if field.type === ModuleConfigFieldType.BOOL}
											<label
												class="flex cursor-pointer items-center justify-between gap-4 rounded-lg border bg-card p-3"
											>
												<div>
													<span class="text-sm font-medium">{field.label || field.env}</span>
													{#if field.description}
														<p class="text-xs text-muted-foreground">{field.description}</p>
													{/if}
												</div>
												<Switch
													checked={configValues[field.env] === 'true'}
													onCheckedChange={(v) => (configValues[field.env] = v ? 'true' : 'false')}
												/>
											</label>
										{:else}
											<Label for={`cfg-${field.env}`}>
												{field.label || field.env}
												{#if field.required}
													<span class="text-destructive">*</span>
												{/if}
											</Label>
											{#if field.type === ModuleConfigFieldType.SELECT}
												<Select
													type="single"
													value={configValues[field.env]}
													onValueChange={(v) => {
														if (v) configValues[field.env] = v;
													}}
												>
													<SelectTrigger id={`cfg-${field.env}`} class={cn('w-full', issueBorder)}>
														<span class="truncate">
															{selectOptionLabel(field, configValues[field.env])}
														</span>
													</SelectTrigger>
													<SelectContent>
														{#each field.options as opt (opt.value)}
															<SelectItem value={opt.value}>{opt.label || opt.value}</SelectItem>
														{/each}
													</SelectContent>
												</Select>
											{:else if field.type === ModuleConfigFieldType.MULTILINE}
												<Textarea
													id={`cfg-${field.env}`}
													bind:value={configValues[field.env]}
													placeholder={field.placeholder}
													class={cn('font-mono', issueBorder)}
												/>
											{:else}
												<Input
													id={`cfg-${field.env}`}
													type={field.type === ModuleConfigFieldType.PASSWORD
														? 'password'
														: field.type === ModuleConfigFieldType.INT
															? 'number'
															: 'text'}
													bind:value={configValues[field.env]}
													placeholder={field.placeholder}
													class={cn('font-mono', issueBorder)}
												/>
											{/if}
										{/if}
										{#if issue}
											<p
												class={cn(
													'text-xs',
													issue.severity === ModuleConfigSeverity.DENY
														? 'text-destructive'
														: 'text-status-warn'
												)}
											>
												{issue.message}
											</p>
										{:else if field.description && field.type !== ModuleConfigFieldType.BOOL}
											<p class="text-xs text-muted-foreground">{field.description}</p>
										{/if}
									</div>
								{/each}
							</div>
						{/each}
					</div>
				{:else if activeSection === 'ports'}
					<CollectionSection
						count={ports.length}
						countLabel={messages.portsConfigured}
						addLabel={messages.addPort}
						onAdd={addPort}
						locked={systemLocked}
						emptyIcon={Network}
						emptyTitle={messages.noPortsConfigured}
						emptyDescription={messages.addPortsToExposeContainerServices}
					>
						<NetworkPortRowsEditor bind:ports locked={systemLocked} {serverHosts} />
					</CollectionSection>
				{:else if activeSection === 'environment'}
					<CollectionSection
						count={envVars.length}
						countLabel={messages.variablesDefined}
						addLabel={messages.addVariable}
						onAdd={addEnvVar}
						locked={systemLocked}
						emptyIcon={Variable}
						emptyTitle={messages.noEnvironmentVariables}
						emptyDescription={messages.addVariablesToConfigureTheContainer}
					>
						<KeyValueRowsEditor
							bind:rows={envVars}
							keyPlaceholder={messages.variablename}
							valuePlaceholder={messages.value}
							entryLabel={messages.variable}
							disabled={systemLocked}
						/>
					</CollectionSection>
				{:else if activeSection === 'volumes'}
					<CollectionSection
						count={volumes.length}
						countLabel={messages.volumesMounted}
						addLabel={messages.addVolume}
						onAdd={addVolume}
						locked={systemLocked}
						emptyIcon={HardDrive}
						emptyTitle={messages.noVolumesMounted}
						emptyDescription={messages.mountHostDirectoriesToPersistData}
					>
						<VolumeMountRowsEditor
							bind:volumes
							disabled={systemLocked}
							sourceRoots={() =>
								volumeSourceRoots({
									serverId,
									moduleId: mode === 'edit' ? module?.id : undefined
								})}
							targetRoots={mode === 'edit' && module
								? [containerRoot({ serverId, moduleId: module.id })]
								: []}
						/>
					</CollectionSection>
				{:else if activeSection === 'advanced'}
					<fieldset class="min-w-0 space-y-8" disabled={systemLocked}>
						<CollectionSection
							count={dependencies.length}
							title={messages.dependencies}
							description={messages.modulesThatMustBeRunningBeforeThisOne}
							addLabel={messages.add}
							addOutline
							onAdd={addDependency}
							addDisabled={serverModules.length === 0}
							emptyText={serverModules.length === 0
								? messages.noOtherModulesAvailableOnThisServer
								: messages.noDependenciesConfigured}
						>
							<div class="space-y-2">
								{#each dependencies as dep, i (i)}
									<div class="flex flex-wrap items-center gap-3 rounded-lg border bg-card p-3">
										<Select
											type="single"
											value={dep.moduleId}
											onValueChange={(v) => {
												if (v) dep.moduleId = v;
											}}
										>
											<SelectTrigger class="w-56">
												<span class="truncate">
													{serverModules.find((m) => m.id === dep.moduleId)?.name ||
														messages.selectModule}
												</span>
											</SelectTrigger>
											<SelectContent>
												{#each serverModules as mod (mod.id)}
													<SelectItem value={mod.id}>{mod.name}</SelectItem>
												{/each}
											</SelectContent>
										</Select>

										<label class="flex cursor-pointer items-center gap-2">
											<Checkbox bind:checked={dep.waitForHealthy} />
											<span class="text-sm">{messages.waitForHealthy}</span>
										</label>

										<div class="flex items-center gap-2">
											<Label class="text-sm whitespace-nowrap">{messages.timeoutS}</Label>
											<Input type="number" bind:value={dep.timeoutSeconds} class="w-24" />
										</div>

										<Button
											variant="ghost"
											size="icon"
											class="ml-auto size-8 text-muted-foreground hover:text-destructive"
											onclick={() => removeDependency(i)}
										>
											<Trash2 class="size-4" />
											<span class="sr-only">{messages.removeDependency}</span>
										</Button>
									</div>
								{/each}
							</div>
						</CollectionSection>

						<section class="space-y-3">
							<div>
								<h3 class="flex items-center gap-1.5 text-sm font-semibold">
									<Heart class="size-4" />
									{messages.healthCheck}
								</h3>
								<p class="mt-0.5 text-xs text-muted-foreground">
									{messages.configureHowTheModuleSHealthIsMonitored}
								</p>
							</div>

							<div class="grid gap-4 rounded-lg border bg-card p-4 sm:grid-cols-3">
								<LabeledInput
									id="module-hc-interval"
									label={messages.intervalSeconds}
									type="number"
									bind:value={healthCheckInterval}
									min={5}
									hint={messages.timeBetweenChecks}
								/>
								<LabeledInput
									id="module-hc-timeout"
									label={messages.timeoutSeconds}
									type="number"
									bind:value={healthCheckTimeout}
									min={1}
									hint={messages.maxWaitForResponse}
								/>
								<LabeledInput
									id="module-hc-retries"
									label={messages.retries}
									type="number"
									bind:value={healthCheckRetries}
									min={1}
									hint={messages.failuresBeforeUnhealthy}
								/>
							</div>
						</section>

						<section class="space-y-3">
							<div>
								<h3 class="text-sm font-semibold">{messages.initCommand}</h3>
								<p class="mt-0.5 text-xs text-muted-foreground">
									{messages.executeACommandInsideTheContainerAfterIt}
								</p>
							</div>

							<InitCommandFields
								bind:command={initCommand}
								bind:delay={initCommandDelay}
								bind:restartAfterInit
							/>
						</section>

						<section class="space-y-3">
							<div>
								<h3 class="text-sm font-semibold">{messages.logDriverLabel}</h3>
								<p class="mt-0.5 text-xs text-muted-foreground">
									{messages.configureTheDockerLoggingDriverForThisModule}
								</p>
							</div>

							<div class="rounded-lg border bg-card p-4">
								<LabeledInput
									id="module-log-driver"
									label={messages.logType}
									type="text"
									placeholder={messages.localDefault}
									bind:value={logDriver}
									hint={messages.leaveBlankToUseSystemDefault}
								/>
							</div>
						</section>

						<CollectionSection
							count={eventHooks.length}
							title={messages.eventHooks}
							description={messages.actionsToRunWhenSpecificEventsOccur}
							addLabel={messages.addHook}
							addOutline
							onAdd={addEventHook}
							emptyText={messages.noEventHooksConfigured}
						>
							<EventHookRowsEditor bind:hooks={eventHooks} />
						</CollectionSection>

						<CollectionSection
							count={metadata.length}
							title={messages.metadata}
							headingIcon={Info}
							description={messages.customKeyValuePairsForModuleConfiguration}
							addLabel={messages.addEntry}
							addOutline
							onAdd={addMetadataEntry}
							emptyText={messages.noMetadataEntries}
						>
							<KeyValueRowsEditor
								bind:rows={metadata}
								separator=":"
								keyClass="w-48"
								keyPlaceholder={messages.key}
								entryLabel={messages.entry}
							/>
						</CollectionSection>
					</fieldset>
				{/if}

				{#snippet footer()}
					{#if mode === 'create'}
						<Button variant="outline" onclick={backToTemplates}>{messages.back}</Button>
					{:else}
						<Button variant="outline" onclick={() => (open = false)}>{messages.cancel}</Button>
					{/if}
					<Button
						onclick={handleSubmit}
						disabled={submitting || !name.trim() || configDenyCount > 0}
					>
						{#if submitting}
							<Loader2 class="size-4 animate-spin" />
							{mode === 'create' ? messages.creating : messages.saving}
						{:else if mode === 'create'}
							<Check class="size-4" />
							{messages.createModule}
						{:else}
							<Save class="size-4" />
							{messages.saveChanges}
						{/if}
					</Button>
				{/snippet}
			</SectionedDialogLayout>
		{/if}
	</DialogContent>
</Dialog>

<ConfirmDialog
	bind:open={deleteTemplateOpen}
	title={messages.confirmDeleteTemplate}
	description={templateToDelete ? messages.removeTemplateWarning(templateToDelete.name) : ''}
	confirmLabel={messages.deleteTemplate}
	destructive
	onConfirm={confirmDeleteTemplate}
/>

<AlertDialog.Root
	open={warnings.length > 0}
	onOpenChange={(o) => {
		if (!o) handleWarningCancel();
	}}
>
	<AlertDialog.Content>
		<AlertDialog.Header>
			<AlertDialog.Title class="flex items-center gap-2">
				<AlertTriangle class="size-5 text-status-warn" />
				{messages.reviewWarnings}
			</AlertDialog.Title>
			<AlertDialog.Description>
				{messages.theFollowingIssuesWereDetectedYouCanStill}
			</AlertDialog.Description>
		</AlertDialog.Header>
		<div class="space-y-2 py-2">
			{#each warnings as warning (warning)}
				<div
					class="flex items-start gap-2 rounded-md border border-status-warn/30 bg-status-warn/10 p-3 text-sm text-status-warn"
				>
					<AlertTriangle class="mt-0.5 size-4 shrink-0" />
					<span>{warning}</span>
				</div>
			{/each}
		</div>
		<AlertDialog.Footer>
			<AlertDialog.Cancel onclick={handleWarningCancel}>{messages.goBack}</AlertDialog.Cancel>
			<AlertDialog.Action onclick={handleWarningProceed}>
				{mode === 'create' ? messages.createAnyway : messages.saveAnyway}
			</AlertDialog.Action>
		</AlertDialog.Footer>
	</AlertDialog.Content>
</AlertDialog.Root>
