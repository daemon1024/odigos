import type { Team, User } from './auth';
import type { Connection } from '@odigos/ui-kit/types';

// A cloud connector's last check of its identity's permissions (OdigosCloudConnector status.permissions).
export interface CloudConnectorPermissions {
  principal?: string | null;
  verified: boolean;
  message?: string | null;
  missing: string[];
  restricted: string[];
  optional: string[];
  extrasChecked: boolean;
  extra: string[];
  broad: string[];
  checkedAt?: number | null;
}

export interface ComputePlatform extends Connection {
  // agents-api GraphQL schema version reported by VM proxies; null/undefined for k8s.
  // Used to pick the agents-api dialect for VM proxies (see odigos-api-adapter).
  graphqlSchemaVersion?: string | null;
  users?: User[];
  teams?: Team[];
  // Why the platform has its status, e.g. a degraded connector's missing permissions.
  statusMessage?: string | null;
  // Null on other platforms and until the connector reports a check.
  cloudConnectorPermissions?: CloudConnectorPermissions | null;
}

export interface ComputePlatformInput {
  addUserIds: string[];
  removeUserIds: string[];
  addTeamIds: string[];
  removeTeamIds: string[];
}
