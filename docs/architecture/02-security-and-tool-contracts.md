# Güvenlik Politikası ve Araç Sözleşmeleri (Tool Contracts)

Bu doküman, ajanların işletim sistemi üzerinde güvenli biçimde çalışması için uygulanacak izin kurallarını ve araç giriş/çıkış şemalarını tanımlar.

### 1. Komut İzin Politikası (Permission Engine)

Ajan tarafından üretilen her `bash_exec` çağrısı çalıştırılmadan önce ayrıştırılır (Faz 2'de argv token analizi, sonrasında AST) ve aşağıdaki 3 katmandan birine atanır. Kabuk metakarakteri (`;`, `&&`, `|`, `>`, `$()`, tırnak vb.) içeren komutlar allowlist'te olsa bile otomatik izin almaz, onaya düşer. Allowlist komutları yan etkili bayraklarla (`find -delete`, `git branch -D`, `tail -f`) çağrıldığında da onay gerekir.

#### A. Otomatik İzinli (Allowlist — Onay Gerektirmez)

Salt okunur ve sistem durumunu değiştirmeyen komutlar:

- Dosya inceleme: `ls`, `cat`, `head`, `tail`, `find`, `grep`, `rg`, `wc`, `file`, `stat`
- Git okuma: `git status`, `git log`, `git diff`, `git branch`, `git show`
- Sistem bilgisi: `pwd`, `whoami`, `uname`, `df`, `free`, `ps`
#### B. Kullanıcı Onayı Gerektiren (Ask — `WAITING_APPROVAL`)

Dosya sistemini, bağımlılıkları veya uzak depoları değiştiren işlemler:

- Dosya/dizin işlemleri: `mkdir`, `cp`, `mv`, `touch`, `chmod`, tekil dosya `rm`
- Git yazma işlemleri: `git add`, `git commit`, `git push`, `git checkout`, `git worktree`
- Paket ve derleme yöneticileri: `go build`, `go test`, `npm install`, `pip install`, `docker compose`
- Ağ istekleri: `curl`, `wget`, `ssh`
#### C. Kesin Engelli (Denylist — Otomatik Reddedilir)

Geri döndürülemez hasar veya veri sızıntısı riski taşıyan kalıplar:

- Yıkıcı silme: `rm -rf /`, `rm -rf ~`, `rm -rf *`, `mkfs`, `dd if=`
- Hassas dosya okuma/sızdırma: `.env`, `~/.ssh/id_*`, `/etc/shadow` içeriklerini dış ağa gönderen komutlar
- Yetki yükseltme: İzin verilmemiş `sudo`, `su`, `chown root`
### 2. Temel Araç Sözleşmeleri (JSON Schema Özeti)

#### `bash_exec`

- **Girdi:**
  - `command` (string, zorunlu): Çalıştırılacak shell komutu.
  - `timeout_sec` (integer, varsayılan: `30`, maksimum: `300`): Komut zaman aşımı.
  - `workdir` (string, opsiyonel): Hedef çalışma dizini.
  - `background` (boolean, opsiyonel): Komut ayrı bir süreç grubunda başlar, 2 saniye sonra iş numarası döner. Yalnızca ana oturumda vardır; izin ve onay kuralları aynıdır. Kabuğun ortam değişkenleri geçmez, sırlar yine ayıklanır. Test sonucu sayılmaz.
- **Çıktı:** `exit_code`, `stdout` (kırpılmış), `stderr`, `truncated` (boolean), `full_log_path` (kırpıldıysa tam kayıt yolu).
#### `background_job`

- **Girdi:** `id` (boşsa işler listelenir), `action` (`output` | `stop`), `wait_sec` (en çok 60; yeni çıktı ya da bitiş beklenir).
- **Çıktı:** Komut, durum ve son 64 KB çıktı.
- **Onay:** İstemez; yalnızca bu oturumda onayla başlatılmış işlere dokunur. Aynı anda en çok 4 iş çalışır. Oturum kapanınca bütün işler alt süreçleriyle durdurulur (`SIGTERM`, 2 saniye sonra `SIGKILL`).
- **Kullanıcı:** Kokpitten durdurabilir (`stop_job`); model bunu işin durumunda görür ve yeniden başlatmaması söylenir.

#### `read_file`

- **Girdi:**
  - `path` (string, zorunlu): Workspace root'a göre göreli yol. Mutlak yol yalnızca çözümlendikten sonra root içinde kalıyorsa kabul edilir.
  - `start_line` (integer, opsiyonel): Başlangıç satırı (1-tabanlı).
  - `end_line` (integer, opsiyonel): Bitiş satırı.
- **Çıktı:** Satır numaraları eklenmiş metin içeriği ve toplam satır sayısı.
- **Sayfa:** Bir okuma en fazla 190 satır ve yaklaşık 7,6 KB gösterir; motorun kırpma eşiğinin altındadır, yani okunan metnin ortası hiç atılmaz. Devamı varsa not, sıradaki `start_line` değerini verir.
- **Dar aralık:** Dosya bir sayfaya sığıyorsa istenen aralık ne olursa olsun bütünü gösterilir. Sığmıyorsa 100 satırdan dar aralık iki yana 100 satıra büyütülür. `end_line`, `start_line`'dan küçükse yok sayılır. Neden: küçük modeller görmedikleri dosyadan 10 satır isteyip aradıkları işlevi bulamıyordu.
#### `edit_file`

- **Girdi:**
  - `path` (string, zorunlu): Düzenlenecek dosya yolu.
  - `old_text` (string, zorunlu): Dosyada birebir eşleşmesi gereken mevcut kod bloğu; yeni dosya için boş.
  - `new_text` (string, zorunlu): Yerine yazılacak yeni kod bloğu.
  - `append` (boolean, isteğe bağlı): `new_text`'i dosyanın sonuna ekle.
- **Kural:** `old_text` dosyada tam olarak 1 kez geçmiyorsa işlem reddedilir ve ajana bağlam satırlarını genişletmesi bildirilir. Metin bulunamadıysa hata, dosyadan ayrıldığı ilk satırı ve oradaki gerçek satırları gösterir (en fazla 30 satır).
- **Sona ekleme:** `append: true` ve boş `old_text` ile `new_text` var olan dosyanın sonuna eklenir; bir tanımdan önce boş satır bırakılır. Onay kartı `edit_file sonuna ekle <yol>` yazar. Aynı metin dosyada zaten varsa reddedilir, böylece yinelenen çağrı kodu ikinci kez eklemez. `package` satırıyla başlayan bir metin, var olan Go dosyasına eklenmez. Dosyada zaten tanımlı bir Go fonksiyonu ya da tipi de eklenmez. `append` ile gelen `old_text`, yeni bir tanım eklenirken yalnızca yeri tarif ediyorsa yok sayılır; değiştirme isteği olabilecekse düzenleme reddedilir. Dosya yoksa oluşturulur.
- **Bütün dosyayı yeniden gönderme:** `new_text` bütün bir Go dosyasıysa ve `old_text` dosyanın yalnızca bir parçasıysa eski içerik altta kalır, aynı tanımlar iki kez oluşurdu. Böyle bir düzenleme reddedilir; hata iki hali karşılaştırıp yalnızca değişen satırları `old_text` olarak gösterir (en fazla 30 satır). `old_text` dosyanın tamamıysa düzenleme yapılır.
- **Yeni dosya:** `old_text` boş verilirse `new_text` içeriğiyle yeni bir dosya oluşturulur; eksik klasörler de açılır. `package` satırı olmayan yeni bir Go dosyası reddedilir; hata dizindeki paketin adını verir. Onay kartı `edit_file yeni dosya <yol>` yazar. Var olan, dolu bir dosyanın üzerine yazılmaz. Üst klasörler de root içine hapsedilir; hedefi olmayan sembolik link reddedilir.
- **Sahte git deposu:** Ajanın kabuğunda `safe.bareRepository=explicit` ayarlıdır (git 2.38+). Yoksa `HEAD` ve `config` dosyaları oluşturularak kurulan bir depoda, onaysız çalışan `git status` config'teki komutu çalıştırırdı.
- **`.git`:** `.git` içindeki dosyalar düzenlenemez, oluşturulamaz; sonraki git komutlarına kod çalıştırtabilirler.
- **Yol hatası:** Var olmayan bir yolun baştaki klasörleri atılınca workspace içinde bir yol bulunuyorsa hata onu önerir (ör. `modul/paket` → `paket`).
### 3. Alt Ajan (Sub-Agent) Görev Sözleşmesi

Ana ajan (`orchestrator`) karmaşık veya çok adımlı bir alt görev başlattığında alt ajana şu kısıtlarla izole bir oturum açar:

- **Maksimum Adım (Max Turns):** 15 döngü.
- **Yetki Profili:** Yalnızca `read-only` (araştırma/analiz alt ajanı) veya `workspace-write` (kodlama alt ajanı).
- **Dönüş Formatı:** Alt ajan tüm ara loglarını kendi bağlamında bırakır; ana ajana yalnızca `status` (`success`/`failed`), `summary` (en fazla 5 madde) ve `modified_files` listesini döner.

**Uygulanan kısım (Faz 4a, `read-only`):** `spawn_subagent` aracı (`task`, `profile`) bir alt ajanı çalıştırır ve bitmesini bekler. Varsayılan profil `read-only`'dir.

- Alt ajanın yalnızca `read_file` ve `list_dir` araçları vardır; komut çalıştıramaz, MCP araçlarını kullanamaz ve alt ajan başlatamaz. Bu yüzden onay istenmez.
- Ana konuşmayı ve proje hafızasını görmez; görev metni ile `AGENT.md` notlarını alır.
- Rapora motorun saydığı `files_read` eklenir (modelin beyanı değildir). Hiç dosya okumadan ya da açılmamış bir dosyayı anlatarak yazılan rapor bir kez geri çevrilir. Yine dosya okunmadıysa rapor atılır ve `failed` sayılır; açılmamış dosyalar kaldıysa `cited_but_not_read` alanında ana ajana bildirilir.
- Harcadığı token ana oturumun bütçesinden düşer. Kalan pay 3000 token'ın altındaysa başlatılmaz.
- Oturumu `parent_session_id` ile ana oturuma bağlıdır, `agentd sessions` listesinde görünmez ve tek başına sürdürülemez.
- `--no-subagents` aracı kapatır.

**Uygulanan kısım (Faz 4b-1, `workspace-write`):** Yalnızca yazılabilir bir oturumda ve git deposunda sunulur.

- Alt ajan, workspace'in o anki halinden (commit'lenmemiş değişiklikler dahil) açılan `.agent-worktrees/<id>/tree` worktree'sinde çalışır; kullanıcının dalı, index'i ve dosyaları değişmez. Depo hook'ları çalıştırılmaz. `.gitignore`'daki dosyalar (ör. `node_modules`) kopyada yoktur.
- Araçları `read_file`, `list_dir`, `edit_file` ve `bash_exec`'tir. Kendi kopyasındaki düzenlemeler onay istemez. Salt okunur olmayan komutlar onay ister: worktree bir sandbox değildir, komut kullanıcının makinesinde çalışır. Kart, alt ajanın o ana kadarki farkını da gösterir ve oturum boyu izin verilemez. Komutla aynı adımdaki düzenlemeler de karta girer.
- Bitince worktree silinir, sonuç `refs/agentd/subagents/<oturum>/<id>` referansına yazılır. Rapora git'in gördüğü `modified_files`, `change_id` ve varsa `unverified` (testler düştü ya da değişiklik test edilmedi) eklenir; kart da bunu gösterir. Hiçbir şey değiştirmeden ya da test etmeden biten alt ajan bir kez geri çevrilir.
- Sonuç workspace'e yalnızca `apply_subagent_changes` (`change_id`) ile ve kullanıcı farkı onaylarsa geçer; öncesinde checkpoint alınır. Araç, oturumda uygulanabilecek bir sonuç oluşana kadar modele sunulmaz. Alt ajan başladıktan sonra değişmiş ya da `.gitignore`'da olan bir dosyayı ezecekse `CONFLICT` döner ve hiçbir şey yazılmaz.
- Uygulanmamış bir sonuç varken verilen nihai cevap bir kez sorgulanır, sürerse kullanıcı uyarılır. Kullanıcı reddettiyse karar verilmiş sayılır.
- Adım sınırı ya da hata nedeniyle yarım kalan sonuç da kaydedilir; kartta yarım kaldığı yazar.
- Alt ajan onay beklerken süre dolarsa ana oturum da duraklar; alt ajanın yarım işi atılır.

**Uygulanan kısım (Faz 4b-2, paralel alt ajanlar):** Aynı adımda art arda gelen `spawn_subagent` çağrıları aynı anda çalışır (en fazla 3; fazlası yer açılınca başlar). Diğer araç çağrıları sıralıdır; araya giren bir çağrı grubu böler.

- Aynı adımda bir düzenleme doğrulamadan geçemezse (ör. `old_text` bulunamadı; dosyaya dokunulmamıştır) yalnızca aynı dosyanın sonraki düzenlemeleri ve sonraki komutlar iptal edilir; başka dosyaların düzenlemeleri sürer. Reddedilen, engellenen ya da çalışırken bozulan bir değişiklik sonrakilerin tümünü iptal eder; dosya yazımı bozulursa adım geri alınır.
- Adım sınırı verilmemişse 15'tir; son 5 adımda bir dosya değiştiyse 5'er adım uzar, en çok 45'e kadar (`step_limit` audit olayı). `--max-steps` ile verilen sınır uzatılmaz. Token bütçesi ayrıca geçerlidir.
- Kökteki `go.mod`'un modül adıyla başlayan bir yol (`uzun/aralik/a.go`), o adda bir klasör yoksa dosya araçlarında workspace yoluna (`aralik/a.go`) çevrilir ve modele bildirilir. Çevirme; rol yetkisi, kilitli sözleşme ve onay kartından önce yapılır.
- `read_file` var olmayan bir dosya için aynı adlı dosyaların yolunu, yoksa klasöründeki dosyaların adlarını hatada gösterir. Gizli klasörlere, `vendor` ve `node_modules`'a bakılmaz, sembolik linkler izlenmez.
- `edit_file`'da `old_text` tutmazsa hata, istenen fonksiyonun dosyadaki gerçek satırlarını gösterir.
- `edit_file`'da `old_text` ve `new_text` aynı Go işlevinin ya da tipinin tamamıysa ve `old_text`'in yalnızca ilk satırı tutuyorsa tanımın tamamı değiştirilir. Tanım en fazla 30 satır olmalıdır. Onay kartı gerçek farkı gösterir, silinen satırlar sonuçta modele de gösterilir. Yeni hal dosyadakiyle aynıysa düzenleme reddedilir.
- **Bayat dosya koruması:** araçlar modelin her dosyayı en son hangi haliyle gördüğünü (özetini) tutar. Dosya o zamandan beri değiştiyse tanımın tamamını değiştiren bu yol ve aşağıdaki parça kuralı kapanır; hata modele dosyayı yeniden okumasını söyler. Sürdürülen oturumda, henüz yeniden okunmamış dosyalar da böyle sayılır. Silinecek metin onay kartında gösterilenden farklılaştıysa ya da dosya yazma anında değiştiyse `FILE_CHANGED` döner ve hiçbir şey yazılmaz. Birebir tutan küçük düzenlemeler, dosyanın başka yeri değişmiş olsa da uygulanır. Kabuk komutlarının yazdıkları bu denetimin dışındadır.
- Satır ekleyen bir düzenlemede `old_text` birden çok yere uyuyorsa ya da var olan dosya için boşsa hata `append` seçeneğini önerir. Ölçümde yerel modeller dosyanın sonuna ekleme yaparken yalnızca `}` gönderip takıldı; dosyanın son satırları hazır verilince de onları yanlış kopyaladı. Yer tahmin edilip düzenleme kendiliğinden yapılmaz.
- `old_text` yalnızca boş satırlarda ayrılıyorsa ya da satır sonları yerine `\n` karakterleri yazılmışsa düzenleme yine yapılır; metin dosyada tek bir yere uymalıdır ve kart gerçek farkı gösterir. Kaçışlı metinde kaçışsız bir tırnak varsa (oradaki `\n` bir dizginin parçası olabilir) tahmin yürütülmez, modele açıklayıcı hata döner.
- `edit_file` yazımı doğru olan bir Go dosyasını derlenmez hale getiren değişikliği (yazım hatası ya da ikinci kez yapılan bir tanım) onaya sunmadan reddeder. `new_text` tek bir işlevin ya da tipin tamamı, `old_text` ise dosyadaki aynı tanımın bir parçasıysa reddetmek yerine tanımın tamamı değiştirilir; onay kartı gerçek farkı gösterir, sonuç da bunu modele söyler. Zaten bozuk bir dosya düzenlenebilir ve yeni bir dosya bozuk da olsa yazılır; hatalı satırlar modele ve onay kartına yazılır. Tip hataları denetlenmez.
- `edit_file` var olmayan bir Go dosyasında bir tanımı değiştirmek isterse hata, tanımın aynı klasördeki gerçek dosyasını ve satırını gösterir. Aynı pakette başka bir dosyada duran bir işlevi, metodu ya da tipi ikinci kez tanımlayan düzenleme ve yeni dosya reddedilir. Derleme koşullu dosyalar (`x_linux.go`, `//go:build`) ve kendi `main`'i olan ayrı programlar bunun dışındadır. Sabitler ve değişkenler denetlenmez.
- Aynı dosyada araya başarılı bir düzenleme girmeden 4 düzenleme başarısız olursa oturum durur (`ErrNoProgress`); bu kural ana oturumda da geçerlidir.
- Yazan alt ajan hiç dosya okumamış ve değiştirmemişse raporu atılır (`status: failed`).
- Raporlar, bitiş sırasıyla değil çağrı sırasıyla döner ve kaydedilir.
- Her birine `min(30000, kalan × 0,30)` token ayrılır (30000 varsayılandır, `--subagent-tokens` ile değişir); aynı anda ayrılanların toplamı ana oturumun kalanını aşamaz.
- Onay kartları tek tek gösterilir ve alt ajanın kimliği ile görevini yazar. Sıra beklemek onay süresinden sayılmaz.
- Yazan alt ajanların her biri ayrı worktree'dedir. Aynı dosyayı farklı değiştirmişlerse ikinci sonuç `CONFLICT` ile reddedilir.
- Biri onay beklerken süre dolarsa sürenler durdurulur ve oturum duraklar; bitmiş olanların raporu korunur.
- Çökmüş bir oturumdan kalan worktree 24 saat sonra, sahibi olan süreç ölmüşse silinir. Sonuç referansları checkpoint'ler gibi 7 gün saklanır.
### 4. Hassas Veri Redaksiyonu (Outgoing Context Redaction)

Komut denylist'ine ek olarak, `read_file` veya `bash_exec` çıktıları LLM'e gönderilmeden önce çalışan çift yönlü regex/entropi redaksiyon filtresi uygulanır:

- Hassas veri kalıpları (`.env` değişkenleri, API anahtarları, Bearer token'lar, `~/.ssh/id_*` özel anahtar blokları) tespit edilerek `[REDACTED_SECRET]` etiketi ile maskelenir.
- Çok satırlı gizli anahtar bloklarını (`-----BEGIN ... PRIVATE KEY-----`) yakalamak için satır-bazlı scanner yerine minimum 4KB kayan blok tamponu (sliding block buffer) ve DOTALL regex kullanılır; `-----BEGIN` tetikleyicisi görüldüğünde blok moduna geçilerek tüm anahtar bloğu tek parça maskelenir.
  - **Uygulama notu (Faz 4e):** Bu kural modele giden bütün çıktıda DOTALL regex ile uygulanır. Yalnızca ekrana giden canlı çıktı (`redact.Stream`) tamamlanan satırlarla maskelenir; `-----BEGIN` görülünce END satırına kadar her şey gizlenir, 64 KB'ı aşan satır gösterilmez.
### 5. Prompt Injection Savunması ve Veri/Talimat Ayrımı

Repo dosyaları, web çıktıları, MCP araç yanıtları ve terminal logları "güvenilmez veri (untrusted data)" kabul edilir.

- Tüm harici veriler LLM bağlamına `<untrusted_tool_output tool="..." source="...">...</untrusted_tool_output>` zarfı içinde sunulur.
- Sistem prompt'unda bu blokların içindeki hiçbir metnin sistem talimatı olarak yorumlanmayacağı kuralı kilitlenir.
- Zarfı yalnızca motor üretir. Model nihai cevabında kendi yazdığı bir zarf gönderirse cevap reddedilir ve geçmişe eklenmez; ikinci kez yaparsa oturum hatayla biter (`fabricated_output`).

#### Sonucun doğrulanması

Motor, `bash_exec` ile çalışan test komutlarının (`go test`, `npm test`, `pytest` …) sonucunu izler. Son testler düşerken ya da son testten sonra dosya değişmişken gelen nihai cevap bir kez sorgulanır (`unverified_answer`). Sorun sürerse cevap `DOĞRULANMADI` uyarısıyla gösterilir ve denetim kaydına `unverified` yazılır; yalnızca rapor istenmiş olabileceği için çıkış kodu değişmez.

- Düşen bir test ancak aynı ya da daha geniş bir koşu geçince düşmüş sayılmaktan çıkar. `| tail` gibi çıkış kodunu gizleyen bir komutun başarısı kanıt sayılmaz.
- Testler düşerken sorulan bu soruyu, tanımlıysa güçlü model yanıtlar ve iş testler geçene kadar onda kalır; yalnızca rapor istendiyse raporu da o yazar.
- Bu soru kullanıcının isteğini aynen tekrarlar. Model yine de testler düşerken bırakırsa işe döndürülür (`gave_up`); bunun için bu istekte bir testin düşmüş ya da bir düzenlemenin denenmiş olması yeter. Yalnızca rapor istendiyse model raporunu yineler (bir model çağrısı fazladan harcanır).
- Döndürme istek başına en çok üç kezdir ve her yenisi, öncekinden sonra bir dosyanın değişmiş olmasını gerektirir: ilerleyen iş sürer, takılan oturum biter. Kullanıcı son düzenlemeyi reddettiyse, oturum salt okunursa ya da adım hakkı kalmadıysa yapılmaz. Hedefi her turda yineleme ve tur sayısını sınırlama fikri [DeepSeek Harness](https://github.com/deepseek-ai/deepseek-harness)'in (MIT) `goal-round-driver` paketinden alındı; kod alınmadı.
- Kullanıcı test komutunu reddettiyse model yeniden zorlanmaz, ama uyarı kalır.
- Dosyalar değiştiği halde oturumda sonucu görülen hiçbir test yoksa cevap yine bir kez sorgulanır ve uyarıyla gösterilir. Yalnızca belge (`.md`, `.markdown`, `.rst`, `.adoc`) değiştiren ya da değişikliği geri alınan adımlar sayılmaz. Bu kural `edit_file` ve `apply_subagent_changes` ile yapılan değişiklikleri görür; kabuk komutlarının değiştirdiği dosyaları görmez.
- Durum, `--resume` ile sürdürülen oturumda konuşma geçmişinden yeniden kurulur.
### 6. Workspace Root Jail (Path Traversal Koruması) ve Mutating Rollback

Dosya erişimi ve geri alma mekanizmaları için aşağıdaki güvenlik standartları uygulanır:

- `read_file` ve `edit_file` araçları `filepath.EvalSymlinks` ve `filepath.Rel` ile proje çalışma dizini (workspace root) içine hapsedilir; root dışına çıkan sembolik linkler ve mutlak yollar reddedilir (`PERMISSION_DENIED`).
- Çoklu dosya değişikliklerinden önce otomatik `git stash` / hafif checkpoint alınarak geri alma (rollback) olanağı sağlanır.
- **İki-Fazlı Tutarlılık (2-Phase Consistency) Kuralı:** `edit_file` ve mutating araçlarda önce checkpoint alınır ve dosya diske atomik yazılır, ardından SQLite `tool_calls` kaydı işlenir. DB yazımı başarısız olursa dosya değişikliği otomatik checkpoint rollback ile geri alınır ve JSON audit log dosyasına `db_write_failed` olayı yazılır.
- Çoklu dosya (batch) düzenlemelerinde atomiklik; dosya başına `.tmp + rename` ve batch başında alınan izole git checkpoint (`refs/agentd/checkpoints/<session_id>/<ts>`) kombinasyonuyla sağlanır — herhangi bir dosya yazımı veya DB kaydı başarısız olursa tüm batch checkpoint'e geri alınır (rollback). Bir kabuk komutunun sıfırdan farklı çıkış kodu (ör. kırmızı test) dosya yazımı hatası sayılmaz ve geri almayı tetiklemez.
- **Checkpoint mekanizması:** Checkpoint, kullanıcının çalışma ağacına, index'ine ve stash'ine dokunmadan, geçici bir index (`GIT_INDEX_FILE`) ile workspace'in o anki hali ağaca yazılıp bir commit nesnesine sarılarak alınır; yalnızca değişiklik içeren adımlardan önce alınır. `.gitignore`'daki dosyalar checkpoint'e girmez ve geri yüklenmez. Workspace bir git deposunda değilse checkpoint ve geri alma kapalıdır. Kullanıcı `agentd checkpoints` ile listeleyip `agentd rollback <ref>` ile dönebilir; dönmeden önce mevcut hal de yedeklenir.
- **Checkpoint Retention Kuralı:** 7 günü aşan checkpoint referansları (`refs/agentd/checkpoints/...`) her oturum başında otomatik prune edilerek disk şişmesi önlenir. Oturum bitince hemen silinmezler; aksi halde kullanıcı oturumdan sonra `agentd rollback` ile geri dönemezdi.
### 7. Denetim Kaydı (Audit Log) ve Hata Taksonomisi

Sistem içi izleme ve hata yönetimi aşağıdaki esaslara göre yürütülür:

- **Audit Log:** Her araç çağrısı, onay kararı (Approve/Deny/Edit/Session-Allow), harcanan token ve model bilgisi zaman damgalı yapılandırılmış JSON audit log (`internal/audit`) ve SQLite tablosuna kaydedilir.
- **Hata Taksonomisi:** Modele dönen hatalar `RETRYABLE`, `FATAL`, `PERMISSION_DENIED`, `INVALID_ARGS` (JSON repair loop için) şeklinde sınıflandırılır.
- **Token Sayım Otoritesi Kuralı:** LLM sağlayıcısı `usage` nesnesi döndürüyorsa o değer, döndürmüyorsa `chars/4` tahmini kullanılır; audit kaydına `token_count_source` (`provider` | `estimate`) alanı eklenir ve bütçe aşımı kesintilerinde `provider` değeri otorite kabul edilir. Ayrıca mutating araçlarda retry güvenliği için `idempotency_key` parametresi kullanılır.
- **Token Bütçe Güvenli Taraf Kuralı:** Sağlayıcı `usage` döndürdüğünde yerel `chars/4` tahmini ile fark %5'i aşarsa audit loga `token_usage_drift` uyarısı düşülür; bütçe zorlaması (enforcement) güvenli taraf olarak `max(provider_tokens, estimated_tokens)` üzerinden uygulanır.
- **Alt Ajan Dinamik Bütçe Rezervasyonu:** Alt ajan token bütçesi (`min(30000, parent_remaining_tokens * 0.30)`) alt ajan başlatıldığı anda anlık görüntü (snapshot) olarak hesaplanır ve alt ajan çalışırken ana ajanın tüketiminden etkilenmeden deterministik sabit kalır.
### 8. Test Piramidi ve Eval Harness Stratejisi

Sistemin doğrulanması ve regresyon takibi için aşağıdaki test katmanları kurgulanmıştır:

- `httptest` tabanlı sahte LLM sunucusu (scripted fake model) ile ReAct döngüsü testleri.
- İzin motoru için tablo-tabanlı (table-driven) Go birim testleri.
- PTY golden-file çıktı testleri.
- Regresyon ölçümü ve sistem başarısı takibi için Eval Harness yaklaşımı.
