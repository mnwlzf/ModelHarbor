#!/usr/bin/env node
// 启用仓库自带的 Git hooks（MH-SPEC-17 FR-GIT-005）。
// 只改本地 .git/config 的 core.hooksPath，不写入版本库。

import { execFileSync } from 'node:child_process';
import { chmodSync, existsSync } from 'node:fs';
import { resolve } from 'node:path';

const root = execFileSync('git', ['rev-parse', '--show-toplevel'], {
  encoding: 'utf8',
}).trim();
const hook = resolve(root, '.githooks', 'commit-msg');

if (!existsSync(hook)) {
  console.error(`✗ 缺少 hook：${hook}`);
  process.exit(1);
}

// Unix 上 hook 必须有可执行位；Windows 上忽略。
if (process.platform !== 'win32') chmodSync(hook, 0o755);

execFileSync('git', ['config', 'core.hooksPath', '.githooks'], {
  cwd: root,
  stdio: 'inherit',
});

const current = execFileSync('git', ['config', '--get', 'core.hooksPath'], {
  cwd: root,
  encoding: 'utf8',
}).trim();

console.log(`✓ 已启用 .githooks（core.hooksPath=${current}）`);
console.log('  之后 git commit 会先运行 scripts/check-commit-msg.mjs');
