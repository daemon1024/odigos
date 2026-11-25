import { useEffect } from 'react';
import { StatusType } from '@odigos/ui-kit/types';
import { useQuery } from '@apollo/client/react';
import { useNotificationStore } from '@odigos/ui-kit/store';
import { GET_COMPUTE_PLATFORMS } from '@/graphql';
import type { CloudConnectorPermissions, ComputePlatform } from '@/types';

const targetFor = (connectorId: string) => `cloud-connector-permissions:${connectorId}`;

const alertFor = (name: string, permissions: CloudConnectorPermissions) => {
  const { missing } = permissions;
  if (missing.length) {
    return {
      type: StatusType.Warning,
      title: `${name}: missing ${missing.length} cloud permission${missing.length === 1 ? '' : 's'}`,
      message: `Add to ${permissions.principal || 'the connector identity'}: ${missing.join(', ')}`,
    };
  }
  if (!permissions.verified) {
    return { type: StatusType.Info, title: `${name}: cloud permissions not verified`, message: permissions.message || 'The connector could not check its permissions.' };
  }
  return null;
};

// Raises one notification per cloud connector whose identity is missing required permissions (or could
// not be checked), and replaces or clears it when the connector reports a new check. Reads the compute
// platforms the Connections page already fetched, so it adds no request.
export const useCloudConnectorPermissionAlerts = () => {
  const { notifications, addNotification, removeNotifications } = useNotificationStore();
  const { data } = useQuery<{ computePlatforms?: ComputePlatform[] }>(GET_COMPUTE_PLATFORMS, { fetchPolicy: 'cache-only' });

  useEffect(() => {
    for (const cp of data?.computePlatforms ?? []) {
      if (!cp.cloudConnectorPermissions) continue;

      const target = targetFor(cp.id);
      const existing = notifications.filter((n) => n.target === target);
      const alert = alertFor(cp.name, cp.cloudConnectorPermissions);
      if (!alert) {
        if (existing.length) removeNotifications(target);
        continue;
      }
      if (existing.some((n) => n.type === alert.type && n.title === alert.title && n.message === alert.message)) continue;

      if (existing.length) removeNotifications(target);
      addNotification({ ...alert, target });
    }
  }, [data, notifications, addNotification, removeNotifications]);
};
