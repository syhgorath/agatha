"use strict";
// Eklenti ekranı: eklentileri gösterir, açar ve kapatır. app.js'in
// yardımcılarını kullanır; eklentinin yazdığı metinler de textContent ile yazılır.

let pluginTurn = 0; // ekran kapanınca ya da yenilenince geciken yanıt yok sayılır

function closePlugins() {
  pluginTurn++;
  $("plugins").hidden = true;
  $("plugins").replaceChildren();
}

async function showPlugins() {
  stream?.abort();
  stream = null;
  current = null;
  clear();
  $("task").hidden = true;
  $("plugins").hidden = false;
  drawSessions();
  await loadPlugins("GET", "plugins");
}

// loadPlugins, isteği yapar ve dönen son listeyi çizer. focus: odaklanacak eklenti.
async function loadPlugins(method, path, body, focus) {
  const turn = ++pluginTurn;
  try {
    const m = await (await api(method, path, body)).json();
    if (turn !== pluginTurn) return;
    notice("");
    drawPlugins(m.plugins || [], m.workspace);
    if (focus) $("plugins").querySelector(`[data-plugin="${CSS.escape(focus)}"] button`)?.focus();
  } catch (e) {
    if (turn !== pluginTurn) return;
    // Eklenti bu arada değişmiş olabilir: ekranda son hali dursun.
    if (method !== "GET") await loadPlugins("GET", "plugins", undefined, focus);
    notice(e.message);
  }
}

function drawPlugins(list, dir) {
  const title = el("h2", "", "Eklentiler");
  title.id = "plugins-title";
  const where = el("p", "note", "Klasör: ");
  where.append(el("code", "", dir));
  $("plugins").replaceChildren(title, where);
  if (!list.length) {
    const how = el("p", "", "Henüz eklenti yok. Örnek oluşturmak için terminalde: ");
    how.append(el("code", "", "agentd plugin new deneme"));
    $("plugins").append(how);
    return;
  }
  $("plugins").append(el("p", "note", "Değişiklikler sonraki görevde geçerli olur; süren oturumu etkilemez."), ...list.map(pluginRow));
}

function pluginRow(p) {
  const box = el("article", "plugin"), h = el("h3", "", p.name + (p.version ? " " + p.version : ""));
  box.dataset.plugin = p.name;
  box.setAttribute("aria-label", p.name);
  const on = p.enabled && !p.problem;
  box.append(h, el("p", "status" + (on ? " on" : ""), on ? "Açık" : p.enabled ? "Açık ama kullanılamıyor" : p.known ? "Kapalı" : "Yeni, henüz açılmadı"));
  if (p.description) box.append(el("p", "", p.description));
  if (p.problem) box.append(el("p", "warn", p.problem));
  const tools = el("ul");
  for (const t of p.tools || []) {
    const li = el("li");
    li.append(el("strong", "", t.name), el("p", "", t.description), el("code", "", t.command),
      el("p", t.allowed ? "warn" : "note", t.allowed ? "Onay sormadan çalışır" : "Her çağrıda onay ister"));
    tools.append(li);
  }
  if (tools.children.length) box.append(tools);
  if (p.workspaces) box.append(el("p", "note", "Yalnızca şu projelerde: " + p.workspaces.join(", ")));
  if (p.known && p.not_granted) box.append(el("p", "warn", "İzin verilmemiş ortam değişkenleri: " + p.not_granted.join(", ")));
  if (p.unset) box.append(el("p", "warn", "Agatha'nın ortamında tanımlı olmayan değişkenler: " + p.unset.join(", ")));

  const actions = el("div", "actions");
  const button = (label, cls, run) => {
    const b = el("button", cls, label);
    b.setAttribute("aria-label", label + ": " + p.name);
    b.onclick = () => run(b);
    actions.append(b);
  };
  if (!p.problem && (!p.enabled || p.not_granted)) button(p.enabled ? "Değişkenlere izin ver" : "Aç", "", () => askPlugin(p, box, actions));
  if (p.enabled) {
    button("Kapat", "quiet", (b) => {
      b.disabled = true;
      loadPlugins("POST", "plugins/" + encodeURIComponent(p.name) + "/disable", undefined, p.name);
    });
  }
  if (actions.children.length) box.append(actions);
  return box;
}

// askPlugin, açmadan önce ne çalışacağını onaylatır.
function askPlugin(p, box, actions) {
  const c = el("div", "card"), row = el("div", "actions");
  c.setAttribute("role", "alertdialog");
  c.setAttribute("aria-label", p.name + " eklentisini aç");
  c.append(el("p", "", "Bu eklentiye güveniyor musun?"));
  c.append(el("p", "risk", "Programları senin yetkilerinle çalışır: dosyalarına ve ağa erişebilir."));
  c.append(el("pre", "", p.tools.map((t) => t.command).join("\n")));
  if (p.not_granted) c.append(el("p", "", "Görmek istediği ortam değişkenleri: " + p.not_granted.join(", ")));
  const allowed = p.tools.filter((t) => t.allowed).map((t) => t.name);
  if (allowed.length) c.append(el("p", "", "Onay sormadan çalışacak araçlar: " + allowed.join(", ")));
  const yes = el("button", "", "Güveniyorum, aç"), no = el("button", "quiet", "Vazgeç");
  yes.onclick = () => {
    yes.disabled = no.disabled = true;
    loadPlugins("POST", "plugins/" + encodeURIComponent(p.name) + "/enable", { digest: p.digest }, p.name);
  };
  no.onclick = () => {
    c.remove();
    actions.hidden = false;
    actions.querySelector("button").focus();
  };
  c.onkeydown = (e) => { if (e.key === "Escape") no.click(); };
  row.append(yes, no);
  c.append(row);
  actions.hidden = true;
  box.append(c);
  no.focus();
}

$("show-plugins").onclick = showPlugins;
