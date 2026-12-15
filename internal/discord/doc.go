// Package discord contains the Discord side: one status-message publisher, bundled alerts,
// read-only slash commands and the DiscordGo session lifecycle.
//
// Route-bucket rate limiting is done by DiscordGo itself (we never parse buckets). We set
// ShouldRetryOnRateLimit=false so a 429 comes back as *RateLimitError and the single output
// worker waits exactly RetryAfter before trying again: no tight retry loops anywhere.
package discord
