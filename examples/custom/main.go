package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"time"

	socks "github.com/firefart/gosocks"
	"github.com/sirupsen/logrus"
)

func main() {
	debugMode := flag.Bool("debug", false, "debug mode")
	flag.Parse()

	log := logrus.New()

	if *debugMode {
		log.SetLevel(logrus.DebugLevel)
		log.Debug("debug mode enabled")
	}

	handler := MyCustomHandler{
		Server:  "example.com:80", // all requests are sent to this server
		Timeout: 1 * time.Second,
		PropA:   "A",
		PropB:   "B",
		Log:     log,
	}
	p := socks.Proxy{
		ServerAddr:   "127.0.0.1:1080",
		Proxyhandler: handler,
		Timeout:      1 * time.Second,
		Log:          log,
	}
	log.Infof("starting SOCKS server on %s", p.ServerAddr)
	if err := p.Start(context.Background()); err != nil {
		panic(err)
	}
	<-p.Done
}

type MyCustomHandler struct {
	Server  string
	Timeout time.Duration
	PropA   string
	PropB   string
	Log     socks.Logger
}

type contextKeyRequestID string

const requestIDKey contextKeyRequestID = "request-id"

func (s MyCustomHandler) Init(ctx context.Context, request socks.Request) (context.Context, io.ReadWriteCloser, *socks.Error) {
	conn, err := net.DialTimeout("tcp", s.Server, s.Timeout)
	if err != nil {
		return ctx, nil, socks.NewError(socks.RequestReplyHostUnreachable, fmt.Errorf("error on connecting to server: %w", err))
	}
	return context.WithValue(ctx, requestIDKey, "1234-5678-90"), conn, nil
}

func (s MyCustomHandler) Refresh(ctx context.Context) {
	reqID, ok := ctx.Value(requestIDKey).(string)
	if !ok {
		panic("invalid request id")
	}
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.Log.Debugf("refreshing connection %s", reqID)
		}
	}
}

func (s MyCustomHandler) ReadFromRemote(ctx context.Context, remote io.ReadCloser, client io.WriteCloser) error {
	reqID, ok := ctx.Value(requestIDKey).(string)
	if !ok {
		panic("invalid request id")
	}
	s.Log.Debugf("copying data to client for request %s", reqID)

	// use the copy logic including the idle timeout from the default handler,
	// replace this with your own protocol if needed
	return socks.DefaultHandler{Timeout: s.Timeout, Log: s.Log}.ReadFromRemote(ctx, remote, client)
}

func (s MyCustomHandler) ReadFromClient(ctx context.Context, client io.ReadCloser, remote io.WriteCloser) error {
	reqID, ok := ctx.Value(requestIDKey).(string)
	if !ok {
		panic("invalid request id")
	}
	s.Log.Debugf("copying data to remote for request %s", reqID)

	// use the copy logic including the idle timeout from the default handler,
	// replace this with your own protocol if needed
	return socks.DefaultHandler{Timeout: s.Timeout, Log: s.Log}.ReadFromClient(ctx, client, remote)
}

func (s MyCustomHandler) Close(ctx context.Context) error {
	reqID, ok := ctx.Value(requestIDKey).(string)
	if !ok {
		panic("invalid request id")
	}
	s.Log.Debugf("processed request %s", reqID)

	return nil
}
