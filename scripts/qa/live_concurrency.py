exec(open('scripts/qa/live_gateway.py',encoding='utf-8').read().split('created=[]')[0].replace('gateway-results.json','gateway-concurrency.json'))
import threading
created=[]
try:
 code,data,_,_=call('POST','/api/v1/admin/downstream-keys',{'name':'QA-LIVE-CONCURRENCY','maxRpm':0,'maxInflight':1})
 if code!=201:raise RuntimeError('QA key issuance failed')
 created.append(data['key']['id']);secret=data['secret'];barrier=threading.Barrier(3)
 def run(i):
  barrier.wait();return ('concurrency_'+str(i),call('POST','/v1/chat/completions',{'model':'deepseek-v4.1-flash','messages':[{'role':'user','content':'Provide a 12-step synthetic deployment checklist with one sentence per step, including rollback and idempotent retries.'}],'max_tokens':512},secret))
 with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
  f=[pool.submit(run,i) for i in range(2)];barrier.wait()
  for future in f:
   name,result=future.result();save(name,*result)
finally:
 for kid in created:call('DELETE','/api/v1/admin/downstream-keys/'+str(kid))
