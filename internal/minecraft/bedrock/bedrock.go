// Package bedrock implements the Bedrock Edition status check: RakNet unconnected ping over UDP.
// Bedrock status does not return individual player names.
// A UDP timeout can be caused by a firewall/NAT; the failure policy in status.Tracker decides
// when that counts as unreachable.
package bedrock

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/mcstatus-io/mcutil/v4/options"
	mcstatus "github.com/mcstatus-io/mcutil/v4/status"

	"mc-status-bot/internal/minecraft"
	"mc-status-bot/internal/status"
)

func Status(ctx context.Context, host string, port uint16, timeout time.Duration) status.CheckResult {
	start := time.Now()
	at := start.UTC()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	resp, err := mcstatus.Bedrock(ctx, host, port, options.StatusBedrock{
		Timeout:           timeout,
		ClientGUID:        rand.Int64(),
		ReceiveLimitBytes: 1 << 16,
	})
	elapsed := time.Since(start)
	res := status.CheckResult{Edition: status.Bedrock, CheckedAt: at}
	if err != nil {
		res.Error = minecraft.Classify(err)
		return res
	}
	res.Success = true
	if resp.Version != nil {
		res.Version = status.SanitizeText(*resp.Version, 64)
	}
	if resp.ProtocolVersion != nil {
		res.Protocol = *resp.ProtocolVersion
	}
	if resp.MOTD != nil {
		res.MOTD = status.SanitizeText(resp.MOTD.Clean, 200)
		res.MOTDFormatted = status.SanitizeFormatted(resp.MOTD.Raw, 300)
	}
	res.PlayersOnline = minecraft.PlayerCount(resp.OnlinePlayers)
	res.PlayersMax = minecraft.PlayerCount(resp.MaxPlayers)
	res.Latency = resp.Latency
	if res.Latency <= 0 {
		res.Latency = elapsed
	}
	return res
}
