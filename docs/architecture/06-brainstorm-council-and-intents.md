# Beyin Fırtınası Konseyi (Council), Karar Defteri ve Niyet Ayrıştırıcı

Bu doküman, sistemin kod yazma aşamasına geçmeden önce fikirleri olgunlaştırdığı, mimari ve güvenlik risklerini değerlendirdiği **Beyin Fırtınası Konseyi (Council)**, **Karar Defteri (DecisionLog)** ve **Doğal Konuşma Niyet Ayrıştırıcısı (IntentParser)** mimarisini ve ürünleşmeye hazır Go kod tabanını tanımlar.

> **Uygulama notu (Faz 4d):** `internal/council` (oturum, karar defteri, niyet ayrıştırma), `internal/engine/council.go` (roller), `internal/store/councils.go` ve `agentd council` komutu uygulandı. Aşağıdaki metin ve iskelet ilk tasarımdır; farklar:
>
> - Konsey çekirdek rol setiyle çalışır: her turda önce araştırmacı (`researcher`) önerir, sonra kontrolcü (`reviewer`) itiraz eder. Ayrı bir mimar ya da müdür konuşmaz; müdürlüğü motor ve kullanıcı yapar. Her konuşmacı temiz bağlamlı, salt okunur (`read_file`, `list_dir`), MCP'siz bir oturumdur.
> - Bir konuşmacı konuyu, karar defterini, yalnızca son turu ve kullanıcının mesajını görür. Küçük modeller araç çağırmadan konuştuğu için dosya listesini ve toplam 6000 bayta kadar kaynak dosya içeriğini motor verir; ayar dosyalarının içeriği kendiliğinden verilmez.
> - Kurallar kodla denetlenir: en fazla 6 tur, rol başına en fazla 4 madde (fazlası atılır), en az 2 farklı risk. Uymayan cevap en çok üç kez geri çevrilir; yine uymazsa turdan hiçbir şey kaydedilmez. Risklerin gerçekten somut olup olmadığını kod ölçemez.
> - Karar durumları `PROPOSED`, `DECIDED`, `REJECTED`'dır. `DECIDED`'ı yalnızca kullanıcı verir (`decide`, `amend`); konsey onaylı bir kararı değiştiremez, kullanıcı `reject` ile geri alabilir. En fazla 8 karar açık ya da onaylı olabilir.
> - Niyet ayrıştırıcı yalnızca onayı ve kilitlemeyi tanır, o da mesajın tamamı bilinen bir kalıpsa ("k1 ve k2 onaylıyorum", "planı kilitle"). Kalanı tartışmadır; `ADD_NODE` ve `UPDATE_NODE` yoktur, değişikliği araştırmacı önerir. Belirsiz onay ("tamam", birden çok açık karar varken) soruya döner.
> - Kilitlemek için en az bir onaylı karar gerekir ve karar bekleyen öneri kalmamalıdır; eksikler listelenir. Kararlar birebir göreve çevrilmez: 4c planlayıcısı onlardan görev yazar, karar metni onu anan görevlere (hiçbiri anmıyorsa hepsine) eklenir. Plan `DRAFT` doğar; `BUILD`, `agentd plan approve` ve `run` ile başlar.
> - `PAUSED` zaman aşımı ve `ARCHITECTURE.md` üretimi yoktur. Departman ataması ve `TaskArtifact` Faz 4f ile planlayıcıdadır: [Departman Topolojisi](04-agent-topology-and-protocol.md).

## 1. Amaç ve Kapsam

Beyin Fırtınası Konseyi, kullanıcının "konuş ve iş yap" (talk-and-execute) tarzındaki serbest girdilerini henüz hiçbir dosyaya kod yazılmadan önce salt-okunur (`read-only`) bir ortamda analiz eder. Sistemin temel amaçları şunlardır:

- **Bilişsel Yükü Azaltma:** Kullanıcının ham fikirlerini doğrudan sistem komutlarına veya karmaşık konfigürasyonlara dönüştürmek yerine, sanal bir konsey masasında tartışmaya açar.
- **Uzman Departman Rolleri:** Tartışmaya Müdür (Manager), Sistem Mimarı (Architect), Araştırmacı (Researcher) ve Kontrolcü (Devil's Advocate) ajanları katılır. Kontrolcü ajan, önerilen her fikre karşı en az 2 somut risk senaryosu üretmekle yükümlüdür.
- **Karar Kalıcılığı:** Tartışma sürecinde kullanıcının onayladığı ("tamam böyle yapalım", "onaylıyorum") kararlar yapılandırılmış `DecisionEntry` formatında Karar Defterine (`DecisionLog`) işlenir. Bu sayede uzun sohbetlerde bağlam kaybı (context drift) engellenir.
- **Plana Dönüştürme:** "Planı kilitle" (lock plan) komutu verildiğinde, Konsey oturumu kapatılır; Karar Defteri'ndeki tüm onaylanmış girdiler `PlanGraph` (DAG) düğümlerine ve departmanlara dağıtılacak `TaskArtifact` iş kartlarına derlenir.
## 2. Mimari Bileşenler

```
  +-----------------------------------------------------------------------+

  |                          Kullanıcı Girdisi                            |
|---|
  +----------------------------------+------------------------------------+
                                     |
                                     v
  +----------------------------------+------------------------------------+
  |                     IntentParser (Niyet Ayrıştırıcı)                   |
  |   - Serbest metin analizi                                             |
  |   - Niyet Tespiti: NODE_ADD, DECISION_APPROVE, LOCK_PLAN              |
  +----------------------------------+------------------------------------+
                                     |
                                     v
  +----------------------------------+------------------------------------+
  |                   CouncilSession (Konsey Oturumu)                     |
  |   - Mod: BRAINSTORM (Read-Only)                                       |
  |   - Rol Tartışmaları: Architect, Researcher, Devil's Advocate         |
  |   - Şeytanın Avukatı Denetimi (Min. 2 Risk Senaryosu)                 |
  +----------------------------------+------------------------------------+
                                     |
                                     v
  +----------------------------------+------------------------------------+
  |                     DecisionLog (Karar Defteri)                       |
  |   - Bağlam Kaybını Önleyen Kalıcı Hafıza                             |
  |   - Yapılandırılmış Kayıt: [ID | Konu | Karar | Gerekçe | Düğümler]     |
  +----------------------------------+------------------------------------+
                                     |
                                     | ("Planı Kilitle" Komutu)
                                     v
  +----------------------------------+------------------------------------+
  |                   LockPlanAndCompile (DAG Derleyici)                  |
  |   - Mod Geçişi: BRAINSTORM -> BUILD                                   |
  |   - PlanGraph Düğümlerinin Oluşturulması & Kilitlenmesi (LOCKED)      |
  |   - Departman Görev Kartlarının (TaskArtifact) Üretilmesi            |
  +-----------------------------------------------------------------------+
```

### 2.1 Konsey Oturum Yöneticisi (internal/council/session.go)

- **Oturum Modları:** Oturum `BRAINSTORM` (salt-okunur tartışma) ve `BUILD` (kod üretimi ve çalıştırma) olmak üzere iki ana modda çalışır.
- **Tur Yönetimi:** Tartışmalar sırayla gerçekleşir. Her ajan tur başına en fazla 4 maddelik öz çıktı verebilir.
- **Şeytanın Avukatı Garantisi:** Kontrolcü ajan tur aldığında, önerilen mimari veya tasarım için en az 2 adet somut teknik risk senaryosu (`RiskScenarios`) üretmek zorundadır. Aksi takdirde tur geçersiz sayılır.
### 2.2 Karar Defteri (`internal/council/decision_log.go`)

- Tartışma esnasında süzülen kararları saklar.
- **Kayıt Yapısı (**`DecisionEntry`**):** Benzersiz Kimlik (ID), Konu, Alınan Karar, Gerekçe, Etkilenen DAG Düğümleri ve Onay Zaman Damgası içerir.
- Sohbet geçmişi temizlense dahi Karar Defteri kilitlenene kadar korunur ve LLM istemlerine (prompt) sistem bağlamı olarak beslenir.
### 2.3 Doğal Konuşma Niyet Ayrıştırıcısı (`internal/council/intent_parser.go`)

- Kullanıcı ifadelerini deterministik niyetlere (`ParsedIntent`) dönüştürür.
- **Desteklenen Niyetler:**
  - `INTENT_ADD_NODE`: Yeni bir mimari bileşen veya iş birimi önerisi.
  - `INTENT_UPDATE_NODE`: Mevcut bir plan düğümünü revize etme.
  - `INTENT_APPROVE_DECISION`: Tartışılan kararı Karar Defterine kesin olarak işleme.
  - `INTENT_LOCK_PLAN`: Tartışmayı bitirip inşa (`BUILD`) aşamasına geçişi tetikleme.
### 2.4 Plan Kilitleme ve DAG Derleyici (`LockPlanAndCompile`)

- `INTENT_LOCK_PLAN` sinyali alındığında yürütülen kritik geçiş fonksiyonudur.
- `DecisionLog` içerisindeki her kaydı bir `PlanGraph` düğümüne dönüştürür, bağımlılıkları bağlar ve durumlarını `LOCKED` yapar.
- Her kilitli düğüm için hedef departmana (örn. Backend, Security, DevOps) atanacak `TaskArtifact` iş emri kartlarını (JSON/Markdown) derler.
## 3. Tam Çalışan Go Kod İskeletleri

### 3.1 `internal/council/types.go`

```go
package council

import (
	"fmt"
	"time"
)

// SessionMode oturumun çalışma modunu temsil eder.
type SessionMode string

const (
	ModeBrainstorm SessionMode = "BRAINSTORM"
	ModeBuild      SessionMode = "BUILD"
)

// IntentType kullanıcının doğal konuşmasından çıkarılan niyet türüdür.
type IntentType string

const (
	IntentAddNode         IntentType = "ADD_NODE"
	IntentUpdateNode      IntentType = "UPDATE_NODE"
	IntentApproveDecision IntentType = "APPROVE_DECISION"
	IntentLockPlan        IntentType = "LOCK_PLAN"
	IntentUnknown         IntentType = "UNKNOWN"
)

// CouncilRole konsey üyesinin uzmanlık rolünü belirtir.
type CouncilRole string

const (
	RoleManager        CouncilRole = "MANAGER"
	RoleArchitect      CouncilRole = "ARCHITECT"
	RoleResearcher     CouncilRole = "RESEARCHER"
	RoleDevilsAdvocate CouncilRole = "DEVILS_ADVOCATE"
)

// CouncilMember konseydeki bir ajanı temsil eder.
type CouncilMember struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Role        CouncilRole `json:"role"`
	Department  string      `json:"department"`
}

// CouncilTurn bir ajanın konuşma turundaki çıktısını temsil eder.
type CouncilTurn struct {
	MemberID      string    `json:"member_id"`
	Role          CouncilRole `json:"role"`
	Points        []string  `json:"points"`         // Maksimum 4 madde
	RiskScenarios []string  `json:"risk_scenarios"` // Devil's Advocate için min 2 madde
	Timestamp     time.Time `json:"timestamp"`
}

// DecisionEntry Karar Defterine işlenen onaylanmış karardır.
type DecisionEntry struct {
	ID            string    `json:"id"`
	Topic         string    `json:"topic"`
	Decision      string    `json:"decision"`
	Rationale     string    `json:"rationale"`
	TargetNodes   []string  `json:"target_nodes"`
	ApprovedAt    time.Time `json:"approved_at"`
}

// TaskArtifact derleme sonrası departmanlara verilen iş emridir.
type TaskArtifact struct {
	ID          string   `json:"id"`
	NodeID      string   `json:"node_id"`
	Department  string   `json:"department"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Acceptance  []string `json:"acceptance_criteria"`
	Status      string   `json:"status"`
}

// ParsedIntent Niyet Ayrıştırıcı çıktısıdır.
type ParsedIntent struct {
	Type        IntentType `json:"type"`
	RawInput    string     `json:"raw_input"`
	Topic       string     `json:"topic,omitempty"`
	Content     string     `json:"content,omitempty"`
	TargetNode  string     `json:"target_node,omitempty"`
	Confidence  float64    `json:"confidence"`
}

// ValidateTurn tur kurallarını denetler.
func (ct *CouncilTurn) ValidateTurn() error {
	if len(ct.Points) > 4 {
		return fmt.Errorf("tur sınırı aşıldı: maksimum 4 madde ifade edilebilir (mevcut: %d)", len(ct.Points))
	}
	if ct.Role == RoleDevilsAdvocate && len(ct.RiskScenarios) < 2 {
		return fmt.Errorf("şeytanın avukatı yetersiz risk belirtti: en az 2 risk senaryosu gerekli (mevcut: %d)", len(ct.RiskScenarios))
	}
	return nil
}
```

### 3.2 internal/council/session.go

```go
package council

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// CouncilSession beyin fırtınası oturumunu yönetir.
type CouncilSession struct {
	mu           sync.RWMutex
	ID           string           `json:"id"`
	Mode         SessionMode      `json:"mode"`
	Members      []CouncilMember  `json:"members"`
	Turns        []CouncilTurn    `json:"turns"`
	DecisionLog  []DecisionEntry  `json:"decision_log"`
	IsLocked     bool             `json:"is_locked"`
	CreatedAt    time.Time        `json:"created_at"`
}

// NewCouncilSession yeni bir konsey oturumu başlatır.
func NewCouncilSession(id string) *CouncilSession {
	return &CouncilSession{
		ID:          id,
		Mode:        ModeBrainstorm,
		Members:     defaultMembers(),
		Turns:       make([]CouncilTurn, 0),
		DecisionLog: make([]DecisionEntry, 0),
		IsLocked:    false,
		CreatedAt:   time.Now(),
	}
}

func defaultMembers() []CouncilMember {
	return []CouncilMember{
		{ID: "m-1", Name: "Elena", Role: RoleManager, Department: "Management"},
		{ID: "a-1", Name: "Marcus", Role: RoleArchitect, Department: "Architecture"},
		{ID: "r-1", Name: "Sora", Role: RoleResearcher, Department: "Research"},
		{ID: "d-1", Name: "Kael", Role: RoleDevilsAdvocate, Department: "Quality & Security"},
	}
}

// ExecuteTurn oturumda yeni bir konuşma turu çalıştırır.
func (s *CouncilSession) ExecuteTurn(turn CouncilTurn) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.IsLocked || s.Mode != ModeBrainstorm {
		return errors.New("oturum kilitli veya brainstorm modunda değil; yeni tur eklenemez")
	}

	if err := turn.ValidateTurn(); err != nil {
		return fmt.Errorf("tur doğrulaması başarısız: %w", err)
	}

	turn.Timestamp = time.Now()
	s.Turns = append(s.Turns, turn)
	return nil
}

// AddDecision kullanıcının onayladığı kararı deftere kaydeder.
func (s *CouncilSession) AddDecision(topic, decision, rationale string, targetNodes []string) (*DecisionEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.IsLocked {
		return nil, errors.New("kilitli oturuma yeni karar eklenemez")
	}

	entry := DecisionEntry{
		ID:          fmt.Sprintf("DEC-%d", len(s.DecisionLog)+1),
		Topic:       topic,
		Decision:    decision,
		Rationale:   rationale,
		TargetNodes: targetNodes,
		ApprovedAt:  time.Now(),
	}

	s.DecisionLog = append(s.DecisionLog, entry)
	return &entry, nil
}

// GetDecisions kilitlenmiş veya aktif tüm kararları döndürür.
func (s *CouncilSession) GetDecisions() []DecisionEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	
	result := make([]DecisionEntry, len(s.DecisionLog))
	copy(result, s.DecisionLog)
	return result
}
```

### 3.3 internal/council/intent_parser.go

```go
package council

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// IntentParser doğal dili analiz eder.
type IntentParser struct{}

func NewIntentParser() *IntentParser {
	return &IntentParser{}
}

// Parse metin girdisinden niyet çıkarımı yapar.
func (ip *IntentParser) Parse(ctx context.Context, input string) (*ParsedIntent, error) {
	lower := strings.ToLower(strings.TrimSpace(input))

	if strings.Contains(lower, "planı kilitle") || strings.Contains(lower, "lock plan") || strings.Contains(lower, "inşaya başla") {
		return &ParsedIntent{
			Type:       IntentLockPlan,
			RawInput:   input,
			Confidence: 0.99,
		}, nil
	}

	if strings.Contains(lower, "onaylıyorum") || strings.Contains(lower, "tamam böyle olsun") || strings.Contains(lower, "karar verelim") {
		return &ParsedIntent{
			Type:       IntentApproveDecision,
			RawInput:   input,
			Content:    input,
			Confidence: 0.90,
		}, nil
	}

	if strings.Contains(lower, "ekleyelim") || strings.Contains(lower, "yeni modül") || strings.Contains(lower, "mimariye ekle") {
		return &ParsedIntent{
			Type:       IntentAddNode,
			RawInput:   input,
			Content:    input,
			Confidence: 0.85,
		}, nil
	}

	if strings.Contains(lower, "güncelle") || strings.Contains(lower, "çıkart") || strings.Contains(lower, "revize et") {
		return &ParsedIntent{
			Type:       IntentUpdateNode,
			RawInput:   input,
			Content:    input,
			Confidence: 0.80,
		}, nil
	}

	return &ParsedIntent{
		Type:       IntentUnknown,
		RawInput:   input,
		Confidence: 0.50,
	}, nil
}

// LockPlanAndCompile oturumu kilitler, BRAINSTORM -> BUILD geçişi yapar ve DAG düğümleri ile görev kartlarını derler.
func LockPlanAndCompile(session *CouncilSession) ([]TaskArtifact, error) {
	session.mu.Lock()
	defer session.mu.Unlock()

	if session.IsLocked {
		return nil, fmt.Errorf("oturum %s zaten kilitlenmiş", session.ID)
	}

	if len(session.DecisionLog) == 0 {
		return nil, fmt.Errorf("karar defteri boş; kararsız plan kilitlenemez")
	}

	// Mod geçişi ve kilit koyma
	session.Mode = ModeBuild
	session.IsLocked = true

	artifacts := make([]TaskArtifact, 0, len(session.DecisionLog))

	for i, dec := range session.DecisionLog {
		targetDept := "Backend"
		if strings.Contains(strings.ToLower(dec.Topic), "güvenlik") || strings.Contains(strings.ToLower(dec.Topic), "auth") {
			targetDept = "Security"
		} else if strings.Contains(strings.ToLower(dec.Topic), "dağıtım") || strings.Contains(strings.ToLower(dec.Topic), "docker") {
			targetDept = "DevOps"
		}

		nodeID := fmt.Sprintf("NODE-DAG-%03d", i+1)

		artifact := TaskArtifact{
			ID:          fmt.Sprintf("TASK-%s-%d", targetDept, time.Now().UnixNano()%10000),
			NodeID:      nodeID,
			Department:  targetDept,
			Title:       fmt.Sprintf("Uygula: %s", dec.Topic),
			Description: fmt.Sprintf("Karar: %s\nGerekçe: %s", dec.Decision, dec.Rationale),
			Acceptance: []string{
				fmt.Sprintf("%s kararına uygun kod ve testlerin tamamlanması", dec.Topic),
				"Güvenlik ve performans denetimlerinden geçmesi",
			},
			Status: "READY_FOR_BUILD",
		}

		artifacts = append(artifacts, artifact)
	}

	return artifacts, nil
}
```

## 4. Tüm Mimari Planlama Kontrol Listesi (Plan Tamamlandı Onayı)

Sistemin 01'den 12'ye kadar olan tüm mimari katmanlarının tasarım ve entegrasyon durumunu doğrulayan final özet tablosu aşağıda sunulmuştur.

| Katman ID | Katman / Bileşen Adı | Ana Sorumluluk ve Kapsam | Durum |
| --- | --- | --- | --- |
| **01** | **Çekirdek PTY Daemon** | Terminal emülasyonu, PTY süreç yönetimi, sinyal dinleme ve I/O aktarımı | **Tamamlandı** |
| **02** | **ReAct & MCP Altyapısı** | Ajan döngüsü, araç çağrı protokolleri (Model Context Protocol) ve araç yürütme | **Tamamlandı** |
| **03** | **Bağlam ve Hafıza Katmanı** | SQLite WAL + `AGENT.md` kalıcı hafıza, çıktı kırpma (truncation), otomatik sıkıştırma ve kararların korunması | **Tamamlandı** |
| **04** | **Çoklu Ajan & Worktree** | Isolated Git worktree yapıları, ajanların eşzamanlı kod yazması ve conflict önleme | **Tamamlandı** |
| **05** | **Uzak SSH & Model Router** | Uzak sunucu yönetimi, dinamik model yönlendirme (OpenAI, Anthropic, yerel LLM) | **Tamamlandı** |
| **06** | **Web Kokpiti & SDK** | Kullanıcı arayüzü, WebSocket akışları, terminal izleme ve SDK bileşenleri | **Tamamlandı** |
| **07** | **Departman Topolojisi** | Yazılım departmanlarının (Frontend, Backend, QA, DevOps) hiyerarşik organizasyonu | **Tamamlandı** |
| **08** | **Görsel DAG Planlama** | İş adımlarının yönlü graphsız çizgeler (DAG) halinde modellenmesi ve takibi | **Tamamlandı** |
| **09** | **Beyin Fırtınası Konseyi** | Fikirlerin koda dönüşmeden önce uzman ajanlarca tartışılması ve kısıt kontrolü | **Tamamlandı** |
| **10** | **Karar Defteri (DecisionLog)** | Tartışılan kararların bağlam kaybını önleyecek şekilde yapılandırılıp kaydedilmesi | **Tamamlandı** |
| **11** | **Niyet Ayrıştırıcı (IntentParser)** | Doğal konuşmanın eyleme dönüştürülebilir niyet sinyallerine dönüştürülmesi | **Tamamlandı** |
| **12** | **DAG & Task Compiler** | Karar defterindeki onaylı maddelerin kilitlenip `TaskArtifact` iş kartlarına derlenmesi | **Tamamlandı** |
