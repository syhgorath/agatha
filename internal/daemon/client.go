package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"time"
)

// Client, daemon'a tek bir bağlantıdır.
type Client struct {
	conn net.Conn
	sc   *bufio.Scanner
	enc  *json.Encoder
}

// Dial, daemon soketine bağlanır.
func Dial(socketPath string) (*Client, error) {
	conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("daemon'a bağlanılamadı (%s): %w; başlatmak için: agentd serve", socketPath, err)
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 0, 64*1024), maxMessageBytes)
	return &Client{conn: conn, sc: sc, enc: json.NewEncoder(conn)}, nil
}

// Send, bir mesaj gönderir.
func (c *Client) Send(m Message) error { return c.enc.Encode(m) }

// Recv, sıradaki mesajı okur. Bağlantı kapanırsa hata döner.
func (c *Client) Recv() (Message, error) {
	if !c.sc.Scan() {
		if err := c.sc.Err(); err != nil {
			return Message{}, err
		}
		return Message{}, fmt.Errorf("daemon bağlantısı kapandı")
	}
	var m Message
	err := json.Unmarshal(c.sc.Bytes(), &m)
	return m, err
}

// Close, bağlantıyı kapatır.
func (c *Client) Close() error { return c.conn.Close() }

// Request, tek seferlik bir istek gönderip yanıtını döner (list, cancel, approve).
func Request(socketPath string, m Message) (Message, error) {
	c, err := Dial(socketPath)
	if err != nil {
		return Message{}, err
	}
	defer c.Close()
	if err := c.Send(m); err != nil {
		return Message{}, err
	}
	return c.Recv()
}
