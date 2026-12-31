package socks

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"
)

// waitForPanic gives a leftover goroutine time to run after the connection was
// closed. A panic in there takes down the whole test binary.
func waitForPanic() {
	time.Sleep(100 * time.Millisecond)
}

func TestConnectionReadTimeout(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()

	if _, err := connectionRead(context.Background(), server, 10*time.Millisecond, readHeader); err == nil {
		t.Error("expected a timeout error")
	}
	// unblocks the pending read
	server.Close()
	waitForPanic()
}

func TestConnectionWriteTimeout(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()

	if err := connectionWrite(context.Background(), server, []byte("test"), 10*time.Millisecond); err == nil {
		t.Error("expected a timeout error")
	}
	// unblocks the pending write
	server.Close()
	waitForPanic()
}

func TestIdleClientDoesNotCrashServer(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()

	p := &Proxy{Timeout: 10 * time.Millisecond, Log: &NilLogger{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.handle(context.Background(), server)
	}()

	// never send or read anything
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return")
	}
	waitForPanic()
}

// chunkWriter writes at most 3 bytes at once
type chunkWriter struct{ bytes.Buffer }

func (w *chunkWriter) Write(p []byte) (int, error) { return w.Buffer.Write(p[:min(3, len(p))]) }
func (w *chunkWriter) Close() error                { return nil }

func TestConnectionWritePartial(t *testing.T) {
	w := &chunkWriter{}
	want := "0123456789"
	if err := connectionWrite(context.Background(), w, []byte(want), time.Second); err != nil {
		t.Fatal(err)
	}
	if got := w.String(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
