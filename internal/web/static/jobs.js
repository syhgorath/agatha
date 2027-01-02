"use strict";
// Oturumun arka planda çalışan komutları. app.js'in yardımcılarını kullanır;
// burada da bütün metinler textContent ile yazılır.

let jobs = []; // {id, command}
let stopping = new Set(); // durdurulması istenen işler

function clearJobs() {
  jobs = [];
  stopping = new Set();
  drawJobs();
}

// jobsChanged, JobsChanged olayıdır; liste her seferinde bütün olarak gelir.
function jobsChanged(running) {
  jobs = running;
  drawJobs();
}

function drawJobs() {
  const box = $("jobs"), focused = box.contains(document.activeElement) && document.activeElement.dataset.job;
  const rows = jobs.map((j) => {
    const row = el("div", "job"), b = el("button", "quiet", stopping.has(j.id) ? "Durduruluyor" : "Durdur");
    b.dataset.job = j.id;
    b.disabled = stopping.has(j.id);
    b.setAttribute("aria-label", b.textContent + ": " + j.command);
    b.onclick = () => stopJob(j.id);
    row.append(el("code", "", j.command), b);
    return row;
  });
  box.replaceChildren(el("h2", "", "Arka planda çalışıyor"), ...rows);
  box.hidden = !jobs.length;
  // Odak aynı işte kalır, o iş durduysa çıktıya geçer; öbür işin düğmesine
  // geçseydi ikinci bir Enter yanlış işi durdururdu.
  if (focused) (box.querySelector(`button:enabled[data-job="${focused}"]`) || $("terminal")).focus();
}

async function stopJob(id) {
  const session = current, mine = stopping;
  mine.add(id);
  drawJobs();
  try {
    await api("POST", "sessions/" + session + "/jobs/" + id + "/stop");
  } catch (e) {
    mine.delete(id);
    if (mine !== stopping) return; // bu arada başka bir oturum açıldı
    drawJobs();
    if (e.code !== "ERR_NOT_FOUND") notice(e.message); // bulunamadı: iş ya da oturum zaten bitti
  }
}
