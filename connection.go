package socks

import (
	"context"
	"fmt"
	"io"
	"time"
)

// connectionRead reads a single message from a connection using the supplied
// read function
func connectionRead(ctx context.Context, conn io.Reader, timeout time.Duration, read func(io.Reader) ([]byte, error)) ([]byte, error) {
	ctxTimeout, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// The channels are buffered and must not be closed: after a timeout the
	// goroutine is still running and sends its result once conn is closed.
	readDone := make(chan []byte, 1)
	errChannel := make(chan error, 1)

	go func() {
		ret, err := read(conn)
		if err != nil {
			errChannel <- err
			return
		}
		readDone <- ret
	}()

	select {
	case <-ctxTimeout.Done():
		return nil, fmt.Errorf("timeout when reading on connection")
	case err := <-errChannel:
		return nil, err
	case ret := <-readDone:
		return ret, nil
	}
}

// connectionWrite makes sure to write all data to a connection
func connectionWrite(ctx context.Context, conn io.WriteCloser, data []byte, timeout time.Duration) error {
	ctxTimeout, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// The channels are buffered and must not be closed: after a timeout the
	// goroutine is still running and sends its result once conn is closed.
	writeDone := make(chan bool, 1)
	errChannel := make(chan error, 1)

	go func() {
		for len(data) > 0 {
			n, err := conn.Write(data)
			if err != nil {
				errChannel <- err
				return
			}
			if n == 0 {
				errChannel <- io.ErrNoProgress
				return
			}
			data = data[n:]
		}
		writeDone <- true
	}()

	select {
	case <-ctxTimeout.Done():
		return fmt.Errorf("timeout when writing to connection")
	case err := <-errChannel:
		return err
	case <-writeDone:
		return nil
	}
}
