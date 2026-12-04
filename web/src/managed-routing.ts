import type {Route} from './api';

export type ManagedChannelDraft={channelId:number;priority:number;disabled:boolean};
export function managedRouteDraft(route:Route):ManagedChannelDraft[]{
 return [...route.channels].sort((a,b)=>a.position-b.position).map(c=>({channelId:c.id!,priority:c.priority,disabled:c.disabled}));
}
export function managedRouteUpdate(route:Route,channels:ManagedChannelDraft[]){
 if(!route.managed)throw new Error('只能维护自动生成的路由');
 const ids=new Set(route.channels.map(c=>c.id));
 if(channels.length!==ids.size||new Set(channels.map(c=>c.channelId)).size!==ids.size||channels.some(c=>!ids.has(c.channelId)))throw new Error('候选已变化，请载入最新版本');
 if(channels.some(c=>!Number.isInteger(c.priority)||c.priority<0||c.priority>10000))throw new Error('优先级必须是 0 到 10000 的整数');
 return {version:route.version,strategy:route.strategy,enabled:route.enabled,channels:channels.map(c=>({channelId:c.channelId,priority:c.priority,disabled:c.disabled}))};
}
