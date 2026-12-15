'use client';

import React from 'react';
import { ROUTES } from '@/utils';
import { useRouter } from 'next/navigation';
import { InterrogationGuard } from '../interrogations/interrogation-guard';
import { InterrogationActiveChangesPage } from '@odigos/ui-kit/containers';

export default function Page() {
  const router = useRouter();

  return (
    <InterrogationGuard>
      <InterrogationActiveChangesPage onOpenInterrogation={(id) => router.push(`${ROUTES.INTERROGATIONS}?id=${encodeURIComponent(id)}`)} onBack={() => router.push(ROUTES.INTERROGATIONS)} />
    </InterrogationGuard>
  );
}
