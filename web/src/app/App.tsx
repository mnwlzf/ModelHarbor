import { lazy, Suspense } from 'react';
import { BrowserRouter, Navigate, Route, Routes, useLocation } from 'react-router-dom';
import { QueryClientProvider } from '@tanstack/react-query';
import { App as AntdApp, Skeleton } from 'antd';
import { AuthProvider, useAuth } from './auth';
import { RuntimeProvider } from './runtime';
import { ThemeProvider } from './theme';
import AppShell, { RequireAuth } from './AppShell';
import { routeChunks } from './routes';
import { queryClient } from '@/lib/query-client';

const LoginPage = lazy(routeChunks['/login']);
const OverviewPage = lazy(routeChunks['/']);
const UpstreamPage = lazy(routeChunks['/upstream']);
const SiteKeysPage = lazy(routeChunks['/upstream/sites']);
const RoutingPage = lazy(routeChunks['/routing']);
const KeysPage = lazy(routeChunks['/keys']);
const RequestsPage = lazy(routeChunks['/requests']);
const CostPage = lazy(routeChunks['/cost']);
const ReportsPage = lazy(routeChunks['/reports']);
const ProfitPage = lazy(routeChunks['/profit']);
const PricingPage = lazy(routeChunks['/pricing']);
const CachePage = lazy(routeChunks['/cache']);
const RuntimePage = lazy(routeChunks['/runtime']);
const SettingsPage = lazy(routeChunks['/settings']);
const NotFoundPage = lazy(routeChunks['/404']);

function PublicOnly() {
  const { authenticated } = useAuth();
  if (authenticated) return <Navigate to="/" replace />;
  return (
    <Suspense fallback={<div className="p-6"><Skeleton active paragraph={{ rows: 6 }} /></div>}>
      <LoginPage />
    </Suspense>
  );
}

function LegacyRedirect({ to }: { to: string }) {
  const location = useLocation();
  return <Navigate to={{ pathname: to, search: location.search }} replace />;
}

function TrafficRedirect() {
  const location = useLocation();
  const tab = new URLSearchParams(location.search).get('tab');
  return <Navigate to={{ pathname: tab === 'cost' ? '/cost' : '/requests', search: location.search }} replace />;
}

export default function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <AuthProvider>
        <ThemeProvider>
          <RuntimeProvider>
            <AntdApp>
              <BrowserRouter>
                <Routes>
                  <Route path="/login" element={<PublicOnly />} />
                  <Route element={<RequireAuth />}>
                    <Route path="/sites" element={<LegacyRedirect to="/upstream" />} />
                    <Route path="/logs" element={<LegacyRedirect to="/requests" />} />
                    <Route path="/consumption" element={<LegacyRedirect to="/cost" />} />
                    <Route path="/probe-flow" element={<LegacyRedirect to="/runtime" />} />
                    <Route path="/traffic" element={<TrafficRedirect />} />
                    <Route element={<AppShell />}>
                      <Route index element={<OverviewPage />} />
                      <Route path="/upstream" element={<UpstreamPage />} />
                      <Route path="/upstream/sites/:siteId" element={<SiteKeysPage />} />
                      <Route path="/routing" element={<RoutingPage />} />
                      <Route path="/keys" element={<KeysPage />} />
                      <Route path="/requests" element={<RequestsPage />} />
                      <Route path="/cost" element={<CostPage />} />
                      <Route path="/reports" element={<ReportsPage />} />
                      <Route path="/profit" element={<ProfitPage />} />
                      <Route path="/pricing" element={<PricingPage />} />
                      <Route path="/cache" element={<CachePage />} />
                      <Route path="/runtime" element={<RuntimePage />} />
                      <Route path="/settings" element={<SettingsPage />} />
                      <Route path="/404" element={<NotFoundPage />} />
                      <Route path="*" element={<NotFoundPage />} />
                    </Route>
                  </Route>
                </Routes>
              </BrowserRouter>
            </AntdApp>
          </RuntimeProvider>
        </ThemeProvider>
      </AuthProvider>
    </QueryClientProvider>
  );
}
