import {useCallback,useSyncExternalStore} from 'react';
import {useSearchParams} from 'react-router-dom';
import {Button,Space,Tabs} from 'antd';
import {ReloadOutlined} from '@ant-design/icons';
import {useIsFetching,useQueryClient} from '@tanstack/react-query';
import {refreshEvery,updatedLabel} from '../../refresh';
import Logs from './Logs';
import Consumption from './Consumption';

// 「流量」是两件事的同屏：请求链路（本地转发日志）与金额（上游账本）。
// 它们的数据源不同、口径也不同，所以只合并入口，不合并口径：
// 请求看 Logs，钱看 Consumption，各自原样渲染，本页只负责页头、页签与刷新。
const tabOf=(raw:string|null)=>raw==='cost'?'cost':'requests';
// 两个页签各自要订阅的 query 前缀：金额页除了报表还要刷账单明细。
const requestScopes=[['requests']];
const costScopes=[['consumption'],['consumption-records']];

// 页头要写「更新于几秒前」，但数据在嵌入页面的 query 里：这里只订阅缓存，
// 按前缀取这批 query 里最新的 dataUpdatedAt，不重复发请求，也不和子页面抢数据。
const useUpdatedAt=(scopes:string[][])=>{
  const client=useQueryClient();
  const read=()=>scopes.reduce((latest,scope)=>client.getQueryCache().findAll({queryKey:scope}).reduce((max,query)=>Math.max(max,query.state.dataUpdatedAt||0),latest),0);
  const subscribe=useCallback((listener:()=>void)=>client.getQueryCache().subscribe(listener),[client]);
  return useSyncExternalStore(subscribe,read,read);
};

export default function Traffic(){
  const[params,setParams]=useSearchParams();
  const tab=tabOf(params.get('tab'));
  // 页签写回 URL（replace）：刷新、分享、以及 /logs、/consumption 的旧链接重定向
  // 都落在同一屏；非法值回落 requests，不会出现空白页。
  const pickTab=(key:string)=>setParams(next=>{const query=new URLSearchParams(next);query.set('tab',key);return query},{replace:true});
  const client=useQueryClient();
  const updatedAt=useUpdatedAt(tab==='cost'?costScopes:requestScopes);
  const busyRequests=useIsFetching({queryKey:['requests']});
  const busyCost=useIsFetching({queryKey:['consumption']})+useIsFetching({queryKey:['consumption-records']});
  const refreshing=tab==='cost'?busyCost>0:busyRequests>0;
  // 只刷新当前页签的那组查询：金额页要连明细一起刷，请求页只刷请求列表。
  const refresh=()=>{
    if(tab==='cost'){client.invalidateQueries({queryKey:['consumption']});client.invalidateQueries({queryKey:['consumption-records']});return;}
    client.invalidateQueries({queryKey:['requests']});
  };
  return <>
    <div className="page-heading"><div><div className="eyebrow">TRAFFIC &amp; LEDGER</div><h1>流量与金额</h1><p>请求链路在这里，钱只来自上游账本：本地转发日志与上游美元账单分开看，互不冲抵。</p></div><Space><span className="muted">{updatedLabel(updatedAt,refreshEvery.traffic)}</span><Button icon={<ReloadOutlined/>} loading={refreshing} onClick={refresh}>刷新</Button></Space></div>
    <Tabs activeKey={tab} onChange={pickTab} items={[
      {key:'requests',label:'请求',children:<Logs embedded/>},
      {key:'cost',label:'金额',children:<Consumption embedded/>},
    ]}/>
  </>;
}
