import type { VersionedRemoteFetch } from '@/types';
import { PlatformType } from '@odigos/ui-kit/types';

// K8s only. VM agents have no `apiTokens`: they report their license through the
// dialect's `onPremLicense` (see the GET_TOKENS VmSpec in the adapter).
export const GET_TOKENS: VersionedRemoteFetch = {
  [PlatformType.K8s]: {
    'v1.17': `
  query GetTokens {
    computePlatform {
      apiTokens {
        token
        name
        issuedAt
        expiresAt
        message
      }
    }
  }`,
    'v1.11': `
  query GetTokens {
    computePlatform {
      apiTokens {
        token
        name
        issuedAt
        expiresAt
      }
    }
  }`,
  },
};
