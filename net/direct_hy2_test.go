package net

import (
	"context"
	"io"
	"testing"
	"time"
)

func TestLinkDirectHy2(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	const secret = "direct-hy2-secret"
	listener := newTestLink(t, Config{PeerID: "direct-hy2-" + randHex(3), Secret: secret, Proto: "hy2"})
	go func() { _ = listener.Start(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	var addr string
	for time.Now().Before(deadline) {
		if addr = listener.Addr(); addr != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if addr == "" {
		t.Fatalf("listener Addr() stayed empty")
	}
	accepted := make(chan Session, 1)
	go func() {
		s, err := listener.Accept(ctx)
		if err == nil {
			accepted <- s
		}
	}()
	dialer := newTestLink(t, Config{PeerID: "direct-hy2-d-" + randHex(3), Secret: secret, Proto: "hy2"})
	ds, err := dialer.Dial(ctx, "", DialOptions{Direct: addr, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("direct dial %s: %v", addr, err)
	}
	defer func() { _ = ds.Close() }()
	var ls Session
	select {
	case ls = <-accepted:
	case <-ctx.Done():
		t.Fatalf("direct accept timed out")
	}
	defer func() { _ = ls.Close() }()
	st, err := ds.OpenStream(ctx)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	go func() { _, _ = st.Write([]byte("ping")) }()
	st2, err := ls.AcceptStream()
	if err != nil {
		t.Fatalf("accept stream: %v", err)
	}
	buf := make([]byte, 4)
	_ = st2.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(st2, buf); err != nil {
		t.Fatalf("direct stream read: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("direct stream got %q", buf)
	}
}
