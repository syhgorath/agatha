// Arka plan işleri: "Durdur" yalnızca yanındaki işi kapatır.
import { answer, bash, expect, test } from "./agatha.js";

const alive = (pid) => { try { process.kill(Number(pid), 0); return true; } catch { return false; } };

test("yalnızca seçilen iş durur, ikinci Enter öbürünü kapatmaz", async ({ page, agatha }) => {
  let finish;
  const last = new Promise((ok) => { finish = () => ok(answer("bitti")); });
  await agatha.start("iki sunucu aç", bash(
    { command: "echo $$ > bir.pid; exec sleep 60", background: true },
    { command: "echo $$ > iki.pid; exec sleep 61", background: true }), last);
  const approve = page.getByRole("button", { name: "Onayla", exact: true });
  await expect(approve).toHaveCount(2);
  await approve.first().click();
  await approve.last().click();

  const jobs = page.getByRole("group", { name: "Arka planda çalışan komutlar" });
  const stop = jobs.getByRole("button", { name: /^Durdur: / });
  await expect(stop).toHaveCount(2);
  await expect.poll(() => agatha.file("iki.pid")).toMatch(/\d+\n/);
  const first = agatha.file("bir.pid"), second = agatha.file("iki.pid");

  await jobs.getByRole("button", { name: /^Durdur: .*bir\.pid/ }).focus();
  await page.keyboard.press("Enter");
  await expect(stop).toHaveCount(1);
  await page.keyboard.press("Enter");
  await expect(page.getByLabel("Komut çıktısı")).toContainText("arka plan 1 │ [durduruldu]");
  expect(alive(first)).toBe(false);
  await expect(stop).toBeEnabled();
  expect(alive(second)).toBe(true);

  finish(); // oturum sürüyordu; bitince kalan iş de kapanır
  await expect(page.getByText("bitti", { exact: true })).toBeVisible();
  await expect(jobs).toBeHidden();
  await expect.poll(() => alive(second)).toBe(false);
});
