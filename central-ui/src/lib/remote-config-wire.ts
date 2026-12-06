import type { RemoteConfigInput } from '@/types';

/**
 * The proxy's `updateRemoteConfig(config: RemoteConfigInput!)` input from the Cluster Configuration drawer's form data.
 * Only what `RemoteConfigInput` takes is forwarded, so a field the drawer adds must be added here too, or it's dropped
 * and the write saves nothing: `rollout`, `collectorGateway` (the https proxy, v1.41+) and
 * `profiling.memory.allocations` (v1.41+). The drawer writes the v1.41 fields only to clusters that take them.
 */
export const toRemoteConfigWire = (formData: RemoteConfigInput | undefined): { config: RemoteConfigInput } => {
  const collectorGateway = formData?.collectorGateway ? { httpsProxyAddress: formData.collectorGateway.httpsProxyAddress, noProxy: formData.collectorGateway.noProxy } : undefined;
  const allocations = formData?.profiling?.memory?.allocations;
  const profiling = allocations !== undefined ? { memory: { allocations } } : undefined;
  return { config: { rollout: formData?.rollout, collectorGateway, profiling } };
};
