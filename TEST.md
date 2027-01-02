# Testler

Komut: `make dogrula` (yaklaşık 1,5 dakika). Yalnızca Go tarafı için `make test`, yalnızca sayfa için `make web-test`.

Hazırlık: Go, Node.js ve Google Chrome kurulu olmalı. İlk kurulumda bir kez: `npm ci --ignore-scripts --prefix tests/web`. Tarayıcı indirilmez.

Elle çalışanlar: gerçek modelle ölçüm (`agentd bench`, Ollama gerekir), Agatha.app penceresi (`make install-app`).

Yeni sayfa testi `tests/web/*.spec.js` dosyasına yazılır; `tests/web/agatha.js` her teste geçici bir klasörde çalışan gerçek bir `agentd` ve sahte bir model verir.

## Kritik akışlar

Go tarafı paketlerin kendi testleriyle korunur. Aşağıdakiler web kokpitinin sayfasındadır.

| Akış | Neden önemli | Test dosyası | Durum |
|---|---|---|---|
| Onay kartı | Hata olursa kullanıcının istemediği komut çalışır | `tests/web/approval.spec.js` | var |
| Görev başlatma ve izleme | Ana kullanım | `tests/web/session.spec.js` | var |
| Silme, iptal, sürdürme | Silme geri alınamaz | `tests/web/session.spec.js` | var |
| Arka plan işini durdurma | Yanlış iş kapanabilir | `tests/web/jobs.spec.js` | var |
| Plan: onay, çalıştırma, değiştirme, görev sohbeti | Hata olursa onaylanmamış görev çalışır | `tests/web/plan.spec.js` | var |
| Konsey: kararlar, yeni tur, kilitleme | Plan kullanıcının vermediği karara göre yazılabilir | `tests/web/council.spec.js` | var |
| Eklenti açma ve kapatma | Hata olursa kullanıcının güvenmediği program çalışır | `tests/web/plugins.spec.js`, `internal/plugin` | var |
| Güvenilmeyen içerik | Model çıktısı sayfada kod çalıştırabilir | `tests/web/untrusted.spec.js`, kaynak taraması `internal/web/web_test.go` | var |

## Test verisi

Testler kendi verisini geçici klasörde üretir; gerçek `~/.agentd`, model ya da ağ kullanılmaz.

## Bilinen boşluklar

- Sayfa testleri CI'da çalışmaz; yerelde çalıştırılır.
- Testler Chrome'dadır, Agatha.app ise WebKit kullanır.
- Plan ekranında rol değiştirme, kaynak ekleme ve "Bitmiş say" sayfadan sınanmaz; sunucu tarafı `cmd/agentd/desk_test.go` ve `internal/planner` testlerindedir.
- Agatha.app'in pencere, menü ve kapanış davranışı elle denenir.
