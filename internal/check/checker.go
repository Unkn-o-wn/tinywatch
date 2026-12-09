// Package check implements the probes (D4): http, tcp, icmp and tls.
package check

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"healthcheck/internal/model"
)

// UserAgent is sent by http checks; main sets it to "health_check/<version>".
var UserAgent = "health_check/dev"

// Checker probes one target type. The timeout bounds the whole probe and is
// also used in the "timeout after …" cause.
type Checker interface {
	Check(ctx context.Context, t model.Target, timeout time.Duration) model.Result
}

var checkers = map[string]Checker{
	model.TypeHTTP: HTTP{},
	model.TypeTCP:  TCP{},
	model.TypeICMP: NewICMP(nil),
	model.TypeTLS:  TLS{},
}

// For returns the checker for a target type.
func For(typ string) (Checker, error) {
	if c, ok := checkers[typ]; ok {
		return c, nil
	}
	return nil, fmt.Errorf("unknown check type %q", typ)
}

// Run probes t with the given timeout and stamps TS (probe start) and TargetID.
func Run(ctx context.Context, t model.Target, timeout time.Duration) model.Result {
	start := time.Now()
	var r model.Result
	if c, err := For(t.Type); err != nil {
		r = model.Result{Error: err.Error()}
	} else {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		r = c.Check(ctx, t, timeout)
		cancel()
	}
	r.TS, r.TargetID = start.UTC(), t.ID
	return r
}

func since(start time.Time) int64 { return time.Since(start).Milliseconds() }

func fail(start time.Time, cause string) model.Result {
	return model.Result{LatencyMS: since(start), Error: cause}
}

// Cause maps an error to a short D4 cause string. A *url.Error is unwrapped
// first so the request URL (which may carry query tokens or userinfo) never
// appears in causes, flashes or alerts.
func Cause(err error, timeout time.Duration) string {
	var dnsErr *net.DNSError
	var ne net.Error
	for {
		var ue *url.Error
		if !errors.As(err, &ue) {
			break
		}
		err = ue.Err
	}
	switch {
	case err == nil:
		return ""
	case errors.As(err, &dnsErr) && !dnsErr.IsTimeout:
		return "DNS lookup failed: " + dnsErr.Name
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout after " + fmtTimeout(timeout)
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	}
	if msg, ok := tlsCause(err); ok {
		return msg
	}
	return trim(err.Error(), 200)
}

func tlsCause(err error) (string, bool) {
	var (
		cv  *tls.CertificateVerificationError
		ua  x509.UnknownAuthorityError
		he  x509.HostnameError
		ci  x509.CertificateInvalidError
		rh  tls.RecordHeaderError
		alt tls.AlertError
	)
	var msg string
	switch {
	case errors.As(err, &cv):
		msg = cv.Err.Error()
	case errors.As(err, &ua):
		msg = ua.Error()
	case errors.As(err, &he):
		msg = he.Error()
	case errors.As(err, &ci):
		msg = ci.Error()
	case errors.As(err, &rh):
		msg = rh.Msg
	case errors.As(err, &alt):
		msg = alt.Error()
	case strings.Contains(err.Error(), "tls: "):
		msg = err.Error()
		msg = msg[strings.Index(msg, "tls: ")+5:]
	default:
		return "", false
	}
	return "TLS error: " + trim(msg, 180), true
}

func fmtTimeout(d time.Duration) string {
	if d%time.Second == 0 {
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
	return d.String()
}

func trim(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func isPermission(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) ||
		strings.Contains(err.Error(), "operation not permitted") || strings.Contains(err.Error(), "permission denied")
}
