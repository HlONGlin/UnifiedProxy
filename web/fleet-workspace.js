/* UnifiedProxy fleet workspace. Node policies continue to use the native editors. */
'use strict';
window.UPFleetWorkspace = function ({request, load, selectTarget, hostSettings, t, copyText, root = document.querySelector('#view-fleet'), controlBase = panelBase(), host = false}) {
  const ui = {tab:host?'backup':'nodes', query:'', filter:'all', selected:new Set(), enrollment:new Map(), modelID:'', plansTab:'plans'};
  let fleet, dialog, notice = null;
  const tr = (zh,en) => (window.upGetLang?.() || 'zh-CN').startsWith('zh') ? zh : en;
  function el(tag,text,parent,props={}) {
    const node=document.createElement(tag);
    if(text!==undefined)node.textContent=text;
    for(const [key,value] of Object.entries(props)) {
      if(key.startsWith('aria-')||key==='role')node.setAttribute(key,value);else node[key]=value;
    }
    parent?.append(node);return node;
  }
  function output(data,error=false) {
    notice={data,error};
    const box=root.querySelector('#fleet-feedback');
    if(box){box.hidden=false;box.classList.toggle('fleet-error',error);box.setAttribute('role',error?'alert':'status');box.replaceChildren();
      el('span',typeof data==='string'?data:(error?tr('操作未完成，请查看详情。','The operation failed. See details.'):tr('操作已受理。任务执行情况可在“任务记录”查看。','Request accepted. Check Task history for progress.')),box);
      if(typeof data!=='string'){const detail=details(box,tr('查看返回详情','Response details'));el('pre',JSON.stringify(data,null,2),detail,{className:'fleet-result'});}
      const close=el('button','×',box,{type:'button',className:'fleet-dismiss','aria-label':tr('关闭提示','Dismiss')});close.onclick=()=>{notice=null;box.hidden=true;};
    }
    if(dialog?.open){const problem=dialog.querySelector('.fleet-dialog-feedback');problem.classList.toggle('fleet-error',error);problem.setAttribute('role',error?'alert':'status');problem.textContent=typeof data==='string'?data:JSON.stringify(data);problem.hidden=false;}
  }
  function button(label,parent,fn,primary=false) {
    const b=el('button',label,parent,{type:'button',className:primary?'primary-btn':'outline-btn'});
    b.onclick=async()=>{if(b.disabled)return;b.disabled=true;b.setAttribute('aria-busy','true');try{await fn();}catch(e){output(e.message,true);}finally{b.disabled=false;b.removeAttribute('aria-busy');}};return b;
  }
  function details(parent,title) {const box=el('details',undefined,parent,{className:'fleet-disclosure'});el('summary',title,box);return el('div',undefined,box,{className:'fleet-disclosure-body'});}
  function block(parent,title,hint) {const box=el('section',undefined,parent,{className:'fleet-block'});if(title)el('h3',title,box);if(hint)el('p',hint,box,{className:'fleet-hint'});return box;}
  function field(parent,label,value='',type='text',hint='') {
    const wrap=el('label',undefined,parent,{className:'fleet-field'});el('span',label,wrap);
    const input=el(type==='textarea'?'textarea':'input',undefined,wrap,{value});if(type!=='textarea')input.type=type;
    if(hint)el('small',hint,wrap);return input;
  }
  function codeEditor(parent,label,value) {const input=field(parent,label,JSON.stringify(value,null,2),'textarea');input.spellcheck=false;input.className='fleet-code-editor';return input;}
  function pick(parent,label,options,value) {const wrap=el('label',undefined,parent,{className:'fleet-field'});el('span',label,wrap);const select=el('select',undefined,wrap,{'aria-label':label});select.setAttribute('data-no-swift-picker','');for(const option of options){if(option?.group){const group=el('optgroup',option.group,select,{label:option.group});for(const [key,text] of option.options||[])el('option',text,group,{value:key});}else{const [key,text]=option;el('option',text,select,{value:key});}}if(value!==undefined)select.value=value;return select;}
  function empty(parent,title,hint) {const box=el('div',undefined,parent,{className:'fleet-empty'});el('h3',title,box);el('p',hint,box,{className:'fleet-hint'});return box;}
  function closeDialog() {if(dialog?.open)dialog.close();}
  function modal(title,hint) {
    closeDialog();dialog?.remove();const previous=document.activeElement;
    dialog=el('dialog',undefined,document.body,{className:'fleet-dialog drawer-native','aria-labelledby':'fleet-dialog-title'});
    const head=el('header',undefined,dialog,{className:'fleet-dialog-head'});el('h2',title,head,{id:'fleet-dialog-title'});button(tr('关闭','Close'),head,closeDialog);
    const body=el('div',undefined,dialog,{className:'fleet-dialog-body'});if(hint)el('p',hint,body,{className:'fleet-hint'});
    el('p','',dialog,{className:'fleet-dialog-feedback',hidden:true,role:'status','aria-live':'polite'});
    dialog.addEventListener('click',e=>{if(e.target===dialog){const r=dialog.getBoundingClientRect();if(e.clientX<r.left||e.clientX>r.right||e.clientY<r.top||e.clientY>r.bottom)closeDialog();}});
    dialog.addEventListener('close',()=>{if(!dialog?.open&&previous?.isConnected)previous.focus();});
    dialog.showModal();return body;
  }
  function footer(body) {return el('div',undefined,body,{className:'fleet-dialog-actions'});}
  function validateServer(form,name,address) {
    name.setCustomValidity(name.value.trim()?'':tr('请填写有效名称，不能只有空格。','Enter a name containing more than spaces.'));name.oninput=()=>name.setCustomValidity('');
    return form.reportValidity();
  }
  const tabGroups = {
    fleet: [],
    tasks: [['tasks','hub.launchTask'], ['history','hub.taskHistory']],
    certificates: [],
    subscriptions: [['templates','crumb.subTemplates'], ['plans','hub.aggregatePolicies']],
    host: [['backup','hub.backups'], ['migration','hub.migration']],
  };
  const modules = {nodes:'fleet',advanced:'fleet',tasks:'tasks',history:'tasks',certificates:'certificates',templates:'subscriptions',plans:'subscriptions',subscriptions:'subscriptions',backup:'host',migration:'host'};
  function go(tab) {
    if (!fleet || !modules[tab]) return;
    ui.tab = tab;
    render(fleet);
    document.querySelector('.canvas-body').scrollTop = 0;
  }
  function state(node) {
    if(node.revoked)return 'revoked';if(node.online)return 'online';
    return !node.lastSeen||node.lastSeen.startsWith('0001-')?'pending':'offline';
  }
  function stateText(node) {return ({online:t('online'),offline:t('offline'),pending:tr('待接入','Awaiting connection'),revoked:tr('已吊销','Revoked')})[state(node)];}
  function bytes(value) {let n=Number(value)||0,i=0;while(n>=1024&&i<4){n/=1024;i++;}return `${n.toLocaleString(undefined,{maximumFractionDigits:i?1:0})} ${['B','KB','MB','GB','TB'][i]}`;}
  function traffic(node) {let up=0,down=0,legacy=0;for(const [key,v] of Object.entries(node.status?.traffic||{}))if(!key.includes(':')){up+=v.up||0;down+=v.down||0;legacy+=v.legacyCombined||0;}return {up,down,legacy};}
  function formatTime(value) {const date=new Date(value);return !value||String(value).startsWith('0001-')||!Number.isFinite(+date)?tr('尚未连接','Never connected'):date.toLocaleString(window.upGetLang?.()||'zh-CN');}
  function syncText(node) {const desired=node.desiredRevision||0,applied=node.status?.revision||0;
    if(node.revoked)return tr('接入权限已撤销，节点会清空数据和已下载程序','Access revoked; the node clears its data and downloaded programs');if(node.status?.error)return tr('配置应用失败，请检查任务记录','Apply failed; check task history');
    if(!desired)return tr('尚未发布配置','No configuration published');
    return applied===desired?tr(`配置已同步 · 版本 ${applied}`,`In sync · revision ${applied}`):tr(`等待同步 · ${applied} → ${desired}`,`Awaiting sync · ${applied} → ${desired}`);
  }
  async function manage(node,view='dashboard') {closeDialog();await selectTarget(node.id,view);}
  async function nodeCoreAction(node,action) {
    const label={start:tr('启动 Mihomo','Start Mihomo'),stop:tr('停止 Mihomo','Stop Mihomo'),restart:tr('重启 Mihomo','Restart Mihomo')}[action]||action;
    if(action!=='start'&&!await upConfirm(tr(`将在“${node.name}”上${label}，是否继续？`,`Run ${label} on “${node.name}”?`),{danger:action==='stop'}))return;
    await request('/batch',{nodes:[node.id],action:'task',kind:'core-control',payload:{action}});
    await load();output(tr(`${label}任务已提交，请在任务记录查看结果。`,`${label} task submitted. Check task history for the result.`));
  }
  function steps(parent) {const list=el('ol',undefined,parent,{className:'fleet-steps'});for(const [title,hint] of [
    [tr('创建服务器卡片','Create a server card'),tr('填写名称，公网地址可留空自动识别','Enter a name; leave the public address blank for automatic detection')],
    [tr('在子服务器执行接入命令','Connect the child server'),tr('复制一条命令，自动安装、接入并启动','Copy one command to install, connect and start automatically')],
    [tr('在这里管理代理配置','Manage proxy settings here'),tr('入站、用户、出口和路由统一操作','Configure inbounds, users, outbounds and routing from this panel')]
  ]){const item=el('li',undefined,list);el('strong',title,item);el('span',hint,item);}return list;}
  async function enroll(node) {
    let info=ui.enrollment.get(node.id);
    if(!info||info.until<Date.now()){const result=await request('/tokens',{nodeId:node.id,name:node.name});info={...result,until:Date.now()+result.expiresIn*1000};ui.enrollment.set(node.id,info);}
    showEnrollment(node,info);
  }
  function showEnrollment(node,info) {
    const body=modal(tr(`接入子服务器 · ${node.name}`,`Connect server · ${node.name}`),tr('这张卡片已创建。接下来在子服务器终端完成接入，主机页面会自动更新在线状态。','The card is ready. Complete enrollment in the child server terminal; this page updates automatically.'));
    body.dataset.enrollmentNode=node.id;
    el('p',tr('如果子服务器已绑定其他主机，终端会询问是否覆盖。确认覆盖将永久删除该服务器的节点数据和本地备份；原主机的卡片需在原主机上手动删除。','If the child server is bound to another host, the terminal will ask whether to replace it. Confirming permanently deletes its node data and local backups; remove the old card from the original host separately.'),body,{className:'fleet-callout'});
    const quote=value=>"'"+String(value).replaceAll("'","'\"'\"'")+"'";
    el('p',tr('在 Linux 子服务器以 root 执行。支持 systemd 和 Alpine OpenRC；命令已包含一次性 token，会自动安装节点与缺失的 Mihomo、完成接入并启动服务。','Run as root on the Linux child server. systemd and Alpine OpenRC are supported; the command includes its one-time token and installs the node and missing Mihomo core, enrolls and starts the service.'),body,{className:'fleet-callout'});
    const origin=field(body,tr('主机公网地址','Host public URL'),location.origin,'url',tr('支持 http://IP:端口 或 HTTPS 地址，无需先配置证书。不附加面板路径；反向代理需转发 /fleet/v1/。','Use http://IP:port or an HTTPS origin. No certificate is required for HTTP. Omit the panel path; reverse proxies must forward /fleet/v1/.'));origin.required=true;
    el('p',tr('HTTP 可直接接入，但不加密传输；需要传输加密时使用 HTTPS。','HTTP connects directly without transport encryption; use HTTPS when encryption is needed.'),body,{className:'fleet-hint'});
    el('h3',tr('复制整条命令，粘贴回车即可','Copy the complete command, paste and press Enter'),body);
    const command=el('code','',body,{className:'fleet-command'});
    const version=/^v\d+\.\d+\.\d+([+-][\dA-Za-z.-]+)?$/.test(info.installerVersion||'')?info.installerVersion:'latest';
    const manual=details(body,tr('已安装节点 / Docker：手动接入','Existing node / Docker: manual enrollment'));
    el('p',tr('自动脚本适用于 systemd 和 Alpine OpenRC。Docker 或自定义路径可使用下面的已含 token 命令，按实际路径调整；Docker 接入后重启节点容器。','The automatic installer supports systemd and Alpine OpenRC. For Docker or custom paths, adapt the token-inclusive command below and restart the node container after enrollment.'),manual,{className:'fleet-hint'});
    const manualCommand=el('code','',manual,{className:'fleet-command'});
    const setCommand=()=>{const url=origin.value.trim().replace(/\/+$/,'');const args=' --control '+quote(url)+' --control-key '+quote(info.controlKey)+' --token-stdin';const protocols=/^http:/i.test(url)?'=http,https':'=https';
      command.textContent='( set -e; if command -v apk >/dev/null 2>&1; then apk add --no-cache bash curl ca-certificates >/dev/null; fi; up_install_script="$(mktemp)"; trap \'rm -f "$up_install_script"\' EXIT; curl -fsSL --proto '+quote(protocols)+' --proto-redir '+quote(protocols)+' --connect-timeout 10 --max-time 60 '+quote(url+'/fleet/v1/install.sh')+' -o "$up_install_script"; printf \'%s\' '+quote(info.token)+' | bash "$up_install_script"'+args+' --node-id '+quote(node.id)+' --version '+quote(version)+' )';
      manualCommand.textContent='printf \'%s\' '+quote(info.token)+' | /usr/local/unifiedproxy-node/node agent join --data-dir /usr/local/unifiedproxy-node/data'+args;
    };origin.oninput=setCommand;setCommand();
    const validateOrigin=()=>{const url=new URL(origin.value);if(!['http:','https:'].includes(url.protocol)||url.username||url.password||url.search||url.hash||!['','/'].includes(url.pathname))throw new Error(tr('请填写 HTTP 或 HTTPS 源站地址，不附加面板路径、账号或参数。','Enter the HTTP or HTTPS origin without a panel path, credentials or query.'));if(Date.now()>info.until)throw new Error(tr('令牌已过期，请重新生成接入命令。','The token expired. Generate a new enrollment command.'));};
    const copy=button(tr('复制一键接入命令','Copy one-command setup'),body,async()=>{validateOrigin();await copyText(command.textContent);output(tr('一键接入命令已复制，到子服务器粘贴回车即可。','Setup command copied. Paste it in the child server terminal and press Enter.'));},true);
    body.insertBefore(copy,manual.parentElement);
    const manualCopy=button(tr('复制手动接入命令','Copy manual enrollment'),manual,async()=>{validateOrigin();await copyText(manualCommand.textContent);output(tr('手动接入命令已复制','Manual enrollment command copied'));});
    el('p',tr('命令含 15 分钟内有效的一次性 token，仅限当前卡片使用，请勿分享。无需单独粘贴令牌，也无需手动重启服务。','The command contains a one-time token valid for 15 minutes for this card. Keep it private. No separate token paste or manual service restart is needed.'),body,{className:'fleet-hint'});
    const expiry=el('p',tr(`有效期至 ${new Date(info.until).toLocaleTimeString()}，仅限此节点使用。`,`Expires at ${new Date(info.until).toLocaleTimeString()}; valid for this node only.`),body,{className:'fleet-hint'});
    const timer=setInterval(()=>{if(!dialog?.open||!dialog.contains(expiry)){clearInterval(timer);return;}if(Date.now()>info.until){expiry.textContent=tr('令牌已过期，请关闭窗口后重新生成。','Token expired. Close this window and generate another.');copy.disabled=true;manualCopy.disabled=true;clearInterval(timer);}},1000);
    el('p',tr('接入后通常在 15 秒内更新。子服务器只运行代理服务，日常配置都在此主机完成。','Status usually updates within 15 seconds. Manage day-to-day settings from this host.'),body,{className:'fleet-hint'});
    button(tr('完成，返回服务器列表','Done, return to servers'),footer(body),()=>{closeDialog();go('nodes');},true);
  }
  function addServer() {
    const body=modal(tr('添加子服务器','Add child server'),tr('先创建卡片，再把接入命令复制到子服务器。这里只登记服务器，不会直接连接 SSH。','Create a card, then run its enrollment command on the child server. This registers a server without connecting over SSH.'));
    const form=el('form',undefined,body,{id:'fleet-add-form'});
    const name=field(form,tr('服务器名称','Server name'),'','text',tr('例如：香港 01、东京中转','For example: Hong Kong 01 or Tokyo relay'));name.required=true;name.maxLength=120;name.autofocus=true;
    const address=field(form,tr('子服务器公网地址','Child server public address'),'','text',tr('选填。留空后由子服务器自动识别并通过心跳上报；填写 IP 或域名则优先使用，用于生成分享节点。','Optional. Leave blank to detect and report automatically; an IP or domain entered here overrides detection for shared nodes.'));address.placeholder=tr('留空自动识别','Leave blank to detect automatically');
    const actions=footer(form);button(tr('取消','Cancel'),actions,closeDialog);
    const submit=el('button',tr('创建并获取接入命令','Create and get enrollment command'),actions,{type:'submit',className:'primary-btn'});
    form.onsubmit=async e=>{e.preventDefault();if(!validateServer(form,name,address))return;submit.disabled=true;try{const node=await request('/nodes',{name:name.value.trim(),address:address.value.trim()});closeDialog();ui.tab='nodes';ui.query='';ui.filter='all';await load();await enroll(node);}catch(error){output(error.message,true);}finally{submit.disabled=false;}};
    name.focus();
  }
  function editServer(node) {
    const body=modal(tr('编辑服务器信息','Edit server details'),node.name),form=el('form',undefined,body);
    const name=field(form,t('name'),node.name);name.required=true;
    const address=field(form,tr('子服务器公网地址','Child server public address'),node.configuredAddress??node.address,'text',tr('手动地址优先；清空并保存即可恢复自动识别。','A manual address takes priority. Clear and save to restore automatic detection.'));address.placeholder=node.seenIP||tr('留空自动识别','Leave blank to detect automatically');
    const actions=footer(form);button(tr('取消','Cancel'),actions,closeDialog);
    const save=el('button',tr('保存信息','Save details'),actions,{type:'submit',className:'primary-btn'});
    form.onsubmit=async e=>{e.preventDefault();if(!validateServer(form,name,address))return;save.disabled=true;try{await request('/nodes/'+node.id,{name:name.value.trim(),address:address.value.trim()},'PUT');closeDialog();await load();output(tr('服务器信息已保存','Server details saved'));}catch(e){output(e.message,true);}finally{save.disabled=false;}};
  }
  function render(data) {
    const templates = root.querySelector('#subtpl-root');
    if (templates) document.querySelector('#control-template-store').append(templates);
    fleet=data;root.classList.add('fleet-workspace');root.replaceChildren();
    for(const id of ui.selected)if(!fleet.nodes.some(n=>n.id===id))ui.selected.delete(id);
    const feedback=el('div',undefined,root,{id:'fleet-feedback',className:'fleet-feedback',hidden:true,role:'status'});feedback.setAttribute('aria-live','polite');if(notice)output(notice.data,notice.error);
    const content=el('div',undefined,root,{id:'fleet-content'});
    if (!host) window.UPShell?.fleetView(modules[ui.tab]);
    const renderers = {
      nodes:renderNodes, certificates:renderCertificates, tasks:renderTasks, advanced:renderAdvanced,
      history:container=>renderTasks(container,true),
      plans:renderPlans, subscriptions:renderSubscriptions, maintenance:renderMaintenance,
      migration:container=>renderBackup(container,true), backup:renderBackup,
      templates:container=>{container.append(document.querySelector('#subtpl-root'));window.UPSubTemplates?.load();},
      host:container=>renderHostLink(container,'hub.panelAuth','settings'),
    };
    renderers[ui.tab](content);
  }
  function renderHostLink(content,key,hash) {
    const box=block(content,upT(key));
    el('a',upT('shell.openHost'),box,{className:'outline-btn',href:controlBase+'host/#'+hash});
  }
  function addSubscriptionFrame(body, url) {
    return el('iframe',undefined,body,{
      className:'subscription-preview-frame',title:upT('hub.preview'),referrerPolicy:'no-referrer',allow:'clipboard-write',src:url,
    });
  }
  async function previewSubscription(username) {
    const body = modal(upT('hub.preview'));
    const status = el('p',upT('shell.loading'),body,{className:'fleet-hint',role:'status'});
    try {
      const [tokens, settings] = await Promise.all([request('/subscriptions'), hostSettings()]);
      const entries = Object.entries(tokens || {}).sort(([a],[b]) => a.localeCompare(b));
      if (!entries.length) {status.textContent = upT('msg.noAvailableSubs');return;}
      status.remove();
      const select = pick(body,upT('hub.subUsers'),entries.map(([name,token])=>[token,name]),tokens[username] || entries[0][1]);
      const url = () => subscriptionOrigin(settings) + subscriptionPublicPath(settings, select.value);
      const frame = addSubscriptionFrame(body, url());
      select.onchange = () => {frame.src = url();};
    } catch(error) {status.textContent=error.message;}
  }
  function renderNodes(content) {
    const stats=el('div',undefined,content,{className:'fleet-stats'});
    for(const [key,label] of [['all',tr('子服务器总数','Total servers')],['online',tr('在线','Online')],['pending',tr('待接入','Awaiting connection')],['offline',tr('离线','Offline')]]) {
      const stat = el('div', undefined, stats, {className:'fleet-stat'});
      el('span', label, stat);
      el('strong', String(key==='all'?fleet.nodes.length:fleet.nodes.filter(n=>state(n)===key).length), stat, {id:'fleet-count-'+key});
    }
    const filters = el('div', undefined, content, {className:'hub-tabs fleet-filters', role:'group', 'aria-label':tr('连接状态','Connection status')});
    for (const [key, label] of [['all',upT('inbounds.statusAll')],['online',t('online')],['offline',t('offline')],['pending',tr('待接入','Awaiting connection')],['revoked',tr('已吊销','Revoked')]]) {
      const filter = el('button', label, filters, {type:'button', 'aria-pressed':String(key===ui.filter)});
      filter.classList.toggle('active', key===ui.filter);
      filter.onclick = () => {
        ui.filter = key;
        for (const item of filters.children) {
          item.classList.toggle('active', item===filter);
          item.setAttribute('aria-pressed', String(item===filter));
        }
        renderCards();
      };
    }
    if(!fleet.nodes.length){const box=block(content,tr('接入你的第一台子服务器','Connect your first child server'),tr('按下面三步完成接入，然后就能在这个网页生成节点、设置出口和路由。','Follow these three steps to create proxy nodes and configure outbounds and routing here.'));steps(box);button(tr('添加第一台子服务器','Add your first child server'),box,addServer,true);}
    else{const help=details(content,tr('如何接入和管理子服务器？','How do I connect and manage servers?'));steps(help);}

    const tools=el('div',undefined,content,{className:'fleet-list-tools'});
    const search=field(tools,tr('搜索服务器','Search servers'),ui.query,'search');search.placeholder=tr('名称、地址或节点 ID','Name, address or node ID');search.id='fleet-search';search.oninput=()=>{ui.query=search.value;renderCards();};
    const choose=el('label',undefined,tools,{className:'fleet-check'}),all=el('input',undefined,choose,{type:'checkbox',id:'fleet-select-all'});el('span',tr('选择当前列表','Select visible servers'),choose);all.onchange=()=>{for(const n of filtered()){if(all.checked)ui.selected.add(n.id);else ui.selected.delete(n.id);}renderCards();};
    const batch=el('div',undefined,content,{className:'fleet-selection',id:'fleet-selection',hidden:true});el('span','',batch,{id:'fleet-selection-count'});const batchTasks=button(t('batch'),batch,()=>go('tasks'),true);batchTasks.dataset.fleetBatchTasks='';const deleteSelected=button(tr('删除已吊销项','Delete revoked'),batch,deleteSelectedRevoked);deleteSelected.classList.add('fleet-danger');deleteSelected.dataset.fleetDeleteSelected='';button(tr('清除选择','Clear selection'),batch,()=>{ui.selected.clear();renderCards();});
    el('div',undefined,content,{className:'fleet-cards',id:'fleet-cards'});renderCards();
  }
  function filtered(data=fleet){const q=ui.query.trim().toLowerCase();return (data.nodes||[]).filter(n=>(ui.filter==='all'||state(n)===ui.filter)&&(!q||[n.name,n.address,n.id].some(v=>String(v||'').toLowerCase().includes(q))));}
  function renderCards() {
    const cards=root.querySelector('#fleet-cards');if(!cards)return;cards.replaceChildren();
    const nodes=filtered();for(const node of nodes)renderCard(cards,node);
    if(!nodes.length&&fleet.nodes.length)empty(cards,tr('没有匹配的服务器','No matching servers'),tr('试试其他名称或清除状态筛选。','Try a different search or connection filter.'));
    const selected=(fleet.nodes||[]).filter(n=>ui.selected.has(n.id)),count=selected.length,taskCount=selected.filter(n=>!n.revoked).length,revokedCount=selected.filter(n=>n.revoked).length;root.querySelector('#fleet-selection').hidden=!count;root.querySelector('#fleet-selection-count').textContent=tr('已选择 '+count+' 台（'+taskCount+' 台可批量操作，'+revokedCount+' 台已吊销）',count+' selected ('+taskCount+' available for tasks, '+revokedCount+' revoked)');const taskButton=root.querySelector('[data-fleet-batch-tasks]'),deleteButton=root.querySelector('[data-fleet-delete-selected]');taskButton.textContent=tr('批量操作 ('+taskCount+')','Batch actions ('+taskCount+')');taskButton.disabled=taskCount===0;deleteButton.textContent=tr('删除已吊销项 ('+revokedCount+')','Delete revoked ('+revokedCount+')');deleteButton.disabled=revokedCount===0;const all=root.querySelector('#fleet-select-all');all.checked=nodes.length>0&&nodes.every(n=>ui.selected.has(n.id));all.indeterminate=!all.checked&&nodes.some(n=>ui.selected.has(n.id));
  }
  async function deleteFleetNodes(ids) {
    const targets=(fleet.nodes||[]).filter(n=>ids.includes(n.id)&&n.revoked);if(!targets.length)return;
    const names=targets.map(n=>n.name||n.id),shown=names.slice(0,5).join('、'),more=names.length>5?tr(' 等 '+(names.length-5)+' 台',' and '+(names.length-5)+' more'):'';
    const warning=tr('将永久删除 '+targets.length+' 张已吊销卡片（'+shown+more+'）及主机保存的节点草稿。删除后主机无法再向这些子服务器发送吊销清理指令；尚未收到指令的离线服务器可能仍保留并运行原配置。确定继续？','Permanently delete '+targets.length+' revoked server card(s) ('+shown+more+') and the host’s saved drafts? The host can no longer send these servers the cleanup instruction. An offline server that has not received it may keep running its existing configuration. Continue?');
    if(!await upConfirm(warning,{danger:true}))return;
    if(targets.length===1)await request('/nodes/'+encodeURIComponent(targets[0].id),{},'DELETE');
    else await request('/nodes',{nodes:targets.map(n=>n.id)},'DELETE');
    for(const node of targets)ui.selected.delete(node.id);
    await load();output(tr('已删除 '+targets.length+' 张服务器卡片。','Deleted '+targets.length+' server card(s).'));
  }
  function deleteSelectedRevoked(){return deleteFleetNodes(Array.from(ui.selected));}
  function renderCard(parent,node) {
    const card=el('article',undefined,parent,{className:'fleet-node-card'});card.dataset.nodeCard=node.id;
    const head=el('div',undefined,card,{className:'fleet-node-head'}),name=el('div',undefined,head);
    const title=el('h3',undefined,name,{className:'fleet-node-title'});
    title.textContent=node.name||node.id;
    const badge=el('span',stateText(node),name,{className:'fleet-node-state'});badge.dataset.state=state(node);badge.dataset.nodeState=node.id;
    const label=el('label',undefined,head,{className:'fleet-check'}),check=el('input',undefined,label,{type:'checkbox',className:'fleet-selected',checked:ui.selected.has(node.id),value:node.id,'aria-label':tr('选择 ','Select ')+node.name});check.onchange=()=>{check.checked?ui.selected.add(node.id):ui.selected.delete(node.id);renderCards();root.querySelector(`[data-node-card="${node.id}"] .fleet-selected`)?.focus();};
    el('p',node.address||tr('等待节点心跳自动识别公网地址','Waiting for a heartbeat to detect the public address'),card,{className:'fleet-node-address'});
    el('p',node.addressSource==='manual'?tr('手动指定地址','Manual address'):node.addressSource==='auto'?tr('自动识别地址','Automatically detected address'):tr('公网地址可留空，接入后自动识别','Public address is optional and detected after connection'),card,{className:'fleet-hint'});
    const facts=el('dl',undefined,card,{className:'fleet-node-facts'});
    const row=(label,value,key)=>{el('dt',label,facts);const out=el('dd',value,facts);if(key)out.dataset[key]=node.id;};
    row(tr('代理内核','Proxy core'),state(node)==='pending'?tr('等待接入','Awaiting connection'):t(node.status?.running?'running':'stopped'),'fleetCore');
    row(tr('配置状态','Configuration'),syncText(node),'fleetSync');
    const usage=traffic(node);row(tr('累计流量','Total traffic'),bytes(usage.up+usage.down+usage.legacy),'fleetTraffic');
    row(tr('上传 / 下载','Upload / download'),`${bytes(usage.up)} / ${bytes(usage.down)}`,'fleetDirections');
    row(tr('节点版本','Node version'),node.status?.version||'—','fleetVersion');
    row(tr('最近心跳','Last heartbeat'),formatTime(node.lastSeen),'fleetSeen');
    if(node.needsUpgrade)el('p',tr('节点版本较旧，部分操作需要先升级。','An older node version may need an upgrade for some actions.'),card,{className:'fleet-warning'});
    const actions=el('div',undefined,card,{className:'fleet-card-actions'});
    const main=button(node.revoked?tr('恢复接入权限','Restore access'):state(node)==='pending'?tr('获取接入命令','Get enrollment command'):tr('进入节点工作台','Open node workspace'),actions,async()=>{const current=fleet.nodes.find(n=>n.id===node.id);if(!current)return;if(current.revoked){if(!await upConfirm(tr(`恢复“${current.name}”的接入权限？尚未清空的子服务器可以重新连接。已经清空的子服务器需要重新接入。`,`Restore access for “${current.name}”? A child server that has not cleared itself can reconnect. A server that already wiped its data must be enrolled again.`),{danger:true}))return;await request('/nodes/'+current.id+'/restore',{});await load();output(tr('接入权限已恢复。尚未清空的子服务器可以重新连接。','Access restored. A child server that has not cleared itself can reconnect.'));return;}return state(current)==='pending'?enroll(current):manage(current);},true);
    const more=details(card,tr('更多操作','More actions'));more.parentElement.classList.add('fleet-node-more');
    button(tr('编辑名称与地址','Edit name and address'),more,()=>editServer(node));
    if(!node.revoked){
      button(node.status?.running?tr('停止 Mihomo','Stop Mihomo'):tr('启动 Mihomo','Start Mihomo'),more,()=>nodeCoreAction(node,node.status?.running?'stop':'start'));
      button(tr('重启 Mihomo','Restart Mihomo'),more,()=>nodeCoreAction(node,'restart'));
      button(tr('重新生成接入命令','Generate enrollment command'),more,async()=>{ui.enrollment.delete(node.id);await enroll(node);});
    }
    button(tr('发布当前配置','Publish configuration'),more,async()=>{await request('/nodes/'+node.id+'/publish',{});await load();output(tr('配置已发布，等待子服务器应用。','Configuration published; waiting for the child server to apply it.'));}).disabled=!!node.revoked;
    button(tr('高级配置','Advanced configuration'),more,()=>{ui.modelID=node.id;go('advanced');}).disabled=!!node.revoked;
    const revoke=button(tr('吊销接入权限','Revoke access'),more,async()=>{if(await upConfirm(tr(`吊销“${node.name}”的接入权限？它将停止接收主机配置。子服务器下次连上主机会停止并删除已下载的 Mihomo、Sidecar 和 VPNGate，并清空该节点的配置、证书、流量和接入数据。安装目录以外的程序不会删除。应急接管中的节点不会自动清空。`,`Revoke access for “${node.name}”? It will stop receiving host configuration. The next time the child server connects, it stops and deletes the downloaded Mihomo, Sidecar, and VPNGate programs, then clears that node's configuration, certificates, traffic, and enrollment data. Programs outside the install directory are kept. A node in emergency takeover is not cleared automatically.`),{danger:true})){await request('/nodes/'+node.id+'/revoke',{});ui.selected.delete(node.id);await load();output(tr('接入权限已吊销。子服务器会停止并删除已下载的代理程序，并清空本地数据。','Access revoked. The child server will stop and delete its downloaded proxy programs, then clear its local data.'));}});revoke.classList.add('fleet-danger');revoke.disabled=!!node.revoked;
    if(node.revoked){const remove=button(tr('删除服务器卡片','Delete server card'),more,()=>deleteFleetNodes([node.id]));remove.classList.add('fleet-danger');}
  }
  function renderTasks(content, historyOnly = false) {
    if (historyOnly) {
      const records=block(content,tr('执行记录与审计','Execution history & audit'));
      el('div',undefined,records,{id:'fleet-tasks'});updateTasks();return;
    }
    const box=block(content,t('batch'),tr('先在“子服务器”选择目标，再选择操作。普通巡检不需要填写 JSON。','Select servers in the Servers tab, then choose an action. Routine checks need no JSON.'));
    const selected=(fleet.nodes||[]).filter(n=>ui.selected.has(n.id)&&!n.revoked);
    el('p',selected.length?tr(`目标：${selected.map(n=>n.name).join('、')}`,`Targets: ${selected.map(n=>n.name).join(', ')}`):tr('还没有选择服务器。','No servers selected.'),box,{className:'fleet-callout'});
    button(tr('返回选择服务器','Choose servers'),box,()=>go('nodes'));
    const operationOptions=[{group:tr('日常检查','Routine checks'),options:[['collect-status',t('collect-status')],['test-egress',t('test-egress')]]},{group:tr('节点维护','Node maintenance'),options:[['core-start',tr('启动 Mihomo','Start Mihomo')],['core-stop',tr('停止 Mihomo','Stop Mihomo')],['core-restart',tr('重启 Mihomo','Restart Mihomo')],['kernel-switch',t('kernel-switch')],['geo-update',t('geo-update')],['agent-upgrade',t('agent-upgrade')],['cert-renew',t('cert-renew')]]},{group:tr('配置下发','Configuration'),options:[['defaults',t('defaults')],['inbound',t('inbound')]]},{group:tr('用户管理','User management'),options:[['quota',t('quota')]]}];
    const form=el('form',undefined,box),kind=pick(form,tr('要执行的操作','Operation'),operationOptions);
    const fields=el('div',undefined,form,{className:'fleet-form-grid'});let inputs={};
    const payloadHint=el('p','',form,{className:'fleet-hint'});
    const configure=()=>{fields.replaceChildren();inputs={};payloadHint.textContent='';
      if(kind.value==='test-egress'){inputs.proxy=field(fields,tr('子服务器本地 SOCKS5 代理','SOCKS5 proxy on child server'),'socks5://127.0.0.1:1080','url');inputs.url=field(fields,tr('测试地址（可选）','Test URL (optional)'),'','url');payloadHint.textContent=tr('填写子服务器上实际可用的 SOCKS5 入口地址。','Use an available SOCKS5 listener on the child server.');}
      if(kind.value==='kernel-switch')inputs.version=field(fields,tr('Mihomo 版本','Mihomo version'),'latest');
      if(kind.value==='agent-upgrade'){inputs.url=field(fields,tr('已验证的更新包 HTTPS 地址','Verified update HTTPS URL'),'','url');inputs.sha256=field(fields,'SHA256');}
      if(kind.value==='quota'){inputs.username=field(fields,t('username'));inputs.total=field(fields,tr('总流量（GB，0 为不限）','Total traffic (GB, 0 = unlimited)'),'0','number');inputs.total.min='0';inputs.total.step='any';inputs.expiryTime=field(fields,tr('到期时间（留空为不限）','Expiry (empty = unlimited)'),'','datetime-local');}
      if(kind.value.startsWith('core-'))payloadHint.textContent=tr('控制选中子服务器上的 Mihomo 进程。','Control the Mihomo process on the selected child servers.');
      if(kind.value==='cert-renew')payloadHint.textContent=tr('对该节点的本地托管证书执行续期；日常使用请在“证书管理”中选择证书。','Renew the selected child server local certificate. Use Certificates to choose a specific certificate.');
      if(kind.value==='defaults')payloadHint.textContent=tr('会将主机全局默认的出口、路由和核心基础设置覆盖到选中节点。','Replaces selected nodes’ outbounds, routing and core basics with host global defaults.');
      if(kind.value==='inbound')inputs.inbound=codeEditor(fields,tr('入站对象（高级操作）','Inbound object (advanced)'),{});
    };kind.onchange=configure;configure();
    const advanced=details(form,tr('高级：覆盖任务参数 JSON','Advanced: override task parameters with JSON')),override=field(advanced,tr('完整参数（留空使用上方表单）','Complete parameters (empty uses the form)'),'','textarea');override.spellcheck=false;
    const submit=el('button',t('execute'),form,{type:'submit',className:'primary-btn',disabled:!selected.length});
    kind.dataset.fleetBatchAction='';
    submit.dataset.fleetBatchSubmit='';
    form.onsubmit=async e=>{e.preventDefault();if(!form.reportValidity()||!selected.length)return;submit.disabled=true;
      try{let p={};for(const [key,input] of Object.entries(inputs)){if(key==='inbound')p[key]=JSON.parse(input.value);else if(key==='total')p[key]=Math.round(Number(input.value)*1024**3);else if(key==='expiryTime')p[key]=input.value?new Date(input.value).getTime():0;else if(input.value)p[key]=input.value.trim();}
        if(override.value.trim())p=JSON.parse(override.value);const coreActionName=kind.value.startsWith('core-')?kind.value.slice(5):'';const configAction=['defaults','quota','inbound'].includes(kind.value);const capability=coreActionName?'core-control':kind.value;
        if(!p||typeof p!=='object'||Array.isArray(p))throw new Error(tr('任务参数必须是一个对象。','Task parameters must be an object.'));
        const required={ 'test-egress':['proxy'], 'kernel-switch':['version'], 'agent-upgrade':['url','sha256'], quota:['username'] }[kind.value]||[];
        if(required.some(key=>!String(p[key]??'').trim()))throw new Error(tr('请填写此操作需要的所有参数。','Complete the required parameters for this operation.'));
        if(kind.value==='agent-upgrade'&&(!/^https:\/\//i.test(p.url)||! /^[a-f\d]{64}$/i.test(p.sha256)))throw new Error(tr('更新包必须使用 HTTPS 地址，并提供 64 位 SHA256。','Use an HTTPS update URL and a 64-character SHA256.'));
        const nodes=selected.map(n=>n.id);
        if(configAction){
          await reviewBatch({...p,nodes,action:kind.value},selected,kind.options[kind.selectedIndex].textContent);
          return;
        }
        const unsupported=selected.filter(n=>!n.status?.capabilities?.includes(capability));
        if(unsupported.length)throw new Error(tr('以下节点暂不支持此操作，请先接入或升级：','These nodes need to connect or upgrade first: ')+unsupported.map(n=>n.name).join(', '));
        if(coreActionName)p={action:coreActionName};
        if(!['collect-status','test-egress'].includes(kind.value)&&!await upConfirm(tr(`将在 ${selected.length} 台服务器上执行“${kind.options[kind.selectedIndex]?.textContent||kind.value}”，是否继续？`,`Run “${kind.options[kind.selectedIndex]?.textContent||kind.value}” on ${selected.length} servers?`),{danger:true}))return;
        await request('/batch',{nodes,action:'task',kind:capability,payload:p});
        await load();output(tr('任务已提交。下方会自动更新执行状态。','Tasks submitted. Status updates automatically below.'));
      }catch(e){output(e.message,true);}finally{submit.disabled=false;}
    };
  }
  async function reviewBatch(input, nodes, label) {
    const payload={...input,preview:true,base:''};
    const preview=await request('/batch',payload);
    const body=modal(tr('审阅批量配置','Review configuration batch'));
    const review=body.closest('dialog');
    el('h3',label,body);
    if(input.action==='inbound')el('p',`${input.inbound.name} · ${input.inbound.type} · ${input.inbound.port}`,body);
    if(input.action==='quota'){
      const expiry=input.expiryTime?formatTime(input.expiryTime):'∞';
      el('p',`${input.username} · ${input.total?bytes(input.total):'∞'} · ${expiry}`,body);
    }
    const targets=el('ul',undefined,body,{className:'fleet-batch-targets'});
    for(const target of preview.nodes){
      const name=nodes.find(node=>node.id===target.nodeId)?.name||target.nodeId;
      const status=target.online?t('online'):t('offline');
      const count=input.action==='quota'?tr(` · ${target.affectedClients} 个客户端`,` · ${target.affectedClients} clients`):'';
      el('li',`${name} · ${status}${count}`,targets);
    }
    el('p',tr('节点收到配置后会先校验，再热重载。可在最近任务查看每台节点的结果。','Each node validates the configuration before reloading. See Recent tasks for per-node results.'),body,{className:'fleet-hint'});
    const publish=button(t('publish'),footer(body),async()=>{
      const results=await request('/batch',{...payload,preview:false,base:preview.base});
      review.close();
      output(results,results.some(result=>result.error));
      await load();
    },true);
    publish.dataset.fleetBatchPublish='';
  }
  function updateTasks() {
    const list=root.querySelector('#fleet-tasks');if(!list)return;const opened=new Set(Array.from(list.querySelectorAll('details[open]')).map(d=>d.dataset.taskId));list.replaceChildren();
    const tasks=(fleet.tasks||[]).slice(-30).reverse();if(!tasks.length){empty(list,tr('还没有执行过任务','No tasks yet'),tr('提交巡检或批量操作后，会在这里显示进度。','Submitted checks and batch actions appear here.'));return;}
    const taskNames={'apply-state':tr('应用节点配置','Apply node configuration'),'purge':tr('停止服务并吊销节点','Stop services and revoke node'),'core-control':tr('控制代理内核','Control proxy core'),'traffic-reset':tr('重置流量','Reset traffic'),'vpngate-install':tr('安装 VPNGate 出口','Install VPNGate outbound'),'vpngate-reconnect':tr('重连 VPNGate','Reconnect VPNGate')};
    taskNames['cert-issue']=tr('在子服务器申请证书','Issue certificate on child server');taskNames['cert-renew']=tr('续期子服务器证书','Renew child server certificate');taskNames['cert-bind']=tr('绑定子服务器证书','Bind child server certificate');taskNames['cert-credentials']=tr('加密保存 Cloudflare 凭据','Save encrypted Cloudflare credentials');
    taskNames['outbound-delay']=tr('测试出口延迟','Test outbound delay');
    for(const task of tasks){const box=el('details',undefined,list,{className:'fleet-task'});box.dataset.taskId=task.id;box.open=opened.has(task.id);const head=el('summary',undefined,box);el('strong',taskNames[task.kind]||t(task.kind),head);el('span',(fleet.nodes||[]).find(n=>n.id===task.nodeId)?.name||task.nodeId,head);
      const status=task.result?.status||task.status;el('span',({pending:tr('排队中','Queued'),queued:tr('排队中','Queued'),leased:tr('执行中','Running'),running:tr('执行中','Running'),succeeded:tr('已完成','Completed'),success:tr('已完成','Completed'),done:tr('已完成','Completed'),failed:tr('失败','Failed'),expired:tr('已过期','Expired'),unsupported:tr('节点不支持','Unsupported'),superseded:tr('已被新配置替代','Superseded'),cancelled:tr('已取消','Cancelled')})[status]||status,head,{className:'fleet-task-status'});el('time',formatTime(task.createdAt),head);
      if(task.result?.error)el('p',task.result.error,box,{className:'fleet-error'});el('pre',JSON.stringify(task.result||{status:task.status,attempts:task.attempts},null,2),box,{className:'fleet-result'});
    }
  }
  function planUsage(plan) {
    const up=Number(plan.uploaded)||0,down=Number(plan.downloaded)||0,legacy=Number(plan.legacyCombined)||0,limit=Number(plan.trafficLimit)||0;
    return {up,down,legacy,used:up+down+legacy,limit,remaining:limit>0?Math.max(0,limit-up-down-legacy):0};
  }
  function planState(plan) {
    if(!plan.enabled)return 'disabled';
    if(plan.expired)return 'expired';
    if(plan.suspended)return 'suspended';
    return 'active';
  }
  function planStateText(plan) {
    return ({active:tr('可用','Active'),suspended:tr('已停用','Suspended'),expired:tr('已到期','Expired'),disabled:tr('已关闭','Disabled')})[planState(plan)];
  }
  function gbValue(bytes) {return String((Number(bytes)||0)/1073741824);}
  function localDateValue(millis) {
    if(!millis)return '';
    const date=new Date(Number(millis));
    if(!Number.isFinite(+date))return '';
    const pad=value=>String(value).padStart(2,'0');
    return `${date.getFullYear()}-${pad(date.getMonth()+1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
  }
  function safeImageDataURL(value){
    if(typeof value!=='string'||!value||value.length>350000)return false;
    if(!/^data:image\/(?:png|jpeg|webp);base64,[A-Za-z0-9+/=\r\n]+$/.test(value))return false;
    try{atob(value.slice(value.indexOf(',')+1).replace(/\s+/g,''));return true;}catch{return false;}
  }
  function readImageDataURL(file){
    return new Promise((resolve,reject)=>{
      if(!file||!['image/png','image/jpeg','image/webp'].includes(file.type)){
        reject(new Error(tr('仅支持 PNG、JPEG 或 WebP 图片。','Only PNG, JPEG, or WebP images are supported.')));return;
      }
      const reader=new FileReader();
      reader.onerror=()=>reject(new Error(tr('读取图片失败。','Could not read the image.')));
      reader.onload=()=>{
        const data=String(reader.result||'');
        if(!safeImageDataURL(data)){
          reject(new Error(tr('图片格式无效，或 data URL 超过 350000 字节。','The image is invalid or its data URL exceeds 350000 bytes.')));return;
        }
        resolve(data);
      };
      reader.readAsDataURL(file);
    });
  }
  function imageUploadField(parent,label,value,onChange,hint){
    const wrap=el('div',undefined,parent,{className:'fleet-image-field'});
    const file=field(wrap,label,'','file',hint);
    file.accept='image/png,image/jpeg,image/webp';
    const previewRow=el('div',undefined,wrap,{className:'fleet-image-preview-row'});
    const preview=el('img',undefined,previewRow,{className:'fleet-image-preview',alt:''});
    const remove=el('button',tr('移除图片','Remove image'),previewRow,{type:'button',className:'outline-btn'});
    let current=typeof value==='string'?value:'';
    const paint=()=>{
      const valid=safeImageDataURL(current);
      if(valid&&!preview.isConnected)previewRow.prepend(preview);
      preview.hidden=!valid;remove.hidden=!valid;
      if(valid)preview.src=current;else preview.removeAttribute('src');
    };
    if(!preview.isConnected)previewRow.prepend(preview);
    paint();
    file.onchange=async()=>{
      if(!file.files?.[0])return;
      try{
        current=await readImageDataURL(file.files[0]);
        paint();onChange?.(current);
      }catch(error){
        file.value='';output(error.message,true);
      }
    };
    remove.onclick=()=>{current='';file.value='';paint();onChange?.('');};
    return {get:()=>current,set(next){current=typeof next==='string'?next:'';paint();}};
  }
  function qrPreviewField(parent,input){
    const wrap=el('div',undefined,parent,{className:'fleet-qr-preview'});
    const canvas=el('canvas',undefined,wrap,{width:160,height:160});
    const empty=el('span',tr('输入二维码内容后显示预览','Enter QR content to preview'),wrap,{className:'fleet-hint'});
    const paint=()=>{
      const value=String(input.value||'').trim();
      if(!value||typeof QRious!=='function'||value.length>4096){
        canvas.hidden=true;empty.hidden=false;return;
      }
      canvas.hidden=false;empty.hidden=true;
      const style=getComputedStyle(document.documentElement);
      new QRious({element:canvas,value,size:160,level:'M',background:style.getPropertyValue('--qr-paper').trim()||'#FFFFFF',foreground:style.getPropertyValue('--qr-ink').trim()||'#000000'});
    };
    input.addEventListener('input',paint);paint();
    return {canvas,paint};
  }
  function parseYuanToFen(raw){
    const text=String(raw??'').trim();
    const match=/^(0|[1-9]\d*)(?:\.(\d{1,2}))?$/.exec(text);
    if(!match)return null;
    const yuan=Number(match[1]);
    if(!Number.isSafeInteger(yuan)||yuan>100000)return null;
    const fraction=(match[2]||'').padEnd(2,'0');
    const fen=yuan*100+Number(fraction);
    return Number.isSafeInteger(fen)&&fen>=1&&fen<=10000000?fen:null;
  }
  function formatFenInput(fen){
    const value=Number(fen)||0;
    return `${Math.floor(value/100)}.${String(Math.abs(value%100)).padStart(2,'0')}`;
  }
  function formatFenDisplay(fen){
    const value=Number(fen);
    if(!Number.isSafeInteger(value))return '—';
    const absolute=Math.abs(value);
    return `${value<0?'-':''}¥${Math.floor(absolute/100).toLocaleString('en-US')}.${String(absolute%100).padStart(2,'0')}`;
  }
  function planSpeedText(plan){
    const fallback=Number(plan?.speedLimit)||0;
    const up=Number(plan?.speedLimitUp??fallback)||0;
    const down=Number(plan?.speedLimitDown??fallback)||0;
    if(!up&&!down)return tr('不限','Unlimited');
    const mode=plan?.speedLimitMode==='per-conn'?tr('单连接','per connection'):tr('总限速','total');
    if(up&&down)return `↑${up} / ↓${down} Mbps · ${mode}`;
    return up?`↑${up} Mbps · ${mode}`:`↓${down} Mbps · ${mode}`;
  }
  function boolPickValue(value){return value===true?'true':value===false?'false':'';}
  function pickBool(value){return value==='true'?true:value==='false'?false:undefined;}
  function safeSupportLink(value){
    const text=String(value||'').trim();
    if(!text||text.length>2048||/[\u0000-\u001f\u007f]/.test(text))return false;
    return /^https?:\/\/[^\s]+$/i.test(text)||/^mailto:[^\s]+$/i.test(text)||/^tg:\/\/[^\s]+$/i.test(text);
  }
  function paymentModeText(mode){
    return ({'redroid-webhook':tr('Redroid Webhook','Redroid Webhook'),'manual-only':tr('仅人工核销','Manual approval only'),'disabled':tr('禁用','Disabled')})[mode]||mode||'—';
  }
  function paymentChannelText(channel){
    return channel==='wechat'?tr('微信','WeChat'):tr('支付宝','Alipay');
  }
  function paymentStatusText(status){
    return ({pending:tr('待支付','Pending'),paid:tr('已支付','Paid'),fulfilled:tr('已履约','Fulfilled'),expired:tr('已过期','Expired'),cancelled:tr('已取消','Cancelled'),manual_review:tr('人工核对','Manual review')})[status]||status||'—';
  }
  function paymentActionText(action){
    return ({reset_traffic:tr('刷新本期已用流量','Refresh current usage'),add_traffic:tr('叠加流量包','Add traffic'),extend_expiry:tr('仅延长到期','Extend expiry'),extend_and_reset:tr('续期并刷新流量','Extend and refresh')})[action]||action||'—';
  }
  async function loadPlans() {return request('/plans');}
  function renderPlans(content) {
    const box=block(content,tr('订阅设计','Subscription plans'),tr('组合多台子服务器的节点，共用流量额度、到期时间与全节点限速。客户门户与客服默认继承全局设置，可按方案覆盖。','Combine nodes from child servers under a shared quota, expiry, and universal rate limiting. Customer portals and support inherit global defaults and can be overridden per plan.'));
    const tabs=el('div',undefined,box,{className:'fleet-tabs fleet-plan-tabs',role:'tablist','aria-label':tr('订阅设计视图','Subscription design views')});
    const panel=el('div',undefined,box,{className:'fleet-plan-tab-panel'});
    const entries=[['plans',tr('订阅方案','Plans')],['defaults',tr('默认门户与客服','Portal & support defaults')],['payments',tr('支付刷新流量','Payment refresh')]];
    const buttons=new Map();
    const select=key=>{
      ui.plansTab=key;
      for(const [name,control] of buttons){const active=name===key;control.classList.toggle('active',active);if(active)control.setAttribute('aria-current','true');else control.removeAttribute('aria-current');control.setAttribute('aria-selected',String(active));}
      panel.replaceChildren();
      if(key==='defaults')renderPlanSettings(panel);
      else if(key==='payments')renderPaymentCenter(panel);
      else renderPlanWorkspace(panel);
    };
    for(const [key,label] of entries){
      const control=el('button',label,tabs,{type:'button',role:'tab'});control.dataset.planTab=key;buttons.set(key,control);control.onclick=()=>select(key);
    }
    select(buttons.has(ui.plansTab)?ui.plansTab:'plans');
  }
  function renderPlanWorkspace(panel) {
    const actions=el('div',undefined,panel,{className:'fleet-toolbar'});
    button(tr('新建方案','New plan'),actions,()=>editPlan(),true);
    button(tr('刷新','Refresh'),actions,()=>renderPlanCards());
    el('div',undefined,panel,{id:'fleet-plans',className:'fleet-cards'});
    renderPlanCards().catch(error=>output(error.message,true));
    renderSubscriptions(panel);
  }
  async function renderPlanCards(view) {
    const list=root.querySelector('#fleet-plans');if(!list)return;
    view ||= await loadPlans();
    if(!list.isConnected)return;
    list.replaceChildren();
    const plans=view.plans||[];
    if(!plans.length){empty(list,tr('还没有订阅方案','No subscription plans yet'),tr('选择多台子服务器上的节点，生成一条带剩余流量的订阅。','Select nodes from several child servers to create one subscription with remaining traffic.'));return;}
    for(const plan of plans){
      const card=el('article',undefined,list,{className:'fleet-node-card'});
      const head=el('div',undefined,card,{className:'fleet-node-head'}),title=el('div',undefined,head,{className:'fleet-plan-title'});
      el('h3',plan.name,title,{className:'fleet-node-title'});
      const badge=el('span',planStateText(plan),title,{className:'fleet-node-state'});badge.dataset.state=planState(plan)==='active'?'online':planState(plan)==='expired'?'pending':'revoked';
      if(plan.customerName)el('p',plan.customerName,title,{className:'fleet-plan-customer'});
      if(Number(plan.unreadMessages)>0)el('span',tr(`${plan.unreadMessages} 条未读留言`,`${plan.unreadMessages} unread message(s)`),head,{className:'fleet-plan-unread'});
      if(Array.isArray(plan.tags)&&plan.tags.length){
        const tags=el('div',undefined,card,{className:'fleet-tag-list'});
        for(const tag of plan.tags)el('span',tag,tags,{className:'fleet-tag'});
      }
      if(plan.customerNote){
        const note=el('p',undefined,card,{className:'fleet-plan-note'});
        note.textContent=tr('内部备注：','Internal note: ')+plan.customerNote;
      }
      const usage=planUsage(plan),facts=el('dl',undefined,card,{className:'fleet-node-facts'});
      const row=(label,value)=>{el('dt',label,facts);el('dd',value,facts);};
      if(plan.slug)row(tr('短别名','Custom slug'),`${subscriptionPortalPrefix(plan)}${plan.slug}`);
      row(tr('节点','Nodes'),String((plan.members||[]).length));
      row(tr('已用 / 总量','Used / total'),`${bytes(usage.used)} / ${usage.limit?bytes(usage.limit):tr('不限','Unlimited')}`);
      row(tr('剩余流量','Remaining'),usage.limit?bytes(usage.remaining):tr('不限','Unlimited'));
      row(tr('限速规格','Rate limit'),planSpeedText(plan));
      row(tr('到期','Expiry'),plan.expiryTime?formatTime(plan.expiryTime):tr('不限','Unlimited'));
      row(tr('重置周期','Reset period'),({never:tr('不重置','Never'),hourly:tr('每小时','Hourly'),daily:tr('每天','Daily'),weekly:tr('每周','Weekly'),monthly:tr('每月','Monthly')})[plan.resetPeriod]||plan.resetPeriod||tr('不重置','Never'));
      row(tr('下次自动重置','Next automatic reset'),plan.nextResetAt?formatTime(plan.nextResetAt):'—');
      row(tr('拉取次数 / 最近拉取','Pull count / last pull'),plan.lastPullAt?`${plan.pullCount||0} · ${formatTime(plan.lastPullAt)}`:String(plan.pullCount||0));
      if(plan.pendingNodes)row(tr('等待同步','Awaiting sync'),String(plan.pendingNodes));
      const urls=el('div',undefined,card,{className:'fleet-plan-links'});
      const portalUrl=plan.portalURL||plan.pageURL||'',portalClashUrl=plan.portalClashURL||plan.clashURL||'';
      const page=field(urls,tr('客户门户','Customer portal'),portalUrl);page.readOnly=true;
      const clash=field(urls,tr('客户门户 Clash','Portal Clash'),portalClashUrl);clash.readOnly=true;
      const buttons=el('div',undefined,card,{className:'fleet-card-actions fleet-plan-actions'});
      button(tr('复制门户','Copy portal'),buttons,async()=>{await copyText(portalUrl);output(tr('客户门户链接已复制','Customer portal link copied'));});
      button(tr('复制 Clash','Copy Clash'),buttons,async()=>{await copyText(portalClashUrl);output(tr('Clash 订阅已复制','Clash subscription copied'));});
      button(upT('hub.preview'),buttons,()=>addSubscriptionFrame(modal(upT('hub.preview')),portalUrl));
      button(tr('编辑','Edit'),buttons,()=>editPlan(plan,view.nodes||[]));
      button(tr('轮换链接','Rotate link'),buttons,async()=>{
        if(!await upConfirm(tr(`轮换“${plan.name}”的客户链接？旧 Token 链接会立即失效，自定义短别名仍可使用。`,`Rotate the customer link for “${plan.name}”? The old token link stops working immediately; a custom slug remains available.`),{danger:true}))return;
        await request('/plans/'+encodeURIComponent(plan.id)+'/rotate-token',{},'POST');
        await renderPlanCards();output(tr('客户订阅 Token 已轮换','Customer subscription token rotated'));
      });
      button(tr('审计与留言','Audit & messages'),buttons,()=>openPlanAudit(plan,()=>renderPlanCards()));
      const reset=button(tr('重置流量','Reset traffic'),buttons,async()=>{if(!await upConfirm(tr(`重置“${plan.name}”的本期流量？`,`Reset the current usage of “${plan.name}”?`),{danger:true}))return;await request('/plans/'+encodeURIComponent(plan.id)+'/reset',{});await renderPlanCards();output(tr('本期流量已重置','Current usage reset'));});
      const remove=button(tr('删除','Delete'),buttons,async()=>{if(!await upConfirm(tr(`删除“${plan.name}”？订阅会立即失效，子服务器上的原节点会恢复。`,`Delete “${plan.name}”? The subscription stops immediately and the original nodes are restored.`),{danger:true}))return;await request('/plans/'+encodeURIComponent(plan.id),{},'DELETE');await renderPlanCards();output(tr('订阅方案已删除','Subscription plan deleted'));});
      remove.classList.add('fleet-danger');reset.classList.add('fleet-danger');
    }
  }
  function subscriptionPortalPrefix(plan){
    const value=String(plan?.portalURL||'');
    const match=/^https?:\/\/[^/]+(\/.*\/)[^/]+$/.exec(value);
    return match?match[1]:'/p/';
  }
  async function editPlan(plan,knownNodes) {
    let catalog=knownNodes||(await loadPlans()).nodes||[];
    const body=modal(plan?tr('编辑订阅方案','Edit subscription plan'):tr('新建订阅方案','New subscription plan'));
    const form=el('form',undefined,body),name=field(form,tr('方案名称','Plan name'),plan?.name||'');name.required=true;name.maxLength=80;
    name.oninput=()=>name.setCustomValidity('');
    const basic=el('div',undefined,form,{className:'fleet-form-grid'});
    const customerName=field(basic,tr('客户昵称','Customer name'),plan?.customerName||'','text',tr('显示在客户门户标题下方，最多 80 个字符。','Shown under the portal title, up to 80 characters.'));customerName.maxLength=80;
    const slug=field(basic,tr('自定义短别名（可选）','Custom slug (optional)'),plan?.slug||'','text',tr('例如 alice-01，客户可通过 /p/alice-01 访问；仅小写字母、数字和连字符。','For example alice-01 gives /p/alice-01. Lowercase letters, digits, and hyphens only.'));slug.maxLength=32;slug.pattern='[a-z0-9][a-z0-9-]{1,31}';
    const tags=field(basic,tr('标签（逗号分隔）','Tags (comma separated)'),(plan?.tags||[]).join(', '),'text',tr('最多 10 个标签，每个不超过 24 个字符。','Up to 10 tags, each up to 24 characters.'));
    const customerNote=field(form,tr('内部备注（仅管理员可见）','Internal note (admin only)'),plan?.customerNote||'','textarea',tr('绝不显示在公开客户门户中。','Never shown in the public customer portal.'));customerNote.maxLength=500;

    el('h3',tr('配额与全节点通用限速','Quota and universal rate limiting'),form);
    el('p',tr('所有受管理的单用户协议节点（VLESS、VMess、Trojan、Shadowsocks、Mieru、TUIC、Hysteria2 等）均支持限速。Hysteria2 使用原生控制，其余协议由子节点内置用户态中继限速。','All managed single-user listeners (VLESS, VMess, Trojan, Shadowsocks, Mieru, TUIC, Hysteria2, and more) support rate limits. Hysteria2 uses native control; other protocols use the child node’s built-in userspace relay.'),form,{className:'fleet-callout'});
    const grid=el('div',undefined,form,{className:'fleet-form-grid'});
    const traffic=field(grid,tr('总流量（GB，0 为不限）','Total traffic (GB, 0 = unlimited)'),gbValue(plan?.trafficLimit),'number');traffic.min='0';traffic.step='any';
    const expiry=field(grid,tr('到期时间（留空为不限）','Expiry (empty = unlimited)'),localDateValue(plan?.expiryTime),'datetime-local');
    const speedUp=field(grid,tr('上行限速（Mbps，0 为不限）','Upload limit (Mbps, 0 = unlimited)'),String(plan?.speedLimitUp??plan?.speedLimit??0),'number',tr('作用于客户端到代理节点的上行流量。','Applies to traffic from the client to the proxy node.'));speedUp.min='0';speedUp.max='100000';speedUp.step='1';
    const speedDown=field(grid,tr('下行限速（Mbps，0 为不限）','Download limit (Mbps, 0 = unlimited)'),String(plan?.speedLimitDown??plan?.speedLimit??0),'number',tr('作用于代理节点到客户端的下行流量。','Applies to traffic from the proxy node to the client.'));speedDown.min='0';speedDown.max='100000';speedDown.step='1';
    const speedMode=pick(grid,tr('限速模式','Rate limit mode'),[['total',tr('总限速（入站共享）','Total (shared by listener)')],['per-conn',tr('单连接限速','Per connection')]],plan?.speedLimitMode||'total');
    const reset=pick(grid,tr('流量重置','Traffic reset'),[['never',tr('不重置','Never')],['hourly',tr('每小时','Hourly')],['daily',tr('每天','Daily')],['weekly',tr('每周','Weekly')],['monthly',tr('每月','Monthly')]],plan?.resetPeriod||'never');
    const enabledWrap=el('label',undefined,form,{className:'fleet-check'}),enabled=el('input',undefined,enabledWrap,{type:'checkbox',checked:plan?!!plan.enabled:true});el('span',tr('启用方案','Enable plan'),enabledWrap);

    el('h3',tr('一址一客专属客服覆盖','Per-plan support override'),form);
    const supportOverride=plan?.supportOverride||null;
    const supportMode=pick(form,tr('客服模式','Support mode'),[['inherit',tr('继承全局默认','Inherit global default')],['custom',tr('本方案独立客服','Custom support for this plan')],['disabled',tr('关闭客服','Disable support')]],supportOverride?.mode||'inherit');
    const supportFields=el('div',undefined,form,{className:'fleet-form-section'});
    const supportGrid=el('div',undefined,supportFields,{className:'fleet-form-grid'});
    const supportTitle=field(supportGrid,tr('客服标题','Support title'),supportOverride?.title||'','text',tr('留空时使用“专属客服”。','Defaults to “Dedicated support” when blank.'));supportTitle.maxLength=160;
    const supportLink=field(supportGrid,tr('联系外链','Contact link'),supportOverride?.linkURL||'','text',tr('仅允许 http://、https://、mailto: 或 tg://。','Only http://, https://, mailto:, or tg:// are allowed.'));supportLink.maxLength=2048;
    const supportHours=field(supportGrid,tr('服务时间','Service hours'),supportOverride?.hours||'','text',tr('例如 09:00-21:00。','For example 09:00-21:00.'));supportHours.maxLength=200;
    const supportQRText=field(supportGrid,tr('客服二维码文本/链接','Support QR text/link'),supportOverride?.qrText||'','text',tr('前端会用 QRious 渲染为客服二维码。','Rendered as a support QR code by QRious.'));supportQRText.maxLength=4096;
    const supportContact=field(supportFields,tr('联系说明','Contact text'),supportOverride?.contactText||'','textarea');supportContact.maxLength=4000;
    const supportImage=imageUploadField(supportFields,tr('客服二维码图片（可选）','Support QR image (optional)'),supportOverride?.qrImageDataURL||'',null,tr('仅支持 PNG、JPEG、WebP，data URL 不超过 350000 字节。','PNG, JPEG, or WebP only; data URL up to 350000 bytes.'));
    const supportAllowWrap=el('label',undefined,supportFields,{className:'fleet-check'}),supportAllow=el('input',undefined,supportAllowWrap,{type:'checkbox',checked:!!supportOverride?.allowMessages});el('span',tr('允许客户在门户页内留言','Allow in-page customer messages'),supportAllowWrap);
    const syncSupport=()=>{supportFields.hidden=supportMode.value!=='custom';};supportMode.onchange=syncSupport;syncSupport();

    el('h3',tr('独立门户页面覆盖','Per-plan portal override'),form);
    el('p',tr('留空或选择“跟随默认”的项不会写入方案覆盖，继续使用全局默认。','Blank fields and “Follow default” toggles are not written as plan overrides and continue to inherit global defaults.'),form,{className:'fleet-hint'});
    const portalOverride=plan?.portalOverride||null;
    const portalGrid=el('div',undefined,form,{className:'fleet-form-grid'});
    const pageTitle=field(portalGrid,tr('页面标题','Page title'),portalOverride?.pageTitle||'','text',tr('留空时使用客户昵称或方案名称。','Defaults to the customer name or plan name.'));pageTitle.maxLength=200;
    const announcement=field(portalGrid,tr('门户公告','Portal announcement'),portalOverride?.announcement||'','textarea');announcement.maxLength=8000;
    const customFooter=field(portalGrid,tr('自定义页脚','Custom footer'),portalOverride?.customFooter||'','textarea');customFooter.maxLength=4000;
    const toggleOptions=[['',tr('跟随默认','Follow default')],['true',tr('显示','Show')],['false',tr('隐藏','Hide')]];
    const toggles=el('div',undefined,form,{className:'fleet-form-grid fleet-portal-toggles'});
    const showNodes=pick(toggles,tr('节点列表','Node list'),toggleOptions,boolPickValue(portalOverride?.showNodes));
    const showUsageChart=pick(toggles,tr('每日用量趋势图','Daily usage chart'),toggleOptions,boolPickValue(portalOverride?.showUsageChart));
    const showSpeedLimit=pick(toggles,tr('限速规格','Rate limit spec'),toggleOptions,boolPickValue(portalOverride?.showSpeedLimit));
    const showResetCountdown=pick(toggles,tr('重置倒计时','Reset countdown'),toggleOptions,boolPickValue(portalOverride?.showResetCountdown));
    const showPayment=pick(toggles,tr('支付刷新入口','Payment refresh entry'),toggleOptions,boolPickValue(portalOverride?.showPayment));
    const showClientGuides=pick(toggles,tr('客户端导入指引','Client setup guide'),toggleOptions,boolPickValue(portalOverride?.showClientGuides));

    el('h3',tr('选择节点','Select nodes'),form);
    const search=field(form,tr('搜索节点','Search nodes'),'','search');search.placeholder=tr('服务器、入站或用户名','Server, inbound, or username');
    const selected=new Set((plan?.members||[]).map(member=>[member.nodeId,member.inboundId,member.clientId].join('\u001f')));
    const choices=el('div',undefined,form,{className:'fleet-plan-choices'});
    let catalogByKey=new Map(catalog.map(node=>[[node.nodeId,node.inboundId,node.clientId].join('\u001f'),node]));
    for(const key of [...selected]){if(!catalogByKey.has(key))selected.delete(key);}
    const paint=()=>{
      const query=search.value.trim().toLowerCase();
      const rows=document.createDocumentFragment();
      for(const [key,node] of catalogByKey){
        if(query&&![node.nodeName,node.inboundName,node.username,node.address,node.type].some(value=>String(value||'').toLowerCase().includes(query)))continue;
        const taken=node.planId&&node.planId!==plan?.id;
        const row=el('div',undefined,rows,{className:'fleet-plan-choice'});
        const main=el('label',undefined,row,{className:'fleet-plan-choice-main'});
        const check=el('input',undefined,main,{type:'checkbox',checked:selected.has(key),disabled:!!taken});
        check.onchange=()=>check.checked?selected.add(key):selected.delete(key);
        const text=el('span',undefined,main);
        el('strong',`${node.nodeName} · ${node.inboundName}`,text);
        const detail=taken?tr('已在其他方案中','Used by another plan'):`${node.address}:${node.port}`;
        el('small',`${node.username} · ${node.type} · ${detail}`,text);
        el('span',node.supportsSpeedLimit?tr('单用户 · 支持全协议限速','Single user · universal rate limit'):tr('多用户共享 · 需隔离后限速','Shared listener · isolate before rate limiting'),text,{className:node.supportsSpeedLimit?'fleet-plan-capability':'fleet-plan-capability fleet-plan-capability-warn'});
        if(!node.supportsSpeedLimit){
          const isolate=button(tr('隔离为独立限速端口','Isolate as dedicated rate-limit port'),row,async()=>{
            const isolated=await request('/plans/isolate-member',{nodeId:node.nodeId,inboundId:node.inboundId,clientId:node.clientId});
            const fresh=await loadPlans();catalog=fresh.nodes||[];
            catalogByKey=new Map(catalog.map(item=>[[item.nodeId,item.inboundId,item.clientId].join('\u001f'),item]));
            selected.delete(key);
            const nextKey=[isolated.nodeId,isolated.inboundId,isolated.clientId].join('\u001f');
            if(catalogByKey.has(nextKey))selected.add(nextKey);
            paint();
            output(tr('已克隆为单用户独立端口，并自动选中新节点。','Cloned into a dedicated single-user port and selected.'));
          });
          isolate.classList.add('fleet-plan-isolate');isolate.disabled=!!taken;
        }
      }
      if(!rows.childElementCount)empty(rows,tr('没有匹配的节点','No matching nodes'));
      choices.replaceChildren(rows);
    };
    search.oninput=paint;
    paint();
    const footerActions=footer(form);button(tr('取消','Cancel'),footerActions,closeDialog);
    const save=el('button',tr('保存并发布','Save and publish'),footerActions,{type:'submit',className:'primary-btn'});
    form.onsubmit=async event=>{
      event.preventDefault();
      if(!name.value.trim()){name.setCustomValidity(tr('请填写方案名称','Enter a plan name'));form.reportValidity();return;}
      if(!selected.size){output(tr('至少选择一个节点','Select at least one node'),true);return;}
      const upValue=Number(speedUp.value||0),downValue=Number(speedDown.value||0);
      if(!Number.isInteger(upValue)||!Number.isInteger(downValue)||upValue<0||downValue<0||upValue>100000||downValue>100000){
        output(tr('上下行限速必须为 0 至 100000 的整数 Mbps。','Upload and download limits must be integers from 0 to 100000 Mbps.'),true);return;
      }
      if((upValue>0||downValue>0)&&[...selected].some(key=>!catalogByKey.get(key)?.supportsSpeedLimit)){
        output(tr('多用户共享入站请先使用一键独立端口隔离后再限速。','Shared multi-user listeners must be isolated to a dedicated port before rate limiting.'),true);return;
      }
      const trafficLimit=Math.round(Number(traffic.value)*1073741824);
      if(!Number.isSafeInteger(trafficLimit)){output(tr('流量额度过大','Traffic quota is too large'),true);return;}
      const tagList=[...new Set(tags.value.split(/[,，]/).map(value=>value.trim()).filter(Boolean))];
      if(tagList.length>10||tagList.some(tag=>[...tag].length>24)){output(tr('标签最多 10 个，且每个不超过 24 个字符。','Use up to 10 tags, each no longer than 24 characters.'),true);return;}
      const slugValue=slug.value.trim();
      if(slugValue&&!/^[a-z0-9][a-z0-9-]{1,31}$/.test(slugValue)){output(tr('短别名须为 2 至 32 位小写字母、数字或连字符。','The slug must be 2 to 32 lowercase letters, digits, or hyphens.'),true);return;}
      if(supportMode.value==='custom'&&supportLink.value.trim()&&!safeSupportLink(supportLink.value)){output(tr('客服外链仅支持 http://、https://、mailto: 或 tg://。','Support links allow only http://, https://, mailto:, or tg://.'),true);return;}
      const members=[...selected].map(key=>{const {nodeId,inboundId,clientId}=catalogByKey.get(key);return {nodeId,inboundId,clientId};});
      const payload={
        name:name.value.trim(),enabled:enabled.checked,trafficLimit,
        expiryTime:expiry.value?new Date(expiry.value).getTime():0,
        speedLimit:Math.max(upValue,downValue),speedLimitUp:upValue,speedLimitDown:downValue,speedLimitMode:speedMode.value,
        resetPeriod:reset.value,members,customerName:customerName.value.trim(),customerNote:customerNote.value.trim(),tags:tagList,slug:slugValue,
      };
      if(supportMode.value==='disabled')payload.support={mode:'disabled'};
      else if(supportMode.value==='custom')payload.support={mode:'custom',title:supportTitle.value.trim(),contactText:supportContact.value.trim(),linkURL:supportLink.value.trim(),qrText:supportQRText.value.trim(),qrImageDataURL:supportImage.get(),hours:supportHours.value.trim(),allowMessages:supportAllow.checked};
      const portalPayload={};
      if(pageTitle.value.trim())portalPayload.pageTitle=pageTitle.value.trim();
      if(announcement.value.trim())portalPayload.announcement=announcement.value.trim();
      if(customFooter.value.trim())portalPayload.customFooter=customFooter.value.trim();
      for(const [key,control] of [['showNodes',showNodes],['showUsageChart',showUsageChart],['showSpeedLimit',showSpeedLimit],['showResetCountdown',showResetCountdown],['showPayment',showPayment],['showClientGuides',showClientGuides]]){
        const value=pickBool(control.value);if(value!==undefined)portalPayload[key]=value;
      }
      if(Object.keys(portalPayload).length)payload.portal=portalPayload;
      save.disabled=true;
      try{
        await request('/plans'+(plan?'/'+encodeURIComponent(plan.id):''),payload,plan?'PUT':'POST');
        closeDialog();
        await renderPlanCards();
        output(tr('订阅方案已保存','Subscription plan saved'));
      }catch(error){output(error.message,true);}
      finally{save.disabled=false;}
    };
    name.focus();
  }
  function openPlanAudit(plan,onChanged){
    const body=modal(tr(`审计与留言 · ${plan.name}`,`Audit & messages · ${plan.name}`));
    const host=el('div',undefined,body,{className:'fleet-plan-audit'});
    const paint=data=>{
      if(!host.isConnected)return;
      host.replaceChildren();
      const toolbar=el('div',undefined,host,{className:'fleet-toolbar fleet-audit-toolbar'});
      button(tr('刷新审计','Refresh audit'),toolbar,()=>loadAudit());
      const audit=data?.pullAudit||{};
      const pullPanel=el('section',undefined,host,{className:'fleet-audit-section'});
      el('h3',tr('拉取审计','Pull audit'),pullPanel);
      const facts=el('dl',undefined,pullPanel,{className:'fleet-node-facts'});
      const fact=(label,value)=>{el('dt',label,facts);el('dd',value,facts);};
      fact(tr('拉取次数','Pull count'),String(audit.pullCount||0));
      fact(tr('最近拉取','Last pull'),audit.lastPullAt?formatTime(audit.lastPullAt):'—');
      fact(tr('最近 IP','Last IP'),audit.lastIP||'—');
      fact(tr('最近 UA','Last UA'),audit.lastUA||'—');
      const events=Array.isArray(audit.recent)?audit.recent.slice().reverse():[];
      if(events.length){
        const eventList=el('div',undefined,pullPanel,{className:'fleet-audit-events'});
        for(const event of events){
          const row=el('div',undefined,eventList,{className:'fleet-audit-event'});
          el('strong',formatTime(event.at),row);
          el('code',event.path||'page',row);
          el('span',`${event.ip||'—'} · ${event.ua||'—'}`,row,{className:'fleet-audit-meta'});
        }
      }else el('p',tr('暂无拉取记录。','No pull records yet.'),pullPanel,{className:'fleet-hint'});

      const messages=Array.isArray(data?.messages)?data.messages:[];
      const messagePanel=el('section',undefined,host,{className:'fleet-audit-section'});
      const messageHead=el('div',undefined,messagePanel,{className:'fleet-audit-section-head'});
      el('h3',tr('客户留言','Customer messages'),messageHead);
      if(Number(data?.unreadMessages)>0)el('span',tr(`${data.unreadMessages} 条未读`,`${data.unreadMessages} unread`),messageHead,{className:'fleet-plan-unread'});
      const thread=el('div',undefined,messagePanel,{className:'fleet-message-thread'});
      if(!messages.length)el('p',tr('暂无客户留言。','No customer messages yet.'),thread,{className:'fleet-hint'});
      for(const message of messages){
        const sender=message.sender==='admin'?'admin':'customer';
        const bubble=el('article',undefined,thread,{className:`fleet-message-bubble ${sender}`});
        const meta=el('div',undefined,bubble,{className:'fleet-message-meta'});
        el('strong',sender==='admin'?tr('管理员','Admin'):tr('客户','Customer'),meta);
        el('time',formatTime(message.createdAt),meta);
        el('p',message.content,bubble,{className:'fleet-message-content'});
      }
      const reply=el('form',undefined,messagePanel,{className:'fleet-reply-form'});
      const input=field(reply,tr('回复客户留言','Reply to customer'),'','textarea');input.maxLength=500;input.rows=3;
      const replyActions=el('div',undefined,reply,{className:'fleet-toolbar'});
      const submit=el('button',tr('发送回复','Send reply'),replyActions,{type:'submit',className:'primary-btn'});
      if(Array.isArray(messages)&&messages.length){
        const clear=button(tr('清空留言','Clear messages'),replyActions,async()=>{
          if(!await upConfirm(tr(`清空“${plan.name}”的全部留言？`,`Clear all messages for “${plan.name}”?`),{danger:true}))return;
          await request('/plans/'+encodeURIComponent(plan.id)+'/messages/clear',{},'POST');
          await loadAudit();if(onChanged)Promise.resolve(onChanged()).catch(()=>{});
          output(tr('客户留言已清空','Customer messages cleared'));
        });
        clear.classList.add('fleet-danger');
      }
      reply.onsubmit=async event=>{
        event.preventDefault();
        const content=input.value.trim();
        if(!content){output(tr('请填写回复内容。','Enter a reply first.'),true);return;}
        submit.disabled=true;
        try{
          await request('/plans/'+encodeURIComponent(plan.id)+'/reply',{content},'POST');
          input.value='';
          await loadAudit();if(onChanged)Promise.resolve(onChanged()).catch(()=>{});
          output(tr('回复已发送','Reply sent'));
        }catch(error){output(error.message,true);}
        finally{submit.disabled=false;}
      };
    };
    async function loadAudit(){
      const data=await request('/plans/'+encodeURIComponent(plan.id)+'/audit');
      paint(data);
    }
    loadAudit().catch(error=>output(error.message,true));
  }
  async function renderPlanSettings(panel){
    const box=block(panel,tr('默认门户与客服','Default portal and support'),tr('这里的配置作为所有订阅方案的默认值。单个方案可以继承、覆盖或关闭客服，不会在未修改时把默认值写死进方案。','These values are defaults for every subscription plan. Individual plans can inherit, override, or disable support without copying defaults into the plan.'));
    const loading=el('p',tr('正在读取默认设置…','Loading defaults…'),box,{className:'fleet-hint'});
    let defaults;
    try{defaults=await request('/plans/settings');}
    catch(error){loading.remove();empty(box,tr('默认设置不可用','Defaults unavailable'),error.message);output(error.message,true);return;}
    if(!box.isConnected)return;
    loading.remove();
    const form=el('form',undefined,box,{className:'fleet-plan-settings-form'});
    const errorBox=el('p','',form,{className:'fleet-error',hidden:true,role:'alert'});
    const fail=message=>{errorBox.hidden=!message;errorBox.textContent=message||'';};
    const prefix=pick(form,tr('默认门户路径前缀','Default portal path prefix'),[['/p/','/p/'],['/api/subscription-plans/','/api/subscription-plans/']],defaults.portalPrefix||'/p/');
    el('h3',tr('全局默认客服','Global default support'),form);
    const supportMode=pick(form,tr('默认客服状态','Default support mode'),[['custom',tr('启用默认客服','Enable default support')],['disabled',tr('关闭默认客服','Disable default support')]],defaults.support?.mode==='disabled'?'disabled':'custom');
    const supportFields=el('div',undefined,form,{className:'fleet-form-section'});
    const supportGrid=el('div',undefined,supportFields,{className:'fleet-form-grid'});
    const supportTitle=field(supportGrid,tr('默认客服标题','Default support title'),defaults.support?.title||'','text');supportTitle.maxLength=160;
    const supportLink=field(supportGrid,tr('默认联系外链','Default contact link'),defaults.support?.linkURL||'','text',tr('仅允许 http://、https://、mailto: 或 tg://。','Only http://, https://, mailto:, or tg:// are allowed.'));supportLink.maxLength=2048;
    const supportHours=field(supportGrid,tr('默认服务时间','Default service hours'),defaults.support?.hours||'','text');supportHours.maxLength=200;
    const supportQR=field(supportGrid,tr('默认客服二维码文本/链接','Default support QR text/link'),defaults.support?.qrText||'','text');supportQR.maxLength=4096;
    const supportContact=field(supportFields,tr('默认联系说明','Default contact text'),defaults.support?.contactText||'','textarea');supportContact.maxLength=4000;
    const supportImage=imageUploadField(supportFields,tr('默认客服二维码图片','Default support QR image'),defaults.support?.qrImageDataURL||'',null,tr('仅支持 PNG、JPEG、WebP，data URL 不超过 350000 字节。','PNG, JPEG, or WebP only; data URL up to 350000 bytes.'));
    const allowWrap=el('label',undefined,supportFields,{className:'fleet-check'}),allowMessages=el('input',undefined,allowWrap,{type:'checkbox',checked:!!defaults.support?.allowMessages});el('span',tr('默认允许客户页内留言','Allow in-page customer messages by default'),allowWrap);
    const syncSupport=()=>{supportFields.hidden=supportMode.value==='disabled';};supportMode.onchange=syncSupport;syncSupport();

    el('h3',tr('全局默认门户页面','Global default portal page'),form);
    const portalGrid=el('div',undefined,form,{className:'fleet-form-grid'});
    const pageTitle=field(portalGrid,tr('默认页面标题','Default page title'),defaults.portal?.pageTitle||'','text');pageTitle.maxLength=200;
    const announcement=field(portalGrid,tr('默认公告','Default announcement'),defaults.portal?.announcement||'','textarea');announcement.maxLength=8000;
    const customFooter=field(portalGrid,tr('默认页脚','Default footer'),defaults.portal?.customFooter||'','textarea');customFooter.maxLength=4000;
    const toggleOptions=[['true',tr('显示','Show')],['false',tr('隐藏','Hide')]];
    const defaultToggle=value=>value===false?'false':'true';
    const toggles=el('div',undefined,form,{className:'fleet-form-grid fleet-portal-toggles'});
    const showNodes=pick(toggles,tr('默认显示节点列表','Show node list by default'),toggleOptions,defaultToggle(defaults.portal?.showNodes));
    const showUsageChart=pick(toggles,tr('默认显示用量趋势图','Show usage chart by default'),toggleOptions,defaultToggle(defaults.portal?.showUsageChart));
    const showSpeedLimit=pick(toggles,tr('默认显示限速规格','Show rate limit spec by default'),toggleOptions,defaultToggle(defaults.portal?.showSpeedLimit));
    const showResetCountdown=pick(toggles,tr('默认显示重置倒计时','Show reset countdown by default'),toggleOptions,defaultToggle(defaults.portal?.showResetCountdown));
    const showPayment=pick(toggles,tr('默认显示支付刷新入口','Show payment refresh entry by default'),toggleOptions,defaultToggle(defaults.portal?.showPayment));
    const showClientGuides=pick(toggles,tr('默认显示客户端导入指引','Show client setup guide by default'),toggleOptions,defaultToggle(defaults.portal?.showClientGuides));
    const actions=el('div',undefined,form,{className:'fleet-dialog-actions fleet-settings-actions'});
    const save=el('button',tr('保存默认设置','Save defaults'),actions,{type:'submit',className:'primary-btn'});
    form.onsubmit=async event=>{
      event.preventDefault();fail('');
      if(supportMode.value==='custom'&&supportLink.value.trim()&&!safeSupportLink(supportLink.value)){fail(tr('默认客服外链仅支持 http://、https://、mailto: 或 tg://。','Default support links allow only http://, https://, mailto:, or tg://.'));return;}
      const support=supportMode.value==='disabled'?{mode:'disabled'}:{mode:'custom',title:supportTitle.value.trim(),contactText:supportContact.value.trim(),linkURL:supportLink.value.trim(),qrText:supportQR.value.trim(),qrImageDataURL:supportImage.get(),hours:supportHours.value.trim(),allowMessages:allowMessages.checked};
      const payload={portalPrefix:prefix.value,support,portal:{pageTitle:pageTitle.value.trim(),announcement:announcement.value.trim(),customFooter:customFooter.value.trim(),showNodes:showNodes.value==='true',showUsageChart:showUsageChart.value==='true',showSpeedLimit:showSpeedLimit.value==='true',showResetCountdown:showResetCountdown.value==='true',showPayment:showPayment.value==='true',showClientGuides:showClientGuides.value==='true'}};
      save.disabled=true;
      try{
        await request('/plans/settings',payload,'PUT');
        output(tr('默认门户与客服设置已保存','Default portal and support settings saved'));
      }catch(error){fail(error.message);}
      finally{save.disabled=false;}
    };
  }
  async function renderPaymentCenter(panel){
    const box=block(panel,tr('支付刷新订阅流量','Payment refresh'),tr('支付功能默认关闭，不会自动启动 Redroid 容器、外部进程或监听服务。配置完成后可按需启用，并可通过本地模拟回调验证完整履约链路。','Payment is disabled by default and never starts Redroid containers, external processes, or listening services. Configure it first, enable it when ready, and use the local callback simulator to verify fulfillment.'));
    const loading=el('p',tr('正在读取支付配置…','Loading payment settings…'),box,{className:'fleet-hint'});
    let config,ordersData;
    try{[config,ordersData]=await Promise.all([request('/payments/config'),request('/payments/orders')]);}
    catch(error){loading.remove();empty(box,tr('支付配置不可用','Payment settings unavailable'),error.message);output(error.message,true);return;}
    if(!box.isConnected)return;
    loading.remove();
    const statusHost=el('div',undefined,box,{className:'fleet-payment-status'});
    const configHost=el('div',undefined,box,{className:'fleet-payment-config'});
    const templateHost=el('div',undefined,box,{className:'fleet-payment-template'});
    const ordersHost=el('div',undefined,box,{className:'fleet-payment-orders'});
    const state={config,ordersData};
    let skus=(config.skus||[]).map(sku=>({...sku,priceYuan:formatFenInput(sku.priceFen)}));
    function renderStatus(){
      statusHost.replaceChildren();
      const enabled=state.config?.enabled===true,mode=state.config?.listenerMode||'redroid-webhook',listener=state.ordersData?.listener||{};
      const online=enabled&&mode==='redroid-webhook'&&listener.online===true;
      const banner=el('section',undefined,statusHost,{className:'fleet-payment-banner'});banner.dataset.state=!enabled?'disabled':online?'online':'offline';
      const head=el('div',undefined,banner,{className:'fleet-payment-banner-head'});
      el('strong',!enabled?tr('支付刷新：默认已关闭（未启动）','Payment refresh: disabled by default (not started)'):online?tr('支付刷新已启用 · 监听端在线','Payment refresh enabled · listener online'):tr('支付刷新已启用 · 监听端离线','Payment refresh enabled · listener offline'),head);
      el('span',paymentModeText(mode),head,{className:'fleet-plan-capability'});
      el('p',tr('UnifiedProxy 只生成 NAS Redroid 模板文本，不会连接 NAS、启动容器或拉起任何外部服务。开启自动启动的选项始终被强制关闭。','UnifiedProxy only generates NAS Redroid template text. It never connects to the NAS, starts containers, or launches external services. Auto-start is always forced off.'),banner,{className:'fleet-hint'});
      const facts=el('dl',undefined,banner,{className:'fleet-node-facts'});
      const fact=(label,value)=>{el('dt',label,facts);el('dd',value,facts);};
      fact(tr('监听模式','Listener mode'),paymentModeText(mode));
      fact(tr('监听端状态','Listener status'),online?tr('在线','Online'):tr('离线','Offline'));
      fact(tr('最后心跳','Last heartbeat'),listener.lastHeartbeatAt?formatTime(listener.lastHeartbeatAt):tr('尚无心跳','No heartbeat yet'));
      if(listener.deviceName)fact(tr('监听设备','Listener device'),listener.deviceName+(listener.appVersion?` · ${listener.appVersion}`:''));
      if(listener.lastIP)fact('IP',listener.lastIP);
      if(!online)el('p',tr('监听端当前离线。请按下方模板在 NAS 或本地环境手工部署，UnifiedProxy 不会自动拉起它。','The listener is offline. Deploy it manually on the NAS or local environment using the template below; UnifiedProxy will not start it automatically.'),banner,{className:'fleet-warning'});
    }
    function renderRedroidTemplate(text){
      templateHost.replaceChildren();
      el('h3',tr('本地 NAS Redroid 预置配置（只生成文本，不启动）','Local NAS Redroid preset (text only, never started)'),templateHost);
      el('p',tr('以下内容为只读 Docker Compose 与接入示例。请复制到 NAS 上自行审核并手工启动。','The read-only Docker Compose and integration examples below are for you to review and start manually on the NAS.'),templateHost,{className:'fleet-hint'});
      const toolbar=el('div',undefined,templateHost,{className:'fleet-toolbar'});
      button(tr('复制模板','Copy template'),toolbar,async()=>{await copyText(text||'');output(tr('Redroid 模板已复制','Redroid template copied'));});
      const pre=el('pre','',templateHost,{className:'fleet-command fleet-redroid-template'});pre.textContent=text||'';
    }
    function renderSkus(){
      skuHost.replaceChildren();
      if(!skus.length){el('p',tr('暂无刷新流量商品，可点击下方按钮添加。','No refresh SKUs yet. Add one below.'),skuHost,{className:'fleet-hint'});return;}
      skus.forEach((sku,index)=>{
        const row=el('section',undefined,skuHost,{className:'fleet-sku-row'});
        const head=el('div',undefined,row,{className:'fleet-sku-head'});
        el('strong',tr(`商品 ${index+1}`,`SKU ${index+1}`),head);
        const remove=el('button',tr('移除','Remove'),head,{type:'button',className:'outline-btn fleet-danger'});
        remove.onclick=()=>{skus.splice(index,1);renderSkus();};
        const grid=el('div',undefined,row,{className:'fleet-form-grid'});
        const id=field(grid,tr('商品 ID','SKU ID'),sku.id||'');id.maxLength=64;id.oninput=()=>{sku.id=id.value.trim();};
        const skuName=field(grid,tr('名称','Name'),sku.name||'');skuName.maxLength=80;skuName.oninput=()=>{sku.name=skuName.value;};
        const price=field(grid,tr('价格（元，最多两位小数）','Price (CNY, up to 2 decimals)'),sku.priceYuan||'');price.inputMode='decimal';price.oninput=()=>{sku.priceYuan=price.value;};
        const action=pick(grid,tr('履约动作','Fulfillment action'),[['reset_traffic',tr('刷新本期已用流量','Refresh current usage')],['add_traffic',tr('叠加流量包','Add traffic')],['extend_expiry',tr('仅延长到期','Extend expiry')],['extend_and_reset',tr('续期并刷新流量','Extend and refresh')]],sku.action||'reset_traffic');
        const addGB=field(grid,tr('叠加流量（GB）','Traffic to add (GB)'),String(sku.addTrafficGB||0),'number');addGB.min='0';addGB.step='any';addGB.oninput=()=>{sku.addTrafficGB=addGB.value;};
        const extendDays=field(grid,tr('延长天数','Days to extend'),String(sku.extendDays||0),'number');extendDays.min='0';extendDays.step='1';extendDays.oninput=()=>{sku.extendDays=extendDays.value;};
        const enabled=el('label',undefined,row,{className:'fleet-check'}),enabledInput=el('input',undefined,enabled,{type:'checkbox',checked:sku.enabled!==false});el('span',tr('启用此商品','Enable this SKU'),enabled);enabledInput.onchange=()=>{sku.enabled=enabledInput.checked;};
        const description=field(row,tr('描述','Description'),sku.description||'','textarea');description.maxLength=500;description.rows=2;description.oninput=()=>{sku.description=description.value;};
        const syncAction=()=>{addGB.parentElement.hidden=(sku.action||'reset_traffic')!=='add_traffic';extendDays.parentElement.hidden=!['extend_expiry','extend_and_reset'].includes(sku.action||'reset_traffic');};
        action.onchange=()=>{sku.action=action.value;syncAction();};syncAction();
      });
    }
    const form=el('form',undefined,configHost,{className:'fleet-payment-config-form'});
    const formError=el('p','',form,{className:'fleet-error fleet-payment-form-error',hidden:true,role:'alert'});
    const setFormError=message=>{formError.hidden=!message;formError.textContent=message||'';};
    const checkField=(parent,label,checked)=>{const wrap=el('label',undefined,parent,{className:'fleet-check fleet-check-field'}),input=el('input',undefined,wrap,{type:'checkbox',checked:!!checked});el('span',label,wrap);return input;};

    el('h3',tr('支付开关与监听配置','Payment switch and listener settings'),form);
    const general=el('div',undefined,form,{className:'fleet-form-grid'});
    const enabled=checkField(general,tr('启用支付刷新（默认关闭）','Enable payment refresh (default off)'),state.config.enabled===true);
    const listenerMode=pick(general,tr('监听模式','Listener mode'),[['redroid-webhook',tr('Redroid Webhook','Redroid Webhook')],['manual-only',tr('仅人工核销','Manual approval only')],['disabled',tr('禁用','Disabled')]],state.config.listenerMode||'redroid-webhook');
    const orderTTL=field(general,tr('订单有效期（秒，60~1800）','Order TTL (seconds, 60-1800)'),String(state.config.orderTTLSeconds||300),'number');orderTTL.min='60';orderTTL.max='1800';orderTTL.step='1';
    const maxOffset=field(general,tr('防撞单金额偏移上限（分，0~99）','Amount collision offset (fen, 0-99)'),String(state.config.maxOffsetFen??20),'number');maxOffset.min='0';maxOffset.max='99';maxOffset.step='1';
    const heartbeat=field(general,tr('心跳超时（秒）','Heartbeat timeout (seconds)'),String(state.config.heartbeatTimeoutSec||120),'number');heartbeat.min='1';heartbeat.step='1';
    const allowManual=checkField(general,tr('允许客户提交人工核对','Allow manual customer claims'),state.config.allowManualClaim!==false);
    const notice=field(form,tr('支付弹窗提示语','Payment dialog notice'),state.config.noticeText||'','textarea');notice.maxLength=4000;notice.rows=2;

    el('h3',tr('支付宝与微信个人收款码','Alipay and WeChat personal QR codes'),form);
    const channelGrid=el('div',undefined,form,{className:'fleet-payment-channel-grid'});
    const alipayPanel=el('section',undefined,channelGrid,{className:'fleet-payment-channel-panel'});
    el('h4','Alipay',alipayPanel);
    const alipayEnabled=checkField(alipayPanel,tr('启用支付宝','Enable Alipay'),state.config.alipayEnabled===true);
    const alipayContent=field(alipayPanel,tr('支付宝二维码文本/链接','Alipay QR content/link'),state.config.alipayQRContent||'','text',tr('例如 https://qr.alipay.com/...','For example https://qr.alipay.com/...'));alipayContent.maxLength=4096;
    const alipayPreview=qrPreviewField(alipayPanel,alipayContent);
    const alipayImage=imageUploadField(alipayPanel,tr('支付宝收款码图片（可选）','Alipay QR image (optional)'),state.config.alipayQRImage||'',null,tr('data URL 不超过 350000 字节。','Data URL up to 350000 bytes.'));
    const wechatPanel=el('section',undefined,channelGrid,{className:'fleet-payment-channel-panel'});
    el('h4','WeChat',wechatPanel);
    const wechatEnabled=checkField(wechatPanel,tr('启用微信','Enable WeChat'),state.config.wechatEnabled===true);
    const wechatContent=field(wechatPanel,tr('微信二维码文本/链接','WeChat QR content/link'),state.config.wechatQRContent||'','text',tr('例如 wxp://...','For example wxp://...'));wechatContent.maxLength=4096;
    const wechatPreview=qrPreviewField(wechatPanel,wechatContent);
    const wechatImage=imageUploadField(wechatPanel,tr('微信收款码图片（可选）','WeChat QR image (optional)'),state.config.wechatQRImage||'',null,tr('data URL 不超过 350000 字节。','Data URL up to 350000 bytes.'));

    el('h3',tr('Webhook 密钥管理','Webhook secret management'),form);
    const secretRow=el('div',undefined,form,{className:'fleet-secret-row'});
    const secretInput=field(secretRow,tr('Webhook 密钥','Webhook secret'),state.config.webhookSecret||'','password');secretInput.autocomplete='new-password';secretInput.spellcheck=false;
    const secretActions=el('div',undefined,secretRow,{className:'fleet-secret-actions'});
    const toggleSecret=el('button',tr('显示','Show'),secretActions,{type:'button',className:'outline-btn'});
    toggleSecret.onclick=()=>{const reveal=secretInput.type==='password';secretInput.type=reveal?'text':'password';toggleSecret.textContent=reveal?tr('隐藏','Hide'):tr('显示','Show');};
    button(tr('复制密钥','Copy secret'),secretActions,async()=>{if(!secretInput.value.trim())throw new Error(tr('当前没有可复制的密钥。','There is no secret to copy.'));await copyText(secretInput.value.trim());output(tr('Webhook 密钥已复制','Webhook secret copied'));});
    button(tr('轮换密钥','Rotate secret'),secretActions,async()=>{
      if(!await upConfirm(tr('轮换 Webhook 密钥？旧密钥将立即失效，请同步更新 NAS/手机监听端。','Rotate the webhook secret? The old secret stops working immediately; update the NAS or phone listener.'),{danger:true}))return;
      const updated=await request('/payments/rotate-secret',{},'POST');state.config=updated;secretInput.value=updated.webhookSecret||'';renderStatus();output(tr('Webhook 密钥已轮换','Webhook secret rotated'));
    });

    el('h3',tr('刷新流量商品（SKU）管理','Refresh traffic SKU management'),form);
    el('p',tr('价格以元输入并在提交时按整数分精确转换，不使用浮点金额运算。','Prices are entered in yuan and converted to integer fen exactly on submit without floating point money arithmetic.'),form,{className:'fleet-hint'});
    const skuHost=el('div',undefined,form,{className:'fleet-sku-list'});
    const skuActions=el('div',undefined,form,{className:'fleet-payment-subactions'});
    button(tr('添加商品','Add SKU'),skuActions,()=>{
      let id='sku-'+Date.now().toString(36);while(skus.some(sku=>sku.id===id))id+='-x';
      skus.push({id,name:'',description:'',enabled:true,priceYuan:'10.00',action:'reset_traffic',addTrafficGB:0,extendDays:0});renderSkus();
    });

    el('h3',tr('本地 NAS Redroid 预置参数','Local NAS Redroid preset fields'),form);
    const redroid=state.config.redroid||{};
    const redroidGrid=el('div',undefined,form,{className:'fleet-form-grid'});
    const nasHost=field(redroidGrid,tr('NAS 主机（仅配置展示）','NAS host (display only)'),redroid.nasHost||'','text',tr('仅写入模板，不会自动连接。','Written to the template only; no connection is made.'));nasHost.maxLength=255;
    const containerName=field(redroidGrid,tr('容器名称','Container name'),redroid.containerName||'unifiedproxy-redroid','text');containerName.maxLength=120;
    const androidImage=field(redroidGrid,tr('Android 镜像','Android image'),redroid.androidImage||'redroid/redroid:12.0.0-latest','text');androidImage.maxLength=255;
    const listenerApp=pick(redroidGrid,tr('监听端应用','Listener app'),[['vmq',tr('VMQ','VMQ')],['macrodroid','MacroDroid'],['tasker','Tasker'],['custom',tr('自定义','Custom')]],redroid.listenerApp||'vmq');
    const publicWebhookBase=field(redroidGrid,tr('控制端公网回调地址','Public webhook base URL'),redroid.publicWebhookBase||'','url',tr('例如 https://panel.example.com；留空则模板使用占位符。','For example https://panel.example.com; leave blank to use a placeholder.'));publicWebhookBase.maxLength=500;
    const autoWrap=el('label',undefined,form,{className:'fleet-check'}),autoStart=el('input',undefined,autoWrap,{type:'checkbox',checked:false,disabled:true});el('span',tr('自动启动（恒为关闭，仅手工部署启动）','Auto-start (always off; start manually only)'),autoWrap);autoStart.checked=false;

    const saveActions=el('div',undefined,form,{className:'fleet-payment-form-actions'});
    const save=el('button',tr('保存支付配置','Save payment settings'),saveActions,{type:'submit',className:'primary-btn'});
    renderSkus();

    form.onsubmit=async event=>{
      event.preventDefault();setFormError('');
      const integerField=(input,min,max,label)=>{const value=Number(input.value);if(!Number.isInteger(value)||value<min||value>max)throw new Error(label);return value;};
      try{
        const orderTTLValue=integerField(orderTTL,60,1800,tr('订单有效期必须在 60 至 1800 秒之间。','Order TTL must be between 60 and 1800 seconds.'));
        const maxOffsetValue=integerField(maxOffset,0,99,tr('防撞单金额偏移上限必须在 0 至 99 分之间。','The amount collision offset must be between 0 and 99 fen.'));
        const heartbeatValue=integerField(heartbeat,1,31536000,tr('心跳超时必须为正整数秒。','The heartbeat timeout must be a positive integer.' ));
        const parsedSKUs=[],seenIDs=new Set();
        for(const sku of skus){
          const id=String(sku.id||'').trim(),skuName=String(sku.name||'').trim();
          if(!id||!skuName)throw new Error(tr('每个商品都必须填写 ID 和名称。','Each SKU needs an ID and name.'));
          if(seenIDs.has(id))throw new Error(tr(`商品 ID 重复：${id}`,`Duplicate SKU ID: ${id}`));
          seenIDs.add(id);
          const priceFen=parseYuanToFen(sku.priceYuan);
          if(priceFen===null)throw new Error(tr(`商品 ${id} 的价格无效，请输入 0.01 至 100000.00、最多两位小数的金额。`,`Invalid price for ${id}; enter 0.01 to 100000.00 with at most two decimals.`));
          const action=sku.action||'reset_traffic',item={id,name:skuName,description:String(sku.description||'').trim(),enabled:sku.enabled!==false,priceFen,action};
          if(action==='add_traffic'){
            const addGB=Number(sku.addTrafficGB);
            if(!Number.isFinite(addGB)||addGB<=0)throw new Error(tr(`商品 ${id} 的叠加流量必须大于 0 GB。`,`Traffic to add for ${id} must be greater than 0 GB.`));
            item.addTrafficGB=addGB;
          }
          if(action==='extend_expiry'||action==='extend_and_reset'){
            const days=Number(sku.extendDays);
            if(!Number.isInteger(days)||days<1)throw new Error(tr(`商品 ${id} 的延长天数必须为正整数。`,`Days to extend for ${id} must be a positive integer.`));
            item.extendDays=days;
          }
          if(Array.isArray(sku.planIds))item.planIds=sku.planIds;
          parsedSKUs.push(item);
        }
        const payload={
          enabled:enabled.checked,listenerMode:listenerMode.value,webhookSecret:secretInput.value.trim()||state.config.webhookSecret||'',
          orderTTLSeconds:orderTTLValue,maxOffsetFen:maxOffsetValue,allowManualClaim:allowManual.checked,heartbeatTimeoutSec:heartbeatValue,
          alipayEnabled:alipayEnabled.checked,alipayQRContent:alipayContent.value.trim(),alipayQRImage:alipayImage.get(),
          wechatEnabled:wechatEnabled.checked,wechatQRContent:wechatContent.value.trim(),wechatQRImage:wechatImage.get(),
          noticeText:notice.value.trim(),
          redroid:{nasHost:nasHost.value.trim(),containerName:containerName.value.trim(),androidImage:androidImage.value.trim(),listenerApp:listenerApp.value,publicWebhookBase:publicWebhookBase.value.trim(),autoStart:false},
          skus:parsedSKUs,
        };
        save.disabled=true;
        try{
          const updated=await request('/payments/config',payload,'PUT');
          state.config=updated;secretInput.value=updated.webhookSecret||'';
          skus=(updated.skus||[]).map(sku=>({...sku,priceYuan:formatFenInput(sku.priceFen)}));renderSkus();
          alipayContent.value=updated.alipayQRContent||'';alipayImage.set(updated.alipayQRImage||'');alipayPreview.paint();
          wechatContent.value=updated.wechatQRContent||'';wechatImage.set(updated.wechatQRImage||'');wechatPreview.paint();
          renderRedroidTemplate(updated.redroidTemplate||'');
          renderStatus();
          try{await reloadOrders();}catch{}
          output(tr('支付配置已保存；未启动任何外部服务或容器。','Payment settings saved; no external service or container was started.'));
        }catch(error){setFormError(error.message);output(error.message,true);}
        finally{save.disabled=false;}
      }catch(error){
        setFormError(error.message);output(error.message,true);
      }
    };

    function renderOrders(){
      ordersHost.replaceChildren();
      const head=el('div',undefined,ordersHost,{className:'fleet-payment-orders-head'});
      el('h3',tr('订单管理、人工核销与模拟回调测试','Orders, manual approval, and callback simulation'),head);
      button(tr('刷新订单','Refresh orders'),head,()=>reloadOrders());
      const orders=Array.isArray(state.ordersData?.orders)?state.ordersData.orders:[];
      if(!orders.length)empty(ordersHost,tr('暂无支付订单','No payment orders yet'),tr('启用支付后，客户创建订单或管理员模拟回调后会显示在这里。','Orders created by customers or simulated by an administrator appear here once payment is enabled.'));
      else{
        const wrap=el('div',undefined,ordersHost,{className:'fleet-payment-table-wrap'});
        const table=el('table',undefined,wrap,{className:'fleet-payment-table'});
        const thead=el('thead',undefined,table),headerRow=el('tr',undefined,thead);
        for(const label of [tr('订单号','Order no.'),tr('方案','Plan'),tr('套餐','SKU'),tr('渠道','Channel'),tr('原价 / 实付','Original / paid'),tr('确认码','Code'),tr('状态','Status'),tr('时间','Time'),tr('操作','Actions')])el('th',label,headerRow);
        const tbody=el('tbody',undefined,table);
        for(const order of orders){
          const row=el('tr',undefined,tbody);
          el('td',order.orderNo||order.id,row);
          el('td',order.planName||order.planId||'—',row);
          el('td',order.skuName||order.skuId||'—',row);
          el('td',paymentChannelText(order.channel),row);
          el('td',`${formatFenDisplay(order.originalFen)} / ${formatFenDisplay(order.payableFen)}`,row);
          el('td',order.confirmCode||'—',row);
          const statusCell=el('td',undefined,row),statusBadge=el('span',paymentStatusText(order.status),statusCell,{className:'fleet-payment-badge'});statusBadge.dataset.state=order.status;
          el('td',formatTime(order.createdAt),row);
          const actionCell=el('td',undefined,row),actionWrap=el('div',undefined,actionCell,{className:'fleet-payment-row-actions'});
          const actionable=['pending','manual_review','expired','paid'].includes(order.status);
          if(actionable){
            button(tr('确认收款并刷新','Confirm and apply'),actionWrap,async()=>{
              if(!await upConfirm(tr(`确认已收到订单 ${order.orderNo||order.id} 的 ${formatFenDisplay(order.payableFen)}，并立即执行方案刷新/加量？`,`Confirm receipt of ${formatFenDisplay(order.payableFen)} for order ${order.orderNo||order.id} and apply the plan update now?`)))return;
              const updated=await request('/payments/orders/'+encodeURIComponent(order.id)+'/approve',{},'POST');
              output(updated.fulfillmentSummary||tr('订单已人工核销并履约','Order approved and fulfilled'));
              await reloadOrders();
            });
            if(order.status==='pending'){
              button(tr('模拟收款回调','Simulate webhook'),actionWrap,async()=>{
                const result=await request('/payments/test-simulate',{orderId:order.id});
                output(result?.fulfillmentSummary||result?.status||result);await reloadOrders();
              });
            }
          }
          if(['pending','manual_review','expired'].includes(order.status)){
            const cancel=button(tr('取消','Cancel'),actionWrap,async()=>{
              if(!await upConfirm(tr(`取消订单 ${order.orderNo||order.id}？`,`Cancel order ${order.orderNo||order.id}?`),{danger:true}))return;
              await request('/payments/orders/'+encodeURIComponent(order.id)+'/cancel',{},'POST');
              await reloadOrders();output(tr('订单已取消','Order cancelled'));
            });
            cancel.classList.add('fleet-danger');
          }
          if(!actionWrap.childElementCount)el('span','—',actionWrap);
        }
      }
      const eventBody=details(ordersHost,tr('最近 Webhook 回调审计','Recent webhook events'));
      const events=Array.isArray(state.ordersData?.webhookEvents)?state.ordersData.webhookEvents:[];
      if(!events.length)el('p',tr('暂无 Webhook 回调记录。','No webhook events yet.'),eventBody,{className:'fleet-hint'});
      else{
        const eventList=el('div',undefined,eventBody,{className:'fleet-audit-events'});
        for(const event of events){
          const row=el('div',undefined,eventList,{className:'fleet-audit-event'});
          el('strong',formatTime(event.receivedAt),row);
          el('code',`${event.channel||'—'} · ${formatFenDisplay(event.amountFen)} · ${event.status||'—'}`,row);
          el('span',[event.fingerprint,event.matchedOrderId,event.detail].filter(Boolean).join(' · ')||'—',row,{className:'fleet-audit-meta'});
        }
      }
    }
    async function reloadOrders(){
      const next=await request('/payments/orders');
      state.ordersData=next;
      if(!ordersHost.isConnected)return;
      renderStatus();renderOrders();
    }
    renderStatus();renderRedroidTemplate(state.config.redroidTemplate||'');renderOrders();
  }
  function renderSubscriptions(content) {
    const box=block(content,t('subscriptions'),tr('汇总所有子服务器的用户订阅。订阅地址包含访问令牌，请只分享给对应用户。','Aggregated subscriptions across child servers. URLs contain access tokens; share only with the intended user.'));
    button(tr('读取用户订阅','Load subscriptions'),box,async()=>{const tokens=await request('/subscriptions');list.replaceChildren();if(!Object.keys(tokens).length){empty(list,tr('暂无用户订阅','No subscriptions yet'),tr('进入节点的“入站与用户”，添加用户后再读取。','Add users in a node’s Inbounds & users editor, then reload.'));return;}
      const settings = await hostSettings();
      for(const [name,token] of Object.entries(tokens).sort(([a],[b])=>a.localeCompare(b))){
        const row=block(list,name);
        const url=subscriptionOrigin(settings)+subscriptionPublicPath(settings,token);
        const link=field(row,tr('订阅地址','Subscription URL'),url);link.readOnly=true;
        const actions=el('div',undefined,row,{className:'fleet-toolbar'});
        button(tr('复制订阅地址','Copy subscription URL'),actions,async()=>{await copyText(url);output(tr('订阅地址已复制','Subscription URL copied'));});
        button(upT('hub.preview'),actions,()=>previewSubscription(name));
      }
    },true);const list=el('div',undefined,box);
  }
  function renderBackup(content, migrationOnly = false) {
    if (!migrationOnly) {
      const box=block(content,tr('备份与恢复','Backup & restore'),tr('完整备份保存主机设置、节点身份、节点配置及恢复所需文件。迁移或更新前建议先下载。','Full backups contain host settings, node identities, policies and recovery files. Download one before migration or upgrades.'));
      el('a',t('backup'),box,{className:'primary-btn',href:controlBase+'api/fleet/backup',download:'fleet-backup.json'});
    }
    const grid=el('div',undefined,content,{className:'fleet-two-columns'});
    if (migrationOnly) {
      const legacy=block(grid,tr('导入历史数据','Import historical data'),tr('选择旧版 merit.json，完成后可下载转换日志。重复导入会合并既有节点。','Choose an old merit.json file. Download the conversion log afterward; repeated imports merge existing nodes.'));
      const file=field(legacy,t('import'),'','file');file.accept='.json';
      button(tr('导入并转换','Import and convert'),legacy,async()=>{if(!file.files[0])throw new Error(tr('请先选择 JSON 文件','Choose a JSON file first'));const result=await request('/import/merit',JSON.parse(await file.files[0].text()));await load();output(result);const blob=URL.createObjectURL(new Blob([JSON.stringify(result,null,2)],{type:'application/json'}));const a=el('a',t('downloadLog'),root.querySelector('#fleet-content'),{href:blob,download:'merit-conversion-log.json',className:'outline-btn'});a.onclick=()=>setTimeout(()=>URL.revokeObjectURL(blob),1000);});
      return;
    }
    const restore=block(grid,t('restore'),tr('恢复会替换当前舰队数据，请确认备份来自可信来源。','Restoring replaces current fleet data. Use a trusted backup.')),restoreFile=field(restore,tr('完整舰队备份 JSON','Full fleet backup JSON'),'','file');restoreFile.accept='.json';
    button(t('restore'),restore,async()=>{if(!restoreFile.files[0])throw new Error(tr('请先选择备份文件','Choose a backup first'));if(await upConfirm(tr('恢复将替换当前主机与舰队数据，继续吗？','Restore and replace current host and fleet data?'),{danger:true})){await request('/backup',{action:'restore',backup:JSON.parse(await restoreFile.files[0].text())});await load();output(tr('备份恢复完成','Backup restored'));}});
    const dav=details(content,tr('WebDAV 远程备份','WebDAV remote backup')),davURL=field(dav,'WebDAV URL','','url');davURL.placeholder='https://backup.example/fleet-backup.json';const user=field(dav,t('username')),pass=field(dav,t('password'),'','password');pass.autocomplete='new-password';
    const credentials=()=>({url:davURL.value,username:user.value,password:pass.value});button(t('uploadBackup'),dav,async()=>output(await request('/backup',{action:'upload',webdav:credentials()})));button(tr('从 WebDAV 恢复','Restore from WebDAV'),dav,async()=>{if(await upConfirm(tr('从远程备份替换当前舰队数据？','Replace current fleet data with the remote backup?'),{danger:true})){output(await request('/backup',{action:'download',webdav:credentials()}));await load();}});
  }
  function renderCertificates(content) {
    const nodes=(fleet.nodes||[]).filter(node=>!node.revoked),box=block(content,tr('子服务器证书','Child server certificates'),tr('证书、Cloudflare 凭据和自动续期配置只保存在所选子服务器。申请证书不需要先创建 TLS 入站；签发后可再绑定，也可直接在入站编辑页选择托管证书。Cloudflare 凭据在浏览器中先加密，再以密文发送。','Certificates, Cloudflare credentials, and renewal settings stay on the selected child server. You can issue a certificate before creating a TLS inbound, then bind it or select it directly in the inbound editor. Cloudflare credentials are encrypted in the browser before they are sent.'));
    if(!nodes.length){empty(box,tr('暂无可用子服务器','No child servers available'),tr('添加并接入子服务器后，可在这里单独申请和续期证书。','Add and connect a child server to manage its certificates here.'));return;}
    const workbench=el('div',undefined,box,{className:'fleet-certificate-workbench'});
    const toolbar=el('section',undefined,workbench,{className:'fleet-certificate-toolbar'});
    const nodeOptions=[['',tr('选择子服务器…','Select a child server…')],...nodes.map(node=>[node.id,node.name])];
    const server=pick(toolbar,tr('子服务器','Child server'),nodeOptions,nodes[0].id);
    server.closest('.fleet-field')?.classList.add('fleet-certificate-server');
    const serverState=el('div',undefined,toolbar,{className:'fleet-certificate-server-state'});
    el('span',tr('当前状态','Current status'),serverState);
    const serverStateValue=el('strong',tr('正在读取…','Loading…'),serverState);
    const refresh=button(tr('刷新证书','Refresh certificates'),toolbar,async()=>{await refreshNode();});refresh.classList.add('fleet-certificate-refresh');
    const cardGrid=el('div',undefined,workbench,{className:'fleet-certificate-card-grid'});
    const issueCard=el('section',undefined,cardGrid,{className:'fleet-certificate-panel fleet-certificate-panel-issue'});
    const dnsCard=el('section',undefined,cardGrid,{className:'fleet-certificate-panel fleet-certificate-panel-dns'});
    const bindingCard=el('section',undefined,cardGrid,{className:'fleet-certificate-panel fleet-certificate-panel-binding'});
    function panelHead(parent,title,hint){
      const head=el('header',undefined,parent,{className:'fleet-certificate-panel-head'});
      el('h4',title,head);if(hint)el('p',hint,head,{className:'fleet-hint'});return head;
    }
    panelHead(issueCard,tr('申请证书','Issue a certificate'),tr('证书任务在所选子服务器本地执行，不需要预先创建 TLS 入站。','The certificate task runs on the selected child server and does not require a TLS inbound first.'));
    const issueFields=el('div',undefined,issueCard,{className:'fleet-certificate-form-grid'});
    const name=field(issueFields,tr('证书名称','Certificate name'));
    name.id='fleet-issue-name';
    const domain=field(issueFields,tr('证书域名','Certificate domain'));
    const dns=pick(issueFields,tr('验证方式','Challenge'),[['',tr('HTTP 验证（需开放 80 端口）','HTTP challenge (port 80 required)')],['dns_cf',tr('Cloudflare DNS','Cloudflare DNS')]],'');
    const issueCredential=pick(issueFields,tr('签发与续期凭据','Issuance and renewal credentials'),[['',tr('默认凭据','Default credentials')]],'');
    const target=pick(issueFields,tr('签发后绑定到 TLS 入站（可选）','Bind to a TLS inbound after issue (optional)'),[['',tr('稍后绑定','Bind later')]],'');
    const autoWrap=el('label',undefined,issueFields,{className:'fleet-check fleet-certificate-auto fleet-certificate-form-wide'}),automatic=el('input',undefined,autoWrap,{type:'checkbox',checked:true});el('span',tr('自动续期','Renew automatically'),autoWrap);
    const issueActions=el('div',undefined,issueCard,{className:'fleet-certificate-panel-actions'});

    panelHead(dnsCard,tr('Cloudflare 凭据','Cloudflare credentials'),tr('按名称保存多个账户，签发和续期时选择对应凭据。可更新 Token 或删除未被证书引用的凭据。','Save multiple named accounts and select credentials for issuance and renewal. Update tokens or delete credentials that no certificate uses.'));
    const credentialState=el('p',tr('尚未保存 Cloudflare 凭据','Cloudflare credentials are not saved'),dnsCard,{className:'fleet-certificate-credential-state'});
    const credentialGuide=el('p',tr('当前使用 HTTP 验证，不需要 Cloudflare 凭据。','HTTP validation is selected; Cloudflare credentials are not required.'),dnsCard,{className:'fleet-hint'});
    const dnsFields=el('div',undefined,dnsCard,{className:'fleet-certificate-form-grid'});
    const credentialName=field(dnsFields,tr('凭据名称','Credential name'),'default','text',tr('使用不同名称保存多个账户；同名保存会更新 Token。','Use different names for multiple accounts; saving the same name updates its token.'));
    const dnsToken=field(dnsFields,tr('Cloudflare API Token','Cloudflare API token'),'','password',tr('仅加密下发并保存在所选子服务器。','Encrypted for delivery and stored on the selected child server.'));dnsToken.autocomplete='new-password';
    const dnsAccount=field(dnsFields,tr('Cloudflare Account ID','Cloudflare account ID'),'','text',tr('可留空；填写后会随 Token 一起加密保存。','Optional; saved encrypted with the token.'));
    const dnsZone=field(dnsFields,tr('Cloudflare Zone ID','Cloudflare zone ID'),'','text',tr('可留空；填写后会随 Token 一起加密保存。','Optional; saved encrypted with the token.'));
    const credentialActions=el('div',undefined,dnsCard,{className:'fleet-certificate-panel-actions'});
    const credentialList=el('div',undefined,dnsCard,{className:'fleet-certificate-list'});

    panelHead(bindingCard,tr('绑定已有证书','Bind an existing certificate'),tr('把已签发的证书绑定到该子服务器的 TLS 入站。新建入站时也可以直接在“Managed Certificate”中选择。','Bind an issued certificate to a TLS inbound on this child server. The inbound editor also exposes the same certificates under Managed Certificate.'));
    const bindFields=el('div',undefined,bindingCard,{className:'fleet-certificate-form-grid'});
    const certificateChoice=pick(bindFields,tr('已签发证书','Issued certificate'),[['',tr('选择证书…','Select a certificate…')]],'');
    const bindTarget=pick(bindFields,tr('TLS 入站','TLS inbound'),[['',tr('选择 TLS 入站…','Select a TLS inbound…')]],'');
    const bindingActions=el('div',undefined,bindingCard,{className:'fleet-certificate-panel-actions'});
    const bindButton=button(tr('绑定到所选 TLS 入站','Bind to selected TLS inbound'),bindingActions,async()=>{
      if(!server.value||!certificateChoice.value||!bindTarget.value)throw new Error(tr('请选择证书、子服务器和 TLS 入站。','Select a certificate, child server, and TLS inbound.'));
      const result=await request('/nodes/'+encodeURIComponent(server.value)+'/certificates/bind',{name:certificateChoice.value,inboundId:bindTarget.value});output(result);trackTask(result);if(result.publishError)output(tr('绑定任务已排队，但配置发布失败：','The bind task was queued, but publishing the configuration failed: ')+result.publishError,true);
    },true);
    const targetHint=el('p','',bindingCard,{className:'fleet-hint'});

    const listSection=el('section',undefined,workbench,{className:'fleet-certificate-list-section'});
    const listHead=el('header',undefined,listSection,{className:'fleet-certificate-list-head'});
    const listTitle=el('div',undefined,listHead);
    el('h4',tr('托管证书','Managed certificates'),listTitle);
    const certificateCount=el('span',tr('正在读取…','Loading…'),listTitle,{className:'fleet-certificate-count'});
    el('p',tr('卡片中的“用于绑定”会把证书带入上方绑定区；如有可用 TLS 入站，可立即完成绑定。','Use for binding loads a certificate into the binding area above so an available TLS inbound can be selected immediately.'),listHead,{className:'fleet-hint'});
    const feedback=el('div',undefined,listSection,{className:'fleet-certificate-list'});
    let targetItems=[],generation=0,currentNode=null,saveCredentials;
    function base64Bytes(value){return Uint8Array.from(atob(value),character=>character.charCodeAt(0));}
    function base64String(value){let binary='';for(const byte of value)binary+=String.fromCharCode(byte);return btoa(binary);}
    function newTaskID(){return Array.from(crypto.getRandomValues(new Uint8Array(24))).map(value=>value.toString(16).padStart(2,'0')).join('');}
    function formatCertificateDate(value){if(!value)return{date:'—',remaining:'',tone:'muted'};const date=new Date(value);if(Number.isNaN(date.getTime()))return{date:String(value),remaining:'',tone:'muted'};const days=Math.ceil((date.getTime()-Date.now())/86400000),tone=days<0?'danger':days<=14?'warning':'valid',remaining=days<0?tr('已过期','Expired'):days===0?tr('今天到期','Expires today'):tr('剩余 '+days+' 天','in '+days+' days');return{date:date.toLocaleDateString(),remaining,tone};}
    async function encryptCredentials(nodeID,publicKey,taskID,credentials,kind){
      if(!globalThis.crypto?.subtle)throw new Error(tr('当前浏览器不支持安全凭据加密。','This browser does not support secure credential encryption.'));
      try{
        const subtle=globalThis.crypto.subtle,encoder=new TextEncoder(),ephemeral=await subtle.generateKey({name:'X25519'},true,['deriveBits']),recipient=await subtle.importKey('raw',base64Bytes(publicKey),{name:'X25519'},false,[]),shared=await subtle.deriveBits({name:'X25519',public:recipient},ephemeral.privateKey,256),salt=await subtle.digest('SHA-256',encoder.encode('UnifiedProxy-fleet-secret-salt-v1\n'+nodeID)),hkdf=await subtle.importKey('raw',shared,'HKDF',false,['deriveKey']),key=await subtle.deriveKey({name:'HKDF',hash:'SHA-256',salt,info:encoder.encode('UnifiedProxy-fleet-secret-key-v1\n'+taskID+'\n'+kind)},hkdf,{name:'AES-GCM',length:256},false,['encrypt']),nonce=crypto.getRandomValues(new Uint8Array(12)),aad=encoder.encode('UnifiedProxy-fleet-secret-v1\n'+nodeID+'\n'+taskID+'\n'+kind),ciphertext=await subtle.encrypt({name:'AES-GCM',iv:nonce,additionalData:aad,tagLength:128},key,encoder.encode(JSON.stringify(credentials))),ephemeralPublic=await subtle.exportKey('raw',ephemeral.publicKey);
        return {version:1,ephemeralPublicKey:base64String(new Uint8Array(ephemeralPublic)),nonce:base64String(nonce),ciphertext:base64String(new Uint8Array(ciphertext))};
      }catch(error){throw new Error(tr('浏览器无法使用 X25519 加密凭据，请更新浏览器后重试。','The browser could not encrypt credentials with X25519. Update the browser and try again.'));}
    }
    function fillTargetOptions(select,placeholder){
      select.replaceChildren();el('option',placeholder,select,{value:''});
      for(const item of targetItems)el('option',(item.name||item.type||item.id)+(item.port?' · '+item.port:'')+' · '+item.id,select,{value:item.id});
    }
    function syncBindButton(){const caps=currentNode?.status?.capabilities||[];bindButton.disabled=!(caps.includes('cert-bind')&&targetItems.length>0&&bindTarget.value&&certificateChoice.value);}
    function syncChallengeCard(){const cloudflare=dns.value==='dns_cf';issueCredential.closest('.fleet-field').hidden=!cloudflare;credentialGuide.hidden=cloudflare;}
    function trackTask(result){
      const nodeID=result.task?.nodeId||result.nodeId||server.value,taskID=result.taskId||result.task?.id||result.id,started=Date.now();
      if(!taskID)return;
      const active=()=>workbench.isConnected&&server.value===nodeID;
      const laterRefresh=()=>{if(active())refreshNode().catch(error=>output(error.message,true));};
      async function check(){
        if(!active()||Date.now()-started>1200000)return;
        try{
          const task=(await request('/tasks')).find(item=>item.id===taskID);
          if(task?.status==='success'){output(tr('操作完成。','Operation completed.'));laterRefresh();setTimeout(()=>{if(!workbench.contains(document.activeElement)||!document.activeElement.matches('input,select,textarea'))laterRefresh();},16000);return;}
          if(task&&['failed','unsupported','expired','cancelled','superseded'].includes(task.status)){output(task.result?.error||tr('任务未完成，请查看任务记录。','Task did not complete. Check Task history.'),true);return;}
        }catch(error){output(error.message,true);return;}
        setTimeout(check,2000);
      }
      setTimeout(check,1000);
    }
    async function sendCredentials(credentials){
      if(!server.value||!currentNode)throw new Error(tr('请选择子服务器。','Select a child server.'));
      const nodeID=server.value,publicKey=currentNode.encryptionPublicKey||currentNode.status?.encryptionPublicKey||'',modern=currentNode.status?.capabilities?.includes('cert-credentials-manage');
      if(!publicKey)throw new Error(tr('此子服务器尚未就绪。','This child server is not ready.'));
      if(!modern&&(credentials.action==='delete'||credentials.name!=='default'))throw new Error(tr('请升级子服务器以管理多份凭据。','Upgrade this child server to manage multiple credentials.'));
      const kind=modern?'cert-credentials-manage':'cert-credentials',taskId=newTaskID(),encrypted=await encryptCredentials(nodeID,publicKey,taskId,credentials,kind);
      const result=await request('/nodes/'+encodeURIComponent(nodeID)+'/certificates/dns-credentials',{taskId,payload:encrypted,kind});
      output(result);if(server.value===nodeID)trackTask(result);return result;
    }
    function renderCertificateCard(cert){
      const card=el('article',undefined,feedback,{className:'fleet-certificate-card'});card.dataset.certificateName=cert.name;
      const head=el('header',undefined,card,{className:'fleet-certificate-card-head'}),identity=el('div',undefined,head,{className:'fleet-certificate-card-identity'});
      el('strong',cert.name,identity);el('code',cert.domain||tr('未指定域名','No domain'),identity);
      const badge=el('span',cert.automatic?tr('自动续期','Auto renew'):tr('手动续期','Manual'),head,{className:'fleet-certificate-badge'});badge.dataset.state=cert.lastError?'error':cert.automatic?'auto':'manual';
      const expiry=formatCertificateDate(cert.expiresAt),facts=el('dl',undefined,card,{className:'fleet-certificate-facts'});
      function fact(label,value,state=''){const item=el('div',undefined,facts,{className:'fleet-certificate-fact'});el('dt',label,item);const dd=el('dd',value,item);if(state)dd.dataset.state=state;}
      fact(tr('到期日期','Expires'),expiry.date,expiry.tone);
      fact(tr('有效期','Validity'),expiry.remaining||'—',expiry.tone);
      fact(tr('已绑定','Bound'),String(cert.inboundIds?.length||0));
      if(cert.dns==='dns_cf')fact(tr('Cloudflare 凭据','Cloudflare credentials'),cert.credentialName||'default');
      fact(tr('域名','Domain'),cert.domain||'—');
      if(cert.lastError)el('p',tr('续期失败：','Renewal failed: ')+cert.lastError,card,{className:'fleet-error fleet-certificate-card-error'});
      const actions=el('div',undefined,card,{className:'fleet-certificate-actions fleet-certificate-card-actions'});
      const renew=button(tr('立即续期','Renew now'),actions,async()=>{const task=await request('/tasks',{nodeId:server.value,kind:'cert-renew',payload:{name:cert.name},ttlSeconds:1200});output(task);trackTask(task);});renew.disabled=!cert.domain||!currentNode.status?.capabilities?.includes('cert-renew');if(!cert.domain)renew.title=tr('该证书未配置域名，无法续期','Renewal is unavailable because this certificate has no domain');
      button(tr('用于绑定','Use for binding'),actions,()=>{certificateChoice.value=cert.name;syncBindButton();bindingCard.scrollIntoView({block:'start',behavior:'smooth'});setTimeout(()=>bindTarget.focus(),0);});
      const settings=details(card,tr('续期设置','Renewal settings'));
      const autoLabel=el('label',undefined,settings,{className:'fleet-check'}),auto=el('input',undefined,autoLabel,{type:'checkbox',checked:!!cert.automatic});el('span',tr('自动续期','Renew automatically'),autoLabel);
      const profiles=currentNode.status?.details?.cloudflareCredentials||[],options=profiles.map(item=>[item.name,item.name]),selected=cert.credentialName||'';
      if(!options.some(item=>item[0]===selected))options.unshift([selected,selected||tr('默认凭据','Default credentials')]);
      const profile=pick(settings,tr('续期凭据','Renewal credentials'),options,selected);profile.closest('.fleet-field').hidden=cert.dns!=='dns_cf';
      const save=button(tr('保存设置','Save settings'),settings,async()=>{const result=await request('/nodes/'+encodeURIComponent(server.value)+'/certificates/update',{name:cert.name,automatic:auto.checked,credentialName:cert.dns==='dns_cf'?profile.value:''});output(result);trackTask(result);});save.disabled=!currentNode.status?.capabilities?.includes('cert-update');
      const remove=button(tr('删除证书','Delete certificate'),actions,async()=>{if(!await upConfirm(tr('删除证书“'+cert.name+'”及其本地文件？使用中的证书需先在入站编辑中更换或移除绑定。','Delete certificate “'+cert.name+'” and its local files? Replace or remove inbound bindings first.'),{danger:true}))return;const result=await request('/nodes/'+encodeURIComponent(server.value)+'/certificates/delete',{name:cert.name});output(result);trackTask(result);});remove.disabled=!currentNode.status?.capabilities?.includes('cert-delete');
    }
    async function refreshNode(){
      const selected=currentNode?.id===server.value?{issueCredential:issueCredential.value,target:target.value,bindTarget:bindTarget.value,certificate:certificateChoice.value}:{};
      const version=++generation;currentNode=null;targetItems=[];serverState.dataset.state='loading';serverStateValue.textContent=tr('正在读取…','Loading…');certificateCount.textContent=tr('正在读取…','Loading…');certificateChoice.replaceChildren();el('option',tr('选择证书…','Select a certificate…'),certificateChoice,{value:''});feedback.replaceChildren();targetHint.hidden=true;fillTargetOptions(target,tr('正在读取…','Loading…'));fillTargetOptions(bindTarget,tr('正在读取…','Loading…'));syncBindButton();
      submit.disabled=true;saveCredentials.disabled=true;credentialList.replaceChildren();issueCredential.replaceChildren();el('option',tr('默认凭据','Default credentials'),issueCredential,{value:''});
      if(!server.value){serverState.dataset.state='pending';serverStateValue.textContent=tr('未选择子服务器','No child server selected');fillTargetOptions(target,tr('先选择子服务器','Select a child server first'));fillTargetOptions(bindTarget,tr('先选择子服务器','Select a child server first'));credentialState.textContent=tr('先选择子服务器','Select a child server first');return;}
      let detail;
      try{detail=await request('/nodes/'+encodeURIComponent(server.value));}catch(error){if(version===generation){serverState.dataset.state='error';serverStateValue.textContent=tr('读取失败','Read failed');fillTargetOptions(target,error.message);fillTargetOptions(bindTarget,error.message);}throw error;}
      if(version!==generation||server.value!==detail.id)return;
      currentNode=detail;
      const model=detail.draft||detail.desired?.model||{};
      targetItems=(model.inbounds||[]).filter(item=>!item.reality?.enabled&&(item.tls||['hysteria2','hysteria2-realm','tuic','trusttunnel'].includes(String(item.type).toLowerCase())));
      fillTargetOptions(target,tr('稍后绑定','Bind later'));fillTargetOptions(bindTarget,tr('选择 TLS 入站…','Select a TLS inbound…'));
      const caps=detail.status?.capabilities||[],encryptionPublicKey=detail.encryptionPublicKey||detail.status?.encryptionPublicKey||'';
      serverState.dataset.state=caps.includes('cert-issue')?'online':'pending';serverStateValue.textContent=caps.includes('cert-issue')?tr('已连接，可管理证书','Connected, ready'):tr('等待重新连接或升级','Awaiting reconnect or upgrade');
      submit.disabled=!caps.includes('cert-issue');
      if(!caps.includes('cert-issue'))el('p',tr('请先升级此子服务器，再使用本地证书管理。','Upgrade this child server to enable local certificate management.'),feedback,{className:'fleet-hint'});
      const canSaveCredentials=caps.includes('cert-credentials')&&!!encryptionPublicKey;
      saveCredentials.disabled=!canSaveCredentials;
      credentialName.disabled=!caps.includes('cert-credentials-manage');
      const profiles=detail.status?.details?.cloudflareCredentials|| (detail.status?.details?.cloudflareCredentialsConfigured?[{name:'default'}]:[]);
      for(const profile of profiles){
        el('option',profile.name,issueCredential,{value:profile.name});
        const row=el('div',undefined,credentialList,{className:'fleet-certificate-item'});el('strong',profile.name,row);
        const actions=el('div',undefined,row,{className:'fleet-certificate-actions'});
        button(tr('更新','Update'),actions,()=>{credentialName.value=profile.name;dnsToken.focus();});
        const remove=button(tr('删除凭据','Delete credentials'),actions,async()=>{if(await upConfirm(tr('删除凭据“'+profile.name+'”？被证书引用的凭据需先更换。','Delete credentials “'+profile.name+'”? Change certificate references first.'),{danger:true}))await sendCredentials({name:profile.name,action:'delete'});});remove.disabled=!caps.includes('cert-credentials-manage');
      }
      credentialState.textContent=detail.status?.details?.cloudflareCredentialsConfigured?tr('Cloudflare 凭据已保存在此子服务器。','Cloudflare credentials are saved on this child server.'):canSaveCredentials?tr('尚未保存 Cloudflare 凭据','Cloudflare credentials are not saved'):tr('升级子服务器后即可安全保存 Cloudflare 凭据。','Upgrade the child server to securely save Cloudflare credentials.');
      const certs=detail.status?.details?.managedCertificates||[];certificateCount.textContent=certs.length+' '+tr('张证书','certificates');
      for(const cert of certs){el('option',cert.name+' · '+cert.domain,certificateChoice,{value:cert.name});renderCertificateCard(cert);}
      for(const [select,value] of [[issueCredential,selected.issueCredential],[target,selected.target],[bindTarget,selected.bindTarget],[certificateChoice,selected.certificate]])if(value!==undefined&&Array.from(select.options).some(option=>option.value===value))select.value=value;
      if(!certs.length)empty(feedback,tr('此子服务器尚无托管证书','No managed certificates on this server'),tr('可以先不选择 TLS 入站，独立申请证书。','Issue a certificate without selecting a TLS inbound first.'));
      targetHint.hidden=targetItems.length>0;targetHint.textContent=tr('此子服务器还没有 TLS 入站。创建安全为 TLS 的入站后，证书会出现在入站编辑页的“Managed Certificate”中。','This server has no TLS inbound yet. After creating one with TLS security, the certificate appears under Managed Certificate in the inbound editor.');
      syncBindButton();
    }
    certificateChoice.onchange=syncBindButton;
    bindTarget.onchange=syncBindButton;
    target.onchange=()=>{const inbound=targetItems.find(item=>item.id===target.value);if(inbound){if(inbound.tlsServerName)domain.value=inbound.tlsServerName;if(!name.value&&domain.value)name.value=domain.value.toLowerCase().replace(/^\*\./,'wildcard-').replace(/[^a-z0-9._-]/g,'-');}};
    const submit=button(tr('在此子服务器申请证书','Issue certificate on this server'),issueActions,async()=>{
      if(!server.value)throw new Error(tr('请选择子服务器。','Select a child server.'));
      if(!name.value.trim()||!domain.value.trim())throw new Error(tr('请填写证书名称和域名。','Enter a certificate name and domain.'));
      const payload={name:name.value.trim(),domain:domain.value.trim(),dns:dns.value,automatic:automatic.checked};if(target.value)payload.inboundId=target.value;
      if(dns.value==='dns_cf'&&issueCredential.value&&currentNode?.status?.capabilities?.includes('cert-credentials-manage'))payload.credentialName=issueCredential.value;
      if(domain.value.trim().startsWith('*.')&&dns.value!=='dns_cf')throw new Error(tr('泛域名证书必须使用 Cloudflare DNS 验证。','Wildcard certificates require Cloudflare DNS validation.'));
      const result=await request('/nodes/'+encodeURIComponent(server.value)+'/certificates/issue',payload);
      output(result);trackTask(result);if(result.publishError)output(tr('证书任务已排队，但节点配置发布失败：','Certificate task was queued, but publishing the node configuration failed: ')+result.publishError,true);
    },true);
    dns.onchange=syncChallengeCard;syncChallengeCard();
    saveCredentials=button(tr('加密保存到此子服务器','Encrypt and save on this server'),credentialActions,async()=>{
      if(!server.value||!currentNode)throw new Error(tr('请选择在线子服务器。','Select an available child server.'));
      const publicKey=currentNode.encryptionPublicKey||currentNode.status?.encryptionPublicKey||'';
      if(!publicKey||!currentNode.status?.capabilities?.includes('cert-credentials'))throw new Error(tr('此子服务器尚未就绪，请先升级并等待重新连接。','This server is not ready. Upgrade it and wait for it to reconnect.'));
      if(!dnsToken.value.trim())throw new Error(tr('请输入 Cloudflare API Token。','Enter a Cloudflare API token.'));
      if(!credentialName.value.trim())throw new Error(tr('请输入凭据名称。','Enter a credential name.'));
      await sendCredentials({name:credentialName.value.trim(),cloudflareToken:dnsToken.value.trim(),cloudflareAccountId:dnsAccount.value.trim(),cloudflareZoneId:dnsZone.value.trim()});
      dnsToken.value='';dnsAccount.value='';dnsZone.value='';credentialState.textContent=tr('凭据加密任务已发送；完成后会保存在子服务器本地。','Encrypted credentials task sent; they will be saved on the child server when it completes.');
    });
    server.onchange=()=>{credentialName.value='default';dnsToken.value='';dnsAccount.value='';dnsZone.value='';submit.disabled=!fleet.nodes.find(node=>node.id===server.value)?.status?.capabilities?.includes('cert-issue');refreshNode().catch(error=>output(error.message,true));};
    submit.disabled=!fleet.nodes.find(node=>node.id===server.value)?.status?.capabilities?.includes('cert-issue');
    refreshNode().catch(error=>output(error.message,true));
  }

  function renderMaintenance(content, certificatesOnly=false) {
    if(!certificatesOnly){
      const identity=block(content,tr('主机身份','Host identity'),tr('子服务器使用公钥确认主机身份；请通过可信渠道核对。日常使用不需要修改它。','Child servers use this public key to verify the host. Confirm it over a trusted channel.'));
      el('code',fleet.publicKey,identity,{className:'fleet-command'});button(tr('复制公钥','Copy public key'),identity,async()=>{await copyText(fleet.publicKey);output(tr('主机公钥已复制','Host public key copied'));});
    }
    const cert=block(content,tr('控制端托管证书','Control host certificates'),tr('此处保留控制端托管的兼容证书。子服务器请使用左侧“证书管理”，证书会在各节点本地申请和续期。','This section retains control-host certificates for compatibility. Use Certificates for child servers; those certificates are issued and renewed locally.'));
    const certificateList=el('div',undefined,cert,{className:'fleet-certificate-list'}),certificateNames=el('datalist',undefined,cert,{id:'fleet-certificate-names'});
    const listRefresh=button(tr('刷新证书列表','Refresh certificates'),cert,loadCertificates);
    const operation=pick(cert,tr('操作','Operation'),[['issue',tr('申请新证书','Issue a certificate')],['renew',tr('续期证书','Renew a certificate')],['import',tr('导入证书','Import a certificate')],['bind',tr('绑定到节点','Bind to a server')]],'issue');
    const name=field(cert,tr('证书名称','Certificate name'));name.required=true;name.setAttribute('list','fleet-certificate-names');
    const fields=el('div',undefined,cert,{className:'fleet-two-columns'});
    const domain=field(fields,tr('域名','Domain'));
    const dns=pick(fields,tr('DNS 验证','DNS challenge'),[['',tr('HTTP 验证（需要开放 80 端口）','HTTP challenge (port 80 must be open)')],['dns_cf','Cloudflare DNS']],'');
    const dnsToken=field(fields,tr('Cloudflare API Token'),'','password',tr('需要 DNS 编辑权限。仅用于签发；acme.sh 会保存在控制端用于续期。','Requires DNS edit permission. Used for issuance; acme.sh stores it on the control host for renewals.'));dnsToken.autocomplete='new-password';
    const automaticWrap=el('label',undefined,fields,{className:'fleet-check fleet-certificate-auto'}),automatic=el('input',undefined,automaticWrap,{type:'checkbox',checked:true});el('span',tr('自动续期','Renew automatically'),automaticWrap);
    const material=el('div',undefined,cert,{className:'fleet-two-columns'});
    const certificate=field(material,tr('证书 PEM','Certificate PEM'),'','textarea'),privateKey=field(material,tr('私钥 PEM','Private key PEM'),'','textarea');certificate.spellcheck=false;privateKey.spellcheck=false;
    const bindingEditor=el('div',undefined,cert,{className:'fleet-certificate-bindings'}),bindingRows=[];
    const nodeOptions=[['',tr('选择节点…','Select a server…')],...(fleet.nodes||[]).filter(node=>!node.revoked).map(node=>[node.id,node.name])];
    const nodeDetailCache=new Map();
    async function nodeDetail(id){if(!nodeDetailCache.has(id))nodeDetailCache.set(id,request('/nodes/'+encodeURIComponent(id)));try{return await nodeDetailCache.get(id);}catch(error){nodeDetailCache.delete(id);throw error;}}
    function addBindingRow(binding={}){
      const row=el('div',undefined,bindingEditor,{className:'fleet-certificate-binding'}),node=pick(row,tr('节点','Server'),nodeOptions,''),kind=pick(row,tr('目标类型','Target type'),[['inbound',tr('入站','Inbound')],['sidecar',tr('Naive sidecar','Naive sidecar')]],'inbound'),target=pick(row,tr('目标','Target'),[['',tr('先选择节点','Select a server first')]],'');
      node.value=binding.nodeId||'';kind.value=binding.sidecarId?'sidecar':'inbound';const targetID=binding.sidecarId||binding.inboundId||'';
      const entry={row,node,kind,target,generation:0};bindingRows.push(entry);
      const remove=button(tr('移除此绑定','Remove binding'),row,()=>{const index=bindingRows.indexOf(entry);if(index>=0)bindingRows.splice(index,1);row.remove();});remove.classList.add('fleet-certificate-remove');
      const refreshTargets=async()=>{const generation=++entry.generation;target.replaceChildren();el('option',node.value?tr('正在读取…','Loading…'):tr('先选择节点','Select a server first'),target,{value:''});if(!node.value)return;const selectedNode=node.value;try{const detail=await nodeDetail(selectedNode);if(generation!==entry.generation||selectedNode!==node.value)return;const model=detail.draft||detail.desired?.model||{},items=kind.value==='sidecar'?(detail.desired?.sidecars||[]).filter(item=>String(item.kind).toLowerCase()==='naive'):(model.inbounds||[]).filter(item=>!item.reality?.enabled&&(item.tls||['hysteria2','hysteria2-realm','tuic','trusttunnel'].includes(String(item.type).toLowerCase())));target.replaceChildren();el('option',tr('选择目标…','Select a target…'),target,{value:''});for(const item of items)el('option',`${item.name||item.kind||item.id}${item.port?` · ${item.port}`:''} · ${item.id}`,target,{value:item.id});if(!items.length)el('option',tr('此节点没有可绑定的 TLS 目标','No TLS targets on this server'),target,{value:''});}catch(error){if(generation===entry.generation){target.replaceChildren();el('option',error.message,target,{value:''});}}};
      node.onchange=refreshTargets;kind.onchange=refreshTargets;
      if(node.value)refreshTargets().then(()=>{if(targetID)target.value=targetID;});
    }
    button(tr('添加绑定','Add binding'),bindingEditor,addBindingRow);
    const submit=button(t('issue'),cert,async()=>{
      if(!name.value.trim())throw new Error(tr('请填写证书名称。','Enter a certificate name.'));
      const action=operation.value,payload={name:name.value.trim()};
      if(action==='issue'){if(!domain.value.trim())throw new Error(tr('申请证书时必须填写域名。','Enter a domain to issue a certificate.'));payload.domain=domain.value.trim();payload.dns=dns.value;payload.automatic=automatic.checked;if(dns.value==='dns_cf'){if(!dnsToken.value.trim())throw new Error(tr('请输入 Cloudflare API Token。','Enter a Cloudflare API token.'));payload.dnsCredentials={cloudflareToken:dnsToken.value.trim()};dnsToken.value='';}if(bindingRows.length)payload.bindings=bindingRows.map(({node,kind,target})=>{if(!node.value||!target.value)throw new Error(tr('每个绑定都需要选择节点和目标。','Choose a server and target for each binding.'));return kind.value==='sidecar'?{nodeId:node.value,sidecarId:target.value}:{nodeId:node.value,inboundId:target.value};});}
      if(action==='import'){payload.domain=domain.value.trim();payload.certificate=certificate.value;payload.privateKey=privateKey.value;payload.automatic=automatic.checked;if(!payload.certificate.trim()||!payload.privateKey.trim())throw new Error(tr('请填写证书和私钥 PEM。','Enter both certificate and private key PEM.'));if(payload.automatic&&!payload.domain)throw new Error(tr('自动续期需要填写域名。','A domain is required for automatic renewal.'));}
      if(action==='bind'){payload.bindings=bindingRows.map(({node,kind,target})=>{if(!node.value||!target.value)throw new Error(tr('每个绑定都需要选择节点和目标。','Choose a server and target for each binding.'));return kind.value==='sidecar'?{nodeId:node.value,sidecarId:target.value}:{nodeId:node.value,inboundId:target.value};});}
      const result=await request('/certificates/'+action,payload);output(result);await loadCertificates();
    });
    function syncCertificateForm(){
      const action=operation.value,isIssue=action==='issue',isImport=action==='import',isBind=action==='bind';
      domain.parentElement.hidden=action==='renew'||isBind;domain.required=isIssue;dns.parentElement.hidden=!isIssue;dnsToken.parentElement.hidden=!isIssue||dns.value!=='dns_cf';dnsToken.required=isIssue&&dns.value==='dns_cf';automaticWrap.hidden=action==='renew'||isBind;material.hidden=!isImport;bindingEditor.hidden=!(isIssue||isBind);
      certificate.required=isImport;privateKey.required=isImport;submit.textContent=t(({issue:'issue',renew:'renew',import:'importCert',bind:'bind'})[action]);
    }
    operation.onchange=()=>{if(operation.value==='import')automatic.checked=false;else if(operation.value==='issue')automatic.checked=true;syncCertificateForm();};dns.onchange=syncCertificateForm;syncCertificateForm();
    async function loadCertificates(){
      const items=await request('/certificates');certificateList.replaceChildren();certificateNames.replaceChildren();
      if(!items.length)empty(certificateList,tr('暂无托管证书','No managed certificates'),tr('申请或导入证书后，可在这里续期或管理绑定。','Issue or import a certificate to renew it or manage its bindings here.'));
      for(const item of items){
        el('option',undefined,certificateNames,{value:item.name});
        const row=el('div',undefined,certificateList,{className:'fleet-certificate-item'}),meta=el('div',undefined,row,{className:'fleet-certificate-meta'});
        el('strong',item.name,meta);el('span',`${item.domain||tr('未指定域名','No domain')} · ${tr('到期','Expires')} ${item.expiresAt?new Date(item.expiresAt).toLocaleDateString():'—'} · ${item.bindings?.length||0} ${tr('个绑定','bindings')}`,meta);if(item.automatic)el('span',tr('自动续期已开启','Automatic renewal enabled'),meta);if(item.lastError)el('span',tr('续期失败：','Renewal failed: ')+item.lastError,meta,{className:'fleet-error'});
        const actions=el('div',undefined,row,{className:'fleet-certificate-actions'});
        const focusForm=()=>{cert.scrollIntoView({block:'start',behavior:'smooth'});setTimeout(()=>{operation.focus();},0);};
        const renew=button(tr('续期','Renew'),actions,()=>{operation.value='renew';name.value=item.name;syncCertificateForm();focusForm();});renew.disabled=!item.domain;if(!item.domain)renew.title=tr('该证书未配置域名，无法续期','Renewal is unavailable because this certificate has no domain');
        button(tr('绑定','Bind'),actions,()=>{operation.value='bind';name.value=item.name;bindingRows.splice(0,bindingRows.length);bindingEditor.querySelectorAll('.fleet-certificate-binding').forEach(entry=>entry.remove());for(const binding of item.bindings||[])addBindingRow(binding);syncCertificateForm();focusForm();});
        button(tr('删除','Delete'),actions,async()=>{if(!await upConfirm(tr('删除控制端证书“'+item.name+'”并停止托管续期？已下发到节点的证书副本会保留。','Delete control-host certificate “'+item.name+'” and stop managed renewal? Copies already distributed to nodes will remain.'),{danger:true}))return;output(await request('/certificates/delete',{name:item.name}));await loadCertificates();});
      }
      listRefresh.disabled=false;
    }
    loadCertificates().catch(error=>output(error.message,true));
    if(certificatesOnly)return;
    const update=block(content,t('updateControl'),tr('先检查可用版本，再执行更新。子服务器升级在“任务记录”中操作。','Check the release before updating. Upgrade child servers from Task history.'));
    const updateJSON=codeEditor(details(update,tr('更新包信息','Update package details')),tr('更新参数','Update parameters'),{url:'',sha256:''});
    button(t('checkUpdate'),update,async()=>{const info=await request('/update/check');updateJSON.value=JSON.stringify({url:info.url,sha256:info.sha256},null,2);output(info);});button(t('updateControl'),update,async()=>{if(await upConfirm(tr('更新主机控制端？服务会短暂重启。','Update the host control panel? It will briefly restart.'),{danger:true}))output(await request('/update',JSON.parse(updateJSON.value)));});
  }
  function renderAdvanced(content) {
    const box=block(content,tr('节点高级配置','Advanced node configuration'),tr('日常添加入站、用户、出口和路由，请使用节点卡片上的“管理节点”。这里供需要直接编辑完整模型或辅助服务的用户使用。','Use Manage node for everyday inbounds, users, outbounds and routing. This area edits complete models and sidecars.'));
    const nodes=(fleet.nodes||[]).filter(n=>!n.revoked);if(!nodes.length){empty(box,tr('请先添加子服务器','Add a child server first'),tr('创建卡片后即可选择其高级配置。','Create a server card to edit its advanced configuration.'));return;}
    const select=pick(box,tr('要编辑的服务器','Server to edit'),[['',tr('选择服务器…','Choose a server…')],...nodes.map(n=>[n.id,n.name])],ui.modelID);
    const workspace=el('div',undefined,box);let generation=0;
    select.onchange=async()=>{const version=++generation;ui.modelID=select.value;workspace.replaceChildren();if(!select.value)return;el('p',tr('正在读取配置…','Loading configuration…'),workspace);try{const detail=await request('/nodes/'+select.value);if(version!==generation)return;workspace.replaceChildren();
      const target=select.value;const model=codeEditor(details(workspace,t('model')),t('model'),detail.draft||detail.desired?.model||{});
      button(t('save'),model.parentElement.parentElement,async()=>{if(await upConfirm(tr('发布完整模型会替换该节点配置，继续吗？','Publishing replaces this node’s complete configuration. Continue?'),{danger:true}))output(await request('/nodes/'+target+'/model',JSON.parse(model.value)));});
      const side=details(workspace,t('sidecars')),sidecars=codeEditor(side,t('sidecars'),detail.desired?.sidecars||[]);button(t('save'),side,async()=>output(await request('/nodes/'+target+'/sidecars',JSON.parse(sidecars.value))));
      const recipe=details(workspace,t('createSidecar'));el('p',tr('辅助代理服务单独运行，当前不计入用户流量。','Sidecar proxies run separately and are not included in per-user traffic.'),recipe,{className:'fleet-hint'});
      const config=codeEditor(recipe,tr('辅助服务参数','Sidecar parameters'),{kind:'shadowtls',port:443,username:'',password:'',domain:'',handshake:'cloudflare.com:443',certificateName:''});
      button(t('createSidecar'),recipe,async()=>{const result=await request('/nodes/'+target+'/sidecar',JSON.parse(config.value));sidecars.value=JSON.stringify(result.sidecars,null,2);output(result);});
    }catch(error){if(version===generation){workspace.replaceChildren();output(error.message,true);}}};if(select.value)select.onchange();
  }
  function update(data) {
    const previous=fleet;fleet=data;
    for(const key of ['all','online','pending','offline']){const count=root.querySelector('#fleet-count-'+key);if(count)count.textContent=String(key==='all'?data.nodes.length:data.nodes.filter(n=>state(n)===key).length);}
    // Polling must not replace forms, lose focus, collapse menus or erase drafts.
    const shape=nodes=>JSON.stringify(nodes.map(n=>[n.id,n.name,n.address,n.configuredAddress,n.seenIP,n.addressSource,n.revoked,n.needsUpgrade]));
    if(previous&&shape(filtered())!==shape(filtered(previous)))renderCards();
    const cards=new Map(Array.from(root.querySelectorAll('[data-node-card]'),card=>[card.dataset.nodeCard,card]));
    for(const node of data.nodes||[]) {
      const card=cards.get(node.id);if(!card)continue;
      const badge=card.querySelector('[data-node-state]');badge.textContent=stateText(node);badge.dataset.state=state(node);
      card.querySelector('[data-fleet-core]').textContent=state(node)==='pending'?tr('等待接入','Awaiting connection'):t(node.status?.running?'running':'stopped');card.querySelector('[data-fleet-sync]').textContent=syncText(node);card.querySelector('[data-fleet-seen]').textContent=formatTime(node.lastSeen);
      const usage=traffic(node);card.querySelector('[data-fleet-traffic]').textContent=bytes(usage.up+usage.down+usage.legacy);card.querySelector('[data-fleet-directions]').textContent=`${bytes(usage.up)} / ${bytes(usage.down)}`;card.querySelector('[data-fleet-version]').textContent=node.status?.version||'—';
      const primary=card.querySelector('.primary-btn');primary.textContent=state(node)==='pending'?tr('获取接入命令','Get enrollment command'):tr('管理节点','Manage node');if(!primary.hasAttribute('aria-busy'))primary.disabled=!!node.revoked;
    }
    updateTasks();
  }
  return {render,update,output,open:go,add:addServer,preview:previewSubscription,current:()=>ui.tab,tabs:hub=>tabGroups[hub]||tabGroups.fleet};
};
