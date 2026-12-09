import { useEffect, useState } from 'react';
import { Link, Route as PageRoute, Routes, useLocation, useNavigate } from 'react-router-dom';
import { App as AntApp, Button, Card, Empty, Form, Input, Layout, Menu, Tag, Typography } from 'antd';
import { ApiOutlined, ApartmentOutlined, ArrowRightOutlined, DashboardOutlined, FileSearchOutlined, LineChartOutlined, LogoutOutlined, RadarChartOutlined, SafetyCertificateOutlined } from '@ant-design/icons';
import { useQueryClient } from '@tanstack/react-query';
import { api, session } from './api';
import Overview from './pages/Overview';
import Sites from './pages/Sites';
import Routing from './pages/Routing';
import Logs from './pages/Logs';
import Consumption from './pages/Consumption';
import DownstreamKeys from './pages/DownstreamKeys';
import ProbeFlow from './pages/ProbeFlow';

const nav=[{key:'/',icon:<DashboardOutlined/>,label:'运行概览'},{key:'/sites',icon:<ApiOutlined/>,label:'站点与账号'},{key:'/routing',icon:<ApartmentOutlined/>,label:'模型池与路由'},{key:'/probe-flow',icon:<RadarChartOutlined/>,label:'探测流程'},{key:'/keys',icon:<SafetyCertificateOutlined/>,label:'分发 Key'},{key:'/logs',icon:<FileSearchOutlined/>,label:'调用日志'},{key:'/consumption',icon:<LineChartOutlined/>,label:'金额数据'}];
export default function App(){
  const [logged,setLogged]=useState(!!session.get());const [pending,setPending]=useState(false);const {message}=AntApp.useApp();const client=useQueryClient();const location=useLocation();const navigate=useNavigate();
  useEffect(()=>{const logout=()=>{setLogged(false);client.clear();};window.addEventListener('modelharbor.logout',logout);return()=>window.removeEventListener('modelharbor.logout',logout);},[client]);
  const login=async(v:{token:string})=>{setPending(true);session.set(v.token);try{await api('/status');setLogged(true);}catch(e){session.clear();message.error((e as Error).message);}finally{setPending(false);}};
  if(!logged)return <div className="login"><div className="login-story"><div className="brand"><span className="brand-icon">M</span>ModelHarbor</div><span className="eyebrow">ONE ENTRANCE. MANY POSSIBILITIES.</span><h1>让每一次调用，<br/>都有清晰的去向。</h1><p>连接分散的上游站点，统一管理模型与路由。<br/>从一个入口，掌握每一条调用链路。</p><div className="login-lines"><span>01 · 连接站点</span><span>02 · 配置路由</span><span>03 · 追踪调用</span></div></div><Card className="login-card"><Tag color="green">本地管理控制台</Tag><Typography.Title level={2}>欢迎回来</Typography.Title><Typography.Paragraph type="secondary">输入管理员令牌，进入你的模型工作台。</Typography.Paragraph><Form layout="vertical" onFinish={login}><Form.Item name="token" label="管理员令牌" rules={[{required:true,message:'请输入管理员令牌'}]}><Input.Password size="large" placeholder="查看数据目录中的 admin.token" autoComplete="current-password"/></Form.Item><Button block size="large" type="primary" htmlType="submit" loading={pending}>进入控制台 <ArrowRightOutlined/></Button></Form><p className="login-note"><SafetyCertificateOutlined/> 凭证加密存储 · 默认仅监听本机</p></Card></div>;
  return <Layout className="shell"><Layout.Sider width={224} className="sidebar" breakpoint="lg" collapsedWidth={66}><Link to="/" className="brand"><span className="brand-icon">M</span><span className="brand-name">ModelHarbor</span></Link><div className="nav-section">工作空间</div><Menu theme="dark" mode="inline" selectedKeys={[location.pathname]} items={nav} onClick={({key})=>navigate(key)}/><div className="sidebar-bottom"><span className="status-dot"/> 开发预览 · 0.1.0</div></Layout.Sider><Layout><header className="topbar"><div><span className="breadcrumb">工作空间</span><span className="breadcrumb-slash">/</span>{nav.find(n=>n.key===location.pathname)?.label||'控制台'}</div><Button type="text" icon={<LogoutOutlined/>} onClick={()=>{session.clear();setLogged(false);client.clear();}}>退出</Button></header><main className="content"><Routes><PageRoute path="/" element={<Overview/>}/><PageRoute path="/sites" element={<Sites/>}/><PageRoute path="/routing" element={<Routing/>}/><PageRoute path="/probe-flow" element={<ProbeFlow/>}/><PageRoute path="/keys" element={<DownstreamKeys/>}/><PageRoute path="/logs" element={<Logs/>}/><PageRoute path="/consumption" element={<Consumption/>}/><PageRoute path="*" element={<Empty description="页面不存在"><Link to="/">返回概览</Link></Empty>}/></Routes></main></Layout></Layout>;
}
