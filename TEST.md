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
| Görev başlatma ve izleme | Ana kullanım | | yok |
| Silme, iptal, sürdürme | Silme geri alınamaz | | yok |
| Arka plan işini durdurma | Yanlış iş kapanabilir | | yok |
| Güvenilmeyen içerik | Model çıktısı sayfada kod çalıştırabilir | | yalnızca kaynak taraması (`internal/web/web_test.go`) |

## Test verisi

Testler kendi verisini geçici klasörde üretir; gerçek `~/.agentd`, model ya da ağ kullanılmaz.

## Bilinen boşluklar

- Sayfa testleri CI'da çalışmaz; yerelde çalıştırılır.
- Testler Chrome'dadır, Agatha.app ise WebKit kullanır.
- Plan ve konsey ekranlarının, `agentd attach` komutunun testi yok.
- Agatha.app'in pencere, menü ve kapanış davranışı elle denenir.
