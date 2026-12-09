//go:build icmp

package check

import (
	"context"
	"testing"
	"time"

	"healthcheck/internal/model"
)

// TestICMPLoopback pings 127.0.0.1 for real. Run with: go test -tags icmp ./internal/check/
// Needs net.ipv4.ping_group_range covering the user (Linux) or root/CAP_NET_RAW.
func TestICMPLoopback(t *testing.T) {
	r := Run(context.Background(), model.Target{Name: "lo", Type: model.TypeICMP, Address: "127.0.0.1"}, 3*time.Second)
	if !r.OK {
		t.Fatalf("ping 127.0.0.1 failed: %s", r.Error)
	}
}
