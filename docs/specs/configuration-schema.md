# Yapılandırma Şeması (`policy.default.yaml`), Ortam Değişkenleri ve CLI Bayrakları

Bu doküman, **Agatha (`agentd`)** platformunun Faz 1–6 tam kapsamı boyunca kullandığı merkezi yapılandırma şemasını, öncelik hiyerarşisini, hot-reload sınırlarını ve doğrulama kurallarını tanımlar.

---

## 1. Yapılandırma Öncelik Hiyerarşisi (Config Precedence)

Yukarıdan aşağıya doğru öncelik artar; alt katman üst katmanı yalnızca belirttiği alanlarda ezer (deep merge):

1. **Varsayılan Politika:** `configs/policy.default.yaml` (ikili dosyaya `embed.FS` ile gömülü baz şema)
2. **Kullanıcı Yapılandırması:** `~/.agentd/user.yaml` (makine bazlı kalıcı tercihler)
3. **Proje Yapılandırması (Opsiyonel):** `<workspace>/.agent/policy.yaml` (yalnızca güvenlik kurallarını *daraltabilir*, `denylist` veya `jail` gevşetemez)
4. **Ortam Değişkenleri:** `AGENTD_*` (CI/CD ve kabuk oturumu geçersiz kılmaları)
5. **CLI Bayrakları:** `--flag` (tek seferlik çalıştırma geçersiz kılmaları)

### Hot-Reload Sınırları

| Bölüm | Hot-Reload | Not |
| --- | --- | --- |
| `security` (allowlist / ask / denylist / redaction) | **Evet** | Dosya değişiminde atomik doğrulama sonrası canlı uygulanır; geçersiz YAML reddedilir ve eski politika korunur. |
| `router` (eşikler, model katmanları, fallback zinciri) | **Evet** | Aktif LLM çağrısı etkilenmez; bir sonraki turda yeni rota geçerli olur. |
| `daemon`, `store`, `concurrency`, `pty`, `web` | **Hayır** | Daemon yeniden başlatması (`SIGTERM` → graceful restart) gerektirir. |
| `ssh`, `mcp` | **Hayır** | Aktif tünel ve stdio alt süreç güvenliği için yeniden başlatma veya açık `agentd reload --subsystem=...` gerektirir. |

---

## 2. Tam `configs/policy.default.yaml` Şeması (Faz 1–6)

```yaml
schema_version: "v1"

# ------------------------------------------------------------------------------
# 1. Daemon, Oturum ve Gözlemlenebilirlik (Faz 1-2)
# ------------------------------------------------------------------------------
daemon:
  socket_path: "~/.agentd/agentd.sock"    # /tmp herkesçe yazılabilir; soket 0600, dizini 0700
  pid_file: "~/.agentd/agentd.pid"
  log_level: "info"                     # debug | info | warn | error
  log_format: "json"                    # json | text
  audit_log_path: "~/.agentd/audit.jsonl"
  graceful_shutdown_timeout_sec: 15
  approval_timeout_min: 30              # 25. dk'da approval_expiring_soon uyarısı
  paused_abandon_hours: 24              # PAUSED -> ABANDONED eşiği
  orphan_stale_min: 30                  # Crash recovery orphan eşiği

# ------------------------------------------------------------------------------
# 2. Kalıcılık (SQLite WAL) ve Checkpoint Saklama (Faz 2)
# ------------------------------------------------------------------------------
store:
  db_path: "~/.agentd/agatha.db"
  pragma:
    journal_mode: "WAL"
    busy_timeout_ms: 5000
    foreign_keys: true
    synchronous: "NORMAL"
  max_open_conns: 10
  max_idle_conns: 5
  checkpoint_retention:
    max_age_days: 7
    max_repo_size_mb: 500
    ref_prefix: "refs/agentd/checkpoints/"

# ------------------------------------------------------------------------------
# 3. Eşzamanlılık Semaforları ve Backpressure (Faz 2-4)
# ------------------------------------------------------------------------------
concurrency:
  session_command_queue_cap: 8          # Doluysa ERR_BUSY + retry_after_ms
  dag_worker_limit: 4                   # dagWorkerSem (Faz 4c: sabit 3, alt ajan sınırıyla aynı)
  pty_limit: 8                          # ptySem
  disk_io_limit: 4                      # diskSem
  llm_provider_limits:                  # llmSem
    ollama: 1                           # OLLAMA_NUM_PARALLEL ile birlikte artırılır
    openai: 10
    anthropic: 10
  step_watchdog_sec: 300                # Adım başına hard timeout (5 dk)

# ------------------------------------------------------------------------------
# 4. PTY Çalışma Zamanı ve Çıktı Akışı (Faz 2)
# ------------------------------------------------------------------------------
pty:
  default_shell: "/bin/bash"
  default_command_timeout_sec: 30
  max_command_timeout_sec: 300
  ring_buffer_bytes: 262144             # 256 KB bellek içi yayın tamponu
  strip_ansi: true
  slow_consumer_policy: "drop_client"   # Aktör asla bloklanmaz

# ------------------------------------------------------------------------------
# 5. Güvenlik Politikası, Redaksiyon ve Jail (Faz 1-2)
# ------------------------------------------------------------------------------
security:
  workspace_root_jail: true             # EvalSymlinks + filepath.Rel zorunlu
  prompt_injection_envelope: true       # <untrusted_tool_output> zorunlu
  session_allow_strict_subsumption: true # Shell metakarakter yasağı (; && || | > < $())
  allowlist:
    - "ls"
    - "cat"
    - "head"
    - "tail"
    - "find"
    - "grep"
    - "rg"
    - "wc"
    - "file"
    - "stat"
    - "pwd"
    - "whoami"
    - "uname"
    - "df"
    - "free"
    - "ps"
    - "git status"
    - "git log"
    - "git diff"
    - "git branch"
    - "git show"
  ask:
    - "mkdir"
    - "cp"
    - "mv"
    - "touch"
    - "chmod"
    - "rm"
    - "git add"
    - "git commit"
    - "git push"
    - "git checkout"
    - "git worktree"
    - "go build"
    - "go test"
    - "npm install"
    - "pip install"
    - "docker compose"
    - "curl"
    - "wget"
    - "ssh"
  allowlist_unsafe_flags:               # Allowlist komutunu onaya düşüren yan etkili bayraklar
    "find": ["-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls"]
    "git branch": ["-d", "-D", "-m", "-M", "-c", "-C", "-f", "-u", "--delete", "--move", "--copy", "--force", "--set-upstream-to", "--unset-upstream", "--edit-description"]
    "git diff": ["--output", "--ext-diff"]
    "git log": ["--output"]
    "git show": ["--output"]
    "tail": ["-f", "-F", "--follow"]
  denylist_patterns:                    # Tüm komut metnine uygulanır; \b kelime sınırı zorunlu
    - '\brm\s+(-[a-zA-Z]*\s+)*(/|~|\*)(\s|$)'
    - '--no-preserve-root'
    - '\bmkfs(\.\w+)?\b'
    - '\bdd\s+if='
    - '\b(sudo|su|doas)\b'
    - '\bchown\s+root\b'
    - '>\s*/dev/sd'
    - '\b(shutdown|reboot|halt|poweroff)\b'
  redaction:
    enabled: true
    sliding_buffer_bytes: 4096          # Çok satırlı PRIVATE KEY blokları için min 4KB
    replacement: "[REDACTED_SECRET]"
    detect_private_keys: true
    detect_bearer_tokens: true
    detect_env_secrets: true

# ------------------------------------------------------------------------------
# 6. LLM Sağlayıcıları ve Akıllı Model Yönlendirici (Faz 1, 3, 5)
# ------------------------------------------------------------------------------
providers:
  ollama:
    enabled: true
    base_url: "http://localhost:11434/v1"
    default_model: "qwen3:8b"
    timeout_sec: 120
  openai:
    enabled: false
    base_url: "https://api.openai.com/v1"
    api_key_env: "OPENAI_API_KEY"
    default_model: "gpt-4o"
    timeout_sec: 90
  anthropic:
    enabled: false
    base_url: "https://api.anthropic.com"
    api_key_env: "ANTHROPIC_API_KEY"
    default_model: "claude-opus-5-6"
    timeout_sec: 90

router:
  default_tier: "auto"                  # auto | local | cloud
  local_max_tokens: 2500                # < 2500 token -> yerel Ollama
  cloud_min_tokens: 6000                # > 6000 token -> bulut LLM
  mid_band_edit_file_threshold: 3       # Son 3 turda >= 3 edit_file -> bulut LLM
  cloud_forced_tags:
    - "architecture"
    - "security"
  escalation_fail_threshold: 2          # 2 ardışık teknik hata -> bulut
  fallback_chain:
    - "anthropic"
    - "openai"
    - "ollama"
  retry:
    max_attempts: 3
    backoff_ms: [1000, 3000, 10000]
  circuit_breaker:
    failure_threshold: 3
    cooldown_sec: 60
  token_budget:
    session_max_tokens: 100000          # --token-budget / AGENTD_TOKEN_BUDGET; uzak model varsa
    session_max_tokens_local: 200000    # yalnızca yerel model varsa
    subagent_max_tokens: 30000          # --subagent-tokens / AGENTD_SUBAGENT_TOKENS
    subagent_parent_ratio: 0.30         # min(30000, parent_remaining * 0.30)
    usage_drift_warn_pct: 5             # provider vs chars/4 fark uyarısı

# ------------------------------------------------------------------------------
# 7. Bağlam Yönetimi, Sıkıştırma ve 3 Halkalı DAG Dilimleme (Faz 3-4, 6)
# ------------------------------------------------------------------------------
memory:
  truncator:
    log_dir: "~/.agentd/logs"          # /tmp herkesçe okunabilir; dizin 0700, dosyalar 0600, içerik redakte
    max_lines: 200
    max_bytes: 8192
    head_keep: 30
    tail_keep: 30
    tool_output_max_tokens: 800
  compactor:
    trigger_ratio: 0.75                 # %75 bağlam doluluğunda tetiklenir
    keep_recent_messages: 4
    single_flight: true
  context_slicing:
    overhead_margin_pct: 12             # Efektif tavan ~3750 token
    ring1_max_tokens: 300
    ring2_max_tokens: 1500
    ring3_max_tokens: 2500
    total_max_tokens: 4300
    max_hop_depth: 1
    auto_stale_on_ring2_overflow: true

# ------------------------------------------------------------------------------
# 8. Alt Ajanlar, Git Worktree, DAG ve Beyin Fırtınası Konseyi (Faz 4, 6)
# ------------------------------------------------------------------------------
orchestration:
  subagent_max_turns: 15
  worktree_base_dir: ".agent-worktrees"
  worktree_orphan_prune_hours: 24
  dag:
    max_depth: 3                        # ROOT -> BRANCH -> LEAF
    max_nodes: 50
    max_run_duration_min: 60            # Faz 4c'de yok
    stale_auto_rerun_max_tokens: 2000   # Faz 4c'de yok: STALE her zaman onay ister
    leaf_retry_backoff_sec: [2, 6]      # Faz 4c'de yok: başarısız görevi sonraki `plan run` dener
  council:                              # Faz 4d: değerler sabittir, ayar dosyasından okunmaz
    max_rounds: 6
    max_points_per_turn: 4
    devils_advocate_min_risks: 2
    require_explicit_lock_phrase: true  # "planı kilitle"

# ------------------------------------------------------------------------------
# 9. MCP İstemcisi (Faz 3)
# ------------------------------------------------------------------------------
mcp:
  default_timeout_sec: 30
  max_retries: 1
  circuit_breaker_failures: 3
  default_permission: "ask"             # Tanımsız MCP araçları WAITING_APPROVAL
  servers: []
  # Örnek:
  # - name: "github"
  #   transport: "stdio"
  #   command: "npx"
  #   args: ["-y", "@modelcontextprotocol/server-github"]
  #   env: ["GITHUB_TOKEN"]
  # Uygulama (Faz 3c): bu bölüm şimdilik ayrı bir JSON dosyasından,
  # ~/.agentd/mcp.json'dan okunur (yalnızca kullanıcının dosyası, 0600;
  # workspace'teki bir dosyadan asla). servers bir ad → ayar nesnesidir;
  # sunucu başına ek alanlar: workspaces, tools, allow, deny, timeout_sec, disabled.
  # max_retries: çöken sunucu bir sonraki çağrıda bir kez yeniden başlatılır;
  # araç çağrıları (yan etkili olabilir) tekrarlanmaz. Ayrıntı: README ve
  # docs/phases/phase-3-context-compaction-mcp.md (Uygulama notu, Faz 3c).

# ------------------------------------------------------------------------------
# 10. Uzak SSH Düğüm Havuzu (Faz 5)
# ------------------------------------------------------------------------------
ssh:
  enabled: false
  auth_order: ["ssh_agent", "ed25519_keyfile"] # Parola girişi kesinlikle kapalı
  known_hosts_path: "~/.ssh/known_hosts"
  host_key_policy: "strict"             # strict | tofu (açık kullanıcı onaylı)
  remote_workspace_root: "/tmp/agentd-workspaces"
  reconnect_backoff_sec: [1, 3, 10]
  keepalive_interval_sec: 30
  nodes: []
  # Örnek:
  # - id: "prod-worker-1"
  #   addr: "10.0.1.24:22"
  #   user: "deploy"
  #   key_path: "~/.ssh/id_ed25519"

# ------------------------------------------------------------------------------
# 11. Web Kokpiti ve Eklenti SDK (Faz 6)
# ------------------------------------------------------------------------------
web:
  enabled: false
  bind_addr: "127.0.0.1:8080"           # Varsayılan yalnızca loopback
  # allowed_origins ve ws_pty_ping_sec kaldırıldı: istekler anahtar ve Host başlığıyla
  # denetlenir, WebSocket kullanılmaz (Faz 6a).

plugins:
  dir: "~/.agentd/plugins"              # AGENTD_PLUGINS_DIR, --plugins-dir; boş: kapalı
  # Uygulama (Faz 6d): eklenti başına ayarlar (enabled, workspaces, allow, env)
  # bu dizindeki plugins.json'dadır ve "agentd plugin" ile değiştirilir.
```

---

## 3. Ortam Değişkenleri (`AGENTD_*`) ve CLI Bayrakları Eşlemesi

| YAML Alanı | Ortam Değişkeni | CLI Bayrağı | Açıklama |
| --- | --- | --- | --- |
| `daemon.socket_path` | `AGENTD_SOCKET_PATH` | `--socket` | Unix domain socket yolu |
| `daemon.log_level` | `AGENTD_LOG_LEVEL` | `--log-level` | Log seviyesi (`debug\|info\|warn\|error`) |
| `store.db_path` | `AGENTD_DB_PATH` | `--db` | SQLite veritabanı dosya yolu |
| `router.default_tier` | `AGENTD_MODEL_TIER` | `--model-tier` | Model katmanı kilidi (`auto\|local\|strong`) |
| `ssh.nodes` | `AGENTD_NODES_CONFIG` | `--nodes-config` | Uzak SSH makineleri dosyası (`~/.agentd/nodes.json`); yoksa `remote_exec` kapalı |
| *(güçlü model)* | `AGENTD_STRONG_MODEL` | `--strong-model` | Zor adımların gideceği ikinci model; boş: yönlendirme kapalı |
| *(güçlü model)* | `AGENTD_STRONG_URL` | `--strong-url` | Güçlü modelin adresi; boş: `--ollama-url`, Claude'da `https://api.anthropic.com` |
| *(güçlü model)* | `AGENTD_STRONG_API_KEY_ENV` | `--strong-api-key-env` | O adresin API anahtarını taşıyan ortam değişkeninin adı; Claude'da boşsa `ANTHROPIC_API_KEY`, sonra `ant auth login` oturumu |
| *(güçlü model)* | `AGENTD_STRONG_PROVIDER` | `--strong-provider` | Güçlü modelin API'si (`openai\|anthropic`) |
| *(güçlü model)* | `AGENTD_STRONG_EFFORT` | `--strong-effort` | Claude'un düşünme düzeyi (`low\|medium\|high\|xhigh\|max`); boş: modelin varsayılanı |
| `providers.ollama.base_url` | `AGENTD_OLLAMA_URL` | `--ollama-url` | Yerel Ollama uç noktası |
| `providers.ollama.default_model` | `AGENTD_OLLAMA_MODEL` | `--model` | Varsayılan yerel/aktif model adı |
| `web.bind_addr` | `AGENTD_WEB_ADDR` | `--web-addr` | Web kokpiti dinleme adresi (varsayılan `127.0.0.1:8080`); yalnızca loopback kabul edilir |
| `web.enabled` | `AGENTD_WEB_ENABLED` | `--web` | `agentd serve` ile web kokpitini açar (ortam değişkeninde `true`) |
| *(Görev etiketi)* | — | `--tag` | Yönlendirici için açık görev etiketi (`architecture`, `security`) |
| *(Yapılandırma dosyası)* | `AGENTD_CONFIG` | `--config` | Özel `user.yaml` yolu |

> **Gizli Anahtar Kuralı:** API anahtarları (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`) asla YAML dosyasına düz metin yazılmaz; yalnızca `api_key_env` referansı ile ortam değişkeninden okunur ve `internal/redact` filtresine otomatik eklenir.

---

## 4. Başlangıç Doğrulama Kuralları (`agentd doctor`)

> **Uygulama notu (Faz 6b):** `user.yaml` henüz okunmuyor; ayarlar bayrak, ortam değişkeni ve JSON dosyalarıyla verilir. Bu yüzden aşağıdaki YAML kontrolleri (1-4) yazılmadı. `agentd doctor`'ın bugün yaptığı denetimler [Faz 6 belgesindedir](../phases/phase-6-web-cockpit-sdk-packaging.md).

Daemon başlarken ve `agentd doctor` çalıştırıldığında şu kontroller zorunlu olarak yapılır:

1. `schema_version == "v1"` kontrolü.
2. `router.local_max_tokens < router.cloud_min_tokens` (2.500 < 6.000) doğrulaması.
3. `security.redaction.sliding_buffer_bytes >= 4096` kontrolü.
4. Proje düzeyindeki `.agent/policy.yaml` dosyasının `denylist_patterns` veya `workspace_root_jail` kurallarını gevşetmediğinin doğrulanması.
5. `ssh.enabled == true` ise `known_hosts_path` erişilebilirliği ve parola kimlik doğrulamasının kapalı olduğu garantisi.
6. `web.enabled == true` ve `bind_addr` loopback dışıysa (`0.0.0.0`) hata: loopback dışı adres kabul edilmez.
