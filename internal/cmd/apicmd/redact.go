package apicmd

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// redactCompanyTokens makes client replace every company access token in
// the answers of /user/companies with "[redacted]", before anything reads
// them: success, error bodies and pages alike. The path checked is the one
// each request was sent to, after redirects, without query or fragment.
func redactCompanyTokens(client *ficapi.Client) {
	hc := http.Client{}
	if client.HTTP != nil {
		hc = *client.HTTP
	}
	base := hc.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	prefix := ""
	if u, err := url.Parse(client.BaseURL); err == nil {
		prefix = u.Path
	}
	hc.Transport = &redactingTransport{base: base, prefix: prefix}
	client.HTTP = &hc
}

type redactingTransport struct {
	base   http.RoundTripper
	prefix string
}

func (t *redactingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || !t.companiesPath(req.URL.Path) {
		return resp, err
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	data = redactTokens(data)
	resp.Body = io.NopCloser(bytes.NewReader(data))
	resp.ContentLength = int64(len(data))
	resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
	return resp, nil
}

func (t *redactingTransport) companiesPath(p string) bool {
	p = path.Clean("/" + p)
	if prefix := strings.TrimRight(t.prefix, "/"); prefix != "" {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok {
			return false
		}
		p = path.Clean("/" + rest)
	}
	return strings.EqualFold(p, "/user/companies")
}

// redactTokens rewrites a JSON document replacing the value of every
// "access_token" key, at any depth, with "[redacted]" (null stays null).
// Key order and numbers are kept. A body that is not JSON is returned as is.
func redactTokens(data []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return data
	}
	if _, err := dec.Token(); err != io.EOF {
		return data
	}
	var buf bytes.Buffer
	dec = json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if writeRedacted(&buf, dec, false) != nil {
		return data
	}
	return buf.Bytes()
}

// writeRedacted copies the next JSON value from dec to buf; secret replaces
// a non-null value with "[redacted]".
func writeRedacted(buf *bytes.Buffer, dec *json.Decoder, secret bool) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if secret && tok != nil {
		if _, ok := tok.(json.Delim); ok {
			// Skip the whole object or array.
			for depth := 1; depth > 0; {
				t, err := dec.Token()
				if err != nil {
					return err
				}
				if d2, ok := t.(json.Delim); ok {
					if d2 == '{' || d2 == '[' {
						depth++
					} else {
						depth--
					}
				}
			}
		}
		buf.WriteString(`"[redacted]"`)
		return nil
	}
	switch t := tok.(type) {
	case json.Delim:
		buf.WriteByte(byte(t))
		closing := byte('}')
		if t == '[' {
			closing = ']'
		}
		for i := 0; dec.More(); i++ {
			if i > 0 {
				buf.WriteByte(',')
			}
			hide := false
			if t == '{' {
				k, err := dec.Token()
				if err != nil {
					return err
				}
				key := k.(string)
				writeString(buf, key)
				buf.WriteByte(':')
				hide = key == "access_token"
			}
			if err := writeRedacted(buf, dec, hide); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
		buf.WriteByte(closing)
	case string:
		writeString(buf, t)
	case json.Number:
		buf.WriteString(t.String())
	case bool:
		buf.WriteString(strconv.FormatBool(t))
	case nil:
		buf.WriteString("null")
	}
	return nil
}

func writeString(buf *bytes.Buffer, s string) {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	buf.Truncate(buf.Len() - 1) // Encode adds a newline.
}
