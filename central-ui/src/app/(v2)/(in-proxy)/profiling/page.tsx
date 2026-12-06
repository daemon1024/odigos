'use client';

import React, { Suspense, useCallback } from 'react';
import { ROUTES } from '@/utils';
import { useProxy } from '@/hooks';
import { PlatformType } from '@odigos/ui-kit/types';
import { Profiling } from '@odigos/ui-kit/containers';
import { useRouter, useSearchParams } from 'next/navigation';

// The selected source (and one that couldn't be profiled) live in the URL, so the Overview can link to them.
function ProfilingPage() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const { platformType } = useProxy();

  // Memory allocation profiling, when it's off, offers this cluster's Settings searched for it. Only Kubernetes
  // clusters have a Settings page in Central.
  const onOpenSettings = useCallback((search: string) => router.push(`${ROUTES.SETTINGS}?${new URLSearchParams({ search })}`), [router]);

  return (
    <Profiling
      onOpenSettings={platformType === PlatformType.K8s ? onOpenSettings : undefined}
      unavailableSourceKey={searchParams.get('unavailableSource')}
      onUnavailableSourceDismiss={() => router.replace(ROUTES.PROFILING)}
      selectedSourceKey={searchParams.get('source')}
      onSelectedSourceKeyChange={(key) => router.push(key ? `${ROUTES.PROFILING}?${new URLSearchParams({ source: key })}` : ROUTES.PROFILING)}
    />
  );
}

export default function Page() {
  return (
    <Suspense>
      <ProfilingPage />
    </Suspense>
  );
}
