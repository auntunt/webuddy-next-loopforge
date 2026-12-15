import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

for (const mode of ['contributor','writer','unavailable']) {
  test(`merge controls respect ${mode} permissions without merging`, async t => {
    const app=await loadApp();t.after(app.close);
    app.router.post('/api/runs/permission-run/merge-pr', call=>{
      assert.equal(call.body.checkOnly,true);
      assert.equal(call.body.prUrl,'https://github.com/upstream/project/pull/1');
      if(mode==='unavailable')return {status:502,body:{error:'权限查询失败'}};
      return {canMerge:mode==='writer',reason:mode==='writer'?'':'等待维护者审核合并'};
    });
    const host=app.document.createElement('div');
    host.innerHTML=`<a href="https://github.com/upstream/project/pull/1">查看 PR</a>
      <button data-drawer-merge-pr="permission-run" data-pr-url="https://github.com/upstream/project/pull/1">一键合入 PR</button>
      <button data-merge-release-pr="permission-run" data-pr-url="https://github.com/upstream/project/pull/1">合入并发版</button>`;
    app.document.body.append(host);
    app.window.checkRunMergePermissions(host);
    assert.equal(host.querySelector('button').disabled,true);
    await settle(8);
    const button=host.querySelector('button');
    assert.equal(button.disabled,mode!=='writer');
    assert.equal(button.textContent,mode==='writer'?'一键合入 PR':mode==='contributor'?'等待维护者合并':'合并权限未确认');
    assert.equal(host.querySelector('a').getAttribute('href'),'https://github.com/upstream/project/pull/1');
    if(mode==='contributor')assert.equal(host.querySelector('[data-merge-release-pr]').hidden,true);
    assert.equal(app.router.calls.filter(c=>c.path==='/api/runs/permission-run/merge-pr').length,1);
  });
}
