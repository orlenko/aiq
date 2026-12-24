import { View, div } from "gpui-kit";
import { v_flex, h_flex, h_resizable, resizable_panel, InputState, Popover, ScrollHandle, VirtualListScrollHandle, v_virtual_list, Scrollbar, Table, TableHeader, TableBody, TableRow, TableHead, TableCell } from "gpui-base";
import { exec, hc, machines, panes, focused, run, checking, nextCommand } from "herdr";
import { Bridge, matchesTarget, utf8Bytes } from "./protocol.js";
import { Selection, machineKey, sessionKey, rowKey, groups, localTime, errorText, mergeSessionRows, terminalText, omissionNotice, quotaCountdown, quotaResetGrant, quotaMismatch, quotaDuplicateIdentities, quotaRenewals, collapseChains, matchRank, matchOrder, sortSessions, sessionDivider, sameWindow, clockTime, batchScope, batchSummary } from "./state.js";
import { appearances, createUI, loadAppearance, saveAppearance, makeProse } from "./ui.js";

// Each card has four 20px lines, three 4px gaps, 24px of padding and a border.
const askCardHeight = 120;
const askCardMargin = 3;

export default class AIQ extends View {
  init(_props,cx) {
    this.appearance = loadAppearance();
    this.appearanceOpen = false;
    this.ui = createUI(() => this.appearance);
    this.prose = makeProse(this.ui.colors);
    this.bridge=new Bridge(exec);this.sources=new Map();this.selection=new Selection();
    this.tab="asks";this.machine="all";this.section="pending";this.query="";this.marks=false;this.hasAsks=false;this.liveOnly=false;this.workers=false;this.splitChains=false;this.tablePage=0;this.follow=false;
    this.detail=null;this.context=null;this.conversation=null;this.busy=false;this.notice="";this.undo=[];this.confirm=null;this.batch=null;this.sort="updated_ms";this.desc=true;this.size={width:1200,height:800};
    this.scroll=ScrollHandle.new();this.contextScroll=ScrollHandle.new();this.handle=cx.focus_handle();
    this.gridScroll=VirtualListScrollHandle.new();this.groupsScroll=VirtualListScrollHandle.new();this.gridFocus=cx.focus_handle();this.gridHeight=400;this.gridWidth=800;this.groupsHeight=400;this.groupsWidth=320;this.tableSelected=null;
    this.filter=InputState.new({placeholder:"Filter sessions, projects or asks"});
    this.filter.on("change",(_e,cx)=>{this.query=this.filter.value();this.tablePage=0;this.confirm=null;this.reconcile(cx);cx.notify();});
    this.sessionFilter=InputState.new({placeholder:"Filter rows · Enter searches messages"});
    this.sessionFilter.on("change",(_e,cx)=>{this.scan=null;this.tableSelected=null;this.notice="";cx.notify();});
    this.sessionFilter.on("submit",(_e,cx)=>this.searchSessions(cx));
    this.search=InputState.new({placeholder:"Find in loaded conversation"});
    this.search.on("submit",(_e,cx)=>this.findContext(cx));
    if(!checking()) {
      this.refresh(cx);
      cx.timer.every(30000,cx=>{if(this.visible() && !this.busy && this.tab==="asks")this.refresh(cx);});
      cx.timer.every(60000,cx=>{if(this.visible() && !this.busy && this.tab==="quotas")this.refresh(cx);});
      cx.timer.every(1000,cx=>{if(this.tab==="quotas" && this.visible())cx.notify();});
      cx.timer.every(1000,cx=>{
        this.bridge.expire(Date.now());
        this.followTick(cx);
      });
      cx.spawn(async cx=>{for(;;){const command=await nextCommand();if(command==="activate"){
        const pane=panes().find(p=>p.mod==="aiq");if(pane)run("pane.focus",{pane:pane.pane});this.handle.focus();cx.notify();
      }else if(command==="focus"){this.handle.focus();}}});
    }
  }
  visible() { const copies=panes().filter(p=>p.mod==="aiq");return copies.length===1 && copies[0].tab===focused()?.tab; }
  sourceList() { return [...this.sources.values()].filter(s=>this.machine==="all" || machineKey(s.machine)===this.machine); }
  cache(s,kind) { return s[kind]??{loading:false,error:null,value:null}; }
  askRows() {
    const seen=new Set(),rows=[];
    for(const s of this.sourceList()) {
      const e=s.asks?.value;if(!e || seen.has(e.host.id))continue;seen.add(e.host.id);
      for(const r of e.data.rows)rows.push({...r,machine:s.machine,host:e.host.id});
    }return rows;
  }
  groupList(){return groups(this.askRows(),this.query,this.section);}
  current(){return this.askRows().find(r=>rowKey(r)===this.selection.ask)??null;}
  reconcile(cx) {
    const before=this.selection.ask,beforeGroup=this.selection.group,list=this.groupList(),row=this.selection.reconcile(list);
    if(beforeGroup!==this.selection.group){this.leaveBatch();const index=list.findIndex(g=>g.key===this.selection.group);if(index>=0)this.groupsScroll.scroll_to_item(index,"center");}
    const changed=!!row && this.detail?.revision && this.detail.revision!==row.revision;
    if(changed){this.selection.generation++;this.selection.peek=null;}
    if(before!==this.selection.ask || changed){this.detail=null;this.context=null;this.match=null;this.search.set_value("");this.prose.clear();if(row)this.loadDetail(row,cx);}
  }
  // Leaving a session drops its unanswered confirmation and stops its running
  // dismissal after the current ask. An Undo batch is not tied to the selection.
  leaveBatch(){this.confirm=null;if(this.batch?.group)this.batch.stop=true;}
  setTab(tab,cx){this.leaveBatch();this.scan=null;this.tab=tab;this.conversation=null;this.selection.peek=null;this.context=null;this.notice="";this.prose.clear();this.refresh(cx);cx.notify();}
  refresh(cx) {
    if(checking())return;
    if(this.tab==="sessions"&&this.scan){this.searchSessions(cx);return;}
    const current=machines();
    if(!current.some(m=>m.name===null))current.unshift({name:null,layout:"ready"});
    for(const m of current) {
      const key=machineKey(m.name);
      if(!this.sources.has(key))this.sources.set(key,{machine:m.name,layout:m.layout});
      this.sources.get(key).layout=m.layout;
    }
    const sources = this.tab === "quotas" ? this.sources.values() : this.sourceList();
    for(const s of sources)this.load(s,this.tab,cx);
  }
  // Only an explicit submit sends text to the selected machines. Each source
  // walks its own cursor, including pages with zero matches. Editing the input
  // or leaving the selection invalidates both queued and in-flight reads.
  searchSessions(cx) {
    const search=this.sessionFilter.value().trim();
    if(!search || checking() || this.tab!=="sessions")return;
    if(utf8Bytes(search)>256 || /[\x00-\x1f\x7f-\x9f\u061c\u200e\u200f\u2028-\u202e\u2066-\u2069]/.test(search)){
      this.notice="Use a single line of up to 256 UTF-8 bytes.";cx.notify();return;
    }
    this.notice="";this.tableSelected=null;this.lastRowClick=null;
    const scan=this.scan=new Map();
    const active=new Set([null,...machines().map(m=>m.name)]);
    for(const s of this.sourceList()) {
      if(!active.has(s.machine)){
        scan.set(s,{error:"unavailable",scanned:0});
        continue;
      }
      const c={loading:true,scanned:0,value:null};
      scan.set(s,c);
      const current=()=>this.scan===scan && c.loading;
      cx.spawn(async cx=>{
        try {
          let before="";
          const cursors=new Set();
          do {
            const e=await this.bridge.read(s.machine,"sessions",{search,before,host:c.value?.host.id??s.sessions?.value?.host.id},current);
            if(!current())return;
            const w=e.data.window;
            if(e.data.search!==true||!Number.isSafeInteger(w.scanned)||w.scanned<0||!Number.isSafeInteger(w.of)||w.of<w.scanned||
               typeof w.cursor!=="string"||e.data.rows.some(r=>!r.match))throw {code:"internal"};
            if(Boolean(w.cursor)!==(w.of>w.scanned) || w.cursor && (!w.scanned || cursors.has(w.cursor)))throw {code:"busy"};
            cursors.add(w.cursor);
            if(c.value){
              e.data.rows=mergeSessionRows(c.value.data.rows,e.data.rows);
              for(const key of ["slow","unreadable","too_large","records","metadata_limit","metadata_timeout","metadata_incomplete"]){
                const previous=c.value.omitted?.[key]??0;
                if(previous)e.omitted[key]=key.startsWith("metadata_")?1:previous+(e.omitted[key]??0);
              }
            }
            c.value=e;c.scanned+=w.scanned;before=w.cursor;cx.notify();
          }while(before && current());
        }catch(e){
          if(!current())return;
          c.error=e.code??"unavailable";
          if(c.error==="source_changed"){
            c.value=null;
            for(const key of ["asks","sessions","quotas"])s[key]={value:null,loading:false,error:c.error};
          }
        }
        if(current()){c.loading=false;cx.notify();}
      });
    }
    cx.notify();
  }
  loseSource(s) { for(const key of ["asks","sessions","quotas"])s[key]={value:null,loading:false,error:"source_changed",token:null}; }
  load(s,kind,cx,options={},append=false) {
    const old=this.cache(s,kind);if(old.loading || checking())return;
    const token={};s[kind]={...old,loading:true,error:null,token};cx.notify();
    cx.spawn(async cx=>{
      try {
        const e=await this.bridge.read(s.machine,kind,options,()=>s[kind]?.token===token&&this.tab===kind&&(kind==="quotas"||this.sourceList().includes(s)));
        if(s[kind]?.token!==token)return;
        if(append && old.value) e.data.rows=mergeSessionRows(old.value.data.rows,e.data.rows);
        s[kind]={value:e,loading:false,error:null};
      }catch(e){
        if(s[kind]?.token!==token)return;
        // Source identity changed: old rows cannot authorize writes on a new DB.
        if(e.code==="superseded")s[kind]={value:old.value,loading:false,error:old.error??null};
        else if(e.code==="source_changed") {
          this.loseSource(s);
          this.notice=errorText("source_changed");
        } else s[kind]={value:old.value,loading:false,error:e.code??"unavailable"};
      }
      if(kind==="asks")this.reconcile(cx);cx.notify();
    });
  }
  choose(row,cx) {
    this.confirm=null;if(sessionKey(row)!==this.selection.group)this.leaveBatch();
    this.selection.choose(row);this.detail=null;this.context=null;this.match=null;this.notice="";this.search.set_value("");
    this.prose.clear();
    this.loadDetail(row,cx);cx.notify();
  }
  loadDetail(row,cx) {
    if(!row || checking())return;
    const generation=this.selection.generation;this.detail={loading:true,revision:row.revision};
    cx.spawn(async cx=>{try {
      const e=await this.bridge.read(row.machine,"ask-detail",row,()=>generation===this.selection.generation);
      if(generation!==this.selection.generation)return;
      if(e.data.id!==row.id || e.data.revision!==row.revision)throw {code:"conflict"};
      this.detail={value:e.data,loading:false,revision:row.revision};
    }catch(e){if(generation!==this.selection.generation)return;this.detail={loading:false,revision:row.revision,error:e.code??"unavailable"};}cx.notify();});
  }
  peek(row,cx) {
    if(checking())return;
    if(this.selection.peek===rowKey(row)){this.selection.peek=null;this.context=null;cx.notify();return;}
    const token={};this.selection.peek=rowKey(row);this.context={loading:true,token};this.match=null;
    const generation=this.selection.generation;
    cx.spawn(async cx=>{try{
      const e=await this.bridge.read(row.machine,"ask-context",row,()=>generation===this.selection.generation&&this.context?.token===token);
      if(generation!==this.selection.generation || this.selection.peek!==rowKey(row) || this.context?.token!==token)return;
      if(e.data.id!==row.id || e.data.revision!==row.revision)throw {code:"conflict"};
      this.context={loading:false,value:e.data,omissions:omissionNotice(e)};
      const index=e.data.messages.findIndex(m=>m.anchor);
      if(index>=0)this.contextScroll.scroll_to_item(index);
    }catch(e){if(generation!==this.selection.generation || this.selection.peek!==rowKey(row) || this.context?.token!==token)return;this.context={loading:false,error:e.code??"unavailable"};}cx.notify();});
  }
  findContext(cx) {
    const data=this.conversation?.value??this.context?.value,q=this.search.value().toLowerCase();
    if(!data || !q)return;
    const index=data.messages.findIndex(m=>m.text.toLowerCase().includes(q));
    if(index>=0){this.match=data.messages[index].key;(this.conversation?this.scroll:this.contextScroll).scroll_to_item(index);this.notice="Match in loaded messages.";}
    else this.notice="No match in this loaded window. Load earlier or later messages to search more.";
    cx.notify();
  }
  // askBatch freezes the rows, revisions and wording a bulk dismissal asks about, so asks
  // that arrive or change while the question is open are never added to it.
  askBatch(rows,cx,kind,notes) {
    if(this.busy || checking())return;
    this.notice="";this.confirm={group:sessionKey(rows[0]),rows:rows.map(r=>({...r})),kind,notes};cx.notify();
  }
  confirmBatch(confirm,cx) {
    if(this.confirm!==confirm || this.selection.group!==confirm.group)return;
    this.dismiss(confirm.rows,cx,"dismiss",confirm.group);
  }
  // dismiss writes each ask at most once, all on one machine. A changed ask is skipped.
  // Any other failure may have happened after the write, so the batch stops there and
  // one read of the same source settles what it can.
  dismiss(rows,cx,action="dismiss",group=null) {
    this.confirm=null;
    if(this.busy || checking() || !rows.length)return;
    const snapshot=rows.map(r=>({...r})),{machine,host}=snapshot[0],s=this.sources.get(machineKey(machine));
    const wanted=action==="dismiss"?"dismissed":"open",batch=this.batch={action,group,count:snapshot.length,done:0,stop:false};
    this.busy=true;this.notice="";
    // A list read from before the writes must not bring the old rows back.
    if(s?.asks)s.asks={...s.asks,token:null,loading:false};
    cx.notify();
    cx.spawn(async cx=>{
      const confirmed=[];let skipped=0,unconfirmed=null,pending=false,settled=null,error=null;
      for(const row of snapshot) {
        if(batch.stop)break;
        try {
          const {data}=await this.bridge.action(machine,row,action);
          if(data.id!==row.id || data.state!==wanted)throw {code:"unknown_outcome"};
          confirmed.push({...row,revision:data.revision,state:data.state});
        }catch(e){
          if(e.code==="source_changed"){error=e.code;break;}
          if(e.code==="conflict")skipped++;
          else{batch.done++;unconfirmed=row;break;}
        }
        batch.done++;cx.notify();
      }
      const rest=snapshot.slice(batch.done);
      try {
        const e=await this.bridge.read(machine,"asks",{host});
        if(s)s.asks={value:e,loading:false,error:null};
        const now=unconfirmed&&e.data.rows.find(r=>r.id===unconfirmed.id);
        if(now?.state===wanted){confirmed.push({...unconfirmed,revision:now.revision,state:now.state});settled=unconfirmed.id;unconfirmed=null;}
        else pending=now?.revision===unconfirmed?.revision;
      }catch(e){
        if(e.code==="source_changed"){error=e.code;if(s)this.loseSource(s);}
        else if(s?.asks) {
          // The last known list stays on screen, with the confirmed writes applied.
          const written=new Map(confirmed.map(r=>[r.id,r])),value=s.asks.value;
          s.asks={value:value&&{...value,data:{...value.data,rows:value.data.rows.map(r=>written.has(r.id)?{...r,revision:written.get(r.id).revision,state:wanted}:r)}},loading:false,error:e.code??"unavailable"};
        }
      }
      // Asks an Undo never reached can still be undone. An uncertain one is not offered again.
      this.undo=action==="dismiss"?confirmed:rest;
      this.notice=batchSummary({action,count:snapshot.length,confirmed:confirmed.length,skipped,left:rest.length,stopped:batch.stop,unconfirmed:unconfirmed?.id,pending,settled,error});
      this.busy=false;this.batch=null;this.reconcile(cx);cx.notify();
    });
  }
  openConversation(row,cx,options={}) {
    if(checking())return;
    this.leaveBatch();
    const token={};this.conversation={loading:true,token,row};this.match=null;cx.notify();
    cx.spawn(async cx=>{try{
      const e=await this.bridge.read(row.machine,"conversation",{provider:row.provider,id:row.id,host:row.host,...(row.readChain?{chain:true}:{}),...options},()=>this.conversation?.token===token);
      if(this.conversation?.token!==token)return;
      this.conversation={loading:false,value:e.data,row,omissions:omissionNotice(e),changedAt:Date.now(),followDue:Date.now()+3000};
      const index=e.data.messages.findIndex(m=>m.anchor);this.scroll.scroll_to_item(index>=0?index:Math.max(0,e.data.messages.length-1));
    }catch(e){if(this.conversation?.token!==token)return;this.conversation={loading:false,error:e.code??"unavailable",row};}cx.notify();});
  }
  // Follow rereads the newest window of the open conversation, as aiq convo --follow
  // does, and moves to the newest message when anything changed. One read at a time,
  // and a slow machine or a quiet conversation is read less often.
  followTick(cx) {
    const c=this.conversation;
    // A conversation that failed to open is retried too; its error clears on success.
    if(!this.follow||!c||!c.value&&!c.error||c.loading||c.reading||checking()||!this.visible()||Date.now()<(c.followDue??0))return;
    const row=c.row,started=Date.now();c.reading=true;
    cx.spawn(async cx=>{
      try{
        const e=await this.bridge.read(row.machine,"conversation",{provider:row.provider,id:row.id,host:row.host,...(row.readChain?{chain:true}:{})},()=>this.conversation===c&&this.follow);
        if(this.conversation!==c||!this.follow)return;
        if(!sameWindow(c.value,e.data)){
          c.value=e.data;c.changedAt=Date.now();
          this.scroll.scroll_to_item(Math.max(0,e.data.messages.length-1));
        }
        // Skipped records can change while the shown messages do not.
        c.omissions=omissionNotice(e);c.error=undefined;c.followError=null;c.checkedAt=Date.now();
      }catch(e){if(this.conversation===c&&e.code!=="superseded")c.followError=e.code??"unavailable";}
      finally{
        const now=Date.now(),base=now-(c.changedAt??0)<60000?3000:10000;
        c.reading=false;c.followDue=now+Math.max(base,2*(now-started));
      }
      cx.notify();
    });
  }
  // followNow reads the newest window at once. It keeps the loaded messages if the
  // read fails, and following tries again later.
  followNow(cx) {
    const c=this.conversation;if(!c)return;
    if(c.value)this.scroll.scroll_to_item(Math.max(0,c.value.messages.length-1));
    c.followDue=0;this.followTick(cx);cx.notify();
  }
  toggleFollow(cx) {
    this.follow=!this.follow;
    if(this.follow)this.followNow(cx);else cx.notify();
  }
  focusTerminal(row,cx) {
    if(checking() || this.busy)return;
    this.busy=true;cx.spawn(async cx=>{try{
      // Ask actions use an exact row revision. Sessions resolve by provider/id.
      const e=await this.bridge.read(row.machine,"target",row);
      const target=e.data.terminal;if(!target)throw {terminalReason:e.data.terminal_reason||"unknown"};
      const address=(row.machine?row.machine+"/":"")+target.address;
      const r=await hc(["get",address,"--json"]);
      if(r.code!==0)throw {code:"unavailable"};
      let live;try{live=JSON.parse(r.stdout);}catch{throw {code:"internal"};}
      if(!matchesTarget(target,live,row.machine))throw {code:"not_found"};
      const visible=panes().find(p=>p.terminal===address);
      run(visible?"pane.focus":"terminal.peek",{terminal:address});
      this.notice=target.relation==="workspace_current"?"Opened the workspace’s current terminal.":"Opened the session terminal.";
    }catch(e){this.notice=e.terminalReason?terminalText(e.terminalReason):errorText(e.code??"unavailable");}this.busy=false;cx.notify();});
  }
  showSessionAsks(row,cx){
    this.leaveBatch();this.scan=null;this.tab="asks";this.conversation=null;this.section="pending";this.machine=machineKey(row.machine);this.query=row.id?"":row.workspace||row.cwd||"";this.filter.set_value(this.query);
    const match=this.askRows().find(a=>a.host===row.host&&a.state==="open"&&a.provider===row.provider&&(row.id?a.conversation_id===row.id:a.workspace===(row.workspace||row.cwd)));
    if(match)this.choose(match,cx);else this.reconcile(cx);this.refresh(cx);cx.notify();
  }
  status(s,kind) {
    const name=s.machine??"Here";
    const result=this.scan?.get(s);
    if(result){
      const remaining=result.value?.omitted?.older,omissions=omissionNotice(result.value);
      const status=result.error?errorText(result.error):result.stopped?"Search stopped":result.loading?"Searching…":"Search complete";
      const details=[name,status,result.scanned+" scanned",remaining?remaining+" remaining":"",omissions].filter(Boolean).join(" · ");
      return result.error||omissions?this.ui.warning(details):this.ui.label(details,true);
    }
    const c=this.cache(s,kind);
    const omissions=omissionNotice(c.value),older=c.value?.omitted?.older;
    const paging=Number.isSafeInteger(older)&&older>0&&c.value?.data.window?.cursor?`${older} more transcripts available`:"";
    let ready = c.value ? "Updated "+localTime(c.value.generated_at_ms) : "";
    if (kind === "quotas" && c.value) {
      let latest = 0;
      for (const account of c.value.data.accounts) {
        if (Number.isSafeInteger(account.observed_at_ms)) latest = Math.max(latest, account.observed_at_ms);
      }
      ready = "Last quota read · "+localTime(latest);
    }
    const status=c.error?errorText(c.error):c.loading?"Refreshing…":kind==="asks"&&c.value?.data.setup==="not_set_up"?"Asks not enabled":c.value?.partial&&!omissions&&!paging?"Partial data · updated "+localTime(c.value.generated_at_ms):c.value?ready:s.layout==="unavailable"?"Herdr connection unavailable":"Not loaded";
    const quotaRead = kind === "quotas" && (c.error || c.loading) ? ready : "";
    const text=[name,status,c.error&&c.value?"Showing last known data":"",quotaRead,paging,omissions].filter(Boolean).join(" · ");
    return omissions||c.error==="too_large"?this.ui.warning(text):this.ui.label(text,true);
  }
  appearancePicker() {
    const t = this.ui.colors();
    return Popover.new("appearance").anchor("top_right").open(this.appearanceOpen)
      .on_open_change((open, cx) => { this.appearanceOpen = open; cx.notify(); })
      .trigger(div().px(12).py(7).rounded(5).border(1).border_color(t.border).bg(t.surface)
        .text_color(t.foreground).text_size(13).child(`Appearance · ${this.appearance} ▾`))
      .content(v_flex().w(150).p(6).gap(4).rounded(6).border(1).border_color(t.border).bg(t.chrome)
        .children(appearances.map(value => this.ui.button("appearance-" + value, value, (_event, cx) => {
          this.appearance = value;
          this.appearanceOpen = false;
          saveAppearance(value);
          cx.notify();
        }, value === this.appearance))));
  }
  toolbar(cx) {
    const t = this.ui.colors();
    return h_flex().gap(12).items_center().px(24).py(14).bg(t.chrome).border_b(1).border_color(t.border).children([
      div().font_semibold().text_size(20).child("aiq"),
      ...["asks","sessions","quotas"].map(tab=>this.ui.button("tab-"+tab,tab[0].toUpperCase()+tab.slice(1),(_e,cx)=>this.setTab(tab,cx),this.tab===tab)),
      div().flex_1(),
      this.appearancePicker(),
      this.ui.button("marks",this.marks?"Markdown symbols ✓":"Markdown symbols",(_e,cx)=>{this.marks=!this.marks;cx.notify();},this.marks),
      this.ui.button("refresh",this.conversation?"Refresh conversation":"Refresh",(_e,cx)=>this.conversation&&this.follow?this.followNow(cx):this.conversation?this.openConversation(this.conversation.row,cx,this.conversation.row.readChain?{}:{at:this.conversation.value?.messages.find(m=>m.anchor)?.at_ms||this.conversation.value?.messages[0]?.at_ms}):this.refresh(cx))
    ]);
  }
  render(cx) {
    const t=this.ui.colors();
    return v_flex().id("root").size_full().min_h(0).bg(t.surface).text_color(t.foreground).text_size(14).track_focus(this.handle)
      .on_size_change((size,cx)=>{if(size.width!==this.size.width||size.height!==this.size.height){this.size=size;cx.notify();}})
      .on_key_down((e,cx)=>{
        if(e.keystroke==="cmd-shift-m"){this.marks=!this.marks;cx.stop_propagation();cx.notify();}
        if(e.key==="escape" && this.confirm){this.confirm=null;cx.stop_propagation();cx.notify();}
        else if(e.key==="escape" && this.selection.peek){this.selection.peek=null;this.context=null;cx.stop_propagation();cx.notify();}
      }).children([
        this.toolbar(cx),
        h_flex().px(24).py(8).gap(8).items_center().children([
          this.ui.label("Machines",true),...["all",...this.sources.keys()].map(key=>this.ui.button("machine-"+key,key==="all"?"All":key||"Here",(_e,cx)=>{this.leaveBatch();this.scan=null;this.machine=key;this.tablePage=0;this.reconcile(cx);this.refresh(cx);cx.notify();},this.machine===key))
        ]),
        h_flex().px(24).py(4).gap(18).flex_wrap().children(this.sourceList().map(s=>this.status(s,this.tab))),
        this.batch?.count>1?this.batchProgress():this.notice||this.undo.length?h_flex().px(24).py(8).gap(12).items_center().children([this.ui.label(this.notice||`${this.undo.length} dismissal${this.undo.length===1?"":"s"} can be undone.`),...(this.undo.length?[this.ui.button("undo",this.undo.length>1?`Undo ${this.undo.length}`:"Undo",(_e,cx)=>this.dismiss(this.undo,cx,"restore"),false,this.busy)]:[])]):null,
        this.conversation?this.conversationView(cx):this.tab==="asks"?this.asksView(cx):this.tab==="sessions"?this.sessionsView(cx):this.quotasView()
      ].filter(Boolean));
  }
  batchProgress() {
    const {action,count,done,stop}=this.batch,verb=action==="dismiss"?"Dismissing":"Restoring";
    return h_flex().px(24).py(8).gap(12).items_center().children([
      this.ui.label(stop?`Stopping after the current ask · ${done} of ${count} done`:`${verb} ${Math.min(done+1,count)} of ${count}`),
      this.ui.button("stop-batch","Stop",(_e,cx)=>{if(this.batch)this.batch.stop=true;cx.notify();},false,stop)
    ]);
  }
  // batchControls offers to dismiss everything shown for the session, and says so when a
  // filter or an incomplete list makes that less than the session's open asks.
  batchControls(group) {
    if(this.section!=="pending" || group.rows.length<2)return [];
    const scope=batchScope(group,this.askRows());
    if(!scope)return [h_flex().gap(8).items_center().children([
      this.ui.button("batch","Dismiss all…",()=>{},false,true),
      this.ui.label("aiq cannot tell which session these belong to. Dismiss them one at a time.",true)
    ])];
    const {rows,total}=scope,n=rows.length,{machine}=rows[0],where=machine?`on ${machine}`:"on this machine";
    const partial=this.sources.get(machineKey(machine))?.asks?.value?.partial;
    const kind=n<total?"matching":partial?"loaded":"pending";
    const notes=[n<total?`Only asks matching the filter, of ${total} ${partial?"loaded":"pending"} in this session.`:"",
      partial?"The list is incomplete. Asks that are not loaded stay pending.":""].filter(Boolean);
    if(this.confirm?.group!==group.key)return [h_flex().gap(8).children([
      this.ui.button("batch",kind==="pending"?`Dismiss all ${n}…`:`Dismiss ${n} ${kind} asks…`,(_e,cx)=>this.askBatch(rows,cx,kind,notes),false,this.busy)
    ])];
    const confirm=this.confirm,count=confirm.rows.length,t=this.ui.colors();
    return [v_flex().p(12).gap(8).rounded(6).border(1).border_color(t.accent).bg(t.raised).children([
      this.ui.label(`Dismiss ${count} ${confirm.kind} asks for ${group.name||group.workspace.split("/").filter(Boolean).pop()||"this session"} ${where}?`).font_semibold(),
      this.ui.label(`${group.provider} · ${rows[0].conversation_id}`,true),
      ...confirm.notes.map(text=>this.ui.label(text,true)),
      h_flex().gap(8).children([
        this.ui.button("cancel-batch","Cancel",(_e,cx)=>{this.confirm=null;cx.notify();}),
        this.ui.button("confirm-batch",`Dismiss ${count}`,(_e,cx)=>this.confirmBatch(confirm,cx),true,this.busy)
      ])
    ])];
  }
  asksView(cx) {
    const list=this.groupList(),row=this.current(),group=list.find(g=>g.key===this.selection.group),t=this.ui.colors();
    const sidebar = v_flex().size_full().min_w(0).min_h(0).bg(t.chrome).children([
        v_flex().p(16).gap(10).children([
          this.ui.input(this.filter).rounded(5),
          h_flex().gap(8).flex_wrap().children([this.ui.button("pending","Pending",(_e,cx)=>{this.leaveBatch();this.section="pending";this.reconcile(cx);cx.notify();},this.section==="pending"),this.ui.button("done","Done / dismissed",(_e,cx)=>{this.leaveBatch();this.section="done";this.reconcile(cx);cx.notify();},this.section==="done")]),
          this.ui.label(`${list.length} sessions · ${list.reduce((n,g)=>n+g.rows.length,0)} loaded asks`,true)
        ]),
        div().id("session-group-viewport").relative().flex_1().min_h(0).w_full().on_size_change((size,cx)=>{if(Math.abs(this.groupsHeight-size.height)>1||Math.abs(this.groupsWidth-size.width)>1){this.groupsHeight=size.height;this.groupsWidth=size.width;cx.notify();}}).children([
          v_virtual_list("session-groups",list.length,askCardHeight + 2 * askCardMargin,i=>list[i].key,range=>list.slice(range.start,range.end).map(g=>
            v_flex().id("group-"+g.key).w(Math.max(1,this.groupsWidth-16)).mx(8).my(askCardMargin).p(12).gap(4).h(askCardHeight).rounded(6).border(1).border_color(g.key===this.selection.group?t.accent:t.border).bg(g.key===this.selection.group?t.raised:t.surface).children([
              h_flex().h(20).flex_shrink_0().gap(8).justify_between().children([
                div().min_w(0).font_semibold().line_height("20px").truncate().child(g.workspace.split("/").filter(Boolean).pop()||"Unknown workspace"),
                this.ui.label(g.rows.length).line_height("20px").flex_shrink_0()
              ]),
              this.ui.label(g.name?g.name+" · "+g.provider:g.provider+" · "+g.rows[0].conversation_id.slice(0,8),true).line_height("20px").flex_shrink_0().truncate(),
              this.ui.label((g.machine??"Here")+" · "+localTime(g.updated),true).line_height("20px").flex_shrink_0().truncate(),
              this.ui.label(g.workspace,true).line_height("20px").flex_shrink_0().truncate()
            ]))).h(Math.max(1,this.groupsHeight)).w_full().track_scroll(this.groupsScroll).on_item_click((key,cx)=>{const group=list.find(g=>g.key===key);if(group)this.choose(group.rows[0],cx);}),
          Scrollbar.vertical("session-groups").absolute().inset_0()
        ]),
        !list.length?div().p(16).child("No matching asks in the loaded data."):null
    ].filter(Boolean));
    const detail = row && group
      ? this.askView(row,group,cx)
      : this.ui.panel("ask-empty").child(this.ui.label("Choose a session to review its asks.",true));
    const sidebarMax = Math.max(260, Math.min(640, this.size.width * 0.5));
    return h_resizable("asks-split").w_full().flex_1().min_h(0)
      .h(Math.max(300,this.size.height-150))
      .child(resizable_panel().size(320).size_range(260, sidebarMax).child(sidebar))
      .child(resizable_panel().size_range(300).child(detail));
  }
  askView(row,group,cx) {
    const index=group.rows.findIndex(r=>rowKey(r)===rowKey(row)),peeking=this.selection.peek===rowKey(row),data=this.detail?.value;
    const restore=row.state==="dismissed"||row.state==="closed";
    const question=v_flex().h_full().flex_1().min_w(0).min_h(0).children([
      v_flex().px(24).py(16).gap(10).border_b(1).border_color(this.ui.colors().border).children([
        h_flex().gap(8).items_center().children([
          div().flex_1().min_w(0).font_semibold().truncate().child(group.name||group.workspace),
          this.ui.button("prev","←",(_e,cx)=>this.choose(group.rows[index-1],cx),false,index<=0),this.ui.label(`${index+1} / ${group.rows.length}`),this.ui.button("next","→",(_e,cx)=>this.choose(group.rows[index+1],cx),false,index>=group.rows.length-1)
        ]),
        ...(group.name?[this.ui.label(group.workspace,true)]:[]),
        this.ui.label(`${row.provider} · ${row.conversation_id.slice(0,8)} · ${row.machine??"Here"}`,true),
...this.batchControls(group)
      ]),
      this.ui.panel("question").child(v_flex().gap(16).children([
        this.ui.label(`First asked ${localTime(row.raised_at_ms)}${row.repeats?" · repeated "+row.repeats+" times":""} · Ask ${row.id}`,true),
        this.detail?.loading?this.ui.label("Loading full ask…",true):null,
        this.detail?.error?this.ui.label(errorText(this.detail.error),true):null,
        this.prose("ask-text-"+row.id,data?.latest.text??row.latest.preview,this.marks),
        (data?.latest.truncated || !data&&row.latest.truncated)?this.ui.warning("Ask excerpt · display limit reached."):null,
        h_flex().gap(8).flex_wrap().children([
          this.ui.button("dismiss",restore?"Restore":"Dismiss",(_e,cx)=>this.dismiss([row],cx,restore?"restore":"dismiss"),true,this.busy),
          ...(row.state==="probably-done"?[this.ui.button("reopen","Reopen ask",(_e,cx)=>this.dismiss([row],cx,"restore"),false,this.busy)]:[]),
          this.ui.button("peek",peeking?"Close context":"Peek at original context",(_e,cx)=>this.peek(row,cx),peeking),
          this.ui.button("copy","Copy ask",(_e,cx)=>cx.write_to_clipboard(data?.latest.text??row.latest.preview),false,!data),
          this.ui.button("terminal",row.terminal?.relation==="workspace_current"?"Current workspace terminal":"Go to terminal",(_e,cx)=>this.focusTerminal(row,cx),false,this.busy||!row.terminal)
        ]),
        !row.terminal?this.ui.label(terminalText(row.terminal_reason),true):null,
        this.ui.label("Reply in the session’s terminal.",true)
      ].filter(Boolean)))
    ]);
    return h_flex().h_full().items_stretch().flex_1().min_w(0).min_h(0).children([question,...(peeking?[this.contextView(row,cx)]:[])]);
  }
  contextView(row,cx) {
    const c=this.context,t=this.ui.colors();
    return v_flex().h_full().w("46%").min_w(0).min_h(0).bg(t.chrome).border_l(1).border_color(t.border).children([
      v_flex().px(24).py(16).gap(10).border_b(1).border_color(t.border).children([
        h_flex().gap(8).items_center().children([div().font_semibold().flex_1().child("Original context"),this.ui.button("refresh-context","Refresh",(_e,cx)=>{this.selection.peek=null;this.peek(row,cx);}),this.ui.button("close-context","Close",(_e,cx)=>{this.selection.peek=null;this.context=null;cx.notify();})]),
        this.ui.input(this.search).rounded(5),
        this.ui.label(c?.value?.placement?.confidence==="time+text"?"Matched ask highlighted below":c?.value?.placement?.confidence==="time"?"Located by timestamp; check the highlighted message":"Original turn not located",true),
        c?.omissions?this.ui.warning(c.omissions):null
      ].filter(Boolean)),
      c?.loading?this.ui.panel("context-loading").child("Loading conversation…"):c?.error?this.ui.panel("context-error").child(errorText(c.error)):this.messageList(c?.value,this.contextScroll,"context-messages"),
      c?.value?this.pageControls(c.value,{machine:row.machine,host:row.host,provider:row.provider,id:row.conversation_id},cx,true):null
    ].filter(Boolean));
  }
  messageList(data,scroll,id) {
    if(!data?.messages.length)return this.ui.panel(id).child(this.ui.label("No messages in this window.",true));
    const t=this.ui.colors();
    // A chain conversation names each session where its messages begin, and any it could not read.
    const sessions=data.sessions,dividers=[];let shown=-1;
    const divider=k=>{const s=sessions[k];return div().id(id+"-session-"+k).px(4).pt(8).border_b(1).border_color(t.accent).child(this.ui.label(sessionDivider(s,k,sessions.length)).font_semibold());};
    return v_flex().id(id).flex_1().min_h(0).overflow_y_scrollbar().track_scroll(scroll).p(24).gap(16).children(data.messages.map(m=>{
      const before=[];
      if(sessions&&Number.isSafeInteger(m.session)&&m.session!==shown){for(let k=shown>=0?shown+1:data.cursor?.before?m.session:0;k<=m.session;k++)before.push(divider(k));shown=m.session;}
      const user = m.role === "user";
      const highlighted = m.anchor || this.match === m.key;
      const header = this.ui.label(`${m.source || m.role} · ${localTime(m.at_ms)}${m.anchor ? (this.conversation?.row.match ? " · search match" : " · matching ask") : ""}`,!user);
      const card = v_flex().id(id+"-"+m.key).min_w(0).p(16).gap(10).rounded(6)
        .border(1).border_color(highlighted ? t.accent : t.border)
        .bg(user || highlighted ? t.raised : t.surface);
      const item=(user ? card.ml(24) : card).children([
        user ? header.font_semibold() : header,
        this.prose(id+"-text-"+m.key,m.text,this.marks),
        ...(m.truncated ? [this.ui.warning("Message excerpt · display limit reached.")] : [])
      ]);
      // Dividers ride with the message they precede: one list child per message keeps
      // message indexes valid for scrolling.
      return before.length ? v_flex().id(id+"-with-"+m.key).gap(16).children([...before,item]) : item;
    }));
  }
  pageControls(data,row,cx,context=false) {
    // Paging leaves the newest window, so it stops following.
    const page=(cx,options)=>{this.follow=false;this.openConversation(row,cx,options);};
    return h_flex().px(24).py(12).gap(8).children([
      this.ui.button("earlier","Earlier messages",(_e,cx)=>page(cx,{before:data.cursor.before}),false,!data.cursor?.before),
      this.ui.button("later","Later messages",(_e,cx)=>page(cx,{after:data.cursor.after}),false,!data.cursor?.after),
      ...(context?[this.ui.button("full","Full conversation",(_e,cx)=>page(cx,data.messages?.some(m=>m.anchor)?{anchor:data.messages.find(m=>m.anchor).key}:{at:data.placement?.anchor_ms}))]:[])
    ]);
  }
  conversationView(cx) {
    const c=this.conversation;
    return v_flex().h(Math.max(300,this.size.height-150)).flex_1().min_h(0).children([
      h_flex().px(24).py(14).gap(12).items_center().children([
        this.ui.button("back","← Back",(_e,cx)=>{this.conversation=null;cx.notify();}),this.ui.label(c.row.name||c.row.cwd||c.row.id),div().flex_1(),
        ...(this.follow&&c.value?[this.ui.label(c.followError?"Updates unavailable · showing the last loaded messages":c.checkedAt?"Following · checked "+clockTime(c.checkedAt):"Following",true)]:[]),
        this.ui.button("follow",this.follow?"Following ✓":"Follow",(_e,cx)=>this.toggleFollow(cx),this.follow),
        this.ui.input(this.search).w(300)
      ]),
      c.omissions?div().px(24).child(this.ui.warning(c.omissions)):null,
      c.loading?this.ui.panel("conversation-loading").child("Loading conversation…"):c.error?this.ui.panel("conversation-error").child(c.error==="conflict"&&c.row.match?"The message changed. Return to Sessions and search again.":errorText(c.error)):this.messageList(c.value,this.scroll,"conversation"),
      c.value?this.pageControls(c.value,c.row,cx):null
    ].filter(Boolean));
  }
  readSession(row,cx) {
    if(row.match?.anchor)this.follow=false;
    this.openConversation(row,cx,row.match?.anchor?{anchor:row.match.anchor}:{});
  }
  sessionsView(cx) {
    const searching=this.scan && [...this.scan.values()].some(c=>c.loading);
    let rows=[];const seen=new Set(),q=this.sessionFilter.value().trim().toLowerCase();
    for(const s of this.sourceList()){const e=(this.scan?this.scan.get(s):s.sessions)?.value;if(!e||seen.has(e.host.id))continue;seen.add(e.host.id);rows.push(...e.data.rows.map(r=>({...r,machine:s.machine,host:e.host.id})));}
    if(!this.scan)rows=rows.filter(r=>[r.name,r.cwd,r.provider,r.machine??"Here",r.live].join(" ").toLowerCase().includes(q));
    rows=rows.filter(r=>(this.workers||!r.worker)&&(!this.hasAsks||r.pending_asks_known&&r.pending_asks>0)&&(!this.liveOnly||r.live==="live"));
    if(!this.splitChains)rows=collapseChains(rows);
    // A search anchor belongs to one transcript, never to a chain window.
    if(this.scan)for(const row of rows)row.readChain=false;
    sortSessions(rows,this.sort,this.desc);
    const keyFor=r=>[r.host,r.provider,r.kind,r.id||r.lease_id||r.cwd].join("\u001f");
    const selected=rows.find(r=>keyFor(r)===this.tableSelected);
    const cols=[["name","Session"],["cwd","Workspace"],["machine","Machine"],["provider","Provider"],["pending_asks","Asks"],["updated_ms","Last activity"],["live","Status"],["terminal","Terminal"]];
    const widths=["22%","26%","8%","8%","6%","17%","7%","6%"];
    return v_flex().h(Math.max(300,this.size.height-150)).flex_1().min_h(0).px(24).py(16).gap(14).children([
      h_flex().gap(8).items_center().flex_wrap().children([
        this.ui.input(this.sessionFilter).w(300),
        searching?this.ui.button("stop-search","Stop search",(_e,cx)=>{
          for(const c of this.scan.values())if(c.loading){c.stopped=true;c.loading=false;}
          cx.notify();
        }):this.ui.button("search-sessions","Search messages · "+(this.machine==="all"?"All machines":this.machine||"Here"),(_e,cx)=>this.searchSessions(cx),false,!q),
        ...(this.scan?[this.ui.button("clear-search","Clear",(_e,cx)=>{this.scan=null;this.sessionFilter.set_value("");this.tableSelected=null;cx.notify();})]:[]),
        ...[["hasAsks","Has asks"],["liveOnly","Live only"],["workers","Include workers"],["splitChains","Each session"]].map(([key,text])=>this.ui.button("filter-"+key,text,(_e,cx)=>{this[key]=!this[key];this.tablePage=0;cx.notify();},this[key])),
        this.ui.label(this.scan?[`${rows.length} matches shown`,matchOrder(rows)].filter(Boolean).join(" · "):`${rows.length} loaded rows`,true),div().flex_1(),
        ...this.sourceList().filter(s=>!this.scan&&s.sessions?.value?.data.window.cursor).map(s=>this.ui.button("older-"+machineKey(s.machine),"Older · "+(s.machine??"Here"),(_e,cx)=>this.load(s,"sessions",cx,{before:s.sessions.value.data.window.cursor},true),false,s.sessions.loading))
      ]),
      h_flex().gap(8).items_center().children([
        this.ui.button("read-selected","Read conversation",(_e,cx)=>this.readSession(selected,cx),false,!selected?.id),
        this.ui.button("asks-selected","Review asks",(_e,cx)=>this.showSessionAsks(selected,cx),false,!selected?.pending_asks_known||selected.pending_asks<1),
        this.ui.button("terminal-selected","Go to terminal",(_e,cx)=>this.focusTerminal(selected,cx),false,this.busy||(!selected?.id&&!selected?.lease_id)||!["live","open"].includes(selected.live)&&!selected.terminal),
        this.ui.label(selected?.match?(matchRank(selected)===2?"Opens at an approximate match":"Opens at matching message"):q&&!this.scan&&!rows.length?"Press Enter to search message history":"Select a row · double-click to read",true)
      ]),
      ...(selected?.match?[this.ui.label(selected.match.excerpt).min_w(0)]:[]),
      div().id("sessions-table-scroll").min_h(0).flex_1().child(
        Table.new("sessions-grid").flex().flex_col().flex_1().min_h(0).h_full().w_full().accessibility_label("Sessions across machines").row_count(rows.length+1).column_count(cols.length).children([
          TableHeader.new("headers").flex().flex_col().w_full().child(TableRow.new("header-row",1).flex().flex_row().items_center().w_full().children(cols.map(([key,title],i)=>TableHead.new("head-"+key,i+1).w(widths[i]).min_w(0).flex_shrink_0().p(6).child(key==="terminal"?this.ui.label(title):this.ui.button("sort-"+key,title+(this.sort===key?(this.desc?" ↓":" ↑"):""),(_e,cx)=>{this.desc=this.sort===key?!this.desc:true;this.sort=key;this.tablePage=0;cx.notify();}).px(6).w_full().truncate())))),
          TableBody.new("session-body").flex().flex_col().flex_1().min_h(0).w_full().child(
            div().id("session-grid-viewport").relative().flex_1().min_h(0).min_w(0).w_full().track_focus(this.gridFocus).on_size_change((size,cx)=>{if(Math.abs(this.gridHeight-size.height)>1||Math.abs(this.gridWidth-size.width)>1){this.gridHeight=size.height;this.gridWidth=size.width;cx.notify();}}).on_key_down((event,cx)=>{
              const index=rows.findIndex(r=>keyFor(r)===this.tableSelected);
              if(event.keystroke==="up"||event.keystroke==="down"){const next=Math.max(0,Math.min(rows.length-1,index+(event.keystroke==="down"?1:-1)));if(rows[next]){this.tableSelected=keyFor(rows[next]);this.gridScroll.scroll_to_item(next,"center");cx.stop_propagation();cx.notify();}}
              const current=rows.find(r=>keyFor(r)===this.tableSelected);if(event.keystroke==="enter"&&current?.id){this.readSession(current,cx);cx.stop_propagation();}
            }).children([
            v_virtual_list("session-rows",rows.length,this.scan?60:40,i=>keyFor(rows[i]),range=>rows.slice(range.start,range.end).map((r,i)=>TableRow.new("session-"+keyFor(r),range.start+i+2).flex().flex_row().items_center().h(this.scan?60:40).w(Math.max(1,this.gridWidth)).bg(keyFor(r)===this.tableSelected?this.ui.colors().raised:this.ui.colors().surface).children(cols.map(([key],j)=>{
            let value=key==="name"?(r.name||r.id.slice(0,8)||"Workspace history")+(r.readChain?` · ${r.chain.size} sessions`:""):key==="machine"?(r.machine??"Here"):key==="pending_asks"?(r.pending_asks_known?String(r.pending_asks):"Unknown"):key==="updated_ms"?localTime(r.updated_ms):r[key];
            if(key==="name"&&!r.id)value="Recorded workspace";
            if(key==="terminal")value=r.terminal?"Linked":"—";
            const child=key==="name"&&r.match?v_flex().min_w(0).gap(3).children([
              this.ui.label(value).truncate(),
              this.ui.label((matchRank(r)===2?"Approximate · ":"")+r.match.excerpt,true).truncate().tooltip(r.match.excerpt)
            ]):this.ui.label(value).truncate();
            return TableCell.new("cell-"+i+"-"+j,j+1).w(widths[j]).min_w(0).flex_shrink_0().p(6).border_b(1).border_color(this.ui.colors().border).child(child);
          })))).h(Math.max(1,this.gridHeight)).w_full().track_scroll(this.gridScroll).on_item_click((key,cx)=>{
            const row=rows.find(r=>keyFor(r)===key);if(!row)return;
            const now=Date.now(),double=this.lastRowClick?.key===key&&now-this.lastRowClick.at>=0&&now-this.lastRowClick.at<350;
            this.tableSelected=key;this.lastRowClick={key,at:now};this.gridFocus.focus();if(double&&row.id)this.readSession(row,cx);cx.notify();
          }),
            Scrollbar.vertical("session-rows").absolute().inset_0()
          ]))
        ]))
    ]);
  }
  quotaCard(account, now, duplicates = []) {
    const t = this.ui.colors();
    const identity = [account.plan, account.label || account.identity].filter(Boolean).join(" · ");
    const grant = quotaResetGrant(account);
    const mismatch = quotaMismatch(account);
    const renewals = quotaRenewals(account);
    const duplicateText = account.enabled !== false && duplicates.length
      ? `${account.provider === "claude" ? "Same quota account as" : "Same account as"} ${duplicates.join(", ")}`
      : "";
    return v_flex().min_w(0).p(12).gap(6).rounded(6).border(1).border_color(t.border).children([
      h_flex().justify_between().items_start().gap(10).children([
        h_flex().min_w(0).gap(7).flex_wrap().children([
          div().font_semibold().child(account.id.startsWith(account.provider+"/") ? account.id : account.provider+"/"+account.id),
          identity ? this.ui.label(identity,true) : null
        ].filter(Boolean)),
        this.ui.label(account.rank && account.score !== null
          ? `#${account.rank} · ${Number(account.score).toFixed(1)}/h` : "Unranked",true).flex_shrink_0()
      ]),
      ...account.windows.map(w => {
        const name = w.label || w.key;
        const used = w.used_pct === null || w.used_pct < 0 ? null : w.used_pct;
        const countdown = quotaCountdown(w, now);
        const resetTooltip = countdown ? `${name} resets ${localTime(w.resets_at_ms)} (local time)` : `${name} reset time unavailable`;
        return h_flex().items_center().gap(8).children([
          this.ui.label(name,w.binding===false).min_w(0).w("33%").truncate().tooltip(name),
          div().flex_1().min_w(0).h(6).rounded(3).bg(t.raised).child(
            div().h(6).rounded(3).w(Math.min(100,used??0)+"%").bg(used>=95?t.ansi1:used>=80?t.ansi3:t.ansi2)
          ),
          this.ui.label(used===null?"Unknown":used.toFixed(0)+"%").w(52).text_right().flex_shrink_0(),
          this.ui.countdown(countdown, resetTooltip)
        ]);
      }),
      grant ? this.ui.label(grant,true).min_w(0).max_w_full().whitespace_normal()
        .text_color(account.reset_credits>0?t.ansi2:t.muted) : null,
      !account.eligible && !renewals.some(hint=>hint.kind==="login")
        ? this.ui.label(account.ineligible || account.reason || "Currently ineligible",true) : null,
      ...account.leases.map(l => {
        const text = `${l.mode} · ${l.workspace || l.cwd}`;
        return this.ui.label(text,true).min_w(0).truncate().tooltip(text);
      }),
      mismatch ? this.ui.label(mismatch).min_w(0).max_w_full().whitespace_normal().text_color(t.ansi1).font_semibold() : null,
      duplicateText ? this.ui.label(duplicateText).min_w(0).max_w_full().whitespace_normal().text_color(t.ansi3) : null,
      ...renewals.map(hint => h_flex().items_baseline().gap(8).flex_wrap().children([
        this.ui.label(hint.text).text_color(t.ansi1).font_semibold(),
        hint.command ? this.ui.label(hint.command).font_family("Menlo") : null
      ].filter(Boolean))),
      account.poll_error && !renewals.some(hint=>hint.text==="Quota authorization required") && account.ineligible!=="authentication required"
        ? this.ui.label("Latest quota read failed.",true) : null
    ].filter(Boolean));
  }
  quotaTodo() {
    const t = this.ui.colors();
    const machines = [];
    for (const {machine, quotas} of this.sources.values()) {
      const entries = [];
      for (const account of quotas?.value?.data.accounts ?? []) {
        const hints = quotaRenewals(account);
        if (!hints.length) continue;
        const mismatch = quotaMismatch(account);
        if (mismatch) {
          const chooseOne = hints.length > 1 && !hints.some(hint => hint.text === "Quota authorization required");
          entries.push(this.ui.label(`${account.id} · ${mismatch}${chooseOne ? " (run one)" : ""}`)
            .text_color(t.ansi1).whitespace_normal());
        }
        for (const {kind, text, command} of hints) {
          if (!command) {
            entries.push(this.ui.label(`${account.id} · ${text}`,true).whitespace_normal());
            continue;
          }
          const id = JSON.stringify([machine,account.id,kind]);
          entries.push(h_flex().w_full().min_w(0).items_center().gap(8).children([
            this.ui.label(command).font_family("Menlo").flex_1().min_w(0).whitespace_normal(),
            this.ui.button("quota-copy-"+id,this.copiedQuotaCommand?.id===id?"Copied":"Copy",(_e,cx)=>{
              cx.write_to_clipboard(command);
              const copied = {id};
              this.copiedQuotaCommand = copied;
              cx.notify();
              cx.timer.after(1800,cx=>{
                if (this.copiedQuotaCommand !== copied) return;
                this.copiedQuotaCommand = null;
                cx.notify();
              });
            }).w(66).px(6).py(3).flex_shrink_0()
          ]));
        }
      }
      if (!entries.length) continue;
      machines.push(v_flex().w(420).max_w_full().min_w(0).gap(4).children([
        div().font_semibold().child(machine === null ? "On this machine" : `On ${machine}`),
        quotas.error ? this.ui.label("Showing last known data",true) : null,
        ...entries
      ].filter(Boolean)));
    }
    if (!machines.length) return null;
    return v_flex().id("quota-todo").w_full().min_w(0).gap(8).p(12)
      .rounded(6).border(1).border_color(t.border).bg(t.chrome).children([
        div().text_size(16).font_semibold().child("TODO · Account access"),
        h_flex().w_full().min_w(0).items_start().gap(20).flex_wrap().children(machines)
      ]);
  }
  quotasView() {
    const t=this.ui.colors();
    const now=Date.now();
    return v_flex().id("quotas-scroll").h(Math.max(300,this.size.height-150)).flex_1().min_h(0).overflow_y_scrollbar().px(24).py(10).gap(18).children([this.quotaTodo(),...this.sourceList().map(s=>{
      const e=s.quotas?.value;
      const duplicates=e?quotaDuplicateIdentities(e.data.accounts):new Map();
      return v_flex().gap(8).children([
        div().font_semibold().text_size(18).child(s.machine??"Here"),
        ...(e?[h_flex().gap(16).items_start().children(["agy","claude","codex",...(e.data.accounts.some(a=>a.provider==="copilot")?["copilot"]:[])].map(provider=>v_flex().flex_1().min_w(0).gap(8).children([
          div().text_color(t.muted).font_semibold().child(provider.toUpperCase()),
          ...e.data.accounts.filter(a=>a.provider===provider).map(account=>this.quotaCard(account,now,duplicates.get(account.id)??[]))
        ])))]:[this.ui.label("No quota snapshot available.",true)])
      ]);
    })].filter(Boolean));
  }
}
