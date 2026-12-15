'use client';

import React, { type PropsWithChildren } from 'react';
import { usePathname, useRouter } from 'next/navigation';
import styled from 'styled-components';
import { getNavbarContext, getNavbarIcons } from '@/utils';
import { CentralHeader } from '@/components';
import { PlatformType } from '@odigos/ui-kit/types';
import { reportsVmSampling } from '@/graphql/remote/vm-dialect';
import { Navbar } from '@odigos/ui-kit/components';
import { useProxy, useSSE, useTokenTracker } from '@/hooks';
import { ErrorBoundary, FlexColumn, FlexRow } from '@odigos/ui-kit/components';

// Kept in the returned JSX so it renders under `<OdigosProvider>` (now mounted by the
// shared `(v2)` layout) and inherits its values, instead of running at the root.
const Listeners = () => {
  useSSE();
  useTokenTracker();

  return null;
};

const ViewportColumn = styled(FlexColumn)`
  height: 100vh;
  overflow: hidden;
`;

const ContentRow = styled(FlexRow)`
  flex: 1;
  min-height: 0;
`;

function Layout({ children }: PropsWithChildren) {
  const router = useRouter();
  const pathname = usePathname();
  const { proxyID, proxyName, platformType, odigosVersion, graphqlSchemaVersion } = useProxy();
  const vmSampling = reportsVmSampling(graphqlSchemaVersion, odigosVersion);
  // A VM agent's settings are read and written through agents-api, which agents that report no schema version predate.
  const vmSettings = platformType === PlatformType.Vm && !!graphqlSchemaVersion;

  return (
    <ErrorBoundary>
      <Listeners />
      <ViewportColumn $gap={0}>
        <CentralHeader />
        <ContentRow $gap={0}>
          <Navbar height='calc(100vh - 60px)' icons={getNavbarIcons(router, pathname, proxyID, platformType, { vmSampling, vmSettings })} context={getNavbarContext(router, proxyName, platformType)} />
          {children}
        </ContentRow>
      </ViewportColumn>
    </ErrorBoundary>
  );
}

export default Layout;
