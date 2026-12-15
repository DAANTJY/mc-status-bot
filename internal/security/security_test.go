package security

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

const tok = "MTIzNDU2Nzg5MDEyMzQ1Njc4OQ.GabcdE.abcdefghijklmnopqrstuvwxyz0123456"

func TestLoggerRedactsEverywhere(t *testing.T) {
	RegisterSecret("my-registered-secret-value")
	var buf bytes.Buffer
	log := NewLogger(&buf, slog.LevelDebug)
	log.Info("token "+tok, "header", "Authorization: Bot "+tok, "err", errors.New("failed with my-registered-secret-value"),
		"hash", "$2a$12$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ01234")
	out := buf.String()
	for _, leak := range []string{tok, "my-registered-secret-value", "$2a$12$abcdefghijklmnop"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %q in %s", leak, out)
		}
	}
}

func TestBasicAuth(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewBasicAuth("admin", h)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Check("admin", "correct horse battery") || a.Check("admin", "wrong") || a.Check("root", "correct horse battery") {
		t.Fatal("auth check wrong")
	}
	if _, err := NewBasicAuth("admin", "plaintext"); err == nil {
		t.Fatal("plaintext must be rejected")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password must be rejected")
	}
}
