package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"healthcheck/internal/model"
)

type email struct {
	host, user, pass, from, mode string
	port                         int
	to                           []string
	tlsConfig                    *tls.Config // nil = system roots; tests inject a pool
}

func newEmail(c model.ChannelConfig) *email {
	mode := c.Str("tls_mode")
	if mode == "" {
		mode = "starttls"
	}
	def := 587
	if mode == "tls" {
		def = 465
	}
	return &email{host: c.Str("host"), port: c.Int("port", def), user: c.Str("username"), pass: c.Str("password"),
		from: c.Str("from"), to: c.List("to"), mode: mode}
}

func (e *email) tlsConf() *tls.Config {
	if e.tlsConfig != nil {
		c := e.tlsConfig.Clone()
		c.ServerName = e.host
		return c
	}
	return &tls.Config{ServerName: e.host}
}

func (e *email) Send(ctx context.Context, m Message) error {
	err := e.send(ctx, m)
	var te *textproto.Error
	if errors.As(err, &te) && te.Code >= 500 {
		return Permanent(err)
	}
	return err
}

func (e *email) send(ctx context.Context, m Message) error {
	addr := net.JoinHostPort(e.host, strconv.Itoa(e.port))
	d := &net.Dialer{Timeout: 10 * time.Second}
	var conn net.Conn
	var err error
	if e.mode == "tls" {
		conn, err = tls.DialWithDialer(d, "tcp", addr, e.tlsConf())
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("smtp connect: %w", err)
	}
	defer conn.Close()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(15 * time.Second)
	}
	conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, e.host)
	if err != nil {
		return err
	}
	defer c.Close()
	if e.mode == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return Permanent(errors.New("smtp server does not offer STARTTLS (set tls_mode to tls or none)"))
		}
		if err := c.StartTLS(e.tlsConf()); err != nil {
			return fmt.Errorf("starttls: %w", err)
		}
	}
	if e.user != "" {
		if err := c.Auth(smtp.PlainAuth("", e.user, e.pass, e.host)); err != nil {
			var te *textproto.Error
			if errors.As(err, &te) {
				return err
			}
			return Permanent(fmt.Errorf("smtp auth: %w", err))
		}
	}
	if err := c.Mail(e.from); err != nil {
		return err
	}
	for _, to := range e.to {
		if err := c.Rcpt(to); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(e.compose(m)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func (e *email) compose(m Message) []byte {
	var b bytes.Buffer
	hdr := [][2]string{
		{"From", e.from},
		{"To", strings.Join(e.to, ", ")},
		{"Subject", mime.QEncoding.Encode("utf-8", m.Subject)},
		{"Date", time.Now().Format(time.RFC1123Z)},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=UTF-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
	}
	for _, h := range hdr {
		fmt.Fprintf(&b, "%s: %s\r\n", h[0], h[1])
	}
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	qp.Write([]byte(strings.ReplaceAll(m.Body, "\n", "\r\n")))
	qp.Close()
	b.WriteString("\r\n")
	return b.Bytes()
}
