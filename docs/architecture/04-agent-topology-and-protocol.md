# Çoklu Ajan Departman Topolojisi ve İletişim Protokolü

> **Uygulama notu (Faz 4f):** Roller plan görevlerine verilir (`internal/planner/roles.go`, yetkileri `internal/engine/roles.go`). Aşağıdaki metin ve iskelet ilk tasarımdır; farklar:
>
> - Göreve verilebilen roller: `architect`, `researcher`, `backend`, `frontend`, `reviewer`, `devops`, `writer`. Müdür ayrı bir ajan değildir: planı yazan model ve planı yürüten motordur. Sohbetten başlatılan alt ajanın (`spawn_subagent`) rolü yoktur.
> - Yetkileri talimat değil kod sağlar. `researcher` ve `reviewer` salt okur. `architect` (belgeler, `.proto`, `.graphql`, `docs/` altındaki şemalar) ve `writer` (belgeler) kabuk kullanamaz, yalnızca kendi dosyalarını yazar. `backend` ve `frontend` kod yazar ve test çalıştırır; ikisinin dizinleri birbirinden ayrılmaz. `devops` kendi kopyasında komut çalıştırır, dosyaları atılır, yalnızca raporu kalır. Araç engeline ek olarak, alt ajan bitince değişen dosyalar yeniden denetlenir; alan dışına çıkan iş atılır ve görev `FAILED` olur.
> - Tek otorite kuralı: mimarın bitirdiği dosyalar kilitlidir, başka bir rol değiştiremez.
> - `reviewer` ve `devops` `VERDICT: APPROVED` ya da `VERDICT: REJECTED` ile cevap verir. Son test komutu düşmüşse model ne derse desin sonuç rettir. Ret, işi yapan görevleri bulgularla geri gönderir; en fazla 2 turdan sonra görev `FAILED` olur ve karar kullanıcıya kalır.
> - Planın sonundaki `devops` görevi, model unutsa da bütün kod görevlerine bağlanır.
> - `writer` bütün diğer görevler bitince çalışır ve yazacağı belgeden başka bir proje dosyası okumadan belge yazamaz; ret, okunabilecek dosyaları adıyla söyler.
> - `TaskArtifact` plandan türetilir (`agentd plan card <id>`); ayrı bir tabloda durmaz. İçerik özeti (hash), süre sınırı ve bulut modele yükseltme yoktur. Rol başına model katmanı Faz 5'teki yönlendiriciye bırakıldı.

## 1. Amaç ve Departman Mimarisi Özeti

Bu doküman, karmaşık yazılım geliştirme süreçlerini tek bir genel amaçlı yapay zeka ajanı yerine, alanında uzmanlaşmış departman rolleri ve bu departmanlar arası köprü katmanlar ile yöneten çoklu ajan orkestrasyon mimarisini tanımlar.

Sistemin temel yaklaşımı, ajanın tek başına devasa bir bağlam (context window) ve geniş yetki kümesiyle çalışmasının yarattığı doğruluk kaybı, yetki ihlali ve yüksek token maliyetlerini engellemektir. Bu doğrultuda mimari şu üç temel sütun üzerine kurulmuştur:

- **Uzmanlaşmış Departman Rolleri:** Her ajan yalnızca tanımlı tek bir sorumluluk alanına sahiptir ve kendisine atanan spesifik görevi icra eder.
- **Departmanlar Arası Köprü Katmanlar:** Departmanlar arası veri transferi ham sohbet geçmişi ile değil, katı şemalar (JSON Schema / OpenAPI / Task Artifacts) üzerinden yürütülür.
- **Katı Araç ve Model Sınırları:** Her departman sadece ihtiyacı olan minimum araç profiline (`none`, `read-only`, `workspace-write`, `infra-exec`) ve maliyet/güvenlik gereksinimine uygun model katmanına (Yerel LLM vs Bulut LLM) erişebilir.
## 2. Temel Departman Rolleri

### Müdür (Orchestrator / Project Manager)

- **Sorumluluk:** Kullanıcı talebini alır, doğrulama adımlarını planlar ve yönlendirilmiş tekilliksiz grafik (DAG - Directed Acyclic Graph) yapısında alt görev ağacı oluşturur. Alt ajanları başlatır ve süreç durumunu yönetir.
- **Yetki & Sınırlar:** Kod okumaz veya yazmaz. Dosya sistemi erişimi yoktur. Yalnızca delegasyon (`spawn_subagent`), süreç durumu takibi (`task_status`) ve kullanıcıyla etkileşim (`ask_user`) araçlarına sahiptir.
### Sistem Mimarı (Architect)

- **Sorumluluk:** Kod yazım safhasından önce veri modellerini, projenin modüler klasör yapısını, API sözleşmelerini (OpenAPI 3.0 / JSON Schema / Go Struct) ve sistemin mimari sınırlarını kilitler.
- **Yetki & Sınırlar:** Yalnızca mimari tasarım ve kontrat dosyalarını üretir. Gerçek uygulama kodu yazmaz.
### Araştırmacı (Researcher)

- **Sorumluluk:** Dış dokümantasyon analizi, kütüphane lisans uygunluğu kontrolü ve teknik fizibilite araştırması yapar.
- **Yetki & Sınırlar:** İnternet erişimi ve salt-okunur belge tarama araçlarına sahiptir. Ana bağlamı (main context) kirletmemek adına yalnızca yapılandırılmış özet raporlar (Research Summary Artifact) döner.
### Backend Geliştirici (Backend Builder)

- **Sorumluluk:** Mimari tarafından kilitlenen API kontratına ve veri modellerine uygun olarak sunucu tarafı mantığını, API uç noktalarını ve veritabanı katmanını geliştirir.
- **Yetki & Sınırlar:** İzole edilmiş bağımsız bir `git worktree` alanında çalışır. Sadece backend dizini için yazma yetkisi vardır.
### Frontend Geliştirici (Frontend Builder)

- **Sorumluluk:** Mimari tarafından belirlenen API kontratlarına tam uyumlu olarak kullanıcı arayüzünü ve istemci tarafı bileşenlerini geliştirir.
- **Yetki & Sınırlar:** Backend geliştiriciden bağımsız, paralel bir `git worktree` alanında çalışır. Sadece frontend dizini için yazma yetkisi vardır.
### Kontrolcü & Güvenlik Denetçisi (Reviewer & Security Gatekeeper)

- **Sorumluluk:** Üretilen kodları birleştirme (merge) öncesinde mimari standartlara, test kapsayıcılığına ve güvenlik politikalarına göre denetler (hardcoded secret, SQL injection, XSS, yetkisiz paket kullanımı).
- **Yetki & Sınırlar:** Salt-okunur koda erişim yetkisi ve static code analysis araçları kullanır. Kodu kendisi düzeltmez; tespit edilen ihlalleri hata ayıklama uzmanına iletir.
### DevOps & Test Runner (Infra & Sandbox Runner)

- **Sorumluluk:** Projenin derlenmesi (`go build`, `npm run build`), birim/entegrasyon testlerinin çalıştırılması, izole konteyner ortamlarının (Docker) yönetimi ve dağıtım süreçlerini yürütür.
- **Yetki & Sınırlar:** İzolasyonlu terminal/sandbox ortamında komut çalıştırma (`infra-exec`) yetkisine sahiptir.
### Yazar / Content Editör (Technical Writer — On-Demand)

- **Sorumluluk:** Süreç tamamlandığında (Post-merge / Release aşaması) tetiklenerek `README.md`, API dokümantasyonu, kullanıcı kılavuzları ve sürüm notlarını (Changelog) oluşturur.
- **Yetki & Sınırlar:** Yalnızca görev başarıyla sonlandığında devreye girer. Sadece dokümantasyon dosyalarına yazma erişimi bulunur.
## 3. Departmanlar Arası Köprü (Ara) Katmanlar

### API & Kontrat Hakemi (Backend <-> Frontend Arası)

Paralel geliştirme başlamadan önce devreye giren bu katman, her iki tarafın üzerinde uzlaştığı ortak `JSON Schema`, `TypeScript Interface` ve `Go Struct` tanımlarını kilit altına alır.

```json
{
  "contract_id": "api-v1-user-auth",
  "status": "LOCKED",
  "endpoints": [
    {
      "path": "/api/v1/login",
      "method": "POST",
      "request_schema": "schemas/auth_request.json",
      "response_schema": "schemas/auth_response.json"
    }
  ]
}
```

Backend ve Frontend ajanları yalnızca bu kontrata sadık kalarak kendi `git worktree` ortamlarında birbirlerini beklemeden paralel kod yazabilirler.

### Bağlam & Hafıza Sıkıştırıcı (Task Artifact Protocol)

Ajanlar arasında binlerce satırlık ham sohbet geçmişinin iletilmesi token şişmesine ve ajanın odak kaybına (hallucination) yol açar. Bu katman, departman değişimlerinde iletişimi standartlaştırılmış `TaskArtifact` yapısıyla yürütür.

```
# TASK ARTIFACT: ARCH-2024-08
- Sender: System Architect
- Receiver: Backend Builder
- Status: READY_FOR_DEV
- Key Decisions:
  1. PostgreSQL with GORM selected for data layer.
  2. JWT payload schema locked in `docs/schemas/jwt.json`.
- Blockers: None
```

### Hata Ayıklama ve Kurtarma Uzmanı (Escalation Protocol)

Kontrolcü veya Test Runner aşamasında bir hata tespit edildiğinde ham loglar geliştirici ajana iletilmez. Hata Ayıklama Uzmanı logları analiz eder; ilgili dosya, satır numarası ve kök nedeni belirleyerek minimal bir iyileştirme talimatı üretir.

- **Derecelendirme (Escalation) Kuralı:** Eğer yerel model (Local LLM) ile çalışan geliştirici ajan aynı hatayı 2 kez üst üste çözemezse, görev otomatik olarak daha yüksek akıl yürütme kapasitesine sahip Bulut Model (Cloud LLM) katmanına yükseltilir.
## 4. Departman İletişim Akış Şeması

```
+---------+---------+
|     KULLANICI     |
+---------+---------+
          |
          v
+---------+---------+
|      MÜDÜR        | <--- (Talebi DAG Görev Ağacına Böler)
+---------+---------+
          |
          v
+---------+---------+
|    ARAŞTIRMACI    | <--- (Dış Dokümantasyon & Lisans Analizi)
+---------+---------+
          |
          v
+---------+---------+
|   SİSTEM MİMARI   | <--- (Veri Modeli & API Kontrat Kilidi)
+---------+---------+
          |
          +-----------------------------------+
          |                                   |
          v                                   v
+---------+---------+               +---------+---------+
| BACKEND BUILDER   |               | FRONTEND BUILDER  |
| (Git Worktree A)  |               | (Git Worktree B)  |
+---------+---------+               +---------+---------+
          |                                   |
          +-----------------+-----------------+
                            |
                            v
                +-----------+-----------+
                |   ENTEGRASYON &       |
                |   KONTROLCÜ DENETİMİ  |
                +-----------+-----------+
                            |
                            v
                +-----------+-----------+
                |    DEVOPS & TEST      |
                |    RUNNER (SANDBOX)   |
                +-----------+-----------+
                            |
                            v
                +-----------+-----------+
                |   YAZAR / EDITÖR      | <--- (Release & Dokümantasyon)
                +-----------------------+
```

## 5. Departman Bazlı Model ve Araç Sınırları Özeti

Aşağıdaki tablo, her departman rolünün güvenlik ilkeleri gereği hangi araç profili ile yetkilendirildiğini ve maliyet/performans optimizasyonu için hangi model katmanını kullandığını göstermektedir.

| Departman Rolü | Araç Profili | Model Katmanı | Çalışma Alanı / Erişim Sınırı |
| --- | --- | --- | --- |
| **Müdür (Orchestrator)** | `none (Sadece spawn/status)` | Bulut LLM (Yüksek Akıl Yürütme) | Kod ve dosya sistemine erişim yok |
| **Sistem Mimarı** | `workspace-write (Sadece .json/.md)` | Bulut LLM (Geniş Bağlam) | `docs/schemas/`, `architecture/` |
| **Araştırmacı** | `read-only + Web Search` | Yerel LLM / Hızlı Bulut LLM | Salt-okunur web & yerel dokümanlar |
| **Backend Geliştirici** | `workspace-write` | Yerel LLM (Kod Modeli) | `src/backend/` (İzole Worktree) |
| **Frontend Geliştirici** | `workspace-write` | Yerel LLM (Kod Modeli) | `src/frontend/` (İzole Worktree) |
| **Kontrolcü & Güvenlik** | `read-only + Code Analyzer` | Bulut LLM (Güvenlik Odaklı) | Tüm depoya salt-okunur erişim |
| **DevOps & Test Runner** | `infra-exec` | Yerel LLM (Hızlı/Hafif) | Sandbox Docker / Terminal Ortamı |
| **Yazar / Editör** | `workspace-write (Sadece .md)` | Yerel LLM (Metin Odaklı) | `README.md`, `CHANGELOG.md` |

## 6. İki Modlu Çalışma Düzeni: Beyin Fırtınası (BRAINSTORM) ve İnşa (BUILD) Modu

Sistemin esnekliği ve güvenliği için iki farklı çalışma modu tanımlanmıştır:

- **Beyin Fırtınası / Konsey Modu (**`BRAINSTORM`**):** Yazma yetkisi tamamen kapalıdır (`read-only` + karar notu alma). Kullanıcı moderatörlüğünde Müdür, Sistem Mimarı, Araştırmacı ve Kontrolcü ajanları aynı masada tartışır. Kullanıcı doğal dille yön verir. Tartışma sonunda "planı kilitle" komutuyla tüm kararlar `ARCHITECTURE.md`, API kontratları ve DAG görev ağacına derlenir.
- **İnşa / İcra Modu (**`BUILD`**):** Konsey tartışması kapanır; sahneye Backend, Frontend ve DevOps ajanları çıkar. Kilitlenen kontratlar üzerinden paralel `git worktree` dizinlerinde sessiz ve hızlı kodlama yürütülür.
### Beyin Fırtınası Modunu Verimli Tutan 3 Kural

- **Sıralı Tur ve Kısa Konuşma Sınırı:** Her ajan tur başına en fazla 3-4 maddelik somut teknik görüş bildirir; birbirine iltifat veya gereksiz onay cümleleri sistem prompt'unda yasaktır.
- **Şeytanın Avukatı (Kontrolcü):** Sistem Mimarı bir öneri sunduğunda Kontrolcü ajanına tasarımın patlayabileceği veya darboğaza gireceği en az 2 somut risk senaryosu üretme görevi verilir.
- **Karar Defteri (Decision Log):** Kullanıcının onayladığı her karar arka plandaki Bağlam Sıkıştırıcı (Archivist) tarafından yapılandırılmış bir madde olarak Karar Defterine işlenir; böylece uzun tartışmalarda bağlam kaybı yaşanmaz.
### Doğal Konuşma -> Yapılandırılmış Görev Kartı Köprüsü (Intent Parser)

Kullanıcının doğal konuşma tarzındaki ("konuş ve iş yap") girdilerini Müdür aracılığıyla departmanların anlayacağı katı JSON/Markdown görev kartlarına (`TaskArtifact`) çeviren ön katman akışıdır.
