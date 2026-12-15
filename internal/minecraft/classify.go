// Package minecraft holds shared helpers for the protocol checks in java/ and bedrock/.
// Protocol work is done by github.com/mcstatus-io/mcutil/v4 (MIT): Java Server List Ping (TCP),
// Java Query full stat (UDP) and Bedrock RakNet unconnected ping (UDP).
package minecraft

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"

	"mc-status-bot/internal/status"
)

// Classify maps an error to a coarse, user-safe category (no raw error text leaves the process).
func Classify(err error) status.ErrorCategory {
	if err == nil {
		return status.ErrNone
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return status.ErrTimeout
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return status.ErrTimeout
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return status.ErrRefused
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return status.ErrDNS
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH) {
		return status.ErrNetwork
	}
	if errors.Is(err, context.Canceled) {
		return status.ErrInternal
	}
	// Windows/ICMP "connection refused" on UDP read surfaces as a plain error string.
	if strings.Contains(strings.ToLower(err.Error()), "refused") {
		return status.ErrRefused
	}
	return status.ErrProtocol
}

// PlayerCount converts an optional player count to *int, clamped at 0.
func PlayerCount(v *int64) *int {
	if v == nil {
		return nil
	}
	n := int(max(0, *v))
	return &n
}
