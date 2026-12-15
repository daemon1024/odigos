import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { test } from 'node:test';
import ts from 'typescript';

const require = createRequire(import.meta.url);
const load = (file, dependencies = {}) => {
  const js = ts.transpileModule(readFileSync(new URL(file, import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText;
  const cjsModule = { exports: {} };
  new Function('require', 'module', 'exports', js)((id) => dependencies[id] ?? require(id), cjsModule, cjsModule.exports);
  return cjsModule.exports;
};

const FieldTypes = { Input: 'input', MultiInput: 'multiInput', KeyValuePair: 'keyValuePairs', Dropdown: 'dropdown', Toggle: 'toggle' };
const { vmConfigYamls, mapVmEffectiveConfig, applyVmSettings, resetVmSettings, withProfilingChain, toYaml, getPath } = load('../src/graphql/remote/vm-settings.ts', {
  '@odigos/ui-kit/types': { FieldTypes },
});

// The shape a VM agent (v0.1.127) reports, trimmed.
const agentConfig = () => ({
  central: { agent_name: 'docker-vm-local', enabled: true, endpoint: 'host.docker.internal:8081', ui_mode: 'default', version: 'v1.6.0' },
  data_collection: { down_status_delay_sec: 30, otel_collector: { config: {}, log_level: 'info' }, trace_viewer: { enabled: false, max_size_mb: 50 } },
  instrumentation_controller: {
    allow_concurrent_agents: false,
    automatic_rollout_enabled: false,
    java_instrumentation: { attach_method: 'auto', disabled_instrumentations: [], jvm_metrics_enabled: null, use_dynamic_attach: true },
    obi: { java_agent_enabled: true, protocols: null, tcp_buffer_size: 0 },
    python_ebpf: { enabled: false },
  },
  logging: { log_format: 'console', log_level: 'info' },
  network: { proxy: { address: '', enabled: false }, vmagent: { CliPort: 23678 } },
  process_controller: { enabled_classifiers: { docker: true, podman: true, process: true, systemd: true }, ignored_exe_paths: ['/bin/sh'], podman_host: '' },
  profiling: { cache: { maxSlots: 100, ttlMinutes: 15 }, dynamicCustomInstrumentation: false, enabled: false, instrumentationMetadata: false, samplesPerSecond: 20, symbolization: { native: false } },
  resource_limits: { agent_memory_limit_mb: 1536 },
  sampling: { dryRun: false, spanMetricsMode: '' },
});

const fieldsOf = (yamls) => Object.fromEntries(yamls.map((section) => [section.name, section.fields.map((field) => field.helmValuePath)]));

test('the schema lists the settings the agent reports, by section', () => {
  const yamls = vmConfigYamls(agentConfig());
  const fields = fieldsOf(yamls);
  assert.equal(yamls[0].name, 'general');
  assert.deepEqual(fields.sampling, ['sampling.dryRun', 'sampling.spanMetricsMode']);
  assert.ok(fields.discovery.includes('process_controller.enabled_classifiers.docker'));
  assert.ok(!fields.discovery.includes('process_controller.enabled_classifiers.containerd'), 'a classifier the agent lacks is hidden');
  assert.ok(fields.instrumentation.includes('instrumentation_controller.java_instrumentation.jvm_metrics_enabled'), 'an unset optional setting is listed');
  assert.ok(!('legacy-tracer' in fields), 'an agent without the legacy tracer has no such section');
  assert.ok(
    !Object.values(fields)
      .flat()
      .some((path) => /^(central|network\.vmagent|pprof|symbols|events)\b|trace_viewer/.test(path)),
    'Central connection, ports and odictl views stay out',
  );

  const byPath = Object.fromEntries(yamls.flatMap((section) => section.fields).map((field) => [field.helmValuePath, field]));
  assert.equal(byPath['profiling.enabled'].componentType, 'toggle');
  assert.equal(byPath['profiling.samplesPerSecond'].componentProps, '{"type":"number"}');
  assert.deepEqual(JSON.parse(byPath['sampling.spanMetricsMode'].componentProps).options, ['sampled-spans-only', 'all-spans']);
  assert.equal(byPath['process_controller.ignored_exe_paths'].componentType, 'multiInput');
  assert.equal(byPath['data_collection.otel_collector.config'].componentType, 'keyValuePairs');
  assert.equal(byPath['network.proxy.address'].componentProps, '{"placeholder":"http://proxy.corp:8080"}');

  const old = agentConfig();
  delete old.sampling;
  delete old.resource_limits;
  assert.ok(!fieldsOf(vmConfigYamls(old)).sampling && !fieldsOf(vmConfigYamls(old))['resource-limits'], 'older agents show only what they have');
});

test('the page reads maps as JSON, an unset JVM metrics flag as on, and gets the YAML', () => {
  const config = agentConfig();
  config.data_collection.otel_collector.config = { GOMAXPROCS: '2' };
  const view = mapVmEffectiveConfig(config);
  assert.equal(getPath(view, 'data_collection.otel_collector.config'), '{"GOMAXPROCS":"2"}');
  assert.equal(getPath(view, 'instrumentation_controller.java_instrumentation.jvm_metrics_enabled'), true);
  assert.equal(getPath(view, 'sampling.spanMetricsMode'), 'sampled-spans-only', 'an empty mode shows as the default the agent uses');
  assert.equal(getPath(view, 'instrumentation_controller.allow_concurrent_agents'), false);
  assert.equal(getPath(view, 'central.endpoint'), 'host.docker.internal:8081', 'other keys pass through');
  assert.match(view.manifestYAML, /^central:\n {2}agent_name: docker-vm-local\n/);
  assert.match(view.manifestYAML, /\n {4}ignored_exe_paths:|\n {2}ignored_exe_paths:\n {4}- \/bin\/sh\n/);
  assert.match(view.manifestYAML, /spanMetricsMode: ""\n/);
});

test('saving what the page shows changes nothing', () => {
  const config = agentConfig();
  assert.deepEqual(applyVmSettings(config, mapVmEffectiveConfig(config)), config);
});

test('a save changes only the page settings it changed, and sends the whole config', () => {
  const config = agentConfig();
  const next = applyVmSettings(config, {
    profiling: { samplesPerSecond: '50', cache: { ttlMinutes: 30 } },
    sampling: { spanMetricsMode: 'all_spans', dryRun: true },
    process_controller: { enabled_classifiers: { podman: false }, ignored_exe_paths: ['/bin/sh', ' /usr/bin/foo ', ''] },
    data_collection: {
      otel_collector: {
        config: [
          { key: 'GOMAXPROCS', value: '2' },
          { key: ' ', value: 'x' },
        ],
      },
    },
    instrumentation_controller: { obi: { protocols: ['fix'] } },
    network: { proxy: { enabled: true, address: 'http://proxy:3128' } },
    central: { endpoint: 'evil:1' },
  });
  assert.equal(next.profiling.samplesPerSecond, 50);
  assert.equal(next.profiling.cache.ttlMinutes, 30);
  assert.equal(next.sampling.spanMetricsMode, 'all-spans', 'dropdown values go back to the agent spelling');
  assert.equal(next.sampling.dryRun, true);
  assert.deepEqual(next.process_controller.enabled_classifiers, { docker: true, podman: false, process: true, systemd: true });
  assert.deepEqual(next.process_controller.ignored_exe_paths, ['/bin/sh', '/usr/bin/foo']);
  assert.deepEqual(next.data_collection.otel_collector.config, { GOMAXPROCS: '2' });
  assert.deepEqual(next.instrumentation_controller.obi.protocols, ['fix']);
  assert.deepEqual(next.network.proxy, { address: 'http://proxy:3128', enabled: true });
  assert.equal(next.central.endpoint, 'host.docker.internal:8081', 'settings off the page never change');
  assert.equal(next.instrumentation_controller.java_instrumentation.jvm_metrics_enabled, null, 'an untouched unset flag stays unset');
  assert.equal(next.network.vmagent.CliPort, 23678);
  assert.equal(applyVmSettings(config, { sampling: { spanMetricsMode: 'sampled_spans_only' } }).sampling.spanMetricsMode, '', 'the default as the kit sends it is no change');
  assert.deepEqual(applyVmSettings(config, { data_collection: { otel_collector: { config: '{"A":"1"}' } } }).data_collection.otel_collector.config, { A: '1' });
});

test('a save refuses values the agent would drop or reject', () => {
  assert.throws(() => applyVmSettings(agentConfig(), { profiling: { samplesPerSecond: null } }), /Samples per second must be a number/);
  assert.throws(() => applyVmSettings(agentConfig(), { profiling: { samplesPerSecond: 'abc' } }), /must be a number/);
  const withProxy = agentConfig();
  withProxy.network.proxy.address = 'http://proxy:3128';
  assert.throws(() => applyVmSettings(withProxy, { network: { proxy: { address: '  ' } } }), /Proxy address can't be empty/);
});

test('reset sets the page settings back to the defaults, and nothing else', () => {
  const config = agentConfig();
  config.profiling.enabled = true;
  config.sampling.dryRun = true;
  config.central.endpoint = 'central.corp:443';
  config.sampling.spanMetricsMode = 'all-spans';
  config.instrumentation_controller.java_instrumentation.jvm_metrics_enabled = false;
  config.instrumentation_controller.obi.protocols = ['fix'];
  const defaults = agentConfig();
  defaults.central.endpoint = 'default:1';
  const next = resetVmSettings(config, defaults);
  assert.equal(next.profiling.enabled, false);
  assert.equal(next.sampling.dryRun, false);
  assert.equal(next.sampling.spanMetricsMode, 'sampled-spans-only', "an empty default goes back as what it means, since the agent can't clear a value");
  assert.equal(next.instrumentation_controller.java_instrumentation.jvm_metrics_enabled, true);
  assert.equal(next.instrumentation_controller.obi.protocols, null, 'a null default goes back as null, never as an object');
  config.data_collection.otel_collector.config = { GOMAXPROCS: '2' };
  defaults.data_collection.otel_collector.config = null;
  assert.deepEqual(resetVmSettings(config, defaults).data_collection.otel_collector.config, {}, 'a map with no default empties');
  assert.equal(next.central.endpoint, 'central.corp:443');
});

test('turning profiling on turns on its chain, as odictl does; a flag the page set keeps its value', () => {
  const before = agentConfig();
  const on = applyVmSettings(before, { profiling: { enabled: true } });
  const { config, profiling } = withProfilingChain(before, on, { profiling: { enabled: true } });
  assert.equal(profiling, 'enabled');
  assert.deepEqual([config.profiling.symbolization.native, config.profiling.instrumentationMetadata, config.profiling.dynamicCustomInstrumentation], [true, true, true]);

  const changes = { profiling: { enabled: true, dynamicCustomInstrumentation: false } };
  const kept = withProfilingChain(before, applyVmSettings(before, changes), changes).config;
  assert.equal(kept.profiling.dynamicCustomInstrumentation, false);
  assert.equal(kept.profiling.instrumentationMetadata, true);

  const running = agentConfig();
  running.profiling.enabled = true;
  assert.equal(withProfilingChain(running, applyVmSettings(running, { profiling: { enabled: false } }), {}).profiling, 'disabled');
  assert.equal(withProfilingChain(running, applyVmSettings(running, { profiling: { samplesPerSecond: 30 } }), {}).profiling, undefined);
});

test('the YAML quotes what would read as another type', () => {
  assert.equal(toYaml({ a: 'on', b: '15', c: 'plain value', d: [], e: {}, f: [{ x: 1, y: 'z' }], g: null }).trim(), 'a: "on"\nb: "15"\nc: plain value\nd: []\ne: {}\nf:\n  - x: 1\n    y: z\ng: null');
});
