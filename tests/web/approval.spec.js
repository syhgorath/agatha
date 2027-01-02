// Onay kartı: kullanıcı neyi onayladıysa yalnızca o çalışmalıdır. Testler
// sayfada yazana değil, komutun projede bıraktığı dosyaya bakar.
import { answer, bash, expect, test } from "./agatha.js";

const command = (page) => page.getByRole("textbox", { name: /Çalışacak komut/ });
const button = (page, name) => page.getByRole("button", { name, exact: true });

test("onaylanan komut çalışır ve kart kapanır", async ({ page, agatha }) => {
  await agatha.start("dosya yaz", bash("echo bir > a.txt"), answer("yazdım"));
  await expect(command(page)).toHaveValue("echo bir > a.txt");
  // Yönlendirme içeren komuta oturum boyu izin verilemez; düğme hiç sunulmaz.
  await expect(button(page, "Bu oturumda hep izin ver")).toHaveCount(0);
  expect(agatha.file("a.txt")).toBeNull();
  await button(page, "Onayla").click();
  await expect(page.getByText("yazdım", { exact: true })).toBeVisible();
  await expect(button(page, "Onayla")).toHaveCount(0);
  expect(agatha.file("a.txt")).toBe("bir\n");
});

test("reddedilen komut çalışmaz, model bunu öğrenir", async ({ page, agatha }) => {
  await agatha.start("dosya yaz", bash("echo bir > a.txt"), answer("yazmadım"));
  await button(page, "Reddet").click();
  await expect(page.getByText("yazmadım", { exact: true })).toBeVisible();
  expect(agatha.file("a.txt")).toBeNull();
  expect(agatha.model.requests.at(-1).at(-1).content).toContain("PERMISSION_DENIED");
});

test("düzenlenen komutun yalnızca düzenlenmiş hali çalışır", async ({ page, agatha }) => {
  await agatha.start("dosya yaz", bash("touch a.txt"), answer("yazdım"));
  const always = button(page, "Bu oturumda hep izin ver");
  await expect(always).toBeEnabled();
  await command(page).fill("echo iki > b.txt");
  // Oturum izni modelin istediği komut içindir; düzenlenmiş hali için verilemez.
  await expect(always).toBeDisabled();
  await command(page).fill("touch a.txt");
  await expect(always).toBeEnabled();
  await command(page).fill("echo iki > b.txt");
  await button(page, "Onayla").click();
  await expect(page.getByText("yazdım", { exact: true })).toBeVisible();
  expect(agatha.file("a.txt")).toBeNull();
  expect(agatha.file("b.txt")).toBe("iki\n");
});

test("birlikte sorulan işlemler, hepsi yanıtlanmadan çalışmaz", async ({ page, agatha }) => {
  await agatha.start("iki dosya yaz", bash("echo bir > a.txt", "echo iki > b.txt"), answer("bitti"));
  await expect(command(page)).toHaveCount(2);
  let sent = 0;
  page.on("request", (r) => { if (r.url().endsWith("/approve")) sent++; });
  await button(page, "Onayla").first().click();
  await expect(button(page, "Onayla").first()).toHaveAttribute("aria-pressed", "true");
  expect(sent).toBe(0);
  expect(agatha.file("a.txt")).toBeNull();
  await button(page, "Reddet").last().click();
  await expect(page.getByText("bitti", { exact: true })).toBeVisible();
  expect(agatha.file("a.txt")).toBe("bir\n");
  expect(agatha.file("b.txt")).toBeNull();
});

test("yanıt ulaşmazsa kart yeniden sorulur", async ({ page, agatha }) => {
  await agatha.start("dosya yaz", bash("echo bir > a.txt"), answer("yazdım"));
  await page.route("**/approve", (route) => route.abort(), { times: 1 });
  await button(page, "Onayla").click();
  await expect(page.getByRole("alert")).toContainText("yanıt vermiyor");
  await expect(button(page, "Onayla")).toBeEnabled();
  expect(agatha.file("a.txt")).toBeNull();
  await button(page, "Onayla").click();
  await expect(page.getByText("yazdım", { exact: true })).toBeVisible();
  expect(agatha.file("a.txt")).toBe("bir\n");
});
