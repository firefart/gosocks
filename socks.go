package socks

// https://tools.ietf.org/html/rfc1928

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
)

func (p *Proxy) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	defer func() {
		p.Log.Debug("client connection closed")
	}()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	p.Log.Debugf("got connection from %s", conn.RemoteAddr().String())

	if err := p.socks(ctx, conn); err != nil {
		// send error reply
		p.Log.Errorf("socks error: %v", err.Err)
		if err := p.socksErrorReply(ctx, conn, err.Reason); err != nil {
			p.Log.Error(err)
			return
		}
	}
}

func (p *Proxy) socks(ctx context.Context, conn net.Conn) *Error {
	if err := p.handleConnect(ctx, conn); err != nil {
		return err
	}

	request, err := p.handleRequest(ctx, conn)
	if err != nil {
		return err
	}

	p.Log.Infof("Connecting to %s", request.GetDestinationString())

	// Should we assume connection succeed here?
	ctx, remote, err := p.Proxyhandler.Init(ctx, *request)
	if err != nil {
		return err
	}
	defer func() {
		if err := p.Proxyhandler.Close(ctx); err != nil {
			p.Log.Errorf("error on close: %v", err)
		}
	}()
	closeConns := sync.OnceFunc(func() {
		conn.Close()
		remote.Close()
	})
	defer closeConns()
	// unblock pending reads and writes when the proxy is terminated
	stopAfterFunc := context.AfterFunc(ctx, closeConns)
	defer stopAfterFunc()
	p.Log.Infof("Connection established %s - %s", conn.RemoteAddr().String(), request.GetDestinationString())

	// From here on errors are only logged and not returned: the client already
	// got its reply, so an error reply would end up in the proxied data.
	if err := p.handleRequestReply(ctx, conn, request); err != nil {
		p.Log.Errorf("socks error: %v", err.Err)
		return nil
	}

	p.Log.Debug("beginning of data copy")

	ctx2, cancel := context.WithCancel(ctx)
	defer cancel()
	go p.Proxyhandler.Refresh(ctx2)

	wg := &sync.WaitGroup{}
	wg.Go(func() {
		if err := p.Proxyhandler.ReadFromClient(ctx2, conn, remote); err != nil {
			p.logCopyError("Client to Remote", err)
		}
		// The client sends no more data. The remote might still be answering,
		// so only signal the end of the input.
		p.closeWrite(remote)
	})
	wg.Go(func() {
		if err := p.Proxyhandler.ReadFromRemote(ctx2, remote, conn); err != nil {
			p.logCopyError("Remote to Client", err)
			// the client can not get a complete answer anymore
			closeConns()
			return
		}
		p.closeWrite(conn)
	})

	p.Log.Debug("waiting for copy to finish")
	wg.Wait()
	p.Log.Debug("end of connection handling")

	return nil
}

// logCopyError logs errors that are part of the normal connection lifecycle
// with a lower level
func (p *Proxy) logCopyError(direction string, err error) {
	switch {
	case errors.Is(err, ErrIdleTimeout):
		p.Log.Infof("closing copy from %s: %v", direction, err)
	case errors.Is(err, net.ErrClosed), errors.Is(err, context.Canceled):
		// closed by ourselves, the reason was already logged
		p.Log.Debugf("copy from %s stopped: %v", direction, err)
	default:
		p.Log.Errorf("error on copy from %s: %v", direction, err)
	}
}

// closeWrite signals the end of the data to the other side if the connection
// supports closing only the write side.
func (p *Proxy) closeWrite(conn io.Writer) {
	c, ok := conn.(interface{ CloseWrite() error })
	if !ok {
		return
	}
	if err := c.CloseWrite(); err != nil {
		p.Log.Debugf("could not close write side: %v", err)
	}
}

func (p *Proxy) socksErrorReply(ctx context.Context, conn io.ReadWriteCloser, reason RequestReplyReason) error {
	// send error reply
	repl, err := requestReply(nil, reason)
	if err != nil {
		return err
	}
	err = connectionWrite(ctx, conn, repl, p.Timeout)
	if err != nil {
		return err
	}

	return nil
}

func (p *Proxy) handleConnect(ctx context.Context, conn io.ReadWriteCloser) *Error {
	buf, err := connectionRead(ctx, conn, p.Timeout, readHeader)
	if err != nil {
		return NewError(RequestReplyConnectionRefused, err)
	}
	header, err := parseHeader(buf)
	if err != nil {
		return NewError(RequestReplyConnectionRefused, err)
	}
	switch header.Version {
	case Version4:
		return NewError(RequestReplyCommandNotSupported, fmt.Errorf("socks4 not yet implemented"))
	case Version5:
	default:
		return NewError(RequestReplyCommandNotSupported, fmt.Errorf("version %#x not yet implemented", byte(header.Version)))
	}

	methodSupported := false
	for _, x := range header.Methods {
		if x == MethodNoAuthRequired {
			methodSupported = true
			break
		}
	}
	if !methodSupported {
		return NewError(RequestReplyMethodNotSupported, fmt.Errorf("we currently only support no authentication"))
	}
	reply := make([]byte, 2)
	reply[0] = byte(Version5)
	reply[1] = byte(MethodNoAuthRequired)
	err = connectionWrite(ctx, conn, reply, p.Timeout)
	if err != nil {
		return NewError(RequestReplyGeneralFailure, fmt.Errorf("could not send connect reply: %w", err))
	}
	return nil
}

func (p *Proxy) handleRequest(ctx context.Context, conn io.ReadWriteCloser) (*Request, *Error) {
	buf, err := connectionRead(ctx, conn, p.Timeout, readRequest)
	if err != nil {
		return nil, NewError(RequestReplyGeneralFailure, fmt.Errorf("error on ConnectionRead: %w", err))
	}
	request, err2 := parseRequest(buf)
	if err2 != nil {
		return nil, err2
	}
	return request, nil
}

func (p *Proxy) handleRequestReply(ctx context.Context, conn io.ReadWriteCloser, request *Request) *Error {
	repl, err := requestReply(request, RequestReplySucceeded)
	if err != nil {
		return NewError(RequestReplyGeneralFailure, fmt.Errorf("error on requestReply: %w", err))
	}
	err = connectionWrite(ctx, conn, repl, p.Timeout)
	if err != nil {
		return NewError(RequestReplyGeneralFailure, fmt.Errorf("error on RequestResponse: %w", err))
	}

	return nil
}
