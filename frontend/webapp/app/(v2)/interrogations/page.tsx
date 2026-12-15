'use client';

import React, { Suspense } from 'react';
import { ROUTES } from '@/utils';
import { InterrogationGuard } from './interrogation-guard';
import { useRouter, useSearchParams } from 'next/navigation';
import { InterrogationPage, InterrogationsPage } from '@odigos/ui-kit/containers';

// The page is a static export, so one interrogation is `/interrogations?id=<id>` rather than a dynamic segment.
const Interrogations = () => {
  const router = useRouter();
  const id = useSearchParams().get('id');

  if (id) return <InterrogationPage id={id} onBack={() => router.push(ROUTES.INTERROGATIONS)} />;

  return (
    <InterrogationsPage
      onOpenInterrogation={(runId) => router.push(`${ROUTES.INTERROGATIONS}?id=${encodeURIComponent(runId)}`)}
      onOpenActiveChanges={() => router.push(ROUTES.INTERROGATION_CHANGES)}
    />
  );
};

export default function Page() {
  return (
    <InterrogationGuard>
      <Suspense>
        <Interrogations />
      </Suspense>
    </InterrogationGuard>
  );
}
