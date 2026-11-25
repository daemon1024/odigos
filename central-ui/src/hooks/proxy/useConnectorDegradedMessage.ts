import { useQuery } from '@apollo/client/react';
import { GET_COMPUTE_PLATFORMS } from '@/graphql';
import type { ComputePlatform } from '@/types';
import { PlatformType, StatusType } from '@odigos/ui-kit/types';
import { useProxy } from './useProxy';

// Why the selected cloud connector is degraded (e.g. the cloud permissions its identity is missing), or null.
export const useConnectorDegradedMessage = (): string | null => {
  const { proxyID, platformType } = useProxy();
  const isConnector = platformType === PlatformType.Connector;
  const { data } = useQuery<{ computePlatforms?: ComputePlatform[] }>(GET_COMPUTE_PLATFORMS, { skip: !isConnector });

  const connector = data?.computePlatforms?.find((cp) => cp.id === proxyID);
  if (!isConnector || connector?.status !== StatusType.Warning) return null;
  return connector.statusMessage || null;
};
