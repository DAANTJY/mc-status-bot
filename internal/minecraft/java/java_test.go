package java_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"mc-status-bot/internal/minecraft/java"
	"mc-status-bot/internal/minecraft/mctest"
	"mc-status-bot/internal/status"
)

func TestJavaStatusAgainstFakeServer(t *testing.T) {
	srv, err := mctest.NewJavaServer("1.21.4", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	r := java.Status(context.Background(), "127.0.0.1", srv.Port(), 2*time.Second)
	if !r.Success {
		t.Fatalf("expected success, got error %q", r.Error)
	}
	if r.Version != "1.21.4" || *r.PlayersOnline != 0 || *r.PlayersMax != 20 {
		t.Fatalf("unexpected result %+v", r)
	}
	if r.MOTD != "Fake server" {
		t.Fatalf("motd not sanitized: %q", r.MOTD)
	}
	if !strings.Contains(r.MOTDFormatted, "§aFake") || !strings.Contains(r.MOTDFormatted, "§l") {
		t.Fatalf("formatted motd = %q", r.MOTDFormatted)
	}
	if len(r.Favicon) == 0 {
		t.Fatal("favicon not decoded")
	}
	if r.Latency <= 0 {
		t.Fatal("latency not measured")
	}
}

func TestJavaSampleNamesSanitized(t *testing.T) {
	srv, _ := mctest.NewJavaServer("1.21.4", 3, 20, "Steve", "§cFake MOTD line!!", "Alex")
	defer srv.Close()
	r := java.Status(context.Background(), "127.0.0.1", srv.Port(), 2*time.Second)
	if len(r.PlayerNames) != 2 || r.PlayerNames[0] != "Steve" || r.PlayerNames[1] != "Alex" {
		t.Fatalf("names = %v", r.PlayerNames)
	}
}

func TestJavaRefused(t *testing.T) {
	r := java.Status(context.Background(), "127.0.0.1", mctest.ClosedTCPPort(), time.Second)
	if r.Success || (r.Error != status.ErrRefused && r.Error != status.ErrNetwork && r.Error != status.ErrTimeout) {
		t.Fatalf("expected refused/network failure, got %+v", r)
	}
}

func TestQueryFailsSeparately(t *testing.T) {
	port, closeFn := mctest.SilentUDPPort()
	defer closeFn()
	q := java.Query(context.Background(), "127.0.0.1", port, 300*time.Millisecond)
	if q.Success || q.Error == status.ErrNone {
		t.Fatalf("expected query failure, got %+v", q)
	}
}
