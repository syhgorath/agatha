"use strict";
// Plan ve konsey görünümü. app.js'in yardımcılarını kullanır; burada da
// bütün metinler textContent ile yazılır.

let board = null; // açık kayıt: {workspace, op, id, live, outcome}
let shown = ""; // son gösterilen kayıt
const drafts = new Map(); // yazılıp gönderilmemiş metinler; ekran yenilenince kaybolmasın

const TASK = { DRAFT: "onayını bekliyor", LOCKED: "sırada", BUILDING: "çalışıyor", DONE: "bitti", FAILED: "başarısız", STALE: "yeniden onay istiyor" };
const ROLES = { architect: "Mimar", researcher: "Araştırmacı", backend: "Backend", frontend: "Frontend", reviewer: "Denetçi", devops: "DevOps", writer: "Belge yazarı" };
const DECISION = { PROPOSED: "öneri", DECIDED: "karar", REJECTED: "reddedildi" };

const REFERENCE = { url: "web sayfası", file: "proje dosyası", text: "yapıştırılan metin" };
const opened = new Set(); // açık bırakılan bölümler; ekran yenilenince kapanmasın

const isPlan = (op) => op.startsWith("plan_");

async function ask(op, extra) {
  const r = await api("POST", "board", { workspace: board.workspace, op, record_id: board.id, ...extra });
  return r.json();
}

// openRecord, kaydı gösterir. live: bu kayıt üzerinde çalışan oturum izleniyor.
// outcome: az önce biten işlemin sonucu, [sınıf, metin] listesi.
function openRecord(workspace, op, id, live, outcome = []) {
  if (shown !== id) { drafts.clear(); opened.clear(); }
  shown = id;
  $("board").before($("approval")); // onay kartı uzun planın altında kaybolmasın
  board = { workspace, op: isPlan(op) ? "plan_show" : "council_show", id, live, outcome };
  return reload();
}

async function reload() {
  const b = board;
  if (!b) return;
  try {
    const m = await ask(b.op);
    if (board === b) draw(m);
  } catch (e) {
    if (board === b) notice(e.message);
  }
}

// Görev durumu olayı kayıttan hemen önce gelir ve peş peşe gelebilir.
let timer = 0;
function reloadSoon() {
  clearTimeout(timer);
  timer = setTimeout(reload, 300);
}

async function change(op, args, draft) {
  const b = board;
  notice("");
  try {
    const m = await ask(op, { args });
    if (draft) drafts.delete(draft);
    if (board !== b) return;
    draw(m);
    if (m.warning) notice(m.warning);
  } catch (e) {
    if (board === b) notice(e.message);
  }
}

// start, model kullanan bir işlemi oturum olarak başlatır.
async function start(op, prompt, draft, args) {
  notice("");
  try {
    if (await follow(null, "POST", "sessions", { op, workspace: board.workspace, record_id: board.id, prompt, args, model: $("model").value || undefined }) && draft) drafts.delete(draft);
  } catch (e) {
    notice(e.message);
  }
}

function draw(m) {
  const box = $("board"), focused = document.activeElement?.dataset?.key;
  box.replaceChildren(...(m.plans ? planView(m.plans[0]) : councilView(m.councils[0])));
  if ($("model").value) box.firstChild.after(el("p", "note", "Buradan başlattığın işler " + $("model").value + " ile yapılır. Modeli yeni görev ekranından değiştirebilirsin."));
  if (board.outcome.some((o) => o[1])) {
    const c = el("div", "outcome");
    for (const [cls, text] of board.outcome) lines(c, cls, "", text);
    box.firstChild.after(c);
  }
  for (const t of box.querySelectorAll("textarea")) fit(t);
  if (focused) box.querySelector(`[data-key="${CSS.escape(focused)}"]`)?.focus();
}

function button(label, key, cls, run) {
  const b = el("button", cls, label);
  b.dataset.key = key;
  b.onclick = run;
  return b;
}

// lines, dolu olan metni etiketiyle ekler.
function lines(box, cls, label, items) {
  for (const t of [items || []].flat()) if (t) box.append(el("p", cls, label + t));
}

// editor, bir düğmeyi açılınca metin kutusuna çevirir.
function editor(box, actions, { key, label, title, value, submit, empty }) {
  if (drafts.has(key)) {
    const t = el("textarea");
    t.dataset.key = key;
    t.value = drafts.get(key);
    t.setAttribute("aria-label", title);
    t.placeholder = title;
    t.oninput = () => { drafts.set(key, t.value); fit(t); };
    const row = el("div", "actions");
    row.append(button(label, key + ":ok", "", () => (t.value.trim() || empty) ? submit(t.value.trim(), key) : t.focus()),
      button("Vazgeç", key + ":no", "quiet", () => { drafts.delete(key); reload(); }));
    box.append(t, row);
    return;
  }
  actions.append(button(label, key, "quiet", () => { drafts.set(key, value); reload(); }));
}

// section, açılıp kapanan bir bölümdür; açık mı kapalı mı olduğu hatırlanır.
function section(box, key, title) {
  const d = el("details");
  d.open = opened.has(key);
  d.ontoggle = () => { d.open ? opened.add(key) : opened.delete(key); };
  d.append(el("summary", "", title));
  box.append(d);
  return d;
}

// --- plan

// TASKOP, tek bir görev üzerinde çalışan oturumlar: yarıda kalırsa kullanıcının
// yazdığı, görevin ilgili kutusuna geri konur.
const TASKOP = { plan_chat: "chat:", plan_ref: "ref:" };

function planView(info) {
  const working = board.live && TASKOP[running.op] ? running.args?.[0] : ""; // üzerinde konuşulan görev
  const plan = info.plan, tasks = plan.nodes.filter((n) => n.kind === "LEAF"), root = plan.nodes[0];
  const out = [el("h2", "", "Plan: " + info.title)];
  const head = el("div", "goal"), actions = el("div", "actions");
  head.append(el("p", "", root.description));
  info.busy = info.running || !!working;
  const open = tasks.filter((n) => n.status === "DRAFT" || n.status === "STALE");
  if (info.running) {
    head.append(el("p", "note", board.live ? "Plan çalışıyor; bitene kadar değiştirilemez." : "Plan şu anda çalışıyor. İzlemek için soldaki listeden çalışan oturumu aç."));
  } else if (!working) {
    if (open.length) actions.append(button("Hepsini onayla", "approve", "", () => change("plan_approve", open.map((n) => n.id))));
    if (tasks.some((n) => n.status === "FAILED" || (n.status === "LOCKED" && !info.waiting?.[n.id]))) {
      actions.append(button("Onaylı görevleri çalıştır", "run", open.length ? "quiet" : "", () => start("plan_run")));
    }
    editor(head, actions, { key: "edit:root", label: "Hedefi değiştir", title: "Planın hedefi; değişince bütün görevler yeniden onay ister", value: root.description, submit: (t, k) => change("plan_edit", ["root", t], k) });
  }
  head.append(actions);
  out.push(head);
  if (tasks.length > 1) out.push(graph(tasks, info));
  for (const n of tasks) out.push(taskCard(n, plan, info, n.id === working));
  return out;
}

function statusText(n, info) {
  const wait = info.waiting?.[n.id];
  return n.status === "LOCKED" && wait ? wait.join(", ") + " bitmesini bekliyor" : TASK[n.status] || n.status;
}

function taskCard(n, plan, info, working) {
  const c = el("article", "task " + n.status), actions = el("div", "actions");
  c.id = "task-" + n.id;
  c.append(el("h3", "", n.id + " " + n.title), el("p", "status", statusText(n, info)));
  const module = plan.nodes.find((m) => m.id === n.parent);
  lines(c, "meta", "", [module?.title, n.writes ? "dosya değiştirir" : "yalnızca okur"].filter(Boolean).join(", "));
  if (!drafts.has("edit:" + n.id)) lines(c, "", "", n.description);
  lines(c, "", "Bitti sayılır: ", n.done_when);
  lines(c, "meta", "Bağlı olduğu görevler: ", (n.depends_on || []).join(", "));
  lines(c, "warn", "", n.note);
  lines(c, "warn", "Düzeltilecek: ", n.feedback);
  if (n.result?.length || n.files?.length) {
    const d = section(c, "result:" + n.id, "Sonuç");
    lines(d, "", "", n.result);
    lines(d, "meta", "Değişen dosyalar: ", (n.files || []).join(", "));
  }
  references(c, n, info);
  if (working && running.op === "plan_ref") c.append(el("p", "note", "Kaynak okunup özetleniyor…"));
  chat(c, n, info, working && running.op === "plan_chat");
  if (info.busy) return c;

  if (n.status === "DRAFT" || n.status === "STALE") actions.append(button("Onayla", "approve:" + n.id, "", () => change("plan_approve", [n.id])));
  editor(c, actions, { key: "edit:" + n.id, label: "Değiştir", title: n.id + " görevinin açıklaması", value: n.description, submit: (t, k) => change("plan_edit", [n.id, t], k) });
  editor(c, actions, { key: "chat:" + n.id, label: "Konuş", title: "Yalnızca bu görev üzerine yaz: soru sor ya da değişiklik iste", value: "", submit: (t, k) => { opened.add(k); start("plan_chat", t, k, [n.id]); } });
  if ((n.references || []).length < 3) editor(c, actions, { key: "ref:" + n.id, label: "Kaynak ekle", title: "Web adresi, projedeki bir dosyanın yolu ya da yapıştırılmış metin", value: "", submit: (t, k) => start("plan_ref", t, k, [n.id]) });
  if (n.status !== "DONE") actions.append(button("Bitmiş say", "done:" + n.id, "quiet", () => change("plan_done", [n.id])));
  actions.append(button("Çıkar", "remove:" + n.id, "quiet", () => change("plan_remove", [n.id])));
  const role = el("select");
  role.dataset.key = "role:" + n.id;
  role.setAttribute("aria-label", n.id + " görevini yapan rol");
  if (!n.role) role.append(new Option("Rolsüz", ""));
  for (const [id, name] of Object.entries(ROLES)) role.append(new Option(name, id));
  role.value = n.role || "";
  role.onchange = async () => { await change("plan_role", [n.id, role.value]); role.value = n.role || ""; };
  actions.append(role);
  c.append(actions);
  return c;
}

// references, göreve eklenen kaynakların özetleridir: ajan bunları görür.
function references(c, n, info) {
  for (const r of n.references || []) {
    const d = section(c, "ref:" + n.id + r.id, "Kaynak: " + r.source);
    d.append(el("p", "meta", (REFERENCE[r.kind] || r.kind) + ". İşi yapan ajana yalnızca bu özet verilir:"));
    const ul = el("ul");
    for (const t of r.digest || []) ul.append(el("li", "", t));
    d.append(ul);
    lines(d, "warn", "", r.note);
    if (!info.busy) d.append(button("Kaynağı çıkar", "unref:" + n.id + r.id, "quiet", () => change("plan_unref", [n.id, r.id])));
  }
}

// chat, yalnızca bu görev üzerine konuşmadır.
function chat(c, n, info, working) {
  const turns = n.chat || [];
  if (!turns.length && !working) return;
  const d = section(c, "chat:" + n.id, "Bu görev üzerine konuşma");
  if (working) d.open = true;
  for (const [i, t] of turns.entries()) {
    d.append(el("h4", "", "Sen"), el("p", "", t.user), el("h4", "", "Agatha"), el("p", "", t.reply));
    if (!t.description) continue;
    if (t.applied) {
      d.append(el("p", "meta", "Önerdiği görev metni uygulandı."));
    } else if (i < turns.length - 1) {
      d.append(el("p", "meta", "Bir görev metni önerdi; uygulanmadı."));
    } else {
      const box = el("div", "proposal");
      box.append(el("h4", "", "Önerilen görev metni"), el("p", "", t.description));
      lines(box, "", "Bitti sayılır: ", t.done_when);
      if (!info.busy) box.append(button("Görevi böyle değiştir", "accept:" + n.id, "", () => change("plan_accept", [n.id])));
      d.append(box);
    }
  }
  if (working) d.append(el("h4", "", "Sen"), el("p", "", running.prompt), el("p", "note", "Cevap yazılıyor…"));
}

// graph, görevleri bağımlılık sırasına göre sütunlara dizer.
function graph(tasks, info) {
  const W = 190, H = 46, GX = 46, GY = 14, ns = $("graph").namespaceURI;
  const byID = new Map(tasks.map((n) => [n.id, n])), level = new Map();
  const depth = (n) => {
    if (!level.has(n.id)) {
      level.set(n.id, 0); // sunucu çevrimi reddeder; yine de sonsuza gitmesin
      const before = (n.depends_on || []).map((d) => byID.get(d)).filter(Boolean);
      // Belge yazarı bütün işler bitince çalışır.
      if (n.role === "writer") before.push(...tasks.filter((t) => t.role !== "writer"));
      level.set(n.id, before.length ? 1 + Math.max(...before.map(depth)) : 0);
    }
    return level.get(n.id);
  };
  const rows = [], at = new Map();
  for (const n of tasks) {
    const x = depth(n), y = rows[x] = (rows[x] ?? -1) + 1;
    at.set(n.id, { x: x * (W + GX) + 1, y: y * (H + GY) + 1 });
  }
  const add = (parent, tag, attrs, text) => {
    const e = document.createElementNS(ns, tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    if (text !== undefined) e.textContent = text;
    parent.append(e);
    return e;
  };
  const width = rows.length * (W + GX) - GX + 2, height = (Math.max(...rows) + 1) * (H + GY) - GY + 2;
  const box = el("div", "graph");
  const svg = add(box, "svg", { width, height, viewBox: `0 0 ${width} ${height}`, role: "img", "aria-label": "Görevlerin çalışma sırası; ayrıntıları aşağıdaki kartlarda" });
  for (const n of tasks) for (const d of n.depends_on || []) {
    const a = at.get(d), b = at.get(n.id);
    if (!a) continue;
    const x1 = a.x + W, y1 = a.y + H / 2, y2 = b.y + H / 2, mid = (x1 + b.x) / 2;
    add(svg, "path", { d: `M${x1} ${y1}C${mid} ${y1} ${mid} ${y2} ${b.x} ${y2}`, class: "edge" });
  }
  const cut = (s, n) => s.length > n ? s.slice(0, n - 1) + "…" : s;
  for (const n of tasks) {
    const p = at.get(n.id), g = add(svg, "g", { class: "node " + n.status, transform: `translate(${p.x} ${p.y})` });
    add(g, "title", {}, n.id + " " + n.title);
    add(g, "rect", { width: W, height: H, rx: 5 });
    add(g, "text", { x: 10, y: 19 }, cut(n.id + " " + n.title, 25));
    add(g, "text", { x: 10, y: 36, class: "sub" }, cut(statusText(n, info), 30));
    g.onclick = () => document.getElementById("task-" + n.id).scrollIntoView({ block: "start" });
  }
  return box;
}

// --- konsey

function councilView(info) {
  const s = info.session, busy = board.live, locked = !!info.plan_id;
  const out = [el("h2", "", "Konsey: " + s.topic)];
  const decided = (s.decisions || []).some((d) => d.status === "DECIDED");

  for (const [i, r] of (s.rounds || []).entries()) {
    const c = el("article", "round");
    c.append(el("h3", "", "Tur " + (i + 1) + "/" + info.max_rounds));
    const part = (title, items) => {
      if (!items?.length) return;
      const ul = el("ul");
      for (const t of items) ul.append(el("li", "", t));
      c.append(el("h4", "", title), ul);
    };
    part("Sen", r.user ? [r.user] : []);
    part("Araştırmacı", r.points);
    part("Araştırmacının sana soruları", r.questions);
    part("Kontrolcü", r.review);
    part("Riskler", (r.risks || []).map((k) => k.risk + (k.mitigation ? " Önlem: " + k.mitigation : "")));
    out.push(c);
  }

  out.push(el("h2", "", "Kararlar"));
  if (!s.decisions?.length) out.push(el("p", "note", "Konsey henüz karar önermedi."));
  for (const d of s.decisions || []) {
    const c = el("article", "task " + d.status), actions = el("div", "actions");
    c.append(el("h3", "", d.id + " " + d.topic), el("p", "status", DECISION[d.status] || d.status), el("p", "", d.text));
    lines(c, "meta", "Neden: ", d.reason);
    lines(c, "meta", "Not: ", d.note);
    if (!locked && !busy) {
      if (d.status !== "DECIDED") actions.append(button("Onayla", "decide:" + d.id, "", () => change("council_decide", [d.id])));
      editor(c, actions, { key: "amend:" + d.id, label: "Değiştirip onayla", title: d.id + " için senin kararın", value: d.text, submit: (t, k) => change("council_amend", [d.id, t], k) });
      if (d.status !== "REJECTED") editor(c, actions, { key: "reject:" + d.id, label: "Reddet", title: "Nedeni (konsey sonraki turda görür; boş bırakabilirsin)", value: "", empty: true, submit: (t, k) => change("council_reject", [d.id, t], k) });
      c.append(actions);
    }
    out.push(c);
  }

  if (locked) {
    const b = button("Planı aç", "open-plan", "", () => openRecord(board.workspace, "plan_show", info.plan_id, false));
    out.push(el("p", "note", "Konsey kilitlendi; kararlardan bir plan yazıldı."), b);
    return out;
  }
  if (busy) return out;
  if (info.rounds < info.max_rounds) {
    const t = el("textarea"), key = "say";
    t.dataset.key = key;
    t.value = drafts.get(key) || "";
    t.rows = 3;
    t.oninput = () => { drafts.set(key, t.value); fit(t); };
    const label = el("label", "", "Konseye yaz");
    label.append(t);
    const send = button("Yeni tur başlat", "say:ok", "quiet", () => t.value.trim() ? start("council_say", t.value.trim(), key) : t.focus());
    out.push(label, send);
  } else {
    out.push(el("p", "note", "Konsey en fazla " + info.max_rounds + " tur konuşur. Açık kararları sonuçlandırıp planı kilitle."));
  }
  const lock = button("Planı kilitle", "lock", "", () => start("council_lock"));
  lock.disabled = info.open > 0 || !decided;
  out.push(el("h2", "", "Plana geç"), el("p", "note", lock.disabled ? "Önce açık önerilerin hepsini onayla ya da reddet; en az bir karar onaylı olmalı." : "Onaylı kararlardan bir görev planı yazılır. Hiçbir görev kendiliğinden çalışmaz."), lock);
  return out;
}

// --- klasörün kayıtları (başlangıç formunun altında)

async function records() {
  const workspace = $("workspace").value.trim(), box = $("records");
  if (!workspace) return box.replaceChildren();
  let m;
  try {
    m = await (await api("POST", "board", { workspace, op: "list" })).json();
  } catch {
    return box.replaceChildren(); // form yine de kullanılabilir
  }
  if ($("workspace").value.trim() !== workspace) return;
  const row = (op, r, state) => {
    const b = el("button");
    b.append(el("strong", "", r.title), el("small", "", state));
    b.onclick = () => showRecord(workspace, op, r.id);
    const li = el("li");
    li.append(b);
    return li;
  };
  const list = (title, items) => {
    if (!items.length) return [];
    const ul = el("ul", "list");
    ul.append(...items);
    return [el("h2", "", title), ul];
  };
  box.replaceChildren(
    ...list("Bu klasörün planları", (m.plans || []).map((r) => row("plan_show", r, (r.running ? "çalışıyor, " : "") + r.done + "/" + r.total + " görev bitti"))),
    ...list("Bu klasörün konseyleri", (m.councils || []).map((r) => row("council_show", r, r.plan_id ? "kilitli, planı yazıldı" : r.rounds + " tur, " + r.open + " öneri açık"))));
}

function showRecord(workspace, op, id) {
  stream?.abort();
  stream = current = null;
  clear();
  $("task").hidden = true;
  drawSessions();
  openRecord(workspace, op, id, false);
}
