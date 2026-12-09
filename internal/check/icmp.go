package check

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	probing "github.com/prometheus-community/pro-bing"

	"healthcheck/internal/model"
)

// PingStats is what a pinger reports.
type PingStats struct {
	Sent, Recv int
	AvgRTT     time.Duration
}

// Pinger sends count echo requests 200ms apart within timeout.
type Pinger func(ctx context.Context, host string, count int, timeout time.Duration, privileged bool) (PingStats, error)

// notPermitted is the O2 cause when ICMP sockets are not allowed.
const notPermitted = "ICMP not permitted: set net.ipv4.ping_group_range or grant CAP_NET_RAW"

// ICMP pings a host: OK when at least one reply arrives (D4, O2).
type ICMP struct {
	ping   Pinger
	euid   func() int
	warned sync.Map // target name -> struct{}: at most one warning per target
}

// NewICMP returns an ICMP checker; nil uses pro-bing. The one-time
// "not permitted" warning goes to slog.Default (Serve sets it to the
// configured logger).
func NewICMP(p Pinger) *ICMP {
	if p == nil {
		p = proBing
	}
	return &ICMP{ping: p, euid: os.Geteuid}
}

func (c *ICMP) Check(ctx context.Context, t model.Target, timeout time.Duration) model.Result {
	start := time.Now()
	host := strings.TrimSpace(t.Address)
	n := t.Params.PacketCount()
	st, err := c.ping(ctx, host, n, timeout, false)
	if err != nil && isPermission(err) && c.euid() == 0 {
		st, err = c.ping(ctx, host, n, timeout, true)
	}
	if err != nil {
		if isPermission(err) {
			if _, loaded := c.warned.LoadOrStore(t.Name, struct{}{}); !loaded {
				slog.Warn("icmp not permitted", "target", t.Name, "error", err)
			}
			return fail(start, notPermitted)
		}
		return fail(start, Cause(err, timeout))
	}
	if st.Recv == 0 {
		return fail(start, fmt.Sprintf("no ICMP reply (0/%d)", st.Sent))
	}
	return model.Result{OK: true, LatencyMS: st.AvgRTT.Milliseconds()}
}

// proBing resolves host within ctx (so the probe timeout bounds DNS too),
// preferring IPv4, then pings the address with pro-bing.
func proBing(ctx context.Context, host string, count int, timeout time.Duration, privileged bool) (PingStats, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) {
			return PingStats{}, err
		}
		return PingStats{}, &net.DNSError{Err: err.Error(), Name: host, IsTimeout: errors.Is(err, context.DeadlineExceeded)}
	}
	if len(addrs) == 0 {
		return PingStats{}, &net.DNSError{Err: "no addresses", Name: host, IsNotFound: true}
	}
	addr := addrs[0]
	for _, a := range addrs {
		if a.IP.To4() != nil {
			addr = a
			break
		}
	}
	p := probing.New(host)
	p.SetIPAddr(&addr)
	p.Count, p.Interval, p.Timeout = count, 200*time.Millisecond, timeout
	p.SetPrivileged(privileged)
	if err := p.RunWithContext(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return PingStats{}, err
	}
	s := p.Statistics()
	return PingStats{Sent: count, Recv: s.PacketsRecv, AvgRTT: s.AvgRtt}, nil
}
