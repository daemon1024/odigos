import { ROUTES } from '../constants';
import { PlatformType, SVG } from '@odigos/ui-kit/types';
import type { NavbarContext, NavbarProps } from '@odigos/ui-kit/components';
import { getPlatformIcon, getPlatformLabel } from '@odigos/ui-kit/functions';
import { GatedFeature } from '@odigos/ui-kit/constants';
import { AppRouterInstance } from 'next/dist/shared/lib/app-router-context.shared-runtime';
import {
  ConnectionsIcon,
  OverviewIcon,
  PipelineCollectorIcon,
  ProfilingIcon,
  SamplingIcon,
  ServiceMapIcon,
  SettingsIcon,
  UrlTemplatizationIcon,
  UserSettingsIcon,
} from '@odigos/ui-kit/icons';

const getPayloadForIcon = (router: AppRouterInstance, currentPath: string, targetPath: string, label: string, icon: SVG): NavbarProps['icons'][number] => {
  return {
    id: targetPath,
    label,
    icon,
    selected: currentPath === targetPath,
    onClick: () => router.push(targetPath),
  };
};

// Outside a connection: Connections and Access Management. Inside one, only its pages; the menu's context header
// (`getNavbarContext`) names the connection and leads back to all of them.
// Kubernetes lists every page Odigos UI has except Insights, which Central doesn't serve, so pages gated off in the
// cluster still show why; a gated item (`gatedFeature`) is marked "Turned off" while its feature is. Cloud connectors
// add Collectors only — the page renders managed collectors there, and the Kubernetes pipeline view otherwise.
// VM agents add Profiling, Sampling Rules when they have them (`vmSampling`), and Settings when they report an agents-api
// schema (`vmSettings`). `Navbar` lists items under their group's label, with Settings at the bottom.
export const getNavbarIcons = (
  router: AppRouterInstance,
  currentPath: string,
  proxyID?: string,
  platformType?: PlatformType,
  { vmSampling = false, vmSettings = false }: { vmSampling?: boolean; vmSettings?: boolean } = {},
) => {
  const navIcons: NavbarProps['icons'] = [];
  const add = (path: string, label: string, icon: SVG, place: { group?: string; bottom?: boolean; gatedFeature?: GatedFeature } = {}) =>
    navIcons.push({ ...getPayloadForIcon(router, currentPath, path, label, icon), ...place });

  if (proxyID) {
    add(ROUTES.OVERVIEW, 'Overview', OverviewIcon);

    if (platformType === PlatformType.K8s) {
      add(ROUTES.SERVICE_MAP, 'Service Map', ServiceMapIcon, { group: 'Observe', gatedFeature: GatedFeature.ServiceMap });
      add(ROUTES.PROFILING, 'Profiling', ProfilingIcon, { group: 'Observe', gatedFeature: GatedFeature.Profiling });
      add(ROUTES.COLLECTORS, 'Collectors', PipelineCollectorIcon, { group: 'Pipeline' });
      add(ROUTES.SAMPLING, 'Sampling Rules', SamplingIcon, { group: 'Pipeline' });
      add(ROUTES.URL_TEMPLATIZATION, 'URL Templatization', UrlTemplatizationIcon, { group: 'Pipeline' });
      // Instrumentation Agents has no page for now, as in Odigos UI. Its GraphQL query and API adapter entry remain, so
      // bringing it back takes a page rendering the kit's InstrumentationAgents container, a route and a menu entry here.
      add(ROUTES.SETTINGS, 'Settings', SettingsIcon, { bottom: true });
    } else if (platformType === PlatformType.Connector) {
      add(ROUTES.COLLECTORS, 'Collectors', PipelineCollectorIcon, { group: 'Pipeline' });
    } else if (platformType === PlatformType.Vm) {
      add(ROUTES.PROFILING, 'Profiling', ProfilingIcon, { group: 'Observe' });
      if (vmSampling) add(ROUTES.SAMPLING, 'Sampling Rules', SamplingIcon, { group: 'Pipeline' });
      if (vmSettings) add(ROUTES.SETTINGS, 'Settings', SettingsIcon, { bottom: true });
    }
  } else {
    add(ROUTES.CONNECTIONS, 'Connections', ConnectionsIcon);
    add(ROUTES.ACCESS_MANAGEMENT, 'Access Management', UserSettingsIcon);
  }

  return navIcons;
};

/** The open connection, heading the menu: its name and kind, and the way back to all connections. */
export const getNavbarContext = (router: AppRouterInstance, proxyName?: string, platformType?: PlatformType): NavbarContext | undefined =>
  proxyName
    ? {
        label: proxyName,
        description: getPlatformLabel(platformType),
        icon: getPlatformIcon(platformType),
        backLabel: 'All connections',
        onBack: () => router.push(ROUTES.CONNECTIONS),
      }
    : undefined;
