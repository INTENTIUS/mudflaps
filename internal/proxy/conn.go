package proxy

import (
	"net"
	"sync"
	"time"
)

// idleListener hands out connections that close after a period without
// traffic in either direction — Fly's proxy does the same — including
// connections upgraded to WebSocket, and remembers them so a shutdown can cut
// the ones still open.
type idleListener struct {
	net.Listener
	timeout time.Duration

	mu    sync.Mutex
	conns map[*idleConn]struct{}
}

// Accept wraps each new connection.
func (l *idleListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	ic := &idleConn{Conn: c, timeout: l.timeout, owner: l}
	_ = c.SetDeadline(time.Now().Add(l.timeout))
	l.mu.Lock()
	l.conns[ic] = struct{}{}
	l.mu.Unlock()
	return ic, nil
}

// closeAll closes every connection still open.
func (l *idleListener) closeAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for c := range l.conns {
		_ = c.Conn.Close()
	}
}

// idleConn pushes its deadline forward on every read and write, in both
// directions at once, so a connection only dies when nothing moves at all.
// Deadlines set by the HTTP server are ignored: this one owns them.
type idleConn struct {
	net.Conn
	timeout time.Duration
	owner   *idleListener
	once    sync.Once
}

func (c *idleConn) Read(b []byte) (int, error) {
	_ = c.Conn.SetDeadline(time.Now().Add(c.timeout))
	return c.Conn.Read(b)
}

func (c *idleConn) Write(b []byte) (int, error) {
	_ = c.Conn.SetDeadline(time.Now().Add(c.timeout))
	return c.Conn.Write(b)
}

// SetDeadline keeps only a deadline sooner than the idle one; clearing a
// deadline is ignored (see capDeadline).
func (c *idleConn) SetDeadline(t time.Time) error {
	return c.capDeadline(t, c.Conn.SetDeadline)
}

// SetReadDeadline is SetDeadline for reads.
func (c *idleConn) SetReadDeadline(t time.Time) error {
	return c.capDeadline(t, c.Conn.SetReadDeadline)
}

// SetWriteDeadline is SetDeadline for writes.
func (c *idleConn) SetWriteDeadline(t time.Time) error {
	return c.capDeadline(t, c.Conn.SetWriteDeadline)
}

// capDeadline applies t unless it is later than the idle limit or zero, in
// which case the idle limit applies.
func (c *idleConn) capDeadline(t time.Time, set func(time.Time) error) error {
	limit := time.Now().Add(c.timeout)
	if t.IsZero() || t.After(limit) {
		t = limit
	}
	return set(t)
}

// Close closes the connection and forgets it.
func (c *idleConn) Close() error {
	c.once.Do(func() {
		c.owner.mu.Lock()
		delete(c.owner.conns, c)
		c.owner.mu.Unlock()
	})
	return c.Conn.Close()
}
