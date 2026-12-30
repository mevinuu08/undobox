"use strict";
const $ = id => document.getElementById(id);
const go = new Proxy({}, { get: (_, m) => (...a) => window.go.main.App[m](...a) });
const el = (tag, cls, text) => {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
};
const said = e => String(e).replace(/^Error: /, "").replace(/^./, c => c.toUpperCase());
const num = n => n.toLocaleString();
const many = (n, one, more) => `${num(n)} ${n === 1 ? one : more}`;
const size = n => n >= 2 ** 30 ? (n / 2 ** 30).toFixed(1) + " GB" : n >= 2 ** 20 ? (n / 2 ** 20).toFixed(1) + " MB" : Math.ceil(n / 1024) + " KB";
const clock = t => new Date(t).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
const day = t => {
  const d = new Date(t), now = new Date(), y = new Date(now);
  y.setDate(now.getDate() - 1);
  if (d.toDateString() === now.toDateString()) return "Today";
  if (d.toDateString() === y.toDateString()) return "Yesterday";
  return d.toLocaleDateString([], { day: "numeric", month: "long", year: "numeric" });
};

let state, current, hist, picked, limit = 50, shown = "", working = false, toldMove = false;

async function busy(text, fn) {
  if (working) return;
  working = true;
  $("busy-text").textContent = text;
  $("busy-bar").removeAttribute("value");
  const late = setTimeout(() => $("busy").hidden = false, 250);
  for (const b of document.querySelectorAll("#undo,#go,#add,#add-first,#resume,#resume-cancel")) b.disabled = true;
  try { return await fn(); }
  catch (e) { note("That did not work", said(e)); }
  finally {
    clearTimeout(late);
    $("busy").hidden = true;
    working = false;
    for (const b of document.querySelectorAll("#undo,#go,#add,#add-first,#resume,#resume-cancel")) b.disabled = false;
    await refresh();
    if (hist && current) markRows();
  }
}

function note(title, text, list = []) {
  for (const d of document.querySelectorAll("dialog[open]")) d.close();
  $("note-title").textContent = title;
  $("note-text").textContent = text;
  $("note-list").replaceChildren(...list.slice(0, 300).map(p => {
    const li = el("li", "", p.path);
    li.append(el("small", "", p.reason));
    return li;
  }));
  if (list.length > 300) $("note-list").append(el("li", "", `and ${num(list.length - 300)} more`));
  $("note").showModal();
}

async function refresh() {
  try { state = await go.State(); }
  catch (e) { if (!$("note").open) note("UndoBox has a problem", said(e)); return; }
  if (state.move && !toldMove) { toldMove = true; note("One step first", `Please ${state.move}. Until then nothing is saved.`); }
  const fs = state.folders;
  if (!fs.some(f => f.id === current)) { current = fs[0]?.id; picked = undefined; }
  $("welcome").hidden = fs.length > 0;
  $("view").hidden = fs.length === 0;
  $("side").hidden = false;
  $("guard-dot").classList.toggle("on", state.guard);
  $("guard-text").textContent = !state.guard ? "Background check is off" : state.login ? "Background check is on" : "Background check is on until you restart";
  const focus = document.activeElement?.dataset?.folder;
  $("folders").replaceChildren(...fs.map(f => {
    const li = el("li"), b = el("button");
    b.type = "button";
    b.dataset.folder = f.id;
    b.setAttribute("aria-current", f.id === current);
    b.append(el("b", "", f.name));
    const bad = problem(f);
    b.append(el("small", bad ? "bad" : "", bad ? "Needs attention" : many(f.glance.last?.files ?? 0, "file", "files")));
    b.onclick = () => { current = f.id; picked = undefined; limit = 50; refresh(); };
    li.append(b);
    return li;
  }));
  if (focus) document.querySelector(`[data-folder="${CSS.escape(focus)}"]`)?.focus();
  if (current) await showFolder(fs.find(f => f.id === current));
}

function problem(f) {
  if (f.glance.silent) return "The drive of this folder does not answer, so changes are not being saved.";
  if (f.glance.missing) return "The folder is gone. If it was deleted, choose a change below and press Undo to bring it back.";
  if (f.glance.pending) return "The last undo was interrupted.";
  if (f.error) return f.error;
  if (f.busy) return `The check that began at ${clock(f.since)} has not ended. The disk may be slow or not answering. Changes are not saved until it does.`;
  if (f.background && !state.guard) return "Not being watched, because the background check is off. Turn it on at the bottom left.";
  return "";
}

async function showFolder(f) {
  $("name").textContent = f.name;
  $("path").textContent = f.path;
  const bad = f.glance.pending ? "" : problem(f), last = f.glance.last;
  $("status").classList.toggle("bad", !!bad);
  $("status").textContent = bad || `Protected: ${many(last?.files ?? 0, "file", "files")}, ${size(last?.bytes ?? 0)}. Saved copies use ${size(f.glance.used)}.${f.rests ? ` Next check at ${clock(f.next)}, after a big save.` : ""}`;
  $("pending").hidden = !f.glance.pending;
  $("moved").hidden = !f.glance.missing || f.glance.pending;
  const un = last?.unsaved ?? 0;
  $("unsaved-open").hidden = !un;
  $("unsaved-open").textContent = `${many(un, "item is", "items are")} NOT protected. See which and why`;
  const key = [f.id, last?.id, last?.time, f.glance.pending, limit].join("|");
  if (key !== shown || hist?.rows.some(r => r.running)) {
    const h = await go.History(f.id, limit);
    if (f.id !== current) return;
    const changed = JSON.stringify(h.rows) !== JSON.stringify(hist?.rows) || !shown.startsWith(f.id);
    hist = h;
    shown = key;
    if (changed) drawRows();
  }
}

const whoText = r => r.kind === "undo" ? "Undo" : r.kind === "unknown" ? "You or another program" : r.agent;

function countSpans(c) {
  const out = [];
  if (c.deleted) out.push(el("span", "del", `${num(c.deleted)} deleted`));
  if (c.changed) out.push(el("span", "chg", `${num(c.changed)} changed`));
  if (c.added) out.push(el("span", "add", `${num(c.added)} added`));
  if (c.renamed) out.push(el("span", "chg", `${num(c.renamed)} renamed`));
  if (!out.length && c.folders) out.push(el("span", "chg", many(c.folders, "folder changed", "folders changed")));
  if (c.unsaved) out.push(el("span", "del", `${num(c.unsaved)} not saved`));
  return out;
}

// Suggest the newest agent change. After an undo there is nothing to suggest.
function suggest(rows) {
  const r = rows.find(r => r.kind !== "unknown");
  return r?.kind === "undo" ? undefined : r ?? rows[0];
}

function drawRows() {
  const box = $("rows"), rows = hist.rows, top = box.scrollTop;
  if (!rows.some(r => r.from === picked)) picked = suggest(rows)?.from;
  const nodes = [];
  let d;
  for (const r of rows) {
    if (day(r.time) !== d) nodes.push(el("h3", "", d = day(r.time)));
    const l = el("label", "row");
    l.dataset.from = r.from;
    const i = el("input");
    i.type = "radio";
    i.name = "row";
    i.checked = r.from === picked;
    i.onchange = () => { picked = r.from; markRows(); };
    l.append(i, el("time", "", clock(r.time)));
    l.append(el("span", "who", whoText(r) + (r.running ? " (still working)" : "")));
    const w = el("span", "what");
    w.append(...countSpans(r.counts));
    if (r.self) w.append(el("span", r.self.includes("deleted") ? "del" : "chg", r.self));
    l.append(w);
    if (r.cmds?.length) {
      const c = el("span", "cmd", r.cmds[0] + (r.cmds.length > 1 ? `  (and ${r.cmds.length - 1} more)` : ""));
      c.title = r.cmds.slice(0, 20).join("\n");
      l.append(c);
    }
    nodes.push(l);
  }
  if (!rows.length) nodes.push(el("p", "none", "No changes yet. When something changes in this folder, it shows up here."));
  box.replaceChildren(...nodes);
  box.scrollTop = top;
  $("more").hidden = !hist.more;
  markRows();
}

function markRows() {
  const at = hist.rows.findIndex(r => r.from === picked);
  document.querySelectorAll(".row").forEach((l, i) => {
    l.classList.toggle("picked", i === at);
    l.classList.toggle("undone", i < at);
  });
  $("bar").hidden = !hist.rows.length;
  $("undo").disabled = at < 0 || working || hist.pending;
  if (hist.pending) { $("bar-text").textContent = "First finish the interrupted undo, or put things back."; return; }
  if (at < 0) { $("bar-text").textContent = "Choose a change above to undo it."; return; }
  const r = hist.rows[at];
  const newer = hist.rows.slice(0, at), agents = newer.filter(x => x.kind === "run" || x.kind === "tool").length;
  const what = r.kind === "undo" ? "Take back the undo" : r.kind === "unknown" ? "Undo the change" : `Undo what ${r.agent} did`;
  $("bar-text").textContent = `${what} at ${clock(r.time)}${agents ? `, and ${many(agents, "newer agent change", "newer agent changes")}` : ""}.`
    + (newer.some(x => x.kind === "unknown") ? " Newer edits that may be your own are kept." : "");
}

// The preview. Only the visible lines are in the page, so 50,000 files are fine.
const LINE = 32;
const verbs = { restore: ["Bring back", "add"], revert: ["Old version", "chg"], remove: ["Remove new", "del"], rename: ["Old name", "chg"], mode: ["Permissions", "chg"], unlock: ["Unlock", "chg"] };
let plan, on, view, tab;

function openPreview(p) {
  plan = p;
  on = new Set(p.items.filter(i => i.on).map(i => i.id));
  const row = hist.rows.find(r => r.from === p.target.id);
  $("preview-title").textContent = row?.kind === "undo" ? "Take back the undo?" : `Go back to before ${row ? clock(row.time) : "this change"}?`;
  const warn = p.running ? `${p.running} is still working here and may change files again. Stop it first.`
    : p.unsure ? "UndoBox did not see when this change ended, so it may include edits of your own." : "";
  $("preview-warn").textContent = warn;
  $("preview-warn").hidden = !warn;
  const groups = [
    ["Will be undone", i => i.on],
    ["Maybe your own edits", i => !i.on && !i.blocked],
    ["Cannot be undone", i => i.blocked],
  ].map(([t, f]) => [t, p.items.filter(f)]).filter(g => g[1].length);
  $("tabs").replaceChildren(...groups.map(([t, items]) => {
    const b = el("button", "", `${t} (${num(items.length)})`);
    b.type = "button";
    b.onclick = () => pickTab(t, items);
    b.dataset.tab = t;
    return b;
  }));
  if (groups.length) pickTab(...groups[0]);
  else { view = []; draw(); $("preview-hint").textContent = "Everything is already as it was then."; }
  sum();
  $("preview").showModal();
  draw();
}

function pickTab(t, items) {
  tab = t;
  view = items;
  for (const b of $("tabs").children) b.setAttribute("aria-pressed", b.dataset.tab === t);
  $("list").scrollTop = 0;
  $("preview-hint").textContent = {
    "Will be undone": "Untick anything you want to keep, such as edits you made yourself while the agent was working.",
    "Maybe your own edits": "These changed again after the agent finished, so they stay as they are unless you tick them.",
    "Cannot be undone": "UndoBox has no saved copy of these, so it leaves them alone.",
  }[t];
  draw();
}

function draw() {
  const box = $("list"), first = Math.max(0, Math.floor(box.scrollTop / LINE) - 4), n = Math.ceil(box.clientHeight / LINE) + 8;
  const focus = document.activeElement?.dataset?.item;
  $("pad").style.height = view.length * LINE + "px";
  const lines = view.slice(first, first + n).map((it, i) => {
    const l = el("label", "item" + (on.has(it.id) ? "" : " off"));
    l.style.top = (first + i) * LINE + "px";
    const c = el("input");
    c.type = "checkbox";
    c.checked = on.has(it.id);
    c.disabled = !!it.blocked;
    c.dataset.item = it.id;
    c.onchange = () => { c.checked ? on.add(it.id) : on.delete(it.id); l.classList.toggle("off", !c.checked); sum(); };
    const [verb, cls] = verbs[it.do];
    const file = el("span", "file");
    file.append(el("bdi", "", it.name + (it.dir ? "/" : "") + (it.from ? `  (now ${it.from})` : "")));
    file.title = it.name + (it.from ? `\nnow: ${it.from}` : "") + (it.blocked ? `\n${it.blocked}` : "");
    l.append(c, el("span", "do " + cls, it.blocked ? "Not possible" : verb), file);
    return l;
  });
  box.replaceChildren($("pad"), ...lines);
  if (focus) box.querySelector(`[data-item="${focus}"]`)?.focus({ preventScroll: true });
}

function sum() {
  const n = { restore: 0, revert: 0, remove: 0, rename: 0, mode: 0, unlock: 0 };
  for (const i of plan.items) if (on.has(i.id)) n[i.do]++;
  const s = [];
  if (n.restore) s.push(`bring back ${num(n.restore)} deleted`);
  if (n.revert) s.push(`put back ${many(n.revert, "old version", "old versions")}`);
  if (n.remove) s.push(`remove ${num(n.remove)} new`);
  if (n.rename) s.push(`rename ${num(n.rename)} back`);
  if (n.mode + n.unlock) s.push(`fix ${many(n.mode + n.unlock, "permission", "permissions")}`);
  $("preview-sum").textContent = s.length ? `This will ${s.join(", ")}. You can undo this too.` : "Nothing is chosen.";
  $("go").textContent = `Undo ${many(on.size, "item", "items")}`;
  $("go").disabled = !on.size;
}

function done(r, what, left = 0) {
  if (!r) return;
  const bits = [];
  if (r.restored) bits.push(`${many(r.restored, "file", "files")} put back`);
  if (r.removed) bits.push(`${many(r.removed, "new file", "new files")} removed`);
  if (r.folders + r.modes) bits.push(`${many(r.folders + r.modes, "folder or permission", "folders and permissions")} fixed`);
  const list = [...r.failed.map(p => ({ path: p.path, reason: "Failed: " + p.reason })), ...r.kept.map(p => ({ path: p.path, reason: "Left alone: " + p.reason }))];
  note(r.failed.length ? "Not everything could be undone" : what, (bits.join(", ") || "Nothing needed to change") + "."
    + (left ? ` ${many(left, "item that may hold your own edits was", "items that may hold your own edits were")} left as they are.`.replace("was left as they are", "was left as it is") : ""), list);
  picked = undefined;
}

$("add").onclick = $("add-first").onclick = async () => {
  let added;
  await busy("Choose a folder…", async () => {
    const id = await go.AddFolder();
    if (id) { current = id; picked = undefined; added = true; }
  });
  if (added && !state.login && !document.querySelector("dialog[open]")) $("ask-login").showModal();
};
$("ask-login").onclose = async e => {
  const yes = e.target.returnValue === "yes";
  e.target.returnValue = "";
  if (!yes) return;
  try { await go.SetLogin(true); } catch (err) { note("That did not work", said(err)); }
  refresh();
};
$("moved").onclick = () => busy("Choose a folder…", async () => { await go.MovedFolder(current); shown = ""; });
$("undo").onclick = () => busy("Looking at the folder…", async () => openPreview(await go.Preview(current, picked)));
$("go").onclick = () => { $("preview").close(); busy("Undoing…", async () => done(await go.Undo(current, [...on]), "Done", plan.items.filter(i => i.later && !i.blocked && !on.has(i.id)).length)); };
$("resume").onclick = () => busy("Finishing…", async () => done(await go.Resume(current, false), "Undo finished"));
$("resume-cancel").onclick = () => busy("Putting things back…", async () => done(await go.Resume(current, true), "Undo cancelled"));
$("list").onscroll = draw;
$("more").onclick = () => { limit += 200; refresh(); };
$("path").onclick = () => go.Reveal(current);
$("forget-open").onclick = () => $("forget").showModal();
$("forget-go").onclick = () => { $("forget").close(); busy("Deleting saved copies…", () => go.Forget(current)); };
$("unsaved-open").onclick = async () => {
  const list = await go.Unsaved(current);
  note("Not protected", "UndoBox has no saved copy of these. If an agent deletes them, they cannot come back.", list.map(u => ({ path: u.path + (u.dir ? "/" : ""), reason: u.reason })));
};
$("settings-open").onclick = () => {
  $("set-guard").checked = state.guard;
  $("set-login").checked = state.login;
  $("set-hook").checked = state.hook;
  $("limits").textContent = `Saves files up to ${num(state.conf.maxFileMB)} MB, uses up to ${state.conf.capGB} GB per folder, and keeps copies for ${state.conf.keepDays} days. The copies are in ${state.home}. They are not encrypted, but only your user account can read them. UndoBox ${state.version}`;
  $("settings").showModal();
};
for (const [id, m] of [["set-guard", "SetGuard"], ["set-login", "SetLogin"], ["set-hook", "SetHook"]]) {
  $(id).onchange = async e => {
    e.target.disabled = true;
    try { await go[m](e.target.checked); }
    catch (err) { e.target.checked = !e.target.checked; note("That did not work", said(err)); }
    e.target.disabled = false;
    refresh();
  };
}
window.runtime.EventsOn("step", text => $("busy-text").textContent = text);
window.runtime.EventsOn("progress", (n, total) => {
  $("busy-bar").max = total;
  $("busy-bar").value = n;
  $("busy-text").textContent = `${$("busy-text").textContent.split("…")[0]}… ${num(n)} of ${num(total)} files`;
});
refresh();
setInterval(() => { if (!working && document.visibilityState === "visible" && !document.querySelector("dialog[open]")) refresh(); }, 2000);
