<script lang="ts">
	import { messages } from '$lib/i18n';
	import { untrack } from 'svelte';
	import { Button } from '$lib/components/ui/button';
	import { Input } from '$lib/components/ui/input';
	import { Label } from '$lib/components/ui/label';
	import { Switch } from '$lib/components/ui/switch';
	import { Textarea } from '$lib/components/ui/textarea';
	import { Dialog, DialogContent } from '$lib/components/ui/dialog';
	import { Checkbox } from '$lib/components/ui/checkbox';
	import AliasHelper from '$lib/components/ui/AliasHelper.svelte';
	import {
		CollectionSection,
		EnumSelect,
		EventHookRowsEditor,
		InitCommandFields,
		KeyValueRowsEditor,
		LabeledInput,
		NetworkPortRowsEditor,
		SectionedDialogLayout,
		VolumeMountRowsEditor
	} from '$lib/components/app';
	import { rpcClient, rpcErrorMessage } from '$lib/api/rpc-client';
	import { notify } from '$lib/stores/activity.svelte';
	import {
		ModuleConfigFieldSchema,
		ModuleConfigFieldType,
		ModuleConfigFieldTypeSchema,
		ModuleConfigOptionSchema,
		ModuleConfigSeverity,
		ModuleConfigSeveritySchema,
		ModuleEventHookSchema,
		ModuleTemplateSchema,
		NetworkPortSchema,
		VolumeMountSchema,
		type ModuleConfigField,
		type ModuleEventHook,
		type NetworkPort,
		type ModuleTemplate,
		type VolumeMount
	} from '$lib/proto/discopanel/v1/storage_pb';
	import { create, clone } from '@bufbuild/protobuf';
	import {
		dropEmptyPorts,
		kvToMap,
		mapToKv,
		newHook,
		newPort,
		trimVolumes
	} from '$lib/module-form';
	import type { KvRow } from '$lib/module-form';
	import { volumeSourceRoots } from '$lib/components/files/picker-roots';
	import {
		Loader2,
		Plus,
		SlidersHorizontal,
		Trash2,
		FileText,
		Container,
		Network,
		Variable,
		HardDrive,
		Wrench
	} from '@lucide/svelte';

	interface Props {
		open: boolean;
		mode?: 'create' | 'edit';
		template?: ModuleTemplate;
		onSuccess: () => void;
	}

	type ConfigSection =
		| 'basic'
		| 'docker'
		| 'fields'
		| 'ports'
		| 'environment'
		| 'volumes'
		| 'advanced';

	let { open = $bindable(), mode = 'create', template, onSuccess }: Props = $props();

	let submitting = $state(false);
	let activeSection = $state<ConfigSection>('basic');

	let name = $state('');
	let description = $state('');
	let dockerImage = $state('');
	let certMountPath = $state('');
	let healthCheckPath = $state('');
	let healthCheckPort = $state(0);
	let requiresServer = $state(true);
	let supportsProxy = $state(true);
	let icon = $state('');
	let category = $state('');
	let documentation = $state('');
	let defaultUid = $state('');
	let defaultGid = $state('');
	let defaultSecurityOpt = $state('');
	let defaultInitCommand = $state('');
	let defaultInitCommandDelay = $state(0);
	let defaultRestartAfterInit = $state(false);
	let envVars = $state<KvRow[]>([]);
	let volumes = $state<VolumeMount[]>([]);
	let ports = $state<NetworkPort[]>([]);
	let suggestedDependencies = $state('');
	let defaultHooks = $state<ModuleEventHook[]>([]);
	let metadata = $state<KvRow[]>([]);
	let configFields = $state<ModuleConfigField[]>([]);

	const navItems: {
		id: ConfigSection;
		label: string;
		title: string;
		desc: string;
		icon: typeof FileText;
	}[] = [
		{
			id: 'basic',
			label: messages.basicInfo,
			title: messages.basicInformation,
			desc: messages.templateNameDescriptionAndAppearance,
			icon: FileText
		},
		{
			id: 'docker',
			label: messages.docker,
			title: messages.dockerConfiguration,
			desc: messages.containerImageHealthCheckAndBehavior,
			icon: Container
		},
		{
			id: 'fields',
			label: messages.configFields,
			title: messages.configFields,
			desc: messages.typedInputsShownWhenCreatingInstances,
			icon: SlidersHorizontal
		},
		{
			id: 'ports',
			label: messages.ports,
			title: messages.portConfiguration,
			desc: messages.defaultPortMappingsForTheContainer,
			icon: Network
		},
		{
			id: 'environment',
			label: messages.environment,
			title: messages.environmentVariables,
			desc: messages.defaultEnvironmentVariablesForNewInstances,
			icon: Variable
		},
		{
			id: 'volumes',
			label: messages.volumes,
			title: messages.volumeMounts,
			desc: messages.defaultVolumeMountsForNewInstances,
			icon: HardDrive
		},
		{
			id: 'advanced',
			label: messages.advanced,
			title: messages.advancedSettings,
			desc: messages.dependenciesHooksInitCommandAndMetadata,
			icon: Wrench
		}
	];

	let activeItem = $derived(navItems.find((item) => item.id === activeSection) ?? navItems[0]);

	const addEnvVar = () => (envVars = [...envVars, { key: '', value: '' }]);
	const addVolume = () => (volumes = [...volumes, create(VolumeMountSchema, {})]);
	const addPort = () => (ports = [...ports, newPort(supportsProxy)]);
	const addDefaultHook = () => (defaultHooks = [...defaultHooks, newHook()]);
	const addMetadataEntry = () => (metadata = [...metadata, { key: '', value: '' }]);

	function addConfigField() {
		configFields = [
			...configFields,
			create(ModuleConfigFieldSchema, {
				type: ModuleConfigFieldType.STRING,
				severity: ModuleConfigSeverity.WARN
			})
		];
	}

	function removeConfigField(index: number) {
		configFields = configFields.filter((_, i) => i !== index);
	}

	function addFieldOption(field: ModuleConfigField) {
		field.options = [...field.options, create(ModuleConfigOptionSchema, {})];
	}

	function removeFieldOption(field: ModuleConfigField, index: number) {
		field.options = field.options.filter((_, i) => i !== index);
	}

	const FIELD_TYPE_OPTIONS: ModuleConfigFieldType[] = [
		ModuleConfigFieldType.STRING,
		ModuleConfigFieldType.PASSWORD,
		ModuleConfigFieldType.INT,
		ModuleConfigFieldType.BOOL,
		ModuleConfigFieldType.SELECT,
		ModuleConfigFieldType.MULTILINE
	];

	const FIELD_SEVERITY_OPTIONS: ModuleConfigSeverity[] = [
		ModuleConfigSeverity.WARN,
		ModuleConfigSeverity.DENY
	];

	// Allow regex validation only on text field types
	function fieldSupportsRegex(type: ModuleConfigFieldType): boolean {
		return (
			type === ModuleConfigFieldType.STRING ||
			type === ModuleConfigFieldType.PASSWORD ||
			type === ModuleConfigFieldType.MULTILINE
		);
	}

	// Snapshot template on open so reloads preserve edits
	$effect(() => {
		if (open) {
			untrack(() => {
				if (mode === 'edit' && template) {
					loadTemplateData(template);
				} else if (mode === 'create') {
					resetForm();
				}
			});
		} else {
			resetForm();
		}
	});

	function loadTemplateData(t: ModuleTemplate) {
		name = t.name;
		description = t.description;
		dockerImage = t.dockerImage;
		certMountPath = t.certMountPath;
		healthCheckPath = t.healthCheckPath;
		healthCheckPort = t.healthCheckPort;
		requiresServer = t.requiresServer;
		supportsProxy = t.supportsProxy;
		icon = t.icon;
		category = t.category;
		documentation = t.documentation;
		defaultUid = t.defaultUid;
		defaultGid = t.defaultGid;
		defaultSecurityOpt = t.defaultSecurityOpt.join(', ');
		defaultInitCommand = t.defaultInitCommand;
		defaultInitCommandDelay = t.defaultInitCommandDelay;
		defaultRestartAfterInit = t.defaultRestartAfterInit;

		envVars = mapToKv(t.defaultEnv);
		volumes = t.defaultVolumes.map((v) => clone(VolumeMountSchema, v));
		ports = t.ports.map((p) => clone(NetworkPortSchema, p));
		configFields = t.configFields.map((f) => clone(ModuleConfigFieldSchema, f));
		suggestedDependencies = t.suggestedDependencies.join(', ');
		defaultHooks = t.defaultHooks.map((h) => clone(ModuleEventHookSchema, h));

		metadata = mapToKv(t.metadata);
		activeSection = 'basic';
	}

	// Seed form with default create-mode template values
	function resetForm() {
		loadTemplateData(create(ModuleTemplateSchema, { requiresServer: true, supportsProxy: true }));
	}

	async function handleSubmit() {
		if (!name.trim() || !dockerImage.trim()) return;

		submitting = true;
		try {
			const validPorts = dropEmptyPorts(ports);
			const validFields = configFields.filter((f) => f.env.trim());
			const droppedFields = configFields.length - validFields.length;
			if (droppedFields > 0) {
				notify.warning(messages.ignoredFields(droppedFields));
			}
			for (const f of validFields) {
				f.env = f.env.trim();
				f.options = f.options.filter((o) => o.value.trim());
			}
			const payload = {
				name: name.trim(),
				description: description.trim(),
				dockerImage: dockerImage.trim(),
				certMountPath: certMountPath.trim(),
				configFields: validFields,
				defaultEnv: kvToMap(envVars),
				defaultVolumes: trimVolumes(volumes),
				healthCheckPath: healthCheckPath.trim(),
				healthCheckPort,
				requiresServer,
				supportsProxy,
				icon: icon.trim(),
				category: category.trim(),
				documentation: documentation.trim(),
				ports: validPorts,
				suggestedDependencies: suggestedDependencies.trim()
					? suggestedDependencies
							.split(',')
							.map((s) => s.trim())
							.filter((s) => s)
					: [],
				defaultHooks,
				metadata: kvToMap(metadata),
				defaultUid,
				defaultGid,
				defaultSecurityOpt: defaultSecurityOpt.trim()
					? defaultSecurityOpt
							.split(',')
							.map((s) => s.trim())
							.filter((s) => s)
					: [],
				defaultInitCommand,
				defaultInitCommandDelay,
				defaultRestartAfterInit
			};

			if (mode === 'edit' && template) {
				await rpcClient.module.updateModuleTemplate({ id: template.id, ...payload });
				notify.success(messages.templateUpdated(name));
			} else {
				await rpcClient.module.createModuleTemplate(payload);
				notify.success(messages.templateCreated(name));
			}

			open = false;
			onSuccess();
		} catch (error) {
			notify.error(
				messages.failedToTemplate({ mode, value2: rpcErrorMessage(error, messages.unknownError) })
			);
		} finally {
			submitting = false;
		}
	}
</script>

<Dialog bind:open>
	<DialogContent
		class="flex h-[92dvh]! w-[calc(100vw-1rem)]! max-w-4xl! flex-col gap-0! overflow-hidden p-0! sm:h-[85vh]! sm:w-[95vw]!"
		showCloseButton={false}
	>
		<SectionedDialogLayout
			bind:activeSection
			{navItems}
			title={activeItem.title}
			description={activeItem.desc}
			onclose={() => (open = false)}
		>
			{#snippet sidebarHeader()}
				<div class="border-b px-5 py-4">
					<p class="stat-label">{messages.customTemplate}</p>
					<h3 class="mt-1 truncate text-sm font-semibold">
						{name || (mode === 'create' ? messages.newTemplate : messages.editTemplate)}
					</h3>
				</div>
			{/snippet}

			{#snippet sidebarFooter()}
				<div class="border-t p-3">
					<div class="rounded-lg border bg-card p-3">
						<p class="text-sm font-medium">{messages.templateAliases}</p>
						<p class="mt-1 mb-3 text-xs text-muted-foreground">
							{messages.useAliasesForDynamicValuesInAnyConfiguration}
						</p>
						<AliasHelper showLabel />
					</div>
				</div>
			{/snippet}

			{#if activeSection === 'basic'}
				<div class="space-y-4 sm:space-y-6">
					<LabeledInput
						id="tpl-name"
						label={messages.templateName}
						bind:value={name}
						placeholder={messages.myCustomModule}
						hint={messages.aDescriptiveNameForThisModuleTemplate}
					/>

					<div class="space-y-2">
						<Label for="tpl-description">{messages.description}</Label>
						<Textarea
							id="tpl-description"
							bind:value={description}
							placeholder={messages.whatDoesThisModuleDoDescribeItsPurpose}
							rows={4}
						/>
					</div>

					<div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
						<LabeledInput
							id="tpl-category"
							label={messages.category}
							bind:value={category}
							placeholder={messages.monitoringMapsVoice}
							hint={messages.groupSimilarTemplates}
						/>
						<div class="space-y-2">
							<Label for="tpl-icon">{messages.icon}</Label>
							<Input id="tpl-icon" bind:value={icon} placeholder="chart-bar, map, microphone..." />
							<p class="text-xs text-muted-foreground">
								{messages.lucideIconNameFrom}
								<a
									href="https://lucide.dev"
									target="_blank"
									rel="noopener noreferrer"
									class="underline underline-offset-2 hover:text-foreground">{messages.lucideDev}</a
								>
							</p>
						</div>
					</div>
				</div>
			{:else if activeSection === 'docker'}
				<div class="space-y-4 sm:space-y-6">
					<LabeledInput
						id="tpl-image"
						label={messages.dockerImageRequired}
						bind:value={dockerImage}
						placeholder={messages.nginxLatestRedisAlpineMyregistryMyimageV1}
						class="font-mono"
						hint={messages.theDockerImageToPullAndRunFor}
					/>

					<LabeledInput
						id="tpl-cert-mount"
						label={messages.certificateMountPath}
						bind:value={certMountPath}
						placeholder="/etc/certs"
						class="font-mono"
						hint={messages.optionalPathInsideTheContainerWhereAnInstance}
					/>

					<div class="rounded-lg border bg-card">
						<div class="border-b px-4 py-3">
							<span class="stat-label">{messages.healthCheck}</span>
							<p class="mt-1 text-xs text-muted-foreground">
								{messages.configureHowToVerifyTheContainerIsHealthy}
							</p>
						</div>
						<div class="grid grid-cols-1 gap-4 p-3 sm:grid-cols-2 sm:p-4">
							<LabeledInput
								id="tpl-hc-path"
								label={messages.healthCheckPath}
								bind:value={healthCheckPath}
								placeholder="/health or /api/status"
								hint={messages.httpEndpointToCheck}
							/>
							<LabeledInput
								id="tpl-hc-port"
								label={messages.healthCheckPort}
								type="number"
								bind:value={healthCheckPort}
								min={0}
								max={65535}
								hint={messages.text0UseFirstConfiguredPort}
							/>
						</div>
					</div>

					<div class="rounded-lg border bg-card">
						<div class="border-b px-4 py-3">
							<span class="stat-label">{messages.containerUser}</span>
							<p class="mt-1 text-xs text-muted-foreground">
								{messages.defaultUIDGIDForTheContainerProcess}
							</p>
						</div>
						<div class="grid grid-cols-1 gap-4 p-3 sm:grid-cols-2 sm:p-4">
							<LabeledInput
								id="tpl-uid"
								label={messages.defaultUID}
								bind:value={defaultUid}
								placeholder={'{{host.uid}}'}
								class="font-mono"
								hint={messages.userIDOrAlias}
							/>
							<LabeledInput
								id="tpl-gid"
								label={messages.defaultGID}
								bind:value={defaultGid}
								placeholder={'{{host.gid}}'}
								class="font-mono"
								hint={messages.groupIDOrAlias}
							/>
						</div>
					</div>

					<div class="rounded-lg border bg-card">
						<div class="border-b px-4 py-3">
							<span class="stat-label">{messages.securityOptions}</span>
							<p class="mt-1 text-xs text-muted-foreground">
								{messages.dockerSecurityOptionsAppliedToTheContainer}
							</p>
						</div>
						<div class="p-3 sm:p-4">
							<LabeledInput
								id="tpl-secopt"
								label={messages.securityOptions}
								bind:value={defaultSecurityOpt}
								placeholder={messages.seccompUnconfinedApparmorUnconfined}
								class="font-mono"
								hint={messages.commaSeparatedEGForContainersThatNeed}
							/>
						</div>
					</div>

					<div class="space-y-3">
						<span class="stat-label">{messages.behaviorFlags}</span>
						<label
							class="flex cursor-pointer items-center justify-between gap-3 rounded-lg border bg-card p-3 transition-colors hover:bg-accent/50 sm:gap-4 sm:p-4"
						>
							<div class="space-y-0.5">
								<span class="text-sm font-medium">{messages.requiresServer}</span>
								<p class="text-xs text-muted-foreground">
									{messages.thisModuleMustBeAttachedToAGame}
								</p>
							</div>
							<Switch bind:checked={requiresServer} />
						</label>
						<label
							class="flex cursor-pointer items-center justify-between gap-3 rounded-lg border bg-card p-3 transition-colors hover:bg-accent/50 sm:gap-4 sm:p-4"
						>
							<div class="space-y-0.5">
								<span class="text-sm font-medium">{messages.supportsProxy}</span>
								<p class="text-xs text-muted-foreground">
									{messages.canBeAccessedThroughTheServerSProxy}
								</p>
							</div>
							<Switch bind:checked={supportsProxy} />
						</label>
					</div>
				</div>
			{:else if activeSection === 'fields'}
				<CollectionSection
					count={configFields.length}
					countLabel={messages.fieldsDefined}
					description={messages.fieldsRenderAsAFormAndValidateInstance}
					addLabel={messages.addField}
					onAdd={addConfigField}
					emptyIcon={SlidersHorizontal}
					emptyTitle={messages.noConfigFieldsDefined}
					emptyDescription={messages.addTypedInputsSoInstancesGetAReal}
				>
					<div class="space-y-3">
						{#each configFields as field, i (i)}
							<div class="space-y-4 rounded-lg border bg-card p-3 sm:p-4">
								<div class="flex items-center justify-between">
									<span class="stat-label">{messages.field} {i + 1}</span>
									<Button
										variant="ghost"
										size="icon"
										onclick={() => removeConfigField(i)}
										class="size-7 text-muted-foreground hover:text-destructive"
									>
										<Trash2 class="size-4" />
									</Button>
								</div>

								<div class="grid grid-cols-1 gap-4 sm:grid-cols-3">
									<div class="space-y-2">
										<Label>{messages.envVariable}</Label>
										<Input
											bind:value={field.env}
											placeholder={messages.secretkey}
											class="font-mono"
										/>
									</div>
									<div class="space-y-2">
										<Label>{messages.labelLabel}</Label>
										<Input bind:value={field.label} placeholder={messages.agentSecretKey} />
									</div>
									<div class="space-y-2">
										<Label>{messages.type}</Label>
										<EnumSelect
											schema={ModuleConfigFieldTypeSchema}
											options={FIELD_TYPE_OPTIONS}
											bind:value={field.type}
										/>
									</div>
								</div>

								<div class="space-y-2">
									<Label>{messages.description}</Label>
									<Input
										bind:value={field.description}
										placeholder={messages.helpTextShownUnderTheInput}
									/>
								</div>

								<div class="grid grid-cols-1 gap-4 sm:grid-cols-3">
									<div class="space-y-2">
										<Label>{messages.defaultValue}</Label>
										<Input
											bind:value={field.defaultValue}
											placeholder={messages.valueOrWithAlias('{{alias}}')}
											class="font-mono"
										/>
									</div>
									<div class="space-y-2">
										<Label>{messages.placeholder}</Label>
										<Input bind:value={field.placeholder} placeholder={messages.inputHint} />
									</div>
									<div class="space-y-2">
										<Label>{messages.group}</Label>
										<Input bind:value={field.group} placeholder={messages.optionalSectionHeading} />
									</div>
								</div>

								<div class="flex flex-wrap items-end gap-x-4 gap-y-3">
									<label class="flex cursor-pointer items-center gap-2 pb-2">
										<Checkbox bind:checked={field.required} />
										<span class="text-sm">{messages.required}</span>
									</label>
									{#if field.required}
										<div class="w-full space-y-2 sm:w-auto">
											<Label>{messages.requiredUnless}</Label>
											<Input
												bind:value={field.requiredUnless}
												placeholder={messages.otherenvkey}
												class="font-mono sm:w-48"
											/>
										</div>
									{/if}
									<div class="w-full space-y-2 sm:w-auto">
										<Label>{messages.onViolation}</Label>
										<EnumSelect
											schema={ModuleConfigSeveritySchema}
											options={FIELD_SEVERITY_OPTIONS}
											bind:value={field.severity}
											class="w-full sm:w-40"
										/>
									</div>
								</div>

								{#if field.type === ModuleConfigFieldType.INT}
									<div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
										<div class="space-y-2">
											<Label>{messages.minimum}</Label>
											<Input
												type="number"
												value={field.min ?? ''}
												oninput={(e) => {
													const v = e.currentTarget.value;
													field.min = v === '' ? undefined : Number(v);
												}}
												placeholder={messages.noMinimum}
											/>
										</div>
										<div class="space-y-2">
											<Label>{messages.maximum}</Label>
											<Input
												type="number"
												value={field.max ?? ''}
												oninput={(e) => {
													const v = e.currentTarget.value;
													field.max = v === '' ? undefined : Number(v);
												}}
												placeholder={messages.noMaximum}
											/>
										</div>
									</div>
								{/if}

								{#if fieldSupportsRegex(field.type)}
									<div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
										<div class="space-y-2">
											<Label>{messages.patternRE2}</Label>
											<Input bind:value={field.regex} placeholder="^[0-9]+$" class="font-mono" />
										</div>
										<div class="space-y-2">
											<Label>{messages.patternMessage}</Label>
											<Input
												bind:value={field.regexMessage}
												placeholder={messages.shownWhenThePatternFails}
											/>
										</div>
									</div>
								{/if}

								{#if field.type === ModuleConfigFieldType.SELECT}
									<div class="space-y-2">
										<div class="flex flex-wrap items-center justify-between gap-2">
											<Label>{messages.options}</Label>
											<Button variant="outline" size="sm" onclick={() => addFieldOption(field)}>
												<Plus class="size-4" />
												{messages.addOption}
											</Button>
										</div>
										{#if field.options.length > 0}
											<div class="space-y-2">
												{#each field.options as opt, oi (oi)}
													<div class="flex flex-col gap-2 sm:flex-row sm:items-center">
														<Input
															bind:value={opt.value}
															placeholder={messages.storedValue}
															class="font-mono sm:w-48"
														/>
														<Input
															bind:value={opt.label}
															placeholder={messages.displayLabel}
															class="w-full flex-1"
														/>
														<Button
															variant="ghost"
															size="icon"
															onclick={() => removeFieldOption(field, oi)}
															class="size-7 shrink-0 self-end text-muted-foreground hover:text-destructive sm:self-auto"
														>
															<Trash2 class="size-4" />
														</Button>
													</div>
												{/each}
											</div>
										{:else}
											<p class="text-xs text-muted-foreground">
												{messages.selectFieldsNeedAtLeastOneOption}
											</p>
										{/if}
									</div>
								{/if}
							</div>
						{/each}
					</div>
				</CollectionSection>
			{:else if activeSection === 'ports'}
				<CollectionSection
					count={ports.length}
					countLabel={messages.portsConfigured}
					description={messages.hostPort0AutoAllocateWhenCreatingModule}
					addLabel={messages.addPort}
					onAdd={addPort}
					emptyIcon={Network}
					emptyTitle={messages.noPortsConfigured}
					emptyDescription={messages.addPortsToExposeContainerServices}
				>
					<NetworkPortRowsEditor bind:ports showRouting={false} />
				</CollectionSection>
			{:else if activeSection === 'environment'}
				<CollectionSection
					count={envVars.length}
					countLabel={messages.variablesDefined}
					description={messages.useTemplateAliasesLikeForDynamicWithAlias('{{server.data_path}}')}
					addLabel={messages.addVariable}
					onAdd={addEnvVar}
					emptyIcon={Variable}
					emptyTitle={messages.noEnvironmentVariables}
					emptyDescription={messages.addDefaultVariablesForContainerConfiguration}
				>
					<KeyValueRowsEditor
						bind:rows={envVars}
						keyPlaceholder={messages.variablename}
						valuePlaceholder={'value or {{alias}}'}
						entryLabel={messages.variable}
					/>
				</CollectionSection>
			{:else if activeSection === 'volumes'}
				<CollectionSection
					count={volumes.length}
					countLabel={messages.volumesConfigured}
					description={messages.useTemplateAliasesLikeForDynamicWithAliasText(
						'{{module.data_path}}'
					)}
					addLabel={messages.addVolume}
					onAdd={addVolume}
					emptyIcon={HardDrive}
					emptyTitle={messages.noVolumesConfigured}
					emptyDescription={messages.mountHostDirectoriesForPersistentData}
				>
					<VolumeMountRowsEditor
						bind:volumes
						sourcePlaceholder={'/host/path or {{alias}}'}
						sourceRoots={() => volumeSourceRoots({})}
						targetRoots={[]}
					/>
				</CollectionSection>
			{:else if activeSection === 'advanced'}
				<div class="space-y-5 sm:space-y-8">
					<div class="space-y-3">
						<div>
							<h3 class="text-sm font-medium">{messages.suggestedDependencies}</h3>
							<p class="mt-0.5 text-xs text-muted-foreground">
								{messages.templateIDsThisModuleCommonlyNeedsCommaSeparated}
							</p>
						</div>
						<Input
							bind:value={suggestedDependencies}
							placeholder={messages.redisMysqlPrometheus}
							class="w-full font-mono sm:max-w-xl"
						/>
					</div>

					<CollectionSection
						count={defaultHooks.length}
						title={messages.defaultEventHooks}
						description={messages.preConfiguredHooksForServerLifecycleEvents}
						addLabel={messages.addHook}
						addOutline
						onAdd={addDefaultHook}
						emptyText={messages.noDefaultEventHooksConfigured}
					>
						<EventHookRowsEditor bind:hooks={defaultHooks} />
					</CollectionSection>

					<div class="space-y-3">
						<div>
							<h3 class="text-sm font-medium">{messages.defaultInitCommand}</h3>
							<p class="mt-0.5 text-xs text-muted-foreground">
								{messages.commandToExecInsideTheContainerAfterIt}
							</p>
						</div>

						<InitCommandFields
							bind:command={defaultInitCommand}
							bind:delay={defaultInitCommandDelay}
							bind:restartAfterInit={defaultRestartAfterInit}
						/>
					</div>

					<CollectionSection
						count={metadata.length}
						title={messages.defaultMetadata}
						description={messages.customKeyValuePairsForNotesInstructionsOr}
						addLabel={messages.addEntry}
						addOutline
						onAdd={addMetadataEntry}
						emptyText={messages.noMetadataEntries}
					>
						<KeyValueRowsEditor
							bind:rows={metadata}
							separator=":"
							keyClass="w-full sm:w-48"
							keyPlaceholder={messages.key}
							entryLabel={messages.entry}
						/>
					</CollectionSection>

					<div class="space-y-3">
						<div>
							<h3 class="text-sm font-medium">{messages.documentation}</h3>
							<p class="mt-0.5 text-xs text-muted-foreground">
								{messages.usageInstructionsConfigurationNotesOrHelpfulInformation}
							</p>
						</div>
						<Textarea
							bind:value={documentation}
							placeholder={messages.gettingStartedDescribeHowToConfigureAndUse}
							rows={6}
							class="font-mono"
						/>
					</div>
				</div>
			{/if}

			{#snippet footer()}
				<Button variant="outline" onclick={() => (open = false)} class="flex-1 sm:flex-none">
					{messages.cancel}
				</Button>
				<Button
					onclick={handleSubmit}
					disabled={!name.trim() || !dockerImage.trim() || submitting}
					class="min-w-30 flex-1 sm:flex-none"
				>
					{#if submitting}
						<Loader2 class="size-4 animate-spin" />
						{mode === 'create' ? messages.creating : messages.saving}
					{:else}
						{mode === 'create' ? messages.createTemplate : messages.saveChanges}
					{/if}
				</Button>
			{/snippet}
		</SectionedDialogLayout>
	</DialogContent>
</Dialog>
