package socks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

// ErrIdleTimeout is returned by the copy methods of the DefaultHandler if there
// was no traffic for the duration of the timeout. The proxy does not log it as
// an error, so custom handlers can also return it.
var ErrIdleTimeout = errors.New("idle timeout")

// DefaultHandler is the default socks5 implementation
type DefaultHandler struct {
	// Timeout defines the connect timeout to the destination and the time after
	// which an established connection without any traffic is closed. Zero means
	// no timeout.
	Timeout time.Duration
	// Log is optional
	Log Logger
}

// Init is the default socks5 implementation
func (s DefaultHandler) Init(ctx context.Context, request Request) (context.Context, io.ReadWriteCloser, *Error) {
	target := request.GetDestinationString()
	if s.Log != nil {
		s.Log.Infof("Connecting to target %s", target)
	}
	remote, err := net.DialTimeout("tcp", target, s.Timeout)
	if err != nil {
		return ctx, nil, NewError(RequestReplyHostUnreachable, fmt.Errorf("error on connecting to server: %w", err))
	}
	return ctx, remote, nil
}

const bufferSize = 10240

type readDeadline interface {
	SetReadDeadline(time.Time) error
}
type writeDeadline interface {
	SetWriteDeadline(time.Time) error
}

// ReadFromClient is the default socks5 implementation
func (s DefaultHandler) ReadFromClient(ctx context.Context, client io.ReadCloser, remote io.WriteCloser) error {
	if err := s.copyData(ctx, remote, client, "remote"); err != nil {
		return fmt.Errorf("ReadFromClient: %w", err)
	}
	return nil
}

// ReadFromRemote is the default socks5 implementation
func (s DefaultHandler) ReadFromRemote(ctx context.Context, remote io.ReadCloser, client io.WriteCloser) error {
	if err := s.copyData(ctx, client, remote, "client"); err != nil {
		return fmt.Errorf("ReadFromRemote: %w", err)
	}
	return nil
}

// copyData copies from src to dst until EOF, an error, or until there was no
// traffic for the duration of the timeout.
func (s DefaultHandler) copyData(ctx context.Context, dst io.Writer, src io.Reader, dstName string) error {
	if err := s.extendDeadlines(src, dst); err != nil {
		return err
	}

	buf := make([]byte, bufferSize)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			// Errors are ignored here: if the connection is broken the next
			// read or write reports it.
			_ = s.extendDeadlines(src, dst)
			if _, err := dst.Write(buf[:n]); err != nil {
				return err
			}
			_ = s.extendDeadlines(src, dst)
			if s.Log != nil {
				s.Log.Debugf("[socks] wrote %d bytes to %s", n, dstName)
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if errors.Is(readErr, os.ErrDeadlineExceeded) {
			return ErrIdleTimeout
		}
		if readErr != nil {
			return readErr
		}
	}
}

// extendDeadlines sets the read and the write deadlines on both connections.
// The opposite copy direction uses the same connections, so traffic in one
// direction also keeps an idle opposite direction alive.
func (s DefaultHandler) extendDeadlines(conns ...any) error {
	if s.Timeout <= 0 {
		return nil
	}
	deadline := time.Now().Add(s.Timeout)
	for _, conn := range conns {
		if c, ok := conn.(readDeadline); ok {
			if err := c.SetReadDeadline(deadline); err != nil {
				return fmt.Errorf("could not set read deadline: %w", err)
			}
		}
		if c, ok := conn.(writeDeadline); ok {
			if err := c.SetWriteDeadline(deadline); err != nil {
				return fmt.Errorf("could not set write deadline: %w", err)
			}
		}
	}
	return nil
}

// Close is the default socks5 implementation
func (s DefaultHandler) Close(ctx context.Context) error {
	return nil
}

// Refresh is the default socks5 implementation
func (s DefaultHandler) Refresh(ctx context.Context) {}
