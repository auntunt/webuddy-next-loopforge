function webuddyMatchWaitingRunForReview(rev,waitingRuns){
  const list=waitingRuns||[];
  if(rev.runId){
    return list.find(wr=>wr.id===rev.runId)||null;
  }
  if(rev.issueId){
    const runIds=new Set((state.data.tasks||[]).filter(t=>t.issueId===rev.issueId&&t.runId).map(t=>t.runId));
    return list.find(wr=>runIds.has(wr.id))||null;
  }
  return null;
}
function webuddyReviewMatchForRun(r,issue,reviews){
  const list=Array.isArray(reviews)?reviews:[];
  const matched=list.filter(rev=>{
    if(rev.runId)return rev.runId===r.id;
    return Boolean(issue&&rev.issueId&&rev.issueId===issue.id);
  });
  if(!matched.length)return null;
  matched.sort((a,b)=>{
    const aDirect=a.runId===r.id?1:0,bDirect=b.runId===r.id?1:0;
    if(aDirect!==bDirect)return bDirect-aDirect;
    return (Date.parse(b.createdAt||'')||0)-(Date.parse(a.createdAt||'')||0);
  });
  return matched[0];
}
function webuddyReviewStaleInfo(r,rev){
  const nodeId=waitingNodeId(r);
  const nodes=r?.nodes||{};
  let latestGateTs=0;
  if(nodeId&&nodes[nodeId]?.startedAt){
    const ts=Date.parse(nodes[nodeId].startedAt);
    if(ts>latestGateTs)latestGateTs=ts;
  }
  Object.entries(nodes).forEach(([id,nr])=>{
    if(id===nodeId||!nr)return;
    const fin=Date.parse(nr.finishedAt||'');
    if(fin>latestGateTs)latestGateTs=fin;
  });
  const revTs=Date.parse(rev?.createdAt||'');
  const isStale=Boolean(latestGateTs>0&&revTs>0&&revTs<latestGateTs);
  return {isStale,latestGateTs,revTs};
}
function webuddyReviewBadgeMeta(rev){
  if(!rev)return {cls:'unknown',label:'待人工核对',tone:'neutral'};
  const eff=String(rev.effectiveStatus||'').toLowerCase();
  const hDec=String(rev.humanDecision||'').toLowerCase();
  const blockingLen=Array.isArray(rev.blocking)?rev.blocking.length:0;
  const verdict=String(rev.verdict||'').toLowerCase();
  if(eff==='merged'||rev.mergedAt){
    const label=(rev.deliveredPr&&rev.deliveredPr!=='local-delivered')?'已合并':'已交付';
    return {cls:'pass',label,tone:'pass'};
  }
  if(eff==='superseded'||rev.supersededBy){
    return {cls:'unknown',label:'已取代',tone:'neutral'};
  }
  if(eff==='changes_requested'||hDec==='request_changes'){
    return {cls:'fail',label:'已打回',tone:'fail'};
  }
  if(eff==='approved'||rev.humanSignedOff||hDec==='approve'){
    return {cls:'pass',label:'已签收',tone:'pass'};
  }
  if(eff==='fail'||verdict==='fail'||blockingLen>0){
    return {cls:'fail',label:blockingLen>0?`阻断 ${blockingLen} 项`:'阻断',tone:'fail'};
  }
  if(eff==='pass'||verdict==='pass'){
    return {cls:'pass',label:'AI 通过',tone:'pass'};
  }
  return {cls:'unknown',label:'待人工核对',tone:'neutral'};
}
function webuddyApprovalReviewHTML(r,issue,title){
  const rev=webuddyReviewMatchForRun(r,issue,state.webuddyReviews||[]);
  if(!rev){
    return `<div class="wb-finding-card wb-ap-review-box" style="margin-bottom:10px;border-style:dashed"><div class="wb-item-top"><span style="font-size:12.5px;color:var(--muted)">关联代码审查证据：当前运行尚未关联代码审查记录</span><button type="button" class="button ghost small" data-wb-new-review-run="${escapeHTML(r.id)}" data-wb-new-review-issue="${escapeHTML(issue?.id||'')}" data-wb-new-review-title="${escapeHTML(title||'')}">为此运行发起代码审查</button></div></div>`;
  }
  const stale=webuddyReviewStaleInfo(r,rev);
  const meta=webuddyReviewBadgeMeta(rev);
  const borderColor=stale.isStale
    ?'rgba(245,158,11,0.6)'
    :meta.tone==='fail'
      ?'rgba(239,68,68,0.5)'
      :meta.tone==='pass'
        ?'rgba(16,185,129,0.4)'
        :'var(--line, rgba(148,163,184,0.35))';
  return `<div class="wb-finding-card wb-ap-review-box" style="margin-bottom:10px;border-color:${borderColor}">`+
    `<div class="wb-item-top">`+
      `<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap"><strong style="font-size:12.5px">代码审查：${escapeHTML(rev.title)}</strong><span class="wb-badge ${meta.cls}">${meta.label}</span>${stale.isStale?'<span class="wb-badge fail">已过期</span>':''}</div>`+
      `<div class="wb-actions">${stale.isStale?`<button type="button" class="button primary small" data-wb-new-review-run="${escapeHTML(r.id)}" data-wb-new-review-issue="${escapeHTML(issue?.id||'')}" data-wb-new-review-title="${escapeHTML(rev.title.replace(/（返工复审）$/,'')+'（返工复审）')}">重新审查</button>`:''}<button type="button" class="button ghost small" data-wb-open-review="${escapeHTML(rev.id)}">去代码审查</button></div>`+
    `</div>`+
    (stale.isStale?`<div style="font-size:12px;color:#b45309;margin-top:4px">${window.wbIcon?wbIcon('alert-triangle',13):''} 代码有新改动，请点右侧重新审查。</div>`:'')+
  `</div>`;
}
function focusApprovalRunCard(runId){
  if(!runId)return false;
  const cards=Array.from(document.querySelectorAll('#approvalList [data-approval-run-id]'));
  const card=cards.find(el=>el.dataset.approvalRunId===runId);
  if(!card)return false;
  card.scrollIntoView({behavior:'smooth',block:'center'});
  const prevShadow=card.style.boxShadow;
  card.style.boxShadow='0 0 0 2px var(--accent, #2563eb)';
  setTimeout(()=>{card.style.boxShadow=prevShadow},2400);
  return true;
}
window.focusApprovalRunCard=focusApprovalRunCard;
window.openApprovalForRun=async function(runId){
  if(typeof window.switchView==='function')window.switchView('approvals');
  await renderApprovals(false);
  if(!focusApprovalRunCard(runId)){
    toast('未在当前「待我确认」中找到该运行的等待节点（可能已处理或尚未到达人工确认）','err');
  }
};
async function renderWebuddyReviewApprovals(_waitingRuns){
  const host=$('#webuddyReviewApprovals');
  if(host){
    host.innerHTML='';
    host.hidden=true;
  }
  if(typeof document!=='undefined'){
    const reviews=Array.isArray(state.webuddyReviews)?state.webuddyReviews:[];
    const crPending=reviews.filter(r=>r&&!r.mergedAt&&!r.supersededBy&&!['merged','superseded'].includes(String(r.effectiveStatus||'').toLowerCase())).length;
    document.querySelectorAll('[data-review-hub-count="codereview"]').forEach(el=>{
      el.hidden=!crPending;
      el.textContent=crPending||'';
    });
  }
}

// ================= 待办验收 =================
function waitingNodeId(run){return run.status==='queued'?undefined:Object.keys(run.nodes||{}).find(id=>run.nodes[id]?.status==='waiting_approval')}
function turnsExhausted(nr){const t=`${nr?.error||''} ${nr?.activity||''}`;return /max turns|轮次用尽|是否重试/i.test(t)}
function humanContextFieldHTML(){
  return `<details class="human-context-toggle" style="margin:6px 0"><summary style="cursor:pointer;font-size:12px;color:var(--muted);user-select:none">＋ 补充上下文（可选）</summary><label class="human-context-field" style="margin-top:6px"><textarea data-human-context rows="2" placeholder="例如：补充验收环境、额外要求，或告诉 Agent 下一步要注意什么"></textarea></label></details>`;
}
function readHumanContext(fromEl){
  const root=fromEl?.closest?.('[data-human-context-root], .approval-callout, .ap-card, .issue-outcome, .node-inspector, .human-decision');
  return String(root?.querySelector?.('[data-human-context]')?.value||'').trim();
}
function withHumanContext(payload){
  const context=String(payload?.context||'').trim();
  if(!context)return payload;
  const reason=String(payload.reason||'').trim();
  return {...payload, context, reason:reason?`${reason}\n\n人工补充上下文：\n${context}`:context};
}
function reworkTarget(node,nodes){
  const id=String(node?.rejectTo||'').trim();
  if(!id)return null;
  return {id,name:(nodes||[]).find(n=>n.id===id)?.name||id};
}
function queuedRunActionBlocked(runId){if(cachedRun(runId)?.status!=='queued')return false;toast('运行正在排队，请先取消排队','err');return true}
function waitingActionButtons(runId,nodeId,nr,node,nodes){
  if(cachedRun(runId)?.status==='queued')return '';
  if(turnsExhausted(nr))return `<button class="button primary small" data-retry-node="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}">重试本节点</button><button class="button danger-outline small" data-decline-retry="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}">不重试</button>`;
  const target=reworkTarget(node,nodes);
  const rework=target?`<button class="button ghost small" data-reject="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}" data-target="${escapeHTML(target.id)}" data-target-name="${escapeHTML(target.name)}">${lfT('退回上游「'+escapeHTML(target.name)+'」并重跑后续','Send back to “'+escapeHTML(target.name)+'” and rerun downstream')}</button>`:'';
  return `<button class="button primary small" data-approve="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}">确认通过，继续下游</button><button class="button ghost small" data-retry-node="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}">补充信息，重跑当前节点</button>${rework}`;
}
// approvalWaitReason 说明人工门禁为什么停下：哪些上一步已完成待检查、确认后继续哪一步、
// 不通过打回到哪一步，以及节点配置的「确认要求」。与 internal/domain/approval_reason.go、
// chatbot/src/runs.js 同规则同文案。
function approvalWaitReason(run,nodeId){
  const wf=run?.workflowSnapshot||{},nodes=wf.nodes||[],edges=wf.edges||[];
  const index=nodes.findIndex(n=>n.id===nodeId);
  if(index<0)return '';
  const node=nodes[index],name=id=>`「${nodes.find(n=>n.id===id)?.name||id}」`;
  let up=edges.filter(e=>e.target===nodeId&&e.source).map(e=>name(e.source));
  let down=edges.filter(e=>e.source===nodeId&&e.target).map(e=>name(e.target));
  if(!edges.length){up=index>0?[name(nodes[index-1].id)]:[];down=index+1<nodes.length?[name(nodes[index+1].id)]:[]}
  const sop=String(wf.name||'').trim()?`SOP「${String(wf.name).trim()}」`:'该 SOP';
  let text=`${sop}在这一步设置了人工门禁`;
  text+=up.length?`：${up.join('、')}已完成，需要有权限的成员检查结果后确认`:'，需要有权限的成员确认';
  text+=down.length?`，确认后继续${down.join('、')}`:'，确认后运行结束';
  if(node.rejectTo)text+=`；不通过可打回到${name(node.rejectTo)}重做`;
  text+='。';
  const instructions=String(node.taskPrompt||'').trim();
  if(instructions)text+=`确认要求：${instructions}`;
  return text;
}
function humanGateSectionsHTML(nr,run,node){
  if(turnsExhausted(nr)){
    return `<div class="callout-section"><strong class="callout-label">说明</strong><p class="callout-text">${escapeHTML(nr?.error||'请确认是否重试本节点。不重试则本节点失败。')}</p></div>`;
  }
  const gate=nr?.gateResult;
  const primary=[];
  const extra=[];
  if(gate){
    if(gate.actionRequired){
      primary.push(`<div class="callout-section"><strong class="callout-label">需要确认</strong><p class="callout-text">${escapeHTML(gate.actionRequired)}</p></div>`);
    }else if(gate.summary){
      primary.push(`<div class="callout-section"><strong class="callout-label">摘要</strong><p class="callout-text">${escapeHTML(gate.summary)}</p></div>`);
    }
    if(gate.reason){
      extra.push(`<div class="callout-section"><strong class="callout-label">判断依据</strong><p class="callout-text">${escapeHTML(gate.reason)}</p></div>`);
    }
    if(gate.actionRequired&&gate.summary){
      extra.push(`<div class="callout-section"><strong class="callout-label">摘要</strong><p class="callout-text">${escapeHTML(gate.summary)}</p></div>`);
    }
    if(gate.findings&&gate.findings.length){
      const items=gate.findings.map(f=>`<li><b>${escapeHTML(f.title||'待确认项')}</b>${f.evidence?`<p>${escapeHTML(f.evidence)}</p>`:''}</li>`).join('');
      extra.push(`<div class="callout-section"><strong class="callout-label">待确认项与证据 (${gate.findings.length})</strong><ul class="callout-findings">${items}</ul></div>`);
    }
  }
  if(!primary.length&&!extra.length&&node?.type==='approval'&&!nr?.error&&!nr?.feedback){
    const why=approvalWaitReason(run,node.id);
    if(why)primary.push(`<div class="callout-section"><strong class="callout-label">为什么需要人工确认</strong><p class="callout-text">${escapeHTML(why)}</p></div>`);
  }
  if(!primary.length&&!extra.length){
    const err=nr?.error||nr?.feedback||'门禁未通过。请看产物和日志后决定。';
    primary.push(`<div class="callout-section"><strong class="callout-label">判断依据</strong><p class="callout-text">${escapeHTML(err)}</p></div>`);
  }
  const extraHTML=extra.length
    ? `<details style="margin-top:6px"><summary style="cursor:pointer;font-size:12px;color:var(--muted);user-select:none">查看判断依据与证据明细 (${(gate?.findings?.length||0)?(gate.findings.length+' 项证据'):'展开'})</summary><div style="margin-top:6px">${extra.join('')}</div></details>`
    : '';
  return primary.join('')+extraHTML;
}
function humanDecisionPanelHTML(runId,nodeId,nr,node,nodes){
  if(cachedRun(runId)?.status==='queued')return '';
  const field=isScriptWorkflowNode(node)?'':humanContextFieldHTML();
  return `<div class="human-decision" data-human-context-root><div class="human-gate-brief">${humanGateSectionsHTML(nr,cachedRun(runId),node)}</div><div class="ap-buttons" style="margin-top:10px">${waitingActionButtons(runId,nodeId,nr,node,nodes)}</div>${field}</div>`;
}
function failedNodeId(run){
  const nodes=run?.workflowSnapshot?.nodes||[];
  for(const n of nodes){if(run?.nodes?.[n.id]?.status==='failed')return n.id}
  for(const [id,nr] of Object.entries(run?.nodes||{})){if(nr?.status==='failed')return id}
  return '';
}
function isScriptWorkflowNode(node){return node?.type==='script'||node?.type==='command'}
function cachedRun(runId){
  const id=String(runId||'');
  const candidates=[state.activeRun,state.issueDetailData?.run,(state.data.runs||[]).find(r=>r.id===id)].filter(r=>r?.id===id);
  return candidates.find(r=>r?.workflowSnapshot?.nodes?.length)||candidates[0]||null;
}
function failedNodeDef(run){
  const id=failedNodeId(run);
  if(!id)return null;
  return (run?.workflowSnapshot?.nodes||[]).find(n=>n.id===id)||(state.data.workflows||[]).find(w=>w.id===run?.workflowId)?.nodes?.find(n=>n.id===id)||null;
}
function runRetryNeedsContext(run){
  if(!run||run.status==='cancelled')return false;
  const node=failedNodeDef(run);
  if(node)return !isScriptWorkflowNode(node);
  const nodes=(run?.workflowSnapshot?.nodes||[]).length?(run.workflowSnapshot.nodes):((state.data.workflows||[]).find(w=>w.id===run?.workflowId)?.nodes||[]);
  if(nodes.length&&nodes.every(isScriptWorkflowNode))return false;
  return true;
}
function canManuallyPassFailedNode(run){return run?.status==='failed'&&isScriptWorkflowNode(failedNodeDef(run))}
function failedResumePanelHTML(run){
  const runId=run?.id||run;
  const node=run&&typeof run==='object'?failedNodeDef(run):null;
  const nr=(run&&typeof run==='object'&&node?.id)?(run.nodes?.[node.id]||null):null;
  const errReason=nr?.gateResult?.reason||nr?.error||run?.error||'';
  const nodeName=node?.name||node?.id||'失败节点';
  const isScript=isScriptWorkflowNode(node);
  const retry=isScript?'重试':'补充信息并重试';
  const field=isScript?'':humanContextFieldHTML();
  const reasonHTML=errReason
    ? `<div class="callout-section" style="margin-bottom:8px"><strong class="callout-label">失败节点：${escapeHTML(nodeName)}</strong><p class="callout-text">${escapeHTML(errReason)}</p>${credentialActionHTML(errReason)}</div>`
    : `<p class="callout-hint" style="margin:0 0 8px">步骤「${escapeHTML(nodeName)}」执行失败，${isScript?'可直接重试或例外跳过检查。':'请补充上下文后重跑当前节点。'}</p>`;
  const bypassBtn=canManuallyPassFailedNode(run)
    ? `<button type="button" class="button ghost small" style="color:#d97706;border-color:rgba(217,119,6,0.45);background:rgba(245,158,11,0.1);display:inline-flex;align-items:center;gap:4px" data-pass-node="${escapeHTML(runId)}" data-node="${escapeHTML(node?.id||'')}">${window.wbIcon?wbIcon('alert-triangle',12):''} 跳过这项检查并继续（例外放行）</button>`
    : '';
  return `<div class="human-decision" data-human-context-root>${reasonHTML}${field}<div class="ap-buttons"><button type="button" class="button primary small" data-resume-run="${escapeHTML(runId)}">${retry}失败节点</button>${bypassBtn}</div></div>`;
}
function failedNodePassCalloutHTML(runId,node,nr){
  return failedNodeRecoveryCalloutHTML(runId,node,nr);
}
function failedNodeRetryCalloutHTML(runId,node,nr){
  return failedNodeRecoveryCalloutHTML(runId,node,nr);
}
function upstreamReworkOptions(runId,node){
  const run=cachedRun(runId);
  const wf=run?.workflowSnapshot?.nodes?.length?run.workflowSnapshot:(state.data.workflows||[]).find(w=>w.id===run?.workflowId);
  const nodes=wf?.nodes||[];
  if(!node?.id||nodes.length<2)return {upstream:[],defaultTarget:null};
  const idx=nodes.findIndex(n=>n.id===node.id);
  const upstream=idx>0?nodes.slice(0,idx):[];
  if(!upstream.length)return {upstream:[],defaultTarget:null};
  const byRejectTo=node.rejectTo?upstream.find(n=>n.id===node.rejectTo):null;
  const defaultTarget=byRejectTo||upstream[upstream.length-1];
  return {upstream,defaultTarget};
}
async function rejectFailedNodeToUpstream(runId,nodeId,btn){
  if(!runId||!nodeId)return toast('缺少节点信息，无法打回','err');
  if(queuedRunActionBlocked(runId))return;
  const issue=(state.data.issues||[]).find(i=>i.id===issueIdForRun(runId))||state.issueDetailData?.issue;
  const blocked=issueExecutionBlocked(issue);if(blocked)return toast(blocked,'err');
  const root=btn?.closest?.('[data-human-context-root]')||document;
  const select=root.querySelector('[data-reject-target]');
  const targetId=select?.value||btn?.dataset?.target||'';
  if(!targetId)return toast('请选择要打回的上游节点','err');
  const run=cachedRun(runId);
  const wf=run?.workflowSnapshot?.nodes?.length?run.workflowSnapshot:(state.data.workflows||[]).find(w=>w.id===run?.workflowId);
  const targetNode=(wf?.nodes||[]).find(n=>n.id===targetId);
  const nr=run?.nodes?.[nodeId];
  const gate=nr?.gateResult;
  const parts=[];
  if(gate?.reason)parts.push(gate.reason);
  else if(nr?.error)parts.push(nr.error);
  if(gate?.summary)parts.push('摘要：'+gate.summary);
  if(gate?.findings?.length){
    parts.push('待修复问题：\n'+gate.findings.map((f,i)=>`${i+1}. ${f.title||'缺陷'}${f.evidence?'：'+f.evidence:''}`).join('\n'));
  }
  const extra=readHumanContext(btn);
  const reason=(parts.join('\n')||'下游验收/评审未通过，请根据报告修复后重新提交').slice(0,1800);
  if(!await afConfirm({title:'打回上游节点修复',message:`确定将本次失败证据带回上游步骤「${targetNode?.name||targetId}」重新修复，并重置其后所有步骤吗？`,confirmText:'确认打回修复'}))return;
  if(btn)btn.disabled=true;
  try{
    await runAction(runId,'reject',withHumanContext({nodeId,targetId,reason,context:extra}));
  }finally{
    if(btn)btn.disabled=false;
  }
}
function runRepoMismatchCalloutHTML(r,ctx){
  const issue=ctx?.issue;
  if(!r?.id||!issue?.id)return '';
  const runRepoId=String(r.repository?.repositoryId||'').trim();
  const project=(state.data.projects||[]).find(p=>p.id===issue.projectId);
  const issueRepoId=String(issue.repositoryId||project?.defaultRepositoryId||'').trim();
  if(!runRepoId||!issueRepoId||runRepoId===issueRepoId)return '';
  const newRepo=(state.data.repositories||[]).find(x=>x.id===issueRepoId);
  const oldName=r.repository?.name||runRepoId;
  const newName=newRepo?.name||issueRepoId;
  return `<div class="approval-callout failed" style="border-color:rgba(217,119,6,.35);background:rgba(245,158,11,.08)"><div class="callout-head"><div class="callout-title-row"><span class="callout-badge" style="background:#d97706;color:#fff">仓库已变更</span><b class="callout-title">本次运行冻结的是旧仓库「${escapeHTML(oldName)}」</b></div></div><div class="callout-content"><p class="callout-text">当前需求已改绑为新仓库 <b>${escapeHTML(newName)}</b>。在本次旧运行里「重跑节点」或「打回修复」仍会继续使用旧仓库；如需按新仓库执行，请直接重新发起 SOP。</p></div><div class="ap-buttons"><button type="button" class="button primary small" data-relaunch-new-repo="${escapeHTML(r.id)}" data-issue-id="${escapeHTML(issue.id)}">按新仓库「${escapeHTML(newName)}」重新发起 SOP</button></div></div>`;
}
async function relaunchRunWithCurrentRepo(runId,issueId,btn){
  if(!issueId)return;
  const r=cachedRun(runId);
  if(!await afConfirm({title:'按新仓库重新发起 SOP',message:'将自动取消当前旧仓库运行（如仍在活跃），并按需求当前绑定的新仓库发起一次全新 SOP 运行。是否继续？',confirmText:'确认重新发起'}))return;
  if(btn)btn.disabled=true;
  try{
    if(r&&['queued','running','waiting'].includes(r.status)){
      await api(`/api/runs/${encodeURIComponent(runId)}/cancel`,{method:'POST',body:'{}'}).catch(()=>{});
    }
    const task=await api(`/api/issues/${encodeURIComponent(issueId)}/dispatch`,{method:'POST',body:JSON.stringify({rerun:true})});
    toast('已按新仓库发起全新 SOP 运行','ok');
    await Promise.all([refreshIssues(),refreshRuns(true)]).catch(()=>{});
    if(task?.runId){openRunFromId(task.runId,{forceRuns:true})}
  }catch(e){
    toast(e.message||'重新发起失败','err');
  }finally{
    if(btn)btn.disabled=false;
  }
}
function failedNodeRemediationPlans(runId,node,nr){
  const run=cachedRun(runId);
  const projectId=run?.executionContext?.projectId||run?.workflowSnapshot?.projectId||'';
  const project=(state.data.projects||[]).find(p=>p.id===projectId);
  const gate=nr?.gateResult;
  const raw=[gate?.reason,gate?.summary,nr?.error,...(gate?.findings||[]).map(f=>`${f.title||''} ${f.evidence||''}`)].filter(Boolean).join('\n');
  const lower=raw.toLowerCase();
  const plans=[];
  let diagnosis='';

  const isNetworkBlocked=/eai_again|enotfound|无法解析|dns|etimedout|本地服务监听.*拒绝|eperm.*listen/.test(lower);
  const isMissingDeps=/cannot find module|module_not_found|exit 127|退出码 127|command not found|缺少依赖|依赖缺失|node_modules.*缺|vue-cli-service/.test(lower);
  const isPortBusy=/eaddrinuse|address already in use|端口.*占用/.test(lower);
  const isGitAuth=/checkout is missing|not a git repository|authentication failed|permission denied|could not read username|no such device or address|gh auth status|\b403\b|\b401\b/.test(lower);
  const canManageProj=project&&(state.currentUser?.isAdmin||Number(project.ownerId)===Number(state.currentUser?.id));

  if(isNetworkBlocked){
    diagnosis='疑似外网 DNS 抖动、镜像不可达或沙箱网络/监听受限，导致依赖安装、远端推送或本地服务启动失败。';
    if(project&&!project.fullAutonomy&&canManageProj){
      plans.push({
        id:'enable-autonomy-retry',
        primary:true,
        icon:'shield-check',
        label:`开启「${project.name||project.id}」全托管（Codex 放开网络/监听）并重跑`,
        action:'enable_autonomy_retry',
        projectId:project.id,
        context:'已为本项目开启全托管自主模式（Codex 沙箱已放开外网与本机监听）；请直接执行依赖安装（若官方源慢自动切 https://registry.npmmirror.com）、完成构建与验证，并推送独立工作分支。'
      });
    }else{
      plans.push({
        id:'mirror-retry',
        primary:true,
        icon:'wrench',
        label:'自动切换镜像源重试依赖安装与构建',
        action:'apply_context_retry',
        context:'检测到外网/DNS 抖动，请使用国内镜像源 `npm install --registry=https://registry.npmmirror.com --no-audit --no-fund` 重试依赖安装并完成构建验证；若远端推送仍受限于网络，保留完整本地提交与 patch 产物由控制面代为交付。'
      });
    }
    plans.push({
      id:'accept-static-retry',
      primary:false,
      icon:'clipboard-check',
      label:'仅生成静态检查交付报告并转人工确认（不跳过验收结论）',
      action:'apply_context_retry',
      context:'当前执行机处于离线/受限网络环境，无法联网安装依赖或直连远端 Git；请基于已完成的本地分支提交、静态语法与 diff 校验结果生成清晰报告，明确标注“未联网构建验证，需人工复核”后提交 human 等待人类确认。'
    });
  }else if(isMissingDeps){
    diagnosis='工作区尚未安装项目依赖（node_modules 或构建 CLI 缺失）。';
    plans.push({
      id:'install-deps-retry',
      primary:true,
      icon:'wrench',
      label:'自动填入「先安装依赖（含镜像源回退）再构建验证」并重跑',
      action:'apply_context_retry',
      context:'请先在仓库目录执行 `npm install --no-audit --no-fund`（若遇网络慢则加 `--registry=https://registry.npmmirror.com`）补齐缺失依赖，再重新执行构建与测试验证后提交 pass。'
    });
  }else if(isPortBusy){
    diagnosis='本地测试服务默认端口已被占用，导致验收服务启动失败。';
    plans.push({
      id:'random-port-retry',
      primary:true,
      icon:'wrench',
      label:'自动填入「改用随机空闲端口启动验收」并重跑',
      action:'apply_context_retry',
      context:'默认端口已被占用，请改用随机空闲端口（如 PORT=39123 或 PORT=0）启动本地服务完成测试验收，结束后清理临时进程并提交 pass。'
    });
  }else if(isGitAuth){
    diagnosis='沙箱内执行 git push / gh 鉴权失败（未注入个人令牌），可让 AI 仅保留本地提交与补丁后由控制面代推 PR，或检查个人 Git 凭证。';
    plans.push({
      id:'control-plane-push-retry',
      primary:true,
      icon:'git-pull-request',
      label:'跳过沙箱 git push，保留本地提交并由控制面代推 PR',
      action:'apply_context_retry',
      context:'沙箱内无 GitHub 远端推送凭证，请勿继续执行 `git push` 或 `gh pr create`；保留完整本地分支提交与 `repository-patch` 产物，直接提交 `pass` 由平台控制面自动推送分支并创建 PR。'
    });
    plans.push({
      id:'open-git-settings',
      primary:false,
      icon:'key-round',
      label:'检查个人 Git 凭证配置',
      action:'open_settings'
    });
  }else{
    diagnosis='未匹配到特定环境模板，可一键附加通用根因排查指令重跑，或直接打回上游实现节点修正。';
    plans.push({
      id:'smart-fix-retry',
      primary:false,
      icon:'refresh-cw',
      label:'附加根因排查指引并重跑当前节点',
      action:'apply_context_retry',
      context:'请阅读本次失败原因、证据与工作区报告，直接针对根因实施最小代码修复、重新运行验证命令确认通过后提交 pass。'
    });
  }
  return {diagnosis,plans};
}
function failedNodeRemediationHTML(runId,node,nr){
  const {diagnosis,plans}=failedNodeRemediationPlans(runId,node,nr);
  if(!plans.length)return '';
  const btns=plans.map(p=>`<button type="button" class="button ${p.primary?'primary':'ghost'} small" data-remediate-plan="${escapeHTML(p.action)}" data-run-id="${escapeHTML(runId)}" data-project-id="${escapeHTML(p.projectId||'')}" data-context="${escapeHTML(p.context||'')}">${p.icon&&window.wbIcon?wbIcon(p.icon,12)+' ':''}${escapeHTML(p.label)}</button>`).join('');
  return `<div class="callout-section" style="margin-top:10px;padding:10px 12px;border-radius:10px;background:rgba(79,70,229,.06);border:1px solid rgba(79,70,229,.22)"><strong class="callout-label" style="color:#4338ca">${window.wbIcon?wbIcon('lightbulb',13):''} 常见原因匹配与一键调整方案</strong><p class="callout-text" style="margin:4px 0 8px">${escapeHTML(diagnosis)}</p><div class="ap-buttons" style="flex-wrap:wrap;gap:8px;margin-top:0">${btns}</div></div>`;
}
async function executeRemediationPlan(btn){
  const action=btn?.dataset?.remediatePlan||'';
  const runId=btn?.dataset?.runId||'';
  const projectId=btn?.dataset?.projectId||'';
  const context=btn?.dataset?.context||'';
  if(!action)return;
  if(action==='open_settings'){
    if(typeof openPersonalSettings==='function')openPersonalSettings();
    else if(typeof switchView==='function')switchView('settings');
    return;
  }
  if(btn)btn.disabled=true;
  try{
    if(action==='enable_autonomy_retry'&&projectId){
      const proj=(state.data.projects||[]).find(p=>p.id===projectId);
      if(proj){
        const ok=await afConfirm({
          title:`开启「${proj.name||projectId}」全托管模式`,
          message:'开启后，该项目后续的 Codex 执行器将放开外网与本机监听权限（Docker 外层网络策略仍以宿主机配置为准），且 AI 对话默认自动执行常规工具调用。是否确认开启并立即重跑？',
          confirmText:'确认开启并重跑'
        });
        if(!ok)return;
        const saved=await api('/api/projects',{method:'PUT',body:JSON.stringify({...proj,fullAutonomy:true})});
        if(saved&&saved.id){
          const idx=(state.data.projects||[]).findIndex(p=>p.id===saved.id);
          if(idx>=0)state.data.projects[idx]=saved;
        }
        toast(`已为「${proj.name||projectId}」开启全托管模式`,'ok');
      }
    }
    if(action==='enable_autonomy_retry'||action==='apply_context_retry'){
      const root=btn.closest('[data-human-context-root]');
      const ta=root?.querySelector('textarea[data-human-context]');
      if(ta&&context){
        ta.value=context;
        const details=ta.closest('details');
        if(details)details.open=true;
      }
      await resumeRun(runId,btn,context);
    }
  }catch(e){
    toast(e.message||'应用调整方案失败','err');
  }finally{
    if(btn)btn.disabled=false;
  }
}
function failedNodeRecoveryCalloutHTML(runId,node,nr){
  const nodeTitle=escapeHTML(node?.name||node?.id||'当前节点');
  const gate=nr?.gateResult;
  let sections=[];
  if(gate){
    const agentOwnsFailure=gate.decision==='fail'||gate.decision==='rework';
    const reason=agentOwnsFailure?(gate.reason||nr?.error||'未提供'):(nr?.error||'未提供');
    sections.push(`<div class="callout-section"><strong class="callout-label">失败原因</strong><p class="callout-text">${escapeHTML(reason)}</p>${credentialActionHTML(reason)}</div>`);
    if(!agentOwnsFailure){
      const terminalNote=gate.decision==='pass'?'pass：Agent 认为任务已完成，但节点客观校验未通过':('Agent 提交了 '+escapeHTML(gate.decision||'未知终态')+'，节点随后失败');
      sections.push(`<div class="callout-section"><strong class="callout-label">Agent 终态</strong><p class="callout-text">${terminalNote}</p></div>`);
    }
    if(gate.summary){
      sections.push(`<div class="callout-section"><strong class="callout-label">摘要</strong><p class="callout-text">${escapeHTML(gate.summary)}</p></div>`);
    }
    if(gate.findings&&gate.findings.length){
      const items=gate.findings.map(f=>`<li><b>${escapeHTML(f.title||'失败项')}</b>${f.evidence?`<p>${escapeHTML(f.evidence)}</p>`:''}</li>`).join('');
      sections.push(`<div class="callout-section"><strong class="callout-label">失败证据</strong><ul class="callout-findings">${items}</ul></div>`);
    }
  }else if(nr?.error){
    sections.push(`<div class="callout-section"><strong class="callout-label">失败信息</strong><pre class="callout-error-pre">${escapeHTML(nr.error)}</pre>${credentialActionHTML(nr.error)}</div>`);
  }
  const isScript=isScriptWorkflowNode(node);
  const {upstream,defaultTarget}=upstreamReworkOptions(runId,node);
  const rejectControls=defaultTarget
    ? `${upstream.length>1?`<select class="select small" data-reject-target aria-label="选择打回上游步骤" style="width:auto;min-width:130px">${upstream.map(u=>`<option value="${escapeHTML(u.id)}"${u.id===defaultTarget.id?' selected':''}>打回：${escapeHTML(u.name||u.id)}</option>`).join('')}</select>`:''}<button type="button" class="button primary" data-reject-failed="${escapeHTML(runId)}" data-node="${escapeHTML(node?.id||'')}" data-target="${escapeHTML(defaultTarget.id)}">带着失败意见打回「${escapeHTML(defaultTarget.name||defaultTarget.id)}」修复</button>`
    : '';
  const hint=isScript
    ? '重试会重新执行本步骤。如果确认可跳过该硬脚本检查，也可选择例外放行并继续下游（该步骤将被记录为未验证跳过）。'
    : (defaultTarget
      ? '重跑当前节点不会修改上游代码；若需上游节点根据上述失败证据直接修复代码，请点击「打回修复」。'
      : '补充信息后只会重跑当前节点及其下游；已成功的上游步骤不会重跑。');
  sections.push(failedNodeRemediationHTML(runId,node,nr));
  sections.push(`<p class="callout-hint">${hint}</p>`);
  const field=isScript?'':humanContextFieldHTML();
  const buttons=isScript
    ? `<button type="button" class="button primary" data-resume-run="${escapeHTML(runId)}">重试</button>${rejectControls}<button type="button" class="button ghost" style="color:#d97706;border-color:rgba(217,119,6,0.45);background:rgba(245,158,11,0.1);display:inline-flex;align-items:center;gap:4px" data-pass-node="${escapeHTML(runId)}" data-node="${escapeHTML(node?.id||'')}">${window.wbIcon?wbIcon('alert-triangle',12):''} 跳过这项检查并继续（例外放行）</button>`
    : `${rejectControls}<button type="button" class="button ${defaultTarget?'ghost':'primary'}" data-resume-run="${escapeHTML(runId)}">补充信息，重跑当前节点</button>${canManuallyPassFailedNode(cachedRun(runId))?`<button type="button" class="button ghost" style="color:#d97706;border-color:rgba(217,119,6,0.45);background:rgba(245,158,11,0.1);display:inline-flex;align-items:center;gap:4px" data-pass-node="${escapeHTML(runId)}" data-node="${escapeHTML(node?.id||'')}">${window.wbIcon?wbIcon('alert-triangle',12):''} 跳过这项检查并继续（例外放行）</button>`:''}`;

  return `<div class="approval-callout failed" data-human-context-root><div class="callout-head"><div class="callout-title-row"><span class="callout-badge failed">执行异常</span><b class="callout-title">节点已失败</b><span class="callout-node-name">步骤：<b>${nodeTitle}</b></span></div></div><div class="callout-content">${sections.join('')}</div>${field}<div class="ap-buttons">${buttons}</div></div>`;
}
async function passFailedNode(runId,nodeId,fromEl){
  if(!runId||!nodeId)return toast('没有可跳过的失败节点','err');
  if(queuedRunActionBlocked(runId))return;
  const issue=(state.data.issues||[]).find(i=>i.id===issueIdForRun(runId))||state.issueDetailData?.issue;
  const blocked=issueExecutionBlocked(issue);if(blocked)return toast(blocked,'err');
  // /api/runs (list) responses are summaries with an empty workflowSnapshot
  // (see publicRun(run, summary=true) server-side), and failed runs never
  // start the live SSE stream that would otherwise backfill state.data.runs
  // with the full snapshot. So prefer whichever cached copy of this run
  // actually carries workflowSnapshot.nodes instead of trusting list order.
  const run=cachedRun(runId);
  const node=run?.workflowSnapshot?.nodes?.find(n=>n.id===nodeId);
  if(!isScriptWorkflowNode(node))return toast('只有失败的脚本节点可以跳过检查，AI 节点请补充信息后重试','err');
  if(!await afConfirm({title:'例外放行确认',message:`确定跳过「${node?.name||nodeId}」检查并继续下游？该节点不会重新执行，且将记录为「未验证 / 例外放行」。`,confirmText:'确认跳过并继续',isDanger:true}))return;
  try{
    await api(`/api/runs/${encodeURIComponent(runId)}/pass`,{method:'POST',body:JSON.stringify(withHumanContext({nodeId,context:readHumanContext(fromEl)}))});
    toast('已跳过该检查（记录为例外放行），流程继续','ok');
    startLiveRun(runId);
    await Promise.all([refreshIssues(),refreshRuns(true)]).catch(()=>{});
    await renderApprovals();
    if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
  }catch(e){toast(e.message,'err')}
}
function restoredSOPResumeNode(run){
  if(!run?.pauseRequested||run.workflowSnapshot?.collaborationMode==='group')return null;
  const event=[...(run.events||[])].reverse().find(e=>e.type==='group.sop_restored');
  const nr=run.nodes?.[event?.nodeId];
  if(nr?.status!=='pending'||nr.activity!=='切回 SOP，等待继续')return null;
  return run.workflowSnapshot?.nodes?.find(n=>n.id===event.nodeId)||null;
}
function pausedWorkflowNodes(run){
  const current=run?.workflowSnapshot?.nodes?.length?run.workflowSnapshot:((state.data.workflows||[]).find(w=>w.id===run?.workflowId)||state.workflow||run?.workflowSnapshot||{});
  const nodes=current.nodes||[];
  let paused=nodes.filter(node=>{const nr=run?.nodes?.[node.id];return nr?.status==='waiting_approval'&&String(nr.activity||'').includes('用户暂停')});
  const restored=restoredSOPResumeNode(run);
  if(!paused.length&&restored)paused=[restored];
  if(!paused.length&&run?.pauseRequested){
    paused=nodes.filter(node=>run?.nodes?.[node.id]?.status==='waiting_approval');
  }
  return paused;
}
function isRunPausedForAgent(run){
  return pausedWorkflowNodes(run).some(node=>!isScriptWorkflowNode(node));
}
function refreshRunSOPButtonHTML(run){
  if(!run||!['waiting','failed','cancelled','succeeded'].includes(run.status)||
    Object.values(run.nodes||{}).some(n=>['running','pending_input'].includes(n?.status)))return '';
  const latest=(state.data.workflows||[]).find(w=>w.id===run.workflowId);
  if(!latest)return '';
  const snapshot=run.workflowSnapshot?.id?run.workflowSnapshot:cachedRun(run.id)?.workflowSnapshot;
  const current=snapshot?.id?snapshot:null;
  if(!current)return '';
  const same=
    (Number(latest.version||0)===Number(current.version||0)&&Number(latest.revision||0)===Number(current.revision||0));
  if(same)return '';
  const version=`v${latest.version||1} #${latest.revision||0}`;
  return `<button class="button ghost small" data-refresh-run-sop="${escapeHTML(run.id)}">更新为最新 SOP（${escapeHTML(version)}）</button>`;
}
function pausedRunPanelHTML(run){
  const paused=pausedWorkflowNodes(run);
  const agentPaused=paused.some(node=>!isScriptWorkflowNode(node));
  const scriptPaused=paused.some(node=>isScriptWorkflowNode(node));
  const pausedScriptNode=paused.find(node=>isScriptWorkflowNode(node));
  const restored=restoredSOPResumeNode(run);
  const idlePause=!paused.length&&!restored;
  const detail=restored
    ? `将从「${escapeHTML(restored.name||restored.id)}」重新启动 SOP，保留已完成的上游结果。已有文件和平台变更不会回退，后续节点将重新检查当前工作区。`
    : idlePause
    ? '当前没有被打断的步骤。继续后会接着执行尚未完成的节点；如果流程已经走完，运行会正常结束。'
    : agentPaused
    ? `Agent 将优先接续原有 CLI 对话；若暂停前尚未建立会话，则在原工作区重新启动${scriptPaused?'；脚本会保留工作区并从头重新执行':''}。补充信息只会提供给 Agent。`
    : '脚本会保留当前工作区并从头重新执行；不会恢复已终止的进程，也不需要补充信息。如果脚本卡在重跑也解决不了的问题上，也可选择跳过该检查（将记录为已跳过检查 · 未验证 / 例外放行）。';
  const passButton=pausedScriptNode&&!restored?`<button class="button ghost" style="color:#d97706;border-color:rgba(217,119,6,0.45);background:rgba(245,158,11,0.1);display:inline-flex;align-items:center;gap:4px" data-pass-node="${escapeHTML(run.id)}" data-node="${escapeHTML(pausedScriptNode.id)}" title="跳过当前检查直接继续后续步骤（将记录为未验证 / 例外放行），可随时重来">${window.wbIcon?wbIcon('alert-triangle',12):''} 跳过这项检查并继续（未验证）</button>`:'';
  const resumeLabel='直接继续';
  return `<div class="approval-callout paused-run-callout" data-human-context-root><div class="callout-head"><div class="callout-title-row"><span class="callout-badge human">运行已暂停</span><b class="callout-title">流程已暂停执行</b></div></div><div class="callout-content"><p class="callout-text">${detail}</p></div>${agentPaused?humanContextFieldHTML():''}<div class="ap-buttons"><button class="button primary" data-resume-paused="${escapeHTML(run.id)}">${resumeLabel}</button>${passButton}${refreshRunSOPButtonHTML(run)}</div></div>`;
}
function approvalCalloutHTML(node,nr,nodes){
  nodes=nodes||state.activeRun?.workflowSnapshot?.nodes||[];
  const field=isScriptWorkflowNode(node)?'':humanContextFieldHTML();
  const nodeTitle=escapeHTML(node?.name||node?.id||'当前节点');
  const gate=nr?.gateResult;
  const target=reworkTarget(node,nodes);
  const rework=target?`<button class="button ghost" data-reject="${node.id}" data-target="${escapeHTML(target.id)}" data-target-name="${escapeHTML(target.name)}">${lfT('退回上游「'+escapeHTML(target.name)+'」并重跑后续','Send back to “'+escapeHTML(target.name)+'” and rerun downstream')}</button>`:'';
  const buttons=turnsExhausted(nr)
    ? `<button class="button primary" data-retry-node="${node.id}">按原要求再试一次</button>${rework}<button class="button ghost" data-decline-retry="${node.id}">暂不重试</button>`
    : `<button class="button primary" data-approve="${node.id}">确认通过，继续下一步</button><button class="button ghost" data-retry-node="${node.id}">补充说明，让 AI 调整重做</button>${rework}`;
  const title=turnsExhausted(nr)?'对话轮次已用尽':(gate?.decision==='human'?'等待人工确认':'需要人工判断');
  return `<div class="approval-callout human" data-human-context-root><div class="callout-head"><div class="callout-title-row"><span class="callout-badge human">待确认</span><b class="callout-title">${title}</b><span class="callout-node-name">步骤：<b>${nodeTitle}</b></span></div></div><div class="callout-content">${humanGateSectionsHTML(nr,typeof state!=='undefined'?state.activeRun:null,node)}</div>${field}<div class="ap-buttons">${buttons}</div></div>`;
}
async function retryWaitingNode(runId,nodeId,fromEl){
  if(queuedRunActionBlocked(runId))return;
  const issue=(state.data.issues||[]).find(i=>i.id===issueIdForRun(runId))||state.issueDetailData?.issue;
  const blocked=issueExecutionBlocked(issue);if(blocked)return toast(blocked,'err');
  const nr=(state.data.runs||[]).find(r=>r.id===runId)?.nodes?.[nodeId]||state.issueDetailData?.run?.nodes?.[nodeId];
  const reason=turnsExhausted(nr)?'对话轮次用尽后人工确认重试':'人工确认重试本节点';
  const context=readHumanContext(fromEl);
  try{await requestRunActivation(runId,'retry',withHumanContext({nodeId,reason,context}));const run=await syncRunControlState(runId);toast(runControlToast(run,'已确认重试本节点'),'ok');await renderApprovals();if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop')}catch(e){toast(e.message,'err')}
}
async function declineRetry(runId,nodeId){if(queuedRunActionBlocked(runId))return;if(!await afConfirm({title:'放弃重试确认',message:'确定不重试？本节点将失败，整条 SOP 停止。',confirmText:'确认不重试',danger:true}))return;try{await api(`/api/runs/${runId}/decline-retry`,{method:'POST',body:JSON.stringify({nodeId})});toast('已选择不重试，节点失败','ok');await renderApprovals();if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop')}catch(e){toast(e.message,'err')}}
async function pauseRun(runId){
  if(queuedRunActionBlocked(runId))return;
  if(!await afConfirm({title:'暂停运行确认',message:'确定暂停当前运行？正在执行的节点会安全中断，工作区会保留，稍后可补充信息后继续。',confirmText:'确认暂停'}))return;
  try{
    await api(`/api/runs/${encodeURIComponent(runId)}/pause`,{method:'POST'});
    patchCachedRun(runId,{pauseRequested:true});
    toast('已暂停','ok');
    startLiveRun(runId);
    paintRunControl(runId);
    Promise.all([refreshIssues(),refreshRuns(true)]).catch(()=>{});
  }catch(e){toast(e.message,'err')}
}
async function resumePausedRun(runId,fromEl){
  if(queuedRunActionBlocked(runId))return;
  const context=readHumanContext(fromEl);
  try{
    await requestRunActivation(runId,'resume',{context});
    const run=await syncRunControlState(runId);
    toast(runControlToast(run,'已继续运行'),'ok');
    Promise.all([refreshIssues(),refreshRuns(true)]).catch(()=>{});
    if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
  }catch(e){toast(e.message,'err')}
}
function patchCachedRun(runId,patch){
  if(!runId||!patch)return;
  if(state.activeRun?.id===runId)state.activeRun={...state.activeRun,...patch};
  if(state.issueDetailData?.run?.id===runId)state.issueDetailData.run={...state.issueDetailData.run,...patch};
  const i=(state.data.runs||[]).findIndex(r=>r.id===runId);
  if(i>=0)state.data.runs[i]={...state.data.runs[i],...patch};
}
function paintRunControl(runId){
  const run=state.activeRun?.id===runId?state.activeRun:(state.data.runs||[]).find(r=>r.id===runId);
  if(run&&state.selectedRun===runId)renderRunDetail(run);
  renderRuns();
  if(state.drawerOpen&&state.issueDetailData?.run?.id===runId)renderIssueDetailTab();
}
function bindPausedResumeActions(root){
  root.querySelectorAll('[data-resume-paused]').forEach(button=>{
    const field=button.closest('[data-human-context-root]')?.querySelector('[data-human-context]');
    const update=()=>{button.textContent=String(field?.value||'').trim()?'补充信息并继续':'直接继续'};
    field?.addEventListener('input',update);update();
    button.onclick=()=>resumePausedRun(button.dataset.resumePaused,button);
  });
}
async function refreshRunSOP(runId){
  let current;
  try{current=await api(`/api/runs/${encodeURIComponent(runId)}`,{silent:true})}catch(e){return toast(e.message,'err')}
  let latest=(state.data.workflows||[]).find(w=>w.id===current?.workflowId);
  if(current?.workflowId){
    try{
      const freshWf=await api(`/api/workflows/${encodeURIComponent(current.workflowId)}`,{silent:true});
      if(freshWf?.id){
        latest=freshWf;
        const wfIdx=(state.data.workflows||[]).findIndex(w=>w.id===freshWf.id);
        if(wfIdx>=0)state.data.workflows[wfIdx]=freshWf;
        else if(Array.isArray(state.data.workflows))state.data.workflows.push(freshWf);
      }
    }catch(_){}
  }
  if(!latest)return toast('未找到最新 SOP','err');
  if(Number(latest.version||0)===Number(current.workflowSnapshot?.version||0)&&Number(latest.revision||0)===Number(current.workflowSnapshot?.revision||0))return toast('当前运行已使用最新 SOP');
  if(!await afConfirm({title:'更新 SOP 确认',message:'确定把当前运行更新为最新 SOP？已完成的同名节点和产物会保留，新节点会加入待执行；当前运行环境保持不变。',confirmText:'确认更新'}))return;
  try{
    await api(`/api/runs/${encodeURIComponent(runId)}/refresh-sop`,{method:'POST'});
    const [run]=await Promise.all([api(`/api/runs/${encodeURIComponent(runId)}`),refreshIssues(),refreshRuns(true)]);
    if(run?.id){
      const index=(state.data.runs||[]).findIndex(r=>r.id===run.id);
      if(index>=0)state.data.runs[index]=run;
      if(state.selectedRun===runId){state.activeRun=run;renderRunDetail(run)}
    }
    if($('#approvalsView')?.classList.contains('active'))await renderApprovals(true);
    if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
    toast('已更新为最新 SOP','ok');
  }catch(e){toast(e.message,'err')}
}
function bindWaitingActions(root){
  if(!root)return;
  root.querySelectorAll('[data-approve]').forEach(b=>b.onclick=()=>approveRun(b.dataset.approve,b.dataset.node,b));
  root.querySelectorAll('[data-reject]').forEach(b=>b.onclick=()=>rejectRun(b.dataset.reject,b.dataset.node,b));
  root.querySelectorAll('[data-retry-node]').forEach(b=>b.onclick=()=>retryWaitingNode(b.dataset.retryNode,b.dataset.node,b));
  root.querySelectorAll('[data-pass-node]').forEach(b=>b.onclick=()=>passFailedNode(b.dataset.passNode,b.dataset.node,b));
  root.querySelectorAll('[data-decline-retry]').forEach(b=>b.onclick=()=>declineRetry(b.dataset.declineRetry,b.dataset.node));
  bindPausedResumeActions(root);
  root.querySelectorAll('[data-refresh-run-sop]').forEach(b=>b.onclick=()=>refreshRunSOP(b.dataset.refreshRunSop));
}
function approvalItems(){
  const waiting=scopedRuns((state.data.runs||[]).filter(r=>{
    if(r.status!=='waiting')return false;
    // Workspaces and retired groups never request SOP approval.
    if(r.kind==='workspace'||r.workflowSnapshot?.collaborationMode==='group')return false;
    // 基线对齐不再等人确认：不进「待我确认」，由引擎自动合入。
    return r.workflowId!=='scheduled-baseline-align'&&r.workflowSnapshot?.id!=='scheduled-baseline-align';
  }));
  const uid=state.currentUser&&!state.currentUser.isGuest?Number(state.currentUser.id):0;
  // 登录用户只看分派给自己的流程；responsibleUserId 为 0 的历史/无主流程对所有人可见，
  // 避免升级后旧数据被藏没（可用新增的「取消流程」清理）。
  if(!uid)return waiting;
  return waiting.filter(r=>{const rid=Number(r.executionContext?.responsibleUserId||0);return rid===0||rid===uid});
}
// /api/bootstrap 不带 runs，首屏单独拉一次，否则徽标要等进了「待我确认」才出现。
async function preloadApprovalBadge(){try{const runs=await api('/api/runs',{silent:true});if(Array.isArray(runs)){state.data.runs=runs;updateApprovalBadge()}}catch{}}
async function cancelRunFlow(runId){
  if(!await afConfirm({title:'取消流程确认',message:'确定取消该流程？取消后将不再出现在待我确认列表，对应需求可重新派发。',confirmText:'确认取消',danger:true}))return;
  try{await api(`/api/runs/${encodeURIComponent(runId)}/cancel`,{method:'POST'});toast('流程已取消','ok');await renderApprovals()}catch(e){toast(e.message,'err')}
}
async function approveRun(runId,nodeId,fromEl){if(queuedRunActionBlocked(runId))return;try{await api(`/api/runs/${runId}/approve`,{method:'POST',body:JSON.stringify(withHumanContext({nodeId,context:readHumanContext(fromEl)}))});toast('已批准，流程继续','ok');await renderApprovals();if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop')}catch(e){toast(e.message,'err')}}
async function rejectRun(runId,nodeId,fromEl){if(queuedRunActionBlocked(runId))return;const target=String(fromEl?.dataset?.target||'').trim(),targetName=String(fromEl?.dataset?.targetName||target).trim();if(!target)return toast('当前节点没有配置上游返工目标','err');const reason=await afPrompt({title:`退回上游「${targetName}」重做`,message:`将重置「${targetName}」及其全部下游节点。请输入返工原因：`,defaultValue:'验证未通过，请上游修复后重新提交'});if(reason===null||reason===undefined)return;try{await api(`/api/runs/${runId}/reject`,{method:'POST',body:JSON.stringify(withHumanContext({nodeId,targetId:target,reason,context:readHumanContext(fromEl)}))});toast(`已退回「${targetName}」，开始重跑后续流程`,'ok');await renderApprovals();if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop')}catch(e){toast(e.message,'err')}}
function approvalStatusBadgeHTML(paused){
  const [tone,icon,label]=paused?['neutral','pause','已暂停']:['warn','pending-review','待确认'];
  return `<span class="hui-badge" data-tone="${tone}" data-stage-icon="${icon}">${huiIcon(icon)}<span class="hui-badge-label">${label}</span></span>`;
}
// ---------- 批量处理 ----------
// 审批动作仍然是「每次运行 × 节点」一次判定；批量只是在页面上把同一组
// /approve、/reject 接口串行调用一遍，逐条收集结果，不合并、不跳过校验。
function approvalKey(runId,nodeId){return `${runId}::${nodeId||''}`}
function approvalSelection(){
  if(!(state.approvalSelection instanceof Set))state.approvalSelection=new Set();
  return state.approvalSelection;
}
function approvalNodeDef(r){
  const nodeId=waitingNodeId(r);
  if(!nodeId)return null;
  return (r?.workflowSnapshot?.nodes||[]).find(n=>n.id===nodeId)||null;
}
function approvalSelectable(r){
  if(!r||r.status!=='waiting'||r.pauseRequested)return false;
  const nodeId=waitingNodeId(r),nr=r.nodes?.[nodeId];
  return !!nodeId&&nr?.status==='waiting_approval'&&!turnsExhausted(nr);
}
function approvalSelectedRuns(items){
  const selection=approvalSelection();
  return (items||[]).filter(r=>approvalSelectable(r)&&selection.has(approvalKey(r.id,waitingNodeId(r))));
}
function pruneApprovalSelection(items){
  const selection=approvalSelection(),valid=new Set((items||[]).filter(approvalSelectable).map(r=>approvalKey(r.id,waitingNodeId(r))));
  for(const key of [...selection])if(!valid.has(key))selection.delete(key);
  if(valid.size<2)selection.clear();
  return selection;
}
function approvalBatchEnabled(){return (state.approvalItems||[]).filter(approvalSelectable).length>=2}
function approvalSelectBoxHTML(r){
  if(!approvalSelectable(r)||!approvalBatchEnabled())return '';
  const key=approvalKey(r.id,waitingNodeId(r)),checked=approvalSelection().has(key)?' checked':'';
  return `<label class="ap-batch-check" title="选中后可批量处理"><input type="checkbox" data-ap-select="${escapeHTML(r.id)}" data-ap-node="${escapeHTML(waitingNodeId(r))}"${checked} aria-label="选中这条待确认"></label>`;
}
function approvalBatchBarHTML(items){
  const selectable=(items||[]).filter(approvalSelectable);
  if(selectable.length<2)return '';
  const chosen=approvalSelectedRuns(items),all=chosen.length===selectable.length,disabled=chosen.length?'':' disabled';
  return `<label class="ap-batch-check ap-batch-all"><input type="checkbox" data-ap-select-all${all?' checked':''}>全选可审批的 ${selectable.length} 条</label><span class="ap-batch-count" data-ap-batch-count>已选 ${chosen.length} 条</span><span class="ap-batch-tip">逐条执行原有审批，结果会汇总</span><span class="ap-batch-actions"><button type="button" class="button ghost small" data-ap-batch-reject${disabled}>批量退回上游</button><button type="button" class="button primary small" data-ap-batch-approve${disabled}>批量通过</button></span>`;
}
function refreshApprovalBatchUI(){
  const items=state.approvalItems||[],chosen=approvalSelectedRuns(items),selectable=items.filter(approvalSelectable);
  document.querySelectorAll('#approvalList [data-ap-select]').forEach(box=>{
    const on=approvalSelection().has(approvalKey(box.dataset.apSelect,box.dataset.apNode));
    box.checked=on;box.closest('.ap-card')?.classList.toggle('is-selected',on);
  });
  const all=document.querySelector('#approvalBatch [data-ap-select-all]');
  if(all)all.checked=selectable.length>0&&chosen.length===selectable.length;
  const count=document.querySelector('#approvalBatch [data-ap-batch-count]');
  if(count)count.textContent=`已选 ${chosen.length} 条`;
  document.querySelectorAll('#approvalBatch [data-ap-batch-approve],#approvalBatch [data-ap-batch-reject]').forEach(b=>{b.disabled=!chosen.length});
}
async function batchApproveApprovals(){
  const items=approvalSelectedRuns(state.approvalItems||[]);
  if(!items.length)return toast('请先勾选要批量通过的条目','err');
  if(!await afConfirm({title:`批量通过 ${items.length} 条`,message:`将逐条批准这 ${items.length} 条运行当前的人工确认节点，批准后各自继续下游。批量通过不会携带卡片里填写的补充上下文。`,confirmText:`确认通过 ${items.length} 条`}))return;
  const passed=[],failed=[];
  for(const r of items){
    const nodeId=waitingNodeId(r);
    try{await api(`/api/runs/${encodeURIComponent(r.id)}/approve`,{method:'POST',body:JSON.stringify({nodeId})});passed.push(approvalKey(r.id,nodeId))}
    catch(e){failed.push(`${r.workflowSnapshot?.name||r.id}：${e.message}`)}
  }
  passed.forEach(key=>approvalSelection().delete(key));
  await renderApprovals(false);
  if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
  if(!failed.length)return toast(`已批量通过 ${passed.length} 条`,'ok');
  toast(`已通过 ${passed.length} 条，${failed.length} 条失败：${failed.slice(0,3).join('；')}${failed.length>3?'…':''}`,'err');
}
async function batchRejectApprovals(){
  const items=approvalSelectedRuns(state.approvalItems||[]);
  if(!items.length)return toast('请先勾选要批量退回的条目','err');
  const nodesOf=r=>r.workflowSnapshot?.nodes||[];
  const withTarget=items.map(r=>({run:r,target:reworkTarget(approvalNodeDef(r),nodesOf(r))})).filter(x=>x.target);
  if(!withTarget.length)return toast('选中的运行都没有配置上游返工目标，只能逐条处理','err');
  const reason=await afPrompt({title:`批量退回 ${withTarget.length} 条`,message:`将把这些运行分别退回到各自配置的上游节点重做，并重置其下游；未配置返工目标的 ${items.length-withTarget.length} 条会跳过。请输入统一的返工原因：`,defaultValue:'验证未通过，请上游修复后重新提交',multiline:true,confirmText:'批量退回'});
  if(reason===null||reason===undefined||!String(reason).trim())return;
  const rejected=[],failed=[];
  for(const {run,target} of withTarget){
    const nodeId=waitingNodeId(run);
    try{await api(`/api/runs/${encodeURIComponent(run.id)}/reject`,{method:'POST',body:JSON.stringify({nodeId,targetId:target.id,reason:String(reason).trim()})});rejected.push(approvalKey(run.id,nodeId))}
    catch(e){failed.push(`${run.workflowSnapshot?.name||run.id}：${e.message}`)}
  }
  rejected.forEach(key=>approvalSelection().delete(key));
  await renderApprovals(false);
  if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
  const skipped=items.length-withTarget.length;
  toast(`已退回 ${rejected.length} 条${skipped?`，跳过 ${skipped} 条（无返工目标）`:''}${failed.length?`，${failed.length} 条失败：${failed.slice(0,3).join('；')}`:''}`,failed.length?'err':'ok');
}
function bindApprovalBatch(){
  const host=$('#approvalBatch');if(!host)return;
  const selectAll=host.querySelector('[data-ap-select-all]');
  if(selectAll)selectAll.onchange=()=>{
    const selection=approvalSelection();
    (state.approvalItems||[]).filter(approvalSelectable).forEach(r=>{
      const key=approvalKey(r.id,waitingNodeId(r));
      if(selectAll.checked)selection.add(key);else selection.delete(key);
    });
    refreshApprovalBatchUI();
  };
  const approve=host.querySelector('[data-ap-batch-approve]');if(approve)approve.onclick=()=>batchApproveApprovals();
  const reject=host.querySelector('[data-ap-batch-reject]');if(reject)reject.onclick=()=>batchRejectApprovals();
}

// The decision / paused panels are shared with the issue drawer and run detail, so
// only the card shell changes here; #approvalsView CSS reorders their buttons.
function approvalCardHTML(r){
  const nodeId=waitingNodeId(r),node=r.workflowSnapshot?.nodes?.find(n=>n.id===nodeId);
  const task=(state.data.tasks||[]).find(t=>t.runId===r.id),issue=task&&(state.data.issues||[]).find(i=>i.id===task.issueId);
  const alignRun=r.workflowId==='scheduled-baseline-align'||r.workflowSnapshot?.id==='scheduled-baseline-align';
  const repoName=r.repository?.name;
  const title=alignRun?(repoName?`${repoName} · 确认对齐基线`:'定时任务 · 确认对齐基线'):issue?.title||r.workflowSnapshot?.name||r.workflowId;
  const key=alignRun?'定时任务基线':issue?`${(state.data.projects||[]).find(p=>p.id===issue.projectId)?.key||'ISS'}-${issue.number}`:'未关联需求';
  const keyHTML=issue&&!alignRun?`<code class="ap-key">${escapeHTML(key)}</code>`:`<span class="ap-key">${escapeHTML(key)}</span>`;
  const sep='<span class="ap-sep" aria-hidden="true">·</span>';
  const sideButton=issue?`<button class="button ghost small" data-open-issue="${escapeHTML(issue.id)}">打开需求</button>`:`<button class="button ghost small" data-open-logs="${escapeHTML(r.id)}">${alignRun?'查看对齐详情':'排查日志'}</button>`;
  const more=`<div class="ap-more"><button type="button" class="ap-more-toggle" data-ap-more title="更多操作" aria-label="更多操作" aria-haspopup="menu" aria-expanded="false">${huiIcon('more-horizontal')}</button><div class="ap-more-menu" role="menu" hidden><button type="button" class="ap-menu-item danger" role="menuitem" data-cancel-run="${escapeHTML(r.id)}">${huiIcon('close')}<span>取消流程</span></button></div></div>`;
  const decision=r.pauseRequested?pausedRunPanelHTML(r):humanDecisionPanelHTML(r.id,nodeId,r.nodes?.[nodeId],node,r.workflowSnapshot?.nodes||[]);
  const reviewEvidence=typeof webuddyApprovalReviewHTML==='function'?webuddyApprovalReviewHTML(r,issue,title):'';
  const cardNoteKey=`${approvalKey(r.id,nodeId)}:${r.nodes?.[nodeId]?.attempt??0}:${r.pauseRequested?'paused':'waiting'}`;
  return `<div class="ap-card${approvalSelectable(r)&&approvalSelection().has(approvalKey(r.id,waitingNodeId(r)))?' is-selected':''}" data-approval-run-id="${escapeHTML(r.id)}" data-ap-note-key="${escapeHTML(cardNoteKey)}"><div class="ap-card-head">${approvalSelectBoxHTML(r)}<div class="ap-main"><div class="ap-head"><b>${escapeHTML(title)}</b>${approvalStatusBadgeHTML(r.pauseRequested)}</div><div class="ap-meta">${keyHTML}${sep}${r.pauseRequested?'暂停于':'卡在'}「${escapeHTML(node?.name||nodeId||'确认')}」${sep}已等待 ${escapeHTML(relativeTime(r.createdAt).replace(/前$/,''))}</div></div><div class="ap-side">${sideButton}${!r.pauseRequested?refreshRunSOPButtonHTML(r):''}${more}</div></div>${(reviewEvidence||decision)?`<div class="ap-body">${reviewEvidence}${decision}</div>`:''}</div>`;
}
function closeApprovalMoreMenus(except){
  document.querySelectorAll('#approvalsView .ap-more.is-open').forEach(more=>{
    if(more===except)return;
    more.classList.remove('is-open');
    more.querySelector('.ap-more-menu')?.setAttribute('hidden','');
    more.querySelector('[data-ap-more]')?.setAttribute('aria-expanded','false');
  });
}
let approvalMoreMenusBound=false;
function bindApprovalMoreMenus(host){
  host.querySelectorAll('[data-ap-more]').forEach(toggle=>toggle.onclick=()=>{
    const more=toggle.closest('.ap-more'),open=!more.classList.contains('is-open');
    closeApprovalMoreMenus(more);
    more.classList.toggle('is-open',open);
    more.querySelector('.ap-more-menu').hidden=!open;
    toggle.setAttribute('aria-expanded',String(open));
  });
  if(approvalMoreMenusBound)return;
  approvalMoreMenusBound=true;
  document.addEventListener('pointerdown',e=>{if(!(e.target instanceof Element)||!e.target.closest('#approvalsView .ap-more'))closeApprovalMoreMenus()});
  document.addEventListener('keydown',e=>{
    if(e.key!=='Escape')return;
    const open=document.querySelector('#approvalsView .ap-more.is-open');
    if(!open)return;
    const hadFocus=open.contains(document.activeElement);
    closeApprovalMoreMenus();
    if(hadFocus)open.querySelector('[data-ap-more]')?.focus();
  });
  document.addEventListener('scroll',e=>{if(!(e.target instanceof Element&&e.target.closest('.ap-more-menu')))closeApprovalMoreMenus()},true);
}
async function renderApprovals(background=false){
  let fetchOk=true;
  if(!background){try{const [runs,tasks,issues]=await Promise.all([api('/api/runs'),api('/api/tasks'),api('/api/issues')]);state.data.runs=runs;state.data.tasks=tasks;state.data.issues=issues}catch(e){fetchOk=false;toast(e.message,'err')}}
  try{
    const pid=encodeURIComponent(state.projectFilter||'');
    const crData=await api('/api/codereview/reviews?projectId='+pid+'&limit=50',{silent:true});
    state.webuddyReviews=(crData&&crData.reviews)||[];
  }catch(_){
    if(!Array.isArray(state.webuddyReviews))state.webuddyReviews=[];
  }
  const items=(await Promise.all(approvalItems().map(async summary=>{
    const cached=cachedRun(summary.id);
    if(cached?.workflowSnapshot?.nodes?.length)return {...cached,...summary,workflowSnapshot:cached.workflowSnapshot};
    try{
      const full=await api(`/api/runs/${encodeURIComponent(summary.id)}`,{silent:true});
      if(full?.id){
        const index=(state.data.runs||[]).findIndex(r=>r.id===full.id);
        if(index>=0)state.data.runs[index]=full;
        return full;
      }
    }catch(e){}
    return summary;
  }))).filter(r=>r.status==='waiting');
  $('#approvalLiveState').classList.toggle('active',items.length>0&&fetchOk);
  const updated=$('#approvalLiveState [data-updated]');
  if(updated){
    if(fetchOk){
      state.lastApprovalsSyncText=`更新于 ${new Date().toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit'})}`;
      updated.textContent=state.lastApprovalsSyncText;
    }else{
      updated.textContent=(state.lastApprovalsSyncText?`${state.lastApprovalsSyncText} · `:'')+'连接异常，重试中';
    }
  }
  updateApprovalBadge();
  const failedRuns=scopedRuns((state.data.runs||[]).filter(r=>{
    if(r.status!=='failed')return false;
    if(r.kind==='workspace'||r.workflowSnapshot?.collaborationMode==='group')return false;
    const uid=state.currentUser&&!state.currentUser.isGuest?Number(state.currentUser.id):0;
    const rid=Number(r.executionContext?.responsibleUserId||0);
    return !uid||rid===0||rid===uid;
  })).slice(0,12);
  $('#approvalStats').innerHTML=`<span class="issue-stat"><b>${items.length}</b> 条待确认</span>${failedRuns.length?`<span class="issue-stat" style="color:#dc2626"><b>${failedRuns.length}</b> 条执行失败待处理</span>`:''}`;
  state.approvalItems=items;pruneApprovalSelection(items);
  const batch=$('#approvalBatch');
  if(batch){batch.innerHTML=approvalBatchBarHTML(items);batch.hidden=!batch.innerHTML;bindApprovalBatch()}
  const host=$('#approvalList');
  const savedCardInputs=new Map();
  host.querySelectorAll('.ap-card[data-ap-note-key]').forEach(card=>{
    const noteKey=card.dataset.apNoteKey;
    if(!noteKey)return;
    const ta=card.querySelector('textarea[data-human-context]');
    const target=card.querySelector('select[data-reject-target]');
    const detailsOpen=Boolean(ta?.closest('details')?.open);
    if((ta&&(ta.value||document.activeElement===ta||detailsOpen))||target){
      savedCardInputs.set(noteKey,{
        value:ta?ta.value:'',
        detailsOpen,
        focused:Boolean(ta&&document.activeElement===ta),
        selStart:ta&&typeof ta.selectionStart==='number'?ta.selectionStart:(ta?ta.value.length:0),
        selEnd:ta&&typeof ta.selectionEnd==='number'?ta.selectionEnd:(ta?ta.value.length:0),
        selDir:ta?.selectionDirection||'none',
        rejectTargetValue:target?target.value:null,
      });
    }
  });
  const failedSectionHTML=failedRuns.length
    ? `<div style="margin-top:${items.length?18:0}px"><div style="font-size:13px;font-weight:700;color:#dc2626;margin:0 0 10px">${window.wbIcon?wbIcon('alert-triangle',14):''} 执行失败 · 待你处理（${failedRuns.length}）</div>${failedRuns.map(r=>{
        const issue=issueForRun(r);
        const issueTag=issue?(issue.key||`#${issue.number}`):'';
        const title=escapeHTML(issue?.title||r.workflowName||r.workflowSnapshot?.name||r.workflowId||r.id);
        const failedNode=Object.entries(r.nodes||{}).find(([,nr])=>nr&&nr.status==='failed');
        const failedNodeName=failedNode?((r.workflowSnapshot?.nodes||[]).find(n=>n.id===failedNode[0])?.name||failedNode[0]):'';
        const subMeta=[issueTag,r.workflowName||r.workflowSnapshot?.name||'',failedNodeName?`卡在「${failedNodeName}」`:''].filter(Boolean).join(' · ');
        const errText=escapeHTML((r.error||failedNode?.[1]?.error||'节点执行失败，点击进入查看 AI 诊断与一键调整方案').slice(0,180));
        return `<div class="approval-card" style="border-color:rgba(220,38,38,.28);margin-bottom:10px;padding:12px 14px;border-radius:12px;border:1px solid rgba(220,38,38,.28);background:var(--surface,#fff)"><div class="ap-head" style="display:flex;justify-content:space-between;align-items:center;gap:12px;flex-wrap:wrap"><div class="ap-title-row" style="display:flex;align-items:center;gap:8px;min-width:0"><span class="callout-badge failed" style="flex-shrink:0;padding:2px 8px;border-radius:999px;background:rgba(220,38,38,.12);color:#dc2626;font-size:11.5px;font-weight:600">执行失败</span><b style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${title}</b></div><div class="ap-actions" style="display:flex;align-items:center;gap:8px;flex-shrink:0"><button type="button" class="button primary small" data-open-logs="${escapeHTML(r.id)}">查看诊断并一键修复 →</button><button type="button" class="button ghost small" data-cancel-run="${escapeHTML(r.id)}">忽略此失败</button></div></div>${subMeta?`<div style="margin:4px 0 0;font-size:12px;color:var(--muted)">${escapeHTML(subMeta)}</div>`:''}<p style="margin:4px 0 0;font-size:12px;color:var(--muted)">${errText}</p></div>`;
      }).join('')}</div>`
    : '';
  host.innerHTML=(items.map(approvalCardHTML).join('')+failedSectionHTML)||`<div class="approval-empty"><div class="empty-box"><span class="ap-empty-icon">${huiIcon('check')}</span><b>没有需要你拍板或处理异常的需求</b><p>流程停在人工确认节点或发生异常失败时会出现在这里。</p></div></div>`;
  host.querySelectorAll('[data-open-issue]').forEach(b=>b.onclick=()=>openIssueDetail(b.dataset.openIssue,'sop'));
  host.querySelectorAll('[data-open-logs]').forEach(b=>b.onclick=()=>openRunFromId(b.dataset.openLogs,{forceRuns:true}));
  host.querySelectorAll('[data-cancel-run]').forEach(b=>b.onclick=()=>{closeApprovalMoreMenus();cancelRunFlow(b.dataset.cancelRun)});
  host.querySelectorAll('[data-wb-open-review]').forEach(b=>b.onclick=()=>{if(typeof window.openWebuddyCodeReview==='function')window.openWebuddyCodeReview(b.dataset.wbOpenReview)});
  host.querySelectorAll('[data-wb-new-review-run]').forEach(b=>b.onclick=()=>{if(typeof window.openNewWebuddyCodeReview==='function')window.openNewWebuddyCodeReview({runId:b.dataset.wbNewReviewRun,issueId:b.dataset.wbNewReviewIssue,title:b.dataset.wbNewReviewTitle})});
  bindApprovalMoreMenus(host);
  host.querySelectorAll('[data-ap-select]').forEach(box=>{box.onchange=()=>{const key=approvalKey(box.dataset.apSelect,box.dataset.apNode);if(box.checked)approvalSelection().add(key);else approvalSelection().delete(key);refreshApprovalBatchUI()}});
  bindWaitingActions(host);
  if(savedCardInputs.size){
    host.querySelectorAll('.ap-card[data-ap-note-key]').forEach(card=>{
      const saved=savedCardInputs.get(card.dataset.apNoteKey);
      if(!saved)return;
      if(saved.rejectTargetValue!==null){
        const target=card.querySelector('select[data-reject-target]');
        if(target&&[...target.options].some(o=>o.value===saved.rejectTargetValue))target.value=saved.rejectTargetValue;
      }
      const ta=card.querySelector('textarea[data-human-context]');
      if(ta){
        if(saved.detailsOpen){const d=ta.closest('details');if(d)d.open=true}
        ta.value=saved.value;
        ta.dispatchEvent(new Event('input',{bubbles:true}));
        if(saved.focused){
          ta.focus({preventScroll:true});
          try{ta.setSelectionRange(saved.selStart,saved.selEnd,saved.selDir)}catch(_){}
        }
      }
    });
  }
  void renderWebuddyReviewApprovals(items);
}
