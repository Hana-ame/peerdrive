package memnet

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestPipeRoundTrip(t *testing.T) {
	c, s := Pipe("peer-1", "classic", "p2pd/1;proto=classic")
	defer c.Close()
	defer s.Close()

	if c.PeerID() != "peer-1" || c.Proto() != "classic" || c.OfferMeta() != "p2pd/1;proto=classic" {
		t.Fatalf("metadata mismatch: %q %q %q", c.PeerID(), c.Proto(), c.OfferMeta())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	go func() {
		st, err := c.OpenStream(ctx)
		if err != nil {
			t.Errorf("OpenStream: %v", err)
			return
		}
		if _, err := st.Write([]byte("hello")); err != nil {
			t.Errorf("Write: %v", err)
		}
		_ = st.Close()
	}()

	st, err := s.AcceptStream()
	if err != nil {
		t.Fatalf("AcceptStream: %v", err)
	}
	_ = st.SetReadDeadline(time.Now().Add(2 * time.Second))
	b, err := io.ReadAll(st)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(b) != "hello" {
		t.Fatalf("read %q, want %q", b, "hello")
	}
}

func TestCloseUnblocksAccept(t *testing.T) {
	c, s := Pipe("p", "classic", "")
	defer c.Close()

	errc := make(chan error, 1)
	go func() {
		_, err := s.AcceptStream()
		errc <- err
	}()

	time.Sleep(10 * time.Millisecond)
	_ = s.Close()

	select {
	case err := <-errc:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("AcceptStream err = %v, want net.ErrClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("AcceptStream did not unblock after Close")
	}
}

func TestOpenStreamAfterClose(t *testing.T) {
	c, s := Pipe("p", "classic", "")
	defer s.Close()
	_ = c.Close()

	if _, err := c.OpenStream(context.Background()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("OpenStream on closed session = %v, want net.ErrClosed", err)
	}
}
