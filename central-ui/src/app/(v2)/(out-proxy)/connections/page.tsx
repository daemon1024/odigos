'use client';

import React, { useCallback, useMemo } from 'react';
import { useUserStore } from '@/store';
import { useAuth, useCloudConnectorPermissionAlerts, useProxy } from '@/hooks';
import { useNotificationStore } from '@odigos/ui-kit/store';
import { CentralConnectionsNext } from '@odigos/ui-kit/containers';
import { PlatformType, StatusType, type Connection, type CurrentUser, type UserRole } from '@odigos/ui-kit/types';

// A degraded connector (e.g. missing cloud permissions) is still connected, so it opens like a live connection;
// connectedAt tells it apart from a connector whose runtime never connected. Mirrors the kit's isLive.
const canOpen = (conn: Connection) =>
  conn.status === StatusType.Success || (conn.type === PlatformType.Connector && conn.status === StatusType.Warning && !!conn.connectedAt);

// `<CentralConnectionsNext>` is the OUT-OF-PROXY entry point: this page lists
// all connected proxy clusters and lets the user pick one. Connection
// list / create / delete run through `useOdigosApi().connectionsApi`
// (wired by the host adapter as bare central-backend ops). This page
// only supplies host-specific navigation (`selectProxy`) and version
// gates for bulk drawers.
//
// Apollo cache for the previous proxy is cleared by `useProxy` when this
// (out-of-proxy) page mounts — see `clearProxy` / `resetCache` (PLAT-1265).
//
// Once the user picks a cluster, `selectProxy(id)` updates the proxy store
// and the next page load (in-proxy routes) sees the right
// `proxyID`/`platformType`/`version` in the operation context.
export default function Page() {
  const { selectProxy } = useProxy();
  const { systemConfig } = useAuth();
  const { addNotification } = useNotificationStore();
  const { user } = useUserStore();
  // Central's roles and the kit's are the same strings. The kit offers Update token to Admins and Owners only.
  const currentUser = useMemo<CurrentUser | null>(() => (user ? { id: user.id, role: user.role as unknown as UserRole } : null), [user]);
  useCloudConnectorPermissionAlerts();

  const onClickConnection = useCallback(
    (conn: Connection) => {
      if (canOpen(conn)) {
        // Pass the row's Connection as fallback metadata so selectProxy does
        // not silently no-op if the useComputePlatformsCRUD observer is empty.
        selectProxy(conn.id, conn);
      } else {
        addNotification({ type: StatusType.Warning, title: 'Connection lost', message: 'Cannot connect to the platform', hideFromHistory: true });
      }
    },
    [selectProxy, addNotification],
  );

  return (
    <CentralConnectionsNext
      onClickConnection={onClickConnection}
      configMinSupportedVersion='1.16'
      snapshotMinSupportedVersion='1.21'
      centralVersion={systemConfig?.version}
      currentUser={currentUser}
    />
  );
}
