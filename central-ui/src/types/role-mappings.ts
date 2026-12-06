import type { Role } from './auth';
import type { AuthProviderId } from './auth-providers';

export interface GroupRoleMapping {
  id: string;
  providerId: AuthProviderId;
  claimName: string;
  claimValue: string;
  role: Role;
  // Optional human-readable label shown instead of the raw claim value (GUID).
  displayName?: string | null;
}
