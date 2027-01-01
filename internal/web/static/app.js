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
let archived = false; // listede arşiv gösteriliyor

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (tag === "button") e.type = "button"; // formun içindeki düğme görevi başlatmasın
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
  if (m.code === "ERR_IN_USE") throw new Error("Bu oturum hâlâ çalışıyor. Önce iptal et ya da bitmesini bekle; terminalde açıksa orada kapat.");
  const err = new Error(m.error || "İstek başarısız (" + r.status + ")");
  err.code = m.code;
  throw err;
}

// --- oturum listesi

const STATUS = { active: "çalışıyor", paused: "duraklatıldı", completed: "bitti", failed: "yarıda kaldı", abandoned: "bırakıldı" };

async function refresh() {
  const wanted = archived;
  try {
    const m = await (await api("GET", "sessions" + (wanted ? "?archived=1" : ""))).json();
    if (wanted !== archived) return; // bu arada öbür listeye geçildi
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
    const project = s.workspace.split("/").pop() || s.workspace;
    b.title = (s.title ? s.title + "\n" : "") + s.workspace;
    b.append(el("strong", "", s.title || project));
    const when = new Date(s.created_at).toLocaleString("tr-TR", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
    b.append(s.waiting_approval ? el("small", "waiting", "onayını bekliyor") : el("small", "", (STATUS[s.status] || s.status) + ", " + when));
    b.append(el("small", "", [s.title && project, s.model].filter(Boolean).join(" · ")));
    b.onclick = () => open(s);
    const li = el("li");
    li.append(b);
    return li;
  }));
  if (focused) document.querySelector(`[data-session="${CSS.escape(focused)}"]`)?.focus();
  $("archive-title").hidden = !archived;
  $("show-archive").textContent = archived ? "Oturumlara dön" : "Arşivi göster";
  $("archive-finished").hidden = archived || !sessions.some((s) => !s.live && (s.status === "completed" || s.status === "abandoned"));
  $("empty").hidden = sessions.length > 0;
  $("empty").textContent = archived ? "Arşiv boş." : "Henüz oturum yok.";
  const s = sessions.find((s) => s.id === current);
  $("archive").hidden = $("delete").hidden = !s || s.live;
  $("archive").textContent = archived ? "Arşivden çıkar" : "Arşivle";
}

// manage, açık oturumu listeden kaldırır ve yeni görev ekranına döner.
async function manage(method, path) {
  const id = current;
  try {
    await api(method, path);
    if (current === id) showForm();
  } catch (e) {
    notice(e.message);
  }
  refresh();
}

// askDelete, onayı sayfanın içinde sorar: macOS uygulamasının penceresi
// tarayıcının hazır onay kutusunu göstermez.
function askDelete() {
  const id = current;
  const c = el("div", "card"), actions = el("div", "actions");
  c.setAttribute("role", "alertdialog");
  c.setAttribute("aria-label", "Oturumu kalıcı sil");
  c.append(el("p", "", "Bu oturum kalıcı olarak silinsin mi?"));
  c.append(el("p", "risk", "Yazışması, komut kayıtları ve alt ajanları silinir; geri alınamaz. Projendeki dosyalara, planlara ve güvenlik kaydına (audit.jsonl) dokunulmaz."));
  const yes = el("button", "danger", "Kalıcı sil"), no = el("button", "quiet", "Vazgeç");
  yes.onclick = () => {
    yes.disabled = no.disabled = true;
    $("confirm").replaceChildren();
    manage("DELETE", "sessions/" + id);
  };
  no.onclick = () => { $("confirm").replaceChildren(); $("delete").focus(); };
  c.onkeydown = (e) => { if (e.key === "Escape") no.click(); };
  actions.append(yes, no);
  c.append(actions);
  $("confirm").replaceChildren(c);
  $("work").scrollTop = 0;
  no.focus();
}

// --- görünüm

function clear() {
  board = null;
  $("board").replaceChildren();
  $("work").append($("approval"));
  $("log").replaceChildren();
  $("confirm").replaceChildren();
  $("approval").replaceChildren();
  $("terminal").replaceChildren();
  $("state").textContent = "";
  $("cancel").hidden = true;
  clearUsage();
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
  loadForm();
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
      archived = false; // çalışan oturum listede görünsün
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
      changes(m.session_id);
      break;
    case "error":
      if (m.code === "ERR_SESSION_FAILED") {
        finish("Yarıda kaldı");
        const text = /context canceled/.test(m.error) ? "Oturum iptal edildi." : budgetText(m.error) || "Oturum bitmeden durdu: " + m.error;
        if (running.op === "council_say") drafts.set("say", running.prompt); // tur kaydedilmedi, yazdığın kaybolmasın
        if (TASKOP[running.op]) drafts.set(TASKOP[running.op] + running.args[0], running.prompt);
        if (m.record_id) {
          settle(m, [["bad", text]]);
          break;
        }
        say("bad", text);
        if (!running.op) { // plan ve konsey kendi ekranından yeniden başlatılır
          resumeButton(m.session_id);
          changes(m.session_id);
        }
      } else notice(m.error);
  }
}

// budgetText, bütçesi dolan oturumun açıklamasıdır; neden başkaysa boş döner.
function budgetText(error) {
  if (!error.includes("token budget exceeded")) return "";
  let text = "Token bütçesi doldu; iş yarım kaldı.";
  if (!running.op) text += " Sürdürürsen yeni bir bütçeyle kaldığı yerden devam eder.";
  if (/last \d+ edits of/.test(error)) text += " Model aynı dosyada ilerleyemiyordu: işi küçültmek ya da başka bir model seçmek daha iyi sonuç verebilir.";
  return text;
}

// settle, plan ya da konsey işlemi bitince kaydın son halini gösterir.
function settle(m, outcome) {
  const task = TASKOP[running.op] && !outcome.some((o) => o[1]) ? "task-" + running.args[0] : "";
  openRecord(running.workspace, m.op, m.record_id, false, outcome).then(() => {
    ($(task) || $("board")).scrollIntoView({ block: "start" });
    if (running.op === "plan_run") changes(m.session_id);
  });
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
  } else if (ev.kind === "TokensUsed") {
    countTokens(ev);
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
    try {
      await showHistory(s);
    } catch (e) {
      if (current === s.id) notice(e.message);
    }
    if (current !== s.id) return;
    if (s.status === "paused" || s.status === "failed") resumeButton(s.id);
    await changes(s.id);
    if (current === s.id) $("work").scrollTop = 0;
  }
}

// openById, oturumu kimliğiyle açar; Agatha.app bildirime tıklanınca çağırır.
async function openById(id) {
  archived = false;
  await refresh();
  const s = sessions.find((s) => s.id === id);
  if (s && current !== id) await open(s);
}

// showHistory, bellekten düşmüş oturumun diskteki konuşmasını gösterir.
async function showHistory({ id, model }) {
  const m = await (await api("GET", "sessions/" + id + "/history")).json();
  if (current !== id) return;
  showStoredUsage(m.usage, model);
  if (!m.history) return say("note", "Bu oturumun yazışması kaydedilmemiş.");
  if (m.cut) say("note", "Yazışma çok uzun; yalnızca son bölümü gösteriliyor.");
  for (const e of m.history) {
    if (e.kind === "summary") say("note", "Konuşma uzadığı için buradaki eski adımlar özetlendi.");
    else if (e.kind === "tool") {
      say("tool", toolLine(e.tool, e.args) + (e.failed ? " · olmadı" : ""));
      if (e.output) {
        print("", "$ " + toolLine("", e.args).trim());
        for (const line of e.output.split("\n")) print("", line);
        print("", "");
      }
    } else say(e.kind, e.text);
  }
}

// --- değişen dosyalar

// colored, farkın eklenen ve silinen satırlarını renklendirir.
function colored(diff) {
  const pre = el("pre");
  for (const line of diff.split("\n")) {
    pre.append(el("span", line.startsWith("+") ? "add" : line.startsWith("-") ? "del" : line.startsWith("@@") ? "at" : "", line + "\n"));
  }
  return pre;
}

const FILE = { added: "yeni", deleted: "silindi", modified: "" };

// changes, oturumun değiştirdiği dosyaları konuşmanın sonuna ekler.
async function changes(id) {
  let m;
  try {
    m = await (await api("GET", "sessions/" + id + "/diff")).json();
  } catch (e) {
    if (current === id) say("note", "Değişen dosyalar okunamadı: " + e.message);
    return;
  }
  if (current !== id) return;
  $("changes")?.remove();
  const edited = [...$("log").querySelectorAll(".tool")].some((t) => t.textContent.includes("edit_file "));
  if (m.note === "no_repo" && edited) say("note", "Değişen dosyalar gösterilemiyor: proje klasörü bir git deposu değil.");
  if (m.note === "expired") say("note", "Değişen dosyalar artık gösterilemiyor: eski halleri 7 gün saklanır.");
  if (!m.files) return;
  const box = $("work"), follow = nearEnd(box), c = el("section");
  c.id = "changes";
  c.setAttribute("aria-label", "Değişen dosyalar");
  const sum = (k) => m.files.reduce((n, f) => n + f[k], 0);
  const title = el("h2", "", m.files.length + (m.cut ? "+" : "") + " dosya değişti ");
  title.append(counts(sum("added"), sum("deleted")));
  c.append(title);
  c.append(el("p", "note", m.note === "now"
    ? "Oturumun bitişteki hali saklanmamış; klasörün şu anki hali ile karşılaştırıldı. Sonradan yaptığın değişiklikler de görünür."
    : "Oturum sürerken senin yaptığın değişiklikler de görünür."));
  const small = sum("added") + sum("deleted") <= 60;
  for (const f of m.files) {
    const d = el("details"), s = el("summary");
    d.open = small;
    s.append(el("span", "path", f.path), " ", counts(f.added, f.deleted));
    if (FILE[f.status]) s.append(" ", el("span", "kind", FILE[f.status]));
    d.append(s);
    if (f.patch) d.append(colored(f.patch));
    if (f.cut) d.append(el("p", "note", f.patch ? "Fark uzun; yalnızca başı gösteriliyor." : "Fark gösterilemeyecek kadar uzun."));
    else if (!f.patch) d.append(el("p", "note", f.binary ? "Metin dosyası değil." : "İçerik satırı değişmedi (boş dosya ya da dosya izni)."));
    c.append(d);
  }
  if (m.cut) c.append(el("p", "note", "Çok fazla dosya değişti; yalnızca ilk " + m.files.length + " dosya gösteriliyor."));
  $("log").append(c);
  if (follow) c.scrollIntoView({ block: "nearest" });
}

function counts(added, deleted) {
  const s = el("span", "counts");
  s.append(el("span", "add", "+" + added), " ", el("span", "del", "−" + deleted));
  return s;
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
      c.append(colored(q.detail));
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
$("archive").onclick = () => manage("POST", "sessions/" + current + (archived ? "/unarchive" : "/archive"));
$("delete").onclick = askDelete;
$("archive-finished").onclick = async () => {
  const s = sessions.find((s) => s.id === current);
  try {
    await api("POST", "archive-finished");
    if (s && (s.status === "completed" || s.status === "abandoned")) showForm();
  } catch (e) {
    notice(e.message);
  }
  refresh();
};
$("show-archive").onclick = () => {
  archived = !archived;
  sessions = [];
  showForm();
  refresh();
};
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
    if (await follow(null, "POST", "sessions", { workspace: $("workspace").value.trim(), prompt: $("prompt").value.trim(), model: $("model").value || undefined, read_only: $("readonly").checked, op: mode() || undefined })) $("prompt").value = "";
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
if (key) addEventListener("DOMContentLoaded", () => { // form.js de yüklenince
  refresh();
  records();
  loadForm();
  setInterval(() => {
    if (document.hidden) return;
    refresh();
    if (modelsFailed && !$("task").hidden) models(); // Ollama sonradan açılmış olabilir
  }, 4000);
}); else {
  notice("Adres eksik: `agentd serve --web` komutunun terminalde yazdığı adresin tamamını aç.");
}
