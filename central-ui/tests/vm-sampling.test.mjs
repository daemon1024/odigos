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

const RuleType = { Sampling: 'Sampling', CodeAttributes: 'CodeAttributes' };
const utils = load('../src/graphql/remote/utils.ts');
const { mapVmSamplingRules, planVmNoisyCreate, planVmNoisyUpdate, planVmNoisyDelete, vmSamplingRulesOf } = load('../src/graphql/remote/vm-sampling.ts', {
  '@odigos/vmagent-api-apollo-client': { RuleType },
  './utils': utils,
});
const { reportsVmSampling } = load('../src/graphql/remote/vm-dialect.ts', {
  '@odigos/vmagent-api-apollo-client/registry': { LATEST_DIALECT_VERSION: 'v0.38.0', resolveDialect: () => ({}) },
  '@/graphql/remote/utils': utils,
});

const healthz = {
  name: 'healthz',
  disabled: null,
  notes: 'k8s probes',
  sourceScopes: { services: ['checkout'], languages: ['go'] },
  operation: { httpServer: { route: '/healthz', routePrefix: null, method: 'GET' }, httpClient: null },
  percentageAtMost: 0,
};
const metrics = {
  name: 'metrics scrape',
  disabled: true,
  notes: null,
  sourceScopes: null,
  operation: { httpServer: { route: null, routePrefix: '/metrics', method: null }, httpClient: null },
  percentageAtMost: 5,
};
const stripe = {
  name: 'stripe',
  disabled: false,
  notes: null,
  sourceScopes: { services: [], languages: [] },
  operation: { httpServer: null, httpClient: { serverAddress: 'api.stripe.com', templatedPath: null, templatedPathPrefix: '/v1/', method: null } },
  percentageAtMost: 10,
};

const samplingRule = (name, noisyOperations, enabled = true, notes = null) => ({ __typename: 'SamplingRule', name, ruleType: 'Sampling', enabled, notes, config: { noisyOperations } });
const agentRules = (...rules) => ({ instrumentationRules: [{ __typename: 'CodeAttributesRule', name: 'code', ruleType: 'CodeAttributes', enabled: true, config: {} }, ...rules] });
const rulesOf = (...rules) => vmSamplingRulesOf(agentRules(...rules));
const noisy = (write) => write.input.sampling.noisyOperations;

// The wire form of the fixtures above, as every write must send them back when another operation changes.
const healthzWire = {
  name: 'healthz',
  notes: 'k8s probes',
  sourceScopes: { services: ['checkout'], languages: ['go'] },
  operation: { httpServer: { route: '/healthz', method: 'GET' } },
  percentageAtMost: 0,
};
const metricsWire = { name: 'metrics scrape', disabled: true, operation: { httpServer: { routePrefix: '/metrics' } }, percentageAtMost: 5 };
const stripeWire = { name: 'stripe', operation: { httpClient: { serverAddress: 'api.stripe.com', templatedPathPrefix: '/v1/' } }, percentageAtMost: 10 };

test('reads each sampling rule as a group of noisy operations, keyed by name', () => {
  const { samplingRules } = mapVmSamplingRules(agentRules(samplingRule('platform-noise', [healthz, metrics]), samplingRule('off', [stripe], false)));
  assert.deepEqual(
    samplingRules.map((group) => [group.id, group.noisyOperations.map((rule) => [rule.ruleId, rule.disabled])]),
    [
      [
        'platform-noise',
        [
          ['healthz', false],
          ['metrics scrape', true],
        ],
      ],
      ['off', [['stripe', true]]],
    ],
  );
  const [read] = samplingRules[0].noisyOperations;
  assert.deepEqual(read.sourceScopes, { sources: [{ namespace: 'default', kind: '', name: 'checkout' }], namespaces: [], languages: ['go'] });
  assert.deepEqual(read.operation, { httpServer: { route: '/healthz', routePrefix: null, method: 'GET' }, httpClient: null });
  assert.equal(read.percentageAtMost, 0);
  assert.equal(read.notes, 'k8s probes');
  assert.equal(samplingRules[1].noisyOperations[0].sourceScopes, null, 'empty scopes mean every service');
  assert.deepEqual(mapVmSamplingRules({ instrumentationRules: [] }), { samplingRules: [] });
});

test('create appends to the group and sends the other operations back unchanged', () => {
  const write = planVmNoisyCreate(rulesOf(samplingRule('platform-noise', [healthz, metrics], true, 'team notes')), {
    samplingId: 'platform-noise',
    rule: { name: 'stripe', disabled: false, sourceScopes: null, operation: stripe.operation, percentageAtMost: 10, notes: null },
  });
  assert.equal(write.kind, 'update');
  assert.deepEqual(write.input, { name: 'platform-noise', ruleType: 'Sampling', enabled: true, notes: 'team notes', sampling: { noisyOperations: [healthzWire, metricsWire, stripeWire] } });
  assert.equal(write.operation.ruleId, 'stripe');
});

test('create names an unnamed operation after what it matches, uniquely', () => {
  const rules = rulesOf(samplingRule('platform-noise', [{ ...healthz, name: 'GET /healthz' }]));
  const write = planVmNoisyCreate(rules, { samplingId: 'platform-noise', rule: { name: null, operation: healthz.operation, percentageAtMost: 0 } });
  assert.equal(noisy(write).at(-1).name, 'GET /healthz (2)');
  const all = planVmNoisyCreate(rules, { samplingId: 'platform-noise', rule: { name: '  ', operation: null, percentageAtMost: 0 } });
  assert.equal(noisy(all).at(-1).name, 'All operations');
  const client = planVmNoisyCreate(rules, { samplingId: 'platform-noise', rule: { operation: { httpClient: { serverAddress: 'api.stripe.com', templatedPathPrefix: '/v1/' } } } });
  assert.equal(noisy(client).at(-1).name, 'api.stripe.com/v1/*');
});

test('create makes a sampling rule when the agent has none', () => {
  const write = planVmNoisyCreate(rulesOf(), {
    samplingId: 'default',
    rule: {
      name: 'healthz',
      disabled: false,
      sourceScopes: { sources: [{ namespace: 'default', kind: 'process', name: 'checkout' }], namespaces: [], languages: ['go'] },
      operation: healthz.operation,
      percentageAtMost: 0,
      notes: 'k8s probes',
    },
  });
  assert.deepEqual(write, {
    kind: 'create',
    input: { name: 'noisy-operations', ruleType: 'Sampling', enabled: true, sampling: { noisyOperations: [healthzWire] } },
    operation: write.operation,
  });
});

test('create refuses a name the rule already has', () => {
  assert.throws(() => planVmNoisyCreate(rulesOf(samplingRule('platform-noise', [healthz])), { samplingId: 'platform-noise', rule: { name: 'healthz' } }), /named "healthz" already exists/);
});

test('a bulk enable or disable changes only the flag', () => {
  const rules = rulesOf(samplingRule('platform-noise', [healthz, metrics]));
  const off = planVmNoisyUpdate(rules, { samplingId: 'platform-noise', ruleId: 'healthz', rule: { disabled: true } });
  assert.deepEqual(noisy(off), [{ ...healthzWire, disabled: true }, metricsWire]);
  const on = planVmNoisyUpdate(rules, { samplingId: 'platform-noise', ruleId: 'metrics scrape', rule: { disabled: false } });
  assert.deepEqual(noisy(on), [healthzWire, { name: 'metrics scrape', operation: { httpServer: { routePrefix: '/metrics' } }, percentageAtMost: 5 }]);
});

test('an edit replaces the operation, maps sources to service names and can rename it', () => {
  const rules = rulesOf(samplingRule('platform-noise', [healthz, metrics]));
  const write = planVmNoisyUpdate(rules, {
    samplingId: 'platform-noise',
    ruleId: 'healthz',
    rule: {
      name: 'liveness',
      disabled: false,
      // The kit resolves a service name to every source of that name; the agent gets the name once.
      sourceScopes: {
        sources: [
          { namespace: 'default', kind: 'process', name: 'checkout' },
          { namespace: 'default', kind: 'systemd', name: 'checkout' },
          { namespace: 'default', kind: 'systemd', name: 'billing' },
        ],
        namespaces: [],
        languages: [],
      },
      operation: { httpServer: { route: '/livez', routePrefix: '', method: '' } },
      percentageAtMost: 1,
      notes: null,
    },
  });
  assert.deepEqual(noisy(write), [{ name: 'liveness', sourceScopes: { services: ['checkout', 'billing'] }, operation: { httpServer: { route: '/livez' } }, percentageAtMost: 1 }, metricsWire]);
  assert.equal(write.operation.ruleId, 'liveness');

  const blank = planVmNoisyUpdate(rules, { samplingId: 'platform-noise', ruleId: 'healthz', rule: { name: null, percentageAtMost: 3 } });
  assert.equal(noisy(blank)[0].name, 'healthz', 'a blank name keeps the current one');
  assert.throws(() => planVmNoisyUpdate(rules, { samplingId: 'platform-noise', ruleId: 'healthz', rule: { name: 'metrics scrape' } }), /already exists/);
});

test('turning an operation on in a disabled rule turns the rule on and keeps the others off', () => {
  const rules = rulesOf(samplingRule('platform-noise', [healthz, stripe], false));
  const write = planVmNoisyUpdate(rules, { samplingId: 'platform-noise', ruleId: 'stripe', rule: { disabled: false } });
  assert.equal(write.input.enabled, true);
  assert.deepEqual(noisy(write), [{ ...healthzWire, disabled: true }, stripeWire]);
  assert.equal(write.operation.disabled, false);

  const stillOff = planVmNoisyUpdate(rules, { samplingId: 'platform-noise', ruleId: 'stripe', rule: { disabled: true, percentageAtMost: 20 } });
  assert.equal(stillOff.input.enabled, false);
  assert.equal(stillOff.operation.disabled, true);
});

test('delete removes one operation, and the rule with its last one', () => {
  const rules = rulesOf(samplingRule('platform-noise', [healthz, metrics]), samplingRule('payments', [stripe]));
  const one = planVmNoisyDelete(rules, { samplingId: 'platform-noise', ruleId: 'healthz' });
  assert.equal(one.kind, 'update');
  assert.deepEqual(noisy(one), [metricsWire]);
  assert.deepEqual(planVmNoisyDelete(rules, { samplingId: 'payments', ruleId: 'stripe' }), { kind: 'delete', ruleName: 'payments' });
});

test('a change to a rule or operation that is gone asks for a refresh', () => {
  const rules = rulesOf(samplingRule('platform-noise', [healthz]));
  assert.throws(() => planVmNoisyUpdate(rules, { samplingId: 'gone', ruleId: 'healthz', rule: { disabled: true } }), /sampling rule is no longer on the agent/);
  assert.throws(() => planVmNoisyUpdate(rules, { samplingId: 'platform-noise', ruleId: 'gone', rule: { disabled: true } }), /noisy operation is no longer on the agent/);
  assert.throws(() => planVmNoisyDelete(rules, { samplingId: 'platform-noise', ruleId: 'gone' }), /noisy operation is no longer on the agent/);
});

test('the Sampling page needs agents-api v0.33.0', () => {
  assert.equal(reportsVmSampling('0.32.4', 'v0.1.115'), false);
  assert.equal(reportsVmSampling('0.33.0', 'v0.1.116'), true);
  assert.equal(reportsVmSampling('v0.38.1', 'v0.1.127'), true);
  assert.equal(reportsVmSampling('development', 'development'), true, 'local builds get the newest dialect');
  assert.equal(reportsVmSampling(undefined, 'v0.1.90'), false, 'agents without a schema version predate sampling');
  assert.equal(reportsVmSampling(undefined, undefined), false);
});
