package bedrock_test

import (
	"context"
	"testing"
	"time"

	"mc-status-bot/internal/minecraft/bedrock"
	"mc-status-bot/internal/minecraft/mctest"
	"mc-status-bot/internal/status"
)

func TestBedrockStatusAgainstFakeServer(t *testing.T) {
	srv, err := mctest.NewBedrockServer("1.21.40", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	r := bedrock.Status(context.Background(), "127.0.0.1", srv.Port(), 2*time.Second)
	if !r.Success {
		t.Fatalf("expected success, got %q", r.Error)
	}
	if r.Version != "1.21.40" || *r.PlayersOnline != 0 || *r.PlayersMax != 10 || len(r.PlayerNames) != 0 {
		t.Fatalf("unexpected result %+v", r)
	}
}

func TestBedrockSilentPortTimesOut(t *testing.T) {
	port, closeFn := mctest.SilentUDPPort()
	defer closeFn()
	start := time.Now()
	r := bedrock.Status(context.Background(), "127.0.0.1", port, 500*time.Millisecond)
	if r.Success || r.Error != status.ErrTimeout {
		t.Fatalf("expected timeout, got %+v", r)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("timeout not honoured")
	}
}
