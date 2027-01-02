package daemon

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
)

// maxMessageBytes, tek bir protokol satırının en fazla boyutudur.
const maxMessageBytes = 1 << 20

// maxListed, listede gösterilen en fazla kayıtlı oturumdur.
const maxListed = 50

// maxRecent, bittikten sonra geçmişi bellekte tutulan oturum sayısıdır.
const maxRecent = 20

// ErrAlreadyRunning, aynı sokette çalışan bir daemon varsa döner.
var ErrAlreadyRunning = errors.New("a daemon is already listening on this socket")

// Runner, kurulmuş bir oturumdur (agent.Session bunu sağlar).
type Runner interface {
	Run(ctx context.Context, prompt string) (*engine.Result, error)
}

// BuildFunc, bir start isteğinden oturumu kurar. Dönen kapatma fonksiyonu
// oturum bitince çağrılır. Dönen workspace mutlak ve çözümlenmiş olmalıdır.
// terminal, komut çıktısının maskelenmiş satırlarını alır.
type BuildFunc func(ctx context.Context, req Message, sessionID string, approver security.Approver, bus *events.Bus, terminal func(source, line string)) (r Runner, workspace string, closeFn func(), err error)

// BoardFunc, model gerektirmeyen bir plan ya da konsey isteğini yanıtlar.
type BoardFunc func(ctx context.Context, req Message) (Message, error)

// Config, sunucu ayarlarıdır.
type Config struct {
	SocketPath string
	Build      BuildFunc
	Board      BoardFunc    // nil: plan ve konsey kapalı
	Store      *store.Store // nil: list yalnızca canlı oturumları gösterir
	// Models, oturumların kullanabileceği modelleri ve varsayılanı döner; nil olabilir.
	Models  func(ctx context.Context) (names []string, def string, err error)
	Plugins string // eklentiler dizini; "": kapalı
	Timing  Timing
	// OwnerAlive, oturumun sahibi başka bir sürecin hâlâ çalışıp çalışmadığını
	// söyler; onun oturumu arşivlenmez ve silinmez. nil: denetlenmez.
	OwnerAlive func(pid int, started string) bool
	// Deleted, silinen oturumların (alt ajanlar dahil) veritabanı dışındaki
	// dosyalarını temizler; nil olabilir.
	Deleted       func(ids []string)
	ShutdownGrace time.Duration // kapanışta oturumların bitmesi için beklenen süre
	Logger        *slog.Logger
}

// Server, daemon sunucusudur.
type Server struct {
	cfg Config
	ln  net.Listener

	mu         sync.Mutex
	sessions   map[string]*session
	workspaces map[string]string // workspace → oturum (yazma kilidi)
	recent     []*session        // biten son oturumlar, eskiden yeniye
	wg         sync.WaitGroup
}

// Listen, soketi açar. Soket dizini yalnızca sahibine açık (0700), soket
// 0600 izinle oluşturulur. Aynı sokette yanıt veren bir daemon varsa
// ErrAlreadyRunning döner; yanıt vermeyen eski soket dosyası silinir.
func Listen(cfg Config) (*Server, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Timing == (Timing{}) {
		cfg.Timing = DefaultTiming
	}
	if cfg.ShutdownGrace == 0 {
		cfg.ShutdownGrace = 15 * time.Second
	}
	if err := os.MkdirAll(filepath.Dir(cfg.SocketPath), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(cfg.SocketPath); err == nil {
		if c, err := net.DialTimeout("unix", cfg.SocketPath, time.Second); err == nil {
			c.Close()
			return nil, ErrAlreadyRunning
		}
		if err := os.Remove(cfg.SocketPath); err != nil {
			return nil, fmt.Errorf("eski soket silinemedi: %w", err)
		}
	}
	ln, err := net.Listen("unix", cfg.SocketPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(cfg.SocketPath, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return &Server{cfg: cfg, ln: ln, sessions: map[string]*session{}, workspaces: map[string]string{}}, nil
}

// Close, Serve hiç çağrılmayacaksa soketi bırakır.
func (s *Server) Close() error { return s.ln.Close() }

// Serve, ctx iptal edilene kadar bağlantı kabul eder. Kapanışta yeni bağlantı
// alınmaz, çalışan oturumlar iptal edilir ve ShutdownGrace kadar beklenir.
func (s *Server) Serve(ctx context.Context) error {
	go func() {
		<-ctx.Done()
		s.ln.Close()
	}()
	var conns sync.WaitGroup
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return err
		}
		conns.Add(1)
		go func() {
			defer conns.Done()
			s.handle(ctx, conn)
		}()
	}

	s.mu.Lock()
	for _, ss := range s.sessions {
		ss.cancel()
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(s.cfg.ShutdownGrace):
		s.cfg.Logger.Warn("bazı oturumlar kapanış süresi içinde bitmedi")
	}
	_ = os.Remove(s.cfg.SocketPath)
	return nil
}

func (s *Server) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 0, 64*1024), maxMessageBytes)
	enc := json.NewEncoder(conn)
	reply := func(m Message) { _ = enc.Encode(m) }

	if !sc.Scan() {
		return
	}
	var first Message
	if err := json.Unmarshal(sc.Bytes(), &first); err != nil {
		reply(Message{Type: TypeError, Code: ErrCodeBadReq, Error: "invalid JSON"})
		return
	}

	switch first.Type {
	case TypeList:
		found, cut := s.list(ctx, first.Archived, first.Query)
		reply(Message{Type: TypeSessions, Sessions: found, Cut: cut})
	case TypeHistory, TypeDiff, TypeArchive, TypeUnarchive, TypeDelete:
		reply(s.manage(ctx, first))
	case TypeCancel:
		if ss := s.get(first.SessionID); ss != nil {
			ss.cancel()
			reply(Message{Type: TypeOK, SessionID: first.SessionID})
		} else {
			reply(Message{Type: TypeError, Code: ErrCodeNotFound, Error: "no running session " + first.SessionID})
		}
	case TypeStopJob:
		reply(s.stopJob(first))
	case TypeBoard:
		m, err := s.board(ctx, first)
		if err != nil {
			m = Message{Type: TypeError, Code: ErrCodeBadReq, Error: err.Error()}
		}
		reply(m)
	case TypeModels, TypeProjects, TypeFolders:
		m, err := s.form(ctx, first)
		if err != nil {
			m = Message{Type: TypeError, Code: ErrCodeBadReq, Error: err.Error()}
		}
		reply(m)
	case TypePlugins:
		m, err := s.plugins(first)
		if err != nil {
			m = Message{Type: TypeError, Code: ErrCodeBadReq, Error: err.Error()}
		}
		reply(m)
	case TypeApprove:
		s.approve(first, reply)
	case TypeStart, TypeResume:
		ss, err := s.start(ctx, first)
		if err != nil {
			code := ErrCodeBadReq
			if errors.Is(err, errBusy) {
				code = ErrCodeBusy
			}
			reply(Message{Type: TypeError, Code: code, Error: err.Error()})
			return
		}
		reply(Message{Type: TypeStarted, SessionID: ss.id})
		s.stream(ss, sc, enc, first.Replay)
	case TypeAttach:
		ss := s.get(first.SessionID)
		if ss == nil && first.Replay {
			ss = s.finished(first.SessionID)
		}
		if ss == nil {
			reply(Message{Type: TypeError, Code: ErrCodeNotFound, Error: "no running session " + first.SessionID})
			return
		}
		s.stream(ss, sc, enc, first.Replay)
	default:
		reply(Message{Type: TypeError, Code: ErrCodeBadReq, Error: "unknown message type " + first.Type})
	}
}

// stream, oturumun mesajlarını istemciye iletir ve aynı bağlantıdan gelen
// onay yanıtlarını oturuma aktarır. İstemci koparsa oturum sürer.
func (s *Server) stream(ss *session, sc *bufio.Scanner, enc *json.Encoder, replay bool) {
	sub := ss.subscribe(replay)
	defer ss.unsubscribe(sub)

	go func() {
		for sc.Scan() {
			var m Message
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				continue
			}
			switch m.Type {
			case TypeApprove:
				if m.SessionID == "" {
					m.SessionID = ss.id
				}
				s.approve(m, func(r Message) { ss.broadcastTo(sub, r) })
			case TypeCancel:
				ss.cancel()
			}
		}
		ss.unsubscribe(sub) // istemci kapandı: yazma döngüsü de bitsin
	}()

	for m := range sub.ch {
		if err := enc.Encode(m); err != nil {
			return
		}
	}
}

func (s *Server) approve(m Message, reply func(Message)) {
	ss := s.get(m.SessionID)
	if ss == nil {
		reply(Message{Type: TypeError, Code: ErrCodeNotFound, Error: "no running session " + m.SessionID})
		return
	}
	if err := ss.answer(m.ApprovalID, m.Responses); err != nil {
		reply(Message{Type: TypeError, Code: ErrCodeBadReq, Error: err.Error()})
		return
	}
	reply(Message{Type: TypeOK})
}

// stopJob, çalışan oturumun bir arka plan işini durdurur; oturum sürer.
func (s *Server) stopJob(m Message) Message {
	if ss := s.get(m.SessionID); ss != nil {
		if r, ok := ss.runner.(interface{ StopJob(id int) bool }); ok && r.StopJob(m.JobID) {
			s.cfg.Logger.Info("arka plan işini kullanıcı durdurdu", "session", ss.id, "job", m.JobID)
			return Message{Type: TypeOK, SessionID: ss.id}
		}
	}
	return Message{Type: TypeError, Code: ErrCodeNotFound, Error: fmt.Sprintf("no background job %d in session %s", m.JobID, m.SessionID)}
}

func (s *Server) board(ctx context.Context, req Message) (Message, error) {
	if s.cfg.Board == nil || req.Workspace == "" {
		return Message{}, errors.New("workspace is required and the daemon must support plans")
	}
	m, err := s.cfg.Board(ctx, req)
	m.Type = TypeBoard
	return m, err
}

// checkOp, plan ya da konsey işlemi başlatan isteği denetler. Proje kilidini
// yalnızca plan çalıştırmak ister; ne okuyacağını istemci değil daemon söyler.
func checkOp(req *Message) error {
	switch req.Op {
	case OpPlanNew, OpCouncilNew:
		req.RecordID = ""
	case OpPlanRun, OpPlanChat, OpPlanRef, OpCouncilSay, OpCouncilLock:
		if req.RecordID == "" {
			return errors.New("record_id is required")
		}
		if (req.Op == OpPlanChat || req.Op == OpPlanRef) && len(req.Args) != 1 {
			return errors.New("args must be the id of one task")
		}
	default:
		return fmt.Errorf("unknown op %q", req.Op)
	}
	req.ReadOnly = req.Op != OpPlanRun
	switch req.Op { // metin istemezler; oturumun başlığı olur
	case OpPlanRun:
		req.Prompt = "Planı çalıştır"
	case OpCouncilLock:
		req.Prompt = "Planı kilitle"
	}
	return nil
}

var errBusy = errors.New("workspace is in use by another session")

func (s *Server) start(ctx context.Context, req Message) (*session, error) {
	id := newID()
	switch req.Type {
	case TypeResume:
		// Workspace, model ve araç seti kayıtlı oturumdan gelir (BuildFunc).
		if req.SessionID == "" {
			return nil, errors.New("session_id is required")
		}
		if s.get(req.SessionID) != nil {
			return nil, fmt.Errorf("session %s is already running in this daemon", req.SessionID)
		}
		id, req.Op = req.SessionID, ""
	default:
		if req.Op != "" {
			if err := checkOp(&req); err != nil {
				return nil, err
			}
		}
		if req.Prompt == "" || req.Workspace == "" {
			return nil, errors.New("prompt and workspace are required")
		}
	}
	sctx, cancel := context.WithCancel(ctx)
	ss := newSession(id, "", req.Model, cancel, s.cfg.Timing)
	if s.cfg.Store != nil {
		st := s.cfg.Store
		ss.statusStore = func(ctx context.Context, status string) {
			if err := st.SetSessionStatus(ctx, id, status); err != nil {
				s.cfg.Logger.Warn("oturum durumu kaydedilemedi", "session", id, "err", err)
			}
		}
	}

	bus := events.NewBus()
	for _, k := range []types.Kind{types.KindStateChanged, types.KindToolCallRequested, types.KindContextCompacted, types.KindNodeStatusChanged, types.KindTokensUsed, types.KindJobsChanged} {
		bus.Subscribe(k, func(_ context.Context, ev types.Envelope) error {
			ss.broadcast(Message{Type: TypeEvent, Event: &ev})
			return nil
		})
	}

	runner, workspace, closeFn, err := s.cfg.Build(sctx, req, id, ss, bus, ss.terminal)
	if err != nil {
		cancel()
		return nil, err
	}
	ss.runner = runner
	ss.workspace, ss.prompt, ss.op, ss.record, ss.args = workspace, req.Prompt, req.Op, req.RecordID, req.Args
	if old := s.finished(id); old != nil { // sürdürülen oturum: önceki kısmın görünümü kaybolmasın
		ss.prompt = strings.TrimSpace(old.prompt + "\n" + req.Prompt)
		ss.events, ss.output = slices.Clone(old.events), slices.Clone(old.output)
	}

	s.mu.Lock()
	if other, busy := s.workspaces[workspace]; busy && !req.ReadOnly {
		s.mu.Unlock()
		cancel()
		closeFn()
		return nil, fmt.Errorf("%w (%s)", errBusy, other)
	}
	if !req.ReadOnly {
		s.workspaces[workspace] = id
	}
	s.sessions[id] = ss
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		defer closeFn()
		res, err := runner.Run(sctx, req.Prompt)
		final := Message{Type: TypeResult}
		if res != nil {
			final.Answer, final.Warning, final.Steps = res.Answer, res.Warning, res.Steps
		}
		switch {
		case errors.Is(err, security.ErrAbandoned):
			final = Message{Type: TypeError, Code: ErrCodeFailed, Status: store.StatusAbandoned, Error: err.Error()}
		case err != nil:
			final = Message{Type: TypeError, Code: ErrCodeFailed, Status: store.StatusFailed, Error: err.Error()}
		}
		if r, ok := runner.(interface{ Record() (op, id string) }); ok {
			final.Op, final.RecordID = r.Record()
		}
		// Önce kayıt silinir: son mesajı alan istemci aynı workspace'te hemen
		// yeni oturum açabilmeli, iptali de "çalışan oturum yok" almalı.
		s.mu.Lock()
		delete(s.sessions, id)
		if s.workspaces[workspace] == id {
			delete(s.workspaces, workspace)
		}
		s.remember(ss)
		s.mu.Unlock()
		ss.finish(final)
		s.cfg.Logger.Info("oturum bitti", "session", id, "type", final.Type, "status", final.Status)
	}()
	s.cfg.Logger.Info("oturum başladı", "session", id, "workspace", workspace)
	return ss, nil
}

func (s *Server) get(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

// remember, biten oturumu saklar; aynı oturumun eski kaydının yerine geçer.
// Çağıran s.mu'yu tutar.
func (s *Server) remember(ss *session) {
	s.recent = slices.DeleteFunc(s.recent, func(o *session) bool { return o.id == ss.id })
	if s.recent = append(s.recent, ss); len(s.recent) > maxRecent {
		s.recent = slices.Delete(s.recent, 0, 1)
	}
}

// finished, yakın zamanda biten oturumu döner.
func (s *Server) finished(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ss := range s.recent {
		if ss.id == id {
			return ss
		}
	}
	return nil
}

// list, canlı oturumları ve (depo varsa) son kayıtlı oturumları, archived ise
// arşivdekileri döner. query doluysa bütün kayıtlarda ilk istek, proje klasörü
// ve model adı aranır. cut, listeye sığmayan oturum kaldığını söyler.
func (s *Server) list(ctx context.Context, archived bool, query string) (out []SessionSummary, cut bool) {
	live := map[string]SessionSummary{}
	if !archived {
		s.mu.Lock()
		for id, ss := range s.sessions {
			live[id] = ss.summary()
		}
		s.mu.Unlock()
	}
	words, limit := strings.Fields(fold(query)), maxListed+1
	if len(words) > 0 {
		limit = 0
	}
	seen := map[string]bool{}
	if s.cfg.Store != nil {
		read := s.cfg.Store.ListSessions
		if archived {
			read = s.cfg.Store.ListArchived
		}
		rows, err := read(ctx, limit)
		if err != nil {
			s.cfg.Logger.Warn("oturum listesi okunamadı", "archived", archived, "err", err)
		}
		for _, r := range rows {
			if len(out) == maxListed {
				cut = true
				break
			}
			sum, request := s.stored(ctx, r)
			if l, ok := live[r.ID]; ok {
				sum.Live, sum.Waiting, sum.Status, sum.Title = true, l.Waiting, l.Status, cmp.Or(sum.Title, l.Title)
			}
			seen[r.ID] = true
			if matches(words, cmp.Or(request, sum.Title), filepath.Base(sum.Workspace), sum.Model) {
				out = append(out, sum)
			}
		}
	}
	for id, l := range live {
		if !seen[id] && matches(words, l.Title, filepath.Base(l.Workspace), l.Model) {
			out = append(out, l)
		}
	}
	return out, cut
}

// stored, kayıtlı oturumun liste satırını ve ilk isteğinin tamamını döner.
func (s *Server) stored(ctx context.Context, r store.SessionInfo) (SessionSummary, string) {
	first, err := s.cfg.Store.FirstMessage(ctx, r.ID)
	if err != nil {
		s.cfg.Logger.Warn("oturumun isteği okunamadı", "session", r.ID, "err", err)
	}
	request := engine.FirstRequest(first)
	return SessionSummary{ID: r.ID, Title: title(request), Status: r.Status, Workspace: r.Workspace, Model: r.Model, CreatedAt: r.CreatedAt}, request
}

// broadcastTo, yalnızca tek bir istemciye mesaj gönderir (onay yanıtının sonucu).
func (s *session) broadcastTo(sub *subscriber, m Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sub.closed {
		return
	}
	m.SessionID = s.id
	select {
	case sub.ch <- m:
	default:
	}
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
