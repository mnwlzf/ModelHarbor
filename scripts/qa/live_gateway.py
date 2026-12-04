import json,time,urllib.request,urllib.error,concurrent.futures
from pathlib import Path
BASE='http://127.0.0.1:18080'
admin=Path('data/admin.token').read_text(encoding='utf-8-sig').strip()
results=[]
def call(method,path,body=None,secret=admin):
 data=None if body is None else json.dumps(body).encode()
 req=urllib.request.Request(BASE+path,data=data,method=method,headers={'Authorization':'Bearer '+secret,'Content-Type':'application/json'})
 start=time.monotonic()
 try:
  with urllib.request.urlopen(req,timeout=100) as res: return res.status,json.load(res),res.headers.get('x-request-id',''),round((time.monotonic()-start)*1000)
 except urllib.error.HTTPError as e:
  try: data=json.load(e)
  except: data={}
  return e.code,data,e.headers.get('x-request-id',''),round((time.monotonic()-start)*1000)
def save(name,status,data,rid,ms):
 row={'case':name,'http':status,'requestId':rid,'durationMs':ms}
 if status>=400: row['error']=data.get('error',{})
 elif 'data' in data: row['models']=[v.get('id') for v in data['data']]
 elif 'decision' in data: row['candidates']=[{'tokenId':c['channel']['tokenId'],'eligible':c['eligible'],'reason':c['reason']} for c in data['decision']['candidates']]
 results.append(row);Path('.tmp/live-acceptance-20261204/gateway-results.json').write_text(json.dumps(results,ensure_ascii=False,indent=2),encoding='utf-8');print(name,status,row.get('error',''))
created=[]
try:
 for label,scopes in [('unrestricted',{}),('only_key_5',{'tokenIds':[5]}),('exclude_current_sources',{'tokenIds':[1]})]:
  status,data,_,_=call('POST','/api/v1/admin/downstream-keys',{'name':'QA-LIVE-20261204-'+label,'maxRpm':0,'maxInflight':0,**scopes})
  if status!=201: save('issue_'+label,status,data,'',0);continue
  key=data['key'];secret=data['secret'];created.append(key['id'])
  save('models_'+label,*call('GET','/v1/models',secret=secret))
  for model in ['deepseek-v4-pro','deepseek-v4.1-flash','codex-auto-review']:
   save(label+'_'+model,*call('POST','/v1/chat/completions',{'model':model,'messages':[{'role':'user','content':'Synthetic code review: why is retrying a payment with a fresh idempotency key unsafe? Give the safe alternative in three concise points.'}],'max_tokens':256},secret))
  status,routes,_,_=call('GET','/api/v1/admin/routes')
  for route in routes if isinstance(routes,list) else []:
   save('preview_'+label+'_'+route['name'],*call('POST','/api/v1/admin/routes/'+str(route['id'])+'/gateway-preview',{'keyId':key['id'],'protocol':'chat','input':1000,'output':256}))
 finally_cleanup=True
finally:
 for kid in created:
  status,data,rid,ms=call('DELETE','/api/v1/admin/downstream-keys/'+str(kid))
  save('cleanup_key_'+str(kid),status,data,rid,ms)
