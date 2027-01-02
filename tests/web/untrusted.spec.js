// Modelin ve dosyaların içeriği güvenilmezdir: sayfada her yerde düz yazı
// olarak görünür, hiçbir zaman HTML olarak yorumlanmaz.
import { execFileSync } from "node:child_process";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { answer, bash, expect, test } from "./agatha.js";

const evil = (where) => `<img src=x onerror="window.hacked='${where}'"><script>window.hacked='${where}'</script>`;

test("HTML ve betik içeren metinler düz yazı görünür", async ({ page, agatha }) => {
  execFileSync("git", ["init", "-q", agatha.workspace]);
  writeFileSync(join(agatha.workspace, "cikti.txt"), evil("çıktı") + "\n");
  const command = `cat cikti.txt > "<img src=x>.txt"; cat cikti.txt # ${evil("komut")}`;
  await agatha.start(evil("istek"), bash(command), answer(evil("cevap")));

  // clean, sayfaya dışarıdan gelen metinden öğe eklenmediğini denetler.
  const clean = async () => {
    expect(await page.locator("img, body script, iframe").count()).toBe(0);
    expect(await page.evaluate(() => window.hacked)).toBeUndefined();
  };
  await expect(page.locator("#approval")).toContainText(evil("komut"));
  await clean();
  await page.getByRole("button", { name: "Onayla", exact: true }).click();

  const chat = page.getByRole("region", { name: "Sohbet" });
  await expect(chat).toContainText(evil("cevap"));
  await expect(chat).toContainText(evil("istek"));
  await expect(page.getByRole("region", { name: "Komut çıktısı" })).toContainText(evil("çıktı"));
  await expect(page.getByRole("region", { name: "Değişen dosyalar" })).toContainText("<img src=x>.txt");
  await expect(page.getByRole("navigation", { name: "Oturumlar" })).toContainText("<img src=x");
  await clean();

  await page.reload(); // kayıttan gösterilen oturum da aynı
  await page.getByRole("navigation", { name: "Oturumlar" }).getByRole("button", { name: /<img/ }).click();
  await expect(chat).toContainText(evil("cevap"));
  await clean();
});
