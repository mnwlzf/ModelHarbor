// 后台任务的「说明书」：页面上的每个循环都要回答四个问题 ——
// 它做什么、服务于谁、每次运行产出什么、停掉会怎样。
//
// 为什么放在前端常量而不是接口：这些是**代码行为**，不是运行时数据；放进接口会让
// 后端为了展示而维护一份文档，改代码时更容易忘记同步。任务名是稳定契约（见
// internal/scheduler 的五个 Track 名字），未知名字走 fallback，不会白屏。
//
// 内容与 docs/scheduled-tasks.md 的「任务卡」一节一一对应；改这里时请同步那份文档。
export type TaskServing = { label: string; to: string; hint: string };

export type TaskDoc = {
  // 中文名；未知任务回落到英文名。
  label: string;
  // 一句话职责：它每一轮到底在干什么。
  duty: string;
  // 什么时候算「到期」：扫描器凭什么决定这一轮要处理它。这是最容易被误解的一行——
  // 「没跑」通常不是坏了，而是还没到期。
  due: string;
  // 服务于哪些页面/能力，以及去那里看什么。
  serves: TaskServing[];
  // 每次运行会产出什么（表、证据、状态），也就是「结果」具体指什么。
  result: string;
  // 失败后怎么走（退避、暂停、需要人工）。
  failure: string;
  // 停掉以后会发生什么。
  impact: string;
};

export const taskCatalog: Record<string, TaskDoc> = {
  'billing.reconcile': {
    label: '账单对账',
    duty: '每 10 秒把已完成的上游调用播种成待对账任务，逐页读取上游 usage 账本，把实际金额、Token 与倍率写回对应请求。',
    due: '任务表里 next_at 已过，且这一条仍活跃（还有待对账请求、活动窗口未过，或已冻结本轮头部）。next_at 的来源：首次入队 +90 秒、页间 +1 分钟、整轮完成 +5 分钟、找不到检查点 +30 分钟；此外还要过账号 12 次/时、同源 30 次/时的预算与冷却门。',
    serves: [
      { label: '流量 → 金额', to: '/traffic?tab=cost', hint: '看每个模型/站点/账号的上游实报金额与对账覆盖度' },
      { label: '流量 → 请求', to: '/traffic?tab=requests', hint: '在请求详情里看这一笔的账单状态与金额拆分' },
    ],
    result: '每页写一份账本缓存；命中请求后落「已对账」，未命中就保留检查点等下一轮，不重复读同一页。',
    failure: '上游不可达按 5 → 160 分钟退避；鉴权失败 15 分钟并暂停该账号，需要续期或人工恢复。',
    impact: '停掉后新请求的「上游实报金额」不再更新，金额页只能看到已经对过账的部分。',
  },
  'pool.maintain': {
    label: '模型池维护',
    duty: '每 15 秒清理过期的协议上下文与探测历史，重算模型池到路由通道，再给每把上游 Key 挑一件到期工作（首次发现 / 失败恢复 / 冷启动补测）。',
    due: '每把 Key 每轮只取一件到期工作：恢复＝冷却已到期；冷启动＝证据超过 24 小时且这 24 小时没有真实流量；首次发现＝tested_at=0 且 next_at 已过。取出后还要过每分钟/每小时/每日预算与站点 pacing。',
    serves: [
      { label: '分发 → 模型池与路由', to: '/routing', hint: '看每个模型在每把 Key 上可达不可达、卡在哪个协议' },
      { label: '运行 → Key 状态', to: '/runtime', hint: '看每把 Key 的队列、逾期与下次动作' },
    ],
    result: '每轮最多给每个 Key 发一次访问（一次目录读取或一次探测），结果写成探测证据与事件，通道状态随之变化。',
    failure: '失败的通道按 10 → 20 → 40 → 60 分钟阶梯重测；目录读失败只暂停这把 Key，最长 1 小时。',
    impact: '停掉后模型可达性不再更新：新模型不会被发现，失败的通道也不会自愈。',
  },
  'pool.first': {
    label: '首批发现',
    duty: '每 1 秒扫一次新 Key 的首次队列：读一次目录，再逐个（模型 × 协议）做首次探测，每个组合只试一次。',
    due: '队列行为 pending、expires_at 未过（创建后 24 小时）、next_at 已过，且凭据没变。计费确认暂时未就绪时不消耗机会，推迟 15 分钟再试。',
    serves: [
      { label: '上游 → 调用 Key', to: '/upstream', hint: '看新导入 Key 的目录与探测是否已经跑过' },
      { label: '分发 → 模型池与路由', to: '/routing', hint: '首批探测通过的模型会出现在可达列表里' },
    ],
    result: '写模型目录与首批探测结果；队列 24 小时过期后交给常规维护，不会永远占着。',
    failure: '单个组合失败就排到 30 分钟后，不重排队；账号级拒绝沿用 15 分钟账号退避。',
    impact: '停掉后新导入的 Key 只有空目录，模型不会自动出现。',
  },
  'credential.refresh': {
    label: '凭证续期',
    duty: '每分钟检查上游管理会话，access token 到期前 120 秒续期，并用 /auth/me 核对仍是同一个上游用户。',
    due: 'access token 的到期时间未知，或距到期 ≤120 秒，且不在退避中、不需要重新授权（reauth_required）。到期时间未知也算到期，否则一个没有 expires_at 的会话永远不会被续期。',
    serves: [
      { label: '上游 → 账号', to: '/upstream', hint: '看账号的会话状态、上次续期时间与错误' },
    ],
    result: '更新会话的 access/refresh 与过期时间；续期成功会顺带解除账单侧的鉴权暂停。',
    failure: '5 分钟起翻倍退避，上限 6 小时；refresh 本身失效则标记 reauth_required，需要重新绑定。',
    impact: '停掉后管理读取会在 token 过期后集体 401，管理同步与账单对账先停。',
  },
  'management.sync': {
    label: '管理端同步',
    duty: '每分钟找出已到期的账号，拉取身份、余额、分组倍率、Key 列表与今日统计，整份快照成功才提交。',
    due: '站点与账号都启用、有管理凭证、平台是 sub2api，并且「上次尝试」为空（从未尝试）或 now − 上次尝试 ≥ 同步间隔 + 抖动（0–299 秒，按账号固定，避免同站点同时打上游）。手动同步也会刷新上次尝试，所以会把下一次自动同步顺延。',
    serves: [
      { label: '上游 → 站点与账号', to: '/upstream', hint: '看余额、Key 状态与快照新鲜度' },
      { label: '分发 → 模型池与路由', to: '/routing', hint: '分组倍率与计费证据决定模型能不能参与选路' },
      { label: '设置 → 准入与熔断', to: '/settings', hint: '同步间隔是这里策略的一部分' },
    ],
    result: '提交一份快照，并据此刷新 Key 的计费模式、倍率与有效期；失败只记 last_error，保留上次有效数据。',
    failure: '不立即重试，按账号设定的同步间隔再来；上游身份变了会拒绝写入而不是覆盖。',
    impact: '停掉后余额、Key 状态与倍率停在旧快照，超过有效期就会按「上游状态已过期」拒绝选路。',
  },
};

// 未知任务：宁可显示英文名与一句解释，也不要空白或编造职责。
export const taskDoc = (name: string): TaskDoc =>
  taskCatalog[name] ?? {
    label: name,
    duty: '这个进程注册了一个页面还不认识的后台循环；英文名就是它的稳定标识。',
    due: '页面未收录它的到期判定。',
    serves: [],
    result: '页面未收录它的产出说明，请查看日志或对应代码。',
    failure: '页面未收录它的失败处理。',
    impact: '页面未收录它的影响范围。',
  };

export const taskNames: Record<string, string> = Object.fromEntries(
  Object.entries(taskCatalog).map(([name, doc]) => [name, doc.label]),
);
