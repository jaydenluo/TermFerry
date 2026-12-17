package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type DorisRejection struct {
	Row    int    `json:"row"`
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

var dorisRejectedField = regexp.MustCompile("(?i)(?:column|field)[ (:='\x60\\[\\\"]+([\\pL\\pN_.$-]+)")

// Only fetch Doris load logs from an explicitly configured BE. Never follow
// redirects or forward credentials to arbitrary URLs returned by the server.
func (c *dorisHTTPClient) rejectDetails(ctx context.Context, reply dorisLoadReply, payload []byte, first int) []DorisRejection {
	fallback := func() []DorisRejection {
		if !strings.Contains(reply.Message, "src line:") {
			return nil
		}
		return dorisRejections(reply.Message, payload, first, c.target.password)
	}
	u, err := url.Parse(reply.ErrorURL)
	if err != nil || u.User != nil || u.Scheme != c.front.Scheme || u.EscapedPath() != "/api/_load_error_log" || u.Fragment != "" {
		return fallback()
	}
	origin, err := parseDorisOrigin(u.Scheme + "://" + u.Host)
	if err != nil || !c.backends[origin.String()] {
		return fallback()
	}
	ctx, end := context.WithTimeout(ctx, 5*time.Second)
	defer end()
	resp, err := c.request(ctx, http.MethodGet, u, nil, nil)
	if err != nil {
		return fallback()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fallback()
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil || len(data) == 0 {
		return fallback()
	}
	return dorisRejections(string(data), payload, first, c.target.password)
}

func dorisRejections(log string, payload []byte, first int, password string) []DorisRejection {
	// Match JSON objects regardless of property order without rounding large integers.
	canonical := func(data []byte) string {
		var obj map[string]any
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if dec.Decode(&obj) != nil || obj == nil {
			return ""
		}
		raw, _ := json.Marshal(obj)
		return dorisDigest(raw)
	}
	var out []DorisRejection
	wanted := map[string]int{}
	var keys []string
	for _, line := range strings.Split(log, "\n") {
		reason, src, found := strings.Cut(strings.TrimSpace(line), "src line:")
		if reason == "" {
			continue
		}
		item := DorisRejection{Reason: sanitizeDorisText(reason, password)}
		if m := dorisRejectedField.FindStringSubmatch(reason); m != nil {
			item.Field = sanitizeDorisText(m[1], password)
		}
		key := ""
		if found {
			key = canonical([]byte(src))
			if key != "" {
				wanted[key] = 0
			}
		}
		keys = append(keys, key)
		out = append(out, item)
		if len(out) == 100 {
			break
		}
	}
	if len(wanted) > 0 {
		dec := json.NewDecoder(bytes.NewReader(payload))
		_, _ = dec.Token()
		for i := first; dec.More(); i++ {
			var row json.RawMessage
			if dec.Decode(&row) != nil {
				break
			}
			k := canonical(row)
			if prev, ok := wanted[k]; ok {
				if prev != 0 {
					wanted[k] = -1
				} else {
					wanted[k] = i
				}
			}
		}
		for i, k := range keys {
			if wanted[k] > 0 {
				out[i].Row = wanted[k]
			}
		}
	}
	return out
}
