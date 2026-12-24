import test from 'node:test';
import assert from 'node:assert/strict';
import AIQ from './mod/main.js';
import {Bridge} from './mod/protocol.js';
import {context,setChecking} from './native_mock.mjs';
import {rowKey} from './mod/state.js';
const host='3'.repeat(32),revision='1'.repeat(64);
const row=(id,session='first')=>({host,machine:null,id:String(id),revision,state:'open',section:'asks',provider:'claude',conversation_id:session,workspace:'/invented/'+session,raised_at_ms:Number(id),first:{preview:'Question'},latest:{preview:'Question'}});
const asks=rows=>({host:{id:host},generated_at_ms:1,partial:false,data:{rows,setup:'ready',counts:{known:true}}});
function setup(rows){setChecking(true);const cx=context(),view=new AIQ();view.init({},cx);view.sources.set('',{machine:null,layout:'ready',asks:{value:asks(rows),loading:false,error:null}});view.selection.choose(rows[0]);setChecking(false);return {cx,view};}
test('late context replies cannot reopen a closed peek or follow another ask',async()=>{
  const a=row(1),b=row(2),{cx,view}=setup([a,b]);let resolve;
  view.bridge={read:()=>new Promise(r=>{resolve=r;})};
  view.peek(a,cx);assert.equal(view.selection.peek,rowKey(a));
  view.selection.choose(b);view.context=null;
  resolve({data:{id:a.id,revision:a.revision,messages:[{anchor:true}],placement:{confidence:'time+text'}}});await cx.drain();
  assert.equal(view.context,null);assert.equal(view.selection.peek,null);
});
test('a newer ask revision invalidates the old detail and peek',async()=>{
  const a=row(1),{cx,view}=setup([a]);view.detail={revision:a.revision,value:{latest:{text:'Old'}}};view.selection.peek=rowKey(a);view.context={value:{messages:[]}};
  const newer={...a,revision:'2'.repeat(64)};view.sources.get('').asks.value=asks([newer]);
  view.bridge={read:async()=>({data:{id:a.id,revision:newer.revision,latest:{text:'New'}}})};
  view.reconcile(cx);await cx.drain();assert.equal(view.selection.peek,null);assert.equal(view.detail.value.latest.text,'New');
});
test('a failed refresh retains last known rows and exposes the failure',async()=>{
  const a=row(1),{cx,view}=setup([a]);view.bridge={read:async()=>{throw {code:'busy'};}};
  view.load(view.sources.get(''),'asks',cx);await cx.drain();
  const c=view.sources.get('').asks;assert.equal(c.error,'busy');assert.equal(c.value.data.rows[0].id,'1');assert.equal(c.loading,false);
});
test('stalled quota reads free all four slots, preserve cached data and allow automatic refresh',async t=>{
  let now=100000;
  t.mock.method(Date,'now',()=>now);
  const cx=context(),view=new AIQ(),timers=[];
  setChecking(false);
  // Register the view's timers without running startup reads or the command loop.
  view.init({}, {...cx,spawn(){},timer:{every(ms,fn){timers.push({ms,fn});}}});
  const tick=interval=>{for(const {ms,fn} of timers) if(ms===interval) fn(cx);};
  view.visible=()=>true;
  view.tab='quotas';
  const late=[];
  const reply=generated_at_ms=>({code:0,stdout:JSON.stringify({
    schema:1,kind:'quotas',ok:true,host:{id:host,name:'invented'},partial:false,generated_at_ms,data:{accounts:[]}
  })});
  view.bridge=new Bridge(()=>late.length<4 ? new Promise(resolve=>late.push(resolve)) : reply(3));
  const sources=[...view.sources.values()];
  for(const machine of ['one','two','three','four']){
    const source={machine,layout:'ready'};
    view.sources.set(machine,source);
    sources.push(source);
  }
  for(const source of sources){
    view.bridge.source(source.machine).host=host;
    source.quotas={value:{generated_at_ms:1,data:{accounts:[]}}};
  }
  view.refresh(cx);
  await new Promise(setImmediate);
  assert.equal(late.length,4);
  assert.ok(sources.every(s=>s.quotas.loading));
  now+=12000;
  tick(1000);
  await new Promise(setImmediate);
  assert.ok(sources.every(s=>s.quotas.loading));
  now+=3000;
  tick(1000);
  await cx.drain();
  assert.ok(sources.every(s=>!s.quotas.loading));
  assert.ok(sources.slice(0,4).every(s=>s.quotas.error==='unavailable' && s.quotas.value.generated_at_ms===1));
  assert.equal(sources[4].quotas.value.generated_at_ms,3);
  now+=45000;
  tick(60000);
  await cx.drain();
  for(const resolve of late) resolve(reply(2));
  await new Promise(setImmediate);
  assert.ok(sources.every(s=>!s.quotas.error && s.quotas.value.generated_at_ms===3));
  assert.equal(view.bridge.active,0);
});
test('a lost hello clears the handshake and a lost action is never repeated',async()=>{
  let calls=0;
  const bridge=new Bridge(()=>{calls++;return new Promise(()=>{});});
  const read=bridge.read(null,'quotas');
  bridge.expire(Date.now()+16000);
  await assert.rejects(read,e=>e.code==='unavailable');
  assert.equal(bridge.source(null).hello,null);
  assert.equal(calls,1);
  bridge.source(null).host=host;
  const write=bridge.action(null,row(1),'dismiss');
  bridge.expire(Date.now()+16000);
  await assert.rejects(write,e=>e.code==='unknown_outcome');
  assert.equal(calls,2);
  assert.equal(bridge.active,0);
});
test('quota TODO refreshes and copies renewal commands across the machine filter',async()=>{
  const {cx,view}=setup([row(1)]);
  const remote={machine:'invented-remote',layout:'ready'};
  view.sources.set(remote.machine,remote);
  view.tab='quotas';
  view.machine='';
  assert.equal(view.quotaTodo(),null);

  const cli={id:'codex/demo',provider:'codex',login:{cli:'out'}};
  const grant={id:'claude/demo',provider:'claude',poll_error:'grant expired'};
  let accounts=[cli,grant,{...cli,id:'codex/disabled',enabled:false}];
  const reads=[];
  view.bridge={read:async(machine,kind,_options,keepGoing)=>{
    assert.equal(kind,'quotas');
    assert.ok(keepGoing());
    reads.push(machine);
    return {data:{accounts:machine===remote.machine?accounts:[]}};
  }};
  view.refresh(cx);
  await cx.drain();
  assert.deepEqual(reads,[null,remote.machine]);

  const copied=[];
  const todo=view.quotaTodo();
  const groups=todo.handlers.children[1].handlers.children;
  assert.equal(groups.length,1);
  const commands=groups[0].handlers.children.slice(1);
  for (const command of commands) {
    const button=command.handlers.children[1];
    button.handlers.click({},{
      write_to_clipboard:text=>copied.push(text),
      notify(){},
      timer:{after(){}},
    });
  }
  assert.deepEqual(copied,['aiq account login codex/demo','aiq account authorize claude/demo']);
  accounts=[];
  view.refresh(cx);
  await cx.drain();
  assert.equal(view.quotaTodo(),null);
});
test('quota card and TODO explain CLI-vs-quota mismatch, duplicate identity, and offer both commands',async()=>{
  const {cx,view}=setup([row(1)]);
  view.tab='quotas';
  const claudeSecond={id:'claude/second',provider:'claude',plan:'max',label:'',identity:'third@example.invalid',enabled:true,
    login:{has_credential:true,cli:'in',cli_identity:'second@example.invalid',cli_mismatch:true},
    eligible:false,ineligible:'CLI logged in as second@example.invalid, not third@example.invalid',
    poll_error:'invented HTTP 500',rank:0,score:null,reset_credits:0,windows:[],leases:[]};
  const claudeThird={id:'claude/third',provider:'claude',plan:'max',label:'',identity:'third@example.invalid',enabled:true,
    login:{has_credential:true,cli:'in',cli_identity:'third@example.invalid',cli_mismatch:false},
    eligible:true,ineligible:'',poll_error:'',rank:1,score:2.5,reset_credits:0,windows:[],leases:[]};
  view.bridge={read:async()=>({data:{accounts:[claudeSecond,claudeThird]}})};
  view.refresh(cx);
  await cx.drain();

  const labels=[],label=view.ui.label;
  view.ui.label=(text,...rest)=>{labels.push(String(text));return label(text,...rest);};
  view.quotasView();
  view.ui.label=label;
  assert.ok(labels.includes('CLI is logged in as second@example.invalid, but quota poll reads third@example.invalid'));
  assert.ok(labels.includes('Same quota account as claude/third'));
  assert.ok(labels.includes('Same quota account as claude/second'));
  assert.ok(labels.includes('Re-login CLI to match quota'));
  assert.ok(labels.includes('Or re-authorize quota poll'));
  assert.ok(labels.includes('Latest quota read failed.'),'unrelated poll error still shown alongside mismatch authorize hint');
  assert.ok(labels.includes('claude/second · CLI is logged in as second@example.invalid, but quota poll reads third@example.invalid (run one)'));

  const copied=[];
  const todo=view.quotaTodo();
  const group=todo.handlers.children[1].handlers.children[0];
  const rows=group.handlers.children.slice(2); // skip machine heading and mismatch summary
  assert.equal(rows.length,2);
  for (const r of rows) {
    r.handlers.children[1].handlers.click({},{
      write_to_clipboard:text=>copied.push(text),notify(){},timer:{after(){}},
    });
  }
  assert.deepEqual(copied,['aiq account login claude/second','aiq account authorize claude/second']);
});
test('dismiss batch stops at uncertainty and never repeats a write',async()=>{
  const a=row(1),b=row(2),c=row(3),{cx,view}=setup([a,b,c]);const actions=[];let rows=[a,b,c];
  view.bridge={action:async(_machine,r)=>{actions.push(r.id);if(r.id==='2')throw {code:'unknown_outcome'};rows=rows.map(x=>x.id===r.id?{...x,state:'dismissed',revision:'2'.repeat(64)}:x);return {data:{id:r.id,state:'dismissed',revision:'2'.repeat(64)}};},read:async()=>asks(rows)};
  view.dismiss([a,b,c],cx);await cx.drain();assert.deepEqual(actions,['1','2']);assert.equal(view.busy,false);assert.equal(view.current().id,'2');assert.equal(view.notice,"1 of 3 asks dismissed. Ask 2 could not be confirmed and still shows its earlier state. 1 ask not attempted.");
});
// A store that checks revisions as aiq does, and a view reading and writing through it.
// buttons() and labels() draw the view and return what it shows.
function store(rows,{partial=false}={}){
  let serial=2;const next=()=>String(serial++).padStart(64,'0');
  const all=rows.map(r=>({...r})),writes=[],s={all,writes,host,before:null,next};
  const {cx,view}=setup(all.map(r=>({...r})));
  const list=()=>({...asks(all.map(r=>({...r}))),host:{id:s.host},partial});
  view.sources.get('').asks.value=list();
  view.bridge={
    action:async(_machine,r,action)=>{
      writes.push([action,r.id]);await s.before?.(r,action);
      const now=all.find(x=>x.id===r.id);
      if(now.revision!==r.revision)throw {code:'conflict'};
      now.state=action==='dismiss'?'dismissed':'open';now.revision=next();
      await s.after?.(r,action);
      return {data:{id:now.id,state:now.state,revision:now.revision}};
    },
    read:async(_machine,kind,options)=>{
      if(kind!=='asks')return {data:{id:options.id,revision:options.revision,latest:{text:'Question'}}};
      if(options?.host&&options.host!==s.host)throw {code:'source_changed'};
      return list();
    }
  };
  const draw=()=>{
    const buttons=new Map(),labels=[],{button,label}=view.ui;
    view.ui.button=(id,text,click,active,disabled=false)=>{buttons.set(id,{text,disabled,click:()=>{if(!disabled)click({},cx);}});return button(id,text,click,active,disabled);};
    view.ui.label=(text,...rest)=>{labels.push(String(text));return label(text,...rest);};
    try{view.render(cx);}finally{view.ui.button=button;view.ui.label=label;}
    return {buttons,labels};
  };
  return Object.assign(s,{cx,view,buttons:()=>draw().buttons,labels:()=>draw().labels,open:()=>all.filter(r=>r.state==='open').map(r=>r.id)});
}
// Fifty asks in one session, and one in another with the same directory and name.
const fiftyOne=()=>Array.from({length:51},(_,i)=>({...row(i+1,i<50?'first':'twin'),workspace:'/invented/build',session:{name:'Build'}}));

test('Dismiss all asks first, clears one session of fifty and Undo brings back all 51',async()=>{
  const s=store(fiftyOne());s.view.choose(s.all[0],s.cx);
  assert.equal(s.buttons().get('batch').text,'Dismiss all 50…');
  s.buttons().get('batch').click();
  const shown=s.labels();
  assert.ok(shown.includes('Dismiss 50 pending asks for Build on this machine?'));assert.ok(shown.includes('claude · first'));
  s.buttons().get('cancel-batch').click();await s.cx.drain();
  assert.deepEqual(s.writes,[]);assert.ok(!s.buttons().has('confirm-batch'));
  s.buttons().get('batch').click();s.buttons().get('confirm-batch').click();await s.cx.drain();
  assert.equal(s.writes.length,50);assert.deepEqual(s.open(),['51']);
  assert.deepEqual(s.view.groupList().flatMap(g=>g.rows.map(r=>r.id)),['51']);
  assert.equal(s.view.notice,'50 asks dismissed.');
  s.buttons().get('undo').click();await s.cx.drain();
  assert.equal(s.open().length,51);assert.equal(s.view.groupList().length,2);
  assert.equal(s.view.notice,'50 asks restored.');assert.ok(!s.buttons().has('undo'));
});
test('a confirmed batch keeps its rows and revisions, skips a changed ask and leaves a new one',async()=>{
  const s=store([row(1),row(2),row(3)]);s.view.choose(s.all[0],s.cx);
  s.buttons().get('batch').click();
  s.all[1].revision=s.next();s.all.push(row(4));
  s.view.load(s.view.sources.get(''),'asks',s.cx);await s.cx.drain();
  assert.ok(s.labels().includes('Dismiss 3 pending asks for first on this machine?'));
  const confirm=s.buttons().get('confirm-batch');confirm.click();confirm.click();await s.cx.drain();
  assert.deepEqual(s.writes.map(w=>w[1]),['1','2','3'],'a double click writes once');
  assert.deepEqual(s.open(),['2','4']);
  assert.equal(s.view.notice,'2 of 3 asks dismissed. 1 ask changed and was skipped.');
  assert.equal(s.buttons().get('undo').text,'Undo 2');
  // One of the two changes again before Undo, which leaves it alone.
  s.all[0].revision=s.next();
  s.buttons().get('undo').click();await s.cx.drain();
  assert.deepEqual(s.open(),['2','3','4']);assert.equal(s.view.notice,'1 of 2 asks restored. 1 ask changed and was skipped.');
});
test('Stop finishes the current ask, and an Undo that is stopped can be resumed',async()=>{
  const s=store([1,2,3,4].map(id=>row(id)));s.view.choose(s.all[0],s.cx);
  s.before=r=>{if(r.id==='2'){assert.ok(s.labels().includes('Dismissing 2 of 4'));assert.equal(s.buttons().get('batch').disabled,true);s.buttons().get('stop-batch').click();assert.equal(s.buttons().get('stop-batch').disabled,true);}};
  s.buttons().get('batch').click();s.buttons().get('confirm-batch').click();await s.cx.drain();
  assert.deepEqual(s.open(),['3','4']);assert.equal(s.view.notice,'2 of 4 asks dismissed. Stopped. 2 asks not attempted.');
  s.before=()=>s.buttons().get('stop-batch').click();
  s.buttons().get('undo').click();await s.cx.drain();
  assert.deepEqual(s.open(),['1','3','4']);s.before=null;
  s.buttons().get('undo').click();await s.cx.drain();
  assert.deepEqual(s.open(),['1','2','3','4']);
});
test('leaving the session stops its batch for good and drops an unanswered confirmation',async()=>{
  const leave={
    session:s=>s.view.choose(s.all[3],s.cx),
    section:s=>s.buttons().get('done').click(),
    machine:s=>s.buttons().get('machine-').click(),
    tab:s=>s.buttons().get('tab-quotas').click(),
    filter:s=>{s.view.query='other';s.view.reconcile(s.cx);},
  };
  for(const [name,go] of Object.entries(leave)){
    const rows=[row(1),row(2),row(3),row(4,'other')];
    let s=store(rows);s.view.choose(s.all[0],s.cx);s.buttons().get('batch').click();
    go(s);assert.equal(s.view.confirm,null,name);
    s=store(rows);s.view.choose(s.all[0],s.cx);
    s.before=r=>{if(r.id==='1'){go(s);s.view.query='';s.view.choose(s.all[1],s.cx);}};
    s.buttons().get('batch').click();s.buttons().get('confirm-batch').click();await s.cx.drain();
    assert.deepEqual(s.writes,[['dismiss','1']],name);assert.equal(s.view.undo.length,1,name);assert.equal(s.view.busy,false,name);
  }
  // Moving to another ask of the same session keeps the batch running.
  const s=store([row(1),row(2),row(3)]);s.view.choose(s.all[0],s.cx);
  s.before=r=>{if(r.id==='1')s.view.choose(s.all[2],s.cx);};
  s.buttons().get('batch').click();s.buttons().get('confirm-batch').click();await s.cx.drain();assert.deepEqual(s.open(),[]);
});
test('a lost reply is settled by one read, and a new source is never written to',async()=>{
  // Written, but the reply was lost: the refresh shows it dismissed, and Undo covers it.
  let s=store([row(1),row(2),row(3)]);s.view.choose(s.all[0],s.cx);
  s.after=r=>{if(r.id==='2')throw {code:'unknown_outcome'};};
  s.buttons().get('batch').click();s.buttons().get('confirm-batch').click();await s.cx.drain();
  assert.deepEqual(s.writes.map(w=>w[1]),['1','2']);assert.equal(s.view.notice,'2 of 3 asks dismissed. The reply for ask 2 was lost, and the refresh confirmed it. 1 ask not attempted.');
  s.after=null;s.buttons().get('undo').click();await s.cx.drain();assert.deepEqual(s.open(),['1','2','3']);
  // The refresh fails as well: say so, keep the list, and show the confirmed write in it.
  s=store([row(1),row(2),row(3)]);s.view.choose(s.all[0],s.cx);
  s.after=r=>{if(r.id==='2')throw {code:'unknown_outcome'};};
  const read=s.view.bridge.read;s.view.bridge.read=async(m,kind,o)=>{if(kind==='asks')throw {code:'unavailable'};return read(m,kind,o);};
  s.buttons().get('batch').click();s.buttons().get('confirm-batch').click();await s.cx.drain();
  assert.equal(s.view.notice,'1 of 3 asks dismissed. The outcome of ask 2 is uncertain. Review it before trying again. 1 ask not attempted.');
  assert.deepEqual(s.view.groupList()[0].rows.map(r=>r.id),['2','3']);assert.deepEqual(s.view.undo.map(r=>r.id),['1']);
  // Another database answers midway: stop, and drop the rows of the old one.
  s=store([row(1),row(2),row(3)]);s.view.choose(s.all[0],s.cx);
  s.before=r=>{if(r.id==='2'){s.host='4'.repeat(32);throw {code:'source_changed'};}};
  s.buttons().get('batch').click();s.buttons().get('confirm-batch').click();await s.cx.drain();
  assert.equal(s.writes.length,2);assert.deepEqual(s.view.askRows(),[]);assert.match(s.view.notice,/^1 of 3 asks dismissed\. The aiq data source changed/);
});
test('Dismiss all names a narrowed or incomplete scope and refuses an unidentified session',async()=>{
  const some=text=>({latest:{preview:text}});
  let s=store([{...row(1),...some('Deploy the map')},{...row(2),...some('Deploy the tiles')},row(3)]);s.view.choose(s.all[0],s.cx);
  s.view.query='deploy';
  assert.equal(s.buttons().get('batch').text,'Dismiss 2 matching asks…');s.buttons().get('batch').click();
  assert.ok(s.labels().includes('Only asks matching the filter, of 3 pending in this session.'));
  s.buttons().get('confirm-batch').click();await s.cx.drain();assert.deepEqual(s.open(),['3']);
  // A filter that only finds the session still covers all of it.
  s=store([row(1),row(2),row(3)]);s.view.choose(s.all[0],s.cx);s.view.query='first';assert.equal(s.buttons().get('batch').text,'Dismiss all 3…');
  s=store([row(1),row(2)],{partial:true});s.view.choose(s.all[0],s.cx);assert.equal(s.buttons().get('batch').text,'Dismiss 2 loaded asks…');
  s.buttons().get('batch').click();assert.ok(s.labels().includes('The list is incomplete. Asks that are not loaded stay pending.'));
  s=store([row(1,''),row(2,'')]);s.view.choose(s.all[0],s.cx);
  assert.equal(s.buttons().get('batch').disabled,true);assert.ok(s.buttons().has('dismiss'));
  // Probably done asks are not open, so they are not part of a batch.
  s=store([row(1),row(2),{...row(3),state:'probably-done'}]);s.view.choose(s.all[0],s.cx);
  s.buttons().get('batch').click();s.buttons().get('confirm-batch').click();await s.cx.drain();assert.deepEqual(s.writes.map(w=>w[1]),['1','2']);
});
test('dismiss middle ask remains in session before progressing to another session',async()=>{
  const a=row(1),b=row(2),other=row(9,'other'),{cx,view}=setup([a,b,other]);let rows=[a,b,other];
  view.bridge={action:async(_machine,r)=>{rows=rows.map(x=>x.id===r.id?{...x,state:'dismissed',revision:'2'.repeat(64)}:x);return {data:{id:r.id,state:'dismissed',revision:'2'.repeat(64)}};},read:async(_machine,kind,r)=>kind==='asks'?asks(rows):{data:{id:r.id,revision:r.revision,latest:{text:'Question'}}}};
  view.dismiss([a],cx);await cx.drain();assert.equal(view.current().id,'2');
  view.dismiss([b],cx);await cx.drain();assert.equal(view.current().id,'9');
});
test('Escape closes a peek and never changes the selected tab',()=>{
  const a=row(1),{cx,view}=setup([a]);view.selection.peek=rowKey(a);view.context={value:{messages:[]}};
  const rendered=view.render(cx);rendered.handlers.key({key:'escape',keystroke:'escape'},cx);
  assert.equal(view.tab,'asks');assert.equal(view.selection.peek,null);
  rendered.handlers.key({key:'escape',keystroke:'escape'},cx);assert.equal(view.tab,'asks');
});

test('Review asks selects the conversation when launch cwd is beneath its workspace',async()=>{
 const a={...row(1,'first'),workspace:'/invented/repo'},other=row(2,'other');
 const {cx,view}=setup([a,other]);view.refresh=()=>{};
 view.bridge={read:async()=>({data:{id:a.id,revision:a.revision,latest:{text:'Question'}}})};
 view.showSessionAsks({host,machine:null,provider:'claude',id:'first',cwd:'/invented/repo/subdir',workspace:'/invented/repo'},cx);
 await cx.drain();view.reconcile(cx);await cx.drain();
 assert.equal(view.current().id,a.id);assert.ok(view.groupList().some(g=>g.rows.some(r=>r.id===a.id)));
 assert.equal(view.query,'');
});

test('appearance choice is remembered and leaves ask selection intact',t=>{
  const values = new Map();
  globalThis.localStorage = {
    getItem: key => values.get(key),
    setItem: (key, value) => values.set(key,value),
  };
  t.after(()=>delete globalThis.localStorage);

  const a=row(1), {cx,view}=setup([a]);
  assert.equal(view.appearance,'Herdr');
  view.appearanceOpen = true;
  const choices = view.appearancePicker().handlers.content.handlers.children;
  choices[1].handlers.click({},cx);
  assert.equal(view.appearance,'Light');
  assert.equal(view.appearanceOpen,false);
  assert.equal(view.current().id,a.id);
  assert.equal(setup([a]).view.appearance,'Light');
});

test('a collapsed chain reads the whole chain and marks where each session begins',async()=>{
  const {cx,view}=setup([row(1)]);
  const id='00000002-0000-4000-8000-000000000000';
  const sessions=[{provider:'claude',conversation_id:'00000000-0000-4000-8000-000000000000',started_ms:1,available:false},
    {provider:'codex',conversation_id:'00000001-0000-4000-8000-000000000000',started_ms:2,available:true},
    {provider:'claude',conversation_id:id,started_ms:3,available:true}];
  const msg=(session,n)=>({key:`s${session}-m${n}-0-${'a'.repeat(16)}`,role:'user',text:'t',at_ms:n,session});
  const seen=[];
  view.bridge={read:async(_machine,kind,options)=>{seen.push(options);return {data:{sessions,messages:[msg(1,0),msg(1,1),msg(2,2)],cursor:{before:'',after:''}},omitted:{sessions:1}};}};
  const chained={kind:'session',host,machine:null,provider:'claude',id,readChain:true,chain:{key:'a'.repeat(16),seq:3,size:3}};
  view.openConversation(chained,cx);await cx.drain();
  view.openConversation(chained,cx,{before:'s1-m0-0-'+'a'.repeat(16)});await cx.drain();
  view.openConversation({...chained,readChain:false},cx);await cx.drain();
  assert.equal(seen[0].chain,true);assert.equal(seen[1].chain,true);assert.equal(seen[1].before,'s1-m0-0-'+'a'.repeat(16));assert.equal(seen[2].chain,undefined);
  assert.equal(view.conversation.omissions,'1 earlier session could not be read');
  // Refresh rereads a chain from its tail: --at is not accepted with --chain.
  view.openConversation(chained,cx);await cx.drain();
  let refresh=null;const button=view.ui.button;
  view.ui.button=(bid,text,click,...rest)=>{if(bid==='refresh')refresh=click;return button(bid,text,click,...rest);};
  view.toolbar(cx);view.ui.button=button;
  refresh({},cx);await cx.drain();
  assert.equal(seen.at(-1).chain,true);assert.equal(seen.at(-1).at,undefined);assert.equal(view.conversation.error,undefined);
  // At the start of the chain: dividers for the unread first session, the codex one and
  // the last; a later window names only the sessions it holds.
  // One list child per message, so scroll indexes stay message indexes; dividers ride inside.
  const labels=[],label=view.ui.label;
  view.ui.label=(text,...rest)=>{if(String(text).startsWith('Session '))labels.push(text.split(' · ')[0]);return label(text,...rest);};
  const list=view.messageList({sessions,messages:[msg(1,0),msg(1,1),msg(2,2)],cursor:{before:''}},view.scroll,'conversation');
  assert.equal(list.handlers.children.length,3);
  assert.deepEqual(labels.splice(0),['Session 1 of 3','Session 2 of 3','Session 3 of 3']);
  const later=view.messageList({sessions,messages:[msg(1,1),msg(2,2)],cursor:{before:'s1-m0-0-'+'a'.repeat(16)}},view.scroll,'conversation');
  assert.equal(later.handlers.children.length,2);
  assert.deepEqual(labels,['Session 2 of 3','Session 3 of 3']);
  const single=view.messageList({messages:[{key:'m0-0-'+'a'.repeat(16),role:'user',text:'t',at_ms:1}]},view.scroll,'conversation');
  assert.equal(single.handlers.children.length,1);
});

test('Follow rereads the newest window, one read at a time, until paging leaves it',async()=>{
  const {cx,view}=setup([row(1)]);view.visible=()=>true;
  const id='00000003-0000-4000-8000-000000000000',msg=(n,text='t')=>({key:`m${n}-0-${'b'.repeat(16)}`,role:n%2?'assistant':'user',text,at_ms:n});
  let window={messages:[msg(0),msg(1,'partial')],cursor:{before:'',after:''}},pending=null;const seen=[];
  view.bridge={read:(_machine,kind,options,keepGoing)=>{seen.push({kind,options,keepGoing});return pending?pending.promise:Promise.resolve({data:structuredClone(window)});}};
  const session={kind:'session',host,machine:null,provider:'codex',id};
  view.openConversation(session,cx);await cx.drain();
  view.conversation.followDue=0;view.followTick(cx);await cx.drain();
  assert.equal(seen.length,1,'no reads while Follow is off');
  view.toggleFollow(cx);await cx.drain();
  assert.equal(view.follow,true);assert.equal(seen.length,2);assert.equal(seen[1].options.at,undefined,'Follow starts at the newest window');
  // Not due yet: the open just read it.
  view.followTick(cx);await cx.drain();assert.equal(seen.length,2);
  // Nothing new: the window stays, and the check is recorded.
  let shown=view.conversation.value;view.conversation.followDue=0;view.followTick(cx);await cx.drain();
  assert.equal(seen.length,3);assert.equal(view.conversation.value,shown);assert.ok(view.conversation.checkedAt);
  assert.ok(view.conversation.followDue>=Date.now()+2000);
  // A reply that grew and a new prompt both show, and the view moves to the newest.
  window={messages:[msg(0),msg(1,'partial, now longer'),msg(2)],cursor:{before:'',after:''}};
  view.conversation.followDue=0;view.followTick(cx);await cx.drain();
  assert.equal(view.conversation.value.messages[1].text,'partial, now longer');assert.equal(view.scroll.last,2);
  // One read at a time.
  let resolve;pending={promise:new Promise(r=>{resolve=r;})};
  view.conversation.followDue=0;view.followTick(cx);view.followTick(cx);assert.equal(seen.length,5);
  // A failed read keeps the last messages and says so.
  pending=null;resolve(Promise.reject({code:'unavailable'}));await cx.drain();
  assert.equal(view.conversation.followError,'unavailable');assert.equal(view.conversation.value.messages.length,3);
  // A reply for a conversation that is no longer open is dropped.
  pending={promise:new Promise(r=>{resolve=r;})};view.conversation.followDue=0;view.followTick(cx);
  const stale=view.conversation;view.conversation={...stale};assert.equal(seen.at(-1).keepGoing(),false);
  resolve({data:{messages:[msg(9)],cursor:{}}});await cx.drain();assert.equal(view.conversation.value.messages.length,3);
  pending=null;
  // Paging back stops following.
  let earlier=null;const button=view.ui.button;
  view.ui.button=(bid,text,click,...rest)=>{if(bid==='earlier')earlier=click;return button(bid,text,click,...rest);};
  view.pageControls({messages:[],cursor:{before:'m0-0-'+'b'.repeat(16)}},session,cx);view.ui.button=button;
  earlier({},cx);await cx.drain();assert.equal(view.follow,false);
  const reads=seen.length;view.conversation.followDue=0;view.followTick(cx);await cx.drain();assert.equal(seen.length,reads);
  // A chain is followed as a chain.
  view.toggleFollow(cx);await cx.drain();view.openConversation({...session,readChain:true},cx);await cx.drain();
  view.conversation.followDue=0;view.followTick(cx);await cx.drain();assert.equal(seen.at(-1).options.chain,true);
  const labels=[],label=view.ui.label;view.ui.label=(text,...rest)=>{labels.push(String(text));return label(text,...rest);};
  view.render(cx);view.conversation.followError='busy';view.render(cx);view.ui.label=label;
  assert.ok(labels.some(t=>t.startsWith('Following · checked ')));assert.ok(labels.includes('Updates unavailable · showing the last loaded messages'));
});

test('Follow keeps loaded messages when a read fails, retries, and updates skipped-record notices',async()=>{
  const {cx,view}=setup([row(1)]);view.visible=()=>true;
  const id='00000004-0000-4000-8000-000000000000',msg=n=>({key:`m${n}-0-${'c'.repeat(16)}`,role:'user',text:'t',at_ms:n});
  const window={messages:[msg(0)],cursor:{before:'',after:''}};let fail=true,omitted=undefined,reads=0;
  view.bridge={read:async()=>{reads++;if(fail)throw {code:'unavailable'};return {data:structuredClone(window),...(omitted?{omitted}:{})};}};
  const session={kind:'session',host,machine:null,provider:'claude',id};
  // Opening fails; Follow retries it, and the error clears once a read succeeds.
  view.openConversation(session,cx);await cx.drain();assert.equal(view.conversation.error,'unavailable');
  fail=false;view.toggleFollow(cx);await cx.drain();
  assert.equal(view.conversation.error,undefined);assert.equal(view.conversation.value.messages.length,1);
  // Turning Follow on again when the read fails keeps what was loaded, and tries again later.
  view.toggleFollow(cx);fail=true;view.toggleFollow(cx);await cx.drain();
  assert.equal(view.follow,true);assert.equal(view.conversation.value.messages.length,1);assert.equal(view.conversation.followError,'unavailable');
  // Refresh conversation while following takes the same path.
  let refresh=null;const button=view.ui.button;
  view.ui.button=(bid,text,click,...rest)=>{if(bid==='refresh')refresh=click;return button(bid,text,click,...rest);};
  view.toolbar(cx);view.ui.button=button;
  refresh({},cx);await cx.drain();assert.equal(view.conversation.value.messages.length,1);
  fail=false;view.conversation.followDue=0;view.followTick(cx);await cx.drain();assert.equal(view.conversation.followError,null);
  // A skipped record shows even when the shown messages did not change.
  const before=reads;omitted={records:2};view.conversation.followDue=0;view.followTick(cx);await cx.drain();
  assert.equal(reads,before+1);assert.equal(view.conversation.omissions,'2 transcript records skipped by the record size limit');
});

const searchPage=(rows,cursor='',omitted={})=>({
  host:{id:host},data:{search:true,rows,window:{scanned:1,of:cursor?2:1,cursor}},omitted
});
const searchRow={kind:'session',id:'invented',provider:'claude',name:'Ordinary',cwd:'/demo',updated_ms:1,
  chain:{key:'a'.repeat(16),size:2,seq:1},match:{excerpt:'A map in a reply',anchor:'m0-1-'+'a'.repeat(16)}};

test('Sessions searches selected machines through empty pages and opens the exact matching message',async()=>{
  const {cx,view}=setup([row(1)]),source=view.sources.get('');
  view.sources.set('elsewhere',{machine:'elsewhere'});
  view.tab='sessions';view.machine='';view.sessionFilter.set_value('map');view.follow=true;
  const calls=[];
  view.bridge={read:async(machine,kind,options,current)=>{
    assert.equal(machine,null);assert.ok(current());calls.push([kind,options]);
    if(kind==='conversation')return {data:{messages:[{key:'first'},{anchor:true,key:searchRow.match.anchor},{key:'last'}]}};
    return options.before?searchPage([searchRow]):searchPage([],'12.abc',{too_large:1});
  }};
  view.searchSessions(cx);await cx.drain();
  assert.deepEqual(calls.map(([,o])=>[o.search,o.before]),[['map',''],['map','12.abc']]);
  assert.equal(calls[1][1].host,host);
  const c=view.scan.get(source);
  assert.equal(c.scanned,2);assert.equal(c.loading,false);assert.equal(c.value.omitted.too_large,1);
  assert.equal(c.value.data.rows.length,1);
  view.tableSelected=[host,'claude','session','invented'].join('\u001f');
  const actions=view.sessionsView(cx).handlers.children[1].handlers.children;
  actions[0].handlers.click({},cx);await cx.drain();
  assert.equal(calls[2][0],'conversation');assert.equal(calls[2][1].anchor,searchRow.match.anchor);
  assert.equal(calls[2][1].chain,undefined);assert.equal(view.follow,false);
  assert.equal(view.scroll.last,1);
});

test('the list says when matches are approximate, and so does the selected one',async()=>{
  const {cx,view}=setup([row(1)]);view.tab='sessions';view.machine='';view.sessionFilter.set_value('mpa');
  const near={...searchRow,id:'near',chain:undefined,match:{...searchRow.match,exact:false,approximate:true}};
  view.bridge={read:async()=>searchPage([near,{...searchRow,chain:undefined}])};
  view.searchSessions(cx);await cx.drain();
  view.tableSelected=[host,'claude','session','near'].join('\u001f');
  const labels=[],label=view.ui.label;
  view.ui.label=(text,...rest)=>{labels.push(String(text));return label(text,...rest);};
  view.sessionsView(cx);
  assert.ok(labels.includes('2 matches shown · exact phrases first, approximate last'));
  assert.ok(labels.includes('Opens at an approximate match'));
});

test('a stopped or superseded search cannot apply a late page or keep scanning',async()=>{
  const {cx,view}=setup([row(1)]),source=view.sources.get('');
  view.tab='sessions';view.sessionFilter.set_value('map');
  const reads=[];
  view.bridge={read:(_m,_k,_o,current)=>new Promise(resolve=>reads.push({current,resolve}))};
  view.searchSessions(cx);
  view.sessionFilter.set_value('other');view.searchSessions(cx);
  assert.equal(reads[0].current(),false);
  reads[0].resolve(searchPage([searchRow],'12.abc'));
  const buttons=view.sessionsView(cx).handlers.children[0].handlers.children;
  buttons[1].handlers.click({},cx);
  assert.equal(reads[1].current(),false);
  reads[1].resolve(searchPage([searchRow],'12.abc'));await cx.drain();
  assert.equal(reads.length,2);assert.equal(view.scan.get(source).value,null);
  assert.ok(view.scan.get(source).stopped);
});
