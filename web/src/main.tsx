import React from 'react';
import ReactDOM from 'react-dom/client';
import { ConfigProvider, App as AntApp } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { BrowserRouter } from 'react-router-dom';
import App from './App';
import 'antd/dist/reset.css';
import './style.css';
import './pool.css';
import './cost.css';

const client=new QueryClient({defaultOptions:{queries:{retry:false,refetchOnWindowFocus:false}}});
ReactDOM.createRoot(document.getElementById('root')!).render(<React.StrictMode><ConfigProvider locale={zhCN} theme={{token:{colorPrimary:'#176a61',colorInfo:'#176a61',borderRadius:9,fontFamily:'Inter, "Segoe UI", "Microsoft YaHei", sans-serif',colorBgLayout:'#f5f7f9'}}}><AntApp><QueryClientProvider client={client}><BrowserRouter><App/></BrowserRouter></QueryClientProvider></AntApp></ConfigProvider></React.StrictMode>);
