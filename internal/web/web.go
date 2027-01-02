// Package web, tarayıcıdaki kokpittir. Daemon'ın Unix soketinin sıradan bir
// istemcisidir: her HTTP isteği sokete bir mesaj olarak gider. Böylece onay,
// redaksiyon, workspace kilidi ve audit kuralları terminaldekiyle aynıdır ve
// tarayıcı ham komut çalıştıramaz.
//
// Erişim: yalnızca bu bilgisayarda dinler ve her başlangıçta üretilen bir
// anahtar ister. Anahtar adresin # bölümünde taşınır; tarayıcı bu bölümü
// sunucuya ya da başka bir siteye göndermez.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/syhgorath/agatha/internal/daemon"
)

// DefaultAddr, kokpitin varsayılan adresidir.
const DefaultAddr = "127.0.0.1:8080"

const maxBody = 1 << 20

//go:embed static
var static embed.FS

// ErrNotLoopback, başka bilgisayarlara açılacak bir adres verildiğinde döner:
// bağlantı şifresizdir.
var ErrNotLoopback = errors.New("web cockpit only listens on this machine (127.0.0.1 or [::1])")

// Server, kokpitin HTTP sunucusudur.
type Server struct {
	socket, token string
	ln            net.Listener
}

// Listen, addr'ı açar ve anahtarı üretir. socket, daemon'ın soketidir.
func Listen(addr, socket string) (*Server, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, ErrNotLoopback
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return &Server{socket: socket, token: hex.EncodeToString(key), ln: ln}, nil
}

// URL, anahtarı da taşıyan giriş adresidir.
func (s *Server) URL() string { return fmt.Sprintf("http://%s/#%s", s.ln.Addr(), s.token) }

// Serve, ctx iptal edilene kadar istekleri yanıtlar.
func (s *Server) Serve(ctx context.Context) error {
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	if err := srv.Serve(s.ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) handler() http.Handler {
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err) // gömülü dizin derlemede vardır
	}
	api := http.NewServeMux()
	api.HandleFunc("GET /api/sessions", func(w http.ResponseWriter, r *http.Request) {
		s.once(w, daemon.Message{Type: daemon.TypeList, Archived: r.URL.Query().Get("archived") == "1"})
	})
	// Aranan kelimeler de gövdede taşınır (aşağıdaki folders gibi).
	api.HandleFunc("POST /api/search", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Query    string `json:"query"`
			Archived bool   `json:"archived"`
		}
		if decode(w, r, &b) {
			s.once(w, daemon.Message{Type: daemon.TypeList, Query: b.Query, Archived: b.Archived})
		}
	})
	for _, t := range []string{daemon.TypeArchive, daemon.TypeUnarchive} {
		api.HandleFunc("POST /api/sessions/{id}/"+t, func(w http.ResponseWriter, r *http.Request) {
			s.once(w, daemon.Message{Type: t, SessionID: r.PathValue("id")})
		})
	}
	// Kimliği boş bir istek yanlışlıkla buraya düşmesin diye ayrı adrestedir.
	api.HandleFunc("POST /api/archive-finished", func(w http.ResponseWriter, r *http.Request) {
		s.once(w, daemon.Message{Type: daemon.TypeArchive})
	})
	api.HandleFunc("DELETE /api/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.once(w, daemon.Message{Type: daemon.TypeDelete, SessionID: r.PathValue("id")})
	})
	api.HandleFunc("GET /api/sessions/{id}/history", func(w http.ResponseWriter, r *http.Request) {
		s.once(w, daemon.Message{Type: daemon.TypeHistory, SessionID: r.PathValue("id")})
	})
	api.HandleFunc("GET /api/sessions/{id}/diff", func(w http.ResponseWriter, r *http.Request) {
		s.once(w, daemon.Message{Type: daemon.TypeDiff, SessionID: r.PathValue("id")})
	})
	api.HandleFunc("GET /api/models", func(w http.ResponseWriter, r *http.Request) {
		s.once(w, daemon.Message{Type: daemon.TypeModels})
	})
	api.HandleFunc("GET /api/projects", func(w http.ResponseWriter, r *http.Request) {
		s.once(w, daemon.Message{Type: daemon.TypeProjects})
	})
	api.HandleFunc("GET /api/plugins", func(w http.ResponseWriter, r *http.Request) {
		s.once(w, daemon.Message{Type: daemon.TypePlugins})
	})
	api.HandleFunc("POST /api/plugins/{name}/enable", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Digest string `json:"digest"`
		}
		if decode(w, r, &b) {
			s.once(w, daemon.Message{Type: daemon.TypePlugins, Op: daemon.OpPluginEnable, RecordID: r.PathValue("name"), Digest: b.Digest})
		}
	})
	api.HandleFunc("POST /api/plugins/{name}/disable", func(w http.ResponseWriter, r *http.Request) {
		s.once(w, daemon.Message{Type: daemon.TypePlugins, Op: daemon.OpPluginDisable, RecordID: r.PathValue("name")})
	})
	// Yol gövdede taşınır: adres, tarayıcı geçmişine ve loglara düşebilir.
	api.HandleFunc("POST /api/folders", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Path string `json:"path"`
		}
		if decode(w, r, &b) {
			s.once(w, daemon.Message{Type: daemon.TypeFolders, Workspace: expandHome(b.Path)})
		}
	})
	api.HandleFunc("POST /api/sessions", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Prompt    string   `json:"prompt"`
			Workspace string   `json:"workspace"`
			Model     string   `json:"model"`
			ReadOnly  bool     `json:"read_only"`
			Goal      string   `json:"goal"`
			Op        string   `json:"op"`
			RecordID  string   `json:"record_id"`
			Args      []string `json:"args"`
		}
		if decode(w, r, &b) {
			s.stream(w, r, daemon.Message{Type: daemon.TypeStart, Prompt: b.Prompt, Workspace: expandHome(b.Workspace), Model: b.Model, ReadOnly: b.ReadOnly, Goal: b.Goal, Op: b.Op, RecordID: b.RecordID, Args: b.Args, Replay: true})
		}
	})
	api.HandleFunc("POST /api/board", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Workspace string   `json:"workspace"`
			Op        string   `json:"op"`
			RecordID  string   `json:"record_id"`
			Args      []string `json:"args"`
			Deep      bool     `json:"deep"`
		}
		if decode(w, r, &b) {
			s.once(w, daemon.Message{Type: daemon.TypeBoard, Workspace: expandHome(b.Workspace), Op: b.Op, RecordID: b.RecordID, Args: b.Args, Deep: b.Deep})
		}
	})
	api.HandleFunc("POST /api/sessions/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Prompt string `json:"prompt"`
		}
		if decode(w, r, &b) {
			s.stream(w, r, daemon.Message{Type: daemon.TypeResume, SessionID: r.PathValue("id"), Prompt: b.Prompt, Replay: true})
		}
	})
	api.HandleFunc("GET /api/sessions/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		s.stream(w, r, daemon.Message{Type: daemon.TypeAttach, SessionID: r.PathValue("id"), Replay: true})
	})
	api.HandleFunc("POST /api/sessions/{id}/approve", func(w http.ResponseWriter, r *http.Request) {
		m := daemon.Message{}
		if !decode(w, r, &m) {
			return
		}
		if m.ApprovalID == "" {
			fail(w, http.StatusBadRequest, daemon.Message{Type: daemon.TypeError, Code: daemon.ErrCodeBadReq, Error: "approval_id is required"})
			return
		}
		s.once(w, daemon.Message{Type: daemon.TypeApprove, SessionID: r.PathValue("id"), ApprovalID: m.ApprovalID, Responses: m.Responses})
	})
	api.HandleFunc("POST /api/sessions/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		s.once(w, daemon.Message{Type: daemon.TypeCancel, SessionID: r.PathValue("id")})
	})
	api.HandleFunc("POST /api/sessions/{id}/jobs/{job}/stop", func(w http.ResponseWriter, r *http.Request) {
		job, _ := strconv.Atoi(r.PathValue("job")) // 0: böyle bir iş yoktur
		s.once(w, daemon.Message{Type: daemon.TypeStopJob, SessionID: r.PathValue("id"), JobID: job})
	})

	mux := http.NewServeMux()
	mux.Handle("/", http.FileServerFS(files))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(key), []byte(s.token)) != 1 {
			fail(w, http.StatusUnauthorized, daemon.Message{Type: daemon.TypeError, Code: "ERR_UNAUTHORIZED", Error: "invalid key"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		api.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Başka bir sitenin kendi alan adını 127.0.0.1'e yönlendirmesine
		// (DNS rebinding) karşı yalnızca gerçek adres kabul edilir.
		if r.Host != s.ln.Addr().String() {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}

// expandHome, "~/proje" ve "~" yazımını çözer; bunu normalde kabuk yapar.
func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~"); ok && (rest == "" || rest[0] == '/') {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		fail(w, http.StatusBadRequest, daemon.Message{Type: daemon.TypeError, Code: daemon.ErrCodeBadReq, Error: "invalid JSON"})
		return false
	}
	return true
}

func fail(w http.ResponseWriter, status int, m daemon.Message) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(m)
}

// refused, daemon'ın reddini HTTP durumuna çevirir.
func refused(w http.ResponseWriter, m daemon.Message) {
	status := http.StatusBadRequest
	switch m.Code {
	case daemon.ErrCodeNotFound:
		status = http.StatusNotFound
	case daemon.ErrCodeBusy, daemon.ErrCodeInUse:
		status = http.StatusConflict
	}
	fail(w, status, m)
}

func unavailable(w http.ResponseWriter, err error) {
	fail(w, http.StatusBadGateway, daemon.Message{Type: daemon.TypeError, Code: "ERR_DAEMON", Error: err.Error()})
}

// once, tek yanıtlı bir isteği daemon'a iletir.
func (s *Server) once(w http.ResponseWriter, req daemon.Message) {
	m, err := daemon.Request(s.socket, req)
	switch {
	case err != nil:
		unavailable(w, err)
	case m.Type == daemon.TypeError:
		refused(w, m)
	default:
		fail(w, http.StatusOK, m)
	}
}

// stream, oturumun mesajlarını satır başına bir JSON olarak tarayıcıya
// aktarır. Sekme kapanırsa oturum daemon'da sürer.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, req daemon.Message) {
	c, err := daemon.Dial(s.socket)
	if err != nil {
		unavailable(w, err)
		return
	}
	defer c.Close()
	stop := context.AfterFunc(r.Context(), func() { c.Close() })
	defer stop()
	if err := c.Send(req); err != nil {
		unavailable(w, err)
		return
	}
	m, err := c.Recv()
	if err != nil {
		unavailable(w, err)
		return
	}
	if m.Type == daemon.TypeError && m.Code != daemon.ErrCodeFailed {
		refused(w, m)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	flush := http.NewResponseController(w)
	for ; err == nil; m, err = c.Recv() {
		var line bytes.Buffer
		if json.NewEncoder(&line).Encode(m) != nil {
			return
		}
		if _, err := w.Write(line.Bytes()); err != nil {
			return
		}
		_ = flush.Flush()
	}
}
