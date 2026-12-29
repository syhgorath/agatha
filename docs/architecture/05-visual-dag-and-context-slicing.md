# Görsel Planlama Ağacı (DAG), Düğüm İçi İzole Sohbet ve Bağlam Dilimleme

Mimari Tasarım ve Go İmplementasyon Spesifikasyonu

## 1. Amaç ve Görsel Planlama Vizyonu

Karmaşık yazılım projelerinin otonom ajan sistemleriyle geliştirilmesi aşamasındaki en kritik zorluk, genişleyen kod tabanı ve sohbet geçmişi nedeniyle ajanın bağlam pencerelerinin dolması ve hedef sapması (context drift) yaşamasıdır. Bu mimari spesifikasyon, projeyi en baştan itibaren adım adım görsel bir Yönlü Doğrusal Olmayan Graf (DAG — Directed Acyclic Graph) olarak planlamayı hedefler.

- **Ağaç Hiyerarşisi:** Kök $\rightarrow$ Dal $\rightarrow$ Yaprak ilişkisinde tüm sorumluluklar küçük, izole edilebilir parçalara bölünür.
- **Görsel Onay Mekanizması:** Kullanıcı, her planlama adımını görsel arayüzden inceleyerek onaylar ve düğümü `LOCKED` durumuna getirir.
- **Zengin Referans Bağlama:** Her yaprağa özel ekran görüntüleri, GitHub depoları, web dokümantasyonu ve örnek kod parçaları referans materyal olarak eklenebilir.
- **İzole Sohbet Alanı (Node-Scoped Chat):** Yaprak düğüm seviyesinde açılan sohbetler, diğer yaprakların veya genel projenin sohbet geçmişini kirletmez. Ajan yalnızca hedef yaprağın bağlamına odaklanır.
```
+-----------------------------------------------------------------------+

|                             PROJE KÖKÜ                                |
|                   (Kök: Sistem Genel Mimarisi)                        |
+-----------------------------------------------------------------------+
                   /                                 \
                  /                                   \
  +-------------------------------+   +-------------------------------+
  |   DAL 1: Frontend Modülü      |   |   DAL 2: Backend Modülü       |
  +-------------------------------+   +-------------------------------+
          |                                   |
  +-------------------------------+   +-------------------------------+
  | YAPRAK 1.1: Auth Arayüzü      |---| YAPRAK 2.1: Auth API & JWT   |
  | (Görsel Tasarım & Formlar)    |   | (Bağımlılık: depends_on)      |
  +-------------------------------+   +-------------------------------+
```

> **Uygulama notu (Faz 4c):** `internal/planner` (graf, STALE, bağlam dilimi), `internal/engine/plan.go` (planı yazdırma ve çalıştırma), `internal/store/plans.go` ve `agentd plan` komutu uygulandı. Aşağıdaki iskelet ilk tasarımdır; farklar:
>
> - Durumlar yalnızca görevlerdedir: `DRAFT`, `LOCKED`, `BUILDING`, `DONE`, `FAILED`, `STALE`. `IN_REVIEW` yoktur; onay bekleyen görev `DRAFT` ya da `STALE`'dir. Bağımlılığı bitmemiş görev `LOCKED` kalır, `plan show` neyi beklediğini yazar.
> - STALE yalnızca doğrudan kullananlara yayılır (kökün tüm görevleri, modülün kendi görevleri, `depends_on` ile bağlılar). Dolaylı etkilenenler kullanıcıya bildirilir, `edit --deep` ile işaretlenir. Yeniden yapılan görevin sonucu değişirse ona dayanan bitmiş görevler de STALE olur.
> - Planı model salt okunur araçlarla yazar; dosya adı uydurmasın diye projenin dosya listesini (en fazla 200 ad) motor verir. Geçersiz plan, nedeniyle birlikte en fazla üç kez geri çevrilir.
> - Plan onaysız çalışmaz. Görevler alt ajanlarla (en fazla 3 aynı anda) çalışır; kod değiştirenler kendi worktree'sindedir ve her değişiklik ayrıca onaylanır. Bağımlı görev, değişiklik uygulandıktan sonra başlar.
> - Çakışan değişiklik yeni halden bir kez daha yapılır. Başarısız görev yalnızca bağımlılarını durdurur; sonraki `plan run` onu yeniden dener.
> - Halka 1 ve 3 kısaltılmaz: sınırı aşan metin plan yazılırken reddedilir. Halka 2 kademeli kısaltılır (tam sonuç, ilk madde, yalnızca dosyalar); yine sığmazsa görev STALE olur.
> - Düğümler SQLite'ta tek JSON belgesidir (`plans` tablosu); `dag_*` ve `artifacts` tabloları kurulmadı.
> - Plan oturumunda her görev kalan bütçeden en fazla 30.000 token alır (sohbetteki %30 payı uygulanmaz).
> - Bilinen sınır: `edit_file` yalnızca var olan dosyayı değiştirir. Yeni dosya isteyen görev bunu ancak onaylanan bir komutla yapabilir.
> - Henüz yok: düğüm içi sohbet, referans damıtma, 2 sn / 6 sn beklemeli görev tekrarı, 60 dakika sınırı, halka başına token kaydı, daemon üzerinden plan çalıştırma.

## 2. Mimari Kurallar ve Tasarım Sınırları

### 3 Katmanlı Maksimum Derinlik Sınırı

Ağaç derinliği, karmaşıklığı yönetilebilir kılmak ve ajanın karar süreçlerini daraltmak amacıyla kesin olarak 3 katman ile sınırlandırılmıştır:

1. **1. Katman (Kök - Root):** Projenin ana hedefi, global teknoloji yığını (stack) kararları ve sistem genişliğindeki mimari standartlar.
2. **2. Katman (Dal - Branch):** Departman, servis veya epik modül sınırları (örneğin: `Auth Service`, `Payment Gateway`, `User UI`).
3. **3. Katman (Yaprak - Leaf):** Tek seferde kodlanabilir, açık giriş/çıkış sözleşmesi bulunan atomik görevler (örneğin: `leaf-backend-auth`, `leaf-frontend-login`).
### Hiyerarşı ve Çapraz Bağımlılık Okları (`depends_on`)

Yapraklar yalnızca doğrudan bağlı oldukları üst dalın bir parçası olmakla kalmaz; aynı zamanda farklı dallardaki yapraklar arasında çapraz bağımlılıklar kurabilirler.

Örnek olarak, `leaf-frontend-login` yaprağının tamamlanabilmesi veya çalıştırılabilmesi için `leaf-backend-auth` yaprağının `DONE` durumuna ulaşmış olması şart koşulabilir. Bu ilişki graf seviyesinde yönlü bir ok (`depends_on`) olarak modellenir.

### Yaşam Döngüsü Durumları ve Dalgalanma Etkisi (Ripple Effect)

Düğümlerin yaşam döngüsü 6 ana durumdan oluşur. Üst düğümlerde veya bağımlı olunan yapraklarda yapılan değişiklikler alt graf üzerinde **STALE (Güncelliğini Yitirmiş)** dalgalanması yaratır.

| Durum | Açıklama |
| --- | --- |
| `DRAFT` | Düğüm taslak aşamasındadır, detaylar veya referanslar henüz tamamlanmamıştır. |
| `IN_REVIEW` | Yapılandırılmış ve kullanıcının görsel onayına sunulmuştur. |
| `LOCKED` | Kullanıcı tarafından onaylanmış, bağlamı dondurulmuş ve kodlamaya hazır duruma getirilmiştir. |
| `STALE` | Bağımlı olunan üst veya yan düğüm güncellendiği için içeriği uyumsuz hale gelmiş, yeniden inceleme bekleyen durum. |
| `BUILDING` | Ajan tarafından kodlama veya git worktree üzerinde işleme alma süreci başlatılmıştır. |
| `DONE` | Kodlama ve testler başarıyla tamamlanmış, sözleşme doğrulanmıştır. |

#### Dalgalanma Kuralları (Ripple Propagation)

- Kilitli (`LOCKED`) veya Tamamlanmış (`DONE`) bir düğüm tekrar düzenlendiğinde veya parametreleri değiştirildiğinde, bu düğüme `depends_on` ile bağlı olan tüm türetilmiş düğümler otomatik olarak `STALE` durumuna geçer.
- `STALE` durumundaki bir düğüm, kullanıcı veya ajanın doğrulaması ve yeniden `LOCKED` yapması üzerine tekrar işleme uygun hale gelir.
## 3. Bağlam Dilimleme Motoru (Context Slicing)

Bir ajan yaprak üzerinde çalışmaya başladığında, devasa sohbet geçmişleri veya projenin tüm kod verisi ajana aktarılmaz. ** Bağlam Dilimleme Motoru (Context Slicing Engine)**, 3 halkalı bir izleme stratejisiyle ajana mikro düzeyde bir çalışma alanı sağlar.

```
       __________________________________________________
      /                                                  \
     |   HALKA 1: Kök Özeti (Global Kısıtlar & Vizyon)    |
     |   ____________________________________________    |
     |  /                                            \   |
     | |  HALKA 2: Üst Dal & Bağımlı Yaprak Kontratı |   |
     | |   ________________________________________   |  |
     | |  /                                        \  |  |
     | | |  HALKA 3: Yaprak Spesifikasyonu & Sohbet |  |  |
     | | |________________________________________|  |  |
     | |____________________________________________|  |
     \__________________________________________________/
```

### Halka 1: Kök Özeti (Global Context Header)

- Projenin en fazla 3 cümlelik yüksek seviye özeti.
- Kullanılan dil, framework ve genel güvenlik kısıtlamaları.
- Örnek: *"Go (Gin) ve React ile inşa edilen e-ticaret platformu. Tüm API'ler JWT tabanlı yetkilendirme kullanmalıdır."*
### Halka 2: Üst Dal ve Bağımlı Yaprak Kontratları (Upstream Contracts)

- Sadece hedef yaprağı besleyen üst düğümlerin kilitlenmiş çıktıları (`API şeması`, `JSON Veri Modelleri`, `OpenAPI Spesifikasyonları`).
- Graf üzerindeki `depends_on` ilişkisiyle bağlı olan diğer yaprakların ürettiği public arayüzler ve tipler.
### Halka 3: Mevcut Yaprak Spesifikasyonu ve İzole Sohbet Özeti (Local Context)

- Hedef yaprağın kendi kabul kriterleri ve görev tanımı.
- Eklemiş olan referans materyallerin işlenmiş özetleri (`reference_digest`).
- Yalnızca o düğüm içerisinde yapılmış sohbetin damıtılmış ve özetlenmiş geçmişi.
### Somut Token Bütçesi Sınırları

- **Halka 1 (Kök Özeti):** Maksimum 300 token.
- **Halka 2 (Üst Dal & Bağımlı Kontratlar):** Maksimum 1.500 token (aşarsa yalnızca public imzalar/şemalar alınır).
- **Halka 3 (Mevcut Yaprak & Referans Özeti):** Maksimum 2.500 token.
- **Toplam Dilim Tavanı:** Bir yaprak görevinde LLM'e gönderilen başlangıç bağlamı en fazla 4.300 token ile sınırlandırılır; alt ajan başına maksimum adım (15 tur) yanına maksimum token bütçesi (ör. 30.000 token) eklenir.
### Uç Durumlar ve Aşamalı Küçültme (Fallback) Kuralları

- **Çerçeve Payı (Overhead Margin):** Zarf etiketleri (`<untrusted_tool_output>`, rol başlıkları) için %12 çerçeve payı ayrılır; efektif dilim tavanı 4.300 yerine ~3.750 token olarak hesaplanır (Halka 1: 260, Halka 2: 1.300, Halka 3: 2.190 token).
- **Aşamalı Küçültme Zinciri (Kural Tabanlı Önce, LLM Son Çare):**
  - *Halka 2 (Kontratlar):* Tam şema $\rightarrow$ Fonksiyon/API gövdelerini çıkarıp yalnızca imzaları tutma $\rightarrow$ Yorum satırlarını temizleme $\rightarrow$ Üst düğüm başına tek satır özet $\rightarrow$ Hâlâ sığmıyorsa dosya yolu referansı + placeholder.
  - *Halka 3 (Yaprak Spesifikasyonu):* Tam içerik $\rightarrow$ Unified diff hunk özeti $\rightarrow$ Loglarda baş 20 + son 20 + hata satırları $\rightarrow$ Hâlâ sığmıyorsa placeholder.
- **Deterministik Özet Önbelleği (SHA-256 Cache):** Aynı `content_hash` değerine sahip kontrat ve referanslar her turda yeniden özetlenmez; SQLite `artifacts` tablosundaki önbellekten deterministik olarak okunur.
- **Kontrat Taşma Sinyali (Auto-Refine):** Halka 2 kontratı tüm indirgeme adımlarına rağmen 1.300 efektif token sınırına sığmıyorsa, bu durum planlama kokusu sayılır; ajan çalıştırılmaz ve düğüm otomatik olarak `STALE` durumuna çekilerek ikiye bölünme (split) sinyali üretilir.
- **Çakışma ve Derinlik Kuralı (Deduplication & 1-Hop):** Bir düğüm yalnızca en yüksek öncelikli halkada yer alır (Halka 3 > Halka 2 > Halka 1) ve yalnızca doğrudan 1-hop bağımlılıkların tam kontratı alınır; daha derin bağımlılıklar tek satırlık özet referansı olarak eklenir.
### Compaction ve Slicing Çalışma Sırası (Execution Order)

- **Slicing vs Compaction Ayrımı:** 3 halkalı bağlam dilimleme (Ring 1, Ring 2, Ring 3) konuşma geçmişi sıkıştırmasına (compaction) ASLA girmez; her ReAct turunda DAG grafından taze (fresh) inşa edilir. Compaction yalnızca aktif oturumdaki konuşma ve araç geçmişi (sliding window) katmanına uygulanır.
- **Uzun ReAct Konuşması Kayan Penceresi:** İstem paketinin sırası [Sistem Promptu + Karar Defteri] $\rightarrow$ [3 Halkalı DAG Dilimi (max ~3.750 efektif token)] $\rightarrow$ [Sıkıştırılmış Geçmiş Özeti + Son N Tur Konuşma] şeklindedir. Toplam konuşma 20+ tura uzadığında compaction tetiklenir; böylece sabit DAG bağlamı ile dinamik konuşma geçmişi birbirini ezmez.
- **Ayrı Araç Çıktı Bütçesi ve Telemetri:** Girdi diliminden bağımsız olarak her araç çağrısının dönüşü en fazla 800 token ile sınırlandırılır (üstü dosyaya kırpılır); her LLM çağrısında `ring1_tokens`, `ring2_tokens`, `ring3_tokens`, `overhead_tokens` ve `truncated` bayrağı audit loga yazılır.
## 4. Referans Materyal Damıtma Pipeline'ı

Yapraklara eklenen ham materyaller (büyük ekran görüntüleri, binlerce satırlık HTML kodları veya repos kaynakları) bağlam penceresini tüketmemek adına bir işlem sürecinden (Pipeline) geçirilir.

1. **Depolama Stratejisi:** Kullanıcının eklediği tüm materyaller `.agent/assets/<node_id>/` dizininde saklanır.
2. **Multimodal & Araştırmacı Analiz Katmanı:** Eklenti kaydedildiği an, arka planda çalışan Çok Modlu Analiz Ajanı devreye girer.
  - *Görseller:* Ekran görüntüleri OCR ve layout analizine tabi tutularak UI bileşen listesine ve CSS düzen yapısına dönüştürülür.
  - *GitHub/Web URL:* İlgili kod veya sayfa scrape edilerek sadece gerekli veri modelleri ve fonksiyon imzaları çekilir.
3. **Teknik Özet Üretimi (**`reference_digest`**):** Ham içerik silinmez veya saklı tutulur, ancak kodlayıcı ajanın bağlam dilimine sadece oluşturulan `reference_digest` aktarılır. Bu yaklaşım token kullanımını %85-90 oranında düşürür.
### MVP ve Faz Ayrımı Notu

Çekirdek DAG grafı (`PlanGraph`), 3 halkalı bağlam dilimleme ve `STALE` dalgalanma motoru Faz 4'te (`internal/planner`, E09 kapısı) devreye alınırken; çok modlu ekran görüntüsü/URL otomatik damıtma hattı ve görsel Web UI paneli Faz 6'da uygulanır.

## 5. Tam Çalışan Go Kod İskeleti (`internal/planner/graph.go`)

Aşağıda mimarinin veri modellerini, durum yönetimi algoritmalarını ve bağlam dilimleme mantığını içeren tam çalışır Go kodu yer almaktadır.

```go
package planner

import (
	"fmt"
	"sync"
)

// NodeStatus düğümün yaşam döngüsü durumlarını ifade eder.
type NodeStatus string

const (
	StatusDraft    NodeStatus = "DRAFT"
	StatusInReview NodeStatus = "IN_REVIEW"
	StatusLocked   NodeStatus = "LOCKED"
	StatusStale    NodeStatus = "STALE"
	StatusBuilding NodeStatus = "BUILDING"
	StatusDone     NodeStatus = "DONE"
)

// NodeType düğüm tipini (3 katmanlı sınır) ifade eder.
type NodeType string

const (
	TypeRoot   NodeType = "ROOT"
	TypeBranch NodeType = "BRANCH"
	TypeLeaf   NodeType = "LEAF"
)

// NodeReference yapraklara eklenen referans materyalleri temsil eder.
type NodeReference struct {
	ID              string `json:"id"`
	Type            string `json:"type"` // screenshot, github_repo, web_url, sample_file
	SourceURI       string `json:"source_uri"`
	ReferenceDigest string `json:"reference_digest"` // Damıtılmış teknik özet
}

// PlanNode DAG üzerindeki her bir düğümün veri modelidir.
type PlanNode struct {
	ID          string          `json:"id"`
	ParentID    string          `json:"parent_id"`
	Type        NodeType        `json:"type"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Status      NodeStatus      `json:"status"`
	DependsOn   []string        `json:"depends_on"` // Çapraz yaprak bağımlılıkları
	References  []NodeReference `json:"references"`
	ChatSummary string          `json:"chat_summary"` // İzole sohbet özet verisi
	Contract    string          `json:"contract"`     // Üretilen API şeması veya arayüz
}

// SlicedContext ajana sunulan 3 halkalı izole bağlam paketidir.
type SlicedContext struct {
	Ring1RootSummary string            `json:"ring1_root_summary"`
	Ring2Contracts   map[string]string `json:"ring2_contracts"`
	Ring3LeafSpec    PlanNode          `json:"ring3_leaf_spec"`
}

// PlanGraph visual DAG yapısını ve operasyonlarını yönetir.
type PlanGraph struct {
	mu    sync.RWMutex
	Nodes map[string]*PlanNode `json:"nodes"`
}

// NewPlanGraph yeni bir graf veri yapısı ilklendirir.
func NewPlanGraph() *PlanGraph {
	return &PlanGraph{
		Nodes: make(map[string]*PlanNode),
	}
}

// AddNode grafa yeni bir düğüm ekler.
func (g *PlanGraph) AddNode(node *PlanNode) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if _, exists := g.Nodes[node.ID]; exists {
		return fmt.Errorf("node %s zaten mevcut", node.ID)
	}

	g.Nodes[node.ID] = node
	return nil
}

// ContextSlice belirtilen düğüm için 3 halkalı izole bağlam paketini derler.
func (g *PlanGraph) ContextSlice(nodeID string) (*SlicedContext, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	targetNode, exists := g.Nodes[nodeID]
	if !exists {
		return nil, fmt.Errorf("node %s bulunamadı", nodeID)
	}

	slice := &SlicedContext{
		Ring2Contracts: make(map[string]string),
		Ring3LeafSpec:  *targetNode,
	}

	// Halka 1: Kök Özeti Derleme
	for _, node := range g.Nodes {
		if node.Type == TypeRoot {
			slice.Ring1RootSummary = fmt.Sprintf("Kök Hedef: %s - %s", node.Title, node.Description)
			break
		}
	}

	// Halka 2: Doğrudan Üst Dal & Bağımlı Yaprak Kontratları Derleme
	if targetNode.ParentID != "" {
		if parent, ok := g.Nodes[targetNode.ParentID]; ok && parent.Contract != "" {
			slice.Ring2Contracts[parent.ID] = parent.Contract
		}
	}

	for _, depID := range targetNode.DependsOn {
		if depNode, ok := g.Nodes[depID]; ok && depNode.Contract != "" {
			slice.Ring2Contracts[depNode.ID] = depNode.Contract
		}
	}

	return slice, nil
}

// InvalidateDependents kilitli düğüm güncellendiğinde alt bağımlıları STALE durumuna çeker.
func (g *PlanGraph) InvalidateDependents(nodeID string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.recursiveInvalidate(nodeID)
}

func (g *PlanGraph) recursiveInvalidate(targetID string) {
	for _, node := range g.Nodes {
		// Doğrudan ebeveyn bağımlılığı veya depends_on bağımlılığı kontrolü
		isChild := node.ParentID == targetID
		isDependent := false

		for _, dep := range node.DependsOn {
			if dep == targetID {
				isDependent = true;
				break
			}
		}

		if isChild || isDependent {
			if node.Status != StatusStale {
				node.Status = StatusStale
				// Etkilenen düğümün bağımlılarını da özyinelemeli olarak geçersiz kıl
				g.recursiveInvalidate(node.ID)
			}
		}
	}
}

// ReadyNodes bağımlılıkları DONE ve kendi durumu LOCKED olan hazır yaprakları döndürür.
func (g *PlanGraph) ReadyNodes() []*PlanNode {
	g.mu.RLock()
	defer g.mu.RUnlock()

	var ready []*PlanNode

	for _, node := range g.Nodes {
		if node.Type != TypeLeaf || node.Status != StatusLocked {
			continue
		}

		dependenciesMet := true
		for _, depID := range node.DependsOn {
			depNode, exists := g.Nodes[depID]
			if !exists || depNode.Status != StatusDone {
				dependenciesMet = false
				break
			}
		}

		if dependenciesMet {
			ready = append(ready, node)
		}
	}

	return ready
}
```

## 6. Web Kokpiti Etkileşim Akışı

Sistem arayüzü, görsel ağaç yönetimi ile izole sohbet deneyimini tek bir görünümde birleştirir.

```
+------------------------------------------+------------------------------------------+
|          SOL PANEL: DAG AĞACI            |        SAĞ PANEL: DÜĞÜM DETAYI           |
|                                          |                                          |
|  [*] Root: E-Ticaret Sistemi             | [Yaprak 1.1: Auth Formu]  [Durum: LOCKED]|
|   |-- (Dal: Auth Servisi)                | ---------------------------------------- |
|   |   |-- [DONE] leaf-backend-auth       | REFERANS KARTLARI                        |
|   |   `-- [LOCKED] leaf-frontend-login   |  - [IMG] mock_ui.png (Digest Oluşturuldu)|
|   |         (depends: backend-auth)      |  - [URL] auth_spec.md                   |
|                                          | ---------------------------------------- |
|                                          | DÜĞÜM İÇİ İZOLE SOHBET (Node-Scoped)    |
|  RENK LEJANDI:                           | Ajan: Login formu Tailwind ile yazılacak.|
|  [Yeşil] DONE     [Mavi] LOCKED          | Kullanıcı: Form validation ekleyelim.    |
|  [Sarı] STALE     [Gri] DRAFT            | [ Input: Bu yaprağa özel mesaj yaz... ]  |
+------------------------------------------+------------------------------------------+
```

### Layout ve Panel İşleyişi

1. **Sol Panel (İnteraktif Visual DAG Ağacı):**
  - Hiyerarşik Kök $\rightarrow$ Dal $\rightarrow$ Yaprak ağaç görünümü.
  - Yapraklar arası `depends_on` ilişkisini gösteren yönlü çizgiler ve bağımlılık okları.
  - Durum Göstergeleri: Renkli kodlar ile anlık takip (`DRAFT` = Gri, `LOCKED` = Mavi, `STALE` = Sarı, `BUILDING` = Mor, `DONE` = Yeşil).
  - Bir düğüme tıklandığında sağ panel anında seçili düğümün verileriyle güncellenir.
2. **Sağ Panel (Yaprak Detayı ve İzole Sohbet):**
  - **Düğüm Bilgi Kartı:** Düğüm başlığı, tipi ve durum yönetimi butonları (`Onayla & Kilitle`).
  - **Referans Kartları (Asset Section):** Sürükle-bırak ile görsel, URL veya dosya ekleme alanı. Her referansın yanında damıtma durumu (`Digest Ready`) gösterilir.
  - **Node-Scoped Chat Paneli:** Sohbet mesajları doğrudan ilgili düğümün ID'si ile etiketlenir. Başka düğümlerin sohbet verisi bu alanda gösterilmez ve ajanın bağlam dilimine girmez. Kullanıcı yaprak bazlı komutları doğrudan buradan iletir.
