package gateway

import (
	"net"
	"net/netip"
	"sync"
)

// LimitPublicTCP bounds open sockets before net/http allocates a goroutine,
// performs a TLS handshake or reads headers. Keep these limits separate from
// request counts: idle keep-alives consume sockets and HTTP/2 multiplexes.
func LimitPublicTCP(ln net.Listener, total, perSource int) net.Listener {
	return &publicListener{Listener: ln, gate: newAdmission(total, perSource)}
}

type publicListener struct {
	net.Listener
	gate *Admission
}

func (l *publicListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		remote, ok := c.RemoteAddr().(*net.TCPAddr)
		if ok && remote.AddrPort().IsValid() {
			ip := sourceKey(remote.AddrPort().Addr())
			if l.gate.acquire(ip) == 0 {
				return &publicConn{Conn: c, gate: l.gate, ip: ip}, nil
			}
		}
		// Returning an error here would stop Serve or delay other sources.
		c.Close()
	}
}

type publicConn struct {
	net.Conn
	gate *Admission
	ip   netip.Addr
	once sync.Once
}

func (c *publicConn) Close() error {
	err := c.Conn.Close()
	// Keep upgraded streams charged until the underlying connection closes.
	c.once.Do(func() { c.gate.release(c.ip) })
	return err
}
