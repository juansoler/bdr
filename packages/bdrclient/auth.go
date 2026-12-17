package bdrclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"

	"github.com/juansoler/bdr/packages/contracts"
)

// Me consulta la identidad y permisos de la credencial actual.
func (c *Client) Me(ctx context.Context) (*contracts.MeResponse, error) {
	var out contracts.MeResponse
	if err := c.Do(ctx, http.MethodGet, "/api/v1/auth/me", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListSelfTokens lista los tokens personales del usuario autenticado.
func (c *Client) ListSelfTokens(ctx context.Context) (*contracts.APITokenList, error) {
	var out contracts.APITokenList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/auth/tokens", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeSelfToken revoca un token personal propio (acepta "current").
func (c *Client) RevokeSelfToken(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/auth/tokens/"+url.PathEscape(id), nil, nil, nil)
}

// LoginAndMintToken autentica con email/contraseña (+ TOTP opcional si está
// habilitado), emite un token personal bdt_... y cierra la sesión temporal.
func (c *Client) LoginAndMintToken(
	ctx context.Context,
	email, password string,
	mfaPrompt func() (code string, recovery string, err error),
	tokenName string,
	ttlSeconds int,
) (*contracts.APITokenCreated, *contracts.MeResponse, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, nil, err
	}
	hc := &http.Client{
		Timeout:   c.httpClient.Timeout,
		Transport: c.httpClient.Transport,
		Jar:       jar,
	}

	doSess := func(method, path, csrf string, body any, out any) error {
		var rbody io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				return err
			}
			rbody = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.resolveURL(path, nil), rbody)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return decodeAPIError(resp, raw)
		}
		if out != nil && len(bytes.TrimSpace(raw)) > 0 {
			return json.Unmarshal(raw, out)
		}
		return nil
	}

	var me contracts.MeResponse
	if err := doSess(http.MethodPost, "/api/v1/auth/login", "", contracts.LoginRequest{
		Email:    email,
		Password: password,
	}, &me); err != nil {
		return nil, nil, err
	}

	if !me.Session.MFAPassed && me.User.TOTPEnabled {
		if mfaPrompt == nil {
			return nil, nil, fmt.Errorf("la cuenta exige código TOTP")
		}
		code, recovery, err := mfaPrompt()
		if err != nil {
			return nil, nil, err
		}
		if err := doSess(http.MethodPost, "/api/v1/auth/mfa", me.CSRFToken, contracts.MFARequest{
			Code:         code,
			RecoveryCode: recovery,
		}, &me); err != nil {
			return nil, nil, err
		}
	}

	var created contracts.APITokenCreated
	if err := doSess(http.MethodPost, "/api/v1/auth/tokens", me.CSRFToken, contracts.SelfAPITokenRequest{
		Name:             tokenName,
		ExpiresInSeconds: ttlSeconds,
	}, &created); err != nil {
		return nil, nil, err
	}

	// Best-effort logout para no dejar una sesión de navegador abierta.
	_ = doSess(http.MethodPost, "/api/v1/auth/logout", me.CSRFToken, nil, nil)
	return &created, &me, nil
}
