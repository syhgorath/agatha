import { spawn } from "node:child_process";
import { once } from "node:events";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer, request } from "node:http";
import { join } from "node:path";
import { test as base, expect } from "@playwright/test";

export { expect };

// bash, modelin tek adımda istediği kabuk komutlarıdır: metin ya da aracın argümanları.
export const bash = (...commands) => ({
  role: "assistant",
  content: "",
  tool_calls: commands.map((command, i) => ({
    id: "c" + i, type: "function", function: { name: "bash_exec", arguments: JSON.stringify(typeof command === "string" ? { command } : command) },
  })),
});
export const answer = (content) => ({ role: "assistant", content });
// call, modelin istediği tek bir araç çağrısıdır.
export const call = (name, args) => ({
  role: "assistant", content: "", tool_calls: [{ id: "c0", type: "function", function: { name, arguments: JSON.stringify(args) } }],
});
// json, plan ve konsey turlarında modelin yazdığı yapılandırılmış cevaptır.
export const json = (value) => answer(JSON.stringify(value));

// fakeModel, sıradaki hazır cevabı (ya da sözü: gerçekleşince) verir ve kendisine gönderilen konuşmaları saklar.
async function fakeModel() {
  const model = { replies: [], requests: [] };
  const server = createServer(async (req, res) => {
    let body = "";
    for await (const chunk of req) body += chunk;
    if (req.method !== "POST" || !req.url.endsWith("/chat/completions")) return res.writeHead(404).end();
    model.requests.push(JSON.parse(body).messages);
    const message = await (model.replies.shift() || answer("HAZIR CEVAP KALMADI"));
    res.setHeader("Content-Type", "application/json");
    res.end(JSON.stringify({ choices: [{ message }] }));
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  model.url = `http://127.0.0.1:${server.address().port}/v1`;
  model.close = () => { server.closeAllConnections(); server.close(); };
  return model;
}

// proxy, tarayıcı ile agentd arasına girer; drop() açık akışları sonuç gelmeden
// kapatır. Yeni istekler geçmeye devam eder.
async function proxy(target) {
  const open = new Set();
  const server = createServer((req, res) => {
    const up = request(new URL(req.url, target), { method: req.method, headers: { ...req.headers, host: target.host } }, (r) => {
      res.writeHead(r.statusCode, r.headers);
      r.pipe(res);
      if (r.headers["content-type"] === "application/x-ndjson") {
        open.add(res);
        res.on("close", () => { open.delete(res); up.destroy(); });
      }
    });
    up.on("error", () => res.destroy());
    req.pipe(up);
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  return {
    url: `http://127.0.0.1:${server.address().port}/${target.hash}`,
    streams: () => open.size,
    drop: () => { for (const res of open) res.end(); },
    close: () => { server.closeAllConnections(); server.close(); },
  };
}

// agatha, geçici bir ev dizini ve boş bir portla gerçek agentd'yi başlatır,
// kokpiti açar. Her testin kendi kopyası vardır.
export const test = base.extend({
  agatha: async ({ page }, use) => {
    const dir = mkdtempSync("/tmp/agw-"); // Unix soket yolu kısa olmalı
    const workspace = join(dir, "proje");
    mkdirSync(workspace);
    const model = await fakeModel(), proxies = [];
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
        model, workspace,
        // viaProxy, kokpiti kesilebilen bir bağlantı üzerinden yeniden açar.
        viaProxy: async () => {
          const p = await proxy(new URL(url));
          proxies.push(p);
          await page.goto(p.url);
          return p;
        },
        file: (name) => existsSync(join(workspace, name)) ? readFileSync(join(workspace, name), "utf8") : null,
        // plugin, eklentiler klasörüne elle konmuş bir eklenti yazar; script sh ile çalışır.
        plugin: (name, manifest, script = "") => {
          const at = join(dir, ".agentd", "plugins", name);
          mkdirSync(at, { recursive: true, mode: 0o700 });
          writeFileSync(join(at, "plugin.json"), typeof manifest === "string" ? manifest : JSON.stringify({ name, ...manifest }), { mode: 0o600 });
          writeFileSync(join(at, "arac.sh"), script, { mode: 0o600 });
        },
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
      for (const p of proxies) p.close();
      model.close();
      rmSync(dir, { recursive: true, force: true });
    }
  },
});
