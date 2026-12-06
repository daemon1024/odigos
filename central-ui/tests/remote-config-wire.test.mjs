import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import ts from 'typescript';

// PLAT-2222: the Cluster Configuration drawer's write goes through an allowlist, so a field missing from it is dropped
// and the save sends `config: {}` (seen live: Memory Allocations saved nothing until it was added).
const js = ts.transpileModule(readFileSync(new URL('../src/lib/remote-config-wire.ts', import.meta.url), 'utf8'), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText;
const cjsModule = { exports: {} };
new Function('require', 'module', 'exports', js)(() => ({}), cjsModule, cjsModule.exports);
const { toRemoteConfigWire } = cjsModule.exports;
const wire = (formData) => JSON.parse(JSON.stringify(toRemoteConfigWire(formData)));

test('memory allocations reach updateRemoteConfig, on and off', () => {
  assert.deepEqual(wire({ profiling: { memory: { allocations: true } } }), { config: { profiling: { memory: { allocations: true } } } });
  assert.deepEqual(wire({ profiling: { memory: { allocations: false } } }), { config: { profiling: { memory: { allocations: false } } } });
});

test('rollout and the gateway proxy still go through, and nothing else is forwarded', () => {
  assert.deepEqual(wire({ rollout: { automaticRolloutDisabled: true }, collectorGateway: { httpsProxyAddress: 'http://p:3128', noProxy: ['.corp'], extra: 1 }, other: 1 }), {
    config: { rollout: { automaticRolloutDisabled: true }, collectorGateway: { httpsProxyAddress: 'http://p:3128', noProxy: ['.corp'] } },
  });
  assert.deepEqual(wire({ profiling: { enabled: true } }), { config: {} });
  assert.deepEqual(wire(undefined), { config: {} });
});
