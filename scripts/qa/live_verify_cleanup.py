import sqlite3,json,urllib.request
from pathlib import Path
c=sqlite3.connect('file:data/modelharbor.db?mode=ro',uri=True);c.row_factory=sqlite3.Row
qa=[]
for row in c.execute('SELECT id,policy,deleted_at FROM downstream_keys'):
 p=json.loads(row['policy'])
 if p['name'].startswith('QA-LIVE'):qa.append({'id':row['id'],'name':p['name'],'deleted':bool(row['deleted_at']),'revoked':p['revoked'],'enabled':p['enabled']})
print(json.dumps(qa,ensure_ascii=False));Path('.tmp/live-acceptance-20261204/cleanup.json').write_text(json.dumps(qa,ensure_ascii=False,indent=2),encoding='utf-8')
c.close()
