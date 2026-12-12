import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';

// 这一轮的守门员：菜单必须真的分组且只剩 6 条入口、5 个旧路径必须只以重定向形式存在、
// 设置页必须只提交后端允许写的那两个字段、第三个页签「接入与系统」必须真的读 /status
// 并复用接口路径组件。全部直接读源码字符串断言——不渲染组件，测试就不需要 jsdom。
const source=name=>readFileSync(new URL(`../src/${name}`,import.meta.url),'utf8');
const app=source('App.tsx');
const settings=source('features/settings/Settings.tsx');

test('the sidebar is grouped, in the order the IA asks for',()=>{
  const groups=[...app.matchAll(/\{label:'([^']+)',children:\[/g)].map(match=>match[1]);
  assert.deepEqual(groups,['总览','上游','分发','用量与费用','运行','设置'],'六个分组，顺序固定');
  assert.match(app,/type:'group'/,'菜单项必须是 antd 的分组类型');
  assert.match(app,/items=\{menuItems\}/,'Menu 必须渲染分组后的 items');
});

test('the breadcrumb still resolves labels from the flattened children',()=>{
  // 分组只加展示层级：面包屑和路由共用一张从 children 平铺出来的表，
  // 入口换到 /upstream、/traffic 之后查表逻辑不变，找不到时仍然回落「控制台」。
  assert.match(app,/navGroups\.flatMap\(group=>group\.children\)/);
  assert.match(app,/nav\.find\(n=>n\.key===location\.pathname\)\?\.label\|\|'控制台'/);
  assert.match(app,/selectedKeys=\{\[location\.pathname\]\}/,'选中项逻辑不变');
  assert.match(app,/onClick=\{\(\{key\}\)=>navigate\(key\)\}/,'点击仍按 key 导航');
});

test('the menu has ten entries, and /settings is routed',()=>{
  // 「分发 Key」与「模型池与路由」平级：一个管哪些模型能送出去，一个管谁能调用。
  // 「价格核查」与「金额与消费」平级：一个回答花了多少，一个回答上游按什么单价收的。
  // 「缓存与复用」是「用量与费用」下的第三页：缓存命中与净收益要能从预算里单独看见。
  const labels=[['/','运行概览'],['/upstream','站点与账号'],['/routing','模型池与路由'],['/keys','分发 Key'],['/requests','请求日志'],['/cost','金额与消费'],['/pricing','价格核查'],['/cache','缓存与复用'],['/runtime','探测与观测'],['/settings','全局设置']];
  for(const [path,label] of labels){
    assert.ok(app.includes(`{key:'${path}',`),`${path} 必须仍在菜单里`);
    assert.ok(app.includes(`label:'${label}'`),`${path} 的文案不得改名：${label}`);
  }
  assert.equal((app.match(/\{key:'/g)||[]).length,10,'菜单只能有 10 条入口');
  assert.match(app,/import Settings from '\.\/features\/settings\/Settings'/);
  assert.match(app,/<PageRoute path="\/settings" element=\{<Settings\/>\}\/>/);
  // 价格核查是独立页面，落在「用量与费用」分组里、金额页之后。
  assert.match(app,/import Pricing from '\.\/features\/traffic\/Pricing'/);
  assert.match(app,/<PageRoute path="\/pricing" element=\{<Pricing\/>\}\/>/);
  // 分发 Key 是独立页面，不再挂在 /routing 的页签里。
  assert.match(app,/import DownstreamKeys from '\.\/features\/routing\/DownstreamKeys'/);
  assert.match(app,/<PageRoute path="\/keys" element=\{<DownstreamKeys\/>\}\/>/);
  const routing=source('features/routing/Routing.tsx');
  assert.match(routing,/Navigate to="\/keys"/,'旧的 ?tab=keys 必须跳到新页面');
  assert.match(routing,/get\('tab'\)==='keys'/);
  assert.doesNotMatch(routing,/DownstreamKeys/,'分发 Key 不得再嵌在路由页');
});

test('the four old URLs are redirects that keep the query string',()=>{
  // 旧地址不再有独立页面：同一个 Legacy 工具做 replace 跳转，
  // 查询串整段带过去（/probe-flow?tab=obs-events&trace=x 不能丢掉定位信息）。
  assert.match(app,/const Legacy=/);
  assert.match(app,/<Navigate to=\{/,'必须用 Navigate 做重定向，而不是再渲染一次页面');
  assert.match(app,/useLocation\(\)/);
  assert.match(app,/new URLSearchParams\(search\)/,'旧查询串要逐项合并：目标自带 tab 时不能出现两个 tab');
  const legacy=[['/sites','/upstream'],['/logs','/requests'],['/consumption','/cost'],['/probe-flow','/runtime']];
  for(const [from,to] of legacy){
    assert.ok(app.includes(`path="${from}"`),`${from} 必须保留为重定向路由`);
    assert.ok(app.includes(`<Legacy to="${to}"/>`),`${from} 必须跳到 ${to}`);
  }
});

test('the log and cost pages are separate top-level pages',()=>{
  // 「日志是日志，金额是金额」：两者不再挤在 /traffic 的页签里，各自是导航里的平级入口。
  assert.match(app,/import Logs from '\.\/features\/traffic\/Logs'/);
  assert.match(app,/import Consumption from '\.\/features\/traffic\/Consumption'/);
  assert.match(app,/<PageRoute path="\/requests" element=\{<Logs\/>\}\/>/);
  assert.match(app,/<PageRoute path="\/cost" element=\{<Consumption\/>\}\/>/);
  assert.ok(!app.includes("features/traffic/Traffic"),'不再有 Traffic 汇总页');
  // 旧 /traffic 只保留一次跳转：tab=cost 去金额，其余去日志。
  assert.match(app,/<PageRoute path="\/traffic" element=\{<LegacyTraffic\/>\}\/>/);
  assert.match(app,/query.get\('tab'\)==='cost'\?'\/cost':'\/requests'/);
  // 日志页只放日志，并且能按 密钥 / 站点 / 平台类型 多维筛选。
  const logs=source('features/traffic/Logs.tsx');
  assert.match(logs,/<h1>请求日志<\/h1>/);
  assert.ok(!logs.includes('Consumption'),'日志页不得再嵌入金额');
  assert.match(logs,/vendorOptions/,'日志页必须能按平台类型筛选');
  for(const field of ['keyId','siteId','vendor']){
    assert.ok(logs.includes(`${field}:get('${field}')`)||logs.includes(`${field}:id('${field}')`),`缺少筛选维度 ${field}`);
  }
});

test('the settings page reads both new admin endpoints',()=>{
  assert.ok(settings.includes("'/settings/gateway'"),'必须读 GET /settings/gateway');
  assert.ok(settings.includes("'/scheduler'"),'必须读 GET /scheduler');
  assert.match(settings,/method:'PUT'/);
});

test('PUT submits exactly the two writable fields',()=>{
  const put=/method:'PUT',body:JSON\.stringify\((\{[^}]*\})\)/.exec(settings);
  assert.ok(put,'PUT 的 body 必须写在源码里，便于守卫');
  const keys=[...put[1].matchAll(/([A-Za-z]+)\s*:/g)].map(match=>match[1]);
  assert.deepEqual(keys,['gatePolicy','capabilitySoftTtl'],'保留期与 workersDisabled 是只读的，不得提交');
});

test('the five soft-TTL choices exist and are sent as Go durations',()=>{
  for(const code of ['15m','30m','1h','6h','24h']){
    assert.ok(settings.includes(`value:'${code}'`),`缺少 ${code} 档`);
  }
  // 后端存 time.Duration 的字符串形式（GET 返回 "1h0m0s"），保存前必须转过去。
  assert.match(settings,/goTtl\(ttl\)/);
  assert.ok(settings.includes("'1h0m0s'")&&settings.includes("'24h0m0s'"));
});

test('the read-only block names every field it refuses to edit',()=>{
  for(const field of ['probeEventRetentionHours','probeDecisionRetentionHours','probePruneIntervalMinutes','observabilityRetentionHours','workersDisabled']){
    assert.ok(settings.includes(field),`只读信息必须展示 ${field}`);
  }
  assert.ok(settings.includes('改这些需要重启进程'));
  assert.ok(settings.includes('已停用')&&settings.includes('运行中'),'workersDisabled 显示为 Tag');
  assert.match(settings,/updatedLabel\([^)]*refreshEvery\.runtime\)/,'页头说明数据是几秒前的');
  assert.ok(settings.includes('refreshEvery.settings'));
});

test('scheduler rows are translated, never raw English codes',()=>{
  const catalog=source('features/settings/task-catalog.ts');
  for(const name of ['billing.reconcile','pool.maintain','pool.first','credential.refresh','management.sync']){
    assert.ok(catalog.includes(`'${name}':`),`任务卡必须覆盖 ${name}`);
  }
  for(const text of ['账单对账','模型池维护','首批发现','凭证续期','管理端同步','从未运行','没有注册的后台任务','正常']){
    assert.ok(settings.includes(text)||catalog.includes(text),`页面或任务卡必须出现「${text}」`);
  }
  // 未知码原样回显：先查映射表，查不到直接用码本身；未知任务走 taskDoc 的兜底说明。
  assert.match(settings,/errorLabels\[code\]\|\|code/);
  assert.match(settings,/taskDoc\(/);
});

test('every background task explains what it does, what it serves and what stops if it dies',()=>{
  const catalog=source('features/settings/task-catalog.ts');
  for(const field of ['duty:','due:','serves:','result:','failure:','impact:']){
    assert.ok(catalog.includes(field),`任务卡必须写清 ${field}`);
  }
  // 五个任务都要有「到期判定」，否则读者无法判断「没跑」是没到期还是坏了。
  const duties=(catalog.match(/duty: '/g)||[]).length;
  const dues=(catalog.match(/due: '/g)||[]).length;
  assert.ok(duties>=5,`任务卡条目太少：${duties}`);
  assert.equal(dues,duties,'每个任务都要写到期判定');
  assert.match(settings,/到期判定/,'展开行必须渲染到期判定');
  // 「服务于」的每个链接都必须指向现有路由，否则说明书写的是死链。
  const links=[...catalog.matchAll(/to: '(\/[^']*)'/g)].map(match=>match[1]);
  assert.ok(links.length>=8,`服务于的链接太少：${links.length}`);
  for(const link of links){
    assert.match(link,/^\/(upstream|routing|keys|requests|cost|runtime|settings)(\?|$)/,`链接必须指向现有路由：${link}`);
  }
  // 表格回答「跑没跑」，展开行回答「做什么、产出什么、停掉怎样」。
  assert.match(settings,/expandedRowRender/,'职责与影响面放在展开行');
  assert.match(settings,/TaskCard/);
  assert.match(settings,/每次产出/);
  assert.match(settings,/停掉会怎样/);
});

test('account auto sync has no on/off switch, only an interval',()=>{
  // 自动同步始终开启：没有快照就取不到余额/Key/倍率，网关也就无法判断能不能选路。
  // 页面因此只保留间隔，并写明默认值与抖动。
  const page=source('features/upstream/AccountManagement.tsx');
  assert.doesNotMatch(page,/name="autoSync"/,'不得再有自动同步开关');
  assert.doesNotMatch(page,/Switch/,'开关控件必须移除');
  assert.match(page,/name="intervalMinutes"/);
  assert.match(page,/默认 15 分钟/);
  assert.match(page,/5 分钟抖动/);
  assert.match(page,/自动同步始终开启/);
  assert.match(page,/type Settings = \{intervalMinutes:number;notes:string\}/);
});

test('the tab state lives in the query string, not in local state alone',()=>{
  assert.match(settings,/useSearchParams/);
  assert.match(settings,/query\.set\('tab',key\)/);
  assert.match(settings,/\?tab=/,'默认值或注释里必须写清 ?tab=');
  assert.ok(settings.includes("label:'准入与熔断'")&&settings.includes("label:'后台任务'"));
});

test('the third tab is 接入与系统, and ?tab=about reaches it',()=>{
  // tabOf 仍然只有一处：认 scheduler 与 about，其余一律回落到「准入与熔断」，
  // 运维把链接里的 tab 拼错时页面不会白屏，也不会停在不存在的页签上。
  const tabOf=/const tabOf=\(raw:string\|null\)=>([^\n]*)/.exec(settings);
  assert.ok(tabOf,'tabOf 必须仍然只有一处定义');
  assert.match(tabOf[1],/raw==='scheduler'\?'scheduler'/,'scheduler 页签不能丢');
  assert.match(tabOf[1],/raw==='about'\?'about'/,'?tab=about 必须被接受');
  assert.match(tabOf[1],/:'gate';$/,'未知值仍回落到准入与熔断');
  assert.ok(settings.includes("key:'about',label:'接入与系统'"),'第三个页签必须叫「接入与系统」');
  // 页签内容切走即销毁：/status 不会在后台一直挂着。
  assert.match(settings,/<Tabs activeKey=\{tab\} destroyOnHidden/);
});

test('the about tab reads GET /status only while it is visible, and never polls',()=>{
  const query=/const about=useQuery\(\{([^}]*)\}\)/.exec(settings);
  assert.ok(query,'系统状态必须走 useQuery，而不是页面自己 fetch');
  const options=query[1];
  assert.match(options,/queryKey:\['status'\]/,'与概览页共用同一份 /status 缓存');
  assert.match(options,/api<Status>\('\/status'\)/,'必须读 GET /status');
  assert.match(options,/refetchInterval:refreshEvery\.settings/,'设置页不轮询的约定不变');
  assert.match(options,/enabled:tab==='about'/,'只在页签可见时请求，切走就停');
});

test('the about tab renders system status, the probe defaults and the endpoint paths',()=>{
  // 系统状态：版本、存储、业务时区、平台适配。存储是后端真实探测的结果，
  // 探测失败必须显示红色「不可用」，不能继续显示「就绪」。
  assert.ok(settings.includes('title="系统状态"'));
  assert.ok(settings.includes("label:'版本'")&&settings.includes("label:'存储'"));
  assert.ok(settings.includes("label:'业务时区'")&&settings.includes("label:'平台适配'"));
  assert.match(settings,/statusData\.database==='ready'/);
  assert.ok(settings.includes('就绪 · SQLite 本地持久化'));
  assert.match(settings,/<Tag color="red">不可用<\/Tag>/,'存储不可用必须是红色 Tag');
  assert.match(settings,/statusData\.timeZone\.name/);
  assert.match(settings,/offsetLabel\(statusData\.timeZone\.offsetMinutes\)/,'当前偏移要按 UTC±HH:MM 写出来');
  assert.match(settings,/statusData\.timeZone\.today/);
  assert.match(settings,/statusData\.capabilities\.map\(/,'平台适配必须逐条渲染 capabilities');
  for(const text of ['Sub2API','New API','One API','已接入','待开发']){
    assert.ok(settings.includes(`'${text}'`),`平台适配必须出现「${text}」`);
  }
  // 探测默认行为：搬自概览页，数字按当前后端默认值校正——defaultPoolConfig 与
  // originHourlyProbeLimit 都是 0（不限），旧的「每天 48 次、同源每小时 30 次」已过时。
  for(const text of ['上游探测默认开启','默认不设任何额度上限','即不限','调用 Key 的自动维护','站点也可以在设置里关闭自动探测','非文本模型','操作员手动关闭的 Key 不会被探测']){
    assert.ok(settings.includes(text),`探测默认行为说明必须保留「${text}」`);
  }
  assert.doesNotMatch(settings,/每天 48 次|每小时 30 次/,'已取消的每日额度与同源每小时上限不得再出现在说明里');
  // 接口路径：直接复用上游那个组件，不在设置页另抄一份路径表。
  assert.match(settings,/import EndpointPaths from '\.\.\/upstream\/EndpointPaths'/);
  assert.match(settings,/<EndpointPaths\/>/);
});
