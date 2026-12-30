package provider

import (
	"testing"
	"time"
)

// TestNewTransportKeepAlive checks the dead connection settings of the
// provider transport.
func TestNewTransportKeepAlive(t *testing.T) {
	d := newDialer()
	cfg := d.KeepAliveConfig
	if !cfg.Enable {
		t.Fatal("keepalive is off")
	}
	if cfg.Idle != 10*time.Second {
		t.Errorf("keepalive idle = %s, want 10s", cfg.Idle)
	}
	if cfg.Interval != 2*time.Second {
		t.Errorf("keepalive interval = %s, want 2s", cfg.Interval)
	}
	if cfg.Count != 7 {
		t.Errorf("keepalive count = %d, want 7", cfg.Count)
	}
	if d.Control == nil {
		t.Error("dialer has no Control function for TCP_USER_TIMEOUT")
	}
}

// TestNewTransportHasNoHTTP2Ping checks that the transport does not use
// the HTTP/2 ping health check. A ping can wait behind a slow upload.
func TestNewTransportHasNoHTTP2Ping(t *testing.T) {
	tr := NewTransport()
	if tr.HTTP2 != nil {
		t.Fatalf("NewTransport sets HTTP2 = %+v, want nil: the HTTP/2 ping is off", tr.HTTP2)
	}
}
