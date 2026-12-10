import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';

const sites=()=>readFileSync(new URL('../src/features/upstream/Sites.tsx',import.meta.url),'utf8');

// Sub2API reports an unlimited quota as 0. Rendering "$4.50 / $0.00" made an
// unlimited key look like a spent budget, so 0 must read as「不限」.
test('a zero upstream quota renders as unlimited, not a spent budget',()=>{
 const page=sites();
 assert.match(page,/key\.quota == null \|\| key\.quota === 0/,'quota 0 must be treated like "no limit"');
 assert.doesNotMatch(page,/key\.quota == null \? \(key\.upstreamSyncedAt \? '不限' : '—'\)/, 'the old null-only guard must be gone');
 assert.match(page,/key\.quotaUsed \?\? 0/,'a real budget still shows the consumed amount');
 assert.match(page,/key\.quota\.toFixed\(2\)/,'a real budget still shows its total');
});

// "inactive" used to leak through as a raw English value instead of a red tag.
test('an inactive upstream account has a Chinese red tag',()=>{
 const page=sites();
 assert.match(page,/inactive: \{ label: '未激活', color: 'red' \}/);
});
