import type { UpdateTokenResult } from '@odigos/ui-kit/contexts';
import type { TokenPayload } from '@odigos/ui-kit/types';

// A VM agent's on-prem token is its license.jwt. agents-api has no `apiTokens`
// (that is the K8s frontend's surface); the agent reports its license through
// `onPremLicense` (v0.38.0) and replaces it through `updateOnPremLicense`
// (v0.22.0). The kit's token slots keep the K8s shape, so these map between them.

type VmOnPremLicenseEnvelope = {
  onPremLicense?: {
    state: 'VALID' | 'EXPIRED' | 'MISSING' | 'UNREADABLE' | 'INVALID' | 'NOT_ENFORCED';
    expiresAt?: string | null;
    error?: string | null;
  } | null;
};

/**
 * Agents-api `onPremLicense` → kit `GET_TOKENS` slot: one token when the agent
 * read an expiry from its license (VALID or EXPIRED), none otherwise. The agent
 * never returns the token itself or who it was issued to, so those stay empty.
 */
export const mapVmOnPremLicense = (data: unknown): TokenPayload[] => {
  const license = (data as VmOnPremLicenseEnvelope | null | undefined)?.onPremLicense;
  const expiresAt = license?.expiresAt ? Date.parse(license.expiresAt) : NaN;
  if (!license || Number.isNaN(expiresAt)) return [];
  return [{ token: '', name: '', issuedAt: 0, expiresAt, ...(license.error ? { message: license.error } : {}) }];
};

/** Agents-api `updateOnPremLicense` → kit `UPDATE_TOKEN` slot. */
export const mapVmUpdateOnPremLicense = (data: unknown): UpdateTokenResult => ({
  updateApiToken: (data as { updateOnPremLicense?: boolean } | null | undefined)?.updateOnPremLicense === true,
});
