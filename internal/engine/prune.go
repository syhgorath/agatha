package engine

import (
	"slices"

	"github.com/syhgorath/agatha/internal/llm"
)

// Her istekte bütün geçmiş yeniden gönderilir: ölçümde altı paketlik işin
// 100.000 token'lık bütçesinin çoğu, çoktan düzeltilmiş dosyaların eski
// metnine gitti. Geçersizleşen çıktılar modele sorulmadan kısa bir nota
// indirilir. DeepSeek Harness (MIT) her uzun çıktının ortasını keser; burada
// yalnızca geçersizler budanır, çünkü küçük model birkaç dosyayı baştan okuyup
// sırayla düzeltir ve kesilen dosyayı yeniden okurdu.
const (
	pruneSettled = 1    // düzenlenen dosya bu kadar araç adımıdır ellenmediyse işi bitmiş sayılır
	pruneItem    = 300  // bir çıktıda kazanılacak en az bayt
	pruneBatch   = 2000 // geçmişi değiştirmek sunucunun önbelleğini bozar; azı biriktirilir

	msgStaleRead   = "[The old text of this file was removed: the file was changed or read again after this. Call read_file if you need its current text.]"
	msgStaleOutput = "[This old output was removed: the same command was run again later in this session.]"
)

// pruneStale, geçersizleşmiş araç çıktılarını nota indirilmiş yeni bir geçmiş
// ve kazanılan baytı döner. Kazanç atLeast'ten azsa msgs değişmeden döner.
// Düzenlenen dosyanın eski metni, dosyaya settled adımdır dokunulmadıysa
// budanır; bağlam sınırında 0 verilir, çünkü öbür yol geçmişi özetlemektir.
// Budanan bir komutun hata satırı kalır: sürdürülen oturum testlerin düştüğünü
// oradan öğrenir (bkz. historyOutcome).
func pruneStale(msgs []llm.Message, atLeast, settled int) ([]llm.Message, int) {
	type output struct {
		index  int
		tool   string
		file   string // read_file: okunan dosya
		repeat string // aynı işi yapan çağrıların ortak anahtarı
	}
	var (
		outputs []output
		turn    int
		calls   = map[string]llm.ToolCall{} // kimlikler sonraki istekte yinelenebilir; son çağrı geçerlidir
		touched = map[string]int{}          // dosya → son okunduğu ya da düzenlenmek istendiği adım
		edited  = map[string]int{}          // dosya → son başarılı düzenlemenin yeri
		last    = map[string]int{}          // anahtar → son çıktının yeri
	)
	for i, m := range msgs {
		if len(m.ToolCalls) > 0 {
			turn++
		}
		for _, c := range m.ToolCalls {
			calls[c.ID] = c
		}
		c, known := calls[m.ToolCallID]
		if m.Role != llm.RoleTool || !known {
			continue
		}
		outcome := historyOutcome(m.Content)
		switch name := c.Function.Name; name {
		case editToolName:
			file := editPath(c.Function.Arguments)
			touched[file] = turn
			if outcome == "ok" {
				edited[file] = i
			}
		case "read_file":
			file := editPath(c.Function.Arguments)
			touched[file] = turn
			if outcome != "ok" {
				continue
			}
			o := output{i, name, file, callKey(c)}
			outputs = append(outputs, o)
			last[o.repeat] = i
		case "bash_exec", "remote_exec", "background_job":
			if outcome != "" {
				outputs = append(outputs, output{i, name, "", callKey(c)})
				last[callKey(c)] = i
			}
		}
	}

	saved := 0
	notes := map[int]string{}
	for _, o := range outputs {
		note := msgStaleOutput
		stale := last[o.repeat] > o.index
		if o.file != "" {
			note = msgStaleRead
			stale = stale ||
				edited[o.file] > o.index && turn-touched[o.file] >= settled
		}
		if !stale {
			continue
		}
		old := msgs[o.index].Content
		if historyOutcome(old) == "error" {
			note += "\n" + lastErrorLine(old)
		}
		note = WrapUntrusted(o.tool, note)
		if gain := len(old) - len(note); gain >= pruneItem {
			notes[o.index] = note
			saved += gain
		}
	}
	if len(notes) == 0 || saved < atLeast {
		return msgs, 0
	}
	out := slices.Clone(msgs)
	for i, note := range notes {
		out[i].Content = note
	}
	return out, saved
}
