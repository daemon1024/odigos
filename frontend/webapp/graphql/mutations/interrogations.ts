import { gql } from '@apollo/client';
import { INTERROGATION_CHANGE_FIELDS } from '../queries/interrogations';

// The pages refetch after each of these, so the result only needs the id and what changed.

// Errors carry the API's reason (source_busy, no_evidence, …) and details in extensions.
export const START_INTERROGATION = gql`
  mutation StartInterrogation($input: StartInterrogationInput!) {
    startInterrogation(input: $input) {
      id
      displayId
      status
    }
  }
`;

export const STOP_INTERROGATION = gql`
  mutation StopInterrogation($id: String!, $changes: String) {
    stopInterrogation(id: $id, changes: $changes) {
      id
      status
    }
  }
`;

export const EXTEND_INTERROGATION = gql`
  mutation ExtendInterrogation($id: String!, $seconds: Int!) {
    extendInterrogation(id: $id, seconds: $seconds) {
      id
      deadlineAt
      extendedSeconds
    }
  }
`;

// Errors carry reason run_open while the change's run is open.
export const SET_INTERROGATION_CHANGE_ENABLED = gql`
  mutation SetInterrogationChangeEnabled($interrogationId: String!, $ruleName: String!, $enabled: Boolean!) {
    setInterrogationChangeEnabled(interrogationId: $interrogationId, ruleName: $ruleName, enabled: $enabled) { ${INTERROGATION_CHANGE_FIELDS} }
  }
`;

export const DISABLE_ALL_INTERROGATION_CHANGES = gql`
  mutation DisableAllInterrogationChanges($source: K8sWorkloadIdInput) {
    disableAllInterrogationChanges(source: $source)
  }
`;
