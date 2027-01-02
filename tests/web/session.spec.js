// Görevi başlatma ve izleme; oturumu iptal etme, sürdürme ve silme.
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { answer, bash, expect, test } from "./agatha.js";

const button = (page, name) => page.getByRole("button", { name, exact: true });
const session = (page, title) => page.getByRole("navigation", { name: "Oturumlar" }).getByRole("button", { name: title });
const chat = (page) => page.getByRole("region", { name: "Sohbet" });
const line = (page, text) => chat(page).getByText(text, { exact: true });

test("kopan akış geçmişi yinelemeden kaldığı yerden sürer", async ({ page, agatha }) => {
  const link = await agatha.viaProxy();
  await agatha.start("dosya yaz", bash("echo bir > a.txt"), answer("yazdım"));
  await expect(button(page, "Onayla")).toBeVisible();
  link.drop();
  await expect.poll(link.streams).toBe(0);
  await expect.poll(link.streams).toBe(1); // sayfa kendisi yeniden bağlandı
  await button(page, "Onayla").click();
  await expect(line(page, "yazdım")).toHaveCount(1);
  await expect(line(page, "dosya yaz")).toHaveCount(1);
  expect(agatha.file("a.txt")).toBe("bir\n");
});

test("meşgul klasörde yeni görev başlamaz, yazılan istek kaybolmaz", async ({ page, agatha }) => {
  await agatha.start("ilk iş", bash("echo bir > a.txt"));
  await expect(button(page, "Onayla")).toBeVisible();
  await button(page, "Yeni görev").click();
  await agatha.start("ikinci iş", answer("başlamamalıydı"));
  await expect(page.getByRole("alert")).toContainText("Bu klasörde başka bir oturum çalışıyor");
  await expect(page.getByLabel("Ne yapılsın?")).toHaveValue("ikinci iş");
  await expect(session(page, "ikinci iş")).toHaveCount(0);
});

test("oturum değişince onay kartı öbür oturuma karışmaz", async ({ page, agatha }) => {
  await agatha.start("dosya yaz", bash("echo bir > a.txt"));
  await expect(button(page, "Onayla")).toBeVisible();
  await button(page, "Yeni görev").click();
  await expect(button(page, "Onayla")).toHaveCount(0);
  await page.getByLabel("Yalnızca incele").check(); // aynı klasörde yalnızca okuyan oturum açılabilir
  await agatha.start("incele", answer("inceledim"));
  await expect(line(page, "inceledim")).toBeVisible();
  await expect(button(page, "Onayla")).toHaveCount(0);
  await session(page, "dosya yaz").click();
  agatha.model.replies = [answer("yazdım")];
  await button(page, "Onayla").click();
  await expect(line(page, "yazdım")).toBeVisible();
  await expect(line(page, "inceledim")).toHaveCount(0);
  expect(agatha.file("a.txt")).toBe("bir\n");
});

test("iptal edilen oturum komutu çalıştırmaz, sonra sürdürülebilir", async ({ page, agatha }) => {
  await agatha.start("dosya yaz", bash("echo bir > a.txt"));
  await expect(button(page, "Onayla")).toBeVisible();
  await button(page, "Oturumu iptal et").click();
  await expect(line(page, "Oturum iptal edildi.")).toBeVisible();
  await expect(button(page, "Onayla")).toHaveCount(0);
  expect(agatha.file("a.txt")).toBeNull();
  agatha.model.replies = [bash("echo iki > b.txt"), answer("sürdürdüm")];
  await button(page, "Kaldığı yerden sürdür").click();
  await button(page, "Onayla").click();
  await expect(line(page, "sürdürdüm")).toBeVisible();
  expect(JSON.stringify(agatha.model.requests.at(-1))).toContain("dosya yaz"); // model ilk isteği de görür
  expect(agatha.file("a.txt")).toBeNull();
  expect(agatha.file("b.txt")).toBe("iki\n");
});

test("silme onay ister, yalnızca açık oturumu siler", async ({ page, agatha }) => {
  writeFileSync(join(agatha.workspace, "benim.txt"), "dokunma");
  for (const name of ["birinci", "ikinci"]) {
    await button(page, "Yeni görev").click();
    await agatha.start(name, answer(name + " bitti"));
    await expect(line(page, name + " bitti")).toBeVisible();
  }
  await session(page, "birinci").click();
  await expect(line(page, "birinci bitti")).toBeVisible();
  await button(page, "Kalıcı sil").click();
  const ask = page.getByRole("alertdialog");
  await ask.getByRole("button", { name: "Vazgeç" }).click();
  await expect(ask).toHaveCount(0);
  await page.reload();
  await expect(session(page, "birinci")).toBeVisible();

  await session(page, "birinci").click();
  await button(page, "Kalıcı sil").click();
  await ask.getByRole("button", { name: "Kalıcı sil" }).click();
  await expect(session(page, "birinci")).toHaveCount(0);
  await page.reload();
  await expect(session(page, "ikinci")).toBeVisible();
  await expect(session(page, "birinci")).toHaveCount(0);
  expect(agatha.file("benim.txt")).toBe("dokunma");
});
