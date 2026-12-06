import { gql } from '@apollo/client';

export const GET_PROFILING_SLOTS = gql`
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
  }
`;

export const GET_SOURCE_PROFILING = gql`
  query GetSourceProfiling($namespace: String!, $kind: K8sResourceKind!, $name: String!) {
    computePlatform {
      source(sourceId: { namespace: $namespace, kind: $kind, name: $name }) {
        profiling {
          profileJson
        }
      }
    }
  }
`;

// One allocation profile (sampleType alloc_space or alloc_objects) from the source's slot.
export const GET_SOURCE_ALLOCATION_PROFILING = gql`
  query GetSourceAllocationProfiling($namespace: String!, $kind: K8sResourceKind!, $name: String!, $sampleType: String) {
    computePlatform {
      source(sourceId: { namespace: $namespace, kind: $kind, name: $name }) {
        profiling(sampleType: $sampleType) {
          profileJson
        }
      }
    }
  }
`;
