# Agatha (`agentd`)

Go ile yazılan, tek ikili dosya (single binary) olarak dağıtılan, yerel ve bulut modelleri birlikte kullanabilen otonom kodlama ajanı ve orkestrasyon platformu.

> **Durum: Faz 6** (web kokpiti, paketleme, macOS uygulaması ve eklentiler hazır). ReAct ajanı çalışma dizinine hapsedilmiş `read_file`, `list_dir`, `edit_file` ve `bash_exec` araçlarıyla çalışır. Salt okunur komutlar (`ls`, `cat`, `git status` …) hemen çalışır; dosya değişiklikleri ve diğer komutlar terminalde onay ister, denylist'teki komutlar (`rm -rf /`, `sudo` …) hiç sorulmadan reddedilir. Araç çıktılarındaki sırlar modele gitmeden maskelenir ve tüm araç çağrıları `~/.agentd/audit.jsonl` dosyasına yazılır. Oturumlar, araç çağrıları ve onaylar `~/.agentd/agatha.db` (SQLite) dosyasına kaydedilir. Workspace bir git deposundaysa her değişiklik adımından önce checkpoint alınır; bir değişiklik yazılamaz ya da kaydedilemezse o adım otomatik geri alınır. Onay 30 dakika içinde verilmezse oturum duraklatılır. Uzun araç çıktıları kırpılır (tam hali `~/.agentd/logs` altında), bağlam penceresinin %75'ine gelince eski adımlar özetlenir; workspace kökündeki `AGENT.md` proje notu olarak modele verilir.

## Hızlı başlangıç

Go 1.26+ ve OpenAI uyumlu bir uç nokta gerekir (varsayılan: yerel [Ollama](https://ollama.com), `qwen3:8b`; `ollama pull qwen3:8b`).

```bash
go build -o bin/agentd ./cmd/agentd
./bin/agentd --workspace /path/to/project "Bu repo ne yapıyor?"
```

### macOS uygulaması

Aynı kokpiti kendi penceresinde açan `Agatha.app`'i kendi Mac'inizde derleyip `~/Applications`'a kurun (Go ve Xcode komut satırı araçları yeter, hiçbir şey indirilmez):

```bash
make install-app
```

Kod değişince aynı komutu yeniden çalıştırın; açık uygulama kapatılıp yenisi açılır. Yalnızca paketi üretmek için `make app` (`dist/` altında uygulama ve zip'i). Pencere kapanınca oturumlar sürer; uygulamadan çıkınca `agentd` de durur, çalışan oturum varsa önce sorulur. Başka bir uygulamadayken ya da pencere kapalıyken onay beklenince ve iş bitince macOS bildirimi gelir; tıklayınca o oturum açılır. Bildirim izni ilk iş başlayınca istenir, sonradan Sistem Ayarları > Bildirimler'den değişir. İzin vermeseniz de Dock simgesinde onay bekleyen oturum sayısı görünür. Uygulama ayarlarını (`PATH`, `AGENTD_*`, API anahtarları) giriş kabuğunuzdan okur. Terminalde ya da servis olarak çalışan başka bir `agentd` varken açılmaz.

### Sorun giderme

Bir şey çalışmıyorsa önce kurulumu denetleyin. Komut hiçbir şeyi değiştirmez, modele istek göndermez; bulduğu her sorunun altına çözümünü yazar:

```bash
./bin/agentd doctor --workspace /path/to/project
```

Başka bir model veya OpenAI uyumlu bulut uç noktası için:

```bash
AGENTD_OLLAMA_URL=https://api.openai.com/v1 OPENAI_API_KEY=... ./bin/agentd --model gpt-4o "Ana giriş noktası nerede?"
```

Onay kartı terminalde açılır: `a` onayla, `d` reddet, `e` komutu düzenleyip onayla, `s` oturum boyu izin ver. Birden çok değişiklikte onaylananların numaraları (ör. `1,3`) ya da `e2` (2'yi düzenle, kalanları onayla) yazılabilir. Bir komut için verilen oturum izni yalnızca aynı program ve alt komutu, aynı ya da daha dar argümanlarla kapsar (`go test ./...` → `go test ./internal/...`); `|`, `;`, `>` gibi işaretler içeren komutlara oturum izni verilmez. Terminal yoksa (ör. bir betikten çalıştırılınca) onay gerektiren her işlem reddedilir; yalnızca okuma için `--read-only` kullanın.

Arka plan (daemon) kipi: oturumlar terminal kapansa da sürer, onay daha sonra verilebilir.

```bash
./bin/agentd serve &                       # ~/.agentd/agentd.sock
./bin/agentd --daemon --workspace /path/to/project "testleri düzelt"
./bin/agentd sessions                      # oturumlar, onay bekleyenler
./bin/agentd attach <oturum>               # yeniden bağlan, bekleyen onayı yanıtla
./bin/agentd cancel <oturum>
```

Daemon'da onay 30 dakika içinde verilmezse oturum duraklatılır ama bekler; 24 saat içinde `attach` ile onay verilirse kaldığı yerden sürer, verilmezse terk edilir.

Web kokpiti: aynı daemon'ı tarayıcıdan kullanmak için `serve` komutuna `--web` ekleyin ve terminale yazılan adresin tamamını açın:

```bash
./bin/agentd serve --web                   # web kokpiti: http://127.0.0.1:8080/#<anahtar>
```

Sayfada görev başlatılır, ajanın adımları ve komutların canlı çıktısı izlenir, onay kartları yanıtlanır, oturum iptal edilir ya da sürdürülür. Sekme kapanınca oturum sürer.

Yeni görev formunda proje klasörünü yazabilir, son kullandığınız projelerden ya da "Klasör seç" ile seçebilirsiniz. Model listesi model sunucusundan (Ollama) gelir; araç çağıramadığı bilinen modeller görünmez. Seçiminiz hatırlanır, kokpitten başlatılan plan ve konsey işlerinde de kullanılır; kesilmiş oturum kendi modeliyle sürer.

Listede her oturum ilk isteğinizle görünür; eski bir oturuma tıklayınca kayıtlı yazışması ve komut çıktıları açılır. Açık oturum sağ üstten arşivlenir (listeden kalkar, "Arşivi göster" ile geri alınır) ya da kalıcı silinir; "Bitenleri arşivle" biten ve bırakılan oturumların hepsini kaldırır. Silme, oturumun alt ajanlarını ve kırpılmamış çıktı loglarını da kaldırır; projedeki dosyalara, planlara, proje hafızasına ve `audit.jsonl`'e dokunmaz. Çalışan oturum arşivlenemez ve silinemez.

Soldaki listede oturumlar projeye göre gruplanır; arama kutusu ilk istekte, proje klasörünün adında ve modelde arar. Türkçe harfler ve büyük/küçük harf fark etmez ("gorev", "GÖREV"i bulur). Liste son 50 oturumu gösterir, arama hepsine bakar; arşiv ayrıca aranır.

Oturum ekranının üstünde cevap veren model ve token bütçesinin ne kadarının harcandığı görünür; alt ajanların harcaması dahildir. Bütçenin %80'i dolunca gösterge renk değiştirir. Bütçesi dolan oturumu sürdürürseniz yeni bir bütçeyle kaldığı yerden devam eder. Eski oturumlarda yalnızca kayıtlı toplam gösterilir.

Oturum bitince konuşmanın altında değiştirdiği dosyalar, eklenen ve silinen satırlarıyla görünür; eski oturumlarda da açılır. Proje bir git deposu olmalıdır ve eski haller 7 gün saklanır. Oturum sürerken sizin yaptığınız değişiklikler de listede görünür, sonradan yaptıklarınız görünmez.

İşi hemen yaptırmak yerine önce görevlere böldürebilir (plan) ya da tartışabilirsiniz (konsey). Plan sayfası görevlerin sırasını çizer; görevler kartlarından onaylanır, değiştirilir, başka role verilir ve çalıştırılır; her görev üzerine ayrıca konuşulabilir ve göreve kaynak eklenebilir. Konsey sayfasında öneriler onaylanır, değiştirilir ya da reddedilir, sonra plan kilitlenir. Kayıtlar `agentd plan` ve `agentd council` ile aynıdır: terminalde başlayan plan kokpitte, kokpitte başlayan terminalde sürer.

Kokpit yalnızca bu bilgisayardan açılır; başka bir adres (`--web-addr 0.0.0.0:8080` gibi) reddedilir. Adresteki anahtar her başlangıçta değişir ve kokpitin tüm yetkisini taşır: paylaşmayın. Daemon'ın çıktısını bir dosyaya yönlendirirseniz anahtar da o dosyaya yazılır.

Daemon'ı oturum açılınca kendiliğinden başlatmak için servis dosyasını yazdırın (macOS'ta launchd, Linux'ta systemd kullanıcı servisi); kurma ve kaldırma komutları da ekrana yazılır:

```bash
./bin/agentd service --web > ~/Library/LaunchAgents/agentd.plist    # Linux: ~/.config/systemd/user/agentd.service
```

Dosyaya `PATH` ve `AGENTD_*` ortam değişkenleri konur, API anahtarları konmaz. Programın o anki yolu yazıldığı için `agentd`'yi önce kalıcı bir yere koyun.

Kesilen oturumu sürdürmek için (tek seferlik kipte onay zaman aşımı, Ctrl+C, çökme ya da daemon'un yeniden başlaması):

```bash
./bin/agentd sessions                       # ya da açılıştaki "sürdürülebilir" uyarısı
./bin/agentd --resume <oturum> ["ek talimat"]
./bin/agentd --daemon --resume <oturum>     # daemon'da sürdür
```

Proje hafızası: ajan `remember` aracıyla bu workspace için kısa bir not (bir kural, çalışan bir komut, bir tuzak ve çözümü) bırakabilir; her not tam metniyle onaya gelir, oturum boyu izin verilmez. Aynı workspace'te açılan sonraki oturumlara son 20 not, güvenilmez veri olarak verilir. Notları yönetmek için:

```bash
./bin/agentd memory --workspace /path/to/project list
./bin/agentd memory --workspace /path/to/project forget <id>
./bin/agentd memory --workspace /path/to/project clear --yes
```

Konuşma geçmişi redakte edilerek SQLite'a (`~/.agentd/agatha.db`, 0600) yazılır; workspace, model ve salt okunur kip kayıtlı oturumdan gelir. Sonucu kaydedilmemiş araç çağrıları yeniden çalıştırılmaz: modele etkilerinin belirsiz olduğu, önce durumu kontrol etmesi söylenir. Sürdürülebilir oturum: `paused` ya da `failed`, sahibi çalışmıyor; 24 saat içinde sürdürülmeyen oturum `abandoned` olur.

MCP sunucuları: ajan, kullanıcının `~/.agentd/mcp.json` dosyasında tanımladığı stdio MCP sunucularının araçlarını kullanabilir (env `AGENTD_MCP_CONFIG`, bayrak `--mcp-config`; dosya yoksa MCP kapalı). Her proje kendi sunucusunu tanımlar; `workspaces` verilen sunucu yalnızca o dizinlerde (ve altlarında) açılır:

```json
{
  "servers": {
    "proje-a": {
      "command": "proje-a-mcp",
      "args": ["--stdio"],
      "env": ["PROJE_A_TOKEN"],
      "workspaces": ["~/Developer/proje-a"],
      "tools": ["search", "get_issue", "drop_table"],
      "allow": ["search"],
      "deny": ["drop_table"]
    }
  }
}
```

```bash
chmod 600 ~/.agentd/mcp.json
./bin/agentd mcp --workspace ~/Developer/proje-a list   # açılan sunucular, araçlar ve izinleri
```

Araçlar modele `mcp__<sunucu>__<araç>` adıyla sunulur; onay kartında `mcp:<sunucu>:<araç>` görünür. `tools` verilirse yalnızca listelenen araçlar açılır (sunucu sonradan araç eklese de kendiliğinden açılmaz; küçük modeller az araçla daha iyi seçer); verilmezse sunucunun tüm araçları. `allow` listesindeki araçlar onaysız çalışır (`"*"`: hepsi), `deny` listesindekiler modele hiç gösterilmez, diğerleri her çağrıda onay ister (`s` yalnızca o aracı kapsar). Salt okunur oturumda yalnızca `allow` listesindeki araçlar açılır. Sunucuya yalnızca `PATH`, `HOME` gibi temel ortam değişkenleri ve `env`'de adı verilenler geçer (`"AD=değer"` doğrudan değer atar); model API anahtarları geçmez. Araç çıktısı ve açıklaması redakte edilir, çıktı güvenilmez veri zarfıyla verilir. Yapılandırma yalnızca kullanıcının kendi dosyasından okunur (workspace içindeki bir dosyadan asla); dosya başkalarınca yazılabiliyorsa agentd açılmaz. İstemci MCP `2026-07-28` (`server/discover`) ve eski `initialize` el sıkışmasını (`2025-11-25` ve öncesi) konuşur.

Eklentiler: ajana kendi aracını eklemenin en kısa yolu. Eklenti, `~/.agentd/plugins/<ad>/` altında bir `plugin.json` ve herhangi bir dilde yazılmış bir programdır (dizin: env `AGENTD_PLUGINS_DIR`, bayrak `--plugins-dir`). Çalışan bir örnekle başla:

```bash
./bin/agentd plugin new hava                                # örnek eklentiyi oluşturur ve açar
./bin/agentd plugin run hava selamla '{"isim": "Ayşe"}'     # aracı modelsiz dener
./bin/agentd plugin list                                    # eklentiler, araçları, izinleri ve sorunları
```

```json
{
  "name": "hava",
  "env": ["HAVA_ANAHTARI"],
  "tools": [
    {
      "name": "hava_durumu",
      "description": "Bir şehrin güncel hava durumunu döner",
      "command": ["python3", "hava.py"],
      "params": {
        "sehir": "Şehir adı",
        "gun": {"type": "integer", "description": "Kaç gün sonrası", "optional": true}
      }
    }
  ]
}
```

Program parametreleri standart girdiden JSON olarak alır, yazdırdığı metin modele gider; sıfırdan farklı çıkış kodu hatadır. Parametre kısaca açıklamasıyla yazılırsa zorunlu metindir; uzun yazımda `type` `string`, `integer`, `number` ya da `boolean` olur, metinde `enum` verilebilir. Hatalı argümanla program çalıştırılmaz. Program eklentinin klasöründe çalışır, projenin yolu `AGENTD_WORKSPACE` değişkenindedir; klasördeki bir programı doğrudan çalıştırmak için `"./ad"` yazılır. Süre sınırı 30 saniyedir (`timeout_sec`, en fazla 600); program bitince alt süreçleri de durdurulur.

Başka bir klasördeki eklenti `agentd plugin add <klasör>` ile kopyalanıp kurulur, `enable`, `disable` ve `remove` ile yönetilir. Kokpitte (ve Agatha.app'te) soldaki **Eklentiler** ekranı hepsini izinleri ve sorunlarıyla gösterir, açıp kapatır; ekleme, silme ve onaysız çalışma izni terminaldendir. Değişiklikler sonraki oturumda geçerli olur, daemon'ı yeniden başlatmak gerekmez. Eklenti programları kullanıcının yetkileriyle çalışır; yalnızca güvendiğin eklentiyi kur. `plugin.json` hiçbir yetki veremez, kararlar kullanıcınındır ve `~/.agentd/plugins/plugins.json`'da durur: elle konan klasör `enable` edilene kadar kapalıdır; her çağrı onay ister (onay kartında `plugin:<eklenti>:<araç>`), onaysız çalışacak araçlar `--allow arac1,arac2` ile seçilir ve eklenti yenilenince bu izin sıfırlanır; `--workspaces` eklentiyi belirli projelerle sınırlar. Programa yalnızca temel ortam değişkenleri ve kurarken onaylanan `env` adları geçer, model API anahtarları geçmez. Çıktı redakte edilir ve güvenilmez veri zarfıyla verilir. Salt okunur oturumda yalnızca onaysız izinli araçlar açılır, alt ajanlar eklenti kullanamaz.

Değişiklikleri sonradan geri almak için:

```bash
./bin/agentd checkpoints --workspace /path/to/project
./bin/agentd rollback --workspace /path/to/project refs/agentd/checkpoints/<oturum>/<zaman>
```

Geri almadan önce mevcut hal de yedeklenir; geri almanın kendisi de aynı yolla geri alınabilir. `.gitignore`'daki dosyalar checkpoint'e girmez.

Bağlam penceresi `--context-tokens` ile verilir (varsayılan 8192). Ollama kullanıyorsanız sunucunun penceresini de aynı değere ayarlayın (`OLLAMA_CONTEXT_LENGTH=8192 ollama serve`); aksi halde Ollama daha küçük bir pencereyle çalışıp bağlamı sessizce kesebilir. Ajan ilk model çağrısından sonra sunucunun gerçek penceresini sorar (Ollama `/api/ps`, llama.cpp `llama-server` `/props`); sunucununki daha küçükse uyarır ve sıkıştırmayı ona göre yapar.

Model boş bir yanıt verirse (ne metin ne araç çağrısı; düşünme modellerinde, ör. `qwen3`, görülür) ajan en fazla 3 kez yeniden dener, yine boşsa oturumu hata ile bitirir. Aynı araç çağrısı aynı hatayla ikinci kez dönerse modele yaklaşımını değiştirmesi söylenir, üçüncüde oturum durur (arada başarılı bir değişiklik sayacı sıfırlar). Bir değişiklik (`edit_file`, onaylı komut) başarısız olduktan sonra gelen metin cevabı bir kez sorgulanır: model ya düzeltir ya da neyin bitmediğini açıkça söyler.

Model sunucusuna giden istek geçici bir hatayla (429, 5xx, bağlantı reddi/kopması, zaman aşımı) başarısız olursa 1 sn ve 3 sn arayla en fazla 3 kez denenir; sunucu `Retry-After` gönderirse (en fazla 60 sn) ona uyulur, Ctrl+C beklemeyi keser. Art arda 3 başarısız denemeden sonra devre kesici açılır ve 60 sn boyunca sunucuya gidilmeden hemen hata dönülür (daemon'da tüm oturumlar aynı kesiciyi paylaşır); oturum `failed` olur ve `--resume` ile sürdürülebilir.

Model, çok dosya okumayı gerektiren bir araştırmayı `spawn_subagent` ile salt okunur bir alt ajana verebilir. Alt ajan kendi bağlamında çalışır, dosya değiştiremez, komut çalıştıramaz ve yalnızca en fazla beş maddelik bir rapor döner. Harcadığı token oturumun bütçesinden düşer. Kapatmak için `--no-subagents`.

Git deposunda model, ayrı bir kod değişikliğini de alt ajana verebilir. Alt ajan projenin geçici bir kopyasında (git worktree) çalışır; senin dosyaların değişmez. Bitince farkın tamamı onay kartında gösterilir ve ancak onaylarsan projeye geçer. Alt ajanın çalıştırmak istediği komutlar da ayrıca onayını ister, kartta o ana kadar yazdığı kod görünür.

Bağımsız işler için en fazla üç alt ajan aynı anda çalışır; onay kartları yine tek tek sorulur. Yerel Ollama istekleri varsayılan olarak sırayla işlediğinden model tarafı hızlanmaz; kazanç, biri komut çalıştırırken ya da onay beklerken diğerinin ilerlemesidir. Bilgisayarın kaldırıyorsa Ollama'yı `OLLAMA_NUM_PARALLEL=2` ile başlatıp `--llm-concurrency 2` verebilirsin.

Uzun bir çalışmayı bölünmüş ekranda izleyip aynı konuşmada sürdürebilirsin:

```bash
agentd tui                     # ya da: agentd tui "istek"
```

Solda sohbet, sağda ajanın çalıştırdığı komutların canlı çıktısı, altta onay kartı vardır. Karta `a`, `d`, `s` ya da `e` yazıp Enter'a basarsın; uzun kartı onaylamadan önce PgDn ya da End ile sonuna kadar görmen gerekir. Tab paneller arasında geçer, Ctrl-C çalışan isteği durdurur, boştayken çıkar.

Büyük bir işi önce görevlere böldürebilirsin:

```bash
agentd plan new "istek"        # projeyi okur, plan yazar; hiçbir şeyi değiştirmez
agentd plan edit t2 "..."      # görevi değiştir (remove ile çıkar)
agentd plan role t2 frontend   # görevi başka bir role ver
agentd plan chat t2 "..."      # yalnızca bu görev üzerine konuş; görev metni önerebilir
agentd plan accept t2          # önerilen metni uygula
agentd plan ref t2 <kaynak>    # web adresi, proje dosyası ya da metin ekle (unref ile çıkar)
agentd plan card t2            # görev kartı ve ona gelen sonuçlar (JSON)
agentd plan approve            # görevleri onayla
agentd plan run                # hazır görevleri aynı anda çalıştır
```

Her görevin bir rolü vardır ve rol yetkisini belirler: `backend` ve `frontend` kod yazar, `architect` yalnızca sözleşme (kimse değiştiremez), `writer` yalnızca belge; `researcher` ve `reviewer` okur, `devops` testleri çalıştırır. `reviewer` ya da `devops` işi reddederse görev bulgularla geri döner; 2 turda düzelmezse karar sana kalır.

Her görev kendi kopyasında yapılır ve değişikliği ayrıca onayına gelir. Bitmiş bir görevi değiştirirsen ona dayananlar `STALE` olur ve yeniden onay ister. Yarıda kalan plan `agentd plan run` ile sürer.

Görev sohbeti projeyi yalnızca okur ve planı kendisi değiştirmez: önerdiği metin sen kabul edince geçerli olur, görev yeniden onayını bekler. Kaynağın kendisi değil kısa bir özeti göreve eklenir; onaylamadan önce özeti oku, çünkü onu model yazar. Sayfayı yalnızca senin verdiğin adresten indirir; yerel ağdaki adresleri ve görselleri okumaz.

Nasıl yapılacağı belli değilse önce konseye tartıştır:

```bash
agentd council new "konu"            # araştırmacı önerir, kontrolcü en az iki risk yazar
agentd council say "mesajın"         # tartışmaya katıl (en fazla 6 tur)
agentd council decide k1 k2          # kararları onayla (amend ile kendin yaz, reject ile reddet)
agentd council say "planı kilitle"   # onaylı kararlardan görev planı yazdırır
```

Konsey projeyi yalnızca okur ve hiçbir kararı kendisi kesinleştirmez. Kilitledikten sonra çıkan plan yine `agentd plan approve` ve `run` bekler; onaylamadan önce görevlerin eksiksiz olduğuna bak.

İkinci, daha güçlü bir model tanımlanabilir: `--strong-model <ad>` (env `AGENTD_STRONG_MODEL`). Sıradan adımlar `--model` ile yürür; model iki kez takılırsa ya da testler düşerken bitirmeye kalkarsa (testler geçene kadar), bağlam 6.000 token'ı aşarsa ya da iş plan, mimari veya denetim ise adım güçlü modele gider. Güçlü model başka bir OpenAI uyumlu sunucudaysa `--strong-url` ve anahtarını taşıyan ortam değişkeninin adı `--strong-api-key-env` ile verilir; bu durumda konuşma ve okunan dosyalar o sunucuya gönderilir. Claude için aşağıya bak. `--model-tier local` geçici olarak yalnızca `--model`'i kullanır. İki yerel model birden belleğe sığmazsa Ollama her geçişte modeli yeniden yükler.

Güçlü model Claude da olabilir:

```bash
ant auth login   # or set ANTHROPIC_API_KEY, ant CLI: https://platform.claude.com/docs/en/cli-sdks-libraries/cli/quickstart
agentd --strong-provider anthropic --strong-model claude-opus-5-6 "..."
```

Anahtar `ANTHROPIC_API_KEY`'den (ya da `--strong-api-key-env` ile adını verdiğin değişkenden), o yoksa `ant auth login` oturumundan okunur. `--strong-effort low|medium|high|xhigh|max` düşünme düzeyini belirler; verilmezse modelin varsayılanı geçerlidir. Kullanım Anthropic Console hesabına ücretlendirilir ve yönlendirilen her adımda konuşma ile okunan dosyalar (bilinen sır biçimleri maskelenerek) Anthropic'e gider; Claude Opus 5.6 ayrıca 30 günlük veri saklama ister. Claude yanıt vermeyi reddederse ya da yanıtı yarıda kesilirse adımı `--model` yapar. Bu yol sahte bir sunucuyla test edildi, gerçek API ile henüz denenmedi.

Ölçüm (altı ayrı pakette hata düzeltme, tek modelle ikişer, ikisi birlikte dört koşu): `qwen3:14b` tek başına 5 ve 4 paketi, `qwen3:8b` + `--strong-model qwen3:14b` 6, 6, 2 ve 0 paketi düzeltti; `qwen3:8b` tek başına hiçbirini düzeltemedi. Tek dosyalık işte ikisi de başardı, `qwen3:8b` daha hızlıydı. Çok dosyalı işlerde `--model qwen3:14b --timeout 5m` önerilir (yaklaşık 10 GB bellek): bir koşu, varsayılan 2 dakikalık yanıt süresi yetmediği için yarıda kaldı.

Kendi bilgisayarında ölçmek ya da bir değişikliğin işe yarayıp yaramadığını görmek için:

```bash
agentd bench --models qwen3:8b,qwen3:14b,qwen3:8b+qwen3:14b --runs 3   # a+b: --model a --strong-model b
```

Üç gömülü iş (tek hata, işlev ekleme, altı pakette hata) geçici dizinlerde yaptırılır ve modelin görmediği testlerle puanlanır; projelerine dokunulmaz. Dosya düzenlemeleri ile proje içindeki `go test/vet/build/run` ve `gofmt` sorulmadan onaylanır, gerisi reddedilir. Modelin yazdığı testler çalıştırıldığı için bu, onayları kendin vermenle aynı güveni gerektirir. Sonuçlar `~/.agentd/bench.jsonl` dosyasına yazılır ve tabloda önceki sürümün sonucu yanında görünür. Aynı sürümde iki ayarı karşılaştırırken `--label ad` ver. Kısa bir deneme için: `agentd bench --tasks tek-hata` (yaklaşık bir dakika). Altı paketlik iş `qwen3:14b` ile bir koşuda 14 dakika sürdü; yukarıdaki komutun tamamı saatler alabilir, Ctrl-C o ana kadarki sonuçları korur. Go ve git gerekir; uzak (ücretli olabilen) bir sunucu yalnızca `--remote` ile kullanılır.

Uzak Linux makinelerinde komut çalıştırmak için `~/.agentd/nodes.json` (env `AGENTD_NODES_CONFIG`) dosyasında makineyi tanımla:

```json
{"nodes": {"web": {"host": "deploy@10.0.1.24", "dir": "/srv/app", "workspaces": ["~/Developer/app"]}}}
```

Ajan o zaman `remote_exec` aracını görür; **uzak makinedeki her komut onayına gelir**, kart makineyi ve dizini gösterir. Bağlantıyı bilgisayarındaki `ssh` kurar: `~/.ssh/config`, ssh-agent ve anahtarların geçerlidir, parola sorulmaz. Makineye önce bir kez kendin `ssh` ile bağlanıp kimliğini doğrulamalısın; tanınmayan ya da kimliği değişmiş makineye bağlanılmaz. `workspaces` boşsa makine her projede görünür. Dosyalar kopyalanmaz: `edit_file` yalnızca yerel dosyaları değiştirir.

Bir istek 15 model çağrısı yapabilir; dosyalar değişmeye devam ettikçe bu sınır 45'e kadar uzar. `--max-steps` verirsen o sayı kesindir.

**Kalıcı hedef.** Uzun bir işin yarıda bırakılmaması için bir komut verebilirsin; oturum o komut geçmeden bitmez:

```bash
agentd --goal "go test ./..." "düşen testleri düzelt"
```

Model her "bitti" dediğinde komut çalışır. Geçmezse çıktısı modele gider ve iş sürer. Sınır 120 adım ve token bütçesidir; model üç denemede hiçbir şey değiştirmezse oturum durur. Hedef oturumla birlikte saklanır, `--resume` aynı hedefle sürer. Kokpitte `/hedef go test ./...` ile konur, `/hedef kapat` ile kaldırılır; web'de görev formunda "Hedef komutu" alanı vardır. Komutu sen yazdığın için her seferinde onay sorulmaz; engelli komutlar yine çalışmaz. Komut yalnızca verdiğin şeyi denetler: model testi değiştirerek de geçirebilir, düzenleme kartlarına bakmayı bırakma.

Oturum başına token bütçesi `--token-budget` ile verilir (env `AGENTD_TOKEN_BUDGET`, 0: sınırsız). Vermezsen yalnızca yerel model kullanılırken 200000, uzak bir modele gidebilen oturumda 100000'dir: yerelde token ücretsizdir, bedeli süredir ve bellek kullanımını değiştirmez. Her çağrıda sağlayıcının bildirdiği ile yerel tahminin büyüğü sayılır; bir sonraki çağrı bütçeyi aşacaksa yapılmaz ve oturum durur (`--resume` ile yeni bütçeyle sürdürülebilir). Bir alt ajan ya da plan görevi en fazla `--subagent-tokens` kadar harcar (varsayılan 30000, en az 3000, env `AGENTD_SUBAGENT_TOKENS`); bu, oturum bütçesini aşamaz, sohbetten başlatılan alt ajan ayrıca kalan bütçenin en fazla %30'unu alır. Sağlayıcı ile tahmin %5'ten fazla ayrışırsa audit'e bir kez `token_usage_drift` yazılır.

`--reasoning-effort none|low|medium|high` (env `AGENTD_REASONING_EFFORT`) düşünme modellerinde akıl yürütme düzeyini isteğe yazar; verilmezse alan gönderilmez ve sunucunun varsayılanı geçerlidir. Ollama'da `none` düşünmeyi kapatır. `qwen3:8b` ile tek satırlık bir düzeltmede düşünme açıkken 6/6, kapalıyken 5/5 başarılı oldu ve kapalı kip yaklaşık 8 kat hızlıydı (ort. 0,8 sn'ye karşı 6,4 sn); ama UTF-8 tersine çevirme gibi düşünce isteyen bir düzeltmede açıkken 3/3, kapalıyken 0/3. Varsayılan (sunucunun kendi ayarı) önerilir.

`read_file` satır başındaki tabları 4 boşluk olarak gösterir; `edit_file` (var olan dosyayı değiştirir ya da yeni dosya oluşturur) boşlukla yazılan girintiyi dosyanın kendi biçimine (tab ya da boşluk) çevirir, onay kartında dosyaya yazılacak hali gösterir. Neden: model gördüğü tabı araç argümanına `\t` yerine çıplak tab olarak yazıyordu; bu geçersiz JSON'u Ollama hata vermeden atıyor ve yanıt boş geliyordu.

Agatha çalışırken dosyaları sen de değiştirebilirsin. Agatha bir düzenlemeden önce dosyayı yeniden okur, başka satırlardaki değişikliklerin kalır. Değiştireceği işleve sen dokunduysan ya da onay kartı açıkken silinecek satırlar değiştiyse hiçbir şey yazmaz, modele dosyayı yeniden okutur. Kabuk komutlarının yaptığı değişiklikler bu denetimden geçmez.

Tüm bayraklar için `./bin/agentd -h`. Testler, gerçek model yerine `httptest` ile senaryo yazılmış sahte bir model kullanır:

```bash
go test ./...
```

**Arka plan işleri.** Geliştirme sunucusu gibi kendiliğinden bitmeyen komutları Agatha arka planda başlatabilir ve çalışmayı sürdürür: sunucuyu açıp ona istek atabilir, çıktısını okuyabilir, durdurabilir. İşin dinlediği adresi Agatha kendisi bulup modele söyler (`lsof` ile); model yanlış bir yerel porta istek gönderirse uyarılır. Onay kartında komutun yanında "(arka planda)" yazar; izin kuralları aynıdır. Aynı anda en çok 4 iş çalışır. Web kokpitinde çalışan işler komut çıktısının üstünde görünür; "Durdur" oturumu kesmeden o işi kapatır. İşler oturum bitince alt süreçleriyle birlikte kapanır, yani sunucu sana açık kalmaz (kokpitte `agentd tui`'den çıkana kadar sürer). Alt ajanlar ve uzak makineler arka planda iş başlatamaz.

## Ne yapacak?

- **ReAct döngüsü:** Düşün → araç çağır → gözlemle. Dosya okuma, hedefli düzenleme (`edit_file`), dizin listeleme ve kalıcı PTY oturumunda komut çalıştırma araçları.
- **Güvenlik önce:** Komutlar salt okunur / onay gerektiren / engelli olarak sınıflandırılır; dosya erişimi çalışma dizinine hapsedilir (workspace root jail); LLM'e giden bağlamda gizli bilgiler maskelenir; tüm araç çağrıları ve onaylar audit loguna yazılır.
- **Hibrit model yönlendirme:** Basit adımlar yerel Ollama'da, zor adımlar bulut modellerde (Anthropic, OpenAI uyumlu API'ler); ardışık hatalarda buluta yükseltme ve token bütçesi.
- **Bağlam yönetimi:** Uzun çıktıları kırpma, bağlam %75 dolduğunda otomatik sıkıştırma, MCP sunucularından araç yükleme.
- **Çoklu ajan:** Alt ajan delegasyonu, paralel görevler için ayrı `git worktree`, uzman departman rolleri, beyin fırtınası (BRAINSTORM) ve inşa (BUILD) modları, DAG tabanlı görev planı.
- **Arayüzler:** Önce CLI, bölünmüş ekran TUI kokpiti, web kokpiti ve kokpiti kendi penceresinde açan macOS uygulaması.

Kapsam dışı: çok kiracılı bulut SaaS, tarayıcı otomasyonu / RPA.

## Yol haritası

Her faz, kendi eval kapısı geçilmeden bir sonrakine geçmez (ayrıntı: [docs/roadmap.md](docs/roadmap.md)).

| Faz | Odak | Çıkış kapısı |
| --- | --- | --- |
| 1 | Go iskeleti, LLM istemcisi, minimal ReAct döngüsü, dosya araçları ve jail | E01 |
| 2 | PTY daemon, komut izin motoru, `edit_file`, redaksiyon, SQLite kalıcılık, audit | E02–E06 |
| 3 | Çıktı kırpma, otomatik sıkıştırma, MCP istemcisi | E07–E08 |
| 4 | Alt ajanlar, git worktree, DAG planlayıcı, konsey modu, TUI | E09 |
| 5 | Uzak SSH düğüm havuzu, akıllı model yönlendirici | E10 |
| 6 | Web kokpiti, eklentiler, tek ikili paketleme, canlı model eval'leri | E01–E10 |

## Belgeler

Tüm tasarım belgeleri [`docs/`](docs/) altında; okuma sırası için [docs/README.md](docs/README.md) dosyasına bakın. Başlangıç için:

- [Sistem mimarisi](docs/architecture/01-system-architecture.md)
- [Güvenlik politikası ve araç sözleşmeleri](docs/architecture/02-security-and-tool-contracts.md)
- [Ürün davranışı ve eval planı](docs/specs/product-behavior-and-eval-plan.md)
- [Faz 1 — Go iskeleti ve minimal ReAct döngüsü](docs/phases/phase-1-core-react.md)

[`docs/_archive/`](docs/_archive/) altındaki .docx ve .xlsx dosyaları belgelerin ilk kaynağıdır ve artık güncellenmemektedir; güncel kaynak Markdown belgeleridir.

## Lisans

[MIT](LICENSE)
