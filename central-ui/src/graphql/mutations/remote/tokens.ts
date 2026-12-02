import type { VersionedRemoteFetch } from '@/types';
import { PlatformType } from '@odigos/ui-kit/types';

// K8s only. VM agents have no `updateApiToken`: they take the token through the
// dialect's `updateOnPremLicense` (see the UPDATE_TOKEN VmSpec in the adapter).
export const UPDATE_TOKEN: VersionedRemoteFetch = {
  [PlatformType.K8s]: {
    'v1.11': `
  mutation UpdateApiToken($token: String!) {
    updateApiToken(token: $token)
  }`,
  },
};
