package daemon

import (
	"errors"
	"fmt"
	"os"

	"github.com/syhgorath/agatha/internal/plugin"
)

// plugins, eklentileri listeler ya da istenen eklentiyi açıp kapatır; yanıt her
// zaman listenin son halidir. Değişiklik sonraki oturumda geçerli olur.
func (s *Server) plugins(req Message) (Message, error) {
	m := Message{Type: TypePlugins, Workspace: s.cfg.Plugins}
	if s.cfg.Plugins == "" {
		return m, errors.New("eklentiler kapalı (--plugins-dir)")
	}
	var err error
	switch req.Op {
	case "":
	case OpPluginEnable:
		err = plugin.Enable(s.cfg.Plugins, req.RecordID, req.Digest)
	case OpPluginDisable:
		err = plugin.Disable(s.cfg.Plugins, req.RecordID)
	default:
		err = fmt.Errorf("unknown plugin operation %q", req.Op)
	}
	if err != nil {
		return m, err
	}
	list, err := plugin.Load(s.cfg.Plugins)
	for _, p := range list {
		m.Plugins = append(m.Plugins, p.Info(os.LookupEnv))
	}
	return m, err
}
