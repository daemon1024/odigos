import {
  RuleType,
  type CreateInstrumentationRuleInput,
  type GetInstrumentationRulesQuery,
  type NoisyOperationInput,
  type SamplingSourceScopesInput,
  type UpdateInstrumentationRuleInput,
} from '@odigos/vmagent-api-apollo-client';
import type { GetSamplingRulesData, SamplingRuleCreateVars, SamplingRuleDeleteVars, SamplingRuleUpdateVars } from '@odigos/ui-kit/contexts';
import type { HeadSamplingOperationMatcher, K8sResourceKind, NoisyOperationRule, NoisyOperationRuleInput, SamplingRules, SourcesScopes, SourcesScopesInput } from '@odigos/ui-kit/types';
import { stripEmpty } from './utils';

// A VM agent keeps noisy-operation sampling as instrumentation rules of type `Sampling` (agents-api v0.33.0+): each
// rule holds a list of noisy operations, and each operation is addressed by its name, which the agent requires and
// keeps unique within the rule. The kit's Sampling page models the same thing as groups (`SamplingRules`, id = rule
// name) of rules (`NoisyOperationRule`, id = operation name), and edits one operation at a time. The agent has no
// per-operation mutation, so every write reads the rules, changes one operation, and writes its whole rule back:
// these helpers plan that write.

type VmRule = GetInstrumentationRulesQuery['instrumentationRules'][number];
export type VmSamplingRule = Extract<VmRule, { __typename: 'SamplingRule' }>;
type VmNoisyOperation = NonNullable<NonNullable<VmSamplingRule['config']>['noisyOperations']>[number];

// VM sources all live in one namespace in Central (see vm-sources); a scope names services only, and the kit matches
// them to sources by name, so the kind stays empty.
const VM_SOURCE_NAMESPACE = 'default';
// The rule Central creates when the agent has none yet.
export const NEW_VM_SAMPLING_RULE_NAME = 'noisy-operations';

const isSamplingRule = (rule: VmRule): rule is VmSamplingRule => rule.ruleType === RuleType.Sampling;

/** The agent's sampling rules, from a `GetInstrumentationRules` response (none on agents that predate them). */
export const vmSamplingRulesOf = (data: GetInstrumentationRulesQuery | null | undefined): VmSamplingRule[] => (data?.instrumentationRules ?? []).filter(isSamplingRule);

const noisyOperationsOf = (rule: VmSamplingRule): VmNoisyOperation[] => rule.config?.noisyOperations ?? [];

// ----- read: agent -> kit -----

const toKitScopes = (scopes: VmNoisyOperation['sourceScopes']): SourcesScopes | null => {
  const services = scopes?.services ?? [];
  const languages = scopes?.languages ?? [];
  if (!services.length && !languages.length) return null;
  return { sources: services.map((name) => ({ namespace: VM_SOURCE_NAMESPACE, kind: '' as K8sResourceKind, name })), namespaces: [], languages };
};

const toKitOperation = (operation: VmNoisyOperation['operation']): HeadSamplingOperationMatcher | null => {
  const { httpServer, httpClient } = operation ?? {};
  if (!httpServer && !httpClient) return null;
  return {
    httpServer: httpServer ? { route: httpServer.route ?? null, routePrefix: httpServer.routePrefix ?? null, method: httpServer.method ?? null } : null,
    httpClient: httpClient
      ? {
          serverAddress: httpClient.serverAddress ?? null,
          templatedPath: httpClient.templatedPath ?? null,
          templatedPathPrefix: httpClient.templatedPathPrefix ?? null,
          method: httpClient.method ?? null,
        }
      : null,
  };
};

// The agent applies an operation only when both it and its rule are enabled, so a disabled rule shows its operations
// as disabled.
const toKitNoisyRule = (operation: VmNoisyOperation | NoisyOperationInput, ruleEnabled: boolean): NoisyOperationRule => ({
  ruleId: operation.name,
  name: operation.name,
  disabled: !!operation.disabled || !ruleEnabled,
  notes: operation.notes ?? null,
  sourceScopes: toKitScopes(operation.sourceScopes),
  operation: toKitOperation(operation.operation as VmNoisyOperation['operation']),
  percentageAtMost: operation.percentageAtMost ?? null,
});

/** `GetInstrumentationRules` -> `GET_SAMPLING_RULES`: one group per sampling rule, noisy operations only. */
export const mapVmSamplingRules = (data: GetInstrumentationRulesQuery | null | undefined): GetSamplingRulesData => ({
  samplingRules: vmSamplingRulesOf(data).map((rule): SamplingRules => ({
    id: rule.name,
    name: rule.name,
    noisyOperations: noisyOperationsOf(rule).map((operation) => toKitNoisyRule(operation, rule.enabled)),
    highlyRelevantOperations: [],
    costReductionRules: [],
  })),
});

// ----- write: kit -> agent -----

const unique = (values: string[]): string[] => Array.from(new Set(values));

// Sources are matched by service name on the agent; namespaces don't exist there.
const toWireScopes = (scopes: SourcesScopesInput | null | undefined): SamplingSourceScopesInput | undefined => {
  const services = unique((scopes?.sources ?? []).map((source) => stripEmpty(source.name)).filter((name): name is string => !!name));
  const languages = unique((scopes?.languages ?? []).map((language) => stripEmpty(language)).filter((language): language is string => !!language));
  if (!services.length && !languages.length) return undefined;
  return { ...(services.length ? { services } : {}), ...(languages.length ? { languages } : {}) };
};

const toWireOperation = (operation: HeadSamplingOperationMatcher | null | undefined): NoisyOperationInput['operation'] => {
  const { httpServer, httpClient } = operation ?? {};
  if (httpServer) {
    const route = stripEmpty(httpServer.route);
    const routePrefix = stripEmpty(httpServer.routePrefix);
    const method = stripEmpty(httpServer.method);
    return { httpServer: { ...(route ? { route } : {}), ...(routePrefix ? { routePrefix } : {}), ...(method ? { method } : {}) } };
  }
  if (httpClient) {
    const serverAddress = stripEmpty(httpClient.serverAddress);
    const templatedPath = stripEmpty(httpClient.templatedPath);
    const templatedPathPrefix = stripEmpty(httpClient.templatedPathPrefix);
    const method = stripEmpty(httpClient.method);
    return {
      httpClient: { ...(serverAddress ? { serverAddress } : {}), ...(templatedPath ? { templatedPath } : {}), ...(templatedPathPrefix ? { templatedPathPrefix } : {}), ...(method ? { method } : {}) },
    };
  }
  return undefined;
};

// An operation as the agent stores it, sent back unchanged when another operation of its rule changes.
const toWireNoisyOperation = (operation: VmNoisyOperation): NoisyOperationInput => {
  const notes = stripEmpty(operation.notes);
  const sourceScopes = toWireScopes(toKitScopes(operation.sourceScopes));
  const wireOperation = toWireOperation(toKitOperation(operation.operation));
  return {
    name: operation.name,
    ...(operation.disabled ? { disabled: true } : {}),
    ...(notes ? { notes } : {}),
    ...(sourceScopes ? { sourceScopes } : {}),
    ...(wireOperation ? { operation: wireOperation } : {}),
    ...(operation.percentageAtMost != null ? { percentageAtMost: operation.percentageAtMost } : {}),
  };
};

// A short name for an operation the user left unnamed, e.g. `GET /healthz` or `api.stripe.com/v1/*`: the agent
// needs one, and the page lists rules by it.
const describeOperation = (operation: NoisyOperationInput['operation']): string => {
  const server = operation?.httpServer;
  if (server) {
    const path = server.route ?? (server.routePrefix ? `${server.routePrefix}*` : undefined);
    return [server.method, path].filter(Boolean).join(' ') || 'HTTP server operations';
  }
  const client = operation?.httpClient;
  if (client) {
    const path = client.templatedPath ?? (client.templatedPathPrefix ? `${client.templatedPathPrefix}*` : undefined);
    const target = [client.serverAddress, path].filter(Boolean).join('');
    return [client.method, target].filter(Boolean).join(' ') || 'HTTP client operations';
  }
  return 'All operations';
};

const uniqueName = (base: string, taken: Set<string>): string => {
  if (!taken.has(base)) return base;
  let n = 2;
  while (taken.has(`${base} (${n})`)) n++;
  return `${base} (${n})`;
};

const has = <T extends object>(input: T, key: keyof T): boolean => Object.prototype.hasOwnProperty.call(input, key) && input[key] !== undefined;

const duplicateNameError = (name: string) => new Error(`A noisy operation named "${name}" already exists in this sampling rule. Choose another name.`);
const STALE_RULE_ERROR = 'This sampling rule is no longer on the agent. Refresh the page and try again.';
const STALE_OPERATION_ERROR = 'This noisy operation is no longer on the agent. Refresh the page and try again.';

export type VmSamplingWrite =
  | { kind: 'create'; input: CreateInstrumentationRuleInput; operation: NoisyOperationRule }
  | { kind: 'update'; input: UpdateInstrumentationRuleInput; operation?: NoisyOperationRule }
  | { kind: 'delete'; ruleName: string };

// The whole rule with `operations` as its noisy operations. Turning an operation on in a disabled rule turns the
// rule on, and turns its other operations off: the page showed them off, and they should stay so.
const ruleUpdate = (rule: VmSamplingRule, operations: NoisyOperationInput[], changed?: string): { input: UpdateInstrumentationRuleInput; enabled: boolean } => {
  const changedOp = operations.find((operation) => operation.name === changed);
  const enable = !rule.enabled && !!changedOp && !changedOp.disabled;
  const noisyOperations = enable ? operations.map((operation) => (operation.name === changed ? operation : { ...operation, disabled: true })) : operations;
  const notes = stripEmpty(rule.notes);
  return {
    input: { name: rule.name, ruleType: RuleType.Sampling, enabled: rule.enabled || enable, ...(notes ? { notes } : {}), sampling: { noisyOperations } },
    enabled: rule.enabled || enable,
  };
};

/** Adds a noisy operation to the kit's group, or to a new sampling rule when the agent has none. */
export const planVmNoisyCreate = (rules: VmSamplingRule[], { samplingId, rule: input }: SamplingRuleCreateVars<NoisyOperationRuleInput>): VmSamplingWrite => {
  const target = rules.find((rule) => rule.name === samplingId) ?? rules[0];
  const existing = target ? noisyOperationsOf(target) : [];
  const taken = new Set(existing.map((operation) => operation.name));
  const operation = toWireOperation(input.operation);
  const named = stripEmpty(input.name);
  if (named && taken.has(named)) throw duplicateNameError(named);
  const notes = stripEmpty(input.notes);
  const sourceScopes = toWireScopes(input.sourceScopes);
  const created: NoisyOperationInput = {
    name: named ?? uniqueName(describeOperation(operation), taken),
    ...(input.disabled ? { disabled: true } : {}),
    ...(notes ? { notes } : {}),
    ...(sourceScopes ? { sourceScopes } : {}),
    ...(operation ? { operation } : {}),
    ...(input.percentageAtMost != null ? { percentageAtMost: input.percentageAtMost } : {}),
  };

  if (!target) {
    const input: CreateInstrumentationRuleInput = { name: NEW_VM_SAMPLING_RULE_NAME, ruleType: RuleType.Sampling, enabled: true, sampling: { noisyOperations: [created] } };
    return { kind: 'create', input, operation: toKitNoisyRule(created, true) };
  }
  const { input: update, enabled } = ruleUpdate(target, [...existing.map(toWireNoisyOperation), created], created.name);
  return { kind: 'update', input: update, operation: toKitNoisyRule(created, enabled) };
};

/**
 * Changes one noisy operation. Only the fields the kit sent change: a bulk enable or disable sends `disabled` alone,
 * and the operation keeps the rest. A blank name keeps the current one, which is also the operation's id.
 */
export const planVmNoisyUpdate = (rules: VmSamplingRule[], { samplingId, ruleId, rule: input }: SamplingRuleUpdateVars<NoisyOperationRuleInput>): VmSamplingWrite => {
  const target = rules.find((rule) => rule.name === samplingId);
  if (!target) throw new Error(STALE_RULE_ERROR);
  const existing = noisyOperationsOf(target);
  const index = existing.findIndex((operation) => operation.name === ruleId);
  if (index === -1) throw new Error(STALE_OPERATION_ERROR);

  const current = toWireNoisyOperation(existing[index]);
  const name = (has(input, 'name') && stripEmpty(input.name)) || current.name;
  if (name !== current.name && existing.some((operation) => operation.name === name)) throw duplicateNameError(name);
  // A disabled rule shows its operations as disabled, so a form saved as shown keeps the operation off.
  const disabled = has(input, 'disabled') && input.disabled !== null ? !!input.disabled : !!current.disabled;
  const notes = has(input, 'notes') ? stripEmpty(input.notes) : current.notes;
  const sourceScopes = has(input, 'sourceScopes') ? toWireScopes(input.sourceScopes) : current.sourceScopes;
  const operation = has(input, 'operation') ? toWireOperation(input.operation) : current.operation;
  const percentageAtMost = has(input, 'percentageAtMost') ? input.percentageAtMost : current.percentageAtMost;
  const updated: NoisyOperationInput = {
    name,
    ...(disabled ? { disabled: true } : {}),
    ...(notes ? { notes } : {}),
    ...(sourceScopes ? { sourceScopes } : {}),
    ...(operation ? { operation } : {}),
    ...(percentageAtMost != null ? { percentageAtMost } : {}),
  };

  const operations = existing.map((operation, i) => (i === index ? updated : toWireNoisyOperation(operation)));
  const { input: update, enabled } = ruleUpdate(target, operations, name);
  return { kind: 'update', input: update, operation: toKitNoisyRule(updated, enabled) };
};

/** Removes one noisy operation; the agent keeps no empty sampling rule, so removing the last one deletes the rule. */
export const planVmNoisyDelete = (rules: VmSamplingRule[], { samplingId, ruleId }: SamplingRuleDeleteVars): VmSamplingWrite => {
  const target = rules.find((rule) => rule.name === samplingId);
  if (!target) throw new Error(STALE_RULE_ERROR);
  const existing = noisyOperationsOf(target);
  if (!existing.some((operation) => operation.name === ruleId)) throw new Error(STALE_OPERATION_ERROR);
  const remaining = existing.filter((operation) => operation.name !== ruleId).map(toWireNoisyOperation);
  if (!remaining.length) return { kind: 'delete', ruleName: target.name };
  return { kind: 'update', input: ruleUpdate(target, remaining).input };
};
