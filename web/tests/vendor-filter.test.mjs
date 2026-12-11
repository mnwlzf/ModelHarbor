import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';

// 平台类型是日志页的筛选维度：前端下拉清单与服务端 domain.ModelVendors 必须完全一致。
// 少一个键，服务端会拒绝；多一个键，下拉里会出现一个永远筛不出结果的选项。
const ts = readFileSync(new URL('../src/log-view.ts', import.meta.url), 'utf8');
const go = readFileSync(new URL('../../internal/domain/vendor.go', import.meta.url), 'utf8');

const keysOf = (text) => [...text.matchAll(/\{Key: "([a-z]+)", Label: "([^"]+)"\}/g)].map(match => match[1]);

test('the platform filter ships the same vendor keys as the server', () => {
  const block = ts.slice(ts.indexOf('export const vendorOptions = ['), ts.indexOf('];', ts.indexOf('export const vendorOptions = [')));
  const client = [...block.matchAll(/\{value: '([a-z]+)', label: '([^']+)'\}/g)].map(match => match[1]);
  assert.ok(client.length >= 5, '平台类型至少要覆盖常见厂商');
  assert.deepEqual(client, keysOf(go));
  for (const key of ['openai', 'deepseek', 'kimi']) assert.ok(client.includes(key), `缺少 ${key}`);
});

test('the filter is sent to both the list and the summary', () => {
  // requestQuery 复用 requestFilterQuery：列表与概览条必须是同一批行。
  assert.match(ts, /if \(filters\.vendor\) q\.set\('vendor', filters\.vendor\);/);
  assert.match(ts, /export function requestQuery[\s\S]*?requestFilterQuery\(filters\)/);
});
