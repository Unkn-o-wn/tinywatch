package notify

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"math/big"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSMTP is a minimal SMTP server: EHLO, STARTTLS, AUTH PLAIN, MAIL, RCPT,
// DATA, QUIT. It serves plain, STARTTLS-capable or implicit-TLS connections.
type fakeSMTP struct {
	addr     string
	tlsConf  *tls.Config
	starttls bool // advertise STARTTLS
	rcptCode int  // reply to RCPT (default 250)

	mu       sync.Mutex
	authUser string
	authPass string
	from     string
	rcpts    []string
	data     string
	usedTLS  bool
}

func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// startSMTP starts the server; implicit=true wraps every connection in TLS.
func startSMTP(t *testing.T, f *fakeSMTP, implicit bool) {
	t.Helper()
	var l net.Listener
	var err error
	if implicit {
		l, err = tls.Listen("tcp", "127.0.0.1:0", f.tlsConf)
	} else {
		l, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	f.addr = l.Addr().String()
	if f.rcptCode == 0 {
		f.rcptCode = 250
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(c, implicit)
		}
	}()
}

func (f *fakeSMTP) serve(c net.Conn, isTLS bool) {
	defer c.Close()
	tp := textproto.NewConn(c)
	reply := func(s string) { tp.PrintfLine("%s", s) }
	reply("220 fake ESMTP")
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		cmd, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(cmd) {
		case "EHLO", "HELO":
			ext := "250-fake\r\n250-AUTH PLAIN\r\n"
			if f.starttls && !isTLS {
				ext += "250-STARTTLS\r\n"
			}
			c.Write([]byte(ext + "250 8BITMIME\r\n"))
		case "STARTTLS":
			reply("220 ready")
			tc := tls.Server(c, f.tlsConf)
			if tc.Handshake() != nil {
				return
			}
			c, isTLS = tc, true
			tp = textproto.NewConn(c)
		case "AUTH":
			parts := strings.Fields(arg)
			raw, _ := base64.StdEncoding.DecodeString(parts[len(parts)-1])
			fields := strings.Split(string(raw), "\x00")
			f.mu.Lock()
			f.authUser, f.authPass = fields[1], fields[2]
			f.mu.Unlock()
			reply("235 ok")
		case "MAIL":
			f.mu.Lock()
			f.from, f.usedTLS = arg, isTLS
			f.mu.Unlock()
			reply("250 ok")
		case "RCPT":
			f.mu.Lock()
			f.rcpts = append(f.rcpts, arg)
			f.mu.Unlock()
			if f.rcptCode != 250 {
				tp.PrintfLine("%d rejected", f.rcptCode)
				continue
			}
			reply("250 ok")
		case "DATA":
			reply("354 go")
			b, err := io.ReadAll(tp.DotReader())
			if err != nil {
				return
			}
			f.mu.Lock()
			f.data = string(b)
			f.mu.Unlock()
			reply("250 queued")
		case "QUIT":
			reply("221 bye")
			return
		default:
			reply("502 unknown")
		}
	}
}
