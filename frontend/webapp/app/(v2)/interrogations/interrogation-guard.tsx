'use client';

import React, { type FC, type PropsWithChildren, useEffect } from 'react';
import { ROUTES } from '@/utils';
import { useConfig } from '@/hooks';
import { useRouter } from 'next/navigation';
import { CenterThis, Loader } from '@odigos/ui-kit/components';

// The nav entry is already hidden when interrogation is disabled, so this guard
// only catches direct navigation to an interrogations page.
export const InterrogationGuard: FC<PropsWithChildren> = ({ children }) => {
  const router = useRouter();
  const { config } = useConfig();

  useEffect(() => {
    if (config && !config.interrogationEnabled) router.replace(ROUTES.OVERVIEW);
  }, [config, router]);

  if (!config?.interrogationEnabled) {
    return (
      <CenterThis style={{ height: '100%' }}>
        <Loader withSpinnerOld scaleSpinnerOld={2} />
      </CenterThis>
    );
  }

  return <>{children}</>;
};
