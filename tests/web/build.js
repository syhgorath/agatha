import { execFileSync } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

// Testler, depodaki kodun o anki halinden derlenen gerçek agentd ile koşar.
// AGENTD_BUILD_FLAGS: derlemeye eklenecek bayraklar (ör. -overlay=dosya.json).
export default function build() {
  const dir = mkdtempSync(join(tmpdir(), "agentd-web-"));
  process.env.AGENTD_BIN = join(dir, "agentd");
  const extra = (process.env.AGENTD_BUILD_FLAGS || "").split(" ").filter(Boolean);
  execFileSync("go", ["build", ...extra, "-o", process.env.AGENTD_BIN, "./cmd/agentd"], {
    cwd: join(import.meta.dirname, "..", ".."),
    stdio: "inherit",
  });
  return () => rmSync(dir, { recursive: true, force: true });
}
