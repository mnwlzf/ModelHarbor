// 测试专用的页面源码定位器：页面已从 src/pages/ 迁到 src/features/<domain>/，
// 测试只关心文件名，所以这里按领域顺序找第一个存在的文件。
import {readFileSync, existsSync, readdirSync} from 'node:fs';

const DOMAINS = ['overview', 'upstream', 'routing', 'traffic', 'runtime', 'settings'];

export const pageUrl = (name) => {
  for (const domain of DOMAINS) {
    const url = new URL(`../src/features/${domain}/${name}`, import.meta.url);
    if (existsSync(url)) return url;
  }
  throw new Error(`page not found: ${name}`);
};

export const pageSource = (name) => readFileSync(pageUrl(name), 'utf8');

export const pageExists = (name) => DOMAINS.some((domain) => existsSync(new URL(`../src/features/${domain}/${name}`, import.meta.url)));

// 「探测与观测」拆成了壳（Runtime.tsx）、共用数据层（useRuntimeData.ts）与四个视图：
// 只断言某一个文件的测试已经过时，这里把整个 feature 目录的源码拼起来给它们用。
export const runtimeSources = () => {
  const dir = new URL('../src/features/runtime/', import.meta.url);
  return readdirSync(dir).filter(name => name.endsWith('.tsx') || name.endsWith('.ts')).sort().map(name => readFileSync(new URL(name, dir), 'utf8')).join('\n');
};
