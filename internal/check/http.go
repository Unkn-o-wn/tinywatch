package check

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"healthcheck/internal/model"
)

// HTTP checks GET {address}{path} for status, keyword and JSON field (D4).
type HTTP struct{}

const maxBody = 1 << 20

func (HTTP) Check(ctx context.Context, t model.Target, timeout time.Duration) model.Result {
	start := time.Now()
	p := t.Params
	ranges, err := model.ParseStatusSpec(p.ExpectStatus)
	if err != nil {
		return fail(start, err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.HTTPURL(), nil)
	if err != nil {
		return fail(start, Cause(err, timeout))
	}
	for k, v := range p.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", UserAgent)
	client := &http.Client{
		Transport: &http.Transport{
			DialContext:       (&net.Dialer{}).DialContext,
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: p.InsecureSkipVerify},
		},
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if !p.Follow() {
				return http.ErrUseLastResponse
			}
			if len(via) > 5 {
				return errors.New("stopped after 5 redirects")
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return fail(start, Cause(err, timeout))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	r := model.Result{LatencyMS: since(start), StatusCode: resp.StatusCode}
	if err != nil {
		r.Error = Cause(err, timeout)
		return r
	}
	if !model.MatchStatus(ranges, resp.StatusCode) {
		r.Error = strings.TrimSpace(fmt.Sprintf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode)))
		return r
	}
	if p.Keyword != "" && !bytes.Contains(body, []byte(p.Keyword)) {
		r.Error = fmt.Sprintf("keyword %q not found", p.Keyword)
		return r
	}
	if p.JSONPath != "" {
		if cause := checkJSON(body, p.JSONPath, p.JSONValue); cause != "" {
			r.Error = cause
			return r
		}
	}
	r.OK = true
	return r
}

func checkJSON(body []byte, path, want string) string {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "response is not valid JSON"
	}
	for _, key := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Sprintf("JSON %s not found", path)
		}
		if v, ok = m[key]; !ok {
			return fmt.Sprintf("JSON %s not found", path)
		}
	}
	var got string
	switch x := v.(type) {
	case nil:
		got = "null"
	case map[string]any, []any:
		b, _ := json.Marshal(x)
		got = string(b)
	default:
		got = fmt.Sprint(x)
	}
	if want != "" && got != want {
		return trim(fmt.Sprintf("JSON %s = %q, expected %q", path, got, want), 200)
	}
	return ""
}
