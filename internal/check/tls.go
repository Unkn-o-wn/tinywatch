package check

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"time"

	"healthcheck/internal/model"
)

// TLS performs a handshake and fails when verification fails or the leaf
// certificate expires within expiry_days.
type TLS struct {
	// RootCAs overrides the system roots (tests only).
	RootCAs *x509.CertPool
}

func (c TLS) Check(ctx context.Context, t model.Target, timeout time.Duration) model.Result {
	start := time.Now()
	addr := model.TLSAddress(t.Address)
	host, _, _ := net.SplitHostPort(addr)
	sn := t.Params.ServerName
	if sn == "" {
		sn = host
	}
	d := tls.Dialer{Config: &tls.Config{ServerName: sn, InsecureSkipVerify: t.Params.InsecureSkipVerify, RootCAs: c.RootCAs}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fail(start, Cause(err, timeout))
	}
	defer conn.Close()
	r := model.Result{LatencyMS: since(start)}
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		r.Error = "TLS error: no peer certificate"
		return r
	}
	notAfter := certs[0].NotAfter
	left := time.Until(notAfter)
	if days := t.Params.ExpiryDaysOrDefault(); left < time.Duration(days)*24*time.Hour {
		if left < 0 {
			r.Error = fmt.Sprintf("certificate expired on %s", notAfter.UTC().Format("2006-01-02"))
		} else {
			r.Error = fmt.Sprintf("certificate expires in %d days (%s)", int(left.Hours()/24), notAfter.UTC().Format("2006-01-02"))
		}
		return r
	}
	r.OK = true
	return r
}
