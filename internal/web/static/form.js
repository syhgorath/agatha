"use strict";
// Yeni görev formu: son projeler, klasör seçici ve model. app.js'in
// yardımcılarını kullanır; burada da bütün metinler textContent ile yazılır.

function loadForm() {
  projects();
  models();
}

function setWorkspace(path) {
  $("workspace").value = path;
  markProject();
  records();
}

// --- son projeler

async function projects() {
  let paths = [];
  try {
    paths = (await (await api("GET", "projects")).json()).folders || [];
  } catch { /* form yine de kullanılabilir */ }
  const name = (p, n) => p.split("/").filter(Boolean).slice(-n).join("/") || p;
  const twice = (p) => paths.filter((o) => name(o, 1) === name(p, 1)).length > 1;
  $("projects").replaceChildren(...paths.map((p) => {
    const b = el("button", "quiet", name(p, twice(p) ? 2 : 1));
    b.title = b.dataset.path = p;
    b.onclick = () => { closeFolders(); setWorkspace(p); };
    return b;
  }));
  $("projects").hidden = !paths.length;
  markProject();
}

function markProject() {
  for (const b of $("projects").children) b.setAttribute("aria-pressed", String(b.dataset.path === $("workspace").value.trim()));
}

// --- klasör seçici

let folderTurn = 0; // yalnızca son istenen klasör gösterilir

function closeFolders() {
  folderTurn++;
  $("folders").hidden = true;
  $("folders").replaceChildren();
  $("browse").setAttribute("aria-expanded", "false");
}

const parent = (path) => path.replace(/\/+[^/]*\/*$/, "") || "/";

// browse, yazılı klasörü kardeşleriyle gösterir; yol yanlışsa ev dizininden başlar.
async function browse() {
  const now = $("workspace").value.trim();
  if (!await showFolder(now.includes("/") ? parent(now) : "", true)) await showFolder("");
}

async function showFolder(path, quiet) {
  const turn = ++folderTurn;
  let m;
  try {
    m = await (await api("POST", "folders", { path })).json();
  } catch (e) {
    if (turn !== folderTurn || quiet) return turn !== folderTurn;
    notice("Klasör açılamadı: " + (path || "ev dizini") + ". Silinmiş olabilir ya da okuma izni yoktur.");
    return false;
  }
  if (turn !== folderTurn) return true;
  notice("");
  const at = m.workspace, box = $("folders"), list = el("ul", "list"), actions = el("div", "actions");
  const names = (m.folders || []).sort((a, b) => a.localeCompare(b, "tr", { numeric: true }));
  for (const n of names) {
    const b = el("button", "", n), li = el("li");
    b.onclick = () => showFolder((at === "/" ? "" : at) + "/" + n);
    li.append(b);
    list.append(li);
  }
  const pick = el("button", "", "Bu klasörü seç"), up = el("button", "quiet", "Üst klasör"), no = el("button", "quiet", "Vazgeç");
  pick.onclick = () => { closeFolders(); setWorkspace(at); $("prompt").focus(); };
  up.onclick = () => showFolder(parent(at));
  up.disabled = at === "/";
  no.onclick = () => { closeFolders(); $("browse").focus(); };
  actions.append(pick, up, no);
  box.replaceChildren(el("p", "path", at), actions, names.length ? list : el("p", "hint", "Alt klasör yok."));
  if (m.cut) box.append(el("p", "hint", "Çok fazla klasör var; hepsi gösterilemiyor. Yolu yukarıya elle yazabilirsin."));
  box.hidden = false;
  $("browse").setAttribute("aria-expanded", "true");
  pick.focus();
  return true;
}

// --- model

let modelsFailed = false;

// models, listeyi sunucudan alır. Kullanıcının seçimi kalkmışsa varsayılana
// dönülür ve söylenir; sunucuya ulaşılamadıysa seçim korunur.
async function models() {
  const box = $("model"), wanted = localStorage.getItem("model") || "";
  let m = {}, text = "";
  try {
    m = await (await api("GET", "models")).json();
    modelsFailed = false;
  } catch {
    modelsFailed = true;
    text = "Modeller listelenemedi. Model sunucusu (Ollama) açık mı?";
  }
  if (wanted !== (localStorage.getItem("model") || "")) return; // bu arada seçim değişti
  const names = m.models || (modelsFailed && wanted ? [wanted] : []);
  if (!modelsFailed && wanted && !names.includes(wanted)) text = wanted + " artık sunucuda yok; varsayılan model kullanılacak.";
  box.replaceChildren(new Option(m.model ? "Varsayılan (" + m.model + ")" : "Varsayılan", ""), ...names.map((n) => new Option(n, n)));
  box.value = names.includes(wanted) ? wanted : "";
  $("model-note").textContent = text;
  $("model-note").hidden = !text;
}

// Liste gelene kadar da önceki seçim geçerlidir.
if (localStorage.getItem("model")) $("model").append(new Option(localStorage.getItem("model"), localStorage.getItem("model"), true, true));
$("browse").onclick = () => $("folders").hidden ? browse() : closeFolders();
$("folders").onkeydown = (e) => { if (e.key === "Escape") { closeFolders(); $("browse").focus(); } };
$("workspace").oninput = markProject;
$("model").onchange = () => {
  localStorage.setItem("model", $("model").value);
  $("model-note").hidden = true;
};
