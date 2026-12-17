package proxy

import (
	"bufio"
	"crypto/tls"
	"net"
	"sync"
	"time"
)

const (
	// tlsHandshakeRecordType is the first byte of every TLS ClientHello.
	tlsHandshakeRecordType = 0x16
	sniffFirstByteTimeout  = 30 * time.Second
)

// ServingListener wraps ln so the relay port speaks both TLS (curl, git, gh,
// node, requests) and plain-HTTP CONNECT (Python urllib and http.client, which
// cannot do TLS to a proxy). The per-kick key is a pod-network bearer for
// read-only, repo-scoped access; the destination leg stays TLS either way.
func (r *SandboxReadRelay) ServingListener(ln net.Listener) net.Listener {
	return &sniffListener{Listener: ln, cfg: r.TLSConfig()}
}

type sniffListener struct {
	net.Listener
	cfg *tls.Config
}

func (l *sniffListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &sniffConn{Conn: c, cfg: l.cfg}, nil
}

// sniffConn picks TLS or plaintext on its first Read so a slow client never
// blocks the accept loop.
type sniffConn struct {
	net.Conn
	cfg  *tls.Config
	once sync.Once
	r    interface {
		Read([]byte) (int, error)
	}
	w interface {
		Write([]byte) (int, error)
	}
	tlsConn *tls.Conn
}

func (c *sniffConn) init() {
	c.once.Do(func() {
		br := bufio.NewReader(c.Conn)
		_ = c.Conn.SetReadDeadline(time.Now().Add(sniffFirstByteTimeout))
		b, err := br.Peek(1)
		_ = c.Conn.SetReadDeadline(time.Time{})
		if err == nil && b[0] == tlsHandshakeRecordType {
			c.tlsConn = tls.Server(&bufferedConn{Conn: c.Conn, br: br}, c.cfg)
			c.r, c.w = c.tlsConn, c.tlsConn
			return
		}
		c.r, c.w = br, c.Conn
	})
}

func (c *sniffConn) Read(p []byte) (int, error) {
	c.init()
	return c.r.Read(p)
}

func (c *sniffConn) Write(p []byte) (int, error) {
	c.init()
	return c.w.Write(p)
}

func (c *sniffConn) Close() error {
	if c.tlsConn != nil {
		return c.tlsConn.Close()
	}
	return c.Conn.Close()
}

type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.br.Read(p) }
