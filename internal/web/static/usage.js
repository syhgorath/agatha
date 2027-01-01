"use strict";
// Oturumun modeli ve harcadığı token. app.js'in yardımcılarını kullanır;
// burada da bütün metinler textContent ile yazılır.

const WARN_AT = 0.8; // bütçenin bu kadarı dolunca uyarılır
const number = (n) => n.toLocaleString("tr-TR");

let used = null; // {models, spent, budget, subs}

function clearUsage() {
  used = null;
  $("usage").replaceChildren();
  $("usage").hidden = true;
}

// countTokens, TokensUsed olayını işler. Alt ajanın harcaması bitene kadar
// kendi olaylarından eklenir; bitince ana oturumun sayısına geçer.
function countTokens(ev) {
  const p = ev.payload;
  used ??= { models: [], spent: 0, budget: 0, subs: new Map() };
  if (ev.trace_id !== ev.session_id) used.subs.set(ev.session_id, p.spent);
  else {
    used.spent = p.spent;
    used.budget = p.budget || 0;
    used.subs.delete(p.absorbed);
    if (!p.absorbed) used.models = [p.model, ...used.models.filter((m) => m !== p.model)]; // en son kullanılan başta
  }
  let spent = used.spent;
  for (const n of used.subs.values()) spent += n;
  // Konseyin her konuşmacısının ayrı bütçesi vardır; tek bir sınır gösterilemez.
  showUsage(used.models, spent, running.op?.startsWith("council_") ? 0 : used.budget);
}

function showUsage(models, spent, budget) {
  const box = $("usage"), full = budget && spent >= budget * WARN_AT;
  box.replaceChildren(el("span", "model", models[0] || ""));
  box.title = models.length > 1 ? "Kullanılan modeller: " + models.join(", ") : "";
  if (budget) {
    const bar = el("progress", full ? "full" : "");
    bar.max = budget;
    bar.value = Math.min(spent, budget);
    bar.setAttribute("aria-label", "Harcanan token bütçesi");
    box.append(bar);
  }
  if (spent || budget) box.append(el("span", full ? "full" : "", number(spent) + (budget ? " / " + number(budget) : "") + " token"));
  box.hidden = false;
}

// showStoredUsage, eski oturumun kayıtlı toplamını gösterir.
function showStoredUsage(usage, model) {
  const list = usage || [];
  showUsage(list.length ? list.map((u) => u.model) : [model], list.reduce((n, u) => n + u.tokens, 0), 0);
}
