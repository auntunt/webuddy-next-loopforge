// Collaborative topics: Git-backed live doc, source archival, Anthropic-style high-signal AI audit cards, and lightweight batch swipe review.
const collabUI = {projectId: '', topics: [], detail: null, revision: 0, centerTab: 'doc', swipe: {items: [], index: 0, passed: [], rejected: []}};
function collabLinkedTopic() {
  if (location.hash.startsWith('#collab:')) return decodeURIComponent(location.hash.slice(8));
  if (location.hash.startsWith('#/collab/')) return decodeURIComponent(location.hash.slice(9));
  return new URL(location.href).searchParams.get('topicId') || '';
}
function collabURL(id = collabUI.detail?.topic.id) { return '/api/collab/topics/' + encodeURIComponent(id); }
function collabAction(fn) { return async event => { try { await fn(event); } catch (e) { toast(e.message); } }; }
function collabParseMetrics(raw) {
  if (!raw || !String(raw).trim()) return [];
  try {
    const obj = JSON.parse(raw);
    if (obj && typeof obj === 'object' && !Array.isArray(obj)) return Object.entries(obj);
  } catch (_) {}
  return [];
}
async function loadCollabView() {
  const revision = ++collabUI.revision;
  try {
    const topics = await api('/api/collab/topics?projectId=' + encodeURIComponent(collabUI.projectId));
    const id = collabLinkedTopic() || topics[0]?.id;
    const detail = id ? await api(collabURL(id)) : null;
    if (revision !== collabUI.revision) return;
    collabUI.topics = topics; collabUI.detail = detail; collabRender();
  } catch (e) { if (revision === collabUI.revision) $('#collabRoot').textContent = e.message; toast(e.message); }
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
  const metrics = t ? collabParseMetrics(t.metricsJson) : [];
  root.innerHTML = `<div class="ct-workspace">
    <aside class="ct-topics"><label>项目<select id="ctProject"><option value="">全部项目</option>${(state.data?.projects || []).map(p => `<option value="${esc(p.id)}" ${collabUI.projectId === p.id ? 'selected' : ''}>${esc(p.name)}</option>`).join('')}</select></label>
    <nav aria-label="协作议题">${collabUI.topics.map(topic => `<button class="ct-topic ${topic.id === t?.id ? 'selected' : ''}" data-topic="${esc(topic.id)}"><strong>${esc(topic.title)}</strong><span>${esc(({draft:'草稿',active:'进行中',resolved:'已解决'})[topic.status] || topic.status)} · ${topic.sourceCount} 素材 · ${topic.auditCount} 评审</span></button>`).join('') || '<p>暂无协作议题</p>'}</nav>
    <form id="ctNew"><label>议题标题<input name="title" required placeholder="新议题标题"></label><button type="submit">+ 新建协作议题</button></form></aside>
    ${t ? `<main class="ct-document">
      <div class="ct-factbar" aria-label="实时事实状态条">
        <span class="ct-pill ct-pill-status">${esc(({draft:'草稿',active:'进行中',resolved:'已解决'})[t.status] || t.status)}</span>
        ${t.baseBranch ? `<span class="ct-pill ct-pill-mono">分支 ${esc(t.baseBranch)}</span>` : ''}
        ${t.headCommitSha ? `<span class="ct-pill ct-pill-mono">HEAD ${esc(t.headCommitSha)}</span>` : ''}
        <span class="ct-pill">${(d.sources || []).length} 素材</span>
        <span class="ct-pill">${(d.entries || []).filter(x => x.kind === 'ai_audit').length} 评审</span>
        ${metrics.map(([k, v]) => `<span class="ct-pill ct-pill-metric"><strong>${esc(k)}</strong> ${esc(String(v))}</span>`).join('')}
      </div>
      <div class="ct-mode-tabs" role="tablist">
        <button type="button" role="tab" class="ct-tab ${collabUI.centerTab === 'doc' ? 'active' : ''}" data-center-tab="doc">文档 &amp; 源头素材</button>
        <button type="button" role="tab" class="ct-tab ${collabUI.centerTab === 'swipe' ? 'active' : ''}" data-center-tab="swipe">快筛审校视图</button>
      </div>
      <div id="ctDocPane" ${collabUI.centerTab === 'doc' ? '' : 'hidden'}>
        <form id="ctDoc"><div class="ct-toolbar"><input name="title" aria-label="议题标题" required value="${esc(t.title)}"><select name="status" aria-label="议题状态">${['draft','active','resolved'].map(s => `<option ${s===t.status?'selected':''} value="${s}">${({draft:'草稿',active:'进行中',resolved:'已解决'})[s]}</option>`).join('')}</select><button type="button" id="ctPromoteRule">固化为团队规则</button><button type="button" id="ctDeleteTopic">删除议题</button></div>
        <div class="ct-toolbar"><code>doc.md</code><button type="button" id="ctPreviewToggle" aria-pressed="false">预览</button></div>
        <textarea id="ctMarkdown" name="docMarkdown" aria-label="文档 Markdown" spellcheck="false">${esc(t.docMarkdown)}</textarea><div id="ctPreview" class="markdown-body" hidden></div>
        <div class="ct-meta"><label>基线分支<input name="baseBranch" value="${esc(t.baseBranch)}"></label><label>验收 Commit SHA<input name="headCommitSha" value="${esc(t.headCommitSha)}"></label><label>仓库 ID<input name="repositoryId" value="${esc(t.repositoryId)}"></label></div>
        <label>产物指标 JSON（可选，如 <code>{"题库总数":572,"基础题":"11%"}</code>）<input name="metricsJson" placeholder='{"题库总数":572,"基础题":"11%"}' value="${esc(t.metricsJson || '')}"></label>
        <button type="submit" class="ct-btn-primary">保存文档</button><span id="ctSaveState" role="status"></span></form>
        <section class="ct-sources" id="ctSources" tabindex="0" aria-label="源头素材箱，可拖放文件或粘贴图片"><div class="ct-toolbar"><h2>源头素材箱 <code>sources/</code></h2><label class="ct-upload">上传文件<input id="ctFiles" type="file" multiple></label></div><p>拖入文件，或在此粘贴图片 · 每个文件最多 15 MB</p><div id="ctSourceList"></div></section>
      </div>
      <div id="ctSwipePane" ${collabUI.centerTab === 'swipe' ? '' : 'hidden'}></div>
    </main>
    <aside class="ct-timeline"><form id="ctEntry"><label>时间线<select name="kind"><option value="comment">评论</option><option value="ai_audit">发布 AI 评审卡（自动分级）</option><option value="ai_session">发布 AI 会话卡</option><option value="fix_receipt">修复回执</option></select></label><div class="ct-meta"><label>Agent 名称<input name="agentName" placeholder="如 Claude · 林伊默"></label><label>验收 Commit SHA<input name="commitSha" value="${esc(t.headCommitSha)}"></label></div><label>摘要<input name="summary" placeholder="一句话概括结论"></label><label>内容 Markdown（支持 [BUG]/[NIT]/[PRE-EXISTING] 前缀自动分级）<textarea name="bodyMarkdown" required rows="5"></textarea></label><details><summary>完整 AI 会话记录（可选）</summary><textarea name="sessionTranscript" aria-label="完整 AI 会话记录" rows="5"></textarea></details><button type="submit" class="ct-btn-primary">发布</button></form><div id="ctEntries"></div></aside>` : '<main class="ct-empty">创建议题，开始编写协作文档。</main>'}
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
  root.querySelectorAll('[data-center-tab]').forEach(btn => btn.onclick = () => {
    collabUI.centerTab = btn.dataset.centerTab;
    collabRender();
  });
  $('#ctDoc').onsubmit = collabAction(async e => {
    e.preventDefault(); const form = e.currentTarget;
    const payload = Object.fromEntries(new FormData(form));
    if (collabUI.detail?.topic?.updatedAt) payload.expectedUpdatedAt = collabUI.detail.topic.updatedAt;
    const saved = await api(collabURL(t.id), {method:'PUT', body:JSON.stringify(payload)});
    if (collabUI.detail?.topic.id !== t.id) return;
    collabUI.detail.topic = saved; $('#ctSaveState').textContent = '已保存';
    const topic = collabUI.topics.find(x => x.id === t.id); if (topic) Object.assign(topic, saved);
    collabRender();
    $('#ctSaveState').textContent = '已保存';
  });
  $('#ctPromoteRule').onclick = collabAction(async () => {
    const content = $('#ctMarkdown').value.trim();
    if (!content) { toast('文档内容为空，无法固化'); return; }
    await api('/api/webuddy/kb/shared', {method:'POST', body:JSON.stringify({
      title: t.title + ' · 固化规则',
      summary: '从协作议题固化沉淀的团队硬规则',
      content,
      sourceType: 'collab_rule',
      sourceProjectId: t.projectId || '',
      tags: ['collab-rule', t.slug],
    })});
    toast('已固化至团队共享知识库');
  });
  $('#ctPreviewToggle').onclick = () => {
    const editor = $('#ctMarkdown'), preview = $('#ctPreview');
    editor.hidden = !editor.hidden; preview.hidden = !editor.hidden;
    if (editor.hidden) preview.innerHTML = renderMarkdown(editor.value);
    $('#ctPreviewToggle').textContent = editor.hidden ? '编辑' : '预览'; $('#ctPreviewToggle').setAttribute('aria-pressed', String(editor.hidden));
  };
  $('#ctDeleteTopic').onclick = collabAction(async () => {
    if (!(await afConfirm('删除议题及其全部附件和时间线？'))) return;
    await api(collabURL(t.id), {method:'DELETE'}); collabUI.detail = null;
    const url = new URL(location.href); url.hash = '/collab'; url.searchParams.delete('topicId'); history.replaceState(null, '', url); await loadCollabView();
  });
  $('#ctFiles').onchange = collabAction(async e => { await collabUpload(Array.from(e.target.files), t.id); e.target.value = ''; });
  const box = $('#ctSources');
  box.ondragover = e => { e.preventDefault(); box.classList.add('dragging'); };
  box.ondragleave = () => box.classList.remove('dragging');
  box.ondrop = collabAction(async e => { e.preventDefault(); box.classList.remove('dragging'); await collabUpload(Array.from(e.dataTransfer.files), t.id); });
  box.onpaste = collabAction(async e => {
    const files = Array.from(e.clipboardData.items).filter(x => x.kind === 'file' && x.type.startsWith('image/')).map(x => x.getAsFile()).filter(Boolean);
    if (files.length) { e.preventDefault(); await collabUpload(files.map(f => new File([f], `${crypto.randomUUID()}-${f.name}`, {type:f.type})), t.id); }
  });
  $('#ctEntry').onsubmit = collabAction(async e => {
    e.preventDefault(); const form = e.currentTarget;
    await api(collabURL(t.id) + '/entries', {method:'POST', body:JSON.stringify(Object.fromEntries(new FormData(form)))});
    form.reset(); await collabRefreshCards(t.id);
  });
  collabRenderSources(); collabRenderEntries(); collabRenderSwipe(t);
}
async function collabUpload(files, topicId) {
  for (const file of files) {
    if (file.size > 15 * 1024 * 1024) throw new Error(`${file.name} 超过 15 MB`);
    const data = new FormData(); data.append('file', file); await api(collabURL(topicId) + '/sources', {method:'POST', body:data});
    await collabRefreshCards(topicId);
  }
}
async function collabRefreshCards(topicId) {
  const detail = await api(collabURL(topicId)); if (collabUI.detail?.topic.id !== topicId) return;
  collabUI.detail.sources = detail.sources; collabUI.detail.entries = detail.entries; collabRenderSources(); collabRenderEntries();
}
function collabRenderSources() {
  const {sources, topic} = collabUI.detail;
  $('#ctSourceList').innerHTML = sources.map(s => `<article class="ct-source">${s.mimeType.startsWith('image/') ? `<a href="${escapeHTML(s.downloadUrl)}" target="_blank" rel="noopener"><img src="${escapeHTML(s.downloadUrl)}" alt="${escapeHTML(s.fileName)}" loading="lazy"></a>` : ''}<a href="${escapeHTML(s.downloadUrl)}" download>${escapeHTML(s.fileName)}</a><code>${escapeHTML(s.repoRelativePath)}</code><button data-delete-source="${escapeHTML(s.id)}">删除</button></article>`).join('');
  $('#ctSourceList').querySelectorAll('[data-delete-source]').forEach(button => button.onclick = collabAction(async () => {
    if (!(await afConfirm('删除此附件？'))) return; await api(collabURL(topic.id) + '/sources/' + encodeURIComponent(button.dataset.deleteSource), {method:'DELETE'}); await collabRefreshCards(topic.id);
  }));
}
function collabRenderAuditRow(item) {
  const esc = escapeHTML;
  const cat = item.category || 'bug';
  const sev = item.severity || (cat === 'bug' ? 'medium' : 'low');
  const sevLabel = ({high:'高危', medium:'中危', low:'低'})[sev] || sev;
  return `<div data-item="${esc(item.id)}" class="ct-audit-item ct-cat-${esc(cat)} ${item.dismissed ? 'dismissed' : ''}">
    <div class="ct-audit-head">
      <span class="ct-sev ct-sev-${esc(sev)}">${esc(sevLabel)}</span>
      ${item.filePath ? `<code class="ct-loc">${esc(item.filePath)}</code>` : ''}
      <select name="category" aria-label="问题分级" class="ct-cat-select">
        <option value="bug" ${cat === 'bug' ? 'selected' : ''}>Bug</option>
        <option value="nit" ${cat === 'nit' ? 'selected' : ''}>Nit</option>
        <option value="pre_existing" ${cat === 'pre_existing' ? 'selected' : ''}>历史遗留</option>
      </select>
    </div>
    <p>${esc(item.text)}</p>
    <div class="ct-audit-controls">
      <label><input type="checkbox" name="checked" ${item.checked ? 'checked' : ''}>采纳</label>
      <label><input type="checkbox" name="dismissed" ${item.dismissed ? 'checked' : ''}>划掉暂不处理</label>
    </div>
    <input name="humanNote" aria-label="人工批注" placeholder="人工批注（如：全局排查同类问题）" value="${esc(item.humanNote || '')}">
  </div>`;
}
function collabRenderAuditGroups(items) {
  const bugs = items.filter(i => !i.category || i.category === 'bug');
  const nits = items.filter(i => i.category === 'nit');
  const pre = items.filter(i => i.category === 'pre_existing');
  let html = '';
  if (bugs.length) {
    html += `<div class="ct-group ct-group-bug"><div class="ct-group-title">高信号 Bug（${bugs.length}）</div>${bugs.map(collabRenderAuditRow).join('')}</div>`;
  }
  if (nits.length) {
    html += `<details class="ct-group ct-group-nit"><summary class="ct-group-title">Nit 建议（${nits.length} · 默认折叠）</summary>${nits.map(collabRenderAuditRow).join('')}</details>`;
  }
  if (pre.length) {
    html += `<details class="ct-group ct-group-pre"><summary class="ct-group-title">历史遗留 Pre-existing（${pre.length} · 不阻断）</summary>${pre.map(collabRenderAuditRow).join('')}</details>`;
  }
  return html || '<p class="ct-muted">暂无拆条项</p>';
}
function collabRenderEntries() {
  const {entries, topic} = collabUI.detail, esc = escapeHTML;
  $('#ctEntries').innerHTML = [...entries].reverse().map(e => `<article class="ct-card ct-kind-${esc(e.kind)} ${e.kind === 'fix_receipt' ? 'ct-receipt' : ''}" data-entry="${esc(e.id)}"><header><div class="ct-card-top"><strong>${esc(({comment:'评论',ai_audit:'AI 评审',ai_session:'AI 会话',fix_receipt:'修复回执'})[e.kind])}</strong>${e.commitSha ? `<code class="ct-sha">${esc(e.commitSha)}</code>` : ''}</div><span>${esc(e.agentName || e.authorName)} · ${esc(new Date(e.createdAt).toLocaleString())}</span></header>${e.summary ? `<h3>${esc(e.summary)}</h3>` : ''}${e.kind === 'ai_audit' ? `<div class="ct-checklist">${collabRenderAuditGroups(e.items || [])}</div><div class="ct-card-actions"><button data-save-items>保存批注</button><button data-drop class="ct-btn-primary">生成并复制 Drop 指令</button></div><details><summary>查看评审原文</summary><div class="markdown-body">${renderMarkdown(e.bodyMarkdown)}</div></details>` : `<div class="markdown-body">${renderMarkdown(e.bodyMarkdown)}</div>${e.kind === 'ai_session' ? '<div class="ct-card-actions"><button data-drop class="ct-btn-primary">生成并复制 Drop 指令</button></div>' : ''}`}${e.sessionTranscript ? `<details><summary>查看完整会话</summary><pre>${esc(e.sessionTranscript)}</pre></details>` : ''}</article>`).join('');
  $('#ctEntries').querySelectorAll('[data-entry]').forEach(card => {
    const entryId = card.dataset.entry;
    const save = async () => {
      const items = Array.from(card.querySelectorAll('[data-item]')).map(row => ({
        id: row.dataset.item,
        category: row.querySelector('[name=category]')?.value || 'bug',
        checked: row.querySelector('[name=checked]').checked,
        dismissed: row.querySelector('[name=dismissed]').checked,
        humanNote: row.querySelector('[name=humanNote]').value,
      }));
      await api(collabURL(topic.id) + '/entries/' + encodeURIComponent(entryId), {method:'PATCH', body:JSON.stringify({items})});
    };
    card.querySelectorAll('[name=dismissed]').forEach(input => input.onchange = () => input.closest('[data-item]').classList.toggle('dismissed', input.checked));
    const saveButton = card.querySelector('[data-save-items]');
    if (saveButton) saveButton.onclick = collabAction(async () => { await save(); await collabRefreshCards(topic.id); toast('批注已保存'); });
    const drop = card.querySelector('[data-drop]');
    if (drop) drop.onclick = collabAction(async () => {
      if (saveButton) await save();
      const {bundle} = await api(collabURL(topic.id) + '/entries/' + encodeURIComponent(entryId) + '/build-drop', {method:'POST', body:'{}'});
      await navigator.clipboard.writeText(bundle.promptMarkdown); toast('Drop 指令已复制');
    });
  });
}
function collabRenderSwipe(topic) {
  const pane = $('#ctSwipePane');
  if (!pane) return;
  const sw = collabUI.swipe, esc = escapeHTML;
  const cur = sw.items[sw.index];
  pane.innerHTML = `<div class="ct-swipe-box">
    <div class="ct-toolbar"><h2>非研发快筛审校（如题库/产物逐条过审）</h2><span class="ct-pill">已通过 ${sw.passed.length} · 已驳回 ${sw.rejected.length}</span></div>
    ${sw.items.length === 0 ? `<label>粘贴 JSON 数组（如 <code>[{"title":"题1","content":"..."}]</code>）或每行一条待审条目<textarea id="ctSwipeInput" rows="7" placeholder='[{"title":"AI基础-01","content":"什么是Transformer注意力机制？"}]'></textarea></label><button type="button" id="ctSwipeLoad" class="ct-btn-primary">开始快筛</button>` :
      cur ? `<div class="ct-swipe-card"><div class="ct-swipe-progress">第 ${sw.index + 1} / ${sw.items.length} 条</div><h3>${esc(cur.title || ('条目 #' + (sw.index + 1)))}</h3><pre>${esc(cur.content || JSON.stringify(cur, null, 2))}</pre><input id="ctSwipeReason" placeholder="若驳回，一句话写原因（可选）"><div class="ct-card-actions"><button type="button" id="ctSwipeReject">✕ 驳回（进修改清单）</button><button type="button" id="ctSwipePass" class="ct-btn-primary">✓ 通过</button><button type="button" id="ctSwipeReset">重新导入</button></div></div>` :
      `<div class="ct-swipe-done"><h3>本批 ${sw.items.length} 条已全部筛完</h3><p>通过 ${sw.passed.length} 条，驳回 ${sw.rejected.length} 条。</p><div class="ct-card-actions">${sw.rejected.length ? '<button type="button" id="ctSwipePublish" class="ct-btn-primary">将驳回项发布为 AI 评审卡</button>' : ''}<button type="button" id="ctSwipeReset">开始下一批</button></div></div>`}
  </div>`;
  const loadBtn = $('#ctSwipeLoad');
  if (loadBtn) loadBtn.onclick = () => {
    const raw = $('#ctSwipeInput').value.trim();
    if (!raw) return;
    let items = [];
    try {
      const parsed = JSON.parse(raw);
      if (Array.isArray(parsed)) items = parsed.map((x, idx) => typeof x === 'string' ? {title: `条目 #${idx + 1}`, content: x} : x);
    } catch (_) {
      items = raw.split('\n').map(s => s.trim()).filter(Boolean).map((line, idx) => ({title: `条目 #${idx + 1}`, content: line}));
    }
    collabUI.swipe = {items, index: 0, passed: [], rejected: []};
    collabRenderSwipe(topic);
  };
  const passBtn = $('#ctSwipePass');
  if (passBtn) passBtn.onclick = () => { sw.passed.push(cur); sw.index++; collabRenderSwipe(topic); };
  const rejectBtn = $('#ctSwipeReject');
  if (rejectBtn) rejectBtn.onclick = () => { sw.rejected.push({item: cur, reason: $('#ctSwipeReason').value.trim() || '质量不达标需重修'}); sw.index++; collabRenderSwipe(topic); };
  const resetBtn = $('#ctSwipeReset');
  if (resetBtn) resetBtn.onclick = () => { collabUI.swipe = {items: [], index: 0, passed: [], rejected: []}; collabRenderSwipe(topic); };
  const pubBtn = $('#ctSwipePublish');
  if (pubBtn) pubBtn.onclick = collabAction(async () => {
    const body = sw.rejected.map((r, i) => `${i + 1}. [BUG] ${r.item.title || ('条目 ' + (i + 1))}：${r.reason}`).join('\n');
    await api(collabURL(topic.id) + '/entries', {method:'POST', body:JSON.stringify({
      kind: 'ai_audit',
      authorKind: 'human',
      agentName: '快筛审校清单',
      commitSha: topic.headCommitSha || '',
      summary: `快筛审校：通过 ${sw.passed.length} / 驳回 ${sw.rejected.length}`,
      bodyMarkdown: body,
    })});
    collabUI.swipe = {items: [], index: 0, passed: [], rejected: []};
    collabUI.centerTab = 'doc';
    await collabRefreshCards(topic.id);
    collabRender();
    toast('已将驳回项发布为评审卡');
  });
}
