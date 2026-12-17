// Package bdrclient proporciona el cliente Go oficial para la API REST,
// streaming SSE y terminales WebSocket del plano de control de BDR (/api/v1).
package bdrclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/version"
)

// Config configura la conexión del cliente hacia bdr-control.
type Config struct {
	BaseURL            string
	Token              string
	Timeout            time.Duration
	CAFile             string
	InsecureSkipVerify bool
	UserAgent          string
	IdempotencyKey     string
	HTTPClient         *http.Client
}

// Client es el cliente HTTP/SSE/WebSocket del plano de control de BDR.
type Client struct {
	baseURL        *url.URL
	token          string
	userAgent      string
	idempotencyKey string
	httpClient     *http.Client
	tlsConfig      *tls.Config
}

// APIError representa una respuesta de error RFC 7807 (o HTTP no-2xx) de la API.
type APIError struct {
	Status    int
	Code      string
	Title     string
	Detail    string
	RequestID string
}

func (e *APIError) Error() string {
	msg := e.Detail
	if msg == "" {
		msg = e.Title
	}
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Code != "" {
		return fmt.Sprintf("API %d (%s): %s", e.Status, e.Code, msg)
	}
	return fmt.Sprintf("API %d: %s", e.Status, msg)
}

func (e *APIError) IsUnauthorized() bool { return e.Status == http.StatusUnauthorized }
func (e *APIError) IsForbidden() bool    { return e.Status == http.StatusForbidden }
func (e *APIError) IsNotFound() bool     { return e.Status == http.StatusNotFound }

// RawResponse contiene la respuesta HTTP cruda para llamadas genéricas.
type RawResponse struct {
	Status  int
	Headers http.Header
	Body    []byte
}

// New crea un Client validando la URL base y configurando TLS si aplica.
func New(cfg Config) (*Client, error) {
	rawURL := strings.TrimSpace(cfg.BaseURL)
	if rawURL == "" {
		return nil, errors.New("BaseURL es obligatorio")
	}
	if !strings.Contains(rawURL, "://") {
		rawURL = "https://" + rawURL
	}
	u, err := url.Parse(strings.TrimRight(rawURL, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("URL de servidor inválida: %q", cfg.BaseURL)
	}

	tlsCfg, err := buildTLSConfig(cfg.CAFile, cfg.InsecureSkipVerify)
	if err != nil {
		return nil, err
	}

	hc := cfg.HTTPClient
	if hc == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if tlsCfg != nil {
			tr.TLSClientConfig = tlsCfg
		}
		hc = &http.Client{
			Timeout:   timeout,
			Transport: tr,
		}
	}

	ua := strings.TrimSpace(cfg.UserAgent)
	if ua == "" {
		ua = "bdrclient/" + version.Version
	}

	return &Client{
		baseURL:        u,
		token:          strings.TrimSpace(cfg.Token),
		userAgent:      ua,
		idempotencyKey: strings.TrimSpace(cfg.IdempotencyKey),
		httpClient:     hc,
		tlsConfig:      tlsCfg,
	}, nil
}

func buildTLSConfig(caFile string, insecure bool) (*tls.Config, error) {
	if caFile == "" && !insecure {
		return nil, nil
	}
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: insecure, //nolint:gosec // explícito por flag --insecure del operador
	}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("no se pudo leer CA (%s): %w", caFile, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no se encontraron certificados PEM válidos en %s", caFile)
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// BaseURL devuelve la URL base configurada.
func (c *Client) BaseURL() string { return c.baseURL.String() }

// Token devuelve el bearer token actual.
func (c *Client) Token() string { return c.token }

// WithToken devuelve una copia del cliente usando otro token.
func (c *Client) WithToken(token string) *Client {
	cp := *c
	cp.token = strings.TrimSpace(token)
	return &cp
}

func (c *Client) resolveURL(path string, query url.Values) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := *c.baseURL
	u.Path = strings.TrimRight(c.baseURL.Path, "/") + path
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return u.String()
}

// Do ejecuta una petición JSON y decodifica la respuesta en out (si no es nil).
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	var rbody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("serializar cuerpo: %w", err)
		}
		rbody = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.resolveURL(path, query), rbody)
	if err != nil {
		return err
	}
	c.applyHeaders(req, body != nil)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("leer respuesta: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeAPIError(resp, raw)
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decodificar respuesta JSON: %w", err)
	}
	return nil
}

// DoRaw ejecuta una petición HTTP arbitraria y devuelve el resultado sin interpretar.
func (c *Client) DoRaw(ctx context.Context, method, path string, headers http.Header, body io.Reader) (*RawResponse, error) {
	u := path
	if !strings.HasPrefix(path, "http://") && !strings.HasPrefix(path, "https://") {
		u = c.resolveURL(path, nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	c.applyHeaders(req, body != nil)
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	out := &RawResponse{
		Status:  resp.StatusCode,
		Headers: resp.Header.Clone(),
		Body:    raw,
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, decodeAPIError(resp, raw)
	}
	return out, nil
}

func (c *Client) applyHeaders(req *http.Request, hasBody bool) {
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	if hasBody && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.idempotencyKey != "" && req.Method == http.MethodPost && req.Header.Get("Idempotency-Key") == "" {
		req.Header.Set("Idempotency-Key", c.idempotencyKey)
	}
}

func decodeAPIError(resp *http.Response, raw []byte) *APIError {
	ae := &APIError{
		Status:    resp.StatusCode,
		RequestID: resp.Header.Get("X-Request-Id"),
	}
	var prob contracts.Problem
	if len(raw) > 0 && json.Unmarshal(raw, &prob) == nil && (prob.Code != "" || prob.Detail != "" || prob.Title != "") {
		ae.Code = prob.Code
		ae.Title = prob.Title
		ae.Detail = prob.Detail
		if prob.RequestID != "" {
			ae.RequestID = prob.RequestID
		}
		return ae
	}
	if len(raw) > 0 {
		ae.Detail = strings.TrimSpace(string(raw))
	}
	return ae
}
