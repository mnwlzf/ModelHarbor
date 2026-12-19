import { Suspense, useCallback, useEffect, useMemo, useState } from 'react';
import { Outlet, useLocation, useNavigate, Navigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Breadcrumb,
  Button,
  ConfigProvider,
  Divider,
  Flex,
  Layout,
  Menu,
  Select,
  Spin,
  Skeleton,
  Tag,
  Tooltip,
  Typography,
  type MenuProps,
} from 'antd';
import {
  AimOutlined,
  BarChartOutlined,
  BranchesOutlined,
  BulbOutlined,
  ClockCircleOutlined,
  DashboardOutlined,
  DollarOutlined,
  DeploymentUnitOutlined,
  FileSearchOutlined,
  KeyOutlined,
  LogoutOutlined,
  MenuFoldOutlined,
  MenuUnfoldOutlined,
  MoonOutlined,
  RiseOutlined,
  SettingOutlined,
  TagsOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons';
import { useAuth } from './auth';
import { useRuntime } from './runtime';
import { useTheme } from './theme';
import { prefetchAllRoutes, prefetchRoute } from './routes';
import GlobalSearch from './GlobalSearch';
import { PageToolbarProvider } from './page-toolbar';
import { isFlushRoute } from './page-layout';
import { changeAppLanguage, LANGUAGES, type AppLanguage } from '@/i18n';
import { errorText } from '@/lib/errors';

const SIDER_KEY = 'mh.sider.collapsed';

const pageLabelKeys: Record<string, string> = {
  '/': 'nav.overview',
  '/upstream': 'nav.upstream',
  '/routing': 'nav.routing',
  '/keys': 'nav.keys',
  '/requests': 'nav.requests',
  '/cost': 'nav.cost',
  '/reports': 'nav.reports',
  '/profit': 'nav.profit',
  '/pricing': 'nav.pricing',
  '/cache': 'nav.cache',
  '/runtime': 'nav.runtime',
  '/settings': 'nav.settings',
  '/404': 'notFound.title',
};

export function RequireAuth() {
  const { authenticated } = useAuth();
  const location = useLocation();
  if (!authenticated) {
    return (
      <Navigate
        to="/login"
        replace
        state={{ from: `${location.pathname}${location.search}` }}
      />
    );
  }
  return <Outlet />;
}

export default function AppShell() {
  const { t, i18n: translator } = useTranslation('common');
  const { signOut } = useAuth();
  const { timeZone, status, statusLoading, statusError } = useRuntime();
  const { mode, toggleMode, tokens } = useTheme();
  const navigate = useNavigate();
  const location = useLocation();
  const queryClient = useQueryClient();
  const [collapsed, setCollapsed] = useState<boolean>(() => {
    const stored = window.localStorage.getItem(SIDER_KEY);
    if (stored === '1') return true;
    if (stored === '0') return false;
    return window.innerWidth < 1280;
  });
  // FR-UX-001: pages portal their utility actions into this slot, so the actions sit in
  // the shell bar instead of taking a row of the content area.
  const [toolbarSlot, setToolbarSlot] = useState<HTMLDivElement | null>(null);

  useEffect(() => {
    // FR-SU-006: an explicit local preference wins over responsive auto-collapse.
    if (window.localStorage.getItem(SIDER_KEY) !== null) return;
    const query = window.matchMedia('(max-width: 1279px)');
    const apply = () => {
      if (query.matches) setCollapsed(true);
    };
    apply();
    query.addEventListener('change', apply);
    return () => query.removeEventListener('change', apply);
  }, []);

  const toggleCollapsed = () => {
    setCollapsed((current) => {
      const next = !current;
      window.localStorage.setItem(SIDER_KEY, next ? '1' : '0');
      return next;
    });
  };

  // FR-UX-021: warm every page chunk shortly after the first paint, so the first
  // click on any menu item renders immediately instead of waiting for a download.
  useEffect(() => {
    const timer = window.setTimeout(() => prefetchAllRoutes(), 1200);
    return () => window.clearTimeout(timer);
  }, []);

  // Hover and keyboard focus warm a single chunk; the click then hits the cache.
  const menuLabel = useCallback(
    (path: string, text: string) => (
      <span onMouseEnter={() => prefetchRoute(path)} onFocus={() => prefetchRoute(path)}>
        {text}
      </span>
    ),
    [],
  );

  const menuItems = useMemo<MenuProps['items']>(
    () => [
      {
        type: 'group',
        label: t('nav.group.overview'),
        children: [
          { key: '/', icon: <DashboardOutlined />, label: menuLabel('/', t('nav.overview')) },
        ],
      },
      {
        type: 'group',
        label: t('nav.group.upstream'),
        children: [
          { key: '/upstream', icon: <TagsOutlined />, label: menuLabel('/upstream', t('nav.upstream')) },
        ],
      },
      {
        type: 'group',
        label: t('nav.group.distribution'),
        children: [
          { key: '/routing', icon: <BranchesOutlined />, label: menuLabel('/routing', t('nav.routing')) },
          { key: '/keys', icon: <KeyOutlined />, label: menuLabel('/keys', t('nav.keys')) },
        ],
      },
      {
        type: 'group',
        label: t('nav.group.usage'),
        children: [
          { key: '/requests', icon: <FileSearchOutlined />, label: menuLabel('/requests', t('nav.requests')) },
          { key: '/reports', icon: <BarChartOutlined />, label: menuLabel('/reports', t('nav.reports')) },
          { key: '/cost', icon: <DollarOutlined />, label: menuLabel('/cost', t('nav.cost')) },
          { key: '/profit', icon: <RiseOutlined />, label: menuLabel('/profit', t('nav.profit')) },
          { key: '/pricing', icon: <TagsOutlined />, label: menuLabel('/pricing', t('nav.pricing')) },
          { key: '/cache', icon: <ThunderboltOutlined />, label: menuLabel('/cache', t('nav.cache')) },
        ],
      },
      {
        type: 'group',
        label: t('nav.group.operations'),
        children: [
          { key: '/runtime', icon: <AimOutlined />, label: menuLabel('/runtime', t('nav.runtime')) },
        ],
      },
      {
        type: 'group',
        label: t('nav.group.settings'),
        children: [
          { key: '/settings', icon: <SettingOutlined />, label: menuLabel('/settings', t('nav.settings')) },
        ],
      },
    ],
    [t, menuLabel],
  );

  const language = translator.resolvedLanguage ?? translator.language ?? 'zh-CN';
  const languageOptions = useMemo(
    () =>
      LANGUAGES.map((item) => ({
        value: item,
        label:
          item === 'zh-CN'
            ? t('theme.languageZh')
            : item === 'en-US'
              ? t('theme.languageEn')
              : t('theme.languagePseudo'),
      })),
    [t],
  );

  // Sub-pages (for example /upstream/sites/:id) keep their section's label and
  // navigation highlight instead of falling back to "not found".
  const currentPath = pageLabelKeys[location.pathname]
    ? location.pathname
    : Object.keys(pageLabelKeys).find(
        (key) => key !== '/' && location.pathname.startsWith(`${key}/`),
      ) ?? '/404';
  const pageLabel = t(pageLabelKeys[currentPath]);
  // FR-UX-019: data pages render a full-height table whose own body scrolls, so their
  // content area must start at the very top of the render area: no divider and no padding
  // between the shell utility bar (theme switch) and the first pixel of page content.
  const flushContent = isFlushRoute(location.pathname);

  return (
    <Layout className="h-screen overflow-hidden">
      <Layout.Sider
        // DEC-011: the sidebar is light by default and only turns dark in dark mode,
        // so navigation and content share one ink instead of a black column.
        theme={mode === 'dark' ? 'dark' : 'light'}
        width={196}
        collapsedWidth={56}
        collapsed={collapsed}
        trigger={null}
        collapsible
        className="border-r border-separator"
      >
        <ConfigProvider
          theme={{
            token: {
              colorText: tokens.sidebarText,
              colorTextSecondary: tokens.sidebarText,
              colorTextHeading: tokens.sidebarText,
              // The navigation column is dense by design: a smaller base size lets
              // the whole menu fit in a narrower sidebar without truncating labels.
              fontSize: 13,
            },
          }}
        >
          <Flex vertical className="h-full">
            {/* FR-UX-001: the navigation shell owns a stable brand anchor, so the
                current page never has to compete with a second logo in the utility bar. */}
            <Flex align="center" gap="small" className="h-16 shrink-0 px-3">
              <DeploymentUnitOutlined aria-hidden="true" />
              {collapsed ? null : (
                <Flex vertical gap={0} className="min-w-0">
                  {/* FR-FE-002: no Tailwind arbitrary values — the brand anchor uses the
                      standard type scale (14px / 12px) instead of `text-[13px]` / `text-[11px]`. */}
                  <Typography.Text strong ellipsis className="text-sm leading-tight">
                    {t('app.name')}
                  </Typography.Text>
                  <Typography.Text ellipsis type="secondary" className="text-xs leading-tight">
                    {t('app.tagline')}
                  </Typography.Text>
                </Flex>
              )}
            </Flex>
            <Menu
              theme={mode === 'dark' ? 'dark' : 'light'}
              mode="inline"
              items={menuItems}
              selectedKeys={[currentPath]}
              onClick={({ key }) => navigate(key)}
              className="min-h-0 flex-1 overflow-auto"
            />
          </Flex>
        </ConfigProvider>
      </Layout.Sider>
      <Layout className="min-w-0">
        <Layout.Header className="flex items-center justify-between gap-3 px-4">
          {/* FR-UX-020: Layout.Header carries `line-height: 76px`, which its icon-only
              buttons inherit, so the icon span grows to the full header height and the
              click target extends ~19px above and below the visible 38px button. The
              utility goes on each button, not on the header: antd's header rule is
              unlayered and beats a Tailwind `@layer utilities` class on the same element,
              while a button has no unlayered line-height of its own to lose to. */}
          <div className="flex min-w-0 items-center gap-3">
            <Button
              type="text"
              className="leading-none"
              icon={collapsed ? <MenuUnfoldOutlined /> : <MenuFoldOutlined />}
              onClick={toggleCollapsed}
              aria-label={t(collapsed ? 'action.open' : 'action.close')}
            />
            <Divider type="vertical" className="hidden sm:block" />
            <Breadcrumb
              items={[
                { title: <DashboardOutlined aria-label={t('nav.overview')} /> },
                { title: pageLabel },
              ]}
            />
          </div>
          <div className="flex items-center gap-2">
            {statusLoading ? <Spin size="small" /> : null}
            <Tooltip title={t('tooltip.timezone')}>
              {/* The responsive toggle lives on a wrapper: antd's unlayered `.ant-tag`
                  display rule beats a Tailwind `hidden` utility on the tag itself. */}
              <span className="hidden xl:inline-flex">
                <Tag icon={<ClockCircleOutlined />} className="m-0">
                  {t('timezone.current', { timeZone })}
                </Tag>
              </span>
            </Tooltip>
            <div
              ref={setToolbarSlot}
              className="hidden items-center gap-2 empty:hidden lg:flex"
            />
            <GlobalSearch />
            <Tooltip title={t('tooltip.language')}>
              <Select
                size="small"
                className="w-28"
                value={language}
                options={languageOptions}
                onChange={(value) => void changeAppLanguage(value as AppLanguage)}
                aria-label={t('theme.language')}
              />
            </Tooltip>
            <Tooltip title={mode === 'dark' ? t('theme.light') : t('theme.dark')}>
              <Button
                type="text"
                className="leading-none"
                icon={mode === 'dark' ? <BulbOutlined /> : <MoonOutlined />}
                onClick={toggleMode}
                aria-label={mode === 'dark' ? t('theme.light') : t('theme.dark')}
              />
            </Tooltip>
            <Tooltip title={t('action.logout')}>
              <Button
                type="text"
                className="leading-none"
                icon={<LogoutOutlined />}
                onClick={() => {
                  signOut();
                  navigate('/login', { replace: true });
                }}
                aria-label={t('action.logout')}
              />
            </Tooltip>
          </div>
        </Layout.Header>
        {flushContent ? null : <Divider className="m-0" />}
        {/* FR-UX-019: the content area is the single scroll container; it starts at the
            page origin so there is no gap between the header and the first conclusion card. */}
        <Layout.Content
          className={
            flushContent
              ? `mh-content-flush${/^\/upstream\/?$/.test(location.pathname) ? ' mh-sites-content' : ''}`
              : 'min-h-0 flex-1 overflow-auto p-4 md:p-6'
          }
        >
          {statusError ? (
            <Alert
              className="mb-4"
              type="error"
              showIcon
              message={errorText(statusError)}
              action={
                <Button
                  size="small"
                  onClick={() => {
                    void queryClient.invalidateQueries({ queryKey: ['status'] });
                  }}
                >
                  {t('action.retry')}
                </Button>
              }
            />
          ) : null}
          <PageToolbarProvider container={toolbarSlot}>
            <Suspense
              fallback={
                <div className={flushContent ? 'py-4' : 'p-6'}>
                  {/* FR-UX-021: a skeleton answers the click immediately; a spinner reads as a freeze. */}
                  <Skeleton active paragraph={{ rows: 8 }} />
                </div>
              }
            >
              <div key={timeZone} className={flushContent ? 'mh-content-flush-body' : undefined}>
                <Outlet />
              </div>
            </Suspense>
          </PageToolbarProvider>
          {status ? (
            <Typography.Text
              type="secondary"
              className={flushContent ? 'mh-content-flush-footer' : 'mt-6 block'}
            >
              {t('footer.version', { version: status.version })}
            </Typography.Text>
          ) : null}
        </Layout.Content>
      </Layout>
    </Layout>
  );
}
