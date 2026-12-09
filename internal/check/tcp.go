package check

import (
	"context"
	"net"
	"strings"
	"time"

	"healthcheck/internal/model"
)

// TCP succeeds when a TCP connection to host:port completes.
type TCP struct{}

func (TCP) Check(ctx context.Context, t model.Target, timeout time.Duration) model.Result {
	start := time.Now()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", strings.TrimSpace(t.Address))
	if err != nil {
		return fail(start, Cause(err, timeout))
	}
	conn.Close()
	return model.Result{OK: true, LatencyMS: since(start)}
}
