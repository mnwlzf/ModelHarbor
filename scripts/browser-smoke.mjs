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

function assertNoRawI18nKeys(text, context) {
  const lines = text.split('\n').map((line) => line.trim()).filter(Boolean);
  const rawLines = lines.filter((line) => localeLeafKeys.has(line));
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
      if (parsed.origin === baseUrl.origin && parsed.pathname.startsWith('/api/') && params.response.status >= 400) {
        apiFailures.push(`${params.response.status} ${parsed.pathname}${parsed.search}`);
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

async function openPage(name, path, options = {}) {
  const url = options.lang ? `${path}${path.includes('?') ? '&' : '?'}lang=${options.lang}` : path;
  await navigate(url);
  await poll(`content ${path}`, async () => (await contentText()).length > 40);
  const text = await contentText();
  const body = await pageText();
  const heading = await evaluate(`(() => {
    const content = document.querySelector('.ant-layout-content') || document.body;
    const node = content.querySelector('h1,h2,h3,h4');
    return node ? node.innerText : '';
  })()`);
  assertNoRawI18nKeys(body, path);
  if (heading.trim() && localeLeafKeys.has(heading.trim())) {
    throw new Error(`${path} heading is a raw i18n key: ${heading}`);
  }
  for (const expected of options.mustContain ?? []) {
    if (!body.includes(expected)) {
      throw new Error(`${path} did not show seeded data: ${expected}`);
    }
  }
  const report = { name, path, heading: heading.slice(0, 160), contentLength: text.length, bodyLength: body.length };
  pageReports.push(report);
  writeFileSync(join(shotDir, `${name}.txt`), body);
  if (options.screenshot) await screenshot(options.screenshot);
  return { text, body, report };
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
  if (localeLeafKeys.has(initialHeading.trim())) {
    throw new Error(`login heading is a raw i18n key: ${initialHeading}`);
  }

  // Exercise the real login form (not a sessionStorage shortcut).
  await evaluate("localStorage.setItem('mh.language', 'zh-CN'); localStorage.setItem('mh.theme.mode', 'light');");
  await send('Page.reload');
  await poll('login page after language reload', async () => {
    return (await evaluate('location.pathname')) === '/login' &&
      (await pageText()).includes('本地管理控制台');
  });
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

  const zhPages = [
    ['/', 'overview', true, []],
    ['/upstream', 'upstream', true, ['Demo Site']],
    ['/routing', 'routing', true, ['deepseek-v4-pro']],
    ['/keys', 'keys', true, ['demo-key']],
    ['/requests', 'requests', true, ['deepseek-v4-pro']],
    ['/runtime', 'runtime', true, ['deepseek-v4-pro']],
    ['/settings', 'settings', true, []],
    ['/cost', 'cost-unavailable', false, []],
    ['/pricing', 'pricing-unavailable', false, []],
    ['/cache', 'cache-unavailable', false, []],
  ];
  for (const [path, name, shot, mustContain] of zhPages) {
    await openPage(`zh-${name}`, path, {
      screenshot: shot ? `zh-${name}.png` : undefined,
      mustContain,
    });
  }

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
  await screenshot('zh-overview-dark.png');
  await evaluate("localStorage.setItem('mh.theme.mode', 'light')");

  // English must have no CJK UI residue and no externally loaded scripts.
  await navigate('/?lang=en-US', { expectedPath: '/' });
  await sleep(400);
  await evaluate("localStorage.setItem('mh.language', 'en-US')");
  const enPages = [
    ['/', 'overview', true, []],
    ['/upstream', 'upstream', true, ['Demo Site']],
    ['/routing', 'routing', true, ['deepseek-v4-pro']],
    ['/keys', 'keys', true, ['demo-key']],
    ['/requests', 'requests', true, ['deepseek-v4-pro']],
    ['/runtime', 'runtime', true, ['deepseek-v4-pro']],
    ['/settings', 'settings', true, []],
  ];
  for (const [path, name, shot, mustContain] of enPages) {
    const { body } = await openPage(`en-${name}`, path, {
      lang: 'en-US',
      screenshot: shot ? `en-${name}.png` : undefined,
      mustContain,
    });
    const cjk = body.match(/[\u3400-\u4dbf\u4e00-\u9fff]+/g);
    if (cjk) {
      throw new Error(`English page ${path} contains CJK text: ${cjk.slice(0, 5).join(', ')}`);
    }
  }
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
