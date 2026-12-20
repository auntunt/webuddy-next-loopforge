function reqIcon(name,size=13){
  return `<svg class="agent-icon harness-icon" data-icon="${name}" width="${size}" height="${size}" aria-hidden="true"></svg>`;
}
function hydrateReqIcons(root){
  if(root)window.AgentFlowHarnessIcons?.hydrate?.(root);
}
function reqDescription(){
  return ($('#chatInput')?.value||'').trim();
}
function projectTAPDReady(project){
  project=project||currentProject();
  if(!project)return false;
  if(!(project.tapdWorkspaceId||'').trim()||!(project.tapdIterationId||'').trim())return false;
  const cfg=state.data.syncConfig||{};
  if((cfg.tapdMcpUrl||'').trim())return true;
  return (state.data.mcpServers||[]).some(s=>{
    if(s.scope==='project'&&s.projectId&&s.projectId!==project.id)return false;
    const market=String(s.marketId||'');
    if(market==='70'||market==='tapd')return true;
    return /tapd/i.test(`${s.id||''} ${s.name||''} ${s.url||''}`);
  });
}
function issueCanPushTAPD(issue){
  if(!issue||trackerRefOf(issue)||(issue.tapdId||'').trim())return false;
  return projectTAPDReady((state.data.projects||[]).find(p=>p.id===issue.projectId)||currentProject());
}
function reqProjectRepositories(){
  const project=currentProject();
  return (state.data.repositories||[]).filter(r=>r.projectId===project?.id);
}
function fillReqRepository(){
  const host=$('#reqRepository');
  if(!host)return;
  const repos=reqProjectRepositories();
  const defId=currentProject()?.defaultRepositoryId||'';
  const picked=repos.find(r=>r.id===defId)||repos[0]||null;
  host.dataset.ids=JSON.stringify(picked?[picked.id]:[]);
  renderReqRepositoryPicker();
}
function selectedReqRepositoryIds(){
  const host=$('#reqRepository');
  if(host){
    try{
      const ids=JSON.parse(host.dataset.ids||'[]');
      if(Array.isArray(ids))return ids;
    }catch{}
  }
  const def=currentProject()?.defaultRepositoryId;
  return def?[def]:[];
}
function selectedReqRepositoryId(){
  return selectedReqRepositoryIds()[0]||'';
}
function fillReqWorkflow(preferred){
  const select=$('#reqWorkflow');
  if(!select)return;
  if(!(state.data?.workflows||[]).length&&typeof ensureWorkflowCatalogLoaded==='function'&&!fillReqWorkflow._loading){
    fillReqWorkflow._loading=true;
    ensureWorkflowCatalogLoaded().then(list=>{
      fillReqWorkflow._loading=false;
      if(Array.isArray(list)&&list.length&&requirementComposerOpen()){
        fillReqWorkflow(preferred);
        renderReqDelivery();
        renderReqFooter();
      }
    }).catch(()=>{fillReqWorkflow._loading=false});
  }
  const opts=runnableWorkflowOptions();
  const preferredId=String(preferred||select.value||'').trim();
  const fallback=defaultSOPForIssue({projectId:state.projectFilter,kind:'requirement'});
  const selected=opts.some(w=>w.id===preferredId)?preferredId:(opts.some(w=>w.id===fallback)?fallback:(opts[0]?.id||''));
  select.innerHTML=opts.map(w=>`<option value="${escapeHTML(w.id)}" ${w.id===selected?'selected':''}>${escapeHTML(w.name)}</option>`).join('')||'<option value="">暂无可选流程</option>';
  if(selected)select.value=selected;
  window.enhanceSelect?.(select)?.refresh?.();
}
function reqUsesSOP(){
  return state.reqDelivery!=='none'&&runnableWorkflowOptions().length>0;
}
function renderReqDelivery(){
  const hasSOP=runnableWorkflowOptions().length>0;
  const delivery=reqUsesSOP()?'sop':'none';
  $$('#reqDelivery [data-req-delivery]').forEach(btn=>{
    const on=btn.dataset.reqDelivery===delivery;
    btn.classList.toggle('is-on',on);
    btn.setAttribute('aria-checked',String(on));
    const ind=btn.querySelector('.req-choice-ind');
    if(ind)ind.innerHTML=on?reqIcon('check',11):'';
    if(btn.dataset.reqDelivery==='sop'){
      btn.disabled=!hasSOP;
      btn.classList.toggle('is-unavailable',!hasSOP);
    }
  });
  const hint=$('#reqDeliverySOPHint');
  if(hint)hint.textContent=hasSOP?'按选定的 SOP 流程跑，可手动或定时触发':'当前项目还没有可运行的 SOP';
  const field=$('#reqWorkflowField');
  if(field)field.hidden=delivery!=='sop';
  hydrateReqIcons($('#reqDelivery'));
}
function setReqDelivery(delivery){
  if(delivery==='sop'&&!runnableWorkflowOptions().length)return;
  state.reqDelivery=delivery==='none'?'none':'sop';
  renderReqDelivery();
  renderReqFooter();
  persistRequirementComposer();
}
function selectedReqWorkflowId(){
  return reqUsesSOP()?($('#reqWorkflow')?.value.trim()||''):'';
}
function selectedReqPlaybookId(){
  const wf=selectedReqWorkflowId();
  const books=projectPlaybooks(currentProject());
  const hit=books.find(b=>(b.bindings||[]).some(x=>x.workflowId===wf));
  return hit?.id||'';
}
function setReqRepositoryIds(ids){
  const host=$('#reqRepository');
  if(!host)return;
  const known=new Set(reqProjectRepositories().map(r=>r.id));
  host.dataset.ids=JSON.stringify([...new Set((ids||[]).filter(id=>known.has(id)))]);
  renderReqRepositoryPicker();
  persistRequirementComposer();
}
function renderReqRepositoryPicker(){
  const host=$('#reqRepository');
  if(!host)return;
  const project=currentProject();
  const repos=reqProjectRepositories();
  let selected=[];
  try{selected=JSON.parse(host.dataset.ids||'[]')}catch{selected=[]}
  const chosen=new Set(selected);
  const leftover=repos.filter(r=>!chosen.has(r.id));
  const removable=selected.length>1;
  const tags=selected.map(id=>{
    const name=escapeHTML(repos.find(item=>item.id===id)?.name||id);
    const def=id===project?.defaultRepositoryId?'<span class="req-chip-def">默认</span>':'';
    if(!removable)return `<span class="repo-picker-tag is-single">${name}${def}</span>`;
    return `<span class="repo-picker-tag">${name}${def}<button type="button" data-remove-req-repo="${escapeHTML(id)}" aria-label="移除 ${name}">×</button></span>`;
  }).join('');
  const empty=!repos.length?'<span class="req-help">未绑定仓库</span>':(!selected.length?'<span class="req-help">未选择仓库</span>':'');
  const add=leftover.length?`<select class="repo-picker-select" aria-label="添加仓库"><option value="">＋ 添加仓库</option>${leftover.map(r=>`<option value="${escapeHTML(r.id)}">${escapeHTML(r.name)}</option>`).join('')}</select>`:'';
  host.innerHTML=`<div class="repo-picker-field">${tags}${empty}${add}</div>`;
  host.querySelectorAll('[data-remove-req-repo]').forEach(b=>b.onclick=e=>{
    e.stopPropagation?.();
    setReqRepositoryIds(selected.filter(id=>id!==b.dataset.removeReqRepo));
  });
  const sel=host.querySelector('select');
  if(sel)sel.onchange=()=>{
    if(!sel.value)return;
    setReqRepositoryIds([...selected,sel.value]);
  };
  syncReqBaseBranch();
  renderReqRepoChip();
}
// 多仓库时渲染分仓分支输入框，不再静默置灰无法提示。
function syncReqBaseBranch(){
  const input=$('#reqBaseBranch'),hint=$('#reqBaseBranchHint'),multiHost=$('#reqMultiRepoBranches');
  const ids=selectedReqRepositoryIds();
  const preserved=typeof selectedReqRepositoryBranches==='function'?selectedReqRepositoryBranches():{};
  updateIssueBaseBranchInput(input,hint,ids);
  if(!input||!hint)return;
  input.title=hint.textContent||'';
  if(ids.length>1){
    const repos=typeof reqProjectRepositories==='function'?reqProjectRepositories():[];
    hint.textContent=`已选 ${ids.length} 个仓库（只选一个仓库时可指定分支）：请在下方分别为各仓库指定继续开发分支，留空则从各自主分支新建`;
    hint.hidden=false;
    if(multiHost){
      multiHost.hidden=false;
      multiHost.innerHTML=ids.map(id=>{
        const repo=repos.find(r=>r.id===id);
        const name=repo?.name||id;
        const val=preserved[id]||'';
        return `<div class="repository-branch-row" style="display:flex;align-items:center;gap:8px;margin-top:6px"><span style="font-size:12px;min-width:92px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${escapeHTML(name)}">${escapeHTML(name)}</span><input class="input" data-req-repo-branch="${escapeHTML(id)}" value="${escapeHTML(val)}" placeholder="从 ${escapeHTML(repo?.defaultBranch||'main')} 新建或填已有分支" autocomplete="off" style="flex:1;min-width:0;font-size:12px;padding:5px 8px"></div>`;
      }).join('');
      multiHost.querySelectorAll('[data-req-repo-branch]').forEach(el=>el.addEventListener('input',()=>persistRequirementComposer()));
    }
  }else{
    hint.textContent='';
    hint.hidden=true;
    if(multiHost){multiHost.hidden=true;multiHost.innerHTML=''}
  }
}
function selectedReqRepositoryBranches(){
  const ids=selectedReqRepositoryIds();
  if(ids.length===1){
    const branch=$('#reqBaseBranch')?.value.trim()||'';
    return branch?{[ids[0]]:branch}:{};
  }
  const out={};
  const multiHost=$('#reqMultiRepoBranches');
  if(multiHost){
    multiHost.querySelectorAll('[data-req-repo-branch]').forEach(el=>{
      const id=el.getAttribute('data-req-repo-branch')||'';
      const val=el.value.trim();
      if(id&&val&&ids.includes(id))out[id]=val;
    });
  }
  return out;
}
function selectedReqBaseBranch(){
  return selectedReqRepositoryIds().length===1?($('#reqBaseBranch')?.value.trim()||''):'';
}
function reqRepoNames(ids){
  const repos=reqProjectRepositories();
  const names=(ids||[]).map(id=>repos.find(r=>r.id===id)?.name||id);
  if(!names.length)return '未选择';
  return names.length===1?names[0]:`${names[0]} 等 ${names.length} 个`;
}
function renderReqRepoChip(){
  const chip=$('#reqRepoChip');
  if(!chip)return;
  chip.hidden=!reqProjectRepositories().length;
  const label=$('#reqRepoChipLabel');
  if(!label)return;
  const branch=selectedReqBaseBranch();
  label.innerHTML=`仓库 <b>${escapeHTML(reqRepoNames(selectedReqRepositoryIds()))}</b>${branch?` · ${escapeHTML(branch)}`:''}`;
}
function toggleReqRepoPopover(open){
  const pop=$('#reqRepoPopover');
  if(!pop)return;
  const next=open===undefined?pop.hidden:!!open;
  pop.hidden=!next;
  $('#reqRepoChip')?.classList.toggle('is-open',next);
  $('#reqRepoChipToggle')?.setAttribute('aria-expanded',String(next));
}
function renderReqContext(){
  const host=$('#reqRepository');
  if(host){
    if(reqProjectRepositories().length)fillReqRepository();
    else{host.dataset.ids='[]';renderReqRepositoryPicker()}
  }
  renderReqRepoChip();
  fillReqWorkflow();
  renderReqDelivery();
}
function reqFooterNote(){
  return reqUsesSOP()?'可直接「创建并立即启动」开始执行，也可先去对话澄清或「仅保存草稿」':'当前不绑定自动化流程，定时任务也不会自动认领；以后想执行可在详情里选择';
}
function renderReqFooter(){
  const creatingMode=state.reqCreating||'';
  const creating=!!creatingMode;
  const reason=reqDescription()?'':'先写一句需求';
  const useSOP=reqUsesSOP();
  const create=$('#reqCreate'),chat=$('#reqCreateChat'),start=$('#reqCreateAndStart');
  if(create){
    create.disabled=creating||!!reason;
    create.title=reason||'仅保存为需求草稿，暂不启动执行';
    create.innerHTML=creatingMode==='issue'?'<span class="req-spin" aria-hidden="true"></span>正在保存…':'仅保存草稿';
  }
  if(chat){
    chat.disabled=creating||!!reason;
    chat.title=reason||'建单后打开 AI 工作台，新对话里已 @ 这个需求';
    chat.classList.toggle('primary',!useSOP);
    chat.classList.toggle('ghost',useSOP);
    chat.innerHTML=creatingMode==='chat'?'<span class="req-spin" aria-hidden="true"></span>正在创建…':`${reqIcon('chat')}创建并去对话澄清`;
  }
  if(start){
    start.hidden=!useSOP;
    start.disabled=creating||!!reason||!useSOP;
    start.title=reason||'创建需求并立即启动执行';
    start.innerHTML=creatingMode==='start'?'<span class="req-spin" aria-hidden="true"></span>正在启动…':`${window.wbIcon?wbIcon('play',13):''} 创建并立即启动`;
  }
  const note=$('#reqComposerHint');
  if(note)note.textContent=reqFooterNote();
  hydrateReqIcons($('#reqFooter'));
}
function renderReqTarget(){
  const tapdReady=projectTAPDReady();
  if(state.reqTarget==='tapd'&&!tapdReady)state.reqTarget='local';
  const target=state.reqTarget||'local';
  $$('#reqTarget [data-req-target]').forEach(btn=>{
    const on=btn.dataset.reqTarget===target;
    btn.classList.toggle('is-on',on);
    btn.setAttribute('aria-checked',String(on));
    const ind=btn.querySelector('.req-choice-ind');
    if(ind)ind.innerHTML=on?reqIcon('check',11):'';
    if(btn.dataset.reqTarget==='tapd'){
      btn.disabled=!tapdReady;
      btn.hidden=!tapdReady;
      btn.classList.toggle('is-unavailable',!tapdReady);
    }
  });
  const field=$('#reqTarget')?.closest('.req-field');
  if(field)field.hidden=!tapdReady;
  const hint=$('#reqTargetTAPDHint');
  if(hint)hint.textContent=tapdReady?'先在平台建单，再同步到 TAPD':'未配置';
  hydrateReqIcons($('#reqTarget'));
}
function setReqTarget(target){
  if(target==='tapd'&&!projectTAPDReady())return;
  state.reqTarget=target==='tapd'?'tapd':'local';
  renderReqTarget();
  persistRequirementComposer();
}
function updateReqCharCount(){
  const count=$('#reqCharCount'),len=($('#chatInput')?.value||'').length;
  if(count)count.textContent=len?`${len} 字`:'';
}
function onReqDescriptionInput(){
  updateReqCharCount();
  renderReqFooter();
  persistRequirementComposer();
}
function onReqBaseBranchInput(){
  renderReqRepoChip();
  persistRequirementComposer();
}
function requirementComposerOpen(){
  return !!$('#requirementModal')?.classList.contains('open');
}
function requirementComposerBusy(){
  return !!state.reqCreating;
}
function requirementComposerDirty(){
  return requirementComposerBusy()||!!reqDescription();
}
function reqDraftOwnerKey(){
  const tid=String(state.data?.activeTenantId||state.currentUser?.tenantId||'default');
  const aid=String(state.data?.activeAccountId||state.currentUser?.accountId||state.currentUser?.username||'default');
  const uid=state.currentUser&&!state.currentUser.isGuest?String(state.currentUser.id||''):'guest';
  return `${tid}::${aid}::${uid}`;
}
function reqDraftStorageKey(pid){
  const projectId=String(pid||currentProject()?.id||'__none__');
  return `agentflow.requirementComposer.v2.${reqDraftOwnerKey()}.${projectId}`;
}
function persistRequirementComposer(forceClosed=false){
  const modal=$('#requirementModal');
  if(!modal)return;
  const isOpen=!forceClosed&&requirementComposerOpen();
  const hasContent=!!reqDescription()||!!selectedReqBaseBranch();
  if(!isOpen&&!hasContent){
    clearRequirementComposer();
    return;
  }
  const projectId=currentProject()?.id||'';
  const owner=typeof reqDraftOwnerKey==='function'?reqDraftOwnerKey():'default::default::guest';
  const storageKey=typeof reqDraftStorageKey==='function'?reqDraftStorageKey(projectId):'agentflow.requirementComposer';
  const draft={
    open:isOpen,
    owner,
    tenantId:String(state.data?.activeTenantId||state.currentUser?.tenantId||'default'),
    accountId:String(state.data?.activeAccountId||state.currentUser?.accountId||state.currentUser?.username||'default'),
    projectId,
    input:$('#chatInput')?.value||'',
    target:state.reqTarget||'local',
    delivery:reqUsesSOP()?'sop':'none',
    repoIds:selectedReqRepositoryIds(),
    baseBranch:selectedReqBaseBranch(),
    workflowId:selectedReqWorkflowId(),
    playbookId:selectedReqPlaybookId(),
    updatedAt:Date.now(),
  };
  try{localStorage.setItem(storageKey,JSON.stringify(draft))}catch{}
  try{sessionStorage.setItem('agentflow.requirementComposer',JSON.stringify(draft))}catch{}
}
function clearRequirementComposer(pid){
  const projectId=String(pid||currentProject()?.id||'');
  const key=typeof reqDraftStorageKey==='function'?reqDraftStorageKey(projectId):'';
  if(key)try{localStorage.removeItem(key)}catch{}
  try{localStorage.removeItem('webuddy.reqDraft.'+(projectId||'__default__'))}catch{}
  try{sessionStorage.removeItem('agentflow.requirementComposer')}catch{}
}
function resetRequirementComposer(){
  Object.assign(state,{reqCreating:'',reqTarget:'local',reqDelivery:'sop'});
  ['#reqBaseBranch','#chatInput'].forEach(id=>{const el=$(id);if(el)el.value=''});
  renderReqContext();
  renderReqTarget();
  updateReqCharCount();
  renderReqFooter();
}
function readRequirementComposerDraft(pid){
  const projectId=String(pid||currentProject()?.id||'');
  const owner=reqDraftOwnerKey();
  const key=reqDraftStorageKey(projectId);
  try{
    const sRaw=JSON.parse(sessionStorage.getItem('agentflow.requirementComposer')||'null');
    if(sRaw&&typeof sRaw==='object'){
      const ownerOk=!sRaw.owner||sRaw.owner===owner;
      const projOk=(!sRaw.projectId&&sRaw.open===false)||(Boolean(projectId)&&sRaw.projectId===projectId);
      if(ownerOk&&projOk)return sRaw;
    }
  }catch{}
  try{
    const raw=JSON.parse(localStorage.getItem(key)||'null');
    if(raw&&typeof raw==='object'&&raw.owner===owner&&raw.projectId===projectId)return raw;
  }catch{}
  return null;
}
function applyRequirementComposerDraft(raw){
  state.reqTarget=raw.target==='tapd'?'tapd':'local';
  state.reqDelivery=raw.delivery==='none'?'none':'sop';
  renderReqContext();
  if(Array.isArray(raw.repoIds))setReqRepositoryIds(raw.repoIds);
  const baseBranch=$('#reqBaseBranch');if(baseBranch)baseBranch.value=baseBranch.disabled?'':(raw.baseBranch||'');
  renderReqRepoChip();
  fillReqWorkflow(raw.workflowId||raw.playbookId);
  renderReqDelivery();
  const input=$('#chatInput');if(input)input.value=raw.input||'';
  renderReqTarget();
  updateReqCharCount();
  renderReqFooter();
}
function restoreRequirementComposer(){
  const raw=readRequirementComposerDraft();
  if(!raw?.open)return false;
  applyRequirementComposerDraft(raw);
  $('#requirementModal').classList.add('open');
  persistRequirementComposer();
  return true;
}
async function closeRequirementComposer(){
  if(requirementComposerBusy())return toast('正在建单，请稍候');
  persistRequirementComposer(true);
  $('#requirementModal').classList.remove('open');
}
function openRequirementWizard(){
  if(!(state.data.projects||[]).length){switchView('projects');return toast('请先创建项目')}
  if(requirementComposerOpen()){
    setTimeout(()=>$('#chatInput')?.focus(),0);
    return;
  }
  resetRequirementComposer();
  const saved=readRequirementComposerDraft();
  if(saved&&(saved.input||saved.baseBranch)){
    applyRequirementComposerDraft(saved);
  }
  $('#requirementModal').classList.add('open');
  persistRequirementComposer();
  setTimeout(()=>$('#chatInput').focus(),0);
}
function parseClarifyPayload(data){
  if(data?.parsed && typeof data.parsed==='object') return normalizeClarifyParsed(data.parsed);
  const raw=typeof data?.result==='string'?data.result:(typeof data==='string'?data:JSON.stringify(data||{}));
  try{return normalizeClarifyParsed(JSON.parse(raw))}catch{}
  const start=raw.indexOf('{'), end=raw.lastIndexOf('}');
  if(start>=0&&end>start){try{return normalizeClarifyParsed(JSON.parse(raw.slice(start,end+1)))}catch{}}
  return {summary:'',questions:[],ready:false};
}
function normalizeClarifyParsed(parsed){
  const src=parsed&&typeof parsed==='object'?parsed:{};
  const questions=(Array.isArray(src.questions)?src.questions:[]).map((q,i)=>{
    if(typeof q==='string')return {id:`q${i+1}`,question:q,options:[]};
    const raw=Array.isArray(q?.options)?q.options:[];
    const recommended=raw.filter(o=>o&&typeof o==='object'&&o.recommended).map(clarifyOptionLabel).filter(Boolean);
    return {...q,question:String(q?.question||q?.prompt||''),options:clarifyQuestionOptions(q||{}),recommendedOptions:recommended.length?recommended:(q?.recommendedOptions||[])};
  }).filter(q=>q.question||(q.options||[]).length);
  return {...src, questions};
}
function clarifyToolLabel(tool){
  const name=String(tool||'').replace(/^mcp__agentflow_session__/,'');
  return ({Read:'读取',Grep:'搜索',Glob:'查找',MCP:'MCP',submit_clarification:'提交结论',submit_assistant_reply:'提交回复'})[name]||name||'操作';
}
function collectRequirementDraft(){
  const description=reqDescription();
  const lines=description.split('\n').map(l=>l.trim()).filter(Boolean);
  const first=lines[0]||'';
  let title=first;
  if(title.length>80){
    const clause=title.split(/[。；;]/).map(s=>s.trim()).find(s=>s.length>=4);
    title=clause&&clause.length<=80?clause:`${title.slice(0,78).trim()}…`;
  }
  return {title,description};
}
function rememberIssue(saved, prevId){
  if(!saved||!saved.id)return saved;
  if(!state.data.issues)state.data.issues=[];
  const prev=String(prevId||'').trim();
  if(prev&&saved.id!==prev){
    const oldIdx=state.data.issues.findIndex(i=>i.id===prev);
    if(oldIdx>=0)state.data.issues.splice(oldIdx,1);
  }
  const idx=state.data.issues.findIndex(i=>i.id===saved.id);
  if(idx>=0)state.data.issues[idx]=saved;else state.data.issues.unshift(saved);
  return saved;
}
async function pushExistingIssueToTAPD(issue){
  const updated=await api('/api/sync/create',{method:'POST',body:JSON.stringify({issueId:issue.id,target:'tapd'})});
  return rememberIssue(updated, issue.id);
}
async function pushIssueToTAPDFromDetail(issueId){
  if(!issueId)return;
  try{
    const current=(state.data.issues||[]).find(i=>i.id===issueId)||state.issueDetailData?.issue;
    if(!current)return toast('未找到工作项');
    if(!projectTAPDReady((state.data.projects||[]).find(p=>p.id===current.projectId)))return toast('当前项目未配置 TAPD，无法同步');
    const updated=await pushExistingIssueToTAPD(current);
    renderIssues();
    toast(`已在 TAPD 创建需求 ${updated.externalRef?.externalId||''}`,'ok');
    if(state.drawerOpen)openIssueDetail(updated.id);
  }catch(e){toast(e.message,'err')}
}
// createIssueFromChat 直接建单，不再在弹窗里澄清。mode 为 'chat' 时建单后打开
// AI 工作台的新对话，并 @ 这个需求，在对话里把需求聊清楚。
async function createIssueFromChat(target,mode){
  target=target||state.reqTarget||'local';
  const toChat=mode==='chat',toStart=mode==='start';
  if(target!=='local'&&target!=='tapd')return toast('请选择平台或 TAPD');
  const draft=collectRequirementDraft();
  if(!draft.description){$('#chatInput')?.focus();return toast('先写一句需求')}
  if(target==='tapd'&&!projectTAPDReady())return toast('当前项目未配置 TAPD');
  if(state.reqCreating)return toast('正在建单，请勿重复点击');
  const useSOP=reqUsesSOP();
  const workflowId=selectedReqWorkflowId();
  if(useSOP&&!workflowId)return toast('请选择 SOP，或改为不使用 SOP');
  state.reqCreating=toChat?'chat':(toStart?'start':'issue');
  renderReqFooter();
  const project=currentProject();
  const repoBranches=typeof selectedReqRepositoryBranches==='function'?selectedReqRepositoryBranches():{};
  const launchNow=Boolean(toStart&&useSOP&&workflowId);
  try{
    let issue=await api('/api/issues',{method:'POST',body:JSON.stringify({
      projectId:project?.id,
      status:'backlog',
      kind:'requirement',
      sopMode:useSOP?'':'none',
      workflowId,
      playbookId:selectedReqPlaybookId(),
      repositoryId:selectedReqRepositoryId(),
      repositoryIds:selectedReqRepositoryIds(),
      baseBranch:selectedReqBaseBranch(),
      repositoryBranches:Object.keys(repoBranches).length?repoBranches:undefined,
      assigneeUserId:Number(state.currentUser?.id)||0,
      title:draft.title||'新工作项',
      description:draft.description,
      priority:'medium',
      launchNow,
    })});
    rememberIssue(issue);
    let syncError='';
    if(target==='tapd'){
      try{issue=await pushExistingIssueToTAPD(issue)}catch(err){syncError=err.message}
    }
    let startedRunId=String(issue?.runId||'').trim();
    let dispatchError=String(issue?.launchError||'').trim();
    if(launchNow&&!startedRunId&&!dispatchError&&!issue?.launched){
      try{
        const task=await api(`/api/issues/${encodeURIComponent(issue.id)}/dispatch`,{method:'POST',body:JSON.stringify({workflowId})});
        startedRunId=task?.runId||'';
      }catch(err){
        dispatchError=err.message||'启动执行失败';
      }
    }
    if(launchNow&&(startedRunId||issue?.launched)){
      await Promise.all([refreshIssues(),refreshRuns(true)]).catch(()=>{});
    }
    state.reqCreating='';
    clearRequirementComposer();
    $('#requirementModal').classList.remove('open');
    resetRequirementComposer();
    renderIssues();
    if(dispatchError){
      toast(`需求已创建，但启动执行受阻：${dispatchError}（已为你打开需求，处理后可直接继续）`,'err');
      const needsClarify=/澄清|clarif/i.test(dispatchError);
      openIssueDetail(issue.id,needsClarify?'clarify':'sop');
      return;
    }
    if(syncError)toast('已在平台建单，TAPD 同步失败：'+syncError,'err');
    else if(startedRunId)toast('已创建需求并立即启动执行','ok');
    else if(target==='tapd')toast(`已创建需求并同步 TAPD ${issue.externalRef?.externalId||''}`,'ok');
    else toast(toChat?'已创建需求，在对话里继续澄清':(useSOP?'已保存为需求草稿（暂未启动），可在详情里触发 SOP 开始执行':'已保存为需求草稿（暂不自动执行）'),'ok');
    if(startedRunId)openRunFromId(startedRunId,{forceRuns:true});
    else if(toChat)openIssueInChat(issue);
    else openIssueDetail(issue.id);
  }catch(err){toast(err.message,'err')}
  finally{state.reqCreating='';renderReqFooter()}
}
