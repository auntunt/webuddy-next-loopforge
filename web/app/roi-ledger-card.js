/* Webuddy 2.0 1-Ticket ROI Ledger Card */
(function (root) {
  function esc(v) {
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function ic(name, size) {
    return typeof root.wbIcon === 'function' ? root.wbIcon(name, size || 13) : '';
  }

  function notify(msg) {
    if (typeof root.toast === 'function') root.toast(msg);
  }

  async function reqJSON(url, opts) {
    const res = await fetch(
      url,
      Object.assign({ headers: { 'Content-Type': 'application/json' }, credentials: 'same-origin' }, opts || {})
    );
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || ('请求失败: ' + res.status));
    return data;
  }

  function formatTokens(n) {
    const v = Number(n || 0);
    if (v >= 1000000) return (v / 1000000).toFixed(2) + 'M';
    if (v >= 1000) return (v / 1000).toFixed(1) + 'k';
    return String(Math.round(v));
  }

  function toMarkdown(roi) {
    const d = roi || {};
    return [
      '# 1-Ticket ROI 交付价值账本',
      '',
      `- **工单标识**: ${d.ticketId || '-'} ${d.issueNumber ? '(#' + d.issueNumber + ')' : ''}`,
      `- **需求标题**: ${d.title || '-'}`,
      `- **Token 消耗**: ${d.tokensUsed || 0} Tokens`,
      `- **模型花费**: ¥${Number(d.costCny || 0).toFixed(2)} ($${Number(d.costUsd || 0).toFixed(3)})`,
      `- **执行耗时**: ${Number(d.executionMinutes || 0).toFixed(1)} 分钟`,
      `- **预计节省人工工时**: ${Number(d.estimatedManualHoursSaved || 0).toFixed(1)} 小时`,
      `- **拦截高危阻断缺陷**: ${d.blockingDefectsCaught || 0} 项`,
      `- **研发兜底认领盲区**: ${d.blindSpotsAcknowledged || 0} 处`,
      `- **新增永久业务底线**: ${d.newGuardrailsPinned || 0} 条`,
      `- **真机自动回归通过**: ${d.autoTestPassed || 0} 项`,
      `- **综合 ROI 倍数**: ${Number(d.roiMultiple || 0).toFixed(1)}x`,
      `- **交付方式**: ${d.deliveryMode || '-'}${d.deliveredPr ? ' (' + d.deliveredPr + ')' : ''}`,
      `- **生成时间**: ${d.generatedAt || '-'}`,
    ].join('\n');
  }

  function downloadFile(filename, content, mimeType) {
    try {
      const blob = new Blob([content], { type: mimeType });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = filename;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      return true;
    } catch (_) {
      return false;
    }
  }

  function renderInto(container, opts) {
    if (!container) return;
    const o = opts || {};
    const d = o.roiData || {};
    const ticketId = d.ticketId || o.ticketId || '';

    if (o.loading) {
      container.innerHTML =
        '<div class="wb-roi-card">' +
          '<div style="display:flex;align-items:center;gap:8px;color:var(--muted)">' +
            ic('loader-2', 14) + ' <span>正在生成 1-Ticket ROI 账本…</span>' +
          '</div>' +
        '</div>';
      return;
    }

    if (o.error && !d.ticketId) {
      container.innerHTML =
        '<div class="wb-roi-card">' +
          '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">' +
            '<strong style="font-size:14px">' + ic('award', 14) + ' 1-Ticket ROI 账本</strong>' +
            '<span class="wb-badge neutral">' + esc(o.error) + '</span>' +
          '</div>' +
        '</div>';
      return;
    }

    const costCny = Number(d.costCny || 0);
    const costUsd = Number(d.costUsd || 0);
    const savedHours = Number(d.estimatedManualHoursSaved || 0);
    const execMin = Number(d.executionMinutes || 0);
    const defects = Number(d.blockingDefectsCaught || 0);
    const guardrails = Number(d.newGuardrailsPinned || 0);
    const roiMultiple = Number(d.roiMultiple || 0);

    container.innerHTML =
      '<div class="wb-roi-card" data-roi-ledger-card="1">' +
        '<div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">' +
          '<div>' +
            '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">' +
              '<strong style="font-size:14.5px">' + ic('award', 15) + ' 1-Ticket ROI 交付价值账本</strong>' +
              (ticketId ? '<span class="wb-badge info">工单 ' + esc(ticketId) + '</span>' : '') +
              (roiMultiple > 0 ? '<span class="wb-badge state-signoff">ROI ' + roiMultiple.toFixed(1) + 'x</span>' : '') +
            '</div>' +
            '<div class="wb-subtitle" style="margin-top:3px">' +
              esc(d.title || '首单即可量化成本、工时节省、拦截高危缺陷与新增护栏资产') +
            '</div>' +
          '</div>' +
          '<div class="wb-actions">' +
            '<button type="button" class="button ghost small" id="wbRoiExportMd">' + ic('clipboard-copy', 12) + ' 导出 Markdown</button>' +
            '<button type="button" class="button ghost small" id="wbRoiExportJson">' + ic('download', 12) + ' 导出 JSON</button>' +
          '</div>' +
        '</div>' +

        '<div class="wb-roi-grid">' +
          '<div class="wb-roi-metric">' +
            '<span class="wb-roi-metric-label">模型算力花费</span>' +
            '<span class="wb-roi-metric-val">¥' + costCny.toFixed(2) + '</span>' +
            '<span style="font-size:11px;color:var(--muted)">$' + costUsd.toFixed(3) + ' · ' + formatTokens(d.tokensUsed) + ' Tokens</span>' +
          '</div>' +
          '<div class="wb-roi-metric">' +
            '<span class="wb-roi-metric-label">预计节省人工工时</span>' +
            '<span class="wb-roi-metric-val">' + savedHours.toFixed(1) + ' h</span>' +
            '<span style="font-size:11px;color:var(--muted)">自动执行耗时 ' + execMin.toFixed(1) + ' 分钟</span>' +
          '</div>' +
          '<div class="wb-roi-metric">' +
            '<span class="wb-roi-metric-label">拦截高危阻断缺陷</span>' +
            '<span class="wb-roi-metric-val">' + defects + '</span>' +
            '<span style="font-size:11px;color:var(--muted)">已认领技术盲区 ' + Number(d.blindSpotsAcknowledged || 0) + ' 处</span>' +
          '</div>' +
          '<div class="wb-roi-metric">' +
            '<span class="wb-roi-metric-label">新增永久护栏底线</span>' +
            '<span class="wb-roi-metric-val">' + guardrails + '</span>' +
            '<span style="font-size:11px;color:var(--muted)">真机回归通过 ' + Number(d.autoTestPassed || 0) + ' 项</span>' +
          '</div>' +
        '</div>' +
      '</div>';

    container.querySelector('#wbRoiExportMd')?.addEventListener('click', () => {
      const md = toMarkdown(d);
      if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
        navigator.clipboard.writeText(md).then(() => notify('已复制 1-Ticket ROI 账本 Markdown')).catch(() => {
          downloadFile('roi-' + (ticketId || 'ticket') + '.md', md, 'text/markdown;charset=utf-8');
        });
      } else {
        downloadFile('roi-' + (ticketId || 'ticket') + '.md', md, 'text/markdown;charset=utf-8');
        notify('已导出 1-Ticket ROI 账本 Markdown');
      }
    });

    container.querySelector('#wbRoiExportJson')?.addEventListener('click', () => {
      const raw = JSON.stringify(d, null, 2);
      if (downloadFile('roi-' + (ticketId || 'ticket') + '.json', raw, 'application/json;charset=utf-8')) {
        notify('已导出 1-Ticket ROI 账本 JSON');
      }
    });
  }

  async function fetchAndRender(container, opts) {
    if (!container) return;
    const o = Object.assign({}, opts || {});
    const ticketId = o.ticketId || (o.review && (o.review.issueId || o.review.id)) || '';
    const spaceId = o.spaceId || '';
    if (!ticketId && !spaceId) {
      renderInto(container, Object.assign({}, o, { error: '暂无关联工单' }));
      return;
    }
    renderInto(container, Object.assign({}, o, { loading: true }));
    const endpoints = [];
    if (ticketId) endpoints.push('/api/insights/v1/tickets/' + encodeURIComponent(ticketId) + '/roi');
    if (spaceId) endpoints.push('/api/v1/work-items/' + encodeURIComponent(spaceId) + '/roi');
    let lastErr = '';
    for (const url of endpoints) {
      try {
        const data = await reqJSON(url);
        if (container.isConnected) renderInto(container, Object.assign({}, o, { roiData: data }));
        return data;
      } catch (err) {
        lastErr = err.message || '加载失败';
      }
    }
    if (container.isConnected) {
      renderInto(container, Object.assign({}, o, { error: lastErr || 'ROI 数据暂未生成' }));
    }
    return null;
  }

  root.WebuddyROILedgerCard = {
    renderInto,
    fetchAndRender,
    toMarkdown,
  };
})(typeof window !== 'undefined' ? window : globalThis);
