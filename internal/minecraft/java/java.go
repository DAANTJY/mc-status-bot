// Package java implements Java Edition status ping (TCP) and the optional Query (UDP).
package java

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/mcstatus-io/mcutil/v4/options"
	mcquery "github.com/mcstatus-io/mcutil/v4/query"
	mcstatus "github.com/mcstatus-io/mcutil/v4/status"

	"mc-status-bot/internal/minecraft"
	"mc-status-bot/internal/status"
)

const receiveLimit = 1 << 20 // 1 MiB: bounds memory use for hostile servers

// Status performs a Server List Ping over TCP. It never returns an error: failures are in the result.
func Status(ctx context.Context, host string, port uint16, timeout time.Duration) status.CheckResult {
	start := time.Now()
	at := start.UTC()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	resp, err := mcstatus.Modern(ctx, host, port, options.StatusModern{
		EnableSRV:         false, // explicit host:port -> deterministic endpoint
		Timeout:           timeout,
		ProtocolVersion:   -1,
		ReceiveLimitBytes: receiveLimit,
		Ping:              true,
	})
	elapsed := time.Since(start)
	res := status.CheckResult{Edition: status.Java, CheckedAt: at}
	if err != nil {
		res.Error = minecraft.Classify(err)
		return res
	}
	res.Success = true
	res.Version = status.SanitizeText(resp.Version.Name.Clean, 64)
	res.Protocol = resp.Version.Protocol
	res.MOTD = status.SanitizeText(resp.MOTD.Clean, 200)
	res.MOTDFormatted = status.SanitizeFormatted(resp.MOTD.Raw, 300)
	if resp.Favicon != nil {
		res.Favicon = status.DecodeFavicon(*resp.Favicon)
	}
	res.PlayersOnline = minecraft.PlayerCount(resp.Players.Online)
	res.PlayersMax = minecraft.PlayerCount(resp.Players.Max)
	names := make([]string, 0, len(resp.Players.Sample))
	for _, p := range resp.Players.Sample {
		names = append(names, p.Name.Clean)
	}
	res.PlayerNames = status.SanitizePlayerNames(names, 100)
	res.Latency = resp.Latency
	if res.Latency <= 0 {
		res.Latency = elapsed
	}
	return res
}

// Query performs a full-stat Query over UDP (requires enable-query=true on the server).
// Its result only enriches player names; it never decides online/offline.
func Query(ctx context.Context, host string, port uint16, timeout time.Duration) status.QueryResult {
	at := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := mcquery.Full(ctx, host, port, options.Query{
		Timeout:           timeout,
		SessionID:         rand.Int32() & 0x0F0F0F0F,
		ReceiveLimitBytes: receiveLimit,
	})
	if err != nil {
		return status.QueryResult{CheckedAt: at, Error: minecraft.Classify(err)}
	}
	return status.QueryResult{CheckedAt: at, Success: true, PlayerNames: status.SanitizePlayerNames(resp.Players, 1000)}
}
