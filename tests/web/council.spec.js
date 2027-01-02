// Konsey ekranı: kararı kullanıcı verir, plan ancak bütün öneriler sonuçlanınca yazılır.
import { answer, expect, json, test } from "./agatha.js";

const button = (scope, name) => scope.getByRole("button", { name, exact: true });
const decision = (page, id) => page.getByRole("article").filter({ has: page.getByRole("heading", { name: new RegExp("^" + id + " ") }) });
const status = (page, id, text) => expect(decision(page, id).getByText(text, { exact: true })).toBeVisible();

const review = json({ points: ["k1 iyi"], risks: [{ risk: "Disk dolar", mitigation: "sınır koy" }, { risk: "Kilitlenme olur", mitigation: "WAL aç" }] });

// newCouncil, üç karar öneren bir tur konuşturur.
async function newCouncil(page, agatha) {
  await page.getByLabel("Önce tartışalım").check();
  await agatha.start("notları sakla", json({ points: ["Tek kullanıcı var"], decisions: [
    { id: "k1", topic: "Depo", decision: "SQLite kullan", reason: "tek dosya" },
    { id: "k2", topic: "Dil", decision: "Go kullan", reason: "hazır" },
    { id: "k3", topic: "Arayüz", decision: "Web sayfası yaz", reason: "kolay" },
  ] }), review);
  await expect(page.getByRole("heading", { name: "Tur 1/6" })).toBeVisible();
}

test("plan ancak bütün kararlar verilince, onaylı kararlardan yazılır", async ({ page, agatha }) => {
  await newCouncil(page, agatha);
  await expect(page.getByText("Disk dolar Önlem: sınır koy")).toBeVisible();
  const lock = button(page, "Planı kilitle");
  await expect(lock).toBeDisabled();

  await button(decision(page, "k1"), "Onayla").click();
  await status(page, "k1", "karar");
  await status(page, "k2", "öneri");
  const k2 = decision(page, "k2"), k3 = decision(page, "k3");
  await button(k2, "Değiştirip onayla").click();
  await k2.getByLabel("k2 için senin kararın").fill("Rust kullan");
  await button(k2, "Değiştirip onayla").click();
  await status(page, "k2", "karar");
  await expect(k2.getByText("Rust kullan", { exact: true })).toBeVisible();
  await expect(lock).toBeDisabled(); // k3 hâlâ açık
  await button(k3, "Reddet").click();
  await k3.getByLabel("Nedeni").fill("gerek yok");
  await button(k3, "Reddet").click();
  await status(page, "k3", "reddedildi");
  await expect(k3.getByText("Not: gerek yok")).toBeVisible();

  agatha.model.replies = [json({ goal: "notları sakla", tasks: [
    { id: "t1", module: "m", title: "depo", description: "k1 ve k2 kararına göre yaz", depends_on: [], changes_code: true }] })];
  await expect(lock).toBeEnabled();
  await lock.click();
  await expect(page.getByRole("heading", { name: "Plan: notları sakla" })).toBeVisible();
  await expect(page.getByText("onayını bekliyor", { exact: true })).toBeVisible(); // hiçbir görev çalışmadı
  const sent = JSON.stringify(agatha.model.requests.at(-1));
  expect(sent).toContain("SQLite kullan");
  expect(sent).toContain("Rust kullan");
  expect(sent).not.toContain("Go kullan");
  expect(sent).not.toContain("Web sayfası yaz");

  // Kilitli konsey değiştirilemez, planına götürür.
  await button(page, "Yeni görev").click();
  await page.getByRole("button", { name: /kilitli, planı yazıldı/ }).click();
  await status(page, "k1", "karar");
  for (const name of ["Onayla", "Reddet", "Değiştirip onayla", "Planı kilitle", "Yeni tur başlat"]) await expect(button(page, name)).toHaveCount(0);
  await button(page, "Planı aç").click();
  await expect(page.getByRole("heading", { name: "Plan: notları sakla" })).toBeVisible();
});

test("yeni tur kullanıcının sözünü ve kararını taşır", async ({ page, agatha }) => {
  await newCouncil(page, agatha);
  await button(decision(page, "k1"), "Onayla").click();
  await status(page, "k1", "karar");
  agatha.model.replies = [json({ points: ["Yedek de gerekir"], decisions: [{ id: "k2", topic: "Dil", decision: "Python kullan", reason: "kısa" }] }), review];
  await page.getByLabel("Konseye yaz").fill("Ne eksik?");
  await button(page, "Yeni tur başlat").click();
  await expect(page.getByRole("heading", { name: "Tur 2/6" })).toBeVisible();
  await expect(page.getByRole("article").filter({ hasText: "Tur 2/6" })).toContainText("Ne eksik?");
  await expect(page.getByLabel("Konseye yaz")).toHaveValue(""); // gönderilen metin kutuda kalmaz
  await status(page, "k1", "karar");
  await expect(decision(page, "k2").getByText("Python kullan", { exact: true })).toBeVisible();
  const sent = JSON.stringify(agatha.model.requests.at(-2));
  expect(sent).toContain("Ne eksik?");
  expect(sent).toContain("k1 [DECIDED]");
});

test("yarıda kalan tur kaydedilmez, yazılan metin kaybolmaz", async ({ page, agatha }) => {
  await newCouncil(page, agatha);
  let release;
  agatha.model.replies = [new Promise((ok) => { release = ok; })];
  await page.getByLabel("Konseye yaz").fill("Ne eksik?");
  await button(page, "Yeni tur başlat").click();
  await expect(page.getByText("Konsey konuşuyor")).toBeVisible();
  await expect(button(decision(page, "k1"), "Onayla")).toHaveCount(0); // konuşurken karar değişmez
  await button(page, "Oturumu iptal et").click();
  await expect(page.getByText("Oturum iptal edildi.", { exact: true })).toBeVisible();
  await expect(page.getByLabel("Konseye yaz")).toHaveValue("Ne eksik?");
  await expect(page.getByRole("heading", { name: "Tur 2/6" })).toHaveCount(0);
  await expect(button(decision(page, "k1"), "Onayla")).toBeVisible();
  release(answer("geç kaldı"));
});
