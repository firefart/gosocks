package socks

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

// ProxyHandler is the interface for handling the proxy requests
type ProxyHandler interface {
	Init(context.Context, Request) (context.Context, io.ReadWriteCloser, *Error)
	ReadFromClient(context.Context, io.ReadCloser, io.WriteCloser) error
	ReadFromRemote(context.Context, io.ReadCloser, io.WriteCloser) error
	Close(context.Context) error
	Refresh(context.Context)
}

// Proxy is the main struct
type Proxy struct {
	ServerAddr string
	// Done is closed when the proxy stops accepting connections. It is created
	// by Start if it is not set.
	Done         chan struct{}
	Proxyhandler ProxyHandler
	Timeout      time.Duration
	Log          Logger

	mu       sync.Mutex
	listener net.Listener // nil if the proxy is not running
}

// Start is the main function to start a proxy. The proxy runs until Stop is
// called, Done is closed or the context is cancelled. Cancelling the context
// also terminates all active connections.
func (p *Proxy) Start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.listener != nil {
		return errors.New("proxy is already running")
	}

	if p.Log == nil {
		p.Log = &NilLogger{} // allow not to set logger
	}

	listener, err := net.Listen("tcp", p.ServerAddr)
	if err != nil {
		return err
	}
	p.listener = listener
	if p.Done == nil || isClosed(p.Done) {
		p.Done = make(chan struct{})
	}

	go func(done <-chan struct{}) {
		select {
		case <-ctx.Done():
		case <-done:
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		// do not touch a newer listener if the proxy was restarted
		if p.listener == listener {
			p.shutdown()
		}
	}(p.Done)
	go p.run(ctx, listener)
	return nil
}

// maxAcceptDelay is the maximum time to wait after a failed accept
const maxAcceptDelay = 1 * time.Second

func (p *Proxy) run(ctx context.Context, listener net.Listener) {
	var delay time.Duration
	for {
		connection, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// back off, as errors like too many open files do not vanish
			// immediately
			delay = min(max(2*delay, 5*time.Millisecond), maxAcceptDelay)
			p.Log.Errorf("Error accepting conn: %v, retrying in %v", err, delay)
			time.Sleep(delay)
			continue
		}
		delay = 0
		go p.handle(ctx, connection)
	}
}

// Stop stops the proxy from accepting new connections. Connections that are
// already established are not interrupted, cancel the context passed to Start
// to terminate them.
func (p *Proxy) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.listener == nil {
		return
	}
	p.Log.Warn("Stopping proxy")
	p.shutdown()
}

// shutdown closes the listener and Done. p.mu must be held and the proxy must
// be running.
func (p *Proxy) shutdown() {
	if err := p.listener.Close(); err != nil {
		p.Log.Errorf("error on closing listener: %v", err)
	}
	p.listener = nil
	if !isClosed(p.Done) {
		close(p.Done)
	}
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}
