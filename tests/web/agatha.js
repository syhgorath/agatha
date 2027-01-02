import { spawn } from "node:child_process";
import { once } from "node:events";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createServer } from "node:http";
import { join } from "node:path";
import { test as base, expect } from "@playwright/test";

export { expect };

// bash, modelin tek adımda istediği kabuk komutlarıdır.
export const bash = (...commands) => ({
  role: "assistant",
  content: "",
  tool_calls: commands.map((command, i) => ({
    id: "c" + i, type: "function", function: { name: "bash_exec", arguments: JSON.stringify({ command }) },
  })),
});
export const answer = (content) => ({ role: "assistant", content });

// fakeModel, sıradaki hazır cevabı verir ve kendisine gönderilen konuşmaları saklar.
async function fakeModel() {
  const model = { replies: [], requests: [] };
  const server = createServer(async (req, res) => {
    let body = "";
    for await (const chunk of req) body += chunk;
    if (req.method !== "POST" || !req.url.endsWith("/chat/completions")) return res.writeHead(404).end();
    model.requests.push(JSON.parse(body).messages);
    const message = model.replies.shift() || answer("HAZIR CEVAP KALMADI");
    res.setHeader("Content-Type", "application/json");
    res.end(JSON.stringify({ choices: [{ message }] }));
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  model.url = `http://127.0.0.1:${server.address().port}/v1`;
  model.close = () => { server.closeAllConnections(); server.close(); };
  return model;
}

// agatha, geçici bir ev dizini ve boş bir portla gerçek agentd'yi başlatır,
// kokpiti açar. Her testin kendi kopyası vardır.
export const test = base.extend({
  agatha: async ({ page }, use) => {
    const dir = mkdtempSync("/tmp/agw-"); // Unix soket yolu kısa olmalı
    const workspace = join(dir, "proje");
    mkdirSync(workspace);
    const model = await fakeModel();
    const daemon = spawn(process.env.AGENTD_BIN, ["serve", "--web", "--web-addr", "127.0.0.1:0",
      "--socket", join(dir, "s"), "--ollama-url", model.url, "--model", "sahte"],
      { env: { PATH: process.env.PATH, HOME: dir }, stdio: ["ignore", "ignore", "pipe"] });
    const exited = once(daemon, "exit");
    try {
      let log = "";
      const url = await new Promise((ok, fail) => {
        daemon.stderr.on("data", (b) => {
          log += b;
          const m = /web kokpiti: (http:\S+)\n/.exec(log);
          if (m) ok(m[1]);
        });
        exited.then(() => fail(new Error("agentd açılmadı:\n" + log)));
      });
      await page.goto(url);
      await use({
        model,
        file: (name) => existsSync(join(workspace, name)) ? readFileSync(join(workspace, name), "utf8") : null,
        // start, modelin sırayla vereceği cevaplarla yeni bir görev başlatır.
        start: async (prompt, ...replies) => {
          model.replies = replies;
          await page.getByLabel("Proje klasörü").fill(workspace);
          await page.getByLabel("Ne yapılsın?").fill(prompt);
          await page.getByRole("button", { name: "Başlat", exact: true }).click();
        },
      });
    } finally {
      daemon.kill();
      await exited;
      model.close();
      rmSync(dir, { recursive: true, force: true });
    }
  },
});
