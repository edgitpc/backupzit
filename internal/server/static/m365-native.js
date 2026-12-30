'use strict';
(() => {
 const profile=document.querySelector('[name="m365_native_profile"]');
 if(!profile)return;
 const form=profile.closest('form');
 const refresh=()=>{
  const native=profile.value.trim()!=='';
  form.querySelectorAll('[data-native-m365-options]').forEach(n=>n.hidden=!native);
  const secret=form.querySelector('[name="m365_secret"]');
  if(secret){secret.disabled=native;secret.closest('label').hidden=native;}
  form.querySelectorAll('[data-m365-pick]').forEach(n=>n.hidden=native);
  for(const name of ['m365_users_mode','m365_sites_mode']){
   const all=form.querySelector(`[name="${name}"][value="all"]`);
   const list=form.querySelector(`[name="${name}"][value="list"]`);
   if(all)all.disabled=native;
   if(native&&list&&!list.checked){list.checked=true;list.dispatchEvent(new Event('change',{bubbles:true}));}
  }
 };
 profile.addEventListener('input',refresh);refresh();
})();
