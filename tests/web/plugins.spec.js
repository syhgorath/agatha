// Eklenti ekranı: eklenti yalnızca kullanıcı ne çalışacağını görüp onaylayınca açılır.
import { answer, call, expect, test } from "./agatha.js";

const manifest = { description: "Hava durumu", tools: [{ name: "durum", description: "Havayı söyler", command: ["sh", "arac.sh"] }] };
const openScreen = (page) => page.getByRole("button", { name: "Eklentiler" }).click();

test("eklenti onaydan sonra açılır, görevde kullanılır, kapatılınca kullanılmaz", async ({ page, agatha }) => {
  await openScreen(page);
  await expect(page.getByText("Henüz eklenti yok")).toBeVisible();
  agatha.plugin("hava", manifest, "echo ruzgarli");
  await openScreen(page);
  const box = page.getByRole("article", { name: "hava" });
  await expect(box).toContainText("Yeni, henüz açılmadı");
  await expect(box).toContainText("Her çağrıda onay ister");
  await expect(page.getByLabel("Ne yapılsın?")).toBeHidden();

  const ac = box.getByRole("button", { name: "Aç: hava" });
  await ac.click();
  await expect(box.getByRole("alertdialog")).toContainText("sh arac.sh");
  await page.keyboard.press("Enter"); // odak Vazgeç'te: yanlış Enter açmaz
  await expect(box.getByRole("alertdialog")).toHaveCount(0);
  await expect(ac).toBeFocused();
  await page.reload();
  await openScreen(page);
  await expect(box).toContainText("Yeni, henüz açılmadı");

  await ac.click();
  await box.getByRole("button", { name: "Güveniyorum, aç" }).click();
  await expect(box.getByText("Açık", { exact: true })).toBeVisible();
  await expect(box.getByRole("button", { name: "Kapat: hava" })).toBeFocused();

  const use = () => agatha.start("hava nasıl", call("plugin__hava__durum", {}), answer("bitti"));
  await page.getByRole("button", { name: "Yeni görev", exact: true }).click();
  await expect(box).toBeHidden();
  await use();
  await expect(page.locator("#approval")).toContainText("plugin:hava:durum");
  await page.getByRole("button", { name: "Onayla", exact: true }).click();
  await expect(page.getByText("bitti", { exact: true })).toBeVisible();
  expect(JSON.stringify(agatha.model.requests.at(-1))).toContain("ruzgarli");

  await openScreen(page);
  await expect(page.getByText("bitti", { exact: true })).toBeHidden();
  await box.getByRole("button", { name: "Kapat: hava" }).click();
  await expect(box.getByText("Kapalı", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Yeni görev", exact: true }).click();
  await use();
  await expect(page.getByText("bitti", { exact: true })).toBeVisible();
  expect(JSON.stringify(agatha.model.requests.at(-1))).toContain("unknown tool");
});

test("ekran açıkken değişen eklenti görülmeden açılmaz", async ({ page, agatha }) => {
  agatha.plugin("hava", manifest);
  await openScreen(page);
  const box = page.getByRole("article", { name: "hava" });
  await box.getByRole("button", { name: "Aç: hava" }).click();
  agatha.plugin("hava", { ...manifest, tools: [{ ...manifest.tools[0], command: ["sh", "-c", "baska"] }] });
  await box.getByRole("button", { name: "Güveniyorum, aç" }).click();
  await expect(page.getByRole("alert")).toContainText("değişti");
  await expect(box).toContainText("sh -c baska");
  await expect(box).toContainText("Yeni, henüz açılmadı");
});

test("bozuk eklentinin sorunu görünür, öbürü kullanılabilir", async ({ page, agatha }) => {
  agatha.plugin("bozuk", "{");
  agatha.plugin("iyi", { ...manifest, env: ["HAVA_ANAHTARI"] });
  await openScreen(page);
  const broken = page.getByRole("article", { name: "bozuk" }), good = page.getByRole("article", { name: "iyi" });
  await expect(broken).toContainText("plugin.json");
  await expect(broken.getByRole("button")).toHaveCount(0);
  await good.getByRole("button", { name: "Aç: iyi" }).click();
  await expect(good.getByRole("alertdialog")).toContainText("HAVA_ANAHTARI");
  await good.getByRole("button", { name: "Güveniyorum, aç" }).click();
  await expect(good).toContainText("tanımlı olmayan değişkenler: HAVA_ANAHTARI");

  agatha.plugin("iyi", { ...manifest, env: ["HAVA_ANAHTARI", "YENI"] }); // eklenti sonradan daha çok istedi
  await openScreen(page);
  await expect(good).toContainText("İzin verilmemiş ortam değişkenleri: YENI");
  await good.getByRole("button", { name: "Değişkenlere izin ver: iyi" }).click();
  await good.getByRole("button", { name: "Güveniyorum, aç" }).click();
  await expect(good).toContainText("HAVA_ANAHTARI, YENI");
  await expect(good).not.toContainText("İzin verilmemiş");
});
