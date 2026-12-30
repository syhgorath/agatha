"use strict";
// Sunucudan gelen her metin textContent ile yazılır; hiçbir yerde HTML
// olarak yorumlanmaz (model ve dosya içeriği güvenilmezdir).

const $ = (id) => document.getElementById(id);
const MAX_LINES = 3000;

if (location.hash.length > 1) {
  sessionStorage.setItem("key", location.hash.slice(1));
  history.replaceState(null, "", location.pathname); // anahtar adres çubuğunda kalmasın
}
// Yeni adres aynı sekmeye yapıştırılırsa tarayıcı sayfayı kendisi yenilemez.
addEventListener("hashchange", () => location.reload());
const key = sessionStorage.getItem("key") || "";

let current = null; // izlenen oturum
let stream = null; // AbortController
let sessions = [];
let running = {}; // izlenen oturumun started mesajı

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function notice(text) {
  $("notice").textContent = text || "";
  $("notice").hidden = !text;
}

async function api(method, path, body, signal) {
  let r;
  try {
    r = await fetch("/api/" + path, {
      method, signal,
      headers: { Authorization: "Bearer " + key },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch (e) {
    if (e.name === "AbortError") throw e;
    throw new Error("Agatha yanıt vermiyor. Terminalde `agentd serve --web` çalışıyor mu?");
  }
  if (r.ok) return r;
  if (r.status === 401) throw new Error("Bu adresin anahtarı geçersiz. Agatha yeniden başladıysa terminalde yazan yeni adresi aç.");
  const m = await r.json().catch(() => ({}));
  if (m.code === "ERR_BUSY") throw new Error("Bu klasörde başka bir oturum çalışıyor. Bitmesini bekle ya da onu iptal et.");
  const err = new Error(m.error || "İstek başarısız (" + r.status + ")");
  err.code = m.code;
  throw err;
}

// --- oturum listesi

const STATUS = { active: "çalışıyor", paused: "duraklatıldı", completed: "bitti", failed: "yarıda kaldı", abandoned: "bırakıldı" };

async function refresh() {
  try {
    const m = await (await api("GET", "sessions")).json();
    sessions = m.sessions || [];
    drawSessions();
  } catch (e) {
    notice(e.message);
  }
}

function drawSessions() {
  const focused = document.activeElement?.dataset?.session;
  $("sessions").replaceChildren(...sessions.map((s) => {
    const b = el("button");
    b.dataset.session = s.id;
    b.setAttribute("aria-current", s.id === current);
    b.title = s.workspace;
    b.append(el("strong", "", s.workspace.split("/").pop() || s.workspace));
    const when = new Date(s.created_at).toLocaleString("tr-TR", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
    b.append(s.waiting_approval ? el("small", "waiting", "onayını bekliyor") : el("small", "", (STATUS[s.status] || s.status) + ", " + when));
    b.onclick = () => open(s);
    const li = el("li");
    li.append(b);
    return li;
  }));
  if (focused) document.querySelector(`[data-session="${CSS.escape(focused)}"]`)?.focus();
}

// --- görünüm

function clear() {
  board = null;
  $("board").replaceChildren();
  $("work").append($("approval"));
  $("log").replaceChildren();
  $("approval").replaceChildren();
  $("terminal").replaceChildren();
  $("state").textContent = "";
  $("cancel").hidden = true;
  notice("");
}

function nearEnd(box) { return box.scrollHeight - box.scrollTop - box.clientHeight < 60; }

function say(cls, text) {
  const box = $("work"), follow = nearEnd(box);
  $("log").append(el("div", cls, text));
  if (follow) box.scrollTop = box.scrollHeight;
}

function print(source, line) {
  const t = $("terminal"), follow = nearEnd(t);
  const text = line.replace(/\r+$/, "").split("\r").pop(); // ilerleme çubuğu: son hali
  t.append((source ? source + " │ " : "") + text + "\n");
  while (t.childNodes.length > MAX_LINES) t.firstChild.remove();
  if (follow) t.scrollTop = t.scrollHeight;
}

function showForm() {
  stream?.abort();
  current = null;
  clear();
  $("task").hidden = false;
  $("prompt").focus();
  drawSessions();
  records();
}

// --- akış

async function follow(id, method, path, body) {
  stream?.abort();
  const ctl = stream = new AbortController();
  const mine = () => stream === ctl;
  let r;
  try {
    r = await api(method, path, body, ctl.signal);
  } catch (e) {
    if (!mine() || e.name === "AbortError") return false;
    stream = null;
    throw e;
  }
  read(r, id, mine).catch((e) => { if (mine()) notice("Bağlantı koptu: " + e.message); });
  return true;
}

async function read(r, id, mine) {
  const reader = r.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "", done = false;
  for (;;) {
    const chunk = await reader.read();
    if (!mine()) return;
    if (chunk.done) break;
    buf += chunk.value;
    const lines = buf.split("\n");
    buf = lines.pop();
    for (const l of lines) {
      const m = JSON.parse(l);
      if (m.type === "started") id = m.session_id;
      show(m);
      done = done || m.type === "result" || (m.type === "error" && m.code === "ERR_SESSION_FAILED");
    }
  }
  refresh();
  if (done || !id) return;
  // Oturum bitmeden akış kesildi: baştan bağlan, geçmiş yeniden gelir.
  await new Promise((ok) => setTimeout(ok, 1000));
  if (mine()) await follow(id, "GET", "sessions/" + id + "/events");
}

const STATE = { THINKING: "Düşünüyor", EXECUTING: "Çalıştırıyor", WAITING_APPROVAL: "Onayını bekliyor", COMPLETED: "Bitti", ERROR: "Hata" };

const OP = { plan_new: "Plan yazılıyor", plan_run: "Plan çalışıyor", plan_chat: "Cevap yazılıyor", plan_ref: "Kaynak özetleniyor", council_new: "Konsey konuşuyor", council_say: "Konsey konuşuyor", council_lock: "Plan yazılıyor" };

function show(m) {
  switch (m.type) {
    case "started":
      clear();
      $("task").hidden = true;
      $("cancel").hidden = false;
      current = m.session_id;
      running = m;
      $("state").textContent = OP[m.op] || "";
      if (m.record_id) openRecord(m.workspace, m.op, m.record_id, true);
      else if (m.prompt) say("user", m.prompt);
      refresh();
      break;
    case "event": event(m.event); break;
    case "terminal": print(m.source, m.line || ""); break;
    case "approval_request": card(m); refresh(); break;
    case "approval_expiring_soon": say("warn", "Onay süresi dolmak üzere; yanıt vermezsen oturum duraklatılacak."); break;
    case "status":
      if (m.status === "paused") say("warn", "Oturum duraklatıldı. Onaya yanıt verirsen kaldığı yerden sürer.");
      break;
    case "result":
      finish("Bitti");
      if (m.record_id) {
        // Sohbetin cevabı görevin kartındadır; kaydedilemediyse üstte gösterilir.
        settle(m, [["", running.op === "plan_chat" && !m.warning ? "" : m.answer], ["warn", m.warning]]);
        break;
      }
      say("answer", m.answer || "");
      if (m.warning) say("warn", m.warning);
      break;
    case "error":
      if (m.code === "ERR_SESSION_FAILED") {
        finish("Yarıda kaldı");
        const text = /context canceled/.test(m.error) ? "Oturum iptal edildi." : "Oturum bitmeden durdu: " + m.error;
        if (running.op === "council_say") drafts.set("say", running.prompt); // tur kaydedilmedi, yazdığın kaybolmasın
        if (TASKOP[running.op]) drafts.set(TASKOP[running.op] + running.args[0], running.prompt);
        if (m.record_id) {
          settle(m, [["bad", text]]);
          break;
        }
        say("bad", text);
        if (!running.op) resumeButton(m.session_id); // plan ve konsey kendi ekranından yeniden başlatılır
      } else notice(m.error);
  }
}

// settle, plan ya da konsey işlemi bitince kaydın son halini gösterir.
function settle(m, outcome) {
  const task = TASKOP[running.op] && !outcome.some((o) => o[1]) ? "task-" + running.args[0] : "";
  openRecord(running.workspace, m.op, m.record_id, false, outcome).then(() => ($(task) || $("board")).scrollIntoView({ block: "start" }));
}

function finish(text) {
  $("state").textContent = text;
  $("cancel").hidden = true;
  $("approval").replaceChildren();
}

function event(ev) {
  const p = ev.payload, sub = ev.trace_id !== ev.session_id;
  if (ev.kind === "StateChanged" && !sub) {
    if (!running.op) $("state").textContent = (STATE[p.to] || p.to) + (p.step ? ", adım " + p.step : "");
    if (p.to !== "WAITING_APPROVAL" && p.from === "WAITING_APPROVAL") $("approval").replaceChildren();
  } else if (ev.kind === "ToolCallRequested") {
    say("tool", (sub ? "alt ajan · " : "") + toolLine(p.tool, p.arguments));
  } else if (ev.kind === "NodeStatusChanged") {
    if (p.to === "BUILDING" || p.to === "FAILED") say("note", p.node + " " + p.title + ": " + (TASK[p.to] || p.to) + (p.note ? " (" + p.note + ")" : ""));
    reloadSoon();
  } else if (ev.kind === "ContextCompacted") {
    say("note", "Konuşma uzadığı için eski adımlar özetlendi.");
  }
}

function toolLine(tool, args) {
  try {
    const a = JSON.parse(args);
    args = a.command || a.path || a.task || a.note || args;
    if (a.node) args = "[" + a.node + "] " + args;
  } catch { /* bozuk JSON olduğu gibi gösterilir */ }
  args = String(args).replace(/\s+/g, " ");
  return tool + " " + (args.length > 200 ? args.slice(0, 200) + " …" : args);
}

function resumeButton(id) {
  const b = el("button", "", "Kaldığı yerden sürdür");
  b.onclick = async () => {
    b.disabled = true;
    try {
      notice("");
      await follow(id, "POST", "sessions/" + id + "/resume", {});
    } catch (e) {
      notice(e.message);
      b.disabled = false;
    }
  };
  $("log").append(b);
}

async function open(s) {
  current = s.id;
  $("task").hidden = true;
  clear();
  drawSessions();
  try {
    await follow(s.id, "GET", "sessions/" + s.id + "/events");
  } catch (e) {
    if (e.code !== "ERR_NOT_FOUND") return notice(e.message);
    $("state").textContent = STATUS[s.status] || s.status;
    say("note", s.workspace);
    say("note", "Bu oturumun ayrıntıları artık bellekte değil.");
    if (s.status === "paused" || s.status === "failed") resumeButton(s.id);
  }
}

// --- onay kartı

const RISK = { LOW: "Düşük risk", MEDIUM: "Orta risk", HIGH: "Yüksek risk" };

// fit, kutuyu içeriği kadar uzatır: onaylanan komutun hiçbir satırı gizli kalmamalı.
function fit(t) {
  t.style.height = "auto";
  t.style.height = t.scrollHeight + 2 + "px";
}

function card(m) {
  const session = m.session_id, answers = new Array(m.requests.length).fill(null);
  const box = $("approval");

  async function send() {
    if (answers.includes(null)) return;
    for (const b of box.querySelectorAll("button, textarea")) b.disabled = true;
    try {
      await api("POST", "sessions/" + session + "/approve", { approval_id: m.approval_id, responses: answers });
      if (current === session) box.replaceChildren();
      refresh();
    } catch (e) {
      notice(e.message);
      card(m); // yanıt ulaşmadı: kart baştan sorulur
    }
  }

  box.replaceChildren(...m.requests.map((q, i) => {
    const c = el("div", "card");
    c.append(el("p", "summary", q.summary));
    c.append(el("p", "risk " + q.risk, RISK[q.risk] || q.risk));
    if (q.detail) {
      const pre = el("pre");
      for (const line of q.detail.split("\n")) {
        pre.append(el("span", line.startsWith("+") ? "add" : line.startsWith("-") ? "del" : "", line + "\n"));
      }
      c.append(pre);
    }
    let edit = null;
    if (q.edit_value) {
      edit = el("textarea");
      edit.value = q.edit_value;
      edit.setAttribute("aria-label", "Çalışacak komut; onaylamadan önce düzenleyebilirsin");
      edit.oninput = () => {
        fit(edit);
        answers[i] = null;
        for (const b of actions.children) b.setAttribute("aria-pressed", "false");
        // Oturum izni modelin istediği komut içindir; düzenlenmiş hali yalnızca bir kez onaylanır.
        if (always) always.disabled = edited();
      };
      c.append(edit);
    }
    const actions = el("div", "actions");
    const add = (label, cls, answer) => {
      const b = el("button", cls, label);
      b.setAttribute("aria-pressed", "false");
      b.onclick = () => {
        for (const o of actions.children) o.setAttribute("aria-pressed", String(o === b));
        answers[i] = answer();
        send();
      };
      actions.append(b);
      return b;
    };
    const edited = () => edit !== null && edit.value !== q.edit_value;
    add("Onayla", "", () => edited() ? { verdict: "user_edited", edited: edit.value } : { verdict: "approve" });
    add("Reddet", "quiet", () => ({ verdict: "deny" }));
    const always = q.once_only ? null : add("Bu oturumda hep izin ver", "quiet", () => ({ verdict: "session_allow" }));
    c.append(actions);
    return c;
  }));
  if (m.requests.length > 1) {
    box.prepend(el("p", "note", m.requests.length + " işlem birlikte onay bekliyor. Hepsini yanıtlayınca gönderilir."));
  }
  for (const t of box.querySelectorAll("textarea")) fit(t);
  box.scrollIntoView({ block: "nearest" });
}

// --- başlangıç

$("new").onclick = showForm;
$("cancel").onclick = async () => {
  try { await api("POST", "sessions/" + current + "/cancel"); } catch (e) { notice(e.message); }
};
$("task").onsubmit = async (ev) => {
  ev.preventDefault();
  const b = ev.submitter;
  if (b) b.disabled = true;
  notice("");
  try {
    localStorage.setItem("workspace", $("workspace").value);
    if (await follow(null, "POST", "sessions", { workspace: $("workspace").value.trim(), prompt: $("prompt").value.trim(), read_only: $("readonly").checked, op: mode() || undefined })) $("prompt").value = "";
  } catch (e) {
    notice(e.message);
  } finally {
    if (b) b.disabled = false;
  }
};
const mode = () => document.querySelector("[name=mode]:checked").value;
for (const r of document.querySelectorAll("[name=mode]")) r.onchange = () => { $("readonly-row").hidden = mode() !== ""; };
$("workspace").onchange = records;
$("workspace").value = localStorage.getItem("workspace") || "";
if (key) {
  refresh();
  records();
  setInterval(() => { if (!document.hidden) refresh(); }, 4000);
} else {
  notice("Adres eksik: `agentd serve --web` komutunun terminalde yazdığı adresin tamamını aç.");
}
