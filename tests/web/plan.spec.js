// Plan ekranı: hiçbir görev onaysız çalışmaz, değişen görev yeniden onay ister.
import { execFileSync } from "node:child_process";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { answer, call, expect, json, test } from "./agatha.js";

const button = (scope, name) => scope.getByRole("button", { name, exact: true });
const task = (page, id) => page.getByRole("article").filter({ has: page.getByRole("heading", { name: new RegExp("^" + id + " ") }) });
const status = (page, id, text) => expect(task(page, id).getByText(text, { exact: true })).toBeVisible();

// newPlan, a.txt ve b.txt dosyalarını düzelten iki görevlik bir plan yazdırır.
async function newPlan(page, agatha, { depends = [] } = {}) {
  execFileSync("git", ["init", "-q", agatha.workspace]);
  for (const name of ["a", "b"]) writeFileSync(join(agatha.workspace, name + ".txt"), "eski\n");
  await page.getByLabel("Önce görevlere böl").check();
  await agatha.start("dosyaları düzelt", json({ goal: "iki dosyayı düzelt", tasks: [
    { id: "t1", module: "m", title: "a düzelt", description: "a.txt dosyasını düzelt", depends_on: [], changes_code: true },
    { id: "t2", module: "m", title: "b düzelt", description: "b.txt dosyasını düzelt", depends_on: depends, changes_code: true },
  ] }));
  await status(page, "t2", "onayını bekliyor");
}

// fix, bir görevin ajanının dosyayı okuyup düzelten adımlarıdır.
const fix = (path) => [call("read_file", { path }), call("edit_file", { path, old_text: "eski", new_text: "yeni" }), answer("- düzeltildi")];

test("yalnızca onaylanan görev çalışır, değişiklik ayrıca onaylanır", async ({ page, agatha }) => {
  await newPlan(page, agatha);
  await status(page, "t1", "onayını bekliyor");
  await expect(button(page, "Onaylı görevleri çalıştır")).toHaveCount(0);
  const calls = agatha.model.requests.length;
  await button(task(page, "t1"), "Onayla").click();
  await status(page, "t1", "sırada");
  await status(page, "t2", "onayını bekliyor");
  expect(agatha.model.requests.length).toBe(calls); // onay tek başına bir şey çalıştırmaz

  agatha.model.replies = fix("a.txt");
  await button(page, "Onaylı görevleri çalıştır").click();
  const card = page.locator("#approval");
  await expect(card).toContainText("+yeni");
  expect(agatha.file("a.txt")).toBe("eski\n"); // ajan ayrı bir kopyada çalıştı
  await status(page, "t1", "çalışıyor");
  await expect(button(task(page, "t2"), "Onayla")).toHaveCount(0); // çalışan plan değiştirilemez
  await button(card, "Onayla").click();

  await expect(page.getByText("1/2 görev bitti.", { exact: true })).toBeVisible();
  await status(page, "t1", "bitti");
  await status(page, "t2", "onayını bekliyor");
  await expect(page.getByRole("region", { name: "Değişen dosyalar" })).toContainText("a.txt");
  expect(agatha.file("a.txt")).toBe("yeni\n");
  expect(agatha.file("b.txt")).toBe("eski\n");
});

test("reddedilen değişiklik dosyaya yazılmaz, görev yeniden çalıştırılabilir", async ({ page, agatha }) => {
  await newPlan(page, agatha);
  await button(task(page, "t1"), "Onayla").click();
  agatha.model.replies = fix("a.txt");
  await button(page, "Onaylı görevleri çalıştır").click();
  const card = page.locator("#approval");
  await button(card, "Reddet").click();
  await expect(page.getByText("0/2 görev bitti.", { exact: true })).toBeVisible();
  await status(page, "t1", "başarısız");
  expect(agatha.file("a.txt")).toBe("eski\n");

  agatha.model.replies = fix("a.txt");
  await button(page, "Onaylı görevleri çalıştır").click();
  await button(card, "Onayla").click();
  await expect(page.getByText("1/2 görev bitti.", { exact: true })).toBeVisible();
  expect(agatha.file("a.txt")).toBe("yeni\n");
});

test("değişen görev ve ona bağlı olan yeniden onay ister", async ({ page, agatha }) => {
  await newPlan(page, agatha, { depends: ["t1"] });
  await button(page, "Hepsini onayla").click();
  await status(page, "t1", "sırada");
  await status(page, "t2", "t1 bitmesini bekliyor");

  const t1 = task(page, "t1"), text = t1.getByLabel("t1 görevinin açıklaması");
  await button(t1, "Değiştir").click();
  await text.fill("vazgeçilen metin");
  await button(t1, "Vazgeç").click();
  await expect(t1.getByText("a.txt dosyasını düzelt", { exact: true })).toBeVisible();
  await status(page, "t1", "sırada");

  await button(t1, "Değiştir").click();
  await expect(text).toHaveValue("a.txt dosyasını düzelt");
  await text.fill("a.txt dosyasını baştan yaz");
  await button(t1, "Değiştir").click();
  await expect(t1.getByText("a.txt dosyasını baştan yaz", { exact: true })).toBeVisible();
  await status(page, "t1", "onayını bekliyor");
  await status(page, "t2", "yeniden onay istiyor");
  await expect(button(page, "Onaylı görevleri çalıştır")).toHaveCount(0);
});

test("başka görevle uğraşırken yazılan metin kaybolmaz, çıkarılan görev gider", async ({ page, agatha }) => {
  await newPlan(page, agatha);
  const text = task(page, "t1").getByLabel("t1 görevinin açıklaması");
  await button(task(page, "t1"), "Değiştir").click();
  await text.fill("yarım kalan cümle");
  await button(task(page, "t2"), "Çıkar").click();
  await expect(task(page, "t2")).toHaveCount(0);
  await expect(text).toHaveValue("yarım kalan cümle");

  await page.reload(); // plan kayıttan açılır; gönderilmeyen metin plana yazılmamıştır
  await page.getByLabel("Proje klasörü").fill(agatha.workspace);
  await page.getByLabel("Proje klasörü").press("Tab");
  await page.getByRole("button", { name: /^dosyaları düzelt.*0\/1 görev bitti/ }).click();
  await expect(task(page, "t1").getByText("a.txt dosyasını düzelt", { exact: true })).toBeVisible();
  await expect(task(page, "t2")).toHaveCount(0);
});

test("görev sohbetindeki öneri ancak kullanıcı isterse uygulanır", async ({ page, agatha }) => {
  await newPlan(page, agatha);
  const t1 = task(page, "t1");
  const talk = async (text) => {
    await button(t1, "Konuş").click();
    await t1.getByLabel("Yalnızca bu görev üzerine yaz").fill(text);
    await button(t1, "Konuş").click();
  };
  agatha.model.replies = [json({ reply: "Boş metni reddetmeli.", new_description: "a.txt düzelt, boş metni reddet" })];
  await talk("Ne eksik?");
  await expect(t1.getByText("Boş metni reddetmeli.", { exact: true })).toBeVisible();
  expect(JSON.stringify(agatha.model.requests.at(-1))).toContain("Ne eksik?");
  await expect(t1.getByText("a.txt dosyasını düzelt", { exact: true })).toBeVisible();
  await button(t1, "Görevi böyle değiştir").click();
  await expect(t1.getByText("Önerdiği görev metni uygulandı.")).toBeVisible();
  await expect(t1.getByText("a.txt dosyasını düzelt", { exact: true })).toHaveCount(0);

  // Cevap alınamazsa yazılan, aynı görevin kutusuna geri gelir.
  let release;
  agatha.model.replies = [new Promise((ok) => { release = ok; })];
  await talk("Peki ya sonra?");
  await expect(t1.getByText("Cevap yazılıyor…")).toBeVisible();
  await button(page, "Oturumu iptal et").click();
  await expect(page.getByText("Oturum iptal edildi.", { exact: true })).toBeVisible();
  await expect(t1.getByLabel("Yalnızca bu görev üzerine yaz")).toHaveValue("Peki ya sonra?");
  release(answer("geç kaldı"));
});
