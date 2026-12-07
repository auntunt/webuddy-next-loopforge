function renderCatalogScopes(){
  const workflows=state.data?.workflows||[],agents=state.data?.agents||[];
  const sopProject=workflows.filter(w=>!catalogGeneric(w)&&catalogOwned(w.projectId)).length;
  const sopShared=workflows.filter(w=>!catalogGeneric(w)&&catalogShared(w.projectId,w.shared)).length;
  const sopGeneric=workflows.filter(w=>catalogGeneric(w)).length;
  const agentProject=agents.filter(a=>catalogOwned(a.projectId)).length;
  const agentShared=agents.filter(a=>catalogShared(a.projectId,a.shared)).length;
  const set=(id,n)=>{const el=document.querySelector(`[data-scope-count="${id}"]`);if(el)el.textContent=n};
  set('sop-project',sopProject);set('sop-shared',sopShared);set('sop-generic',sopGeneric);set('agent-project',agentProject);set('agent-shared',agentShared);
  document.querySelectorAll('[data-scope-for]').forEach(bar=>{
    const current=bar.dataset.scopeFor==='agent'?state.agentScope:state.sopScope;
    bar.querySelectorAll('[data-scope]').forEach(btn=>btn.classList.toggle('on',btn.dataset.scope===current));
  });
}
async function catalogItemFull(kind,id){
  return api(kind==='workflow'?`/api/workflows/${encodeURIComponent(id)}`:`/api/agents/${encodeURIComponent(id)}`);
}
function replaceCatalogItem(kind,saved){
  const list=kind==='workflow'?state.data.workflows:state.data.agents;
  const i=list.findIndex(x=>x.id===saved.id);
  if(i>=0)list[i]=saved;else list.unshift(saved);
  if(kind==='workflow'&&state.workflow?.id===saved.id)state.workflow=clone(saved);
  if(kind==='agent'&&state.selectedAgent===saved.id)state.selectedAgent=saved.id;
}
async function toggleShare(kind,id){
  const list=kind==='workflow'?state.data.workflows:state.data.agents;
  const item=list.find(x=>x.id===id);
  if(!item||!catalogOwned(item.projectId))return toast('只能共享本项目的内容');
  try{
    const full=await catalogItemFull(kind,id);
    if(!catalogOwned(full.projectId))return toast('只能共享本项目的内容');
    // Sharing a role also shares the project's skills bound to it, and a
    // shared skill is installed into every conversation, so name them first.
    // The list is reloaded: a skill may have been added since the page loaded.
    if(kind==='agent'&&!full.shared&&(full.skills||[]).length)state.data.skills=await api('/api/skills',{silent:true});
    const newlyShared=kind==='agent'&&!full.shared?(state.data.skills||[]).filter(s=>(full.skills||[]).includes(s.id)&&s.projectId===full.projectId&&!s.shared):[];
    if(newlyShared.length&&!(await afConfirm({title:'共享角色',message:`共享这个角色会同时共享它绑定的技能：${newlyShared.map(s=>s.name||s.id).join('、')}。${SHARED_SKILL_NOTICE}`,confirmText:'共享'})))return;
    const saved=await api(kind==='workflow'?'/api/workflows':'/api/agents',{method:'PUT',body:JSON.stringify({...full,shared:!full.shared})});
    replaceCatalogItem(kind,saved);
    if(kind==='agent'&&saved.shared){(state.data.rules||[]).forEach(item=>{if((saved.rules||[]).includes(item.id)&&item.projectId===saved.projectId)item.shared=true});(state.data.skills||[]).forEach(item=>{if((saved.skills||[]).includes(item.id)&&item.projectId===saved.projectId)item.shared=true})}
    kind==='workflow'?renderSOPCatalog():renderAgents();
    toast(saved.shared?'已共享，其他项目可在共享页看到':'已取消共享');
  }catch(e){toast(e.message)}
}
// --- 通用模板：依赖预检与复制 -------------------------------------------------
// Generic templates are platform blueprints. Their 发起 MR node needs a 工蜂 Git
// Token to push and a 工蜂 MCP to create the merge
// request, so the catalog surfaces that dependency before adoption.
const GENERIC_REQUIREMENT_CHECKS={
  'gongfeng-git-token':{label:'Git 访问令牌',hint:'按主机认证并推送工作分支。',fix:'settings',fixLabel:'去个人配置配置',check:()=>!!(userById(state.currentUser?.id)||{}).gitHttpCredentialsConfigured},
  'gongfeng-mcp':{label:'工蜂 MCP',hint:'调用工蜂接口创建 MR；未安装时复制出的 SOP 需安装后为「交付工程师」角色绑定。',fix:'mcp',fixLabel:'去能力资产添加',check:()=>gongfengMCPInstalled()},
  'tapd-mcp':{label:'TAPD MCP',hint:'把验收结论回写 TAPD；未安装时只产出待人工粘贴的说明。',fix:'mcp',fixLabel:'去能力资产添加',check:()=>tapdMCPInstalled()}
};
function gongfengMarketItem(){
  return (state.mcpMarket||[]).find(item=>(item.aliases||[]).includes('gongfeng')||/gongfeng/i.test(item.url||''))||null;
}
// With the catalog loaded, a market-installed row is recognised by its market
// ID or alias even when that ID does not mention the service. Rows without a
// market ID (custom MCPs) and installs made before the catalog loads fall back
// to name/URL matching. Kept self-contained: genericRequirementRows swallows
// errors, so a missing helper from another file would silently read as "not installed".
function projectMCPInstalled(market,pattern){
  const keys=market?[market.id,...(market.aliases||[])].map(key=>String(key||'').toLowerCase()).filter(Boolean):[];
  return (state.data?.mcpServers||[]).some(item=>{
    if(item.scope!=='project'||item.projectId!==state.projectFilter)return false;
    if(keys.length&&item.marketId&&keys.includes(String(item.marketId).toLowerCase()))return true;
    return pattern.test(`${item.name||''} ${item.url||''} ${item.marketId||''}`);
  });
}
function gongfengMCPInstalled(){return projectMCPInstalled(gongfengMarketItem(),/gongfeng|工蜂/i)}
function tapdMarketItem(){
  return (state.mcpMarket||[]).find(item=>(item.aliases||[]).includes('tapd')||/tapd/i.test(item.url||''))||null;
}
function tapdMCPInstalled(){return projectMCPInstalled(tapdMarketItem(),/tapd/i)}
function genericRequirementRows(w){
  return (w?.requirements||[]).map(req=>{
    const meta=GENERIC_REQUIREMENT_CHECKS[req.key]||{};
    let ok=false;
    try{ok=typeof meta.check==='function'?!!meta.check():false}catch(e){ok=false}
    return {key:req.key,label:req.label||meta.label||req.key,hint:req.hint||meta.hint||'',nodeId:req.nodeId||'',ok,fix:meta.fix||'',fixLabel:meta.fixLabel||'去处理'};
  });
}
function workflowNodeName(w,id){return (w?.nodes||[]).find(n=>n.id===id)?.name||id}
function genericRequirementChips(w){
  const rows=genericRequirementRows(w);
  if(!rows.length)return '';
  return `<div class="sop-requirements">${rows.map(r=>sopBadge(r.label,r.ok?'success':'warn',r.ok?'check':'alert',r.hint)).join('')}</div>`;
}
function sopResourceRequirements(w){
  const project=(state.data?.projects||[]).find(p=>p.id===(w?.projectId||state.projectFilter))||(state.data?.projects||[]).find(p=>p.id===state.projectFilter);
  const driver=((state.data?.sandboxes||[]).find(sb=>sb.id===w?.sandboxProfileId)||{}).driver||(/docker/i.test(w?.sandboxProfileId||'')?'docker':'');
  const usesRepo=(catalogGeneric(w)||(w?.tags||[]).some(t=>String(t).startsWith('generic-source:')))&&!!project?.defaultRepositoryId;
  const rows=[];
  if(usesRepo)rows.push({key:'run-repo',label:'GitHub 仓库（已绑定）',ok:true,hint:'使用项目已绑定的仓库。访问私有仓库或推送代码时需要在个人配置中配置 GitHub Token；未绑定仓库时可在任务工作区直接运行。'});
  if(driver==='docker')rows.push({key:'run-docker',label:'Docker',ok:state.data?.capabilities?.docker!==false,hint:state.data?.capabilities?.docker===false?'平台连不上 Docker，这个 SOP 现在跑不了。重新运行 scripts/install.sh 会自动安装并挂载 Docker。':'在隔离的 Docker 沙箱里运行，首次运行会构建镜像，需要几分钟。'});
  return rows;
}
function sopRunRequirements(w){
  const nodes=w?.nodes||[],user=userById(state.currentUser?.id)||{};
  const resources=sopResourceRequirements(w);
  if(catalogGeneric(w)||(w?.tags||[]).some(tag=>tag.startsWith('generic-source:')))return resources;
  const rows=[];
  const executorIds=nodes.filter(n=>n.type==='agent'&&!isPreviewBuildNode(n.id)).map(node=>{
    const role=(state.data?.agents||[]).find(a=>a.id===node.agentId);
    return role?.executorId||node.executorId||'codex';
  });
  if(w?.preview?.enabled)executorIds.push(workflowPreviewExecutor(w));
  const providers=new Set();
  for(const id of executorIds){
    const kind=(state.data?.executors||[]).find(e=>e.id===id)?.kind||id;
    if(['codebuddy','codex','claude','claude-code','opencode','cursor','agy','kimi','pi','dsh','zcode','gemini-cli','aider','cline','qwen-code','trae','copilot','amp','goose','windsurf','auggie','command-code','devin'].includes(kind))providers.add(kind==='claude'?'claude-code':kind);
  }
  const agentLabels={opencode:'OpenCode',cursor:'Cursor CLI',agy:'Antigravity',kimi:'Kimi Code',pi:'Pi',dsh:'DeepSeek Harness',zcode:'ZCode','gemini-cli':'Gemini CLI',aider:'Aider',cline:'Cline CLI','qwen-code':'Qwen Code',trae:'Trae CLI',copilot:'GitHub Copilot CLI',amp:'Sourcegraph Amp',goose:'Block Goose',windsurf:'Windsurf CLI',auggie:'Augment Code','command-code':'Command Code',devin:'Devin CLI'};
  for(const kind of providers){
    const known={codebuddy:['CodeBuddy','codeBuddyApiKey','codeBuddyApiKeyConfigured'],codex:['Codex','codexApiKey','codexApiKeyConfigured'],'claude-code':['Claude Code','claudeCodeApiKey','claudeCodeApiKeyConfigured']}[kind];
    const [label,field,flag]=known||[agentLabels[kind]||kind,'agentCli.'+kind,'agentCliConfigured'];
    if(!known){
      rows.push({key:'run-key-'+kind,field,fix:'settings',fixLabel:'去个人配置配置',label:label+' API Key',ok:!!user.agentCliCredentials?.[kind]?.apiKeyConfigured,hint:lfT('Agent 节点使用 '+label+'，请在个人配置里配置对应 API Key。','Agent nodes use '+label+'. Configure its API key in Settings.')});
      continue;
    }
    rows.push({key:'run-key-'+kind,field,fix:'settings',fixLabel:'去个人配置配置',label:label+' API Key',ok:!!user[flag]||!!window.AgentFlowAssistantModels?.catalog().engines?.find(engine=>engine.id===kind&&engine.configured),hint:lfT('Agent 节点使用 '+label+'，请在个人配置里配置对应 API Key。','Agent nodes use '+label+'. Configure its API key in Settings.')});
  }
  return [...rows,...resources];
}
function sopRunRequirementChips(w){
  const rows=sopRunRequirements(w);
  if(!rows.length)return '';
  return `<div class="sop-requirements" aria-label="运行条件">${rows.map(r=>sopBadge((r.ok?'':'需要 ')+r.label,r.ok?'success':'warn',r.ok?'check':'alert',r.hint)).join('')}</div>`;
}
// --- 流程模板卡片 -------------------------------------------------------------
// Each card exposes one primary action; the rest live in the ⋯ popover.
const SOP_HEALTH_TONES={'运行中':{tone:'info',icon:'lamp'},'待审批':{tone:'warn',icon:'user-hold'},'已闭环':{tone:'success',icon:'check'},'有阻塞':{tone:'error',icon:'alert'},'未闭环':{tone:'error',icon:'alert'},'从未运行':{tone:'neutral',icon:'circle'}};
function sopHealthTone(health){return SOP_HEALTH_TONES[health?.label]||{tone:'neutral',icon:'circle'}}
function sopBadge(label,tone,icon,title){
  const mark=icon==='lamp'?'<span class="sop-lamp" aria-hidden="true"><i></i></span>':icon?huiIcon(icon):'';
  return `<span class="sop-badge tone-${tone}"${title?` title="${escapeHTML(title)}"`:''}>${mark}<span class="sop-badge-label">${escapeHTML(label)}</span></span>`;
}
function sopHealthBadge(health){const {tone,icon}=sopHealthTone(health);return sopBadge(health?.label||'',tone,icon)}
function sopStatusBadge(w){
  if(catalogGeneric(w))return sopBadge('通用','accent','layers');
  if(w?.status==='published')return sopBadge('已发布','success','check');
  if(w?.status==='archived')return sopBadge('已归档','neutral','circle');
  return sopBadge('草稿','neutral','edit');
}
function sopCardHead(left,hint,right){return `<div class="sop-card-head"><div>${left}<span class="sop-card-hint">${escapeHTML(hint||'')}</span></div>${right}</div>`}
function sopCardTitle(w){return `<div class="sop-card-title"><span class="sop-card-tile">${huiIcon('workflow')}</span><h3 title="${escapeHTML(w.name)}">${escapeHTML(w.name)}</h3></div>`}
function sopCardPrimary(attr,id,label,icon='',title=''){return `<button type="button" class="sop-card-primary" ${attr}="${escapeHTML(id)}" data-hover-ink-control${title?` title="${escapeHTML(title)}"`:''}>${icon?huiIcon(icon):''}${escapeHTML(label)}</button>`}
function sopCardMoreButton(w){return `<button type="button" class="sop-card-more" data-sop-menu="${escapeHTML(w.id)}" data-hover-ink-control aria-haspopup="menu" aria-expanded="false" aria-label="更多操作" title="更多操作">${huiIcon('more-horizontal')}</button>`}
function sopRunKpis(m,liveCount){return `<div class="sop-kpis"><span><b>${m.totalRuns||0}</b>运行</span><span><b>${m.succeededRuns||0}</b>成功</span><span${m.failedRuns>0?' class="is-bad"':''}><b>${m.failedRuns||0}</b>失败</span><span><b>${liveCount}</b>进行中</span></div>`}
function sopRunCardBody(w,m,liveCount){
  const health=metricHealth(m,liveCount);
  return `${sopCardHead(sopHealthBadge(health),m.totalRuns?`${percent(m.successRate)} 成功率`:health.hint,sopStatusBadge(w))}${sopCardTitle(w)}<p>${escapeHTML(w.description||'暂无流程说明')}</p>${sopRunRequirementChips(w)}${sopRunKpis(m,liveCount)}`;
}
function projectSOPCard(w,m={},liveCount=0){
  const recent=formatTimestamp(m.lastRunAt);
  const meta=`${w.owner||'未分配负责人'} · v${w.version||1} · ${recent?`最近 ${recent}`:'尚未运行'}`;
  return `<article class="sop-card" data-sop="${escapeHTML(w.id)}" tabindex="0" role="button" aria-label="打开流程设计器：${escapeHTML(w.name)}">${sopRunCardBody(w,m,liveCount)}<div class="sop-card-foot"><span class="sop-card-meta" title="${escapeHTML(meta)}">${escapeHTML(meta)}</span>${sopCardPrimary('data-open-sop',w.id,'打开')}${sopCardMoreButton(w)}</div></article>`;
}
function sharedSOPCard(w,m={},liveCount=0){
  const from=!w.projectId?'平台':`来自 ${(state.data.projects||[]).find(p=>p.id===w.projectId)?.name||w.projectId}`;
  const meta=`${w.owner?`${w.owner} · `:''}v${w.version||1}`;
  return `<article class="sop-card" data-sop="${escapeHTML(w.id)}" tabindex="0" role="button" aria-label="打开流程设计器：${escapeHTML(w.name)}">${sopRunCardBody(w,m,liveCount)}<div class="sop-card-foot"><span class="sop-card-meta" title="${escapeHTML(`${from} · ${meta}`)}"><span class="sop-card-tag">${escapeHTML(from)}</span>${escapeHTML(meta)}</span>${sopCardPrimary('data-clone-workflow',w.id,'复制到本项目','copy')}</div></article>`;
}
function genericProjectCopy(w){return (state.data?.workflows||[]).find(x=>!catalogGeneric(x)&&x.projectId===state.projectFilter&&(x.tags||[]).includes(`generic-source:${w.id}`))}
function genericSOPCard(w){
  const nodes=w.nodes||[],agentCount=nodes.filter(n=>n.type==='agent').length,gates=nodes.filter(n=>n.type==='approval').length;
  const copy=genericProjectCopy(w);
  const primary=copy
    ?sopCardPrimary('data-open-sop',copy.id,'查看项目副本','eye')
    :sopCardPrimary('data-adopt-generic',w.id,'复制到本项目','copy','复制后归本项目所有、可自由修改，不再跟随平台更新');
  const tags=(w.tags||[]).filter(t=>!t.startsWith('generic-source:')).join(' · ')||'通用模板';
  return `<article class="sop-card generic" data-generic-id="${escapeHTML(w.id)}" tabindex="0" role="button" aria-label="使用通用模板：${escapeHTML(w.name)}">${sopCardHead(sopStatusBadge(w),'平台维护 · 与项目无关',sopBadge(`v${w.version||1}`,'neutral',''))}${sopCardTitle(w)}<p>${escapeHTML(w.description||'平台提供的通用流程模板')}</p>${sopRunRequirementChips(w)}${genericRequirementChips(w)}<div class="sop-kpis"><span><b>${nodes.length}</b>节点</span><span><b>${agentCount}</b>角色节点</span><span><b>${gates}</b>人工门禁</span><span><b>v${w.version||1}</b>版本</span></div><div class="sop-card-foot"><span class="sop-card-meta" title="${escapeHTML(`${w.owner||'平台'} · ${tags}`)}"><span class="sop-card-tag">${escapeHTML(w.owner||'平台')}</span>${escapeHTML(tags)}</span>${primary}${sopCardMoreButton(w)}</div></article>`;
}
function sopCatalogCard(w,metrics,live){
  if(catalogGeneric(w))return genericSOPCard(w);
  const m=metrics.get(w.id)||{},liveCount=live.filter(r=>r.workflowId===w.id).length;
  return catalogOwned(w.projectId)?projectSOPCard(w,m,liveCount):sharedSOPCard(w,m,liveCount);
}
// --- 流程模板卡片 · ⋯ 菜单 -----------------------------------------------------
const SOP_MENU_ACTIONS={
  share:{hook:'data-share-workflow',run:id=>toggleShare('workflow',id)},
  delete:{hook:'data-delete-workflow',run:id=>deleteWorkflow(id)},
  run:{hook:'data-run-generic',run:id=>openRunModal(id)},
  edit:{hook:'data-edit-generic',run:id=>openGenericTemplateEditor(id)}
};
function sopCardMenuItems(w){
  if(!w)return [];
  if(catalogGeneric(w))return [{action:'run',label:'直接运行',icon:'play'},...(isPlatformAdmin()?[{action:'edit',label:'编辑模板',icon:'edit'}]:[])];
  if(!catalogOwned(w.projectId))return [];
  return [{action:'share',label:w.shared?'取消共享':'共享给其他项目',icon:w.shared?'close':'arrow-up'},'-',{action:'delete',label:'删除',icon:'trash',danger:true}];
}
function sopCardMenuHTML(w){
  return sopCardMenuItems(w).map(item=>item==='-'?'<span class="sop-popover-sep" role="separator"></span>':`<button type="button" role="menuitem" tabindex="-1" class="issue-popover-item${item.danger?' danger':''}" data-sop-action="${item.action}" ${SOP_MENU_ACTIONS[item.action].hook}="${escapeHTML(w.id)}">${huiIcon(item.icon,'popover-icon')}${escapeHTML(item.label)}</button>`).join('');
}
let sopMenuPopover=null,sopMenuTrigger=null;
function ensureSOPMenuPopover(){
  if(sopMenuPopover)return sopMenuPopover;
  const menu=document.createElement('div');
  menu.id='sopActionPopover';
  menu.className='issue-action-popover sop-action-popover';
  menu.setAttribute('role','menu');
  menu.setAttribute('aria-label','SOP 更多操作');
  menu.hidden=true;
  document.body.appendChild(menu);
  menu.addEventListener('click',e=>{
    const item=e.target.closest('[data-sop-action]');if(!item)return;
    e.stopPropagation();
    const action=SOP_MENU_ACTIONS[item.dataset.sopAction],id=item.getAttribute(action?.hook||'');
    hideSOPCardMenu(true);
    if(action&&id)action.run(id);
  });
  menu.addEventListener('keydown',e=>{
    const items=[...menu.querySelectorAll('[role="menuitem"]')],i=items.indexOf(document.activeElement);
    if(e.key==='ArrowDown'||e.key==='ArrowUp'){
      e.preventDefault();
      const n=items.length,down=e.key==='ArrowDown';if(!n)return;
      items[i<0?(down?0:n-1):(i+(down?1:n-1))%n].focus();
    }
    else if(e.key==='Home'||e.key==='End'){e.preventDefault();items[e.key==='Home'?0:items.length-1]?.focus()}
    else if(e.key==='Escape'||e.key==='Tab'){e.preventDefault();e.stopPropagation();hideSOPCardMenu(true)}
  });
  document.addEventListener('click',e=>{
    if(menu.hidden||menu.contains(e.target)||e.target.closest?.('[data-sop-menu]'))return;
    hideSOPCardMenu();
  });
  document.addEventListener('keydown',e=>{if(e.key==='Escape'&&!menu.hidden)hideSOPCardMenu(true)});
  window.addEventListener('resize',()=>hideSOPCardMenu(),{passive:true});
  window.addEventListener('scroll',e=>{if(!menu.contains(e.target))hideSOPCardMenu()},{passive:true,capture:true});
  sopMenuPopover=menu;
  return menu;
}
function hideSOPCardMenu(restoreFocus=false){
  if(!sopMenuPopover||sopMenuPopover.hidden)return;
  const trigger=sopMenuTrigger;
  sopMenuPopover.hidden=true;
  sopMenuPopover.innerHTML='';
  sopMenuTrigger=null;
  trigger?.setAttribute('aria-expanded','false');
  if(restoreFocus&&trigger?.isConnected)trigger.focus({preventScroll:true});
}
function positionSOPCardMenu(){
  const menu=sopMenuPopover,trigger=sopMenuTrigger;if(!menu||!trigger)return;
  const r=trigger.getBoundingClientRect(),w=menu.offsetWidth||188,h=menu.offsetHeight||88;
  const left=Math.max(8,Math.min(r.right-w,window.innerWidth-w-8));
  let top=r.bottom+6;
  if(top+h>window.innerHeight-8)top=Math.max(8,r.top-h-6);
  menu.style.left=`${Math.round(left)}px`;
  menu.style.top=`${Math.round(top)}px`;
}
function showSOPCardMenu(trigger){
  const menu=ensureSOPMenuPopover();
  if(!menu.hidden&&sopMenuTrigger===trigger)return hideSOPCardMenu(true);
  hideSOPCardMenu();
  if(typeof hideIssueActionMenu==='function')hideIssueActionMenu();
  const w=(state.data?.workflows||[]).find(x=>x.id===trigger.dataset.sopMenu);
  const html=w?sopCardMenuHTML(w):'';
  if(!html)return;
  menu.innerHTML=html;
  window.AgentFlowHarnessIcons?.hydrate?.(menu);
  menu.hidden=false;
  sopMenuTrigger=trigger;
  trigger.setAttribute('aria-expanded','true');
  positionSOPCardMenu();
  menu.querySelector('[role="menuitem"]')?.focus({preventScroll:true});
}
// A metrics refresh replaces the card markup; keep an open menu attached to the new ⋯.
function syncSOPCardMenu(root){
  if(!sopMenuPopover||sopMenuPopover.hidden||sopMenuTrigger?.isConnected)return;
  const id=sopMenuTrigger?.dataset.sopMenu;
  const next=[...root.querySelectorAll('.sop-card:not(.is-leaving) [data-sop-menu]')].find(b=>b.dataset.sopMenu===id);
  if(!next)return hideSOPCardMenu();
  sopMenuTrigger=next;
  next.setAttribute('aria-expanded','true');
  positionSOPCardMenu();
}
// --- 流程模板卡片 · 动效 -------------------------------------------------------
// Cards enter once per reveal context (view activation + scope + filter + sort);
// content refreshes inside the same context only move cards whose slot changed.
const sopCatalogMotion=(()=>{
  const seen=new Set(),entering=new Map();
  const reduced=typeof window!=='undefined'&&typeof window.matchMedia==='function'?window.matchMedia('(prefers-reduced-motion: reduce)'):{matches:false};
  const now=()=>typeof performance!=='undefined'?performance.now():Date.now();
  const enterMs=550,stepMs=30,maxIndex=10;
  let activation=0,played=-1,context=null;
  const keyOf=el=>el.dataset.sop?`sop:${el.dataset.sop}`:el.dataset.genericId?`generic:${el.dataset.genericId}`:'';
  const liveCards=root=>[...root.querySelectorAll('.sop-card:not(.is-leaving)')];
  const visible=root=>root.getClientRects().length>0;
  function snapshot(root){
    const cards=new Map();
    if(!visible(root))return {cards,visible:false};
    liveCards(root).forEach(el=>{const key=keyOf(el);if(key)cards.set(key,{el,rect:el.getBoundingClientRect()})});
    return {cards,host:root.getBoundingClientRect(),visible:true};
  }
  function enter(el,key,index,elapsed=0){
    el.style.setProperty('--card-index',String(index));
    if(elapsed)el.style.animationDelay=`${Math.min(index,maxIndex)*stepMs-elapsed}ms`;
    el.classList.add('is-entering');
    el.addEventListener('animationend',function done(e){if(e.target!==el)return;el.classList.remove('is-entering');el.style.animationDelay='';entering.delete(key);el.removeEventListener('animationend',done)});
  }
  function flip(el,dx,dy){
    el.style.transition='none';
    el.style.transform=`translate(${dx}px, ${dy}px)`;
    requestAnimationFrame(()=>requestAnimationFrame(()=>{
      if(!el.isConnected)return;
      el.style.transition='transform .58s var(--hui-ease-flow), box-shadow .4s var(--hui-ease-flow), border-color .3s var(--hui-ease-flow)';
      el.style.transform='';
      setTimeout(()=>{if(!el.style.transform)el.style.transition=''},640);
    }));
  }
  function leave(root,before,keep){
    before.cards.forEach((prev,key)=>{
      if(keep.has(key))return;
      const ghost=prev.el;
      ghost.classList.remove('is-entering');
      ghost.classList.add('is-leaving');
      ghost.setAttribute('aria-hidden','true');
      ghost.setAttribute('inert','');
      ghost.removeAttribute('tabindex');
      Object.assign(ghost.style,{left:`${prev.rect.left-before.host.left}px`,top:`${prev.rect.top-before.host.top}px`,width:`${prev.rect.width}px`,height:`${prev.rect.height}px`,transform:'',transition:'',animationDelay:''});
      root.appendChild(ghost);
      const remove=()=>ghost.remove();
      ghost.addEventListener('animationend',remove,{once:true});
      setTimeout(remove,260);
    });
  }
  function play(root,before,revealKey){
    const ctx=`${activation}|${revealKey}`,replay=ctx!==context;
    context=ctx;
    if(replay){seen.clear();entering.clear()}
    // Cards left over from before the view was re-entered are not on screen to move from.
    if(played!==activation)before={cards:new Map(),visible:false};
    played=activation;
    const cards=liveCards(root);
    if(reduced.matches||!visible(root)){
      if(visible(root))cards.forEach(el=>seen.add(keyOf(el)));
      return;
    }
    const t=now(),keep=new Set(cards.map(keyOf));
    let index=0;
    cards.forEach(el=>{
      const key=keyOf(el),prev=before.visible?before.cards.get(key):null,running=entering.get(key);
      if(prev&&running&&t-running.start<enterMs+Math.min(running.index,maxIndex)*stepMs){
        enter(el,key,running.index,t-running.start);
      }else if(prev){
        entering.delete(key);
        const r=el.getBoundingClientRect(),dx=prev.rect.left-r.left,dy=prev.rect.top-r.top;
        if(Math.abs(dx)>.5||Math.abs(dy)>.5)flip(el,dx,dy);
      }else if(!seen.has(key)){
        entering.set(key,{start:t,index});
        enter(el,key,index++);
      }
      seen.add(key);
    });
    if(before.visible)leave(root,before,keep);
  }
  return {snapshot,play,reset(){activation++;seen.clear();entering.clear()},get reduced(){return reduced.matches}};
})();
function sopCatalogFocus(root){
  const el=document.activeElement;
  if(!el||!root.contains(el))return null;
  const card=el.closest('.sop-card');if(!card)return null;
  const part=el===card?'':el.matches('[data-sop-menu]')?'[data-sop-menu]':el.matches('.sop-card-primary')?'.sop-card-primary':'';
  return {sop:card.dataset.sop||'',generic:card.dataset.genericId||'',part};
}
function restoreSOPCatalogFocus(root,focus){
  if(!focus)return;
  const card=liveSOPCards(root).find(c=>(focus.sop&&c.dataset.sop===focus.sop)||(focus.generic&&c.dataset.genericId===focus.generic));
  (card&&focus.part?card.querySelector(focus.part):card)?.focus({preventScroll:true});
}
function liveSOPCards(root){return [...root.querySelectorAll('.sop-card:not(.is-leaving)')]}
function openSOPDesigner(id,missing='SOP 不存在或已删除'){
  const wf=(state.data.workflows||[]).find(x=>x.id===id);
  if(!wf)return toast(missing);
  state.workflow=clone(wf);state.selectedNode=null;renderWorkflowMeta();renderCanvas();renderProperties();switchView('flow');
}
const WB_SKILL_SCENES=[
  '全部场景',
  '需求澄清定型',
  '存量功能开发交付',
  '线上缺陷定位与速修',
  '架构减法与安全重构',
  '发版前独立体检',
];
const WB_CORE_BUILTIN_SKILLS={
  'pstack-recall-intake':{
    scene:'需求澄清定型',
    title:'需求澄清定型',
    desc:'先读知识库架构与业务状态图，把边界、影响面和验收标准问清楚再动手，避免返工。',
    order:1,
  },
  'pstack-verifiable-delivery':{
    scene:'存量功能开发交付',
    title:'存量功能开发交付',
    desc:'查改动影响 → 编码自测 → 真机页面验证 → 独立代码审查，端到端完成存量系统交付。',
    order:2,
  },
  'skill-systematic-debugging':{
    scene:'线上缺陷定位与速修',
    title:'线上缺陷定位与速修',
    desc:'先复现与定位根因，给出最小改动补丁，并补齐防回归验证后再提交。',
    order:3,
  },
  'pstack-subtract-refactor':{
    scene:'架构减法与安全重构',
    title:'架构减法与安全重构',
    desc:'扫描影响面并列出可安全拆删项，分步清理历史包袱，同时回归验证零降级。',
    order:4,
  },
  'pstack-prove-audit':{
    scene:'发版前独立体检',
    title:'发版前独立体检（只读）',
    desc:'不改代码，独立完成改动风险审查、核心页面真机回归与交付证据汇总。',
    order:5,
  },
};
const wbSkillUI={scene:'全部场景',selectedId:'',selectedNodeIdx:0,quickRunOpen:false,quickRunInput:'',running:false,showExtraTemplates:false,assetsCache:{},assetsLoading:{},activeAssetPath:''};

function ensureSkillAssetsLoaded(workflowId){
  if(!workflowId||wbSkillUI.assetsCache[workflowId]||wbSkillUI.assetsLoading[workflowId])return;
  wbSkillUI.assetsLoading[workflowId]=true;
  api(`/api/workflows/${encodeURIComponent(workflowId)}/skill-assets`,{silent:true})
    .then(res=>{
      wbSkillUI.assetsCache[workflowId]=Array.isArray(res?.files)?res.files:[];
      if(wbSkillUI.selectedId===workflowId)renderSOPCatalog();
    })
    .catch(()=>{wbSkillUI.assetsCache[workflowId]=[];})
    .finally(()=>{delete wbSkillUI.assetsLoading[workflowId];});
}

function skillDisplayName(w){
  return WB_CORE_BUILTIN_SKILLS[w?.id]?.title||w?.name||w?.id||'';
}
function skillDisplayDesc(w){
  return WB_CORE_BUILTIN_SKILLS[w?.id]?.desc||w?.description||'内化自 Pstack 研发规范的场景 Skill，支持只读预览与工作台口头调整。';
}
function classifySOPScene(w){
  if(WB_CORE_BUILTIN_SKILLS[w?.id])return WB_CORE_BUILTIN_SKILLS[w.id].scene;
  const hay=`${w?.id||''} ${w?.name||''} ${w?.description||''}`.toLowerCase();
  if(/debug|排障|缺陷|bug/.test(hay))return '线上缺陷定位与速修';
  if(/subtract|refactor|减法|重构/.test(hay))return '架构减法与安全重构';
  if(/prove|audit|dual.*review|只读|体检/.test(hay))return '发版前独立体检';
  if(/delivery|tdd|交付|开发/.test(hay))return '存量功能开发交付';
  if(/intake|recall|grill|澄清|需求/.test(hay))return '需求澄清定型';
  return '存量功能开发交付';
}
function unifiedSkillList(){
  const all=state.data?.workflows||[];
  const projectOwned=all.filter(w=>!catalogGeneric(w)&&catalogOwned(w.projectId));
  const teamShared=all.filter(w=>!catalogGeneric(w)&&catalogShared(w.projectId,w.shared));
  const coreBuiltins=all
    .filter(w=>catalogGeneric(w)&&!!WB_CORE_BUILTIN_SKILLS[w.id])
    .sort((a,b)=>(WB_CORE_BUILTIN_SKILLS[a.id]?.order||99)-(WB_CORE_BUILTIN_SKILLS[b.id]?.order||99));
  const extraBuiltins=all.filter(w=>catalogGeneric(w)&&!WB_CORE_BUILTIN_SKILLS[w.id]);
  const primary=[...projectOwned,...coreBuiltins,...teamShared];
  return {primary,extraBuiltins,allVisible:[...primary,...(wbSkillUI.showExtraTemplates?extraBuiltins:[])]};
}

function openSkillInWorkbench(w,mode='edit'){
  if(!w)return;
  const pid=state.projectFilter||w.projectId||'';
  const title=skillDisplayName(w);
  const nodes=w.nodes||[];
  const stageList=nodes.map((n,i)=>`${i+1}. ${n.name||n.id}${n.type==='approval'?'（人工拍板）':''}`).join(' → ');
  const prompt=mode==='run'
    ? `请按「${title}」（Skill ID: ${w.id}）的标准阶段执行以下任务：\n流程阶段：${stageList}\n\n任务目标：`
    : `我想口头调整项目 Skill「${title}」（ID: ${w.id}）。\n当前阶段：${stageList}\n\n请先帮我保留原有底线门禁，再按我的以下要求修改它的步骤或规则：\n- `;
  try{sessionStorage.setItem('webuddy.pendingSkillPrompt',prompt);}catch(_){}
  if(typeof switchView==='function')switchView('collaboration');
  const send=()=>{
    const frame=document.getElementById('chatNextFrame')||document.getElementById('collaborationFrame')||document.querySelector('iframe[src*="native-chat"]');
    try{
      frame?.contentWindow?.postMessage({type:'agentflow-chat-skill-prompt',projectId:pid,workflowId:w.id,workflowName:title,mode,prompt},location.origin);
    }catch(_){}
  };
  setTimeout(send,150);
  setTimeout(send,700);
  toast(mode==='run'?`已在工作台载入「${title}」，输入任务目标即可开始`:`已在工作台载入「${title}」，直接口头说明修改要求即可`,'ok');
}
window.openSkillInWorkbench=openSkillInWorkbench;

async function quickRunSkillNow(w,taskText){
  const text=String(taskText||'').trim();
  if(!text)return toast('请先写一句要执行的任务目标','err');
  if(!state.projectFilter)return toast('请先在顶部选择一个项目','err');
  const title=skillDisplayName(w);
  wbSkillUI.running=true;
  renderSOPCatalog();
  try{
    let wfId=w.id;
    if(catalogGeneric(w)){
      const existing=(state.data.workflows||[]).find(x=>!catalogGeneric(x)&&x.projectId===state.projectFilter&&((x.tags||[]).includes(`generic-source:${w.id}`)||x.name===title||x.name===w.name.replace(/^通用/,'')));
      if(existing){
        wfId=existing.id;
      }else{
        const cloned=await api(`/api/workflows/${encodeURIComponent(w.id)}/clone`,{
          method:'POST',
          body:JSON.stringify({id:uid('sop'),name:title.replace(/^通用/,''),owner:w.owner||'',projectId:state.projectFilter}),
        });
        state.data.workflows.unshift(cloned);
        wfId=cloned.id;
      }
    }
    const projRepos=(state.data?.repositories||[]).filter(r=>r.projectId===state.projectFilter);
    const defaultRepoId=projRepos[0]?.id||'';
    const issue=await api('/api/issues',{
      method:'POST',
      body:JSON.stringify({
        projectId:state.projectFilter,
        status:'backlog',
        kind:'requirement',
        workflowId:wfId,
        repositoryId:defaultRepoId,
        repositoryIds:defaultRepoId?[defaultRepoId]:[],
        title:text.slice(0,60),
        description:text,
        priority:'medium',
      }),
    });
    const task=await api(`/api/issues/${encodeURIComponent(issue.id)}/dispatch`,{
      method:'POST',
      body:JSON.stringify({workflowId:wfId}),
    });
    wbSkillUI.quickRunOpen=false;
    wbSkillUI.quickRunInput='';
    toast(`已按「${title}」启动执行`,'ok');
    await Promise.all([refreshIssues(),refreshRuns(true)]).catch(()=>{});
    if(task?.runId){
      openRunFromId(task.runId,{forceRuns:true});
    }else{
      openIssueDetail(issue.id,'sop');
    }
  }catch(err){
    toast(err?.message||'启动 Skill 失败','err');
  }finally{
    wbSkillUI.running=false;
    renderSOPCatalog();
  }
}

function skillSourceMeta(w){
  if(catalogGeneric(w)){
    return WB_CORE_BUILTIN_SKILLS[w.id]
      ? {label:'内置场景',cls:''}
      : {label:'扩展模板',cls:''};
  }
  if(catalogOwned(w.projectId))return {label:'本项目专属',cls:'ok'};
  return {label:'团队共享',cls:'info'};
}

function renderSkillPreviewPanel(unified){
  const sopCatalog=$('#sopCatalog');
  const allVisible=unified?.allVisible||[];
  if(!sopCatalog||!sopCatalog.parentElement)return allVisible;
  let host=$('#wbSkillPreviewHost');
  if(!host){
    host=document.createElement('div');
    host.id='wbSkillPreviewHost';
    host.style.cssText='margin-bottom:14px;display:flex;flex-direction:column;gap:12px';
    sopCatalog.parentElement.insertBefore(host,sopCatalog);
  }
  const sceneCounts={};
  allVisible.forEach(w=>{const sc=classifySOPScene(w);sceneCounts[sc]=(sceneCounts[sc]||0)+1;});
  const sceneBar=`<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">`
    +WB_SKILL_SCENES.map(sc=>{
      const cnt=sc==='全部场景'?allVisible.length:(sceneCounts[sc]||0);
      const on=wbSkillUI.scene===sc;
      return `<button type="button" class="button ${on?'primary':'ghost'} small" data-wb-skill-scene="${escapeHTML(sc)}" style="border-radius:999px">${escapeHTML(sc)}${cnt?` (${cnt})`:''}</button>`;
    }).join('')
    +`</div>`;

  const filtered=wbSkillUI.scene==='全部场景'?allVisible:allVisible.filter(w=>classifySOPScene(w)===wbSkillUI.scene);
  const pool=filtered.length?filtered:allVisible;
  let selected=pool.find(w=>w.id===wbSkillUI.selectedId)||pool[0]||null;
  if(selected)wbSkillUI.selectedId=selected.id;

  let previewHTML='';
  if(selected){
    const nodes=selected.nodes||[];
    if(wbSkillUI.selectedNodeIdx>=nodes.length)wbSkillUI.selectedNodeIdx=0;
    const activeNode=nodes[wbSkillUI.selectedNodeIdx]||null;
    const agents=state.data?.agents||[];
    const activeAgent=activeNode?agents.find(a=>a.id===activeNode.agentId):null;
    const scene=classifySOPScene(selected);
    const src=skillSourceMeta(selected);
    const gatesCount=nodes.filter(n=>n.type==='approval').length;
    const pipelineHTML=nodes.length
      ? `<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;padding:10px 12px;border-radius:10px;background:var(--bg-subtle,rgba(148,163,184,0.07));border:1px solid var(--line,#e2e8f0)">`
        +nodes.map((n,i)=>{
          const isAct=i===wbSkillUI.selectedNodeIdx;
          const isGate=n.type==='approval';
          const border=isAct?'var(--accent,#684ce9)':(isGate?'rgba(245,158,11,0.5)':'var(--line,#cbd5e1)');
          const bg=isAct?'color-mix(in srgb,var(--accent,#684ce9) 10%,var(--panel,#fff))':'var(--panel,#fff)';
          return `${i?'<span style="color:var(--muted,#94a3b8);font-weight:700">→</span>':''}`
            +`<button type="button" data-wb-skill-node="${i}" style="display:inline-flex;align-items:center;gap:6px;padding:5px 10px;border-radius:8px;border:1.5px solid ${border};background:${bg};color:var(--text,#191c1f);font-size:12px;font-weight:${isAct?'700':'500'};cursor:pointer">`
            +`<span style="opacity:.65">${i+1}</span><span>${escapeHTML(n.name||n.id)}</span>`
            +(isGate?'<span style="font-size:10.5px;padding:1px 5px;border-radius:999px;background:rgba(245,158,11,0.14);color:#b45309">人工拍板</span>':'')
            +`</button>`;
        }).join('')
        +`</div>`
      : `<div style="font-size:12.5px;color:var(--muted)">暂无阶段定义</div>`;

    const nodeDetailHTML=activeNode
      ? `<details style="margin-top:8px;padding:8px 12px;border-radius:8px;border:1px solid var(--line,#e2e8f0);background:var(--panel,#fff);font-size:12.5px;line-height:1.6">`
        +`<summary style="cursor:pointer;display:flex;align-items:center;justify-content:space-between;gap:8px;font-weight:600;list-style:none">`
        +`<span>阶段 ${wbSkillUI.selectedNodeIdx+1}：${escapeHTML(activeNode.name||activeNode.id)} <span style="font-weight:400;font-size:11.5px;color:var(--muted)">（点击展开阶段要求）</span></span>`
        +`<span style="font-size:11.5px;color:var(--muted)">${activeNode.type==='approval'?'人工确认门禁':(activeAgent?`执行角色：${escapeHTML(activeAgent.name)}`:'自动执行阶段')}</span>`
        +`</summary>`
        +`<div style="margin-top:6px;color:var(--muted,#475569);white-space:pre-wrap">${escapeHTML(String(activeNode.taskPrompt||activeAgent?.prompt||activeAgent?.description||'按本阶段标准产出交付物并完成校验。').slice(0,420))}</div>`
        +`</details>`
      : '';

    const quickRunHTML=wbSkillUI.quickRunOpen
      ? `<div style="margin-top:10px;display:flex;gap:8px;flex-wrap:wrap;align-items:center;padding:10px 12px;border-radius:10px;border:1px solid var(--accent,#684ce9);background:color-mix(in srgb,var(--accent,#684ce9) 5%,var(--panel,#fff))">`
        +`<input type="text" id="wbSkillQuickRunInput" value="${escapeHTML(wbSkillUI.quickRunInput)}" placeholder="输入本次任务目标（例如：给报销审批增加金额上限校验）" style="flex:1;min-width:240px;padding:7px 10px;border-radius:8px;border:1px solid var(--line,#cbd5e1);background:var(--panel,#fff);color:var(--text,#191c1f);font-size:13px">`
        +`<button type="button" class="button primary small" id="wbSkillQuickRunGo" ${wbSkillUI.running?'disabled':''}>${wbSkillUI.running?'启动中…':'立即启动'}</button>`
        +`<button type="button" class="button ghost small" id="wbSkillQuickRunChat">去工作台对话跑</button>`
        +`<button type="button" class="button ghost small" id="wbSkillQuickRunCancel">取消</button>`
        +`</div>`
      : '';

    ensureSkillAssetsLoaded(selected.id);
    const assetFiles=wbSkillUI.assetsCache[selected.id]||[];
    const nonMdAssets=assetFiles.filter(f=>f.path!=='SKILL.md');
    const scriptCount=nonMdAssets.filter(f=>f.kind==='script').length;
    const refCount=nonMdAssets.length-scriptCount;
    const activeAsset=nonMdAssets.find(f=>f.path===wbSkillUI.activeAssetPath)||null;
    const assetsHTML=nonMdAssets.length
      ? `<div style="margin-top:8px;padding:9px 12px;border-radius:8px;border:1px solid var(--line,#e2e8f0);background:var(--bg-subtle,rgba(148,163,184,0.05))">`
        +`<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:6px">`
          +`<span style="font-size:12px;font-weight:600;color:var(--text,#191c1f)">内化工具与资源包（运行时自动注入执行环境）</span>`
          +`<span style="font-size:11.5px;color:var(--muted)">${scriptCount} 个可执行脚本 · ${refCount} 份参考与剧本</span>`
        +`</div>`
        +`<div style="display:flex;gap:6px;flex-wrap:wrap">`
          +nonMdAssets.map(f=>{
            const on=activeAsset&&activeAsset.path===f.path;
            const kindTag=f.kind==='script'?'脚本':(f.kind==='playbook'?'剧本':'参考');
            const border=on?'var(--accent,#684ce9)':(f.kind==='script'?'rgba(16,185,129,0.45)':'var(--line,#cbd5e1)');
            const bg=on?'color-mix(in srgb,var(--accent,#684ce9) 10%,var(--panel,#fff))':'var(--panel,#fff)';
            return `<button type="button" data-wb-skill-asset="${escapeHTML(f.path)}" style="display:inline-flex;align-items:center;gap:5px;padding:3px 9px;border-radius:6px;border:1px solid ${border};background:${bg};color:var(--text,#191c1f);font-size:11.5px;cursor:pointer;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">`
              +`<span style="font-family:inherit;font-size:10.5px;padding:0 4px;border-radius:4px;background:${f.kind==='script'?'rgba(16,185,129,0.14)':'rgba(148,163,184,0.16)'};color:${f.kind==='script'?'#047857':'var(--muted,#475569)'}">${kindTag}</span>`
              +`<span>${escapeHTML(f.path)}</span>`
              +`</button>`;
          }).join('')
        +`</div>`
        +(activeAsset
          ? `<div style="margin-top:8px;border-radius:8px;border:1px solid var(--line,#cbd5e1);background:var(--panel,#fff);overflow:hidden">`
            +`<div style="display:flex;align-items:center;justify-content:space-between;padding:6px 10px;border-bottom:1px solid var(--line,#e2e8f0);font-size:11.5px;color:var(--muted)">`
              +`<code style="color:var(--text,#191c1f)">${escapeHTML(activeAsset.path)}${activeAsset.executable?' (chmod +x)':''} · ${activeAsset.sizeBytes} B</code>`
              +`<button type="button" class="button ghost small" id="wbSkillCloseAsset" style="padding:2px 8px;font-size:11px">收起</button>`
            +`</div>`
            +`<pre style="margin:0;padding:10px 12px;max-height:240px;overflow:auto;font-size:11.5px;line-height:1.5;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;white-space:pre-wrap;word-break:break-word;color:var(--text,#191c1f)">${escapeHTML(String(activeAsset.content||'').slice(0,8000))}</pre>`
            +`</div>`
          : '')
        +`</div>`
      : '';

    previewHTML=`<section style="padding:16px 18px;border-radius:14px;border:1px solid var(--line,#e2e8f0);background:var(--panel,#fff)">`
      +`<div style="display:flex;align-items:flex-start;justify-content:space-between;gap:12px;flex-wrap:wrap;margin-bottom:10px">`
        +`<div style="min-width:0;flex:1">`
          +`<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">`
            +`<h3 style="margin:0;font-size:16px">${escapeHTML(skillDisplayName(selected))}</h3>`
            +`<span class="wb-badge info">${escapeHTML(scene)}</span>`
            +`<span class="wb-badge ${src.cls}">${escapeHTML(src.label)}</span>`
            +`<span style="font-size:12px;color:var(--muted)">${nodes.length} 阶段 · ${gatesCount} 处人工拍板</span>`
          +`</div>`
          +`<p style="margin:5px 0 0;font-size:12.5px;color:var(--muted,#475569);line-height:1.5">${escapeHTML(skillDisplayDesc(selected))}</p>`
        +`</div>`
        +`<div style="display:flex;gap:8px;flex-wrap:wrap;align-items:center">`
          +`<button type="button" class="button primary small" id="wbSkillToggleQuickRun">${window.wbIcon?wbIcon('play',13):''}用此流程立即执行</button>`
          +`<button type="button" class="button ghost small" id="wbSkillEditInChat">在工作台口头调整</button>`
          +`<button type="button" class="button ghost small" id="wbSkillOpenRawCanvas" style="color:var(--muted)">配置底层画布</button>`
        +`</div>`
      +`</div>`
      +pipelineHTML
      +nodeDetailHTML
      +assetsHTML
      +quickRunHTML
      +`</section>`;
  }

  host.innerHTML=sceneBar+previewHTML;
  host.querySelectorAll('[data-wb-skill-scene]').forEach(btn=>btn.onclick=()=>{
    wbSkillUI.scene=btn.dataset.wbSkillScene;
    wbSkillUI.selectedNodeIdx=0;
    renderSOPCatalog();
  });
  host.querySelectorAll('[data-wb-skill-node]').forEach(btn=>btn.onclick=()=>{
    wbSkillUI.selectedNodeIdx=Number(btn.dataset.wbSkillNode||0);
    renderSOPCatalog();
  });
  host.querySelectorAll('[data-wb-skill-asset]').forEach(btn=>btn.onclick=()=>{
    const p=btn.dataset.wbSkillAsset||'';
    wbSkillUI.activeAssetPath=wbSkillUI.activeAssetPath===p?'':p;
    renderSOPCatalog();
  });
  host.querySelector('#wbSkillCloseAsset')?.addEventListener('click',()=>{
    wbSkillUI.activeAssetPath='';
    renderSOPCatalog();
  });
  host.querySelector('#wbSkillEditInChat')?.addEventListener('click',()=>openSkillInWorkbench(selected,'edit'));
  host.querySelector('#wbSkillToggleQuickRun')?.addEventListener('click',()=>{
    wbSkillUI.quickRunOpen=!wbSkillUI.quickRunOpen;
    renderSOPCatalog();
    if(wbSkillUI.quickRunOpen)setTimeout(()=>$('#wbSkillQuickRunInput')?.focus(),20);
  });
  host.querySelector('#wbSkillOpenRawCanvas')?.addEventListener('click',()=>{
    if(!selected)return;
    if(catalogGeneric(selected))openGenericTemplateModal(selected.id);
    else openSOPDesigner(selected.id);
  });
  const qrInput=host.querySelector('#wbSkillQuickRunInput');
  if(qrInput)qrInput.oninput=e=>{wbSkillUI.quickRunInput=e.target.value;};
  host.querySelector('#wbSkillQuickRunGo')?.addEventListener('click',()=>quickRunSkillNow(selected,wbSkillUI.quickRunInput));
  host.querySelector('#wbSkillQuickRunChat')?.addEventListener('click',()=>openSkillInWorkbench(selected,'run'));
  host.querySelector('#wbSkillQuickRunCancel')?.addEventListener('click',()=>{wbSkillUI.quickRunOpen=false;renderSOPCatalog();});
  return filtered;
}

function wbSkillCard(w,metrics){
  const nodes=w.nodes||[];
  const gates=nodes.filter(n=>n.type==='approval').length;
  const m=metrics.get(w.id)||{};
  const src=skillSourceMeta(w);
  const scene=classifySOPScene(w);
  const active=w.id===wbSkillUI.selectedId;
  const attr=catalogGeneric(w)?`data-generic-id="${escapeHTML(w.id)}"`:`data-sop="${escapeHTML(w.id)}"`;
  const borderStyle=active
    ?'border-color:var(--accent,#684ce9);box-shadow:0 0 0 1px color-mix(in srgb,var(--accent,#684ce9) 28%,transparent);background:color-mix(in srgb,var(--accent,#684ce9) 4%,var(--panel,#fff))'
    :'';
  return `<article class="sop-card" tabindex="0" ${attr} style="cursor:pointer;min-height:auto;padding:14px 16px;display:flex;flex-direction:column;gap:8px;${borderStyle}">`
    +`<div style="display:flex;align-items:flex-start;justify-content:space-between;gap:8px">`
      +`<strong style="font-size:14.5px;line-height:1.35;color:var(--text,#191c1f)">${escapeHTML(skillDisplayName(w))}</strong>`
      +`<span class="wb-badge ${src.cls}" style="flex-shrink:0">${escapeHTML(src.label)}</span>`
    +`</div>`
    +`<p style="margin:0;font-size:12.5px;line-height:1.55;color:var(--muted,#475569)">${escapeHTML(skillDisplayDesc(w))}</p>`
    +`<div style="margin-top:auto;padding-top:6px;display:flex;align-items:center;justify-content:space-between;gap:8px;font-size:11.5px;color:var(--muted,#64748b);border-top:1px solid var(--line,#eef2f6)">`
      +`<span>${escapeHTML(scene)}</span>`
      +`<span>${nodes.length} 阶段${gates?` · ${gates} 处人工拍板`:''}${m.totalRuns?` · 已跑 ${m.totalRuns} 次`:''}</span>`
    +`</div>`
  +`</article>`;
}

function activateSOPCard(card){
  const id=card.dataset.genericId||card.dataset.sop;
  if(id){
    wbSkillUI.selectedId=id;
    wbSkillUI.selectedNodeIdx=0;
    renderSOPCatalog();
    $('#wbSkillPreviewHost')?.scrollIntoView?.({behavior:'smooth',block:'nearest'});
  }
}
function bindSOPCatalogEvents(root){
  if(root.dataset.sopEvents)return;
  root.dataset.sopEvents='1';
  root.addEventListener('click',e=>{
    const card=e.target.closest('.sop-card');
    if(!card||card.classList.contains('is-leaving'))return;
    const btn=e.target.closest('button');
    if(btn){
      e.stopPropagation();
      if(btn.dataset.sopMenu)return showSOPCardMenu(btn);
      hideSOPCardMenu();
      if(btn.dataset.openSop)openSOPDesigner(btn.dataset.openSop,'项目副本不存在或已删除');
      else if(btn.dataset.cloneWorkflow)cloneWorkflow(btn.dataset.cloneWorkflow);
      else if(btn.dataset.adoptGeneric)openGenericTemplateModal(btn.dataset.adoptGeneric);
      return;
    }
    hideSOPCardMenu();
    activateSOPCard(card);
  });
  root.addEventListener('keydown',e=>{
    if((e.key!=='Enter'&&e.key!==' ')||!e.target.matches?.('.sop-card:not(.is-leaving)'))return;
    e.preventDefault();
    hideSOPCardMenu();
    activateSOPCard(e.target);
  });
}
function renderGenericRequirementRows(w,executors,loading=false){
  const host=$('#genericTemplateRequirements');if(!host)return;
  const executorRows=executors?.map(ex=>({
    key:'run-executor',label:ex.name?`执行器 · ${ex.name}`:'执行器',ok:ex.configured,
    hint:ex.configured?'角色节点使用任务责任人的执行器配置。':ex.name?`配置运行此 SOP 所需的 ${ex.name}。`:'在个人配置中添加当前执行环境可用的执行器，即可运行角色节点。',
    fix:ex.configured?'':'settings',fixLabel:'配置执行器'
  }))??[{
    label:'执行器',status:loading?'检查中':'暂时无法检查',
    hint:loading?'正在检查任务责任人的执行器配置。':'请关闭后重新打开，重试执行器检查。'
  }];
  const rows=[...executorRows,...sopResourceRequirements(w),...genericRequirementRows(w)];
  host.innerHTML=rows.map(r=>`<div class="req-row ${r.status?'':r.ok?'ok':'missing'}"><span class="req-mark">${r.status?'…':r.ok?(window.wbIcon?wbIcon('check',12):''):'!'}</span><div><b>${escapeHTML(r.label)}</b><p>${escapeHTML(r.hint)}${r.nodeId?` · 节点「${escapeHTML(workflowNodeName(w,r.nodeId))}」`:''}</p></div><span class="req-state">${r.status||(r.ok?'已配置':'未配置')}</span>${r.fix?`<button type="button" class="button ghost small" data-fix-requirement="${escapeHTML(r.key)}">${escapeHTML(r.fixLabel)}</button>`:''}</div>`).join('')||`<div class="req-row ok"><span class="req-mark">${window.wbIcon?wbIcon('check',12):''}</span><div><b>无额外依赖</b><p>复制到本项目后即可直接运行。</p></div></div>`;
  host.querySelectorAll('[data-fix-requirement]').forEach(btn=>btn.onclick=()=>openGenericRequirementTarget(btn.dataset.fixRequirement));
}
async function openGenericTemplateEditor(id){
  const w=(state.data?.workflows||[]).find(x=>x.id===id&&catalogGeneric(x));
  if(!w)return toast('通用模板不存在或已下架');
  if(!isPlatformAdmin())return toast('只有平台管理员可以编辑通用模板');
  state.workflow=clone(w);state.selectedNode=null;markWorkflowClean();
  clearGenericTemplateAgents();
  renderWorkflowMeta();renderCanvas();renderProperties();switchView('flow');
  await refreshGenericWorkflowRoles();
}
let genericRequirementRequest=0;
async function openGenericTemplateModal(id){
  const w=(state.data?.workflows||[]).find(x=>x.id===id&&catalogGeneric(x));
  if(!w)return toast('通用模板不存在或已下架');
  state.genericTemplateId=id;
  $('#genericTemplateTitle').textContent=`使用「${w.name}」`;
  $('#genericTemplateIntro').textContent=w.description||'平台提供的通用流程模板，复制后归本项目所有。';
  const nodes=w.nodes||[],agentCount=nodes.filter(n=>n.type==='agent').length,gates=nodes.filter(n=>n.type==='approval').length;
  $('#genericTemplateStructure').innerHTML=`<span>${nodes.length} 个节点</span><span>${agentCount} 个角色节点</span><span>${gates} 个人工门禁</span>${nodes.some(n=>n.id==='mr')?'<span class="highlight">含「发起 PR」节点</span>':''}<span>复制=归本项目、可自由修改、不再跟随平台更新</span><span>直接运行=始终使用平台最新版</span>`;
  const request=++genericRequirementRequest,modal=$('#genericTemplateModal');
  const needsExecutor=agentCount>0||w.preview?.enabled;
  renderGenericRequirementRows(w,needsExecutor?null:[],true);
  modal.classList.add('open');
  if(!needsExecutor)return;
  try{
    const executors=await api(`/api/workflows/${encodeURIComponent(id)}/executor-requirements${projectQuery()}`,{silent:true});
    if(request===genericRequirementRequest&&modal.classList.contains('open'))renderGenericRequirementRows(w,executors);
  }catch{
    if(request===genericRequirementRequest&&modal.classList.contains('open'))renderGenericRequirementRows(w,null);
  }
}
function openGenericRequirementTarget(key){
  if(key==='run-executor'){
    $('#genericTemplateModal').classList.remove('open');
    return gotoCredential('executors');
  }
  const meta=GENERIC_REQUIREMENT_CHECKS[key];if(!meta)return;
  $('#genericTemplateModal').classList.remove('open');
  if(meta.fix==='mcp'){
    const query=key==='tapd-mcp'?'tapd':'gongfeng';
    state.mcpScope='project';state.mcpQuery=query;
    const input=$('#mcpMarketSearch');if(input)input.value=query;
    switchView('mcp');
    toast(query==='tapd'?'在「能力资产 › MCP」添加 TAPD MCP，添加后回到通用模板查看状态':'在「能力资产 › MCP」添加 Gongfeng MCP，添加后回到通用模板查看状态');
    return;
  }
  switchView('settings');
  toast('在「个人凭证」中配置后，重新打开通用模板即可看到最新状态');
}
async function adoptGenericTemplate(){
  const src=(state.data?.workflows||[]).find(w=>w.id===state.genericTemplateId&&catalogGeneric(w));
  if(!src)return toast('通用模板不存在或已下架');
  if(!state.projectFilter)return toast('请先在顶部选择一个项目');
  const button=$('#confirmGenericTemplate');button.disabled=true;button.textContent='复制中…';
  try{
    const copied=await api(`/api/workflows/${encodeURIComponent(src.id)}/clone`,{method:'POST',body:JSON.stringify({id:uid('sop'),name:src.name.replace(/^通用/,''),owner:src.owner||'',projectId:state.projectFilter})});
    state.data.workflows.unshift(copied);
    state.workflow=clone(copied);state.selectedNode=null;state.sopScope='project';markWorkflowClean();
    $('#genericTemplateModal').classList.remove('open');
    renderAll();switchView('flow');
    const missing=genericRequirementRows(copied).filter(r=>!r.ok);
    toast(missing.length?`已复制到本项目；${missing.length} 项运行依赖未配置（${missing.map(r=>r.label).join('、')}）`:'已复制到本项目，可直接修改和运行',missing.length?'':'ok');
  }catch(e){toast(e.message||'复制通用模板失败')}
  finally{button.disabled=false;button.textContent='复制到本项目'}
}
function renderSOPCatalog(){
  renderCatalogScopes();
  const unified=unifiedSkillList();
  const rawMetrics=Array.isArray(state.data.workflowMetrics)?state.data.workflowMetrics:[];
  const metrics=new Map(rawMetrics.map(m=>[m.workflowId,m]));
  const live=liveRuns();
  const all=[...metrics.values()],totalRuns=all.reduce((n,m)=>n+m.totalRuns,0),succeeded=all.reduce((n,m)=>n+m.succeededRuns,0),failed=all.reduce((n,m)=>n+m.failedRuns,0),active=live.length,tokens=all.reduce((n,m)=>n+m.totalTokens,0);
  if($('#sopOverview')){
    $('#sopOverview').innerHTML=`<div class="overview-metric primary"><span>本项目运行</span><b>${totalRuns}</b><small>${unified.allVisible.length} 条场景 Skill</small></div><div class="overview-metric success"><span>已闭环</span><b>${succeeded}</b><small>${totalRuns?percent(succeeded*100/totalRuns):'暂无运行'}</small></div><div class="overview-metric live"><span>进行中 / 待审批</span><b>${active}</b><small>实时更新 · 不含中断残留</small></div><div class="overview-metric danger${failed>0?' is-bad':''}"><span>失败运行</span><b>${failed}</b><small>${totalRuns?percent(failed*100/totalRuns):'0%'}</small></div><div class="overview-metric"><span>Token 消耗</span><b>${formatTokens(tokens)}</b><small>当前项目累计</small></div>`;
  }
  if($('#sopStats')){
    $('#sopStats').innerHTML=`<span class="issue-stat">${unified.allVisible.length} 场景 Skill</span>`;
  }
  const sopCatalog=$('#sopCatalog');
  if(!sopCatalog)return;
  bindSOPCatalogEvents(sopCatalog);
  const workflows=renderSkillPreviewPanel(unified);
  const before=sopCatalogMotion.snapshot(sopCatalog),focus=sopCatalogFocus(sopCatalog);
  sopCatalog.innerHTML=workflows.map(w=>wbSkillCard(w,metrics)).join('')||`<div class="empty-properties sop-empty"><b>当前场景下暂无 Skill，可切换「全部场景」或展开更多扩展模板。</b><div style="margin-top:10px"><button type="button" class="button ghost small" id="sopEmptyResetSceneBtn">查看全部场景</button></div></div>`;
  sopCatalog.querySelector('#sopEmptyResetSceneBtn')?.addEventListener('click',()=>{wbSkillUI.scene='全部场景';renderSOPCatalog()});
  let extraHost=$('#wbSkillExtraHost');
  if(!extraHost&&sopCatalog.parentElement){
    extraHost=document.createElement('div');
    extraHost.id='wbSkillExtraHost';
    extraHost.style.cssText='margin-top:14px;display:flex;align-items:center;justify-content:center';
    sopCatalog.parentElement.insertBefore(extraHost,sopCatalog.nextSibling);
  }
  if(extraHost){
    if(unified.extraBuiltins.length>0){
      extraHost.innerHTML=`<button type="button" class="button ghost small" id="wbSkillToggleExtra" style="color:var(--muted)">${wbSkillUI.showExtraTemplates?`收起扩展模板（当前已展开 ${unified.extraBuiltins.length} 项）`:`展开更多扩展模板 (${unified.extraBuiltins.length})`}</button>`;
      extraHost.querySelector('#wbSkillToggleExtra')?.addEventListener('click',()=>{
        wbSkillUI.showExtraTemplates=!wbSkillUI.showExtraTemplates;
        renderSOPCatalog();
      });
    }else{
      extraHost.innerHTML='';
    }
  }
  window.AgentFlowHarnessIcons?.hydrate?.(sopCatalog);
  sopCatalogMotion.play(sopCatalog,before,[state.projectFilter,wbSkillUI.scene,wbSkillUI.showExtraTemplates?'1':'0'].join('|'));
  restoreSOPCatalogFocus(sopCatalog,focus);
  syncSOPCardMenu(sopCatalog);
}
async function refreshWorkflowMetrics(){try{const opt={silent:true};const [metrics,runs]=await Promise.all([api('/api/workflow-metrics'+projectQuery(),opt),api('/api/runs',opt)]);state.data.workflowMetrics=metrics;state.data.runs=runs;updateApprovalBadge();renderSOPCatalog()}catch(e){toast(e.message)}}

