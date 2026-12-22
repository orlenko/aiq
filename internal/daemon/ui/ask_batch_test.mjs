import test from 'node:test';
import assert from 'node:assert/strict';
import {runAskBatch} from './app.js';

// Only what a batch draws: a notice holding text and buttons.
const document={createElement:tag=>({tag,textContent:'',disabled:false,addEventListener(_type,fn){this.fn=fn;},click(){if(!this.disabled)this.fn();}})};
const revision=n=>String(n).padStart(64,'0');
function fixture(n){
  let serial=100;const rows=new Map(Array.from({length:n},(_,i)=>[String(i+1),{id:String(i+1),state:'open',revision:revision(i+1)}]));
  const notice={hidden:true,children:[],replaceChildren(...c){this.children=c;},append(...c){this.children.push(...c);}};
  const f={rows,notice,calls:[],undone:null,active:true,proceed:true,before:null,after:null,
    items:[...rows.values()].map(r=>({id:r.id,revision:r.revision,action:'dismiss'})),
    button:text=>notice.children.find(c=>c.tag==='button'&&c.textContent===text),
    get text(){return notice.children[0].textContent;},
    open:()=>[...rows.values()].filter(r=>r.state==='open').map(r=>r.id),
    run:(items=f.items)=>runAskBatch(document,{notice,items,workspace:'/invented/build',active:()=>f.active,proceed:()=>f.proceed,undo:next=>{f.undone=next;},
      send:async item=>{
        f.calls.push(item.id);f.before?.(item);const r=rows.get(item.id);
        if(r.revision!==item.revision)throw Object.assign(Error('changed'),{code:'conflict'});
        r.state=item.action==='dismiss'?'dismissed':'open';r.revision=revision(serial++);f.after?.(item);
        return {data:{...r}};
      }})};
  return f;
}
test('a batch reports progress and offers Undo for exactly the confirmed asks',async()=>{
  const f=fixture(50);f.before=item=>{if(item.id==='12')assert.equal(f.text,'Dismissing 12 of 50 in /invented/build…');};
  await f.run();assert.deepEqual(f.open(),[]);assert.equal(f.text,'50 asks dismissed in /invented/build.');
  const undo=f.button('Undo 50');undo.click();undo.click();assert.equal(f.undone.length,50);
  f.before=null;await f.run(f.undone);assert.equal(f.open().length,50);assert.equal(f.text,'50 asks restored in /invented/build.');assert.equal(f.notice.children.length,1);
});
test('a changed ask is skipped, in a dismissal and in its Undo',async()=>{
  const f=fixture(3);f.rows.get('2').revision=revision(77);await f.run();
  assert.deepEqual(f.calls,['1','2','3']);assert.deepEqual(f.open(),['2']);
  assert.equal(f.text,'2 of 3 asks dismissed in /invented/build. 1 ask changed and was skipped.');
  f.button('Undo 2').click();f.rows.get('1').revision=revision(78);await f.run(f.undone);
  assert.deepEqual(f.open(),['2','3']);assert.equal(f.notice.children.length,1);
});
test('Stop finishes the current ask, and a stopped Undo can go on',async()=>{
  const f=fixture(4);f.before=item=>{if(item.id==='2'){f.button('Stop').click();assert.equal(f.text,'Stopping after the current ask…');}};
  await f.run();assert.deepEqual(f.calls,['1','2']);assert.equal(f.text,'2 of 4 asks dismissed in /invented/build. Stopped. 2 asks not attempted.');
  f.button('Undo 2').click();f.before=()=>f.button('Stop').click();await f.run(f.undone);assert.deepEqual(f.open(),['1','3','4']);
  f.button('Undo 1').click();f.before=null;await f.run(f.undone);assert.deepEqual(f.open(),['1','2','3','4']);
});
test('leaving the session stops the batch, and leaving the page writes no notice',async()=>{
  const f=fixture(3);f.before=()=>{f.proceed=false;};await f.run();
  assert.deepEqual(f.calls,['1']);assert.ok(f.button('Undo 1'));
  const g=fixture(3);g.before=()=>{g.active=false;g.notice.replaceChildren();};await g.run();assert.deepEqual(g.calls,['1']);assert.deepEqual(g.notice.children,[]);
});
test('an uncertain or malformed reply ends the batch without a retry',async()=>{
  for(const lose of [()=>{throw Object.assign(Error('lost'),{code:'uncertain'});},f=>{f.rows.get('2').revision='short';}]){
    const f=fixture(3);f.after=item=>{if(item.id==='2')lose(f);};await f.run();
    assert.deepEqual(f.calls,['1','2']);
    assert.equal(f.text,'1 of 3 asks dismissed in /invented/build. The outcome of ask 2 is uncertain. Check it in the refreshed list; no retry was sent. 1 ask not attempted.');
    f.button('Undo 1').click();assert.deepEqual(f.undone.map(i=>i.id),['1']);
  }
});
