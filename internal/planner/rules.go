package planner

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Rule, planın uyması gereken, kullanıcının verdiği bir karardır.
type Rule struct{ ID, Text string }

// ApplyRules, kararların metnini onları anan görevlere ekler. Hiçbir görevin
// anmadığı karar tüm görevlere eklenir: görevi yapan alt ajan konseyi görmez
// ve onaylanmış bir karar sessizce kaybolmamalıdır.
func (p *Plan) ApplyRules(rules []Rule) error {
	extra := map[*Node]string{}
	for _, r := range rules {
		word := regexp.MustCompile(`(^|[^\pL\pN])` + regexp.QuoteMeta(r.ID) + `($|[^\pL\pN])`)
		var users []*Node
		for _, n := range p.Leaves() {
			if word.MatchString(n.Title + "\n" + n.Description + "\n" + strings.Join(n.DoneWhen, "\n")) {
				users = append(users, n)
			}
		}
		if len(users) == 0 {
			users = p.Leaves()
		}
		for _, n := range users {
			extra[n] += "\n" + r.ID + " = " + r.Text
		}
	}
	for n, text := range extra {
		n.Description += "\nDecisions of the user. Never contradict them, but do only the work of this task; other tasks do the rest:" + text
	}
	return p.validate()
}

// DecodeAnswer, modelin cevabındaki JSON nesnesini okur. Hata metni modele
// geri gönderilebilecek kadar açıktır.
func DecodeAnswer(answer string, v any) error {
	i, j := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	if i < 0 || j < i {
		return errors.New("the answer contains no JSON object")
	}
	if err := json.Unmarshal([]byte(answer[i:j+1]), v); err != nil {
		return fmt.Errorf("the JSON is not valid: %w", err)
	}
	return nil
}
