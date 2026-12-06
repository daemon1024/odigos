import type { VersionedRemoteFetch } from '@/types';
import { PlatformType } from '@odigos/ui-kit/types';

export const GET_PROFILING_SLOTS: VersionedRemoteFetch = {
  [PlatformType.K8s]: {
    'v1.25': `
  query GetProfilingSlots {
    profilingSlots {
      activeKeys
      keysWithData
      totalBytesUsed
      slotMaxBytes
      maxSlots
      maxTotalBytesBudget
      slotTtlSeconds
    }
  }`,
  },
};

export const GET_SOURCE_PROFILING: VersionedRemoteFetch = {
  [PlatformType.K8s]: {
    'v1.25': `
  query GetSourceProfiling($namespace: String!, $kind: K8sResourceKind!, $name: String!) {
    computePlatform {
      source(sourceId: { namespace: $namespace, kind: $kind, name: $name }) {
        profiling {
          profileJson
        }
      }
    }
  }
`,
  },
};

// One allocation profile (`sampleType` alloc_space or alloc_objects), from odigos v1.41 (PLAT-2221). Kept apart from
// GET_SOURCE_PROFILING so an older cluster never answers CPU data for it: there's no bucket below v1.41 and no VM spec,
// so the kit sees the slot as unsupported and keeps the profile view on CPU.
export const GET_SOURCE_ALLOCATION_PROFILING: VersionedRemoteFetch = {
  [PlatformType.K8s]: {
    'v1.41': `
  query GetSourceAllocationProfiling($namespace: String!, $kind: K8sResourceKind!, $name: String!, $sampleType: String) {
    computePlatform {
      source(sourceId: { namespace: $namespace, kind: $kind, name: $name }) {
        profiling(sampleType: $sampleType) {
          profileJson
        }
      }
    }
  }
`,
  },
};

// VM-only: resolved from the vmagent `profileHotFunctions` dialect document
// (see VmSpec on GET_PROFILE_HOT_FUNCTIONS in odigos-api-adapter). No k8s bucket.
export const GET_PROFILE_HOT_FUNCTIONS: VersionedRemoteFetch = {};
