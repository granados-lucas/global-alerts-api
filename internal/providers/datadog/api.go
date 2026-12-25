package datadog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	p "github.com/granados-lucas/global-alerts-api/internal/providers"
)

// APIConfig: credenciais da API do Datadog (silenciar e listar monitores). Sem elas, essas ações ficam indisponíveis.
type APIConfig struct {
	BaseURL string
	APIKey  string
	AppKey  string
	HTTP    *http.Client // nil usa um cliente sem redirecionamento
}

var numericID = regexp.MustCompile(`^\d{1,15}$`)

func (c APIConfig) client(timeout time.Duration) *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// do faz a chamada autenticada. Falhas viram APIError só com o tipo do erro: mensagens do cliente podem conter a URL.
func (c APIConfig) do(ctx context.Context, method string, u *url.URL, timeout time.Duration) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return nil, nil, &p.APIError{Message: "Datadog request failed (invalid request)"}
	}
	req.Header.Set("DD-API-KEY", c.APIKey)
	req.Header.Set("DD-APPLICATION-KEY", c.AppKey)
	req.Header.Set("Accept", "application/json")
	resp, err := c.client(timeout).Do(req)
	if err != nil {
		reason := "network error"
		if ctx.Err() == context.DeadlineExceeded {
			reason = "timeout"
		}
		return nil, nil, &p.APIError{Message: "Datadog request failed (" + reason + ")"}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp, body, nil
}

// describeError: primeira mensagem do Datadog (`errors: string[]`), curta e sem chaves.
func describeError(body []byte) string {
	var e struct {
		Errors []any `json:"errors"`
	}
	if json.Unmarshal(body, &e) == nil && len(e.Errors) > 0 {
		if s, ok := e.Errors[0].(string); ok {
			if len(s) > 200 {
				s = s[:200]
			}
			return ": " + s
		}
	}
	return ""
}

// Control silencia e reativa monitores pela API v1 (`POST /api/v1/monitor/{id}/mute|unmute`, permissão monitors_write).
type Control struct{ APIConfig }

func (c Control) post(ctx context.Context, externalID, action string, query url.Values) (p.MonitorSnapshot, error) {
	if !numericID.MatchString(externalID) {
		return p.MonitorSnapshot{}, &p.APIError{Message: "monitor id is not a Datadog numeric id"}
	}
	u, err := url.Parse(c.BaseURL + "/api/v1/monitor/" + externalID + "/" + action)
	if err != nil {
		return p.MonitorSnapshot{}, &p.APIError{Message: "Datadog request failed (invalid URL)"}
	}
	u.RawQuery = query.Encode()
	resp, body, err := c.do(ctx, http.MethodPost, u, 10*time.Second)
	if err != nil {
		return p.MonitorSnapshot{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return p.MonitorSnapshot{}, &p.APIError{Message: fmt.Sprintf("Datadog responded %d%s", resp.StatusCode, describeError(body)), Status: resp.StatusCode}
	}
	var out struct {
		OverallState *string `json:"overall_state"`
	}
	_ = json.Unmarshal(body, &out)
	snap := p.MonitorSnapshot{}
	if out.OverallState != nil {
		snap.RawState = *out.OverallState
		snap.Event = EventFromOverallState(*out.OverallState)
	}
	return snap, nil
}

func (c Control) Mute(ctx context.Context, externalID string, until time.Time, scope string) (p.MonitorSnapshot, error) {
	q := url.Values{"end": {strconv.FormatInt(until.Unix(), 10)}}
	if scope != "" {
		q.Set("scope", scope)
	}
	return c.post(ctx, externalID, "mute", q)
}

func (c Control) Unmute(ctx context.Context, externalID string, scope string, allScopes bool) (p.MonitorSnapshot, error) {
	q := url.Values{}
	if scope != "" {
		q.Set("scope", scope)
	}
	if allScopes {
		q.Set("all_scopes", "true")
	}
	return c.post(ctx, externalID, "unmute", q)
}

// Source lista monitores com `GET /api/v1/monitor?page=&page_size=&monitor_tags=` (permissão monitors_read).
// Páginas começam em 0 (suposição: a documentação lida não diz). 429 vira RateLimitError.
type Source struct{ APIConfig }

func rateLimit(h http.Header) p.RateLimitInfo {
	num := func(name string) *float64 {
		if v, err := strconv.ParseFloat(h.Get(name), 64); err == nil {
			return &v
		}
		return nil
	}
	return p.RateLimitInfo{Limit: num("X-RateLimit-Limit"), Period: num("X-RateLimit-Period"), Remaining: num("X-RateLimit-Remaining"), ResetSeconds: num("X-RateLimit-Reset"), Name: h.Get("X-RateLimit-Name")}
}

type monitorJSON struct {
	ID           json.Number `json:"id"`
	Name         string      `json:"name"`
	OverallState *string     `json:"overall_state"`
	Tags         []string    `json:"tags"`
	Priority     *int        `json:"priority"`
}

func (s Source) ListMonitors(ctx context.Context, page, pageSize int, tags []string) ([]p.ProviderMonitor, p.RateLimitInfo, error) {
	u, err := url.Parse(s.BaseURL + "/api/v1/monitor")
	if err != nil {
		return nil, p.RateLimitInfo{}, &p.APIError{Message: "Datadog request failed (invalid URL)"}
	}
	q := url.Values{"page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(pageSize)}}
	if len(tags) > 0 {
		q.Set("monitor_tags", strings.Join(tags, ","))
	}
	u.RawQuery = q.Encode()
	resp, body, err := s.do(ctx, http.MethodGet, u, 30*time.Second)
	if err != nil {
		return nil, p.RateLimitInfo{}, err
	}
	rl := rateLimit(resp.Header)
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, rl, &p.RateLimitError{APIError: p.APIError{Message: "Datadog rate limit reached (429)", Status: 429}, RateLimit: rl}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, rl, &p.APIError{Message: fmt.Sprintf("Datadog responded %d%s", resp.StatusCode, describeError(body)), Status: resp.StatusCode}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var raw []monitorJSON
	if err := dec.Decode(&raw); err != nil {
		return nil, rl, &p.APIError{Message: "Datadog returned an unexpected monitor list", Status: resp.StatusCode}
	}
	out := make([]p.ProviderMonitor, 0, len(raw))
	for _, m := range raw {
		name := m.Name
		if name == "" {
			name = "monitor " + m.ID.String()
		}
		pm := p.ProviderMonitor{ExternalID: m.ID.String(), Name: name, Application: p.ApplicationFromTags(m.Tags), Tags: m.Tags}
		if m.Tags == nil {
			pm.Tags = []string{}
		}
		if m.OverallState != nil {
			pm.RawState, pm.Event = *m.OverallState, EventFromOverallState(*m.OverallState)
		}
		if m.Priority != nil && *m.Priority >= 1 && *m.Priority <= 5 {
			pm.Priority = m.Priority
		}
		out = append(out, pm)
	}
	return out, rl, nil
}
