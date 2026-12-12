import { useEffect, useState } from 'react';
import { Link, Navigate, Route as PageRoute, Routes, useLocation, useNavigate } from 'react-router-dom';
import { App as AntApp, Button, Card, Empty, Form, Input, Layout, Menu, type MenuProps, Tag, Typography } from 'antd';
import { ApiOutlined, ApartmentOutlined, AccountBookOutlined, ArrowRightOutlined, AuditOutlined, DashboardOutlined, FileSearchOutlined, KeyOutlined, LineChartOutlined, LogoutOutlined, RadarChartOutlined, SafetyCertificateOutlined, SettingOutlined, ThunderboltOutlined } from '@ant-design/icons';
import { useQueryClient } from '@tanstack/react-query';
import { api, session, type Status } from './api';
import { setBusinessZone } from './time';
import Overview from './features/overview/Overview';
import Sites from './features/upstream/Sites';
import Routing from './features/routing/Routing';
import DownstreamKeys from './features/routing/DownstreamKeys';
import Logs from './features/traffic/Logs';
import Consumption from './features/traffic/Consumption';
import Pricing from './features/traffic/Pricing';
import CacheAnalytics from './features/traffic/CacheAnalytics';
import Runtime from './features/runtime/Runtime';
import Settings from './features/settings/Settings';

// 侧栏按「我要回答的问题」分组（docs/console-ia.md §3）：六个分组。分发 Key 与
// 模型池与路由是同一层级的两个页面——一个管「哪些模型能被送出去」，一个管「谁能调用」。
const navGroups=[
  {label:'总览',children:[{key:'/',icon:<DashboardOutlined/>,label:'运行概览'}]},
  {label:'上游',children:[{key:'/upstream',icon:<ApiOutlined/>,label:'站点与账号'}]},
  {label:'分发',children:[{key:'/routing',icon:<ApartmentOutlined/>,label:'模型池与路由'},{key:'/keys',icon:<KeyOutlined/>,label:'分发 Key'}]},
  {label:'用量与费用',children:[{key:'/requests',icon:<FileSearchOutlined/>,label:'请求日志'},{key:'/cost',icon:<AccountBookOutlined/>,label:'金额与消费'},{key:'/pricing',icon:<AuditOutlined/>,label:'价格核查'},{key:'/cache',icon:<ThunderboltOutlined/>,label:'缓存与复用'}]},
  {label:'运行',children:[{key:'/runtime',icon:<RadarChartOutlined/>,label:'探测与观测'}]},
  {label:'设置',children:[{key:'/settings',icon:<SettingOutlined/>,label:'全局设置'}]},
];
// 面包屑要按当前路径找文案，所以保留一份从所有 children 平铺出来的表：
// 分组只是展示层，查表逻辑不受层级影响，找不到时仍回落「控制台」。
const nav=navGroups.flatMap(group=>group.children);
const menuItems:MenuProps['items']=navGroups.map(group=>({type:'group',label:group.label,children:group.children}));
// 旧地址不再有独立页面，只做一次 replace 跳转：旧书签、外部链接、acceptance 脚本
// 里点过的 /sites、/logs 等仍然落到同一屏，只是落点变成了新入口。
// 查询串必须整段带过去，否则 /probe-flow?tab=obs-events&trace=x 会丢掉定位信息；
// 用 URLSearchParams 合并而不是字符串拼接，是因为目标本身可能已经带 tab（如 /routing?tab=keys），
// 直接拼会出现两个 tab，而浏览器只认第一个，旧链接就会落错页签。
const Legacy=({to}:{to:string})=>{
  const{search}=useLocation();
  const[path,own]=to.split('?');
  const merged=new URLSearchParams(own||'');
  for(const [key,value] of new URLSearchParams(search))merged.set(key,value);
  const query=merged.toString();
  return <Navigate to={query?`${path}?${query}`:path} replace/>;
};
// /traffic 原来是「请求 + 金额」两个页签，现在拆成两个平级页面：tab=cost 去金额，
// 其余去日志。其它查询参数原样带走（例如 ?billing=pending 仍会落到日志页的筛选）。
const LegacyTraffic=()=>{
  const{search}=useLocation();
  const query=new URLSearchParams(search);
  const target=query.get('tab')==='cost'?'/cost':'/requests';
  query.delete('tab');
  const rest=query.toString();
  return <Navigate to={rest?`${target}?${rest}`:target} replace/>;
};
export default function App(){
  const [logged,setLogged]=useState(!!session.get());const [pending,setPending]=useState(false);const {message}=AntApp.useApp();const client=useQueryClient();const location=useLocation();const navigate=useNavigate();
  const[zoneKey,setZoneKey]=useState(0);
  useEffect(()=>{const logout=()=>{setLogged(false);client.clear();};window.addEventListener('modelharbor.logout',logout);return()=>window.removeEventListener('modelharbor.logout',logout);},[client]);
  // 业务时区只有一个出处：服务端 /status。登录后（以及带着既有会话刷新页面时）读一次，
  // 之后所有时间渲染、"今日"与日期筛选都按它算；读不到就保持服务端默认的 Asia/Shanghai。
  // 读到后换一次 key 让页面重挂载：各页的 today/区间都用 useMemo 按 tick 缓存，不重挂载
  // 会继续用挂载时算出的日期（若管理员配置的不是 +8，能差一天）。
  useEffect(()=>{if(!logged)return;let live=true;api<Status>('/status').then(s=>{if(!live||!s.timeZone)return;setBusinessZone(s.timeZone.offsetMinutes,s.timeZone.name);setZoneKey(k=>k+1);}).catch(()=>{});return()=>{live=false};},[logged]);
  const login=async(v:{token:string})=>{setPending(true);session.set(v.token);try{const status=await api<Status>('/status');if(status.timeZone)setBusinessZone(status.timeZone.offsetMinutes,status.timeZone.name);setLogged(true);}catch(e){session.clear();message.error((e as Error).message);}finally{setPending(false);}};
  if(!logged)return <div className="login"><div className="login-story"><div className="brand"><span className="brand-icon">M</span>ModelHarbor</div><span className="eyebrow">ONE ENTRANCE. MANY POSSIBILITIES.</span><h1>让每一次调用，<br/>都有清晰的去向。</h1><p>连接分散的上游站点，统一管理模型与路由。<br/>从一个入口，掌握每一条调用链路。</p><div className="login-lines"><span>01 · 连接站点</span><span>02 · 配置路由</span><span>03 · 追踪调用</span></div></div><Card className="login-card"><Tag color="green">本地管理控制台</Tag><Typography.Title level={2}>欢迎回来</Typography.Title><Typography.Paragraph type="secondary">输入管理员令牌，进入你的模型工作台。</Typography.Paragraph><Form layout="vertical" onFinish={login}><Form.Item name="token" label="管理员令牌" rules={[{required:true,message:'请输入管理员令牌'}]}><Input.Password size="large" placeholder="查看数据目录中的 admin.token" autoComplete="current-password"/></Form.Item><Button block size="large" type="primary" htmlType="submit" loading={pending}>进入控制台 <ArrowRightOutlined/></Button></Form><p className="login-note"><SafetyCertificateOutlined/> 凭证加密存储 · 默认仅监听本机</p></Card></div>;
  return <Layout className="shell"><Layout.Sider width={224} className="sidebar" breakpoint="lg" collapsedWidth={66}><Link to="/" className="brand"><span className="brand-icon">M</span><span className="brand-name">ModelHarbor</span></Link><div className="nav-section">工作空间</div><Menu theme="dark" mode="inline" selectedKeys={[location.pathname]} items={menuItems} onClick={({key})=>navigate(key)}/><div className="sidebar-bottom"><span className="status-dot"/> 开发预览 · 0.1.0</div></Layout.Sider><Layout><header className="topbar"><div><span className="breadcrumb">工作空间</span><span className="breadcrumb-slash">/</span>{nav.find(n=>n.key===location.pathname)?.label||'控制台'}</div><Button type="text" icon={<LogoutOutlined/>} onClick={()=>{session.clear();setLogged(false);client.clear();}}>退出</Button></header><main className="content" key={zoneKey}><Routes><PageRoute path="/" element={<Overview/>}/><PageRoute path="/upstream" element={<Sites/>}/><PageRoute path="/routing" element={<Routing/>}/><PageRoute path="/keys" element={<DownstreamKeys/>}/><PageRoute path="/requests" element={<Logs/>}/><PageRoute path="/cost" element={<Consumption/>}/><PageRoute path="/pricing" element={<Pricing/>}/><PageRoute path="/cache" element={<CacheAnalytics/>}/><PageRoute path="/runtime" element={<Runtime/>}/><PageRoute path="/settings" element={<Settings/>}/><PageRoute path="/sites" element={<Legacy to="/upstream"/>}/><PageRoute path="/traffic" element={<LegacyTraffic/>}/><PageRoute path="/logs" element={<Legacy to="/requests"/>}/><PageRoute path="/consumption" element={<Legacy to="/cost"/>}/><PageRoute path="/probe-flow" element={<Legacy to="/runtime"/>}/><PageRoute path="*" element={<Empty description="页面不存在"><Link to="/">返回概览</Link></Empty>}/></Routes></main></Layout></Layout>;
}
