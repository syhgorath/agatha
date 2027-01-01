"use strict";
// Oturum listesi: arama, projeye göre gruplama, arşiv. app.js'in yardımcılarını
// kullanır; burada da bütün metinler textContent ile yazılır.

const STATUS = { active: "çalışıyor", paused: "duraklatıldı", completed: "bitti", failed: "yarıda kaldı", abandoned: "bırakıldı" };

let sessions = [];
let more = false; // listeye sığmayan oturum var
let archived = false; // listede arşiv gösteriliyor
let lastOpened = null; // en son açılan satır; arama onu listeden çıkarsa da düğmeleri kalır
let typing = 0;

const query = () => $("search").value.trim();

async function refresh() {
  const wanted = archived, q = query();
  try {
    const r = q ? await api("POST", "search", { query: q, archived: wanted }) : await api("GET", "sessions" + (wanted ? "?archived=1" : ""));
    const m = await r.json();
    if (wanted !== archived || q !== query()) return; // bu arada başka bir liste istendi
    sessions = m.sessions || [];
    more = !!m.cut;
    drawSessions();
  } catch (e) {
    notice(e.message);
  }
}

// reveal, oturumu gizleyecek arşiv görünümünü ve aramayı kapatır.
function reveal(id) {
  if (!archived && sessions.some((s) => s.id === id)) return;
  archived = false;
  $("search").value = "";
}

// projectNames, klasörlerin kısa adlarıdır; aynı adlı projeler üst klasörüyle ayrılır.
function projectNames() {
  const end = (p, n) => p.split("/").filter(Boolean).slice(-n).join("/") || p;
  const paths = [...new Set(sessions.map((s) => s.workspace))];
  return new Map(paths.map((p) => [p, end(p, paths.some((o) => o !== p && end(o, 1) === end(p, 1)) ? 2 : 1)]));
}

function row(s, project, grouped) {
  const b = el("button");
  b.dataset.session = s.id;
  b.setAttribute("aria-current", s.id === current);
  b.title = (s.title ? s.title + "\n" : "") + s.workspace;
  b.append(el("strong", "", s.title || project));
  const when = new Date(s.created_at).toLocaleString("tr-TR", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  b.append(s.waiting_approval ? el("small", "waiting", "onayını bekliyor") : el("small", "", (STATUS[s.status] || s.status) + ", " + when));
  b.append(el("small", "", [!grouped && s.title && project, s.model].filter(Boolean).join(" · ")));
  b.onclick = () => open(s);
  const li = el("li");
  li.append(b);
  return li;
}

function drawSessions() {
  const focused = document.activeElement?.dataset?.session, q = query(), names = projectNames();
  const grouped = names.size > 1 && $("grouped").checked;
  if (grouped) {
    // Projeler, en yeni oturumu önce olacak biçimde sıralanır.
    $("sessions").replaceChildren(...[...names].map(([path, name]) => {
      const li = el("li"), h = el("h3", "", name), ul = el("ul");
      h.title = path;
      ul.append(...sessions.filter((s) => s.workspace === path).map((s) => row(s, name, true)));
      li.append(h, ul);
      return li;
    }));
  } else $("sessions").replaceChildren(...sessions.map((s) => row(s, names.get(s.workspace), false)));
  if (focused) document.querySelector(`[data-session="${CSS.escape(focused)}"]`)?.focus();

  $("search").hidden = !sessions.length && !q;
  $("grouped-row").hidden = names.size < 2;
  $("archive-title").hidden = !archived;
  $("show-archive").textContent = archived ? (q ? "Oturumlarda ara" : "Oturumlara dön") : q ? "Arşivde ara" : "Arşivi göster";
  // Aramada gizli: düğme yalnızca bulunanları değil bütün bitenleri arşivler.
  $("archive-finished").hidden = archived || !!q || !sessions.some((s) => !s.live && (s.status === "completed" || s.status === "abandoned"));
  $("empty").hidden = sessions.length > 0 && !more;
  $("empty").textContent = sessions.length ? (q ? "Çok sonuç var; aramayı daralt." : "Daha eskileri arayarak bulabilirsin.")
    : q ? "Sonuç yok." : archived ? "Arşiv boş." : "Henüz oturum yok.";
  const s = sessions.find((s) => s.id === current) || (q && lastOpened?.id === current ? lastOpened : null);
  $("archive").hidden = $("delete").hidden = !s || s.live;
  $("archive").textContent = archived ? "Arşivden çıkar" : "Arşivle";
}

$("search").oninput = () => {
  clearTimeout(typing);
  typing = setTimeout(refresh, 200);
};
$("grouped").checked = localStorage.getItem("grouped") !== "0";
$("grouped").onchange = () => {
  localStorage.setItem("grouped", $("grouped").checked ? "1" : "0");
  drawSessions();
};
