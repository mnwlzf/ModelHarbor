// FR-FE-013: every page is registered with exactly one component library.
// The application shell is registered separately and is always antd.

export type UiKit = 'antd' | 'heroui';

export interface UiKitEntry {
  route: string;
  file: string;
  kit: UiKit;
  reason: string;
}

export const APP_SHELL: UiKitEntry = {
  route: 'shell',
  file: 'app/AppShell',
  kit: 'antd',
  reason: 'Application navigation shell is the registered antd exception.',
};

export const ROUTE_KITS: UiKitEntry[] = [
  { route: '/login', file: 'features/auth/LoginPage', kit: 'antd', reason: 'Single-field authentication form.' },
  { route: '/', file: 'features/overview/OverviewPage', kit: 'heroui', reason: 'Display-led overview cards and status presentation.' },
  { route: '/upstream', file: 'features/upstream/UpstreamPage', kit: 'antd', reason: 'Data-dense site, account and upstream key management.' },
  { route: '/upstream/sites/:siteId', file: 'features/upstream/SiteKeysPage', kit: 'antd', reason: 'Per-site upstream key table with account and sync tabs.' },
  { route: '/routing', file: 'features/routing/RoutingPage', kit: 'antd', reason: 'Model pool tables and route settings forms.' },
  { route: '/keys', file: 'features/keys/KeysPage', kit: 'antd', reason: 'Data-dense distribution key table and policy form.' },
  { route: '/requests', file: 'features/requests/RequestsPage', kit: 'antd', reason: 'Server-paginated request log with filters.' },
  { route: '/cost', file: 'features/cost/CostPage', kit: 'antd', reason: 'Billing ledger report: conclusion cards, tabs, server-paginated detail.' },
  { route: '/reports', file: 'features/reports/ReportsPage', kit: 'antd', reason: 'Usage overview, rankings and report drill-downs.' },
  { route: '/profit', file: 'features/profit/ProfitPage', kit: 'antd', reason: 'Profit report: date filters, conclusion cards and breakdown tables.' },
  { route: '/pricing', file: 'features/pricing/PricingPage', kit: 'antd', reason: 'Price audit tables, clickable stat filters and trend drawer.' },
  { route: '/cache', file: 'features/cache/CachePage', kit: 'antd', reason: 'Cache reuse report: cards, composition bars, trend and dimension tabs.' },
  { route: '/runtime', file: 'features/runtime/RuntimePage', kit: 'antd', reason: 'Probe overview, matrix and timeline tables.' },
  { route: '/settings', file: 'features/settings/SettingsPage', kit: 'antd', reason: 'Global settings and appearance forms.' },
  { route: '/404', file: 'features/not-found/NotFoundPage', kit: 'antd', reason: 'Simple result page.' },
];
