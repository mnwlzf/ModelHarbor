// 测试专用的页面源码定位器：页面已从 src/pages/ 迁到 src/features/<domain>/，
// 测试只关心文件名，所以这里按领域顺序找第一个存在的文件。
import {readFileSync, existsSync} from 'node:fs';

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
