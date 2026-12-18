import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

// FR-UI-012: the site detail is a route, not a drawer. The site list, the site page,
// the account tab and the account "sync & settings" head must keep that shape.
const here = dirname(fileURLToPath(import.meta.url));
const srcRoot = join(resolve(here, '..'), 'src');

function source(relative: string): string {
  return readFileSync(join(srcRoot, relative), 'utf8');
}

function locale(language: string): Record<string, any> {
  return JSON.parse(readFileSync(join(srcRoot, 'locales', language, 'upstream.json'), 'utf8'));
}

test('the site list opens the site page and no longer hosts a detail drawer', () => {
  const page = source('features/upstream/UpstreamPage.tsx');
  for (const removed of ['SiteDetailDrawer', 'drawerSiteId', 'closeSite', 'is-detail', "t('common:action.details')"]) {
    assert.equal(page.includes(removed), false, `site list still has ${removed}`);
  }
  // Row shortcut and name link both navigate; the legacy ?site=<id> link is replaced.
  assert.ok(page.includes('const openSite = (siteId: number) => {\n    navigate(`/upstream/sites/${siteId}`);'), 'row shortcut must navigate');
  assert.ok(page.includes('navigate(`/upstream/sites/${site.id}`)'), 'name link must navigate');
  assert.ok(page.includes("searchParams.get('site')"), 'legacy ?site= parameter must be read');
  assert.ok(page.includes('navigate(`/upstream/sites/${legacySiteParam}`, { replace: true })'), 'legacy link must be replaced');
});

test('the site page heads with site facts and groups keys by account', () => {
  const page = source('features/upstream/SiteKeysPage.tsx');
  for (const removed of ['<ConclusionBand', 'statItems', "t('sitePage.keys.account')", "t('sitePage.stats')"]) {
    assert.equal(page.includes(removed), false, `site page still has ${removed}`);
  }
  for (const token of [
    '<ArrowLeftOutlined />',
    "t('sitePage.back')",
    "t('sitePage.header.syncAll')",
    "t('sitePage.header.siteDisabled')",
    'text: site.baseUrl',
    'const keyGroups = accounts',
    '<Card',
    'size="small"',
    "t('sitePage.keys.group.summary'",
    "t('sitePage.keys.group.balance'",
    "t('sitePage.keys.group.todayCost'",
    "t('sitePage.keys.group.collapse')",
    "t('sitePage.keys.group.expand')",
    '<AccountManagementDrawer',
    'onViewKeys={(accountId) => {',
    'className="mh-dp-table-scroll"',
    'scroll={{ x: 1140 }}',
  ]) {
    assert.ok(page.includes(token), `site page missing ${token}`);
  }
});

test('the account tab lists the reference columns and acts only through its action column', () => {
  const tab = source('features/upstream/AccountsTab.tsx');
  for (const removed of ['<ConclusionBand', 'onRow', 'TokensDrawer', "t('account.table.epoch')", "t('account.row.label')"]) {
    assert.equal(tab.includes(removed), false, `account tab still has ${removed}`);
  }
  for (const token of [
    "t('account.table.credential')",
    "t('account.table.balanceCost')",
    "t('account.table.costSyncedAt'",
    "t('account.table.costUnknown')",
    "t('account.table.keyCount')",
    "t('account.viewKeysAction')",
    "t('account.managementAction')",
    'formatUsd(account.balance ?? null, locale)',
    'formatUsd(account.todayCost ?? null, locale)',
  ]) {
    assert.ok(tab.includes(token), `account tab missing ${token}`);
  }
});

test('sync and settings heads with the account facts and explains a blocked sync', () => {
  const drawer = source('features/upstream/AccountManagementDrawer.tsx');
  assert.equal(drawer.includes("t('management.subtitle'"), false, 'the id/epoch line is replaced by the sync line');
  // A New API account still refreshes its catalog, so the platform is not a blocker.
  assert.equal(
    drawer.includes("t('management.sync.blocked.platform')"),
    false,
    'the platform must not block a catalog-only sync',
  );
  for (const token of [
    "t('management.syncHead'",
    "t('management.sync.syncNow')",
    "t('management.sync.blocked.site')",
    "t('management.sync.blocked.account')",
    "t('management.sync.blocked.credential')",
    "t('management.sync.actionHint')",
    "t('management.sync.catalogOnlyHint')",
  ]) {
    assert.ok(drawer.includes(token), `sync and settings missing ${token}`);
  }
});

test('account amounts are optional and the new copy exists in both languages', () => {
  const types = source('api/types.ts');
  for (const field of ['balance?: string | null;', 'todayCost?: string | null;', 'costSyncedAt?: string | null;']) {
    assert.ok(types.includes(field), `Account is missing ${field}`);
  }
  for (const language of ['zh-CN', 'en-US']) {
    const dictionary = locale(language);
    for (const key of ['summary', 'balance', 'todayCost', 'collapse', 'expand', 'empty']) {
      assert.equal(typeof dictionary.sitePage.keys.group[key], 'string', `${language}: sitePage.keys.group.${key}`);
    }
    assert.equal(typeof dictionary.sitePage.header.syncAll, 'string', `${language}: sitePage.header.syncAll`);
    assert.equal(typeof dictionary.sitePage.header.siteDisabled, 'string', `${language}: sitePage.header.siteDisabled`);
    assert.equal(typeof dictionary.account.viewKeysAction, 'string', `${language}: account.viewKeysAction`);
    for (const key of ['balanceCost', 'costSyncedAt', 'costUnknown', 'keyCount']) {
      assert.equal(typeof dictionary.account.table[key], 'string', `${language}: account.table.${key}`);
    }
    for (const key of ['site', 'account', 'credential']) {
      assert.equal(
        typeof dictionary.management.sync.blocked[key],
        'string',
        `${language}: management.sync.blocked.${key}`,
      );
    }
    assert.equal(
      'platform' in dictionary.management.sync.blocked,
      false,
      `${language}: obsolete management.sync.blocked.platform remains`,
    );
    assert.equal(typeof dictionary.management.syncHead, 'string', `${language}: management.syncHead`);
    assert.equal(typeof dictionary.management.sync.syncNow, 'string', `${language}: management.sync.syncNow`);
    // The removed drawer-only and conclusion-card copy must be gone everywhere.
    assert.equal('title' in dictionary.site.detail, false, `${language}: obsolete site.detail.title remains`);
    assert.equal('stats' in dictionary.sitePage, false, `${language}: obsolete sitePage.stats remains`);
    assert.equal('footer' in dictionary.sitePage, false, `${language}: obsolete sitePage.footer remains`);
    assert.equal('epoch' in dictionary.account.table, false, `${language}: obsolete account.table.epoch remains`);
    assert.equal('subtitle' in dictionary.management, false, `${language}: obsolete management.subtitle remains`);
  }
});
