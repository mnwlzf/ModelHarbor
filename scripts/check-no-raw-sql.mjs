#!/usr/bin/env node
// 裸 SQL 扫描（MH-SPEC-16 FR-DB-016）。
//
// 业务代码里不允许出现 SQL 文本：schema 由 ent 定义，查询走类型安全 predicate。
// 允许的位置：迁移目录、scripts/repair/、以及 ent 生成代码。
//
// 用法：node scripts/check-no-raw-sql.mjs

import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative, extname } from 'node:path';

const root = process.cwd();
const targets = ['internal', 'cmd'];
const allowDirs = [
  join('internal', 'persistence', 'ent'), // ent 生成代码
];
const allowFiles = [
  join('internal', 'persistence', 'entdb', 'entdb_test.go'), // 测试里读 PRAGMA
];

const RE = /\b(SELECT\s+[\w*]|INSERT\s+INTO\b|UPDATE\s+\w+\s+SET\b|DELETE\s+FROM\b|CREATE\s+TABLE\b|ALTER\s+TABLE\b|CREATE\s+INDEX\b)\b/i;

const hits = [];

function walk(dir) {
  let entries;
  try {
    entries = readdirSync(dir, { withFileTypes: true });
  } catch {
    return;
  }
  for (const e of entries) {
    const p = join(dir, e.name);
    if (e.isDirectory()) {
      if (e.name === 'node_modules' || e.name.startsWith('.')) continue;
      if (allowDirs.some((a) => p.endsWith(a))) continue;
      walk(p);
      continue;
    }
    if (extname(e.name) !== '.go' || e.name.endsWith('_test.go')) continue;
    if (allowFiles.some((a) => p.endsWith(a))) continue;
    const rel = relative(root, p);
    const lines = readFileSync(p, 'utf8').split('\n');
    lines.forEach((line, i) => {
      // 注释里提到 SQL 关键字不算违规（文档与说明会写 CREATE TABLE 这类词）
      const code = line.split('//')[0];
      if (RE.test(code)) hits.push(`${rel}:${i + 1}: ${line.trim().slice(0, 120)}`);
    });
  }
}

for (const t of targets) {
  const abs = join(root, t);
  try {
    if (statSync(abs).isDirectory()) walk(abs);
  } catch {
    // 目标目录尚未创建，跳过
  }
}

if (hits.length) {
  console.error(`发现 ${hits.length} 处裸 SQL（FR-DB-016：请改用 ent 的 predicate/查询）：`);
  hits.slice(0, 40).forEach((h) => console.error('  ✗ ' + h));
  if (hits.length > 40) console.error(`  … 另有 ${hits.length - 40} 处`);
  process.exit(1);
}
console.log('裸 SQL 扫描通过（0 命中）');
