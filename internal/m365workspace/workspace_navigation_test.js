// Run with: node internal/m365workspace/workspace_navigation_test.js
// Exercises the actual browser script without dependencies or Microsoft calls.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
class Element {
 constructor(tag) { this.tag=tag;this.children=[];this.value='';this.dataset={};this.listeners={};this.classList={toggle(){},add(){},remove(){}}; }
 append(...children) { this.children.push(...children); }
 replaceChildren(...children) { this.children=children;this.value=''; }
 addEventListener(name,fn) { this.listeners[name]=fn; }
 setAttribute() {}
}
const elements=new Map();
const get=id=>{if(!elements.has(id))elements.set(id,new Element(id));return elements.get(id);};
const points=[
 ['in-new','backup-new','Inbox','Mail','alice'],
 ['in-old','backup-old','Inbox','Mail','alice'],
 ['sent-new','backup-new','Sent','Mail','alice'],
 ['sent-old','backup-old','Sent','Mail','alice'],
 ['gone-new','backup-new','New folder','Mail','alice'],
 ['contacts-old','backup-old','Contacts','Contacts','alice'],
 ['bob-old','backup-old','Inbox','Mail','bob']
].map(([snapshot,recoverySet,folderId,service,mailbox])=>({snapshot,recoverySet,folderId,folder:folderId,service,mailbox,account:mailbox,tenant:'tenant',available:true,items:0}));
const loads=[];const pending=new Map();const catalogReplies=[];const catalogQueries=[];
const cursor="before=2026-12-31T02%3A03%3A10.123456Z&offset=100";
const context=vm.createContext({console,URL,URLSearchParams,Set,Map,Date,encodeURIComponent,setTimeout,
 document:{currentScript:{src:'http://localhost/jobs/42/m365-recovery/workspace.js'},getElementById:get,createElement:tag=>new Element(tag),querySelectorAll:()=>[]},
 Option:class extends Element {constructor(label,value){super('option');this.textContent=label;this.value=value;}},
 fetch:async url=>{
  const u=new URL(url,'http://localhost');u.pathname=u.pathname.replace('/jobs/42/m365-recovery','');
  if(u.pathname==='/api/catalog'){catalogQueries.push(u.search.slice(1));return {ok:true,json:async()=>({points,next:cursor,collections:true,console:true,destinations:[],restoreEnabled:true,...(catalogReplies.shift()||{})})};}
  assert.equal(u.pathname,'/api/point');const id=u.searchParams.get('id');loads.push(id);
  if(pending.has(id))await pending.get(id).promise;
  return {ok:true,json:async()=>({snapshot:id,manifest:{version:3,service:'Mail',folderName:id,items:[]}})};
 }
});
vm.runInContext(fs.readFileSync(path.join(__dirname,'calendar.js'),'utf8'),context);
vm.runInContext(fs.readFileSync(path.join(__dirname,'workspace.js'),'utf8'),context);
const evaluate=source=>vm.runInContext(source,context);
const flush=()=>new Promise(resolve=>setImmediate(resolve));
async function choose(id){get('point').value=id;get('point').onchange();await flush();}
async function folder(name){const b=get('folders').children.find(b=>b.textContent===name);assert.ok(b,name);b.onclick();await flush();}
(async()=>{
 await evaluate('refresh()');assert.equal(loads.length,0,'opening the portal must not pick a recovery point');
 assert.equal(get('back-to-job').href,'/jobs/42');assert.equal(get('back-to-job').hidden,false);
 await choose('in-old');assert.equal(evaluate('point.snapshot'),'in-old');
 evaluate("selected.add('stale-item');currentPlan={id:'stale-plan'}");
 await folder('Sent');assert.equal(evaluate('point.snapshot'),'sent-old','folder switch must retain the older chosen backup');
 assert.equal(evaluate('selected.size'),0);assert.equal(evaluate('currentPlan'),null);
 await folder('New folder');assert.equal(evaluate('point'),null);assert.equal(evaluate('recoverySet'),'backup-old');
 assert.match(get('notice').textContent,/unavailable in the selected recovery point/);
 assert.ok(!loads.includes('gone-new'),'never substitute the newest point for a missing folder');
 await folder('Inbox');assert.equal(evaluate('point.snapshot'),'in-old','missing folder must not lose the pin');
 get('services').children.find(b=>b.textContent==='Contacts').onclick();await flush();
 assert.equal(evaluate('point.snapshot'),'contacts-old','service navigation retains the pin');
 assert.equal(get('preview-label').textContent,'ITEM PREVIEW');assert.equal(get('attachments-label').hidden,true);
 get('services').children.find(b=>b.textContent==='Mail').onclick();await flush();
 get('accounts').children.find(b=>b.dataset.account==='tenant/bob').onclick();await flush();
 assert.equal(evaluate('point.snapshot'),'bob-old','account navigation retains the pin');
 get('accounts').children.find(b=>b.dataset.account==='tenant/alice').onclick();await flush();
 await choose('in-new');await folder('Sent');assert.equal(evaluate('point.snapshot'),'sent-new','explicit point change replaces the pin');
 let release;pending.set('in-old',{promise:new Promise(resolve=>{release=resolve;})});
 await folder('Inbox');get('point').value='in-old';get('point').onchange();await folder('Sent');
 assert.equal(evaluate('point.snapshot'),'sent-old');release();await flush();
 assert.equal(evaluate('point.snapshot'),'sent-old','late response must not restore the previous folder');
 await choose('');await folder('Inbox');assert.equal(evaluate('point'),null,'explicit clear removes the pin');
 await choose('in-new');
 catalogReplies.push({points:[],next:''});
 await get('older-points').onclick();
 assert.equal(evaluate('point.snapshot'),'in-new','empty older page keeps the current recovery point');
 assert.equal(evaluate('catalogQuery'),'');assert.equal(get('older-points').disabled,true);
 assert.match(get('notice').textContent,/No older restore points/);
 await evaluate('refresh()');
 catalogReplies.push({points:points.filter(p=>p.recoverySet==='backup-old'),next:''});
 await get('older-points').onclick();
 assert.equal(catalogQueries.at(-1),cursor,'exact server cursor must not be rounded through a date input');
 assert.equal(get('newer-points').disabled,false);assert.equal(get('latest-points').disabled,false);
 assert.equal(evaluate('point'),null,'paging cannot retain a plan bound to the previous page');
 await get('newer-points').onclick();assert.equal(catalogQueries.at(-1),'');
 assert.equal(get('newer-points').disabled,true);
 catalogReplies.push({points:points.filter(p=>p.recoverySet==='backup-old'),next:''});
 await get('older-points').onclick();await get('latest-points').onclick();
 assert.equal(evaluate('catalogQuery'),'');assert.equal(evaluate('catalogBack.length'),0);
 await choose('in-new');catalogReplies.push({points:[],next:''});
 get('catalog-date').value='2020-01-01T12:00:00';await get('catalog-date').onchange();
 assert.equal(evaluate('point.snapshot'),'in-new','empty date filter preserves the current point');
 assert.equal(evaluate('catalogQuery'),'');assert.match(get('notice').textContent,/No restore points before that date/);
 get('confirm-password').value='secret';get('confirm-code').value='123456';evaluate("currentPlan={id:'old-plan'}");
 get('review-dialog').listeners.close();assert.equal(get('confirm-password').value,'');assert.equal(get('confirm-code').value,'');assert.equal(evaluate('currentPlan'),null);
 evaluate("runID='restore-42';busy=true;fetch=async()=>{throw new Error('Temporary connection failure')}");
 await evaluate('pollRun()');assert.equal(get('retry-progress').hidden,false);assert.equal(evaluate('busy'),true,'uncertain progress must not enable a second restore');
 evaluate("fetch=async()=>({ok:true,json:async()=>({status:'acknowledged',selected:1,acknowledged:1,verified:1,items:[],destination:'alice'})})");
 await get('retry-progress').onclick();assert.equal(get('retry-progress').hidden,true);assert.equal(evaluate('busy'),false);
 evaluate("fetch=async()=>({status:401,ok:false})");
 await assert.rejects(evaluate("api('/api/catalog')"),/Console session ended/);
 assert.equal(get('session-expired').hidden,false);assert.equal(get('login').hidden,true,'managed sessions must not ask for a lab token');
 console.log('PASS: recovery point pin, missing folders, explicit changes, service/account navigation, stale responses, precise paging, empty pages, newer/latest and date recovery, source-job link, service labels, dialog cleanup, status retry and console session expiry');
})().catch(error=>{console.error(error);process.exitCode=1;});
