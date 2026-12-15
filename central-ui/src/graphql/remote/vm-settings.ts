import { FieldTypes, type ConfigYaml, type ConfigYamlField, type EffectiveConfig } from '@odigos/ui-kit/types';

// A VM agent serves its configuration as one JSON document (`config`, the shape of its config.yaml) and takes it back
// whole (`updateConfig`), but no schema of its fields. The kit's Settings page renders a schema (`configYamls`) over a
// config, so this file keeps the VM's schema: the settings Central may change, at their paths in config.yaml, with the
// agent's own help text (vm-agent `config.ConfigFieldDoc`). A field the agent doesn't report is left out, so an older
// agent shows only what it has. Left out on purpose: the Central connection, ports, pprof, and settings for odictl's
// own views (trace viewer, events, symbols).

type Kind = 'toggle' | 'number' | 'text' | 'list' | 'map' | readonly string[];

interface VmSetting {
  path: string;
  label: string;
  description: string;
  kind: Kind;
  placeholder?: string;
  /** What the agent does when the setting is unset (null or empty); the page shows it as that value. */
  unset?: string | boolean;
}

const LOG_LEVELS = ['debug', 'info', 'warn', 'error'] as const;
const RESTART_NOTE = 'Takes effect after "systemctl daemon-reload" and a restart of odigos-vmagent.';

export const VM_SETTINGS_SECTIONS: { name: string; displayName: string; settings: VmSetting[] }[] = [
  {
    name: 'general',
    displayName: 'General',
    settings: [
      { path: 'logging.log_level', label: 'Agent log level', description: 'Minimum level the agent logs.', kind: LOG_LEVELS },
      { path: 'logging.log_format', label: 'Agent log format', description: 'Format of the agent logs.', kind: ['console', 'json'] },
      { path: 'logging.log_rotation.file_level', label: 'Log file level', description: 'Minimum level written to the agent log file.', kind: LOG_LEVELS },
      { path: 'logging.log_rotation.max_size_mb', label: 'Log file max size (MB)', description: 'Size at which the log file is rotated.', kind: 'number' },
      { path: 'logging.log_rotation.max_backups', label: 'Log files kept', description: 'Most rotated log files to keep.', kind: 'number' },
      { path: 'logging.log_rotation.max_age_days', label: 'Log file max age (days)', description: 'Days to keep rotated log files.', kind: 'number' },
      { path: 'logging.log_rotation.compress', label: 'Compress old log files', description: 'Gzip the rotated log files.', kind: 'toggle' },
    ],
  },
  {
    name: 'instrumentation',
    displayName: 'Instrumentation',
    settings: [
      {
        path: 'instrumentation_controller.automatic_rollout_enabled',
        label: 'Automatic rollout',
        description:
          'Let the agent restart systemd units or recreate Docker containers when it applies or removes instrumentation. When off, the agent writes the change and it takes effect when you restart the service.',
        kind: 'toggle',
      },
      {
        path: 'instrumentation_controller.allow_concurrent_agents',
        label: 'Allow other agents',
        description: 'Instrument processes that already run another instrumentation agent.',
        kind: 'toggle',
      },
      {
        path: 'instrumentation_controller.match_cmdline_threshold_percent',
        label: 'Command line match threshold (%)',
        description: 'How closely a process command line must match after a restart (0–100) to count as the same source. Default 85.',
        kind: 'number',
      },
      {
        path: 'instrumentation_controller.dynamic_loader_match_threshold_percent',
        label: 'Dynamic loader match threshold (%)',
        description: 'How closely a command line must match for dynamic-loader instrumentation (0–100). Default 85.',
        kind: 'number',
      },
      {
        path: 'instrumentation_controller.ebpf_log_capture.enabled',
        label: 'eBPF log capture',
        description: 'Capture logs with eBPF, correlated to the active span. Needs a kernel with BPF ring buffer support; without it, the agent keeps the file-based logs pipeline.',
        kind: 'toggle',
      },
      {
        path: 'instrumentation_controller.python_ebpf.enabled',
        label: 'Python eBPF',
        description: 'Trace Python with python-ebpf, which attaches to the running interpreter with no restart, instead of python-enterprise (systemd) or OBI.',
        kind: 'toggle',
      },
      {
        path: 'instrumentation_controller.java_instrumentation.use_dynamic_attach',
        label: 'Java dynamic attach',
        description: 'Attach to running JVMs. When off, the agent restarts the service with -javaagent instead. Turn it off when the agent runs as a different user than the JVM.',
        kind: 'toggle',
      },
      {
        path: 'instrumentation_controller.java_instrumentation.attach_method',
        label: 'Java attach method',
        description:
          "How dynamic attach reaches a JVM owned by another user. jattach switches to the JVM's user (needs CAP_SETUID and CAP_SETGID); ptrace injects the attach (needs only CAP_SYS_PTRACE, amd64 only); auto picks by the agent's capabilities.",
        kind: ['auto', 'jattach', 'ptrace'],
        unset: 'auto',
      },
      { path: 'instrumentation_controller.java_instrumentation.jvm_metrics_enabled', label: 'JVM metrics', description: 'Collect JVM runtime metrics. On by default.', kind: 'toggle', unset: true },
      {
        path: 'instrumentation_controller.java_instrumentation.disabled_instrumentations',
        label: 'Disabled Java instrumentations',
        description: 'Java instrumentation names to turn off.',
        kind: 'list',
      },
      {
        path: 'instrumentation_controller.obi.java_agent_enabled',
        label: 'OBI Java TLS agent',
        description: 'Let OBI attach its Java TLS agent to HotSpot processes. Default on.',
        kind: 'toggle',
      },
      {
        path: 'instrumentation_controller.obi.protocols',
        label: 'OBI protocol parsers',
        description: "Parsers to run on TCP traffic OBI doesn't decode, out of corba, fix, hl7 and sip. Empty: all of them; none: off.",
        kind: 'list',
      },
      {
        path: 'instrumentation_controller.obi.tcp_buffer_size',
        label: 'OBI TCP buffer size (bytes)',
        description: 'Bytes of each TCP request and response OBI captures for protocol decoding. 0 uses 4096.',
        kind: 'number',
      },
    ],
  },
  {
    name: 'discovery',
    displayName: 'Process discovery',
    settings: [
      { path: 'process_controller.enabled_classifiers.systemd', label: 'systemd services', description: 'Discover and instrument systemd services.', kind: 'toggle' },
      { path: 'process_controller.enabled_classifiers.docker', label: 'Docker containers', description: 'Discover and instrument Docker containers.', kind: 'toggle' },
      { path: 'process_controller.enabled_classifiers.podman', label: 'Podman containers', description: 'Discover and instrument Podman containers.', kind: 'toggle' },
      { path: 'process_controller.enabled_classifiers.containerd', label: 'containerd containers', description: 'Discover and instrument containerd containers.', kind: 'toggle' },
      { path: 'process_controller.enabled_classifiers.process', label: 'Host processes', description: 'Discover and instrument processes that run on the host.', kind: 'toggle' },
      { path: 'process_controller.ignored_exe_paths', label: 'Ignored executables', description: 'Executable paths the agent never monitors or instruments.', kind: 'list' },
      {
        path: 'process_controller.podman_host',
        label: 'Podman host',
        description: 'Docker Engine API address of rootful Podman.',
        kind: 'text',
        placeholder: 'unix:///run/podman/podman.sock',
      },
    ],
  },
  {
    name: 'profiling',
    displayName: 'Profiling',
    settings: [
      {
        path: 'profiling.enabled',
        label: 'Profiling',
        description:
          "Collect CPU profiles of the services on this agent. Turning it on also turns on native symbolization and custom instrumentation from profiles, and adds the agent's local profile store, as odictl does.",
        kind: 'toggle',
      },
      { path: 'profiling.samplesPerSecond', label: 'Samples per second', description: 'CPU profiler sampling frequency in Hz. 0 uses the default, 20 Hz.', kind: 'number' },
      {
        path: 'profiling.symbolization.native',
        label: 'Native symbolization',
        description: 'Resolve native (C, C++, Rust) frames to function names. When off, they show as addresses.',
        kind: 'toggle',
      },
      {
        path: 'profiling.instrumentationMetadata',
        label: 'Instrumentation metadata',
        description: 'Collect the symbol metadata needed to add custom instrumentation from a profile. Turns on native symbolization.',
        kind: 'toggle',
      },
      {
        path: 'profiling.dynamicCustomInstrumentation',
        label: 'Custom instrumentation from profiles',
        description: 'Allow adding custom-instrumentation rules from functions in a profile. Turns on instrumentation metadata.',
        kind: 'toggle',
      },
      { path: 'profiling.cache.ttlMinutes', label: 'Cache TTL (minutes)', description: "Drop a service's cached profiles after this many minutes with no new samples. Default 15.", kind: 'number' },
      { path: 'profiling.cache.maxSlots', label: 'Cache slots', description: 'Most services the profile cache holds. Default 100.', kind: 'number' },
      {
        path: 'profiling.cache.perServiceMaxBytes',
        label: 'Cache size per service (bytes)',
        description: 'Most bytes cached per service; the oldest data is dropped first. Default 5242880 (5 MiB).',
        kind: 'number',
      },
      { path: 'profiling.history.persist', label: 'Keep history across restarts', description: 'Keep the profiling symbol history when the agent restarts.', kind: 'toggle' },
      { path: 'profiling.history.maxServices', label: 'History services', description: 'Most services the symbol history tracks. Default 50.', kind: 'number' },
      { path: 'profiling.history.maxPerService', label: 'History symbols per service', description: 'Most symbols the history keeps per service. Default 1000.', kind: 'number' },
    ],
  },
  {
    name: 'sampling',
    displayName: 'Sampling',
    settings: [
      { path: 'sampling.dryRun', label: 'Dry run', description: 'Record sampling decisions on spans without dropping traces.', kind: 'toggle' },
      {
        path: 'sampling.spanMetricsMode',
        label: 'Span metrics mode',
        description: 'Whether span metrics count only the sampled spans (the default) or all spans.',
        kind: ['sampled-spans-only', 'all-spans'],
        unset: 'sampled-spans-only',
      },
    ],
  },
  {
    name: 'collector',
    displayName: 'Collector',
    settings: [
      {
        path: 'data_collection.otel_collector.log_level',
        label: 'Collector log level',
        description: 'Minimum level the collector logs. Changing it reloads the collector.',
        kind: LOG_LEVELS,
      },
      {
        path: 'data_collection.down_status_delay_sec',
        label: 'Down status delay (seconds)',
        description: 'How long the collector must stay unhealthy before data collection is reported as down. Default 30.',
        kind: 'number',
      },
      {
        path: 'network.proxy.enabled',
        label: 'Export through a proxy',
        description: 'Send destination exports (OTLP/HTTP, HTTPS and OTLP/gRPC) through the HTTP CONNECT proxy below.',
        kind: 'toggle',
      },
      { path: 'network.proxy.address', label: 'Proxy address', description: 'Proxy URL for destination exports.', kind: 'text', placeholder: 'http://proxy.corp:8080' },
      {
        path: 'data_collection.otel_collector.config',
        label: 'Collector environment',
        description: "Environment variables of the agent's collector, written to odigos-otelcol.conf.",
        kind: 'map',
      },
    ],
  },
  {
    name: 'resource-limits',
    displayName: 'Resource limits',
    settings: [
      {
        path: 'resource_limits.agent_memory_limit_mb',
        label: 'Agent memory limit (MB)',
        description: `Hard memory limit of the agent process. Default 1536, at least 256. ${RESTART_NOTE}`,
        kind: 'number',
      },
      {
        path: 'resource_limits.agent_gomemlimit_percent',
        label: 'Agent Go memory target (%)',
        description: `The agent's GOMEMLIMIT, as a percentage of its memory limit (50–95). Default 80. ${RESTART_NOTE}`,
        kind: 'number',
      },
      {
        path: 'resource_limits.collector_memory_limit_mb',
        label: 'Collector memory limit (MB)',
        description: `Hard memory limit of the collector process. Default 1536, at least 256. ${RESTART_NOTE}`,
        kind: 'number',
      },
      {
        path: 'resource_limits.collector_gomemlimit_percent',
        label: 'Collector Go memory target (%)',
        description: `The collector's GOMEMLIMIT, as a percentage of its memory limit (50–95). Default 80. ${RESTART_NOTE}`,
        kind: 'number',
      },
    ],
  },
  {
    name: 'legacy-tracer',
    displayName: 'Legacy tracer',
    settings: [
      {
        path: 'instrumentation_controller.legacy_tracer.mode',
        label: 'Legacy tracer',
        description: "Traces legacy applications (Oracle, Tuxedo, RF terminal, CORBA, FIX, HL7, SIP and plain TCP) on kernels OBI can't run on: auto (default) or off.",
        kind: ['auto', 'off'],
        unset: 'auto',
      },
      {
        path: 'instrumentation_controller.legacy_tracer.process_selection',
        label: 'Processes to trace',
        description: 'All processes (default), or only instrumented ones.',
        kind: ['all', 'instrumented'],
        unset: 'all',
      },
      {
        path: 'instrumentation_controller.legacy_tracer.include_executables',
        label: 'Include executables',
        description: 'Limit tracing to executables or systemd services matching these shell patterns, for example pkms*. Empty: all.',
        kind: 'list',
      },
      {
        path: 'instrumentation_controller.legacy_tracer.exclude_executables',
        label: 'Exclude executables',
        description: 'Executables never traced. Empty uses the built-in list (agents, shells and system daemons).',
        kind: 'list',
      },
      {
        path: 'instrumentation_controller.legacy_tracer.decoders',
        label: 'Decoders',
        description: 'Decoders to run, out of oracle, tuxedo, rf, corba, fix, hl7, sip, tls and generic. Empty: all.',
        kind: 'list',
      },
      {
        path: 'instrumentation_controller.legacy_tracer.capture_query_literals',
        label: 'Capture query literals',
        description: 'Keep literal values in db.query.text; by default they are replaced by ?.',
        kind: 'toggle',
      },
      {
        path: 'instrumentation_controller.legacy_tracer.rf_capture_input',
        label: 'Capture RF input',
        description: 'Record what operators type on RF screens. Input on password or PIN screens is never recorded.',
        kind: 'toggle',
      },
      {
        path: 'instrumentation_controller.legacy_tracer.tuxedo_fml_fields',
        label: 'Tuxedo FML fields',
        description: 'FML32 fields recorded on Tuxedo spans, by name, for example BAN. Their values are application data, so they are recorded only when named.',
        kind: 'list',
      },
      {
        path: 'instrumentation_controller.legacy_tracer.kernel_buffer_kb',
        label: 'Kernel buffer per CPU (KiB)',
        description: 'Kernel event buffer per CPU. 0 uses 1024. Raise it on busy hosts that report lost events.',
        kind: 'number',
      },
    ],
  },
];

const ALL_SETTINGS = VM_SETTINGS_SECTIONS.flatMap((section) => section.settings);

// ----- paths -----

type Json = Record<string, unknown>;
const isObject = (value: unknown): value is Json => !!value && typeof value === 'object' && !Array.isArray(value);

/** Whether the config has the key at `path`, even with a null value (an unset optional setting). */
const hasPath = (config: unknown, path: string): boolean => {
  const keys = path.split('.');
  let current: unknown = config;
  for (const key of keys) {
    if (!isObject(current) || !(key in current)) return false;
    current = current[key];
  }
  return true;
};

export const getPath = (config: unknown, path: string): unknown => path.split('.').reduce<unknown>((current, key) => (isObject(current) ? current[key] : undefined), config);

const setPath = (config: Json, path: string, value: unknown): void => {
  const keys = path.split('.');
  let current = config;
  for (const key of keys.slice(0, -1)) {
    if (!isObject(current[key])) current[key] = {};
    current = current[key] as Json;
  }
  current[keys[keys.length - 1]] = value;
};

const clone = <T>(value: T): T => (value === undefined ? value : (JSON.parse(JSON.stringify(value)) as T));

// ----- read -----

// The page's "Effective Config YAML": the agent's config as config.yaml would hold it (display only).
const PLAIN_SCALAR = /^[A-Za-z0-9_./:@-][A-Za-z0-9_ ./:@-]*$/;
const yamlScalar = (value: unknown): string => {
  if (value === null || value === undefined) return 'null';
  if (typeof value !== 'string') return String(value);
  const plain = PLAIN_SCALAR.test(value) && !/^(true|false|null|~|yes|no|on|off|[-+]?[\d.]+(e[-+]?\d+)?)$/i.test(value) && !value.endsWith(' ');
  return plain ? value : JSON.stringify(value);
};
export const toYaml = (value: unknown, indent = ''): string => {
  if (Array.isArray(value)) {
    if (!value.length) return '[]';
    return value.map((item) => `\n${indent}- ${isObject(item) || Array.isArray(item) ? toYaml(item, `${indent}  `).replace(/^\n\s*/, '') : yamlScalar(item)}`).join('');
  }
  if (isObject(value)) {
    const entries = Object.entries(value);
    if (!entries.length) return '{}';
    return entries
      .map(([key, item]) => {
        const nested = isObject(item) || Array.isArray(item);
        const body = nested ? toYaml(item, `${indent}  `) : ` ${yamlScalar(item)}`;
        return `\n${indent}${yamlScalar(key)}:${nested && body.startsWith('\n') ? body : nested ? ` ${body}` : body}`;
      })
      .join('');
  }
  return yamlScalar(value);
};

const toField = ({ path, label, description, kind, placeholder }: VmSetting): ConfigYamlField => {
  const props: { type?: string; options?: readonly string[]; placeholder?: string } = {};
  let componentType = FieldTypes.Input;
  if (kind === 'toggle') componentType = FieldTypes.Toggle;
  else if (kind === 'list') componentType = FieldTypes.MultiInput;
  else if (kind === 'map') componentType = FieldTypes.KeyValuePair;
  else if (kind === 'number') props.type = 'number';
  else if (Array.isArray(kind)) {
    componentType = FieldTypes.Dropdown;
    props.options = kind;
  }
  if (placeholder) props.placeholder = placeholder;
  return { displayName: label, componentType, description, helmValuePath: path, componentProps: Object.keys(props).length ? JSON.stringify(props) : null };
};

/** `GET_CONFIG_YAMLS` on a VM: the settings this agent's config has, by section. */
export const vmConfigYamls = (config: unknown): ConfigYaml[] =>
  VM_SETTINGS_SECTIONS.map((section) => ({ name: section.name, displayName: section.displayName, fields: section.settings.filter((s) => hasPath(config, s.path)).map(toField) })).filter(
    (section) => section.fields.length > 0,
  );

// How the page shows a value: a map as the JSON string the kit's key-value control keeps, and an unset setting as what
// the agent does with it.
const toView = (setting: VmSetting, value: unknown): unknown => {
  if (setting.kind === 'map') return JSON.stringify(isObject(value) ? value : {});
  if (value == null || value === '') return setting.unset ?? (setting.kind === 'toggle' ? false : value);
  return value;
};

/** `GET_EFFECTIVE_CONFIG` on a VM: the agent's config as the page reads it, with its YAML. */
export const mapVmEffectiveConfig = (config: unknown): EffectiveConfig => {
  const view = clone(config ?? {}) as Json;
  for (const setting of ALL_SETTINGS) if (hasPath(config, setting.path)) setPath(view, setting.path, toView(setting, getPath(config, setting.path)));
  return { ...view, manifestYAML: `${toYaml(config ?? {}).replace(/^\n/, '')}\n` } as unknown as EffectiveConfig;
};

// ----- write -----

// The kit sends a dropdown's value with its hyphens turned to underscores (the Kubernetes enums); the agent wants the
// option as listed.
const toOption = (options: readonly string[], value: unknown): string => {
  const text = String(value ?? '');
  return options.find((option) => option === text || option.replaceAll('-', '_') === text) ?? text;
};

const toList = (value: unknown): string[] => {
  const list = Array.isArray(value) ? value : typeof value === 'string' && value.trim().startsWith('[') ? (JSON.parse(value) as unknown[]) : [];
  return list.map((item) => String(item ?? '').trim()).filter(Boolean);
};

const toMap = (value: unknown): Record<string, string> => {
  const parsed = typeof value === 'string' ? (value.trim() ? (JSON.parse(value) as unknown) : {}) : value;
  const entries = Array.isArray(parsed)
    ? parsed.map((row) => [String((row as { key?: unknown })?.key ?? '').trim(), String((row as { value?: unknown })?.value ?? '')] as const)
    : Object.entries(isObject(parsed) ? parsed : {}).map(([key, val]) => [key.trim(), String(val ?? '')] as const);
  return Object.fromEntries(entries.filter(([key]) => !!key));
};

// The agent's value for what the page sent. The agent keeps a string it gets empty as it was, so an empty text field is
// refused rather than saved as nothing.
const toWire = (setting: VmSetting, value: unknown): unknown => {
  const { kind, label } = setting;
  if (kind === 'toggle') return value === true || value === 'true';
  if (kind === 'list') return toList(value);
  if (kind === 'map') return toMap(value);
  if (Array.isArray(kind)) return toOption(kind, value);
  if (kind === 'number') {
    const number = typeof value === 'number' ? value : Number(String(value ?? '').trim() || NaN);
    if (!Number.isFinite(number)) throw new Error(`${label} must be a number.`);
    return number;
  }
  const text = String(value ?? '').trim();
  if (!text) throw new Error(`${label} can't be empty.`);
  return text;
};

/**
 * The whole config with the page's changes on it, ready for `updateConfig`. The agent merges what it gets over its
 * config and resets a boolean it isn't sent to false, so the config always goes back whole, as odictl sends it. Only
 * this page's settings change, and only those the page changed: a value the page shows as it read it stays as stored.
 */
export const applyVmSettings = (config: unknown, changes: unknown): Json => {
  const next = clone(config ?? {}) as Json;
  for (const setting of ALL_SETTINGS) {
    const changed = getPath(changes, setting.path);
    if (changed === undefined || !hasPath(config, setting.path)) continue;
    const shown = toView(setting, getPath(config, setting.path));
    if (JSON.stringify(changed) === JSON.stringify(shown)) continue;
    if (Array.isArray(setting.kind) && toOption(setting.kind, changed) === shown) continue;
    setPath(next, setting.path, toWire(setting, changed));
  }
  return next;
};

// The agent keeps a value it is sent as null or empty, so an unset default goes back as what unset means: the page's
// known meaning, or an empty map (which replaces); a list or text with no known meaning keeps its value.
const defaultOf = (setting: VmSetting, value: unknown): unknown => {
  if (value != null && value !== '') return clone(value);
  if (setting.unset !== undefined) return setting.unset;
  return setting.kind === 'map' ? {} : value;
};

/**
 * Every setting on the page back to the agent's default (see `defaultOf` for a default that is unset).
 */
export const resetVmSettings = (config: unknown, defaults: unknown): Json => {
  const next = clone(config ?? {}) as Json;
  for (const setting of ALL_SETTINGS) {
    if (!hasPath(config, setting.path) || !hasPath(defaults, setting.path)) continue;
    setPath(next, setting.path, defaultOf(setting, getPath(defaults, setting.path)));
  }
  return next;
};

// Turning profiling on the first time also turns on what makes a profile useful, as odictl's enable does: named native
// frames and custom instrumentation from a profile. A flag the page changed itself keeps the page's value.
const PROFILING_CHAIN = ['profiling.symbolization.native', 'profiling.instrumentationMetadata', 'profiling.dynamicCustomInstrumentation'];

export type ProfilingChange = 'enabled' | 'disabled' | undefined;

/** Whether this write turns profiling on or off, and, when on, the config with the rest of the chain on too. */
export const withProfilingChain = (before: unknown, next: Json, changes: unknown): { config: Json; profiling: ProfilingChange } => {
  const was = getPath(before, 'profiling.enabled') === true;
  const is = getPath(next, 'profiling.enabled') === true;
  if (was === is) return { config: next, profiling: undefined };
  if (!is) return { config: next, profiling: 'disabled' };
  const config = clone(next);
  for (const path of PROFILING_CHAIN) if (hasPath(before, path) && getPath(changes, path) === undefined) setPath(config, path, true);
  return { config, profiling: 'enabled' };
};

// The destination odictl adds when it turns profiling on: the agent's local profile store, which the Profiling page
// reads (vm-agent cmd/odictl EnableOdigosProfiling).
export const PROFILE_STORE_DESTINATION = { name: 'odigos-profile-diagnostic', type: 'odigos_profile_diagnostic' } as const;
