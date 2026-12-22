export const machineKey = machine => machine ?? "";
export const sessionKey = row => [row.host,row.provider,row.conversation_id||"workspace:"+row.workspace].join("\u001f");
export const rowKey = row => row.host+":"+row.id;
export function mergeSessionRows(before,after) {
  const key=r=>[r.kind,r.provider,r.id||r.lease_id||r.cwd].join("\u001f"),rows=new Map(before.map(r=>[key(r),r]));
  for(const row of after){const old=rows.get(key(row));if(!old||row.updated_ms>=old.updated_ms)rows.set(key(row),row);}
  return [...rows.values()];
}
// matchRank puts messages with the whole query as one phrase before those with only its
// words, and those that match only with a typo last. An aiq from before that distinction
// finds only whole phrases and sends no flag.
export const matchRank = row => row.match?.approximate ? 2 : row.match?.exact===false ? 1 : 0;
// matchOrder says how the ranks among the rows are ordered.
export function matchOrder(rows) {
  const ranks=new Set(rows.map(matchRank));
  if(ranks.size<2)return ranks.has(2)?"approximate only":"";
  return [ranks.has(0)&&"exact phrases first",ranks.has(2)&&"approximate last"].filter(Boolean).join(", ");
}
// sortSessions orders rows by a column, within each match rank.
export function sortSessions(rows,key,desc) {
  const direction=desc?-1:1;
  return rows.sort((a,b)=>matchRank(a)-matchRank(b)||direction*(typeof a[key]==="number"?a[key]-b[key]:String(a[key]??"").localeCompare(String(b[key]??""))));
}
// collapseChains shows each aiq long rollover chain as one row: its latest session
// loaded, read as the whole chain. Among search matches, one with the whole phrase
// stands for the chain before a later one without. Rows outside a chain stay as they are.
export function collapseChains(rows) {
  const best=new Map();
  for(const r of rows){if(!r.chain)continue;const key=r.host+"\u001f"+r.chain.key,old=best.get(key);if(!old||(matchRank(r)-matchRank(old)||old.chain.seq-r.chain.seq)<0)best.set(key,r);}
  return rows.filter(r=>!r.chain||best.get(r.host+"\u001f"+r.chain.key)===r).map(r=>r.chain?{...r,readChain:true}:r);
}
// sessionDivider names one session of a chain conversation above its messages.
export function sessionDivider(s,k,n) {
  return [`Session ${k+1} of ${n}`,s.provider,"session "+s.conversation_id.slice(0,8),...(s.started_ms?["started "+localTime(s.started_ms)]:[]),...(s.available?[]:["transcript not available"])].join(" · ");
}
// sameWindow tells whether a followed conversation reread shows nothing new: the same
// messages, each with the same text, and the same sessions readable.
export function sameWindow(a,b) {
  if(!a||!b||a.messages.length!==b.messages.length||(a.cursor?.before??"")!==(b.cursor?.before??"")||(a.sessions?.length??0)!==(b.sessions?.length??0))return false;
  return a.messages.every((m,i)=>{const n=b.messages[i];return m.key===n.key&&m.text===n.text&&!!m.truncated===!!n.truncated;})&&
    (a.sessions??[]).every((s,i)=>s.available===b.sessions[i].available);
}
export function clockTime(ms) { const d=new Date(ms),pad=n=>String(n).padStart(2,"0"); return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`; }
export function localTime(ms) { if(!ms) return "Unknown"; const d=new Date(ms),pad=n=>String(n).padStart(2,"0"); return `${d.getFullYear()}-${pad(d.getMonth()+1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`; }
const minute = 60;
const hour = 60 * minute;
const day = 24 * hour;

export function quotaCountdown(window, now) {
  const reset = window.resets_at_ms;
  if (!Number.isSafeInteger(reset) || reset <= 0) return null;

  const remaining = Math.max(0, (reset - now) / 1000);
  const seconds = Math.max(1, Math.floor(remaining));
  const pad = value => String(value).padStart(2, "0");
  let text = "Reset due";
  if (seconds >= day) {
    text = `${Math.floor(seconds / day)}d ${pad(Math.floor(seconds / hour) % 24)}h`;
  } else if (seconds >= hour) {
    text = `${Math.floor(seconds / hour)}h ${pad(Math.floor(seconds / minute) % 60)}m`;
  } else if (remaining > 0) {
    text = `${Math.floor(seconds / minute)}m ${pad(seconds % 60)}s`;
  }

  const reported = window.window_seconds;
  const duration = Number.isSafeInteger(reported) && reported > 0
    ? reported : window.kind === "weekly" ? 7 * day : null;
  return {text, fraction: duration === null ? null : Math.min(1, remaining / duration)};
}

export function quotaResetGrant(account) {
  if (account.provider !== "claude" && account.provider !== "codex") return "";
  const noun = account.provider === "claude" ? "reset grant" : "reset credit";
  const count = account.reset_credits;
  if (!Number.isSafeInteger(count) || count < 0) return "";
  if (count === 0) return `No ${noun}s`;
  const expiry = account.reset_credit_expires_at_ms;
  return `${count} ${noun}${count === 1 ? "" : "s"}${expiry ? " · next expires "+localTime(expiry).slice(5) : ""}`;
}

export function quotaMismatch(account) {
  if (!account || account.enabled === false) return "";
  const login = account.login;
  if (login?.cli_mismatch !== true || login.cli === "out" || login.cli === "unreadable") return "";
  if (login.has_credential === false) return "";
  if (account.provider === "codex" && account.ineligible === "authentication required") return "";
  const cli = typeof login.cli_identity === "string" ? login.cli_identity.trim() : "";
  const expected = typeof account.identity === "string" ? account.identity.trim() : "";
  if (account.provider === "claude") {
    if (cli && expected) return `CLI is logged in as ${cli}, but quota poll reads ${expected}`;
    if (cli) return `CLI is logged in as ${cli}, which does not match the quota poll`;
    if (expected) return `CLI login does not match quota poll (${expected})`;
    return "CLI login does not match the quota poll";
  }
  if (cli && expected) return `CLI is logged in as ${cli}, but account is ${expected}`;
  if (cli) return `CLI is logged in as ${cli}, which does not match this account`;
  if (expected) return `CLI login does not match ${expected}`;
  return "CLI login does not match this account";
}

export function quotaDuplicateIdentities(accounts) {
  const byIdentity = new Map();
  for (const account of accounts ?? []) {
    if (!account || account.enabled === false) continue;
    const id = typeof account.id === "string" ? account.id.trim() : "";
    const provider = typeof account.provider === "string" ? account.provider.trim() : "";
    const identity = typeof account.identity === "string" ? account.identity.trim().toLowerCase() : "";
    if (!id || !provider || !identity) continue;
    const key = provider + "\u001f" + identity;
    if (!byIdentity.has(key)) byIdentity.set(key, []);
    const list = byIdentity.get(key);
    if (!list.includes(id)) list.push(id);
  }
  const duplicates = new Map();
  for (const ids of byIdentity.values()) {
    if (ids.length < 2) continue;
    for (const id of ids) duplicates.set(id, ids.filter(other => other !== id));
  }
  return duplicates;
}

export function quotaRenewals(account) {
  if (account.enabled === false) return [];
  // Build command hints from the account identifier. Provider error text is
  // only used to recognize the fixed Claude poll failure messages.
  const {id, provider, login} = account;
  const prefix = provider + "/";
  const name = id.startsWith(prefix) ? id.slice(prefix.length) : "";
  let argument = "";
  if (name && !name.startsWith(".") && !name.startsWith("-") && !/[/\u0000-\u001f\u007f-\u009f\s]/.test(name)) {
    argument = /^[A-Za-z0-9_./@+:=,%-]+$/.test(id) ? id : "'" + id.replaceAll("'", "'\\''") + "'";
  }
  const hints = [];
  const add = (kind, text) => hints.push({kind, text, command: argument ? `aiq account ${kind} ${argument}` : ""});
  const missingLogin = login?.has_credential === false && login.cli !== "unreadable";
  const codexAuthRequired = provider === "codex" && account.ineligible === "authentication required";
  const needsLogin = login?.cli === "out" || missingLogin || codexAuthRequired;
  const mismatch = !needsLogin && login?.cli_mismatch === true && login.cli !== "unreadable";
  const needsAuthorize = provider === "claude" && /^(no poll grant|grant expired|usage: HTTP 401)\b/.test(account.poll_error ?? "");
  if (needsLogin) {
    add("login", "CLI login required");
    if (needsAuthorize) add("authorize", "Quota authorization required");
  } else if (mismatch) {
    add("login", provider === "claude" ? "Re-login CLI to match quota" : "Re-login CLI");
    if (needsAuthorize) add("authorize", "Quota authorization required");
    else if (provider === "claude") add("authorize", "Or re-authorize quota poll");
    else if (provider === "codex") add("authorize", "Or confirm CLI identity");
  } else if (needsAuthorize) {
    add("authorize", "Quota authorization required");
  }
  return hints;
}

export function omissionNotice(reply) {
  const omitted = reply?.omitted;
  if (!omitted) return "";
  const notices = [];
  const count = (key, singular, plural, reason) => {
    const n = omitted[key];
    if (Number.isSafeInteger(n) && n > 0) notices.push(`${n} ${n === 1 ? singular : plural} ${reason}`);
  };
  count("rows", "ask omitted", "asks omitted", "by the list limit");
  count("too_large", "transcript skipped", "transcripts skipped", "by the file size limit");
  count("slow", "transcript skipped", "transcripts skipped", "by the read time limit");
  count("unreadable", "transcript", "transcripts", "could not be read");
  count("records", "transcript record skipped", "transcript records skipped", "by the record size limit");
  count("sessions", "earlier session", "earlier sessions", "could not be read");
  count("chain_limit", "earlier session", "earlier sessions", "not shown, by the session limit");
  if (omitted.chain_unknown === 1) notices.push("Other sessions of this chain could not be looked up");
  if (omitted.metadata_limit === 1) notices.push("Session details omitted by the metadata limit");
  if (omitted.metadata_timeout === 1) notices.push("Session details omitted by the read time limit");
  if (omitted.metadata_incomplete === 1) notices.push("Some session details are unavailable");
  return notices.join(" · ");
}
export function terminalText(reason){return ({no_lease:"No running terminal is linked to this conversation.",ended:"The session terminal has ended.",not_herdr:"This session uses another terminal backend.",ambiguous:"More than one terminal matches; choose it in Herdr.",label_missing:"The terminal link could not be verified. Open the workspace in Herdr.",interactive_unmapped:"This session has no recorded terminal link."})[reason]??"The terminal could not be verified.";}
export function groups(rows,query="",section="pending") {
  const result=new Map(), q=query.toLowerCase();
  for(const row of rows) {
    if(section==="pending" && row.state!=="open") continue;
    if(section==="done" && row.state==="open")continue;
    if(q && ![row.workspace,row.session?.name,row.provider,row.machine??"Here",row.latest.preview].join(" ").toLowerCase().includes(q))continue;
    const key=sessionKey(row);
    if(!result.has(key))result.set(key,{key,rows:[],machine:row.machine,workspace:row.workspace,provider:row.provider,name:row.session?.name||"",updated:0});
    const group=result.get(key);group.rows.push(row);group.updated=Math.max(group.updated,row.raised_at_ms);
  }
  return [...result.values()].map(g=>({...g,rows:g.rows.sort((a,b)=>a.raised_at_ms-b.raised_at_ms||Number(a.id)-Number(b.id))})).sort((a,b)=>b.updated-a.updated||a.key.localeCompare(b.key));
}
// batchScope is what one bulk dismissal may write: the open asks shown for one
// session, out of total loaded open asks when a filter hides some. It is null for a
// group that fell back to its workspace, since that can mix several sessions.
export function batchScope(group,rows) {
  const {host,provider,conversation_id}=group.rows[0];
  const same=r=>r.host===host&&r.provider===provider&&r.conversation_id===conversation_id;
  if(!host||!conversation_id||!group.rows.every(same))return null;
  return {rows:group.rows.filter(r=>r.state==="open"),total:rows.filter(r=>same(r)&&r.state==="open").length};
}
const askCount=n=>`${n} ask${n===1?"":"s"}`;
// batchSummary reports every ask of a finished batch once. unconfirmed is the ask whose
// write had no clear result; pending tells whether the refresh still shows it unwritten.
// settled is one the refresh showed as written, which counts as confirmed.
export function batchSummary({action,count,confirmed,skipped=0,left=0,stopped=false,unconfirmed=null,pending=false,settled=null,error=null}) {
  const verb=action==="dismiss"?"dismissed":"restored";
  const parts=[confirmed===count?`${askCount(count)} ${verb}.`:`${confirmed} of ${askCount(count)} ${verb}.`];
  if(skipped)parts.push(`${askCount(skipped)} changed and ${skipped===1?"was":"were"} skipped.`);
  if(unconfirmed)parts.push(pending?`Ask ${unconfirmed} could not be confirmed and still shows its earlier state.`:`The outcome of ask ${unconfirmed} is uncertain. Review it before trying again.`);
  if(settled)parts.push(`The reply for ask ${settled} was lost, and the refresh confirmed it.`);
  if(error)parts.push(errorText(error));
  if(left)parts.push(`${stopped?"Stopped. ":""}${askCount(left)} not attempted.`);
  return parts.join(" ");
}
export class Selection {
  constructor(){this.group=null;this.ask=null;this.peek=null;this.generation=0;}
  choose(row){const key=row?rowKey(row):null;if(key===this.ask)return;this.group=row?sessionKey(row):null;this.ask=key;this.peek=null;this.generation++;}
  reconcile(list){
    const all=list.flatMap(g=>g.rows),same=all.find(r=>rowKey(r)===this.ask);
    if(same)return same;
    const group=list.find(g=>g.key===this.group);
    const next=group?.rows[0]??all[0]??null;this.choose(next);return next;
  }
}
export function errorText(code) { return ({busy:"aiq is busy. Refresh to try again.",unavailable:"Cannot reach aiq on this machine.",not_installed:"aiq is not installed on this machine.",update_required:"Update aiq on this machine to use its native bridge.",not_set_up:"aiq data is not set up on this machine.",source_changed:"The aiq data source changed. Refresh before acting.",conflict:"This ask changed. Review its latest version.",unknown_outcome:"Dismissal could not be confirmed. Refresh before trying again.",too_large:"A size limit prevented aiq from loading this data.",preparing:"Session history is still preparing. Refresh to continue.",not_found:"This item is no longer available.",internal:"aiq returned an unreadable result. Refresh to try again."})[code]??"The request did not complete. Refresh to try again."; }
