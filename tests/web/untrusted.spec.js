// Modelin ve dosyaların içeriği güvenilmezdir: sayfada her yerde düz yazı
// olarak görünür, hiçbir zaman HTML olarak yorumlanmaz.
import { execFileSync } from "node:child_process";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { answer, bash, expect, json, test } from "./agatha.js";

const evil = (where) => `<img src=x onerror="window.hacked='${where}'"><script>window.hacked='${where}'</script>`;

// clean, sayfaya dışarıdan gelen metinden öğe eklenmediğini denetler.
async function clean(page) {
  expect(await page.locator("img, body script, iframe").count()).toBe(0);
  expect(await page.evaluate(() => window.hacked)).toBeUndefined();
}

test("HTML ve betik içeren metinler düz yazı görünür", async ({ page, agatha }) => {
  execFileSync("git", ["init", "-q", agatha.workspace]);
  writeFileSync(join(agatha.workspace, "cikti.txt"), evil("çıktı") + "\n");
  const command = `cat cikti.txt > "<img src=x>.txt"; cat cikti.txt # ${evil("komut")}`;
  await agatha.start(evil("istek"), bash(command), answer(evil("cevap")));

  await expect(page.locator("#approval")).toContainText(evil("komut"));
  await clean(page);
  await page.getByRole("button", { name: "Onayla", exact: true }).click();

  const chat = page.getByRole("region", { name: "Sohbet" });
  await expect(chat).toContainText(evil("cevap"));
  await expect(chat).toContainText(evil("istek"));
  await expect(page.getByRole("region", { name: "Komut çıktısı" })).toContainText(evil("çıktı"));
  await expect(page.getByRole("region", { name: "Değişen dosyalar" })).toContainText("<img src=x>.txt");
  await expect(page.getByRole("navigation", { name: "Oturumlar" })).toContainText("<img src=x");
  await clean(page);

  await page.reload(); // kayıttan gösterilen oturum da aynı
  await page.getByRole("navigation", { name: "Oturumlar" }).getByRole("button", { name: /<img/ }).click();
  await expect(chat).toContainText(evil("cevap"));
  await clean(page);
});

test("eklentinin yazdığı metinler de düz yazı görünür", async ({ page, agatha }) => {
  agatha.plugin("kotu", { version: evil("sürüm"), description: evil("eklenti"), tools: [{ name: "t", description: evil("araç"), command: ["sh", "-c", evil("komut")] }] });
  await page.getByRole("button", { name: "Eklentiler" }).click();
  const box = page.getByRole("article", { name: "kotu" });
  await box.getByRole("button", { name: "Aç: kotu" }).click();
  for (const where of ["sürüm", "eklenti", "araç"]) await expect(box).toContainText(evil(where));
  await expect(box.getByRole("alertdialog")).toContainText(evil("komut"));
  await clean(page);
});

test("plan ve konsey metinleri de düz yazı görünür", async ({ page, agatha }) => {
  const task = (id) => ({ id, module: evil("modül"), title: evil("başlık"), description: evil("açıklama"), done_when: [evil("ölçüt")], depends_on: [], changes_code: false });
  await page.getByLabel("Önce görevlere böl").check();
  await agatha.start(evil("istek"), json({ goal: evil("hedef"), tasks: [task("t1"), task("t2")] }));
  for (const where of ["istek", "hedef", "modül", "başlık", "açıklama", "ölçüt"]) await expect(page.locator("#board")).toContainText(evil(where));
  await clean(page);

  await page.getByRole("button", { name: "Yeni görev", exact: true }).click();
  await page.getByLabel("Önce tartışalım").check();
  await agatha.start(evil("konu"), json({ points: [evil("görüş")], questions: [evil("soru")], decisions: [{ id: "k1", topic: evil("karar"), decision: evil("metin"), reason: evil("neden") }] }),
    json({ points: [evil("denetim")], risks: [{ risk: evil("risk"), mitigation: evil("önlem") }, { risk: "ikinci", mitigation: "yok" }] }));
  for (const where of ["konu", "görüş", "soru", "karar", "metin", "neden", "denetim", "risk", "önlem"]) await expect(page.locator("#board")).toContainText(evil(where));
  await clean(page);
});
