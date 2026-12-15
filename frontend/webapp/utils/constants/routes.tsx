export const ROUTES = {
  ROOT: '/',
  ONBOARDING: '/onboarding',
  OVERVIEW: '/overview',
  INSIGHTS: '/insights',
  SERVICE_MAP: '/service-map',
  COLLECTORS: '/collectors',
  SETTINGS: '/settings',
  SAMPLING: '/sampling',
  PROFILING: '/profiling',
  URL_TEMPLATIZATION: '/url-templatization',
  INTERROGATIONS: '/interrogations',
  // Top level, not /interrogations/changes: the static export would put an `interrogations/` directory next to
  // interrogations.html, and the server would serve the directory for /interrogations.
  INTERROGATION_CHANGES: '/interrogation-changes',

  // legacy routes
  CHOOSE_STREAM: '/choose-stream',
  CHOOSE_SOURCES: '/choose-sources',
  CHOOSE_DESTINATION: '/choose-destination',
  SETUP_SUMMARY: '/setup-summary',
};

export const SKIP_TO_SUMMERY_QUERY_PARAM = 'skipToSummary';

const IS_DEV = process.env.NODE_ENV === 'development';
const HAS_WINDOW = typeof window !== 'undefined';
const DEFAULT = 'http://localhost:8085';

const BACKEND_HTTP_ORIGIN = IS_DEV || !HAS_WINDOW ? DEFAULT : window.location.origin;

export const API = {
  BACKEND_HTTP_ORIGIN,
  GRAPHQL: `${BACKEND_HTTP_ORIGIN}/graphql`,
  EVENTS: `${BACKEND_HTTP_ORIGIN}/api/events`,
};
