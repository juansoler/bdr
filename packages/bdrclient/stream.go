package bdrclient

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/juansoler/bdr/packages/contracts"
)

// WatchJobEvents se suscribe al stream SSE de eventos de un job hasta que
// alcanza un estado terminal ("done") o se cancela el contexto.
func (c *Client) WatchJobEvents(ctx context.Context, jobID string, after int, onEvent func(contracts.JobEvent)) (string, error) {
	streamClient := &http.Client{
		Transport: c.httpClient.Transport,
	}
	lastSeq := after
	backoff := 500 * time.Millisecond

	for {
		q := url.Values{}
		if lastSeq > 0 {
			q.Set("after", strconv.Itoa(lastSeq))
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			c.resolveURL("/api/v1/admin/jobs/"+url.PathEscape(jobID)+"/events", q), nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "text/event-stream")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}

		resp, err := streamClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(backoff):
				if backoff < 3*time.Second {
					backoff *= 2
				}
				continue
			}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			return "", decodeAPIError(resp, raw)
		}

		done, finalState, seq, readErr := readSSEStream(resp.Body, onEvent)
		resp.Body.Close()
		if seq > lastSeq {
			lastSeq = seq
			backoff = 500 * time.Millisecond
		}
		if done {
			return finalState, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		_ = readErr
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(backoff):
			if backoff < 3*time.Second {
				backoff *= 2
			}
		}
	}
}

func readSSEStream(r io.Reader, onEvent func(contracts.JobEvent)) (done bool, finalState string, lastSeq int, err error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 2<<20)
	var evName string
	var dataLines []string

	flush := func() bool {
		if len(dataLines) == 0 {
			evName = ""
			return false
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		if evName == "done" {
			var d struct {
				State string `json:"state"`
			}
			_ = json.Unmarshal([]byte(payload), &d)
			done = true
			finalState = d.State
			return true
		}
		var ev contracts.JobEvent
		if json.Unmarshal([]byte(payload), &ev) == nil {
			if ev.Seq > lastSeq {
				lastSeq = ev.Seq
			}
			if onEvent != nil {
				onEvent(ev)
			}
		}
		evName = ""
		return false
	}

	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if flush() {
				return true, finalState, lastSeq, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			evName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if flush() {
		return true, finalState, lastSeq, nil
	}
	return false, "", lastSeq, sc.Err()
}

// DialTerminal abre una sesión de terminal remota en el agente y conecta
// el WebSocket de streaming bidireccional.
func (c *Client) DialTerminal(ctx context.Context, agentID string, req contracts.CreateTerminalSessionRequest) (*contracts.TerminalSessionView, *websocket.Conn, error) {
	sess, err := c.CreateTerminalSession(ctx, agentID, req)
	if err != nil {
		return nil, nil, err
	}

	u := *c.baseURL
	switch strings.ToLower(u.Scheme) {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	streamPath := "/api/v1/admin/terminal/sessions/" + url.PathEscape(sess.SessionID) + "/stream"
	u.Path = strings.TrimRight(c.baseURL.Path, "/") + streamPath
	if sess.StreamTicket != "" {
		q := url.Values{}
		q.Set("ticket", sess.StreamTicket)
		u.RawQuery = q.Encode()
	}

	hdr := http.Header{}
	hdr.Set("User-Agent", c.userAgent)
	if c.token != "" {
		hdr.Set("Authorization", "Bearer "+c.token)
	}

	wsClient := &http.Client{Transport: c.httpClient.Transport}
	conn, _, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPClient: wsClient,
		HTTPHeader: hdr,
	})
	if err != nil {
		_ = c.CloseTerminalSession(context.Background(), sess.SessionID, fmt.Sprintf("dial error: %v", err))
		return nil, nil, err
	}
	return sess, conn, nil
}
