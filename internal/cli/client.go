package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// refPath builds an API path with an escaped <ref> segment (A14).
func refPath(collection, ref string, suffix ...string) string {
	p := "/api/v1/" + collection + "/" + url.PathEscape(ref)
	for _, s := range suffix {
		p += "/" + s
	}
	return p
}

// request sends one API request and returns the status and body. Only
// transport failures are errors. Non-GET requests always carry
// Content-Type: application/json (D10).
func (a *App) request(method, path string, query url.Values, body any) (int, []byte, error) {
	u := a.URL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		return 0, nil, &exitError{ExitAPI, fmt.Sprintf("hc: invalid server URL %q: %v", a.URL, err)}
	}
	req.Header.Set("Accept", "application/json")
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return 0, nil, &exitError{ExitAPI, fmt.Sprintf("hc: cannot reach server at %s: %v\n(is 'hc serve' running? set HC_URL or --url)", a.URL, err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return 0, nil, &exitError{ExitAPI, fmt.Sprintf("hc: reading response: %v", err)}
	}
	return resp.StatusCode, data, nil
}

// call is request plus API error handling: any status >= 400 becomes an
// exit-3 error carrying the server's {"error":...} message.
func (a *App) call(method, path string, query url.Values, body any) ([]byte, error) {
	status, data, err := a.request(method, path, query, body)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, &exitError{ExitAPI, "hc: " + apiMessage(status, data)}
	}
	return data, nil
}

// apiMessage renders an API error body: {"error":"msg"} with an optional
// "targets":[{"name","error"}] list (A19).
func apiMessage(status int, data []byte) string {
	var e struct {
		Error   string `json:"error"`
		Targets []struct {
			Name  string `json:"name"`
			Error string `json:"error"`
		} `json:"targets"`
	}
	if json.Unmarshal(data, &e) != nil || e.Error == "" {
		text := strings.TrimSpace(string(data))
		if len(text) > 200 {
			text = text[:200]
		}
		if text == "" {
			text = http.StatusText(status)
		}
		return fmt.Sprintf("HTTP %d: %s", status, text)
	}
	var b strings.Builder
	b.WriteString(e.Error)
	for _, t := range e.Targets {
		fmt.Fprintf(&b, "\n  %s: %s", t.Name, t.Error)
	}
	return b.String()
}

// get calls GET path and decodes the response into v. In --json mode the raw
// body is printed instead and printed is true.
func (a *App) get(path string, query url.Values, v any) (printed bool, err error) {
	data, err := a.call(http.MethodGet, path, query, nil)
	if err != nil {
		return false, err
	}
	if a.JSON {
		a.raw(data)
		return true, nil
	}
	return false, decode(data, v)
}

func decode(data []byte, v any) error {
	if err := json.Unmarshal(data, v); err != nil {
		return &exitError{ExitAPI, fmt.Sprintf("hc: unexpected API response: %v", err)}
	}
	return nil
}

// raw prints an API response unchanged (with a trailing newline).
func (a *App) raw(data []byte) {
	a.Out.Write(data)
	if len(data) == 0 || data[len(data)-1] != '\n' {
		fmt.Fprintln(a.Out)
	}
}
