import { gql } from '@apollo/client';
import { INTERROGATION_CHANGE_FIELDS } from '../queries/interrogations';

// The pages refetch after each of these, so the result only needs the id and what changed.

// Errors carry the API's reason (source_busy, no_evidence, at_capacity, …) and details in extensions.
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
  mutation StopInterrogation($id: String!, $revertChanges: Boolean) {
    stopInterrogation(id: $id, revertChanges: $revertChanges) {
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

export const APPLY_INTERROGATION_CHANGE_ACTION = gql`
  mutation ApplyInterrogationChangeAction($changeId: String!, $action: String!) {
    interrogationChangeAction(changeId: $changeId, action: $action) { ${INTERROGATION_CHANGE_FIELDS} }
  }
`;

export const REVERT_ALL_INTERROGATION_CHANGES = gql`
  mutation RevertAllInterrogationChanges($source: K8sWorkloadIdInput) {
    revertAllInterrogationChanges(source: $source)
  }
`;
