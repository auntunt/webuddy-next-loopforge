/* Webuddy 4-Pillar ADE: 6-Dimension SVG Taste Graph & Knowledge Feedback Loop */
(function (root) {
  const tasteUI = {
    report: null,
    loading: false,
    error: '',
    selectedDim: '',
    projectId: '',
  };

  function esc(v) {
    if (typeof root.escapeHTML === 'function') return root.escapeHTML(v);
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function notify(msg, type) {
    if (typeof root.toast === 'function') root.toast(msg, type || 'info');
  }

  async function req(url, opts) {
    if (typeof root.api === 'function') {
      return root.api(url, opts);
    }
    const res = await fetch(url, Object.assign({
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
    }, opts || {}));
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
    return data;
  }

  function currentProjectId(explicit) {
    return String(explicit || tasteUI.projectId || (root.state && root.state.projectFilter) || '').trim();
  }

  function dimTone(status) {
    if (status === 'distilled') return 'success';
    if (status === 'partial') return 'warn';
    return 'error';
  }

  function dimStatusLabel(status) {
    if (status === 'distilled') return '已沉淀';
    if (status === 'partial') return '待补全';
    return '盲区';
  }

  function atomTone(status) {
    if (status === 'published') return 'success';
    if (status === 'approved') return 'info';
    if (status === 'dismissed') return 'muted';
    return 'warn';
  }

  function buildRadarSVG(report) {
    const dims = Array.isArray(report?.dimensions) && report.dimensions.length
      ? report.dimensions
      : [
          { id: 'architecture', label: '架构边界', saturation: 0, status: 'blindspot' },
          { id: 'coding_taste', label: '编码品味', saturation: 0, status: 'blindspot' },
          { id: 'anti_pattern', label: '避坑红线', saturation: 0, status: 'blindspot' },
          { id: 'workflow', label: '协作流程', saturation: 0, status: 'blindspot' },
          { id: 'domain_rule', label: '业务规则', saturation: 0, status: 'blindspot' },
          { id: 'tooling', label: '工具环境', saturation: 0, status: 'blindspot' },
        ];
    const cx = 180;
    const cy = 160;
    const maxR = 104;
    const count = dims.length;

    const ringPolygons = [0.25, 0.5, 0.75, 1].map((ratio) => {
      const pts = dims.map((_, idx) => {
        const angle = (-Math.PI / 2) + (idx * 2 * Math.PI) / count;
        const x = cx + Math.cos(angle) * maxR * ratio;
        const y = cy + Math.sin(angle) * maxR * ratio;
        return `${x.toFixed(1)},${y.toFixed(1)}`;
      }).join(' ');
      return `<polygon points="${pts}" fill="none" stroke="var(--hui-border)" stroke-width="1" stroke-dasharray="${ratio === 1 ? 'none' : '3 3'}"/>`;
    }).join('');

    const axes = dims.map((dim, idx) => {
      const angle = (-Math.PI / 2) + (idx * 2 * Math.PI) / count;
      const x2 = cx + Math.cos(angle) * maxR;
      const y2 = cy + Math.sin(angle) * maxR;
      const lx = cx + Math.cos(angle) * (maxR + 24);
      const ly = cy + Math.sin(angle) * (maxR + 24);
      const anchor = Math.abs(Math.cos(angle)) < 0.2 ? 'middle' : (Math.cos(angle) > 0 ? 'start' : 'end');
      const shortLabel = String(dim.label || dim.id).slice(0, 6);
      const active = tasteUI.selectedDim === dim.id;
      return `
        <line x1="${cx}" y1="${cy}" x2="${x2.toFixed(1)}" y2="${y2.toFixed(1)}" stroke="var(--hui-border-strong)" stroke-width="1"/>
        <text x="${lx.toFixed(1)}" y="${ly.toFixed(1)}" text-anchor="${anchor}" dominant-baseline="middle"
          fill="${active ? 'var(--hui-accent)' : 'var(--hui-text)'}" font-size="11.5" font-weight="${active ? '700' : '500'}"
          style="cursor:pointer" data-taste-dim-select="${esc(dim.id)}">${esc(shortLabel)} ${Number(dim.saturation || 0)}%</text>
      `;
    }).join('');

    const dataPoints = dims.map((dim, idx) => {
      const angle = (-Math.PI / 2) + (idx * 2 * Math.PI) / count;
      const sat = Math.max(8, Math.min(100, Number(dim.saturation || 0)));
      const r = (sat / 100) * maxR;
      return {
        dim,
        x: cx + Math.cos(angle) * r,
        y: cy + Math.sin(angle) * r,
      };
    });

    const polyStr = dataPoints.map(p => `${p.x.toFixed(1)},${p.y.toFixed(1)}`).join(' ');
    const dots = dataPoints.map(p => {
      const toneColor = p.dim.status === 'distilled'
        ? 'var(--hui-success)'
        : (p.dim.status === 'partial' ? 'var(--hui-warn)' : 'var(--hui-error)');
      return `<circle cx="${p.x.toFixed(1)}" cy="${p.y.toFixed(1)}" r="5" fill="${toneColor}" stroke="var(--hui-surface)" stroke-width="2" style="cursor:pointer" data-taste-dim-select="${esc(p.dim.id)}"/>`;
    }).join('');

    return `
      <svg class="ade-taste-svg" viewBox="0 0 360 320" role="img" aria-label="六维工程品味图谱">
        ${ringPolygons}
        ${axes}
        <polygon points="${polyStr}" fill="var(--hui-accent-soft)" fill-opacity="0.72" stroke="var(--hui-accent)" stroke-width="2"/>
        ${dots}
        <circle cx="${cx}" cy="${cy}" r="18" fill="var(--hui-surface)" stroke="var(--hui-border-strong)" stroke-width="1"/>
        <text x="${cx}" y="${cy}" text-anchor="middle" dominant-baseline="middle" fill="var(--hui-text)" font-size="12" font-weight="700">${Number(report?.overallScore || 0)}%</text>
      </svg>
    `;
  }

  function renderInto(host, opts) {
    if (!host) return;
    const o = opts || {};
    const pid = currentProjectId(o.projectId);
    const report = tasteUI.report;
    const dims = report?.dimensions || [];
    const atoms = (report?.atoms || []).filter(a => !tasteUI.selectedDim || a.dimension === tasteUI.selectedDim);
    const advice = report?.blindSpotAdvice || [];

    if (tasteUI.loading && !report) {
      host.innerHTML = `<div class="ade-card"><p class="ade-ev-detail">正在加载 6 维工程品味图谱…</p></div>`;
      return;
    }

    host.innerHTML = `
      <section class="ade-card" data-ade-taste-graph="1">
        <div class="ade-card-head">
          <div>
            <div class="ade-meta-row">
              <span class="hui-badge" data-tone="accent"><span class="hui-badge-label">Taste Graph · 6 维品味蒸馏</span></span>
              <span class="hui-badge" data-tone="${Number(report?.overallScore || 0) >= 60 ? 'success' : 'warn'}"><span class="hui-badge-label">综合饱和度 ${Number(report?.overallScore || 0)}%</span></span>
            </div>
            <h3 class="ade-editorial-title" style="margin:6px 0 2px;font-size:19px">工程品味图谱与知识沉淀闭环</h3>
            <p class="ade-smart-subtitle">复核打回、业务签收与团队决议自动蒸馏为品味原子，一键发布至共享知识库并注入后续 WorkItem 规则基线。</p>
          </div>
          <div class="ade-meta-row">
            ${tasteUI.selectedDim ? `<button type="button" class="button ghost small" id="adeTasteClearDim">显示全部维度</button>` : ''}
            <button type="button" class="button ghost small" id="adeTasteRefreshBtn">刷新图谱</button>
          </div>
        </div>

        ${tasteUI.error ? `<div class="ade-entry-item" style="border-color:var(--hui-error);color:var(--hui-error)">${esc(tasteUI.error)}</div>` : ''}

        <div class="ade-taste-layout">
          <div class="ade-taste-svg-box">
            ${buildRadarSVG(report)}
            <div class="ade-meta-row" style="justify-content:center">
              ${dims.map(d => `
                <button type="button" class="hui-badge" data-tone="${dimTone(d.status)}" data-size="sm" data-taste-dim-select="${esc(d.id)}" style="cursor:pointer">
                  <span class="hui-badge-label">${esc(d.label)} · ${dimStatusLabel(d.status)} (${Number(d.distilledCount || 0)}/${Number(d.candidateCount || 0)})</span>
                </button>
              `).join('')}
            </div>
            ${advice.length ? `
              <div class="ade-ev-detail" style="width:100%;border-top:1px solid var(--hui-border-soft);padding-top:8px">
                <strong>盲区补全建议：</strong>
                <ul style="margin:4px 0 0 16px;padding:0">
                  ${advice.slice(0, 3).map(line => `<li>${esc(line)}</li>`).join('')}
                </ul>
              </div>
            ` : ''}
          </div>

          <div class="ade-taste-atoms">
            <form id="adeTasteAtomForm" class="ade-atom-card">
              <strong style="font-size:13px">新增工程品味 / 经验规则</strong>
              <div class="ade-policy-drawer" style="border-top:0;padding-top:4px">
                <div class="ade-field">
                  <label for="adeTasteDimInput">维度</label>
                  <select id="adeTasteDimInput" name="dimension">
                    <option value="architecture">架构边界与分层</option>
                    <option value="coding_taste">编码品味与风格</option>
                    <option value="anti_pattern">避坑红线与纠偏</option>
                    <option value="workflow">研发协作与流程</option>
                    <option value="domain_rule">业务规则与约束</option>
                    <option value="tooling">工具链与环境约定</option>
                  </select>
                </div>
                <div class="ade-field">
                  <label for="adeTasteTitleInput">规则标题</label>
                  <input id="adeTasteTitleInput" name="title" placeholder="例如：高风险目录变更必须先做 TMH 影响核验" required>
                </div>
              </div>
              <div class="ade-field">
                <label for="adeTasteRuleInput">规则正文</label>
                <textarea id="adeTasteRuleInput" name="rule" rows="2" placeholder="输入可执行、可验证的团队工程约定…" required></textarea>
              </div>
              <div class="ade-smart-toolbar">
                <span class="ade-smart-subtitle">保存为候选品味原子后，可一键发布至共享知识库。</span>
                <button type="submit" class="button primary small">添加品味原子</button>
              </div>
            </form>

            ${atoms.length === 0
              ? `<div class="ade-atom-card"><p class="ade-ev-detail" style="margin:0">当前筛选下暂无品味原子。可在下方填写新增，或在 WorkItem 复核/签收后点击「沉淀到品味与知识库」。</p></div>`
              : atoms.map(atom => `
                <article class="ade-atom-card" data-taste-atom-id="${esc(atom.id)}">
                  <div class="ade-ev-box-head">
                    <div class="ade-meta-row">
                      <strong>${esc(atom.title)}</strong>
                      <span class="hui-badge" data-tone="${atomTone(atom.status)}" data-size="sm"><span class="hui-badge-label">${esc(atom.status)}</span></span>
                      <span class="hui-badge" data-tone="neutral" data-size="sm"><span class="hui-badge-label">${esc(atom.dimension)}</span></span>
                    </div>
                    <div class="ade-meta-row">
                      ${atom.status !== 'published'
                        ? `<button type="button" class="button primary small" data-taste-publish="${esc(atom.id)}" data-promote-rule="1">发布到知识库并晋升规则</button>`
                        : `<span class="hui-badge" data-tone="success" data-size="sm"><span class="hui-badge-label">已入库 ${esc(atom.sharedKbId || '')}</span></span>`}
                    </div>
                  </div>
                  <div class="ade-ev-detail">${esc(atom.rule)}</div>
                  ${atom.rationale ? `<div class="ade-smart-subtitle">${esc(atom.rationale)}</div>` : ''}
                </article>
              `).join('')}
          </div>
        </div>
      </section>
    `;

    host.querySelector('#adeTasteRefreshBtn')?.addEventListener('click', () => loadReport(host, pid));
    host.querySelector('#adeTasteClearDim')?.addEventListener('click', () => {
      tasteUI.selectedDim = '';
      renderInto(host, o);
    });
    host.querySelectorAll('[data-taste-dim-select]').forEach((el) => {
      el.addEventListener('click', () => {
        const dim = el.getAttribute('data-taste-dim-select') || '';
        tasteUI.selectedDim = tasteUI.selectedDim === dim ? '' : dim;
        renderInto(host, o);
      });
    });

    const form = host.querySelector('#adeTasteAtomForm');
    if (form) {
      form.addEventListener('submit', async (ev) => {
        ev.preventDefault();
        const fd = new FormData(form);
        try {
          await req('/api/v1/taste/atoms', {
            method: 'POST',
            body: JSON.stringify({
              projectId: pid,
              dimension: String(fd.get('dimension') || 'workflow'),
              title: String(fd.get('title') || '').trim(),
              rule: String(fd.get('rule') || '').trim(),
              sourceTool: 'manual',
            }),
          });
          notify('已添加工程品味原子', 'ok');
          await loadReport(host, pid);
        } catch (err) {
          notify(err.message || '添加品味原子失败', 'err');
        }
      });
    }

    host.querySelectorAll('[data-taste-publish]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const atomId = btn.getAttribute('data-taste-publish') || '';
        if (!atomId) return;
        btn.disabled = true;
        try {
          await req('/api/v1/taste/publish', {
            method: 'POST',
            body: JSON.stringify({
              atomId,
              projectId: pid,
              scope: pid ? 'project' : 'org',
              mandatory: true,
              promoteAsRule: btn.getAttribute('data-promote-rule') === '1',
            }),
          });
          notify('已发布至共享知识库并晋升为工程规则', 'ok');
          await loadReport(host, pid);
          if (typeof o.onPublished === 'function') o.onPublished();
        } catch (err) {
          notify(err.message || '发布知识库失败', 'err');
          btn.disabled = false;
        }
      });
    });
  }

  async function loadReport(host, projectId, opts) {
    const pid = currentProjectId(projectId);
    tasteUI.projectId = pid;
    tasteUI.loading = true;
    tasteUI.error = '';
    if (host) renderInto(host, Object.assign({}, opts, { projectId: pid }));
    try {
      const qs = pid ? ('?projectId=' + encodeURIComponent(pid)) : '';
      tasteUI.report = await req('/api/v1/taste/report' + qs, { silent: true });
    } catch (err) {
      tasteUI.error = err.message || '加载品味图谱失败';
    } finally {
      tasteUI.loading = false;
      if (host) renderInto(host, Object.assign({}, opts, { projectId: pid }));
    }
    return tasteUI.report;
  }

  async function distillFromWorkItem(workItemId, note) {
    return req('/api/v1/taste/distill-from-work-item', {
      method: 'POST',
      body: JSON.stringify({ workItemId, note: String(note || '').trim() }),
    });
  }

  root.WebuddyTasteGraph = {
    state: tasteUI,
    buildRadarSVG,
    renderInto,
    loadReport,
    distillFromWorkItem,
  };
})(typeof window !== 'undefined' ? window : globalThis);
