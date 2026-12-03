export type Site = { id:number;name:string;platform:string;baseUrl:string;enabled:boolean;hasCredential:boolean;createdAt:string };
export type Channel = {id?:number;siteId:number;upstreamModel:string;priority:number};
export type Route = {id:number;name:string;strategy:'priority'|'round_robin';enabled:boolean;channels:Channel[]};
export type Candidate = {siteId:number;siteName:string;platform:string;upstreamModel:string;priority:number;eligible:boolean;reason:string};
export type Decision = {routeId:number;model:string;strategy:string;candidates:Candidate[]};
export type SyncJob = {id:string;scope:string;status:string;pages:number;read:number;inserted:number;errorCode:string};
export type Status = {name:string;version:string;database:string;capabilities:{platform:string;models:boolean;logCollection:boolean;reserved?:boolean}[]};

export const session = {get:()=>sessionStorage.getItem('modelharbor.admin')||'',set:(v:string)=>sessionStorage.setItem('modelharbor.admin',v),clear:()=>sessionStorage.removeItem('modelharbor.admin')};
export async function api<T>(path:string,init:RequestInit={}):Promise<T> {
  const res=await fetch(`/api/v1/admin${path}`,{...init,headers:{'Content-Type':'application/json',Authorization:`Bearer ${session.get()}`,...init.headers}});
  if(!res.ok){const data=await res.json().catch(()=>({}));if(res.status===401){session.clear();window.dispatchEvent(new Event('modelharbor.logout'));}throw new Error(data.error?.message||'请求未完成，请稍后重试');}
  return res.json() as Promise<T>;
}
