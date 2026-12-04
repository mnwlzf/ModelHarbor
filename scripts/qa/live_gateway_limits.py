exec(open('scripts/qa/live_gateway.py',encoding='utf-8').read().split('created=[]')[0].replace('gateway-results.json','gateway-limits.json'))
created=[]
try:
 for label,extra in [('rate_exclusion',{'maxRate':0}),('rpm_one',{'maxRpm':1}),('budget_zero',{'budgetMicro':0})]:
  policy={'name':'QA-LIVE-LIMIT-'+label,'maxRpm':0,'maxInflight':0,**extra}
  code,data,_,_=call('POST','/api/v1/admin/downstream-keys',policy)
  if code!=201:continue
  kid=data['key']['id'];secret=data['secret'];created.append(kid)
  for i in range(2 if label=='rpm_one' else 1):
   result=call('POST','/v1/chat/completions',{'model':'deepseek-v4.1-flash','messages':[{'role':'user','content':'Synthetic release check: name two reasons to use idempotency keys when retrying payments.'}],'max_tokens':128},secret)
   save(label+'_'+str(i),*result)
finally:
 for kid in created:call('DELETE','/api/v1/admin/downstream-keys/'+str(kid))
Path('.tmp/live-acceptance-20261204/gateway-limits.json').write_text(json.dumps(results,ensure_ascii=False,indent=2),encoding='utf-8')
