package diskwriter

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"
)

// message is one JSON line between the GUI and the helper. The helper's
// first line carries the token; the GUI only ever sends Cancel.
type message struct {
	Token    string  `json:"token,omitempty"`
	Phase    string  `json:"phase,omitempty"`
	Done     int64   `json:"done,omitempty"`
	Total    int64   `json:"total,omitempty"`
	Result   *Result `json:"result,omitempty"`
	Error    string  `json:"error,omitempty"`
	Unusable bool    `json:"unusable,omitempty"`
	Cancel   bool    `json:"cancel,omitempty"`
}

// Result describes a verified write.
type Result struct {
	Written int64  `json:"written"` // decompressed image bytes written and read back
	SHA256  string `json:"sha256"`  // SHA-256 of the decompressed image, matched by the readback
	Image   string `json:"image"`   // image file name
}

const (
	maxMessageBytes = 64 << 10
	helloTimeout    = 10 * time.Second
	tokenLength     = 43 // base64url of 32 random bytes
)

func newToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func validToken(t string) bool {
	if len(t) != tokenLength {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(t)
	return err == nil
}

// conn exchanges messages over a loopback TCP connection.
type conn struct {
	c  net.Conn
	r  *bufio.Reader
	mu sync.Mutex
}

func newConn(c net.Conn) *conn { return &conn{c: c, r: bufio.NewReaderSize(c, 4096)} }

func (c *conn) send(m message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.c.Write(append(b, '\n'))
	return err
}

func (c *conn) read() (message, error) {
	var line []byte
	for {
		part, more, err := c.r.ReadLine()
		if err != nil {
			return message{}, err
		}
		line = append(line, part...)
		if len(line) > maxMessageBytes {
			return message{}, errors.New("helper message too long")
		}
		if !more {
			break
		}
	}
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		return message{}, fmt.Errorf("invalid helper message: %w", err)
	}
	return m, nil
}

func (c *conn) Close() error { return c.c.Close() }

// helperListener waits on 127.0.0.1 for the one helper that knows the token.
type helperListener struct {
	ln    *net.TCPListener
	token string
}

func listenHelper() (*helperListener, error) {
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	return &helperListener{ln: ln, token: token}, nil
}

func (l *helperListener) port() int { return l.ln.Addr().(*net.TCPAddr).Port }

func (l *helperListener) Close() error { return l.ln.Close() }

var errHelperTimeout = errors.New("the writer helper did not start; if you declined the administrator prompt, nothing was written")

// accept returns the first connection that presents the token, compared in
// constant time, and then stops listening so the token cannot be reused.
// Connections with a wrong token are dropped.
func (l *helperListener) accept(deadline time.Time) (*conn, error) {
	defer l.ln.Close()
	for {
		if err := l.ln.SetDeadline(deadline); err != nil {
			return nil, err
		}
		c, err := l.ln.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return nil, errHelperTimeout
			}
			return nil, err
		}
		hc := newConn(c)
		c.SetReadDeadline(time.Now().Add(helloTimeout))
		hello, err := hc.read()
		if err != nil || subtle.ConstantTimeCompare([]byte(hello.Token), []byte(l.token)) != 1 {
			c.Close()
			continue
		}
		c.SetReadDeadline(time.Time{})
		return hc, nil
	}
}

// dialGUI connects the helper to the GUI and presents the token.
func dialGUI(port int, token string) (*conn, error) {
	if port <= 0 || port > 65535 {
		return nil, errors.New("invalid progress port")
	}
	c, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("connect to TC002 Setup: %w", err)
	}
	hc := newConn(c)
	if err := hc.send(message{Token: token}); err != nil {
		c.Close()
		return nil, err
	}
	return hc, nil
}
