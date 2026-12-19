#!/usr/bin/env node
// Browser smoke for the embedded admin console (FR-UI-001/010, FR-FE-013, FR-I18N-010/012).
// Uses the installed Edge/Chrome through the DevTools protocol; no browser automation dependency.

import { spawn } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import net from 'node:net';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const base = process.env.WEB_BASE;
const token = process.env.ADMIN_TOKEN;
const browserPath = process.env.BROWSER_PATH;
const shotDir = resolve(process.env.SHOT_DIR ?? '.tmp/web-smoke');
if (!base || !token || !browserPath) {
  console.error('browser-smoke: WEB_BASE, ADMIN_TOKEN and BROWSER_PATH are required');
  process.exit(2);
}
const baseUrl = new URL(base);
mkdirSync(shotDir, { recursive: true });

function flatten(value, prefix = '', out = []) {
  if (value && typeof value === 'object' && !Array.isArray(value)) {
    for (const [key, item] of Object.entries(value)) flatten(item, prefix ? `${prefix}.${key}` : key, out);
  } else if (prefix) {
    out.push(prefix);
  }
  return out;
}

const localeLeafKeys = new Set();
const localesRoot = join(root, 'web', 'src', 'locales');
for (const language of readdirSync(localesRoot)) {
  for (const file of readdirSync(join(localesRoot, language)).filter((name) => name.endsWith('.json'))) {
    const dictionary = JSON.parse(readFileSync(join(localesRoot, language, file), 'utf8'));
    for (const key of flatten(dictionary)) localeLeafKeys.add(key);
  }
}
const dottedLeafKeys = [...localeLeafKeys].filter((key) => key.includes('.') && key.length >= 6);
const rawI18nLeafKeys = new Set(dottedLeafKeys);

function assertNoRawI18nKeys(text, context) {
  const lines = text.split('\n').map((line) => line.trim()).filter(Boolean);
  const rawLines = lines.filter((line) => rawI18nLeafKeys.has(line));
  if (rawLines.length > 0) {
    throw new Error(`${context} rendered raw i18n keys: ${rawLines.slice(0, 5).join(', ')}`);
  }
  const dotted = dottedLeafKeys.filter((key) => text.includes(key));
  if (dotted.length > 0) {
    throw new Error(`${context} contains raw i18n key text: ${dotted.slice(0, 5).join(', ')}`);
  }
}

const sleep = (ms) => new Promise((resolveSleep) => setTimeout(resolveSleep, ms));

async function freePort() {
  return new Promise((resolvePort, rejectPort) => {
    const server = net.createServer();
    server.once('error', rejectPort);
    server.listen(0, '127.0.0.1', () => {
      const address = server.address();
      const port = typeof address === 'object' && address ? address.port : 0;
      server.close(() => resolvePort(port));
    });
  });
}

async function poll(description, fn, timeoutMs = 20000) {
  const deadline = Date.now() + timeoutMs;
  let last;
  while (Date.now() < deadline) {
    try {
      last = await fn();
      if (last) return last;
    } catch (error) {
      last = error;
    }
    await sleep(200);
  }
  throw new Error(`timed out waiting for ${description}${last instanceof Error ? `: ${last.message}` : ''}`);
}

const profile = mkdtempSync(join(tmpdir(), 'mh-browser-'));
const port = await freePort();
const browser = spawn(
  browserPath,
  [
    '--headless=new',
    '--disable-gpu',
    '--no-first-run',
    '--no-default-browser-check',
    '--disable-background-networking',
    '--disable-component-update',
    '--disable-sync',
    `--remote-debugging-port=${port}`,
    `--user-data-dir=${profile}`,
    'about:blank',
  ],
  { stdio: 'ignore', windowsHide: true },
);

let socket;
let nextId = 0;
const pending = new Map();
const events = [];
const apiFailures = [];
const apiResponses = [];
const externalRequests = [];
const consoleErrors = [];
const pageReports = [];
let screenshotCount = 0;

function emit(method, params) {
  events.push({ method, params });
  if (method === 'Runtime.consoleAPICalled' && params.type === 'error') {
    consoleErrors.push(params.args.map((arg) => arg.value ?? arg.description ?? '').join(' '));
  }
  if (method === 'Runtime.exceptionThrown') {
    consoleErrors.push(params.exceptionDetails?.text ?? 'runtime exception');
  }
  if (method === 'Network.requestWillBeSent') {
    const url = params.request.url;
    try {
      if (/^https?:/.test(url) && new URL(url).origin !== baseUrl.origin) {
        externalRequests.push(url);
      }
    } catch {
      // Ignore non-URL request entries.
    }
  }
  if (method === 'Network.responseReceived') {
    const url = params.response.url;
    try {
      const parsed = new URL(url);
      if (parsed.origin === baseUrl.origin && parsed.pathname.startsWith('/api/')) {
        apiResponses.push({ path: parsed.pathname, search: parsed.search, status: params.response.status });
        if (params.response.status >= 400) {
          apiFailures.push(`${params.response.status} ${parsed.pathname}${parsed.search}`);
        }
      }
    } catch {
      // Ignore non-URL response entries.
    }
  }
}

function send(method, params = {}) {
  return new Promise((resolveSend, rejectSend) => {
    const id = ++nextId;
    pending.set(id, { resolve: resolveSend, reject: rejectSend });
    socket.send(JSON.stringify({ id, method, params }));
  });
}

async function evaluate(expression) {
  const result = await send('Runtime.evaluate', {
    expression,
    awaitPromise: true,
    returnByValue: true,
    userGesture: true,
  });
  if (result.exceptionDetails) {
    throw new Error(result.exceptionDetails.text ?? 'evaluation failed');
  }
  return result.result?.value;
}

async function navigate(path, options = {}) {
  const url = new URL(path, baseUrl).toString();
  await send('Page.navigate', { url });
  await poll(`load ${path}`, async () => {
    const ready = await evaluate('document.readyState');
    const text = await evaluate('document.getElementById("root")?.innerText || ""');
    return ready === 'complete' && text.length > 20;
  });
  await sleep(options.waitMs ?? 900);
  if (options.expectedPath) {
    await poll(`path ${options.expectedPath}`, async () => {
      return (await evaluate('location.pathname')) === options.expectedPath;
    });
  }
}

async function pageText() {
  return evaluate('document.body.innerText');
}

async function contentText() {
  return evaluate('document.querySelector(".ant-layout-content")?.innerText || document.body.innerText');
}

async function screenshot(name) {
  const data = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: false });
  writeFileSync(join(shotDir, name), Buffer.from(data.data, 'base64'));
  screenshotCount += 1;
}

async function waitForApiPaths(description, paths, mark, timeoutMs = 20000) {
  for (const apiPath of paths) {
    await poll(`${description} api ${apiPath}`, async () =>
      apiResponses.slice(mark).some((item) => item.path === apiPath), timeoutMs);
  }
}

// M2 billing reports: /cost, /pricing and /cache only render real data once these endpoints
// exist. Check them before driving the browser so a missing backend produces a clear
// failure instead of a page full of generic errors. Empty data is fine; the pages must
// pass without any amounts.
async function preflightBillingEndpoints() {
  const paths = [
    '/api/v1/admin/consumption',
    '/api/v1/admin/consumption/records',
    '/api/v1/admin/pricing',
    '/api/v1/admin/pricing/records',
    '/api/v1/admin/cache',
    '/api/v1/admin/cache/trend',
    '/api/v1/admin/billing-sync',
  ];
  const failures = [];
  for (const path of paths) {
    let status = 0;
    let detail = '';
    try {
      const response = await fetch(new URL(path, baseUrl), {
        headers: { Authorization: `Bearer ${token}`, Accept: 'application/json' },
      });
      status = response.status;
      if (status !== 200) detail = (await response.text()).slice(0, 180);
    } catch (error) {
      detail = error instanceof Error ? error.message : String(error);
    }
    if (status !== 200) failures.push(`${path} -> HTTP ${status}${detail ? ` (${detail})` : ''}`);
  }
  if (failures.length > 0) {
    throw new Error(
      `M2 billing report endpoints are not ready; /cost, /pricing and /cache cannot be verified yet:\n  - ${failures.join('\n  - ')}`,
    );
  }
}

async function openPage(name, path, options = {}) {
  const url = options.lang ? `${path}${path.includes('?') ? '&' : '?'}lang=${options.lang}` : path;
  const mark = apiResponses.length;
  await navigate(url);
  await poll(`content ${path}`, async () => (await contentText()).length > 40);
  if (options.waitApi?.length) {
    await waitForApiPaths(path, options.waitApi, mark);
    await sleep(options.waitMs ?? 500);
  } else {
    await sleep(options.waitMs ?? 900);
  }
  for (const forbidden of options.forbidApi ?? []) {
    if (apiResponses.slice(mark).some((item) => item.path === forbidden)) {
      throw new Error(`${path} requested ${forbidden} on load, before any row was selected`);
    }
  }
  const text = await contentText();
  const body = await pageText();
  const heading = await evaluate(`(() => {
    const content = document.querySelector('.ant-layout-content') || document.body;
    const node = content.querySelector('h1,h2,h3,h4');
    return node ? node.innerText : '';
  })()`);
  assertNoRawI18nKeys(body, path);
  if (heading.trim() && rawI18nLeafKeys.has(heading.trim())) {
    throw new Error(`${path} heading is a raw i18n key: ${heading}`);
  }
  for (const expected of options.mustContain ?? []) {
    if (!body.includes(expected)) {
      throw new Error(`${path} did not show seeded data: ${expected}`);
    }
  }
  // FR-UX-019: check the responsive gutter independently of the CSS variable.
  const gutter = await evaluate(`(() => {
    const content = document.querySelector('.ant-layout-content');
    const page = content?.querySelector('.mh-dp-page, .mh-log-page');
    if (!content || !page) return null;
    const outer = content.getBoundingClientRect();
    const inner = page.getBoundingClientRect();
    return {
      left: Math.round(inner.left - outer.left),
      right: Math.round(outer.right - inner.right),
      expected: Math.round(Math.max(16, Math.min(40,
        /^\\/upstream\\/?$/.test(location.pathname) ? (outer.width - 1204) / 2 : innerWidth / 40))),
      top: Math.round(inner.top - outer.top),
    };
  })()`);
  if (gutter && (gutter.left !== gutter.expected || gutter.right !== gutter.expected || gutter.top !== 0)) {
    throw new Error(`${path} data-page gutter drifted: ${JSON.stringify(gutter)}`);
  }
  const report = {
    name,
    path,
    heading: heading.slice(0, 160),
    contentLength: text.length,
    bodyLength: body.length,
    ...(gutter ? { gutter } : {}),
  };
  pageReports.push(report);
  writeFileSync(join(shotDir, `${name}.txt`), body);
  if (options.screenshot) await screenshot(options.screenshot);
  return { text, body, report };
}

async function clickTabAndWait(label, paths) {
  const mark = apiResponses.length;
  const clicked = await evaluate(`(() => {
    // The data pages render their view switchers as quick-filter chips (MH-SPEC-15
    // FR-UX-019), not as antd Tabs, so both shapes have to be accepted here.
    const candidates = [
      ...document.querySelectorAll('[role="tab"]'),
      ...document.querySelectorAll('.ant-layout-content .mh-dp-chip'),
    ];
    const tab = candidates.find((element) => (element.getAttribute('aria-label') || element.innerText.trim()) === ${JSON.stringify(label)});
    if (!tab) return false;
    tab.click();
    return true;
  })()`);
  if (!clicked) throw new Error(`tab not found: ${label}`);
  if (paths.length > 0) await waitForApiPaths(`tab ${label}`, paths, mark);
  await sleep(500);
}

async function closeDrawer() {
  const closed = await evaluate(`(() => {
    const button = document.querySelector('.ant-drawer-open .ant-drawer-close') || document.querySelector('.ant-drawer-close');
    if (!button) return false;
    button.click();
    return true;
  })()`);
  if (!closed) throw new Error('drawer close button not found');
  await poll('drawer close', async () => !(await evaluate("Boolean(document.querySelector('.ant-drawer-open'))")));
  await sleep(300);
}

try {
  const target = await poll('browser target', async () => {
    const response = await fetch(`http://127.0.0.1:${port}/json/list`);
    if (!response.ok) return null;
    const list = await response.json();
    return list.find((item) => item.type === 'page') ?? null;
  });

  socket = new WebSocket(target.webSocketDebuggerUrl);
  await new Promise((resolveOpen, rejectOpen) => {
    socket.addEventListener('open', resolveOpen, { once: true });
    socket.addEventListener('error', rejectOpen, { once: true });
  });
  socket.addEventListener('message', (event) => {
    const message = JSON.parse(event.data);
    if (message.id) {
      const handler = pending.get(message.id);
      if (!handler) return;
      pending.delete(message.id);
      if (message.error) handler.reject(new Error(message.error.message));
      else handler.resolve(message.result);
      return;
    }
    emit(message.method, message.params);
  });

  await send('Page.enable');
  await send('Runtime.enable');
  await send('Network.enable');
  await send('Emulation.setDeviceMetricsOverride', {
    width: 1440,
    height: 1000,
    deviceScaleFactor: 1,
    mobile: false,
  });

  await navigate('/');
  await poll('login redirect', async () => (await evaluate('location.pathname')) === '/login');
  const initialHeading = await evaluate('document.querySelector("h2,h3")?.innerText || ""');
  if (!initialHeading) throw new Error('login page did not render');
  assertNoRawI18nKeys(await pageText(), '/login');
  if (rawI18nLeafKeys.has(initialHeading.trim())) {
    throw new Error(`login heading is a raw i18n key: ${initialHeading}`);
  }

  // Exercise the real login form (not a sessionStorage shortcut).
  await evaluate("localStorage.setItem('mh.language', 'zh-CN'); localStorage.setItem('mh.theme.mode', 'light');");
  await send('Page.reload');
  await poll('login page after language reload', async () => {
    return (await evaluate('location.pathname')) === '/login' &&
      (await pageText()).includes('本地管理控制台');
  });
  await screenshot('zh-login.png');
  const loginHeading = await evaluate('document.querySelector("h2,h3")?.innerText || ""');
  await evaluate(`(() => {
    const input = document.querySelector('input[type="password"]');
    if (!input) return false;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(input, ${JSON.stringify(token)});
    input.dispatchEvent(new Event('input', { bubbles: true }));
    return true;
  })()`);
  await evaluate('document.querySelector("button[type=submit]")?.click()');
  await poll('login submit', async () => (await evaluate('location.pathname')) === '/');
  await navigate('/', { expectedPath: '/' });
  const tokenStored = await evaluate("sessionStorage.getItem('mh.admin.token')");
  if (tokenStored !== token) throw new Error('login did not store the admin token in sessionStorage');
  await poll('overview title', async () => (await contentText()).includes('ModelHarbor') || (await contentText()).length > 100);

  // Global search: "/" opens it, entity names are grouped, and closing restores the page.
  await evaluate("window.dispatchEvent(new KeyboardEvent('keydown', { key: '/', bubbles: true, cancelable: true }))");
  await poll('global search modal', async () => (await evaluate('Boolean(document.querySelector(".ant-modal"))')));
  await evaluate(`(() => {
    const input = document.querySelector('.ant-modal input');
    if (!input) return false;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(input, 'Demo');
    input.dispatchEvent(new Event('input', { bubbles: true }));
    return true;
  })()`);
  await poll('global search result', async () => (await pageText()).includes('Demo Site'));
  await evaluate('document.querySelector(".ant-modal-close")?.click()');
  await poll('global search close', async () => !(await evaluate('Boolean(document.querySelector(".ant-modal"))')));

  // M2 billing reports: fail early with a precise list when the backend is not ready.
  await preflightBillingEndpoints();
  const billingChecks = [];

  const zhPages = [
    ['/reports', 'reports', true, ['用量与费用报表', '流量去向', '每日活动', '用量构成', '账单对账'], { waitApi: ['/api/v1/admin/consumption', '/api/v1/admin/cache'] }],
    ['/', 'overview', true, [], { waitApi: ['/api/v1/admin/consumption'] }],
    ['/upstream', 'upstream', true, ['Demo Site'], {}],
    ['/routing', 'routing', true, ['deepseek-v4-pro'], {}],
    ['/keys', 'keys', true, ['demo-key'], {}],
    ['/requests', 'requests', true, ['deepseek-v4-pro'], {}],
    [
      '/runtime?view=matrix',
      'runtime',
      true,
      ['deepseek-v4-pro', '仅看失败或重试'],
      { waitApi: ['/api/v1/admin/probe-flow/matrix'] },
    ],
    ['/runtime', 'runtime-overview', true, ['转换探测', '调查近期事件'], { waitApi: ['/api/v1/admin/probe-flow/overview'] }],
    ['/runtime?view=timeline&kind=event', 'runtime-timeline', true, ['deepseek-v4-pro', '事件队列'], { waitApi: ['/api/v1/admin/probe-flow/timeline'] }],
    ['/settings', 'settings', true, [], {}],
    [
      '/settings?tab=probe',
      'settings-probe',
      true,
      ['首次探测队列', '主动探测'],
      { waitApi: ['/api/v1/admin/settings/probe'] },
    ],
    [
      '/cost',
      'cost',
      true,
      ['实际消费'],
      {
        waitApi: [
          '/api/v1/admin/consumption',
          '/api/v1/admin/key-sources',
          '/api/v1/admin/downstream-keys',
        ],
      },
    ],
    [
      '/pricing',
      'pricing',
      true,
      ['价格变动'],
      {
        waitApi: ['/api/v1/admin/pricing', '/api/v1/admin/key-sources'],
        forbidApi: ['/api/v1/admin/pricing/series'],
      },
    ],
    [
      '/cache',
      'cache',
      true,
      ['缓存命中率'],
      {
        waitApi: [
          '/api/v1/admin/cache',
          '/api/v1/admin/key-sources',
          '/api/v1/admin/downstream-keys',
        ],
      },
    ],
  ];
  for (const [path, name, shot, mustContain, options] of zhPages) {
    await openPage(`zh-${name}`, path, {
      screenshot: shot ? `zh-${name}.png` : undefined,
      mustContain,
      ...options,
    });
  }
  await openPage('zh-settings-profit', '/settings?tab=profit', {
    mustContain: ['收益数据源与统计范围'],
    waitApi: ['/api/v1/admin/profit/settings'],
  });

  // FR-UI-015: /requests defaults to today's business day. "All" is explicit in the URL
  // (time=all) because a missing time no longer means unbounded history; the default and
  // "all" choices never show a time tag, while clearing a non-default window returns to today.
  const requestsTimeChecks = [];
  const statusResponse = await fetch(new URL('/api/v1/admin/status', baseUrl), {
    headers: { Authorization: `Bearer ${token}`, Accept: 'application/json' },
  });
  const businessTimeZone = (await statusResponse.json())?.timeZone || 'Asia/Shanghai';
  const businessDay = (offsetDays = 0) => {
    const parts = new Intl.DateTimeFormat('en-US', {
      timeZone: businessTimeZone, year: 'numeric', month: '2-digit', day: '2-digit',
    }).formatToParts(new Date());
    const pick = (type) => parts.find((part) => part.type === type)?.value ?? '';
    const date = new Date(`${pick('year')}-${pick('month')}-${pick('day')}T00:00:00Z`);
    date.setUTCDate(date.getUTCDate() + offsetDays);
    return date.toISOString().slice(0, 10);
  };
  const requestsTimeState = async () => evaluate(`(() => {
    const selected = document.querySelector('.mh-log-time-seg .ant-segmented-item-selected')?.innerText.trim() ?? '';
    const tags = [...document.querySelectorAll('.mh-log-filter-tag')].map((item) => item.innerText.trim());
    const params = new URLSearchParams(location.search);
    return {
      selected,
      tags,
      time: params.get('time'),
      from: params.get('from'),
      to: params.get('to'),
      body: document.querySelector('.mh-log-table-panel')?.innerText ?? '',
    };
  })()`);
  const expectRequestsTime = async (description, check) => {
    const state = await poll(description, async () => {
      const current = await requestsTimeState();
      return check(current) ? current : false;
    });
    return state;
  };
  const clickRequestsTime = async (label) => {
    const clicked = await evaluate(`(() => {
      const item = [...document.querySelectorAll('.mh-log-time-seg .ant-segmented-item')]
        .find((element) => element.innerText.trim() === ${JSON.stringify(label)});
      if (!item) return false;
      item.click();
      return true;
    })()`);
    if (!clicked) throw new Error(`/requests time preset not found: ${label}`);
  };
  const expectRequestsWindow = (paths, mark, expectedFrom, expectedTo) => {
    for (const apiPath of paths) {
      const call = apiResponses.slice(mark).find((item) => item.path === apiPath);
      if (!call) throw new Error(`/requests did not query ${apiPath}`);
      const callParams = new URLSearchParams(call.search ?? '');
      const from = callParams.get('from');
      const to = callParams.get('to');
      if (expectedFrom === null) {
        if (from !== null || to !== null) {
          throw new Error(`/requests all-time ${apiPath} still sent a time window: ${call.search}`);
        }
        continue;
      }
      if (!from?.startsWith(`${expectedFrom}T00:00:00`) || !to?.startsWith(`${expectedTo}T00:00:00`)) {
        throw new Error(`/requests ${apiPath} did not use the business-day window ${expectedFrom}..${expectedTo}: ${call.search}`);
      }
    }
  };
  const requestPaths = ['/api/v1/admin/requests', '/api/v1/admin/requests/summary'];

  const defaultRequestsMark = apiResponses.length;
  await openPage('zh-requests-time', '/requests', { mustContain: ['deepseek-v4-pro'] });
  const defaultRequests = await expectRequestsTime('requests default today', (state) =>
    state.selected === '今日' &&
    state.time === null &&
    state.from === null &&
    state.to === null &&
    state.body.includes('deepseek-v4-pro'),
  );
  if (defaultRequests.tags.some((tag) => tag.startsWith('时间范围'))) {
    throw new Error(`/requests default window should not render a time tag: ${JSON.stringify(defaultRequests.tags)}`);
  }
  expectRequestsWindow(requestPaths, defaultRequestsMark, businessDay(0), businessDay(1));
  requestsTimeChecks.push('requests-default-today');

  const allRequestsMark = apiResponses.length;
  await clickRequestsTime('全部');
  const allRequests = await expectRequestsTime('requests all time explicit', (state) =>
    state.selected === '全部' &&
    state.time === 'all' &&
    state.from === null &&
    state.to === null &&
    state.body.includes('deepseek-v4-pro'),
  );
  if (allRequests.tags.some((tag) => tag.startsWith('时间范围'))) {
    throw new Error(`/requests all-time should not render a time tag: ${JSON.stringify(allRequests.tags)}`);
  }
  expectRequestsWindow(requestPaths, allRequestsMark, null, null);
  requestsTimeChecks.push('requests-all-explicit');

  await clickRequestsTime('昨天');
  const yesterdayRequests = await expectRequestsTime('requests yesterday excludes today rows', (state) =>
    state.selected === '昨天' &&
    state.time === 'yesterday' &&
    !state.body.includes('deepseek-v4-pro') &&
    state.body.includes('没有匹配的记录'),
  );
  if (!yesterdayRequests.tags.some((tag) => tag.startsWith('时间范围: 昨天'))) {
    throw new Error(`/requests yesterday should render a time tag: ${JSON.stringify(yesterdayRequests.tags)}`);
  }
  requestsTimeChecks.push('requests-yesterday-tag');

  const clearRequestsTime = await evaluate(`(() => {
    const button = [...document.querySelectorAll('.mh-log-toolbar-chips button')]
      .find((item) => item.innerText.trim() === '清除筛选');
    if (!button) return false;
    button.click();
    return true;
  })()`);
  if (!clearRequestsTime) throw new Error('/requests clear filters action not found');
  const restoredRequests = await expectRequestsTime('requests clear filters restores today', (state) =>
    state.selected === '今日' &&
    state.time === null &&
    state.from === null &&
    state.to === null &&
    state.body.includes('deepseek-v4-pro'),
  );
  if (restoredRequests.tags.some((tag) => tag.startsWith('时间范围'))) {
    throw new Error(`/requests restored default should not render a time tag: ${JSON.stringify(restoredRequests.tags)}`);
  }
  requestsTimeChecks.push('requests-clear-restores-today');

  await navigate('/runtime?view=matrix', { expectedPath: '/runtime' });
  await poll('matrix investigation action', () => evaluate(`(() => {
    const row = [...document.querySelectorAll('tr')].find((item) => item.innerText.includes('deepseek-v4-pro'));
    const button = row?.querySelector('button');
    if (!button) return false;
    button.click();
    return true;
  })()`));
  await poll('matrix context carried into investigation', () => evaluate(`(() => {
    const params = new URLSearchParams(location.search);
    return params.get('view') === 'timeline' && params.get('kind') === 'event' && params.get('timelineModel') === 'deepseek-v4-pro' && Boolean(params.get('timelineProtocol'));
  })()`));
  // A matrix row can exist without a corresponding event in the bounded history.
  await navigate('/runtime?view=timeline&kind=event', { expectedPath: '/runtime' });
  await poll('open recent event', () => evaluate(`(() => {
    const record = document.querySelector('main button[data-probe-record]');
    if (!record) return false;
    record.click();
    return true;
  })()`));
  await poll('record diagnostics visible', () => evaluate(`document.body.innerText.includes('诊断信息') && document.body.innerText.includes('耗时（毫秒）')`));

  // FR-UI-014 / FR-DK-033: check the real drawer and preview API without issuing a key.
  await navigate('/keys', { expectedPath: '/keys' });
  const previewPath = '/api/v1/admin/downstream-keys/preview';
  const previewMark = apiResponses.length;
  const openEditor = await poll('issue key button', async () => evaluate(`(() => {
    const button = Array.from(document.querySelectorAll('button')).find((item) => item.innerText.trim() === '新建 Key');
    if (!button) return false;
    button.click();
    return true;
  })()`));
  if (!openEditor) throw new Error('key editor did not open');
  await waitForApiPaths('initial key draft preview', [previewPath], previewMark);
  await poll('preview model and two-column layout', async () => evaluate(`(() => {
    const drawer = document.querySelector('.ant-drawer-open');
    const formInput = drawer?.querySelector('input[placeholder="例如：Claude Code 工作项目"]');
    const panel = drawer?.querySelector('section[aria-label="模型实时预览"]');
    if (!panel?.innerText.includes('deepseek-v4-pro') || !formInput) return false;
    const left = formInput.getBoundingClientRect();
    const right = panel.getBoundingClientRect();
    const submit = drawer.querySelector('button[type="submit"]').getBoundingClientRect();
    return left.right < right.left && right.top < innerHeight / 2 && submit.bottom <= innerHeight;
  })()`));
  const filterMark = apiResponses.length;
  const searched = await evaluate(`(() => {
    const search = document.querySelector('input[aria-label="在预览中搜索模型"]');
    if (!search) return false;
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(search, 'browser-smoke-no-match');
    search.dispatchEvent(new Event('input', { bubbles: true }));
    return true;
  })()`);
  if (!searched) throw new Error('model preview search not found');
  await poll('model preview search filters locally', async () => evaluate(`(() => {
    const panel = document.querySelector('section[aria-label="模型实时预览"]');
    return !!panel?.querySelector('.ant-empty') && !panel.innerText.includes('deepseek-v4-pro');
  })()`));
  if (apiResponses.slice(filterMark).some(({ path }) => path === previewPath)) {
    throw new Error('local preview search unexpectedly requested the API');
  }
  await closeDrawer();

  // /upstream/sites/{id}: the site detail is a page (DEC-019), with keys grouped by account.
  const siteListResponse = await fetch(new URL('/api/v1/admin/sites', baseUrl), {
    headers: { Authorization: `Bearer ${token}`, Accept: 'application/json' },
  });
  const siteList = await siteListResponse.json();
  const firstSiteId = siteList?.sites?.[0]?.id;
  if (!firstSiteId) throw new Error('no site available for the site detail page check');
  await openPage('zh-site-detail', `/upstream/sites/${firstSiteId}`, {
    screenshot: 'zh-site-detail.png',
    mustContain: ['上游 Key', '账号'],
  });

  // /cost: methodology drawer, reconciliation tab (billing-sync) and ledger detail tab
  // (consumption/records). Empty data is fine; no amount is required.
  // The methodology notes are a collapsed <details> block (MH-SPEC-15 FR-UX-023), not a
  // drawer: the 2026-12-18 data-page layout replaced the old drawer entry point.
  await openPage('zh-cost-interactions', '/cost', {
    waitApi: ['/api/v1/admin/consumption', '/api/v1/admin/key-sources', '/api/v1/admin/downstream-keys'],
  });
  const notesOpened = await evaluate(`(() => {
    const summary = [...document.querySelectorAll('.ant-layout-content details.mh-dp-notes > summary')]
      .find((element) => element.innerText.trim() === '数据口径');
    if (!summary) return false;
    summary.click();
    return true;
  })()`);
  if (!notesOpened) throw new Error('/cost methodology notes not found');
  await poll('cost methodology notes', async () =>
    evaluate("Boolean(document.querySelector('.ant-layout-content details.mh-dp-notes[open]'))"));
  await sleep(300);
  await screenshot('zh-cost-notes.png');
  billingChecks.push('cost-notes-details');

  await clickTabAndWait('费用构成', []);
  billingChecks.push('cost-mix-tab');

  await clickTabAndWait('维度拆分', []);
  billingChecks.push('cost-dims-tab');

  await clickTabAndWait('补账与采集', ['/api/v1/admin/billing-sync']);
  await screenshot('zh-cost-fresh.png');
  billingChecks.push('cost-fresh-tab');

  await clickTabAndWait('账单明细', ['/api/v1/admin/consumption/records']);
  await screenshot('zh-cost-records.png');
  billingChecks.push('cost-records-tab');

  // /pricing: no /pricing/series request before a model is picked (asserted by forbidApi
  // above); exercise the tabs and open the trend drawer only when the ledger has rows.
  const pricingMark = apiResponses.length;
  await openPage('zh-pricing-interactions', '/pricing', {
    waitApi: ['/api/v1/admin/pricing', '/api/v1/admin/key-sources'],
    forbidApi: ['/api/v1/admin/pricing/series'],
  });
  await clickTabAndWait('上游单价', []);
  billingChecks.push('pricing-upstreams-tab');
  const trendClicked = await evaluate(`(() => {
    const content = document.querySelector('.ant-layout-content') || document.body;
    const button = [...content.querySelectorAll('button')].find((element) => element.innerText.trim() === '趋势');
    if (!button) return false;
    button.click();
    return true;
  })()`);
  if (trendClicked) {
    await poll('pricing series request', async () =>
      apiResponses.some((item) => item.path === '/api/v1/admin/pricing/series'));
    await sleep(700);
    await screenshot('zh-pricing-trend.png');
    await closeDrawer();
    billingChecks.push('pricing-trend-drawer');
  } else {
    billingChecks.push('pricing-trend-drawer-skipped-no-rows');
  }
  await clickTabAndWait('模型对比', []);
  // The log-detail query is not gated by the tab, so its request already happened when the
  // page opened; switching to the tab only changes the view.
  await clickTabAndWait('日志明细', []);
  await poll('pricing records request', async () =>
    apiResponses.slice(pricingMark).some((item) => item.path === '/api/v1/admin/pricing/records'));
  await screenshot('zh-pricing-records.png');
  billingChecks.push('pricing-records-tab');

  // /cache: the "compare with cost" link keeps the window (FR-BILL-034).
  await openPage('zh-cache-interactions', '/cache', {
    waitApi: [
      '/api/v1/admin/cache',
      '/api/v1/admin/key-sources',
      '/api/v1/admin/downstream-keys',
    ],
  });
  const compareHref = await evaluate(
    `document.querySelector('.ant-layout-content a[href^="/cost?"]')?.getAttribute('href') || ''`,
  );
  if (!compareHref.includes('costStart=') || !compareHref.includes('costEnd=')) {
    throw new Error(`/cache compare-with-cost link does not carry the window: ${compareHref}`);
  }
  billingChecks.push('cache-compare-link');
  await clickTabAndWait('分发 Key', []);
  const cacheDimSearch = await evaluate('location.search');
  if (!cacheDimSearch.includes('cacheDim=keys')) {
    throw new Error(`/cache dimension tab did not write cacheDim: ${cacheDimSearch}`);
  }
  billingChecks.push('cache-dim-tab');
  await clickTabAndWait('每日趋势', []);
  await poll('cache trend view', async () => (await evaluate('location.search')).includes('cacheView=trend'));
  await clickTabAndWait('方向与费用', []);
  await poll('cache composition view', async () => (await evaluate('location.search')).includes('cacheView=compose'));
  billingChecks.push('cache-analysis-views');

  // Tailwind preflight must not erase antd component styling (DEC-003 risk).
  await navigate('/upstream');
  const antdPrimary = await evaluate(`(() => {
    const button = document.querySelector('button.ant-btn-primary');
    if (!button) return null;
    const style = getComputedStyle(button);
    return { background: style.backgroundColor, color: style.color };
  })()`);
  if (!antdPrimary || antdPrimary.background === 'rgba(0, 0, 0, 0)' || antdPrimary.background === 'transparent') {
    throw new Error(`antd primary button lost its theme background: ${JSON.stringify(antdPrimary)}`);
  }

  // Old addresses keep the whole query string (FR-UI-008).
  const legacyRedirects = [
    ['/sites?filter=x', '/upstream', '?filter=x'],
    ['/logs?page=2', '/requests', '?page=2'],
    ['/consumption?start=2026-01-01', '/cost', '?start=2026-01-01'],
    ['/probe-flow?tab=obs-events&trace=x', '/runtime', '?tab=obs-events&trace=x'],
    ['/traffic?tab=cost&x=1', '/cost', '?tab=cost&x=1'],
    ['/traffic?tab=logs', '/requests', '?tab=logs'],
  ];
  for (const [from, expectedPath, expectedSearch] of legacyRedirects) {
    await navigate(from);
    await poll(`legacy redirect ${from}`, async () => {
      const location = await evaluate('location.pathname + location.search');
      return location === `${expectedPath}${expectedSearch}`;
    });
  }

  await navigate('/nope');
  await poll('not-found page', async () => (await pageText()).includes('页面不存在'));
  await navigate('/', { expectedPath: '/' });

  await navigate('/', { expectedPath: '/' });
  const lightBrand = await evaluate("getComputedStyle(document.documentElement).getPropertyValue('--mh-brand').trim()");
  await evaluate(`(() => {
    const button = [...document.querySelectorAll('button')].find((item) => item.getAttribute('aria-label') === '深色');
    if (!button) return false;
    button.click();
    return true;
  })()`);
  await poll('dark theme toggle', async () => (await evaluate('document.documentElement.dataset.theme')) === 'dark');
  const darkTheme = await evaluate('document.documentElement.dataset.theme');
  if (darkTheme !== 'dark') throw new Error(`dark theme not applied: ${darkTheme}`);
  const darkBrand = await evaluate("getComputedStyle(document.documentElement).getPropertyValue('--mh-brand').trim()");
  if (!lightBrand || !darkBrand || lightBrand === darkBrand) {
    throw new Error(`theme tokens did not change on dark mode: ${lightBrand} -> ${darkBrand}`);
  }
  // Give antd's CSS-in-JS a frame to re-inject component styles before the capture;
  // the document tokens switch synchronously, the component styles may trail by a tick.
  await sleep(400);
  await screenshot('zh-overview-dark.png');
  await evaluate("localStorage.setItem('mh.theme.mode', 'light')");

  // English must have no CJK UI residue and no externally loaded scripts.
  await navigate('/?lang=en-US', { expectedPath: '/' });
  await sleep(400);
  await evaluate("localStorage.setItem('mh.language', 'en-US')");
  const enPages = [
    ['/reports', 'reports', true, ['Usage and cost report', 'Traffic breakdown', 'Daily activity', 'Token composition', 'Billing reconciliation'], { waitApi: ['/api/v1/admin/consumption', '/api/v1/admin/cache'] }],
    ['/', 'overview', true, [], { waitApi: ['/api/v1/admin/consumption'] }],
    ['/upstream', 'upstream', true, ['Demo Site'], {}],
    ['/routing', 'routing', true, ['deepseek-v4-pro'], {}],
    ['/keys', 'keys', true, ['demo-key'], {}],
    ['/requests', 'requests', true, ['deepseek-v4-pro'], {}],
    [
      '/runtime?view=matrix',
      'runtime',
      true,
      ['deepseek-v4-pro', 'Failed or retrying only'],
      { waitApi: ['/api/v1/admin/probe-flow/matrix'] },
    ],
    ['/runtime', 'runtime-overview', true, ['Conversion probes'], { waitApi: ['/api/v1/admin/probe-flow/overview'] }],
    ['/settings', 'settings', true, [], {}],
    [
      '/settings?tab=probe',
      'settings-probe',
      true,
      ['First-probe queue', 'Active probing'],
      { waitApi: ['/api/v1/admin/settings/probe'] },
    ],
    [
      '/cost',
      'cost',
      true,
      ['Actual spend'],
      {
        waitApi: [
          '/api/v1/admin/consumption',
          '/api/v1/admin/key-sources',
          '/api/v1/admin/downstream-keys',
        ],
      },
    ],
    [
      '/pricing',
      'pricing',
      true,
      ['Price changes'],
      {
        waitApi: ['/api/v1/admin/pricing', '/api/v1/admin/key-sources'],
        forbidApi: ['/api/v1/admin/pricing/series'],
      },
    ],
    [
      '/cache',
      'cache',
      true,
      ['Cache hit rate'],
      {
        waitApi: [
          '/api/v1/admin/cache',
          '/api/v1/admin/key-sources',
          '/api/v1/admin/downstream-keys',
        ],
      },
    ],
  ];
  for (const [path, name, shot, mustContain, options] of enPages) {
    const { body } = await openPage(`en-${name}`, path, {
      lang: 'en-US',
      screenshot: shot ? `en-${name}.png` : undefined,
      mustContain,
      ...options,
    });
    const cjk = body.match(/[\u3400-\u4dbf\u4e00-\u9fff]+/g);
    if (cjk) {
      throw new Error(`English page ${path} contains CJK text: ${cjk.slice(0, 5).join(', ')}`);
    }
  }
  await openPage('en-settings-profit', '/settings?tab=profit', {
    lang: 'en-US',
    mustContain: ['Revenue source and scope'],
    waitApi: ['/api/v1/admin/profit/settings'],
  });
  const htmlLang = await evaluate('document.documentElement.lang');
  if (htmlLang !== 'en-US') throw new Error(`html lang is ${htmlLang}, expected en-US`);

  if (externalRequests.length > 0) {
    throw new Error(`browser issued external requests: ${[...new Set(externalRequests)].join(', ')}`);
  }
  if (apiFailures.length > 0) {
    throw new Error(`API requests failed: ${[...new Set(apiFailures)].join(', ')}`);
  }
  if (consoleErrors.length > 0) {
    throw new Error(`browser console errors: ${consoleErrors.slice(0, 5).join(' | ')}`);
  }

  const report = {
    base,
    loginHeading,
    pages: pageReports,
    billingChecks,
    requestsTimeChecks,
    darkTheme,
    htmlLang,
    externalRequests: [...new Set(externalRequests)],
    apiFailures: [...new Set(apiFailures)],
    consoleErrors,
    screenshots: screenshotCount,
  };
  writeFileSync(join(shotDir, 'report.json'), JSON.stringify(report, null, 2));
  console.log(JSON.stringify(report, null, 2));
  console.log('browser-smoke: OK');
} catch (error) {
  console.error('browser-smoke: FAILED');
  console.error(error instanceof Error ? error.stack : String(error));
  console.error(`apiFailures=${JSON.stringify([...new Set(apiFailures)])}`);
  console.error(`externalRequests=${JSON.stringify([...new Set(externalRequests)])}`);
  console.error(`consoleErrors=${JSON.stringify(consoleErrors.slice(0, 8))}`);
  process.exitCode = 1;
} finally {
  try {
    socket?.close();
  } catch {
    // Ignore socket close errors.
  }
  try {
    browser.kill();
  } catch {
    // Ignore process close errors.
  }
  await sleep(300);
  try {
    rmSync(profile, { recursive: true, force: true });
  } catch {
    // The browser may still hold a file for a moment; the temp profile can remain.
  }
}
