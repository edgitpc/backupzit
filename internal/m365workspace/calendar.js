'use strict';
// Pure archive-only calendar projection. It never queries Microsoft or changes
// the native payload selected for restore.
const NativeCalendar = (()=>{
 const dayNames=['sunday','monday','tuesday','wednesday','thursday','friday','saturday'];
 const windowsZones={'UTC':'UTC','GMT Standard Time':'Europe/London','GTB Standard Time':'Europe/Bucharest','FLE Standard Time':'Europe/Helsinki','E. Europe Standard Time':'Europe/Chisinau','W. Europe Standard Time':'Europe/Berlin','Central Europe Standard Time':'Europe/Budapest','Romance Standard Time':'Europe/Paris','Eastern Standard Time':'America/New_York','Central Standard Time':'America/Chicago','Mountain Standard Time':'America/Denver','Pacific Standard Time':'America/Los_Angeles','India Standard Time':'Asia/Kolkata','Tokyo Standard Time':'Asia/Tokyo','AUS Eastern Standard Time':'Australia/Sydney'};
 const parse=v=>{if(typeof v!=='string')return v;try{return JSON.parse(v);}catch{return v;}};
 const day=d=>new Date(d.getFullYear(),d.getMonth(),d.getDate());
 const add=(d,n)=>new Date(d.getFullYear(),d.getMonth(),d.getDate()+n);
 const key=d=>`${d.getFullYear()}-${String(d.getMonth()+1).padStart(2,'0')}-${String(d.getDate()).padStart(2,'0')}`;
 function parts(text){const m=/^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?/.exec(text||'');if(!m)return null;const p=m.slice(1).map(v=>Number(v||0));return p[0]>=100&&p[1]>=1&&p[1]<=12&&p[2]>=1&&p[2]<=new Date(p[0],p[1],0).getDate()&&p[3]<24&&p[4]<60&&p[5]<60?p:null;}
 function instant(raw,allDay=false){
  raw=parse(raw);if(!raw?.dateTime)return null;
  const p=parts(raw.dateTime);if(!p)return null;
  if(allDay)return {date:new Date(p[0],p[1]-1,p[2]),zone:raw.timeZone||'',floating:false};
  if(/(?:Z|[+-]\d{2}:\d{2})$/.test(raw.dateTime)){const date=new Date(raw.dateTime);return Number.isNaN(+date)?null:{date,zone:raw.timeZone||'',floating:false};}
  const zone=windowsZones[raw.timeZone]||raw.timeZone;
  if(!zone)return {date:new Date(p[0],p[1]-1,p[2],p[3],p[4],p[5]||0),zone:'Unspecified',floating:true};
  try{
   const formatter=new Intl.DateTimeFormat('en-CA',{timeZone:zone||'UTC',hourCycle:'h23',year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit'});
   const target=Date.UTC(p[0],p[1]-1,p[2],p[3],p[4],p[5]||0);let t=target;
   for(let i=0;i<3;i++){const f={};for(const x of formatter.formatToParts(new Date(t)))f[x.type]=x.value;const represented=Date.UTC(+f.year,+f.month-1,+f.day,+f.hour,+f.minute,+f.second);const next=t+target-represented;if(next===t)break;t=next;}
   return {date:new Date(t),zone:zone||'UTC',floating:false};
  }catch{return {date:new Date(p[0],p[1]-1,p[2],p[3],p[4],p[5]||0),zone:raw.timeZone||'Unspecified',floating:true};}
 }
 function event(item){
  const d=item.preview?.details||{},allDay=parse(d.isAllDay)===true,start=instant(d.start,allDay),end=instant(d.end,allDay);
  if(!start||!end||end.date<start.date)return null;
  return {id:item.id,item,title:item.preview?.subject||'(Untitled event)',start:start.date,end:end.date,allDay,cancelled:parse(d.isCancelled)===true,recurrence:parse(d.recurrence),zone:start.zone,floating:start.floating,rawStart:parse(d.start),rawEnd:parse(d.end)};
 }
 function bounds(date,mode){
  const first=mode==='week'?day(date):new Date(date.getFullYear(),date.getMonth(),1);
  const start=add(first,-((first.getDay()+6)%7)),days=mode==='week'?7:Math.ceil((((first.getDay()+6)%7)+new Date(date.getFullYear(),date.getMonth()+1,0).getDate())/7)*7;return {start,end:add(start,days)};
 }
 function relativeDay(year,month,pattern){
  const days=(pattern.daysOfWeek||[]).map(x=>dayNames.indexOf(x)).filter(x=>x>=0),candidates=[];
  const last=new Date(year,month+1,0).getDate(),index={first:0,second:1,third:2,fourth:3}[pattern.index||'first'];
  for(const weekday of days){let n;if(pattern.index==='last')n=last-((new Date(year,month,last).getDay()-weekday+7)%7);else n=1+((weekday-new Date(year,month,1).getDay()+7)%7)+(index||0)*7;if(n<=last)candidates.push(n);}
  return candidates.length?Math.min(...candidates):undefined;
 }
 function occurrences(ev,from,to,budget){
  const recurrence=ev.recurrence;
  if(!recurrence?.pattern||!recurrence?.range)return ev.start<to&&ev.end>from?[ev]:[];
  const p=recurrence.pattern,r=recurrence.range,interval=Number(p.interval);if(!Number.isInteger(interval)||interval<1||interval>999)return [];
  const raw=parts(ev.rawStart.dateTime);if(!raw)return [];
  const base=new Date(raw[0],raw[1]-1,raw[2]),rangeEnd=r.type==='endDate'&&r.endDate?new Date(r.endDate+'T23:59:59'):null;
  const duration=ev.end-ev.start,out=[];let count=0,work=0;
  if(rangeEnd&&rangeEnd<from)return out;
  const emit=d=>{
   if(d<base||rangeEnd&&d>rangeEnd)return false;
   count++;if(r.type==='numbered'&&count>r.numberOfOccurrences)return false;
   if(d<new Date(+from-duration-2*86400000)||d>=new Date(+to+2*86400000))return true;
   const iso=`${key(d)}T${String(raw[3]).padStart(2,'0')}:${String(raw[4]).padStart(2,'0')}:${String(raw[5]||0).padStart(2,'0')}`;
   const start=instant({dateTime:iso,timeZone:ev.rawStart.timeZone},ev.allDay);if(!start)return true;
   const rawEnd=parts(ev.rawEnd.dateTime),span=rawEnd?Math.max(1,Math.round((Date.UTC(rawEnd[0],rawEnd[1]-1,rawEnd[2])-Date.UTC(raw[0],raw[1]-1,raw[2]))/86400000)):1;
   const occurrence={...ev,start:start.date,end:ev.allDay?add(start.date,span):new Date(+start.date+duration),projected:true};
   if(occurrence.start<to&&occurrence.end>from)out.push(occurrence);return out.length<500;
  };
  // Daily/weekly stepping stays in the source wall-time calendar across DST.
  // Bounds also cap corrupt recurrence metadata and very old series.
  if(p.type==='daily'||p.type==='weekly'){
   let d=base;const baseUTC=Date.UTC(base.getFullYear(),base.getMonth(),base.getDate());
   while(d<add(to,2)&&work++<50000&&--budget.remaining>0){
    const days=Math.round((Date.UTC(d.getFullYear(),d.getMonth(),d.getDate())-baseUTC)/86400000);
    let match=p.type==='daily'?days%interval===0:false;
    if(p.type==='weekly'){
     const first=dayNames.indexOf(p.firstDayOfWeek||'sunday');const offset=(base.getDay()-first+7)%7;
     const week=Math.floor((days+offset)/7);match=week%interval===0&&(p.daysOfWeek||[]).includes(dayNames[d.getDay()]);
    }
    if(match&&!emit(d))break;
    if(rangeEnd&&d>rangeEnd||r.type==='numbered'&&count>=r.numberOfOccurrences)break;
    d=add(d,p.type==='daily'?interval:1);
   }
  }else if(['absoluteMonthly','relativeMonthly','absoluteYearly','relativeYearly'].includes(p.type)){
   const yearly=p.type.endsWith('Yearly');let m=base.getMonth(),y=base.getFullYear();
   if(yearly)m=Number(p.month)-1;
   while(y<=to.getFullYear()+1&&work++<2400&&--budget.remaining>0){
    const n=p.type.startsWith('relative')?relativeDay(y,m,p):Math.min(Number(p.dayOfMonth),new Date(y,m+1,0).getDate());
    if(n){const d=new Date(y,m,n);if(d>=base&&!emit(d))break;if(rangeEnd&&d>rangeEnd||r.type==='numbered'&&count>=r.numberOfOccurrences)break;}
    if(yearly)y+=interval;else{m+=interval;y+=Math.floor(m/12);m%=12;}
   }
  }
  if(!['daily','weekly','absoluteMonthly','relativeMonthly','absoluteYearly','relativeYearly'].includes(p.type)&&ev.start<to&&ev.end>from)out.push(ev);
  return out;
 }
 function events(items,from,to){
  const out=[],undated=[],budget={remaining:200000};let recurring=false,floating=false,truncated=false,work=0;
  for(const item of items){
   if(++work>5000){truncated=true;break;}
   const ev=event(item);if(!ev){undated.push(item);continue;}
   recurring ||= !!ev.recurrence?.pattern;floating ||=ev.floating;
   for(const occurrence of occurrences(ev,from,to,budget)){if(out.length>=10000){truncated=true;break;}out.push(occurrence);}
   if(budget.remaining<=0)truncated=true;
   if(truncated)break;
  }
  out.sort((a,b)=>a.start-b.start||a.title.localeCompare(b.title));return {events:out,undated,recurring,floating,truncated};
 }
 return {parse,day,add,key,instant,event,bounds,events};
})();
