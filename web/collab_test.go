package web

import (
	"os/exec"
	"testing"
)

func TestCollabDeepLinksAndSelection(t *testing.T) {
	script := `
const fs=require('node:fs'),vm=require('node:vm'),assert=require('node:assert/strict');
const loc={hash:'#collab:ct_one',href:'http://example.test/?view=collab&topicId=ct_query'};
const context={URL,location:loc,history:{pushState(_s,_t,url){loc.hash=url}},console};
vm.createContext(context);vm.runInContext(fs.readFileSync('app/collab.js','utf8'),context);
assert.equal(vm.runInContext('collabLinkedTopic()',context),'ct_one');
loc.hash='#/collab/ct_two';assert.equal(vm.runInContext('collabLinkedTopic()',context),'ct_two');
loc.hash='';assert.equal(vm.runInContext('collabLinkedTopic()',context),'ct_query');
vm.runInContext('collabRender=()=>{}',context);
let finishFirst;context.api=path=>path.endsWith('ct_first')?new Promise(resolve=>finishFirst=resolve):Promise.resolve({workItem:{id:'ct_second'}});
(async()=>{
 const first=vm.runInContext("collabSelect('ct_first')",context);
 await vm.runInContext("collabSelect('ct_second')",context);
 finishFirst({workItem:{id:'ct_first'}});await first;
 assert.equal(vm.runInContext('collabUI.detail.topic.id',context),'ct_second');
 assert.equal(loc.hash,'#collab:ct_second');
})().catch(e=>{console.error(e);process.exitCode=1});
`
	cmd := exec.Command("node", "-e", script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("collab navigation: %v\n%s", err, output)
	}
}
