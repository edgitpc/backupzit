'use strict';
const $ = id => document.getElementById(id);
let catalog = null, point = null, selected = new Set(), opened = '', account = '', currentPlan = null, runID = '';
let loading = false, busy = false, requestVersion = 0;
let runLabels = new Map();
const notice = text => { $('notice').textContent = text; };
const stamp = value => value ? new Date(value).toLocaleString(undefined, {dateStyle:'medium',timeStyle:'short'}) : 'Not captured';
const shortID = id => `${id.slice(0,12)}…`;
async function api(path, body) {
 const options = {credentials:'same-origin',cache:'no-store'};
 if (body !== undefined) {options.method='POST';options.headers={'Content-Type':'application/json','X-Workspace-CSRF':catalog?.csrf || ''};options.body=JSON.stringify(body);}
 const response = await fetch(path,options);
 if (!response.ok) {
  if (response.status===401 && path!=='/login') {$('app').hidden=true;$('login').hidden=false;}
  throw new Error(await response.text());
 }
 return response.json();
}
function node(tag,text,cls) {const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;}
function accountKey(p){return `${p.tenant}/${p.mailbox}`;}
function messageLabel(item){return item.preview?.subject || (item.preview ? '(No subject)' : `Message ${item.file} — preview not captured`);}
async function refresh(){
 const data=await api('/api/catalog');catalog=data;$('scope').textContent=data.scope;
 $('destination').replaceChildren();
 if (!data.restoreEnabled){$('destination').append(new Option('Tenant restore disabled',''));notice('Browse mode. Tenant writes are disabled for this workspace.');}
 else {for(const d of data.destinations)$('destination').append(new Option(d,d));}
 const accounts=new Map();for(const p of data.points)if(p.available)accounts.set(accountKey(p),p.account);
 if(!accounts.has(account))account=accounts.keys().next().value||'';
 $('accounts').replaceChildren();
 for(const [key,name]of accounts){const b=node('button',name,key===account?'active':'');b.type='button';b.onclick=()=>{account=key;++requestVersion;loading=false;point=null;currentPlan=null;selected.clear();opened='';renderAccount();};b.dataset.account=key;$('accounts').append(b);}
 if(!data.points.length)notice('No captured restore points. Store a native capture in the dedicated test repository first.');
 renderAccount();
}
function renderAccount(){
 document.querySelectorAll('[data-account]').forEach(n=>n.classList.toggle('active',n.dataset.account===account));
 const points=catalog.points.filter(p=>p.available&&accountKey(p)===account);
 const previous=point?.snapshot||'';$('point').replaceChildren(new Option('Choose a captured restore point',''));
 for(const p of points)$('point').append(new Option(`${stamp(p.captured)} · ${p.folder} · ${p.items} messages · ${shortID(p.snapshot)}`,p.snapshot));
 const damaged=catalog.points.filter(p=>!p.available).length;
 if(damaged)notice(`${damaged} restore point(s) could not be verified and are unavailable. Inspect repository integrity.`);
 if(previous&&points.some(p=>p.snapshot===previous)){$('point').value=previous;}
 else{point=null;selected.clear();renderPoint();}
}
async function loadPoint(id){
 const version=++requestVersion;selected.clear();opened='';currentPlan=null;point=null;loading=true;renderPoint();
 if(!id){loading=false;notice('No restore point selected. Selection cleared.');renderPoint();return;}
 notice('Reading and verifying the encrypted restore point…');
 try{
  const data=await api(`/api/point?id=${encodeURIComponent(id)}`);
  if(version!==requestVersion)return;
  point=data;notice('Restore point verified. Selection was cleared when the restore point changed.');
 }catch(e){if(version===requestVersion)notice(e.message);}
 finally{if(version===requestVersion){loading=false;renderPoint();}}
}
function renderPoint(){
 const b=point?.manifest;
 $('point-time').textContent=b?stamp(b.capturedAt):(loading?'Verifying restore point…':'No restore point selected');
 $('point-id').textContent=point?`Snapshot ${point.snapshot}`:'';
 $('point-count').textContent=`${b?.items.length||0} messages`;
 $('folders').textContent=b?.folderName|| (b?'Captured mail folder':'Select a restore point');
 $('folder-title').textContent=b?.folderName||'Mail';
 $('search-scope').textContent=!b?'Scope: choose a captured restore point.':b.version>=2?'Scope: captured messages in this point and folder. Body search covers stored plain text; some bodies may be missing or truncated.':'Scope: selected capture only. This older sample has no readable catalog; subject/body search is unavailable.';
 $('search').disabled=!b||b.version<2;$('attachments').disabled=!b||b.version<2;
 $('search').value='';$('attachments').checked=false;renderRows();showPreview(null);basket();
}
function matching(){
 const q=$('search').value.toLocaleLowerCase().trim();const attach=$('attachments').checked;
 return [...(point?.manifest.items||[])].filter(item=>{
  const p=item.preview;
  if(attach&&p?.hasAttachments!==true)return false;
  return !q||[p?.subject,p?.senderName,p?.senderAddress,p?.to,p?.cc,p?.body].filter(Boolean).join('\n').toLocaleLowerCase().includes(q);
 }).sort((a,b)=>{const x=a.preview||{},y=b.preview||{};switch($('sort').value){case'subject':return(x.subject||'').localeCompare(y.subject||'');case'sender':return(x.senderName||x.senderAddress||'').localeCompare(y.senderName||y.senderAddress||'');default:return new Date(y.received||0)-new Date(x.received||0);}});
}
function renderRows(){
 const items=matching();$('rows').replaceChildren();$('results').textContent=`${items.length} shown`;
 if(!items.length){const tr=node('tr'),td=node('td',loading?'Verifying captured data…':point?'No matching captured messages.':'Select a restore point.','empty');td.colSpan=3;tr.append(td);$('rows').append(tr);}
 for(const item of items){
  const tr=node('tr');tr.classList.toggle('selected',item.id===opened);
  const check=node('input');check.type='checkbox';check.checked=selected.has(item.id);check.setAttribute('aria-label',`Select ${messageLabel(item)}`);
  check.onchange=()=>{check.checked?selected.add(item.id):selected.delete(item.id);basket();};
  const first=node('td');first.append(check);
  const content=node('td'),button=node('button',undefined,'message-open');button.type='button';
  button.append(node(item.preview?.read===false?'strong':'span',messageLabel(item)));
  button.append(node('span',item.preview?[item.preview.senderName,item.preview.senderAddress].filter(Boolean).join(' · ')||'Sender not captured':'Native payload available','sender'));
  if(item.preview?.hasAttachments)button.append(node('span','Has attachments · names not captured','sender'));
  button.onclick=()=>{opened=item.id;renderRows();showPreview(item);};content.append(button);
  const date=node('td',item.preview?.received?stamp(item.preview.received):'Not captured','date');
  tr.append(first,content,date);$('rows').append(tr);
 }
 const all=$('select-all');all.disabled=!items.length;all.checked=!!items.length&&items.every(i=>selected.has(i.id));all.indeterminate=items.some(i=>selected.has(i.id))&&!all.checked;
}
function showPreview(item){
 const pane=$('preview');pane.replaceChildren();if(!item){const d=node('div',undefined,'empty');d.append(node('h2','Choose a message'),node('p','Preview its captured version before recovery.'));pane.append(d);return;}
 pane.append(node('h2',messageLabel(item)));
 const p=item.preview;
 if(!p){pane.append(node('p','This capture contains the native restore payload, but no readable preview. Capture a readable sample to enable message browsing.','muted'));return;}
 const dl=node('dl');
 for(const [k,v]of [['From',[p.senderName,p.senderAddress].filter(Boolean).join(' · ')||'Not captured'],['To',p.to||'Not captured'],['Cc',p.cc||'Not captured'],['Received',stamp(p.received)],['Sent',stamp(p.sent)],['State',p.read===undefined?'Not captured':p.read?'Read':'Unread']])dl.append(node('dt',k),node('dd',v));
 pane.append(dl);
 if(p.hasAttachments)pane.append(node('p','Attachments are included in the native restore payload. Listing and downloading individual attachments is not available yet.','muted'));
 const body=node('div',undefined,'message-body');
 const showText=()=>{body.replaceChildren(node('pre',p.bodyAvailable?(p.body||'(Empty plain-text body)'):'Plain-text body not available in this capture.','body-text'));if(p.bodyTruncated)body.append(node('p','Text preview truncated at the lab size limit.','muted'));};
 const htmlURL=point?.htmlPreviews?.[item.id];
 if(p.htmlAvailable&&htmlURL){
  const controls=node('div',undefined,'preview-modes'),formatted=node('button','Formatted HTML','secondary active'),text=node('button','Plain text','secondary');formatted.type=text.type='button';
  const showHTML=()=>{body.replaceChildren();const frame=node('iframe');frame.title='Formatted message body';frame.className='html-body';frame.setAttribute('sandbox','');frame.referrerPolicy='no-referrer';frame.src=htmlURL;body.append(frame);if(p.htmlTruncated)body.append(node('p','HTML preview truncated at the lab size limit.','muted'));formatted.classList.add('active');text.classList.remove('active');};
  formatted.onclick=showHTML;text.onclick=()=>{showText();text.classList.add('active');formatted.classList.remove('active');};controls.append(formatted,text);pane.append(controls,node('p','Remote images and styles are enabled. JavaScript is disabled; the message is isolated from the portal.','muted'));showHTML();
 }else{showText();pane.append(node('p','This restore point has no captured HTML. A new capture is needed for original formatting.','muted'));}
 pane.append(body);
}
function basket(){
 $('selected-count').textContent=`${selected.size} message${selected.size===1?'':'s'} selected`;
 $('clear').disabled=!selected.size||busy;$('review').disabled=!selected.size||busy||!catalog?.restoreEnabled||!point;
 const matches=matching();$('select-all').checked=!!matches.length&&matches.every(i=>selected.has(i.id));$('select-all').indeterminate=matches.some(i=>selected.has(i.id))&&!$('select-all').checked;
}
$('login-form').onsubmit=async e=>{e.preventDefault();try{await api('/login',{token:$('token').value});$('token').value='';$('login-error').textContent='';await refresh();$('login').hidden=true;$('app').hidden=false;}catch(e){$('login-error').textContent=e.message;}};
$('refresh').onclick=()=>refresh().catch(e=>notice(e.message));
$('point').onchange=()=>loadPoint($('point').value);
for(const id of ['search','attachments','sort'])$(id).addEventListener('input',()=>{renderRows();basket();});
$('clear').onclick=()=>{selected.clear();renderRows();basket();};
$('select-all').onchange=()=>{const value=$('select-all').checked;for(const it of matching())value?selected.add(it.id):selected.delete(it.id);renderRows();basket();};
$('review').onclick=async()=>{
 if(!point||busy)return;busy=true;basket();
 try{
  currentPlan=await api('/api/plan',{snapshot:point.snapshot,items:[...selected],destination:$('destination').value});
  const dl=$('plan-details');dl.replaceChildren();
  for(const [key,value]of [['Messages',String(currentPlan.count)],['Source point',currentPlan.snapshot],['Destination',currentPlan.destination],['Behavior',currentPlan.mode]])dl.append(node('dt',key),node('dd',value));
  $('confirm').disabled=false;$('review-dialog').showModal();
 }catch(e){notice(e.message);}finally{busy=false;basket();}
};
$('confirm').onclick=async()=>{
 if(!currentPlan||busy)return;busy=true;basket();$('confirm').disabled=true;
 try{
  const run=await api('/api/restore',{plan:currentPlan.id,confirm:true});currentPlan=null;$('review-dialog').close();runID=run.id;runLabels=new Map((point?.manifest.items||[]).map(it=>[it.id,messageLabel(it)]));$('progress').hidden=false;pollRun();
 }catch(e){notice(e.message);busy=false;basket();$('confirm').disabled=false;}
};
async function pollRun(){
 try{
  const run=await api(`/api/run?id=${encodeURIComponent(runID)}`);
  $('run-state').textContent=run.status;$('cancel-run').disabled=run.status!=='running';
  $('run-summary').textContent=`Selected ${run.selected} · Acknowledged ${run.acknowledged} · Independently verified ${run.verified}`;
  $('run-folder').textContent=run.folderName?`Destination: ${run.destination} / ${run.folderName}`:`Destination: ${run.destination}`;
  $('run-error').textContent=run.error||'';
  $('run-items').replaceChildren();for(const result of run.items){$('run-items').append(node('li',`${runLabels.get(result.id)||result.id}: ${result.status}`));}
  if(run.status==='running'){setTimeout(pollRun,1000);}else{busy=false;basket();notice(`Restore ${run.status}. Durable journal: ${run.journal}`);}
 }catch(e){notice(`Cannot read progress. Do not resubmit the restore: ${e.message}`);}
}
// Do not auto-load a default point or issue any Microsoft requests on page open.

$('cancel-run').onclick=async()=>{if(!runID)return;$('cancel-run').disabled=true;try{await api('/api/cancel',{id:runID});notice('Cancellation requested. Previously created items remain; inspect final outcomes before retrying.');}catch(e){notice(e.message);}};
