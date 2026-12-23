package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"
)

// maxMessageBytes, sunucudan okunan tek bir JSON-RPC mesajının en fazla
// boyutudur; daha uzun satır bağlantıyı koparır.
const maxMessageBytes = 8 << 20

// ErrServerExited, sunucu süreci kapandığında bekleyen ve sonraki isteklerin
// aldığı hatadır.
var ErrServerExited = errors.New("MCP server exited")

// RPCError, sunucunun döndürdüğü JSON-RPC hata nesnesidir.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("MCP error %d: %s", e.Code, e.Message) }

const (
	codeMethodNotFound             = -32601
	codeUnsupportedProtocolVersion = -32022
)

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcReply struct {
	result json.RawMessage
	err    error
}

// conn, stdio üzerinden satır sınırlı JSON-RPC 2.0 bağlantısıdır. Tek bir
// okuyucu goroutine yanıtları id'lerine göre bekleyen çağrılara dağıtır,
// sunucunun isteklerini ve bildirimlerini yanıtlar.
type conn struct {
	server string
	logger *slog.Logger

	wmu sync.Mutex
	w   io.Writer

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan rpcReply
	err     error // bağlantı kapandıysa nedeni

	done chan struct{}
}

func newConn(server string, r io.Reader, w io.Writer, logger *slog.Logger) *conn {
	c := &conn{server: server, logger: logger, w: w, pending: make(map[int64]chan rpcReply), done: make(chan struct{})}
	go c.readLoop(r)
	return c
}

func (c *conn) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxMessageBytes)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var m rpcMessage
		if err := json.Unmarshal(line, &m); err != nil || m.JSONRPC != "2.0" {
			// Spesifikasyona aykırı (stdout'a log yazan sunucu): yok say.
			c.logger.Debug("MCP sunucusu geçersiz satır yazdı", "server", c.server, "bytes", len(line))
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			c.handleRequest(m)
		case m.Method != "":
			c.handleNotification(m)
		default:
			c.deliver(m)
		}
	}
	err := sc.Err()
	if err == nil {
		err = ErrServerExited
	} else {
		err = fmt.Errorf("%w: %v", ErrServerExited, err)
	}
	c.fail(err)
}

// handleRequest, sunucunun istemciye gönderdiği isteği yanıtlar. İstemci
// hiçbir yetenek bildirmediği için yalnızca ping desteklenir.
func (c *conn) handleRequest(m rpcMessage) {
	reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if m.Method == "ping" {
		reply["result"] = map[string]any{}
	} else {
		c.logger.Debug("MCP sunucusunun isteği desteklenmiyor", "server", c.server, "method", m.Method)
		reply["error"] = RPCError{Code: codeMethodNotFound, Message: "method not supported by client: " + m.Method}
	}
	_ = c.write(reply)
}

func (c *conn) handleNotification(m rpcMessage) {
	switch m.Method {
	case "notifications/tools/list_changed":
		c.logger.Info("MCP sunucusunun araç listesi değişti; yeni araçlar sonraki oturumda görünür", "server", c.server)
	default:
		c.logger.Debug("MCP bildirimi", "server", c.server, "method", m.Method)
	}
}

func (c *conn) deliver(m rpcMessage) {
	id, err := strconv.ParseInt(string(m.ID), 10, 64)
	if err != nil {
		return // bizim göndermediğimiz bir id
	}
	c.mu.Lock()
	ch, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if !ok {
		return // iptal edilmiş ya da zaman aşımına uğramış isteğin geç yanıtı
	}
	if m.Error != nil {
		ch <- rpcReply{err: m.Error}
		return
	}
	ch <- rpcReply{result: m.Result}
}

// fail, bağlantıyı kapalı işaretler ve bekleyen tüm çağrılara hata verir.
func (c *conn) fail(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err = err
	pending := c.pending
	c.pending = make(map[int64]chan rpcReply)
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- rpcReply{err: err}
	}
	close(c.done)
}

// alive, bağlantının açık olup olmadığını söyler.
func (c *conn) alive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err == nil
}

func (c *conn) write(v any) error {
	data, err := json.Marshal(v) // json.Marshal dizgilerdeki satır sonlarını kaçırır: mesaj tek satırdır
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if _, err := c.w.Write(data); err != nil {
		return fmt.Errorf("%w: %v", ErrServerExited, err)
	}
	return nil
}

// notify, yanıt beklenmeyen bir bildirim gönderir.
func (c *conn) notify(method string, params any) error {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	return c.write(msg)
}

// start, bir isteği gönderir; yanıt kanalı ve isteğin id'sini döner.
func (c *conn) start(method string, params any) (int64, chan rpcReply, error) {
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return 0, nil, err
	}
	c.nextID++
	id := c.nextID
	ch := make(chan rpcReply, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if err := c.write(msg); err != nil {
		c.forget(id)
		c.fail(err)
		return 0, nil, err
	}
	return id, ch, nil
}

func (c *conn) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// wait, isteğin yanıtını bekler. ctx biterse sunucuya iptal bildirimi gönderir.
func (c *conn) wait(ctx context.Context, id int64, ch chan rpcReply) (json.RawMessage, error) {
	select {
	case r := <-ch:
		return r.result, r.err
	case <-ctx.Done():
		c.forget(id)
		_ = c.notify("notifications/cancelled", map[string]any{"requestId": id, "reason": ctx.Err().Error()})
		return nil, ctx.Err()
	}
}

// call, bir istek gönderip yanıtını bekler.
func (c *conn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id, ch, err := c.start(method, params)
	if err != nil {
		return nil, err
	}
	return c.wait(ctx, id, ch)
}
