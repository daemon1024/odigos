import { Role } from '@/types';

// Human-friendly Title Case labels for roles. The `Role` enum values stay
// uppercase (backend contract); this map is the single source of truth for how
// a role is *displayed* (dropdown options, table badge, etc.).
export const ROLE_LABELS: Record<Role, string> = {
  [Role.OWNER]: 'Owner',
  [Role.ADMIN]: 'Admin',
  [Role.MAINTAINER]: 'Maintainer',
  [Role.VIEWER]: 'Viewer',
  [Role.NO_ACCESS]: 'No Access',
};
