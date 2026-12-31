'use strict';
const $ = id => document.getElementById(id);
const basePath=new URL('.',document.currentScript.src).pathname.replace(/\/$/,'');
let catalog = null, point = null, selected = new Set(), opened = '', account = '', currentPlan = null, runID = '';
let loading = false, busy = false, requestVersion = 0;
let runLabels = new Map(), progressLoading = false;
function mailView(){return !catalog?.collections||service==='Mail';}
function itemWord(){return mailView()?'message':'item';}
function consoleSessionEnded(){
 $('app').hidden=true;$('login').hidden=true;$('session-expired').hidden=false;
 currentPlan=null;$('confirm-password').value='';$('confirm-code').value='';
 if($('review-dialog').open)$('review-dialog').close();
}
let service = 'Mail', resourceFolder = '', currentPage = 0;
// Resource IDs differ between folders; pin navigation to the aggregate backup.
let recoverySet = '';
function navigateResource(change){
 change();++requestVersion;loading=false;point=null;currentPlan=null;selected.clear();opened='';renderAccount();
}
const notice = text => { $('notice').textContent = text; };
const stamp = value => value ? new Date(value).toLocaleString(undefined, {dateStyle:'medium',timeStyle:'short'}) : 'Not captured';
const shortID = id => `${id.slice(0,12)}…`;
async function api(path, body, signal) {
 const options = {credentials:'same-origin',cache:'no-store'};if(signal)options.signal=signal;
 if (body !== undefined) {options.method='POST';options.headers={'Content-Type':'application/json','X-Workspace-CSRF':catalog?.csrf || ''};options.body=JSON.stringify(body);}
 const response = await fetch(basePath+path,options);
 if(basePath&&(response.status===401||response.redirected)){
  consoleSessionEnded();throw new Error('Console session ended. Sign in again to continue.');
 }
 if (!response.ok) {
  if (response.status===401 && path!=='/login') {$('app').hidden=true;$('login').hidden=false;}
  throw new Error(await response.text());
 }
 return response.json();
}
function node(tag,text,cls) {const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;}
function accountKey(p){return `${p.tenant}/${p.mailbox}`;}
function messageLabel(item){return item.preview?.subject || (item.preview ? (mailView()?'(No subject)':'(Unnamed item)') : `Archived ${itemWord()} ${item.file} — preview unavailable`);}
function archivedDetail(key,value){
 const data=NativeCalendar.parse(value),labels={start:'Starts',end:'Ends',location:'Location',organizer:'Organizer',attendees:'Attendees',recurrence:'Repeats',isAllDay:'All day',isCancelled:'Cancelled'};
 let text=data;
 if(key==='start'||key==='end'){const time=NativeCalendar.instant(data);text=time?`${stamp(time.date)} (${time.zone})`:value;}
 else if(key==='location')text=data?.displayName||'';
 else if(key==='organizer')text=[data?.emailAddress?.name,data?.emailAddress?.address].filter(Boolean).join(' · ');
 else if(key==='attendees'&&Array.isArray(data))text=data.map(a=>[a.emailAddress?.name,a.emailAddress?.address].filter(Boolean).join(' · ')).join('; ');
 else if(key==='recurrence'&&data?.pattern)text=`${data.pattern.type} · every ${data.pattern.interval}${data.range?.endDate?' · until '+data.range.endDate:''}${data.range?.numberOfOccurrences?' · '+data.range.numberOfOccurrences+' occurrences':''}`;
 else if(typeof data==='boolean')text=data?'Yes':'No';
 else if(typeof data==='object'&&data!==null)text=JSON.stringify(data,null,2);
 return [labels[key]||key,String(text??'')];
}
function hasAttachments(item){return item.preview?.hasAttachments===true||(item.attachments?.length||0)>0;}
function attachmentIndicator(){
 const ns='http://www.w3.org/2000/svg',icon=document.createElementNS(ns,'svg');
 icon.classList.add('attachment-indicator');icon.setAttribute('viewBox','0 0 24 24');
 icon.setAttribute('role','img');icon.setAttribute('aria-label','Has attachments');
 const title=document.createElementNS(ns,'title');title.textContent='Has attachments';icon.append(title);
 const path=document.createElementNS(ns,'path');
 path.setAttribute('d','M21.44 11.05l-9.19 9.19a6 6 0 0 1-8.49-8.49l10.6-10.6a4 4 0 0 1 5.66 5.66L9.41 17.41a2 2 0 0 1-2.83-2.83l9.2-9.19');
 icon.append(path);return icon;
}
let catalogQuery = '', catalogBack = [], catalogVersion = 0, catalogLoading = false;
function historyControls(){
 const managed=!!catalog?.console;
 for(const id of ['catalog-date-label','older-points','newer-points','latest-points','history-status'])$(id).hidden=!managed;
 $('older-points').disabled=catalogLoading||!catalog?.next;
 $('newer-points').disabled=catalogLoading||!catalogBack.length;
 $('latest-points').disabled=catalogLoading||!catalogQuery;
 $('refresh').disabled=catalogLoading;
 $('point').disabled=catalogLoading||loading||!catalog?.points?.length;
 $('catalog-date').disabled=catalogLoading;
 const before=new URLSearchParams(catalogQuery).get('before');
 if(before){const d=new Date(before);d.setMinutes(d.getMinutes()-d.getTimezoneOffset());$('catalog-date').value=d.toISOString().slice(0,19);}else $('catalog-date').value='';
 const count=new Set((catalog?.points||[]).map(p=>p.recoverySet||p.snapshot)).size;
 $('history-status').textContent=`${count} backup${count===1?'':'s'} on this page · ${catalogQuery?'Historical view':'Latest view'}${catalog?.next?'':' · No older pages'}`;
}
async function refresh(query=catalogQuery,direction='refresh'){
 const version=++catalogVersion;catalogLoading=true;historyControls();
 try{
  const data=await api('/api/catalog'+(query?'?'+query:''));
  if(version!==catalogVersion)return;
  if(!data.points.length&&!data.next&&catalog?.points.length&&direction!=='refresh'){
   if(direction==='older')catalog.next='';
   notice(direction==='older'?'No older restore points. The current page and selection have been kept.':'No restore points before that date. The current page and selection have been kept.');
   return;
  }
  if(direction==='older')catalogBack.push(catalogQuery);
  else if(direction==='newer')catalogBack.pop();
  else if(direction==='latest'||direction==='date')catalogBack=[];
  if(query!==catalogQuery){++requestVersion;loading=false;point=null;recoverySet='';currentPlan=null;selected.clear();opened='';}
  catalogQuery=query;renderCatalog(data);
 }finally{if(version===catalogVersion){catalogLoading=false;historyControls();}}
}
function renderCatalog(data){
 catalog=data;$('console-confirm').hidden=!data.console;$('scope').textContent=data.scope;
 if(data.console&&basePath.endsWith('/m365-recovery')){$('back-to-job').href=basePath.slice(0,-'/m365-recovery'.length);$('back-to-job').hidden=false;}
 if(data.collections){$('capture-note').textContent='Committed resource captures. Each folder or drive has its own recovery points; a job with failed resources is reported as partial.';$('workspace-footer').textContent='Data is read from the encrypted archive. Downloads verify archived file digests. HTML can load remote images and styles; JavaScript stays disabled.';}
 const destination=$('destination').value;
 $('destination').replaceChildren();
 if (!data.restoreEnabled){$('destination').append(new Option('Tenant restore disabled',''));notice('Browse mode. Tenant writes are disabled for this workspace.');}
 else {for(const d of data.destinations)$('destination').append(new Option(d,d));if(data.destinations.includes(destination))$('destination').value=destination;}
 const accounts=new Map();for(const p of data.points)if(p.available)accounts.set(accountKey(p),p.account);
 if(!accounts.has(account))account=accounts.keys().next().value||'';
 $('accounts').replaceChildren();
 for(const [key,name]of accounts){const b=node('button',name,key===account?'active':'');b.type='button';b.onclick=()=>{navigateResource(()=>{account=key;});};b.dataset.account=key;$('accounts').append(b);}
 if(!data.points.length)notice(data.console?'No restorable backups on this history page. Use Older page, Newer page or Latest restore points.':'No captured restore points. Store a native capture in the dedicated test repository first.');
 else notice(data.restoreEnabled?'Choose a restore point from the backups on this page.':'Browse mode. Tenant writes are disabled for this workspace.');
 renderAccount();
}
function renderAccount(){
 document.querySelectorAll('[data-account]').forEach(n=>n.classList.toggle('active',n.dataset.account===account));
 const accountPoints=catalog.points.filter(p=>p.available&&accountKey(p)===account);
 const services=[...new Set(accountPoints.map(p=>p.service||'Mail'))];if(!services.includes(service))service=services[0]||'Mail';
 if(catalog.collections){$('services').replaceChildren();for(const name of services){const button=node('button',name,name===service?'service active':'service');button.onclick=()=>{navigateResource(()=>{service=name;});};$('services').append(button);}}
 let points=accountPoints.filter(p=>(p.service||'Mail')===service);
 if(catalog.collections){const folders=new Map();for(const p of points)if(!folders.has(p.folderId))folders.set(p.folderId,p.folder);if(!folders.has(resourceFolder))resourceFolder=folders.keys().next().value||'';const nav=$('folders');nav.replaceChildren();for(const [id,name]of folders){const button=node('button',name,id===resourceFolder?'active':'');button.onclick=()=>{navigateResource(()=>{resourceFolder=id;});};nav.append(button);}points=points.filter(p=>p.folderId===resourceFolder);}
 const previous=point?.snapshot||'';$('point').replaceChildren(new Option('Choose a captured restore point',''));
 for(const p of points)$('point').append(new Option(`${stamp(p.pageTime||p.captured)} · ${p.folder} · ${p.items} ${p.items===1?'item':'items'} · ${shortID(p.snapshot)}`,p.snapshot));
 const damaged=catalog.points.filter(p=>!p.available).length;
 if(damaged)notice(`${damaged} restore point(s) could not be verified and are unavailable. Inspect repository integrity.`);
 const target=points.find(p=>p.snapshot===previous)||
  (recoverySet?points.find(p=>p.recoverySet===recoverySet):null);
 if(target){
  $('point').value=target.snapshot;
  if(point?.snapshot!==target.snapshot)loadPoint(target.snapshot);
 }else{
  point=null;currentPlan=null;selected.clear();renderPoint();
  if(recoverySet)notice('This folder or service is unavailable in the selected recovery point. Choose another point explicitly to change it.');
 }
}
async function loadPoint(id){
 const version=++requestVersion;selected.clear();opened='';currentPlan=null;point=null;loading=true;renderPoint();
 if(!id){loading=false;notice('No restore point selected. Selection cleared.');renderPoint();return;}
 notice('Reading and verifying the encrypted restore point…');
 try{
  const data=await api(`/api/point?id=${encodeURIComponent(id)}`);
  if(version!==requestVersion)return;
  point=data;notice(data.manifest.retained?'This resource was not freshly captured in that run. Its previous successful capture is retained; check the captured time.':'Restore point verified. Selection was cleared when the restore point changed.');
 }catch(e){if(version===requestVersion)notice(e.message);}
 finally{if(version===requestVersion){loading=false;renderPoint();}}
}
function renderPoint(){
 const b=point?.manifest;if(service==='Calendar')calendarPreviewOpen=false;
 $('point').disabled=loading||catalogLoading||!catalog?.points?.length;
 $('preview-label').textContent=mailView()?'MESSAGE PREVIEW':'ITEM PREVIEW';
 $('search-label').textContent=mailView()?'Search captured messages':'Search captured items';
 $('sort').setAttribute('aria-label',mailView()?'Sort messages':'Sort items');
 $('search').placeholder=mailView()?'Search subject, sender or recipients':'Search name or captured details';
 $('attachments-label').hidden=!mailView();
 $('sort').options?.[0]&&($('sort').options[0].textContent=mailView()?'Newest received':service==='Calendar'?'Newest starts':'Capture order');
 $('sort').options?.[1]&&($('sort').options[1].textContent=mailView()?'Subject A–Z':'Name A–Z');
 if($('sort').options?.[2])$('sort').options[2].hidden=!mailView();
 if(!mailView()&&$('sort').value==='sender')$('sort').value='subject';
 $('point-time').textContent=b?stamp(b.capturedAt):(loading?'Verifying restore point…':'No restore point selected');
 $('point-id').textContent=point?`Snapshot ${shortID(point.snapshot)}`:'';
 $('point-id').title=point?.snapshot||'';
 const unit=mailView()?'messages':'items';$('point-count').textContent=`${b?.items.length||0} ${(b?.items.length||0)===1?unit.slice(0,-1):unit}`;if(catalog?.collections){$('item-column').textContent=mailView()?'Message':'Item';$('date-column').textContent=service==='Mail'?'Received':service==='Calendar'?'Starts':'Captured';}
 if(!catalog?.collections)$('folders').textContent=b?.folderName|| (b?'Captured mail folder':'Select a restore point');
 $('folder-title').textContent=b?.folderName||(catalog?.collections?service:'Mail');
 $('search-scope').textContent=catalog?.collections?'Search covers captured subject, sender and recipients in this folder. Bodies load when an item is opened.':!b?'Scope: choose a captured restore point.':b.version>=2?'Scope: captured messages in this point and folder. Body search covers stored plain text; some bodies may be missing or truncated.':'Scope: selected capture only. This older sample has no readable catalog; subject/body search is unavailable.';
 $('search-scope').title=$('search-scope').textContent;
 $('search').disabled=!b||b.version<2;$('attachments').disabled=!b||b.version<2;
 $('search').value='';$('attachments').checked=false;currentPage=0;renderRows();showPreview(null);basket();
}
function matching(){
 const q=$('search').value.toLocaleLowerCase().trim();const attach=$('attachments').checked;
 return [...(point?.manifest.items||[])].filter(item=>{
  const p=item.preview;
  if(attach&&!hasAttachments(item))return false;
  return !q||[p?.subject,p?.senderName,p?.senderAddress,p?.to,p?.cc,p?.body,...Object.values(p?.details||{})].filter(Boolean).join('\n').toLocaleLowerCase().includes(q);
 }).sort((a,b)=>{const x=a.preview||{},y=b.preview||{};switch($('sort').value){case'subject':return(x.subject||'').localeCompare(y.subject||'');case'sender':return(x.senderName||x.senderAddress||'').localeCompare(y.senderName||y.senderAddress||'');default:return service==='Calendar'?(NativeCalendar.event(b)?.start||0)-(NativeCalendar.event(a)?.start||0):new Date(y.received||0)-new Date(x.received||0);}});
}
function renderRows(){
 const items=matching();const calendar=!!catalog?.collections&&service==='Calendar';
 $('calendar-controls').hidden=!calendar;const grid=calendar&&$('calendar-view').value!=='list';
 $('workspace-panes').classList.toggle('calendar-layout',grid);$('workspace-panes').classList.toggle('calendar-preview',grid&&calendarPreviewOpen);$('preview-panel').hidden=grid&&!calendarPreviewOpen;$('calendar-hide-preview').hidden=!grid||!calendarPreviewOpen;
 $('calendar-grid').hidden=!grid;$('item-table').hidden=grid;$('pager').hidden=grid;
 if(!calendar||!grid)$('calendar-note').hidden=true;
 if(grid){renderCalendar(items);return;}
 $('rows').replaceChildren();$('results').textContent=`${items.length} shown`;
 if(!items.length){const tr=node('tr'),td=node('td',loading?'Verifying captured data…':point?`No matching captured ${itemWord()}s.`:'Select a restore point.','empty');td.colSpan=3;tr.append(td);$('rows').append(tr);}
 const pageSize=100;currentPage=Math.min(currentPage,Math.max(0,Math.ceil(items.length/pageSize)-1));
 for(const item of items.slice(currentPage*pageSize,(currentPage+1)*pageSize)){
  const tr=node('tr');tr.classList.toggle('selected',item.id===opened);
  const check=node('input');check.type='checkbox';check.checked=selected.has(item.id);check.setAttribute('aria-label',`Select ${messageLabel(item)}`);
  check.onchange=()=>{check.checked?selected.add(item.id):selected.delete(item.id);basket();};
  const first=node('td');first.append(check);
  const content=node('td'),button=node('button',undefined,'message-open');button.type='button';
  const subject=node('span',undefined,'message-subject');
  subject.append(node(item.preview?.read===false?'strong':'span',messageLabel(item)));
  if(hasAttachments(item))subject.append(attachmentIndicator());
  button.append(subject);
  button.append(node('span',catalog?.collections&&service!=='Mail'?`${item.bytes||0} archived bytes`:item.preview?[item.preview.senderName,item.preview.senderAddress].filter(Boolean).join(' · ')||'Sender not captured':'Native payload available','sender'));
  button.onclick=()=>openItem(item);content.append(button);
  const date=node('td',catalog?.collections&&service==='Calendar'?stamp(NativeCalendar.event(item)?.start):catalog?.collections&&service!=='Mail'?stamp(point.manifest.capturedAt):item.preview?.received?stamp(item.preview.received):'Not captured','date');
  tr.append(first,content,date);$('rows').append(tr);
 }
 $('pager').replaceChildren();if(items.length>pageSize){const back=node('button','Previous','secondary'),next=node('button','Next','secondary');back.disabled=currentPage===0;next.disabled=(currentPage+1)*pageSize>=items.length;back.onclick=()=>{currentPage--;renderRows();};next.onclick=()=>{currentPage++;renderRows();};$('pager').append(back,node('span',` Page ${currentPage+1} of ${Math.ceil(items.length/pageSize)} `),next);}
 const all=$('select-all');all.disabled=!items.length;all.checked=!!items.length&&items.every(i=>selected.has(i.id));all.indeterminate=items.some(i=>selected.has(i.id))&&!all.checked;
}
function showPreview(item){
 ++filePreviewVersion;filePreviewController?.abort();const pane=$('preview');pane.replaceChildren();if(!item){const d=node('div',undefined,'empty');d.append(node('h2',`Choose a ${itemWord()}`),node('p','Preview its captured version before recovery.'));pane.append(d);return;}
 pane.append(node('h2',messageLabel(item)));
 const p=item.preview;
 if(!p){pane.append(node('p','The archived restore payload is available, but this item has no readable preview.','muted'));return;}
 const dl=node('dl');
 for(const [k,v]of [['From',[p.senderName,p.senderAddress].filter(Boolean).join(' · ')||'Not captured'],['To',p.to||'Not captured'],['Cc',p.cc||'Not captured'],['Received',stamp(p.received)],['Sent',stamp(p.sent)],['State',p.read===undefined?'Not captured':p.read?'Read':'Unread']])dl.append(node('dt',k),node('dd',v));
 if(catalog?.collections&&point?.manifest.service!=='Mail')dl.replaceChildren();for(const [key,value]of Object.entries(p.details||{})){const [label,text]=archivedDetail(key,value);dl.append(node('dt',label),node('dd',text));}
 if(mailView()){
  const details=node('details',undefined,'message-details');
  const summary=node('summary',[p.senderName||p.senderAddress||'Sender not captured',p.received?stamp(p.received):''].filter(Boolean).join(' · ')+' · Details');
  summary.title='Show sender, recipients, dates and read state';details.append(summary,dl);pane.append(details);
 }else if(service==='Calendar'&&dl.children.length){const details=node('details',undefined,'message-details');const event=NativeCalendar.event(item);details.append(node('summary',event?`${stamp(event.start)} – ${stamp(event.end)} · Details`:'Captured event details'),dl);pane.append(details);}else if(dl.children.length)pane.append(dl);
 let bodyModes=null;
 if(catalog?.collections){
  const downloads=node('div',undefined,'preview-downloads');
  const download=(label,index)=>{const a=node('a',label);const q=new URLSearchParams({snapshot:point.snapshot,item:item.id});if(index!==undefined)q.set('attachment',String(index));a.href=basePath+'/api/download?'+q;a.download='';a.title=label;downloads.append(a);};
  if(item.downloadable)download('Download captured file');
  for(const [index,a]of (item.attachments||[]).entries()){
   if(a.data){download(`${a.name} (${a.data.size||0} bytes)`,index);if(supportsFilePreview(a.name)){const button=node('button','Preview','attachment-preview');button.type='button';button.setAttribute('aria-label',`Preview ${a.name}`);button.onclick=()=>{if(bodyModes)bodyModes.hidden=true;renderFilePreview(body,point.snapshot,item.id,index,()=>showPreview(item));};downloads.append(button);}}
   else{const note=node('span',a.name,'muted');note.title=`${a.kind}; included in native restore, separate download unavailable`;downloads.append(note);}
  }
  if(downloads.children.length)pane.append(downloads);
 }else if(p.hasAttachments)pane.append(node('p','Attachments are included in the native restore payload.','muted'));
 const body=node('div',undefined,'message-body');
 if(item.downloadable&&supportsFilePreview(p.subject||'')){pane.append(body);renderFilePreview(body,point.snapshot,item.id,-1);return;}
 const showText=()=>{body.replaceChildren(node('pre',p.bodyAvailable?(p.body||'(Empty plain-text body)'):(mailView()?'Plain-text body not available in this capture.':'No inline content preview. Use the captured details and available download links.'),'body-text'));if(p.bodyTruncated)body.append(node('p','Text preview truncated at the lab size limit.','muted'));};
 const htmlURL=point?.htmlPreviews?.[item.id];
 if(p.htmlAvailable&&htmlURL){
  const controls=node('div',undefined,'preview-modes'),formatted=node('button','Formatted HTML','secondary active'),text=node('button','Plain text','secondary');formatted.type=text.type='button';
  const showHTML=()=>{body.replaceChildren();const frame=node('iframe');frame.title='Formatted message body';frame.className='html-body';frame.setAttribute('sandbox','');frame.referrerPolicy='no-referrer';frame.src=htmlURL;body.append(frame);if(p.htmlTruncated)body.append(node('p','HTML preview truncated at the lab size limit.','muted'));formatted.classList.add('active');text.classList.remove('active');};
  formatted.onclick=showHTML;text.onclick=()=>{showText();text.classList.add('active');formatted.classList.remove('active');};controls.append(formatted,text);bodyModes=controls;const note=node('span','External images enabled','preview-note');note.title='Remote images and styles may load. JavaScript is disabled and the message is isolated from the portal.';controls.append(note);pane.append(controls);showHTML();
 }else{showText();if(mailView())pane.append(node('p','Formatted HTML is unavailable for this captured message.','muted'));}
 pane.append(body);
}
function basket(){
 $('selected-count').textContent=`${selected.size} ${itemWord()}${selected.size===1?'':'s'} selected`;
 $('clear').disabled=!selected.size||busy;$('review').disabled=!selected.size||busy||!catalog?.restoreEnabled||!point||!$('destination').value;
 const matches=matching();$('select-all').checked=!!matches.length&&matches.every(i=>selected.has(i.id));$('select-all').indeterminate=matches.some(i=>selected.has(i.id))&&!$('select-all').checked;
}
$('login-form').onsubmit=async e=>{e.preventDefault();try{await api('/login',{token:$('token').value});$('token').value='';$('login-error').textContent='';await refresh();$('login').hidden=true;$('app').hidden=false;}catch(e){$('login-error').textContent=e.message;}};
$('refresh').onclick=()=>refresh().catch(e=>notice(e.message));
$('point').onchange=()=>{
 const id=$('point').value;
 recoverySet=catalog.points.find(p=>p.snapshot===id)?.recoverySet||'';
 loadPoint(id);
};
for(const id of ['search','attachments','sort'])$(id).addEventListener('input',()=>{currentPage=0;renderRows();basket();});
$('clear').onclick=()=>{selected.clear();renderRows();basket();};
$('select-all').onchange=()=>{const value=$('select-all').checked;for(const it of matching())value?selected.add(it.id):selected.delete(it.id);renderRows();basket();};
$('review').onclick=async()=>{
 if(!point||busy)return;busy=true;basket();
 try{
  currentPlan=await api('/api/plan',{snapshot:point.snapshot,items:[...selected],destination:$('destination').value});
  const dl=$('plan-details');dl.replaceChildren();
  for(const [key,value]of [[mailView()?'Messages':'Items',String(currentPlan.count)],['Source point',currentPlan.snapshot],['Destination',currentPlan.destination],['Behavior',currentPlan.mode]])dl.append(node('dt',key),node('dd',value));
  $('review-title').textContent=`Restore selected ${itemWord()}s`;
  $('restore-behavior').textContent=mailView()?'A new mail folder will be created. Existing mail stays unchanged. No message is sent.':'Selected items will be created in a new restore folder or resource. Existing items stay unchanged.';
  if(service==='Calendar')$('restore-behavior').textContent+=' A recurring selection restores its captured series, not just the occurrence displayed in the calendar.';
  $('confirm').disabled=false;$('review-dialog').showModal();
 }catch(e){notice(e.message);}finally{busy=false;basket();}
};
$('confirm').onclick=async()=>{
 if(!currentPlan||busy)return;busy=true;basket();$('confirm').disabled=true;
 try{
  const run=await api('/api/restore',{plan:currentPlan.id,confirm:true,password:$('confirm-password').value,code:$('confirm-code').value});currentPlan=null;$('confirm-password').value='';$('confirm-code').value='';$('review-dialog').close();runID=run.id;runLabels=new Map((point?.manifest.items||[]).map(it=>[it.id,messageLabel(it)]));$('progress').hidden=false;pollRun();
 }catch(e){notice(e.message);busy=false;basket();$('confirm').disabled=false;}
};
async function pollRun(){
 if(progressLoading||!runID)return;
 const expected=runID;progressLoading=true;$('retry-progress').hidden=true;
 try{
  const run=await api(`/api/run?id=${encodeURIComponent(expected)}`);
  if(runID!==expected)return;
  $('console-run').hidden=!run.consoleRun;if(run.consoleRun)$('console-run').href='/runs/'+run.consoleRun;
 $('run-state').textContent=run.status;$('cancel-run').disabled=run.status!=='running';
  $('run-summary').textContent=`Selected ${run.selected} · Acknowledged ${run.acknowledged} · ${catalog?.collections?'File hashes verified':'Independently verified'} ${run.verified}${catalog?.collections?` · Attachment hashes verified ${run.verifiedAttachments||0}`:''}`;
  $('run-folder').textContent=run.folderName?`Destination: ${run.destination} / ${run.folderName}`:`Destination: ${run.destination}`;
  $('run-error').textContent=run.error||'';
  $('run-items').replaceChildren();for(const result of run.items){$('run-items').append(node('li',`${runLabels.get(result.id)||result.id}: ${result.status}`));}
  if(run.status==='running'){setTimeout(pollRun,1000);}else{busy=false;basket();notice(`Restore ${run.status}. Durable journal: ${run.journal}`);}
 }catch(e){$('retry-progress').hidden=false;notice(`Cannot read progress. Use Refresh restore status; do not resubmit the restore. ${e.message}`);}
 finally{progressLoading=false;}
}
// Do not auto-load a default point or issue any Microsoft requests on page open.

$('cancel-run').onclick=async()=>{if(!runID)return;$('cancel-run').disabled=true;try{await api('/api/cancel',{id:runID});notice('Cancellation requested. Previously created items remain; inspect final outcomes before retrying.');}catch(e){notice(e.message);}};

if(basePath){refresh().then(()=>{$('login').hidden=true;$('app').hidden=false;}).catch(e=>notice(e.message));}

$('older-points').onclick=()=>{if(!catalogLoading&&catalog?.next)return refresh(catalog.next,'older').catch(e=>notice(e.message));};
$('newer-points').onclick=()=>{if(!catalogLoading&&catalogBack.length)return refresh(catalogBack[catalogBack.length-1],'newer').catch(e=>notice(e.message));};
$('latest-points').onclick=()=>{if(!catalogLoading)return refresh('','latest').catch(e=>notice(e.message));};
$('catalog-date').onchange=()=>{
 if(catalogLoading)return;
 const value=$('catalog-date').value;
 const query=value?new URLSearchParams({before:new Date(value).toISOString()}).toString():'';
 return refresh(query,'date').catch(e=>notice(e.message));
};

$('retry-progress').onclick=()=>pollRun();
$('destination').onchange=()=>{currentPlan=null;basket();};
$('review-dialog').addEventListener('close',()=>{currentPlan=null;$('confirm-password').value='';$('confirm-code').value='';});

let filePreviewVersion=0, filePreviewController=null, calendarDate=new Date(), calendarPreviewOpen=false;
function supportsFilePreview(name){return /\.(pdf|docx?|xlsx?|pptx?|od[tsp]|rtf|png|jpe?g|gif|webp|avif|bmp|ico|tiff?|heic|heif)$/i.test(name.replace(/\s+$/,''));}
async function renderFilePreview(container,ref,id,attachment,back){
 filePreviewController?.abort();filePreviewController=new AbortController();
 const version=++filePreviewVersion;container.replaceChildren(node('p','Preparing local archived-file preview…','muted'));
 const query=new URLSearchParams({snapshot:ref,item:id});if(attachment>=0)query.set('attachment',String(attachment));
 try{
  const meta=await api('/api/file-preview?'+query,undefined,filePreviewController.signal);
  if(version!==filePreviewVersion||point?.snapshot!==ref||opened!==id)return;
  container.replaceChildren();const tools=node('div',undefined,'file-preview-tools'),canvas=node('div',undefined,'file-preview-canvas'),image=node('img');
  image.alt=`Preview of ${meta.name}`;image.className='file-preview-image';canvas.append(image);
  let page=1;const label=node('span'),previous=node('button','Previous','secondary'),next=node('button','Next','secondary'),zoom=node('select');
  previous.type=next.type='button';previous.setAttribute('aria-label','Previous document page');next.setAttribute('aria-label','Next document page');zoom.setAttribute('aria-label','Preview zoom');
  for(const [text,value]of [['Fit width','fit'],['100%','100'],['150%','150'],['200%','200']])zoom.append(new Option(text,value));
  const show=()=>{if(version!==filePreviewVersion)return;label.textContent=`${page} / ${meta.pages}${meta.totalPages>meta.pages?` (first ${meta.pages} of ${meta.totalPages})`:''}`;previous.disabled=page<=1;next.disabled=page>=meta.pages;image.src=meta.pageURL+'&page='+page;canvas.scrollTop=0;};
  previous.onclick=()=>{if(page>1){page--;show();}};next.onclick=()=>{if(page<meta.pages){page++;show();}};
  zoom.onchange=()=>{image.style.width=zoom.value==='fit'?'100%':zoom.value+'%';image.style.maxWidth=zoom.value==='fit'?'100%':'none';};
  image.onerror=()=>{if(version===filePreviewVersion){container.replaceChildren(node('p','This page could not be rendered. Download the original file instead.','muted'));if(back){const button=node('button','Back to message','secondary');button.onclick=back;container.append(button);}}};
  if(meta.pages>1)tools.append(previous,label,next);else tools.append(node('span',meta.name,'file-preview-name'));
  tools.append(zoom);if(back){const button=node('button','Back to message','secondary');button.type='button';button.onclick=back;tools.append(button);}
  container.append(tools,canvas,node('p',meta.note,'file-preview-note'));show();
 }catch(e){if(version!==filePreviewVersion||e.name==='AbortError')return;container.replaceChildren(node('p',e.message,'muted'));if(back){const button=node('button','Back to message','secondary');button.onclick=back;container.append(button);}}
}
function openItem(item){
 if(service==='Calendar')calendarPreviewOpen=true;opened=item.id;renderRows();showPreview(item);
 if(service==='Calendar'&&typeof innerWidth!=='undefined'&&innerWidth<900)$('preview-panel').scrollIntoView({block:'start',behavior:'smooth'});
 if(catalog.collections){const ref=point.snapshot;api(`/api/item?snapshot=${encodeURIComponent(ref)}&item=${encodeURIComponent(item.id)}`).then(data=>{
  if(point?.snapshot!==ref||opened!==item.id)return;
  item.preview=data.preview;item.attachments=data.attachments;item.downloadable=data.downloadable;point.htmlPreviews ||= {};point.htmlPreviews[item.id]=data.htmlURL;renderRows();showPreview(item);
 }).catch(e=>notice(e.message));}
}
function renderCalendar(items){
 const mode=$('calendar-view').value||'month',range=NativeCalendar.bounds(calendarDate,mode),view=NativeCalendar.events(items,range.start,range.end),grid=$('calendar-grid');
 grid.replaceChildren();grid.className='calendar-grid '+mode;const weekdays=['Mon','Tue','Wed','Thu','Fri','Sat','Sun'];
 $('calendar-period').textContent=mode==='week'?`${range.start.toLocaleDateString(undefined,{day:'numeric',month:'short'})} – ${NativeCalendar.add(range.end,-1).toLocaleDateString(undefined,{day:'numeric',month:'short',year:'numeric'})}`:calendarDate.toLocaleDateString(undefined,{month:'long',year:'numeric'});
 $('calendar-date').value=NativeCalendar.key(calendarDate);
 $('calendar-zone').textContent=Intl.DateTimeFormat().resolvedOptions().timeZone;
 const notes=[];if(view.recurring)notes.push('Recurring schedules are projected from captured rules and may not reflect exceptions. List shows captured items; selecting an occurrence restores its captured series.');if(view.floating)notes.push('Some event time zones are unavailable; those use their captured wall time.');if(view.undated.length)notes.push(`${view.undated.length} items lack readable dates; use List to see them.`);if(view.truncated)notes.push('Calendar projection reached its browsing bound; narrow the search.');
 $('calendar-note').textContent=notes.join(' ');$('calendar-note').hidden=!notes.length;
 for(const name of weekdays)grid.append(node('div',name,'calendar-weekday'));
 const days=Math.round((range.end-range.start)/86400000);grid.style.setProperty('--calendar-weeks',String(days/7));
 for(let i=0;i<days;i++){
  const date=NativeCalendar.add(range.start,i),end=NativeCalendar.add(date,1),cell=node('section',undefined,'calendar-day');
  cell.classList.toggle('outside-month',mode==='month'&&date.getMonth()!==calendarDate.getMonth());cell.classList.toggle('today',NativeCalendar.key(date)===NativeCalendar.key(new Date()));cell.setAttribute('aria-label',date.toLocaleDateString(undefined,{dateStyle:'full'}));
  cell.append(node('span',String(date.getDate()),'calendar-day-number'));const list=node('div',undefined,'calendar-day-events');
  for(const ev of view.events.filter(ev=>ev.start<end&&ev.end>date)){
   const row=node('label',undefined,'calendar-event'),check=node('input'),button=node('button',undefined,'calendar-event-open');
   row.classList.toggle('cancelled',ev.cancelled);row.classList.toggle('selected',opened===ev.id);check.type='checkbox';check.checked=selected.has(ev.id);check.setAttribute('aria-label',`Select ${ev.title}${ev.projected?' (captured series)':''}`);
   check.onchange=()=>{check.checked?selected.add(ev.id):selected.delete(ev.id);renderRows();basket();};button.type='button';
   const time=ev.allDay?'All day':ev.start<date?'Continues':ev.start.toLocaleTimeString(undefined,{hourCycle:'h23',hour:'2-digit',minute:'2-digit'});button.append(node('span',time,'calendar-event-time'),node('span',`${ev.cancelled?'Cancelled · ':''}${ev.title}${ev.projected?' ↻':''}`,'calendar-event-title'));button.title=`${ev.title}\n${ev.start.toLocaleString()} – ${ev.end.toLocaleString()}${ev.projected?'\nRecurring schedule projection; restores the captured series':''}`;button.onclick=()=>openItem(ev.item);row.append(check,button);list.append(row);
  }
  cell.append(list);grid.append(cell);
 }
 $('results').textContent=`${view.events.length} event occurrence${view.events.length===1?'':'s'} in view`;
}
$('calendar-view').onchange=()=>{currentPage=0;renderRows();};
$('calendar-prev').onclick=()=>{calendarDate=$('calendar-view').value==='week'?NativeCalendar.add(calendarDate,-7):new Date(calendarDate.getFullYear(),calendarDate.getMonth()-1,1);renderRows();};
$('calendar-next').onclick=()=>{calendarDate=$('calendar-view').value==='week'?NativeCalendar.add(calendarDate,7):new Date(calendarDate.getFullYear(),calendarDate.getMonth()+1,1);renderRows();};
$('calendar-today').onclick=()=>{calendarDate=new Date();renderRows();};
$('calendar-date').onchange=()=>{const d=new Date($('calendar-date').value+'T12:00:00');if(!Number.isNaN(+d)){calendarDate=d;renderRows();}};

$('calendar-hide-preview').onclick=()=>{calendarPreviewOpen=false;opened='';renderRows();showPreview(null);};
