package socks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testDeadline = 5 * time.Second

// startRemote accepts a single connection and passes it to handler
func startRemote(t *testing.T, network, addr string, handler func(*net.TCPConn)) *net.TCPAddr {
	t.Helper()
	l, err := net.Listen(network, addr)
	if err != nil {
		t.Skipf("can not listen on %s: %v", addr, err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		handler(c.(*net.TCPConn))
	}()
	return l.Addr().(*net.TCPAddr)
}

// dialProxy starts a proxy and returns a raw connection to it
func dialProxy(t *testing.T, ctx context.Context, h ProxyHandler) *net.TCPConn {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	p := &Proxy{ServerAddr: freeAddr(t), Timeout: time.Second, Proxyhandler: h}
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Stop()
		cancel()
	})
	return dial(t, p.ServerAddr)
}

func dial(t *testing.T, addr string) *net.TCPConn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if err := c.SetDeadline(time.Now().Add(testDeadline)); err != nil {
		t.Fatal(err)
	}
	return c.(*net.TCPConn)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func requestFor(addr *net.TCPAddr) []byte {
	buf := []byte{0x05, 0x01, 0x00}
	if ip := addr.IP.To4(); ip != nil {
		buf = append(append(buf, 0x01), ip...)
	} else {
		buf = append(append(buf, 0x04), addr.IP.To16()...)
	}
	return append(buf, byte(addr.Port>>8), byte(addr.Port))
}

func mustWrite(t *testing.T, w io.Writer, data []byte) {
	t.Helper()
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, r io.Reader, n int) []byte {
	t.Helper()
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		t.Fatal(err)
	}
	return buf
}

// readReplies reads the replies to the header and to the request
func readReplies(t *testing.T, c net.Conn, request []byte) {
	t.Helper()
	if got := mustRead(t, c, 2); !bytes.Equal(got, []byte{0x05, 0x00}) {
		t.Fatalf("unexpected header reply %#v", got)
	}
	// the reply contains the address of the request
	if got := mustRead(t, c, len(request)); got[1] != 0x00 {
		t.Fatalf("unexpected request reply %#v", got)
	}
}

func connect(t *testing.T, c net.Conn, addr *net.TCPAddr) {
	t.Helper()
	mustWrite(t, c, []byte{0x05, 0x01, 0x00})
	req := requestFor(addr)
	go func() {
		time.Sleep(10 * time.Millisecond)
		_, _ = c.Write(req)
	}()
	readReplies(t, c, req)
}

func echo(c *net.TCPConn) { _, _ = io.Copy(c, c) }

func TestStop(t *testing.T) {
	stops := map[string]func(*Proxy, context.CancelFunc){
		"stop":           func(p *Proxy, _ context.CancelFunc) { p.Stop(); p.Stop() },
		"close done":     func(p *Proxy, _ context.CancelFunc) { close(p.Done) },
		"cancel context": func(_ *Proxy, cancel context.CancelFunc) { cancel() },
	}
	for name, stop := range stops {
		for _, done := range []chan struct{}{nil, make(chan struct{})} {
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				p := &Proxy{ServerAddr: freeAddr(t), Done: done, Timeout: time.Second, Proxyhandler: DefaultHandler{}}
				p.Stop() // must not panic if not started
				if err := p.Start(ctx); err != nil {
					t.Fatal(err)
				}
				if p.Done == nil {
					t.Fatal("Done is not set")
				}
				stopped := p.Done
				stop(p, cancel)
				select {
				case <-stopped:
				case <-time.After(testDeadline):
					t.Fatal("Done was not closed")
				}
				// closing Done directly stops the proxy asynchronously
				end := time.Now().Add(testDeadline)
				for {
					c, err := net.Dial("tcp", p.ServerAddr)
					if err != nil {
						break
					}
					c.Close()
					if time.Now().After(end) {
						t.Fatal("proxy still accepts connections")
					}
					time.Sleep(5 * time.Millisecond)
				}
			})
		}
	}
}

func TestRestart(t *testing.T) {
	addr := startRemote(t, "tcp", "127.0.0.1:0", echo)
	p := &Proxy{ServerAddr: freeAddr(t), Timeout: time.Second, Proxyhandler: DefaultHandler{Timeout: time.Second}}
	if err := p.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := p.Start(context.Background()); err == nil {
		t.Error("expected an error when starting twice")
	}
	p.Stop()
	if err := p.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	connect(t, dial(t, p.ServerAddr), addr)
}

func TestContextCancelTerminatesConnections(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := startRemote(t, "tcp", "127.0.0.1:0", echo)
	c := dialProxy(t, ctx, DefaultHandler{}) // no idle timeout
	connect(t, c, addr)
	cancel()
	if _, err := c.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Errorf("connection was not terminated: %v", err)
	}
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

func TestGetDestinationString(t *testing.T) {
	tests := []struct {
		addressType RequestAddressType
		addr        []byte
		want        string
	}{
		{RequestAddressTypeIPv4, net.IPv4(127, 0, 0, 1).To4(), "127.0.0.1:80"},
		{RequestAddressTypeIPv6, net.IPv6loopback, "[::1]:80"},
		{RequestAddressTypeDomainname, []byte("example.com"), "example.com:80"},
	}
	for _, tt := range tests {
		r := Request{AddressType: tt.addressType, DestinationAddress: tt.addr, DestinationPort: 80}
		if got := r.GetDestinationString(); got != tt.want {
			t.Errorf("got %q, want %q", got, tt.want)
		}
	}
}

func TestIPv6Connect(t *testing.T) {
	addr := startRemote(t, "tcp6", "[::1]:0", echo)
	c := dialProxy(t, context.Background(), DefaultHandler{Timeout: time.Second})
	connect(t, c, addr)
	mustWrite(t, c, []byte("ping"))
	if got := mustRead(t, c, 4); string(got) != "ping" {
		t.Errorf("got %q", got)
	}
}

func TestDefaultHandlerWithoutLogger(t *testing.T) {
	const size = 5 * bufferSize
	addr := startRemote(t, "tcp", "127.0.0.1:0", echo)
	c := dialProxy(t, context.Background(), DefaultHandler{Timeout: time.Second})
	connect(t, c, addr)
	go func() { _, _ = c.Write(make([]byte, size)) }()
	mustRead(t, c, size)
}

// Traffic in only one direction must keep the whole connection alive.
func TestActiveConnectionOutlivesTimeout(t *testing.T) {
	const chunks = 20
	addr := startRemote(t, "tcp", "127.0.0.1:0", func(r *net.TCPConn) {
		for range chunks {
			_, _ = r.Write([]byte("x"))
			time.Sleep(50 * time.Millisecond)
		}
		// the opposite direction must still work
		_, _ = io.CopyN(r, r, 4)
	})
	c := dialProxy(t, context.Background(), DefaultHandler{Timeout: 300 * time.Millisecond})
	connect(t, c, addr)
	mustRead(t, c, chunks)
	mustWrite(t, c, []byte("ping"))
	if got := mustRead(t, c, 4); string(got) != "ping" {
		t.Errorf("got %q", got)
	}
}

func TestIdleConnectionIsClosed(t *testing.T) {
	addr := startRemote(t, "tcp", "127.0.0.1:0", echo)
	c := dialProxy(t, context.Background(), DefaultHandler{Timeout: 100 * time.Millisecond})
	connect(t, c, addr)
	if got, err := io.ReadAll(c); isTimeout(err) || len(got) != 0 {
		t.Errorf("got %q, %v, want a closed connection", got, err)
	}
}

func TestNoErrorReplyInData(t *testing.T) {
	addr := startRemote(t, "tcp", "127.0.0.1:0", func(r *net.TCPConn) {
		_, _ = r.Write([]byte("data"))
		time.Sleep(100 * time.Millisecond)
		_ = r.SetLinger(0) // reset the connection on close
	})
	c := dialProxy(t, context.Background(), DefaultHandler{Timeout: 2 * time.Second})
	connect(t, c, addr)
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(c); string(got) != "data" {
		t.Errorf("got %q, want %q", got, "data")
	}
}

func TestRemoteCloseIsForwarded(t *testing.T) {
	addr := startRemote(t, "tcp", "127.0.0.1:0", func(r *net.TCPConn) { _, _ = r.Write([]byte("hi")) })
	c := dialProxy(t, context.Background(), DefaultHandler{Timeout: 3 * time.Second})
	connect(t, c, addr)
	start := time.Now()
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "hi" {
		t.Errorf("got %q, %v", got, err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("close was only forwarded after %v", d)
	}
}

func TestClientHalfClose(t *testing.T) {
	addr := startRemote(t, "tcp", "127.0.0.1:0", func(r *net.TCPConn) {
		question, _ := io.ReadAll(r)
		_, _ = r.Write(append([]byte("answer to "), question...))
	})
	c := dialProxy(t, context.Background(), DefaultHandler{Timeout: time.Second})
	connect(t, c, addr)
	mustWrite(t, c, []byte("question"))
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(c); err != nil || string(got) != "answer to question" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestMessageFraming(t *testing.T) {
	t.Run("everything in one packet", func(t *testing.T) {
		addr := startRemote(t, "tcp", "127.0.0.1:0", echo)
		c := dialProxy(t, context.Background(), DefaultHandler{Timeout: time.Second})
		req := requestFor(addr)
		mustWrite(t, c, append(append([]byte{0x05, 0x01, 0x00}, req...), "early"...))
		readReplies(t, c, req)
		if got := mustRead(t, c, 5); string(got) != "early" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("single bytes", func(t *testing.T) {
		addr := startRemote(t, "tcp", "127.0.0.1:0", echo)
		c := dialProxy(t, context.Background(), DefaultHandler{Timeout: time.Second})
		req := requestFor(addr)
		for _, b := range append([]byte{0x05, 0x01, 0x00}, req...) {
			mustWrite(t, c, []byte{b})
			time.Sleep(5 * time.Millisecond)
		}
		readReplies(t, c, req)
	})
}

func TestRequestErrorReply(t *testing.T) {
	tests := []struct {
		name    string
		request []byte
		want    RequestReplyReason
	}{
		{"bind", []byte{0x05, 0x02, 0x00, 0x01, 127, 0, 0, 1, 0, 80}, RequestReplyCommandNotSupported},
		{"unknown address type", []byte{0x05, 0x01, 0x00, 0x09, 1, 2, 3, 4, 5, 6}, RequestReplyAddressTypeNotSupported},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			if err := client.SetDeadline(time.Now().Add(testDeadline)); err != nil {
				t.Fatal(err)
			}
			p := &Proxy{Timeout: time.Second, Log: &NilLogger{}}
			go p.handle(context.Background(), server)
			mustWrite(t, client, []byte{0x05, 0x01, 0x00})
			mustRead(t, client, 2)
			go func() { _, _ = client.Write(tt.request) }()
			if got := mustRead(t, client, 10); got[1] != tt.want.Value() {
				t.Errorf("got reply %#x, want %#x", got[1], tt.want.Value())
			}
		})
	}
}

func TestReadRequestLeavesRemainingData(t *testing.T) {
	for _, req := range [][]byte{
		buildRequest(RequestAddressTypeIPv4, net.IPv4(127, 0, 0, 1).To4()),
		buildRequest(RequestAddressTypeIPv6, net.IPv6loopback),
		buildRequest(RequestAddressTypeDomainname, []byte(strings.Repeat("a", 255))),
	} {
		r := bytes.NewReader(append(bytes.Clone(req), "rest"...))
		got, err := readRequest(r)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, req) {
			t.Errorf("got %#v, want %#v", got, req)
		}
		if rest, _ := io.ReadAll(r); string(rest) != "rest" {
			t.Errorf("got remaining data %q", rest)
		}
	}
}

// errorLogger records everything logged as an error
type errorLogger struct {
	NilLogger
	mu     sync.Mutex
	errors []string
}

func (l *errorLogger) Error(args ...any) { l.Errorf("%s", fmt.Sprint(args...)) }

func (l *errorLogger) Errorf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, fmt.Sprintf(format, args...))
}

func TestExpectedCloseIsNotLoggedAsError(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
		cancel  bool
	}{
		{"idle timeout", 50 * time.Millisecond, false},
		{"context cancelled", testDeadline, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			addr := startRemote(t, "tcp", "127.0.0.1:0", echo)
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			c := dial(t, l.Addr().String())
			server, err := l.Accept()
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			log := &errorLogger{}
			p := &Proxy{Timeout: time.Second, Log: log, Proxyhandler: DefaultHandler{Timeout: tt.timeout}}
			done := make(chan struct{})
			go func() {
				defer close(done)
				p.handle(ctx, server)
			}()
			connect(t, c, addr)
			// make sure the copy is running
			mustWrite(t, c, []byte("x"))
			mustRead(t, c, 1)
			if tt.cancel {
				cancel()
			}
			select {
			case <-done:
			case <-time.After(testDeadline):
				t.Fatal("handler did not return")
			}
			if len(log.errors) != 0 {
				t.Errorf("unexpected errors logged: %q", log.errors)
			}
		})
	}
}

// failingListener fails every Accept until it is closed
type failingListener struct {
	accepts atomic.Int64
	closed  atomic.Bool
}

func (l *failingListener) Accept() (net.Conn, error) {
	l.accepts.Add(1)
	if l.closed.Load() {
		return nil, net.ErrClosed
	}
	return nil, errors.New("too many open files")
}
func (l *failingListener) Close() error   { l.closed.Store(true); return nil }
func (l *failingListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestAcceptErrorBackoff(t *testing.T) {
	l := &failingListener{}
	p := &Proxy{Log: &NilLogger{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.run(context.Background(), l)
	}()
	time.Sleep(100 * time.Millisecond)
	// 5ms, 10ms, 20ms, 40ms, 80ms
	if n := l.accepts.Load(); n > 6 {
		t.Errorf("accept was called %d times in 100ms", n)
	}
	l.Close()
	select {
	case <-done:
	case <-time.After(testDeadline):
		t.Error("accept loop did not stop")
	}
}
