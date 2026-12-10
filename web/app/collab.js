// Collaborative topics use the shell's API, Markdown renderer, and theme tokens.
const collabUI = {projectId: '', topics: [], detail: null, revision: 0};
function collabLinkedTopic() {
  if (location.hash.startsWith('#collab:')) return decodeURIComponent(location.hash.slice(8));
  if (location.hash.startsWith('#/collab/')) return decodeURIComponent(location.hash.slice(9));
  return new URL(location.href).searchParams.get('topicId') || '';
}
function collabURL(id = collabUI.detail?.topic.id) { return '/api/collab/topics/' + encodeURIComponent(id); }
function collabAction(fn) { return async event => { try { await fn(event); } catch (e) { toast(e.message); } }; }
async function loadCollabView() {
  const revision = ++collabUI.revision;
  try {
    const topics = await api('/api/collab/topics?projectId=' + encodeURIComponent(collabUI.projectId));
    const id = collabLinkedTopic() || topics[0]?.id;
    const detail = id ? await api(collabURL(id)) : null;
    if (revision !== collabUI.revision) return;
    collabUI.topics = topics; collabUI.detail = detail; collabRender();
  } catch (e) { if(revision === collabUI.revision) $('#collabRoot').textContent = e.message; toast(e.message); }
}
async function collabSelect(id) {
  const revision = ++collabUI.revision;
  const detail = await api(collabURL(id));
  if (revision !== collabUI.revision) return;
  collabUI.detail = detail;
  history.pushState(null, '', '#collab:' + encodeURIComponent(id));
  collabRender();
}
function collabRender() {
  const root = $('#collabRoot'), d = collabUI.detail, t = d?.topic;
  const esc = escapeHTML;
  root.innerHTML = `<div class="ct-workspace">
    <aside class="ct-topics"><label>项目<select id="ctProject"><option value="">全部项目</option>${(state.data?.projects || []).map(p => `<option value="${esc(p.id)}" ${collabUI.projectId === p.id ? 'selected' : ''}>${esc(p.name)}</option>`).join('')}</select></label>
    <nav aria-label="协作议题">${collabUI.topics.map(topic => `<button class="ct-topic ${topic.id === t?.id ? 'selected' : ''}" data-topic="${esc(topic.id)}"><strong>${esc(topic.title)}</strong><span>${esc(topic.status)} · ${topic.sourceCount} 素材 · ${topic.auditCount} 评审</span></button>`).join('') || '<p>暂无协作议题</p>'}</nav>
    <form id="ctNew"><label>议题标题<input name="title" required placeholder="新议题标题"></label><button type="submit">+ 新建协作议题</button></form></aside>
    ${t ? `<main class="ct-document"><form id="ctDoc"><div class="ct-toolbar"><input name="title" aria-label="议题标题" required value="${esc(t.title)}"><select name="status" aria-label="议题状态">${['draft','active','resolved'].map(s => `<option ${s===t.status?'selected':''} value="${s}">${({draft:'草稿',active:'进行中',resolved:'已解决'})[s]}</option>`).join('')}</select><button type="button" id="ctDeleteTopic">删除议题</button></div>
    <div class="ct-toolbar"><code>doc.md</code><button type="button" id="ctPreviewToggle" aria-pressed="false">预览</button></div>
    <textarea id="ctMarkdown" name="docMarkdown" aria-label="文档 Markdown" spellcheck="false">${esc(t.docMarkdown)}</textarea><div id="ctPreview" class="markdown-body" hidden></div>
    <div class="ct-meta"><label>基线分支<input name="baseBranch" value="${esc(t.baseBranch)}"></label><label>验收 Commit SHA<input name="headCommitSha" value="${esc(t.headCommitSha)}"></label><label>仓库 ID<input name="repositoryId" value="${esc(t.repositoryId)}"></label></div><button type="submit">保存文档</button><span id="ctSaveState" role="status"></span></form>
    <section class="ct-sources" id="ctSources" tabindex="0" aria-label="源头素材箱，可拖放文件或粘贴图片"><div class="ct-toolbar"><h2>源头素材箱 <code>sources/</code></h2><label class="ct-upload">上传文件<input id="ctFiles" type="file" multiple></label></div><p>拖入文件，或在此粘贴图片 · 每个文件最多 15 MB</p><div id="ctSourceList"></div></section></main>
    <aside class="ct-timeline"><form id="ctEntry"><label>时间线<select name="kind"><option value="comment">评论</option><option value="ai_audit">发布 AI 评审卡</option><option value="ai_session">发布 AI 会话卡</option><option value="fix_receipt">修复回执</option></select></label><div class="ct-meta"><label>Agent 名称<input name="agentName"></label><label>验收 Commit SHA<input name="commitSha" value="${esc(t.headCommitSha)}"></label></div><label>摘要<input name="summary"></label><label>内容 Markdown<textarea name="bodyMarkdown" required rows="5"></textarea></label><details><summary>完整 AI 会话记录（可选）</summary><textarea name="sessionTranscript" aria-label="完整 AI 会话记录" rows="5"></textarea></details><button type="submit">发布</button></form><div id="ctEntries"></div></aside>` : '<main class="ct-empty">创建议题，开始编写协作文档。</main>'}
    </div>`;
  $('#ctProject').onchange = collabAction(async e => {
    collabUI.projectId = e.target.value; collabUI.detail = null;
    const url = new URL(location.href); url.searchParams.delete('topicId'); url.hash = '/collab'; history.replaceState(null, '', url); await loadCollabView();
  });
  root.querySelectorAll('[data-topic]').forEach(button => button.onclick = collabAction(() => collabSelect(button.dataset.topic)));
  $('#ctNew').onsubmit = collabAction(async e => {
    e.preventDefault(); const form = e.currentTarget;
    const topic = await api('/api/collab/topics', {method:'POST', body:JSON.stringify({title:form.elements.title.value, projectId:collabUI.projectId})});
    collabUI.topics = await api('/api/collab/topics?projectId=' + encodeURIComponent(collabUI.projectId)); await collabSelect(topic.id);
  });
  if (!t) return;
  $('#ctDoc').onsubmit = collabAction(async e => {
    e.preventDefault(); const form = e.currentTarget;
    const saved = await api(collabURL(t.id), {method:'PUT', body:JSON.stringify(Object.fromEntries(new FormData(form)))});
    if(collabUI.detail?.topic.id !== t.id) return;
    collabUI.detail.topic = saved; $('#ctSaveState').textContent = '已保存';
    const topic = collabUI.topics.find(x => x.id === t.id); if(topic) Object.assign(topic, saved);
    const title = root.querySelector(`[data-topic="${CSS.escape(t.id)}"] strong`); if(title) title.textContent = saved.title;
  });
  $('#ctPreviewToggle').onclick = () => {
    const editor = $('#ctMarkdown'), preview = $('#ctPreview');
    editor.hidden = !editor.hidden; preview.hidden = !editor.hidden;
    if(editor.hidden) preview.innerHTML = renderMarkdown(editor.value);
    $('#ctPreviewToggle').textContent = editor.hidden ? '编辑' : '预览'; $('#ctPreviewToggle').setAttribute('aria-pressed', String(editor.hidden));
  };
  $('#ctDeleteTopic').onclick = collabAction(async () => {
    if (!(await afConfirm('删除议题及其全部附件和时间线？'))) return;
    await api(collabURL(t.id),{method:'DELETE'});collabUI.detail=null;
    const url=new URL(location.href);url.hash='/collab';url.searchParams.delete('topicId');history.replaceState(null,'',url);await loadCollabView();
  });
  $('#ctFiles').onchange = collabAction(async e => {await collabUpload(Array.from(e.target.files), t.id);e.target.value='';});
  const box = $('#ctSources');
  box.ondragover = e => {e.preventDefault();box.classList.add('dragging');};
  box.ondragleave = () => box.classList.remove('dragging');
  box.ondrop = collabAction(async e => {e.preventDefault();box.classList.remove('dragging');await collabUpload(Array.from(e.dataTransfer.files),t.id);});
  box.onpaste = collabAction(async e => {
    const files=Array.from(e.clipboardData.items).filter(x=>x.kind==='file'&&x.type.startsWith('image/')).map(x=>x.getAsFile()).filter(Boolean);
    if(files.length){e.preventDefault();await collabUpload(files.map(f=>new File([f], `${crypto.randomUUID()}-${f.name}`, {type:f.type})),t.id);}
  });
  $('#ctEntry').onsubmit = collabAction(async e => {
    e.preventDefault();const form=e.currentTarget;
    await api(collabURL(t.id)+'/entries',{method:'POST',body:JSON.stringify(Object.fromEntries(new FormData(form)))});
    form.reset();await collabRefreshCards(t.id);
  });
  collabRenderSources();collabRenderEntries();
}
async function collabUpload(files, topicId) {
  for(const file of files){
    if(file.size>15*1024*1024)throw new Error(`${file.name} 超过 15 MB`);
    const data=new FormData();data.append('file',file);await api(collabURL(topicId)+'/sources',{method:'POST',body:data});
    await collabRefreshCards(topicId);
  }
}
async function collabRefreshCards(topicId) {
  const detail=await api(collabURL(topicId));if(collabUI.detail?.topic.id!==topicId)return;
  collabUI.detail.sources=detail.sources;collabUI.detail.entries=detail.entries;collabRenderSources();collabRenderEntries();
}
function collabRenderSources() {
  const {sources,topic}=collabUI.detail;
  $('#ctSourceList').innerHTML=sources.map(s=>`<article class="ct-source">${s.mimeType.startsWith('image/')?`<a href="${escapeHTML(s.downloadUrl)}" target="_blank" rel="noopener"><img src="${escapeHTML(s.downloadUrl)}" alt="${escapeHTML(s.fileName)}" loading="lazy"></a>`:''}<a href="${escapeHTML(s.downloadUrl)}" download>${escapeHTML(s.fileName)}</a><code>${escapeHTML(s.repoRelativePath)}</code><button data-delete-source="${escapeHTML(s.id)}">删除</button></article>`).join('');
  $('#ctSourceList').querySelectorAll('[data-delete-source]').forEach(button=>button.onclick=collabAction(async()=>{
    if(!(await afConfirm('删除此附件？')))return;await api(collabURL(topic.id)+'/sources/'+encodeURIComponent(button.dataset.deleteSource),{method:'DELETE'});await collabRefreshCards(topic.id);
  }));
}
function collabRenderEntries() {
  const {entries,topic}=collabUI.detail,esc=escapeHTML;
  $('#ctEntries').innerHTML=[...entries].reverse().map(e=>`<article class="ct-card ${e.kind==='fix_receipt'?'ct-receipt':''}" data-entry="${esc(e.id)}"><header><strong>${esc(({comment:'评论',ai_audit:'AI 评审',ai_session:'AI 会话',fix_receipt:'修复回执'})[e.kind])}</strong><span>${esc(e.agentName||e.authorName)} · ${esc(new Date(e.createdAt).toLocaleString())}</span></header>${e.commitSha?`<code>Commit ${esc(e.commitSha)}</code>`:''}<h3>${esc(e.summary)}</h3>${e.kind==='ai_audit'?`<div class="ct-checklist">${(e.items||[]).map(item=>`<div data-item="${esc(item.id)}" class="${item.dismissed?'dismissed':''}"><p>${esc(item.text)}</p><label><input type="checkbox" name="checked" ${item.checked?'checked':''}>采纳</label><label><input type="checkbox" name="dismissed" ${item.dismissed?'checked':''}>划掉暂不处理</label><input name="humanNote" aria-label="人工批注" placeholder="人工批注" value="${esc(item.humanNote)}"></div>`).join('')}</div><button data-save-items>保存批注</button><details><summary>查看评审原文</summary><div class="markdown-body">${renderMarkdown(e.bodyMarkdown)}</div></details>`:`<div class="markdown-body">${renderMarkdown(e.bodyMarkdown)}</div>`}${e.sessionTranscript?`<details><summary>查看完整会话</summary><pre>${esc(e.sessionTranscript)}</pre></details>`:''}${['ai_audit','ai_session'].includes(e.kind)?'<button data-drop>生成并复制 Drop 指令</button>':''}</article>`).join('');
  $('#ctEntries').querySelectorAll('[data-entry]').forEach(card=>{
    const entryId=card.dataset.entry;
    const save=async()=>{
      const items=Array.from(card.querySelectorAll('[data-item]')).map(row=>({id:row.dataset.item,checked:row.querySelector('[name=checked]').checked,dismissed:row.querySelector('[name=dismissed]').checked,humanNote:row.querySelector('[name=humanNote]').value}));
      await api(collabURL(topic.id)+'/entries/'+encodeURIComponent(entryId),{method:'PATCH',body:JSON.stringify({items})});
    };
    card.querySelectorAll('[name=dismissed]').forEach(input=>input.onchange=()=>input.closest('[data-item]').classList.toggle('dismissed',input.checked));
    const saveButton=card.querySelector('[data-save-items]');if(saveButton)saveButton.onclick=collabAction(async()=>{await save();toast('批注已保存');});
    const drop=card.querySelector('[data-drop]');if(drop)drop.onclick=collabAction(async()=>{
      if(saveButton)await save();
      const {bundle}=await api(collabURL(topic.id)+'/entries/'+encodeURIComponent(entryId)+'/build-drop',{method:'POST',body:'{}'});
      await navigator.clipboard.writeText(bundle.promptMarkdown);toast('Drop 指令已复制');
    });
  });
}
