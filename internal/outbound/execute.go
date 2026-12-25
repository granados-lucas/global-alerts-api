package outbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

const (
	maxInFlight = 4
	maxQueued   = 500
)

// Target é o que a execução precisa saber do destino (remediação ou automação).
type Target struct {
	Mode         string
	URL          string
	Method       string
	Headers      map[string]string
	BodyTemplate *string
	TimeoutMs    int
}

// Spec é o que a chamada leva: variáveis do modelo de corpo e o corpo padrão (JSON).
type Spec struct {
	Vars    map[string]any
	Payload any
}

type Outcome struct {
	Status     string // success | failed | skipped
	HTTPStatus *int
	DurationMs *int
	Error      *string
}

func skipped(msg string) Outcome { return Outcome{Status: "skipped", Error: &msg} }

// Executor faz a chamada de saída respeitando a lista de destinos, os segredos por env:NOME e o limite de concorrência.
type Executor struct {
	AllowedHosts []string
	Getenv       func(string) string
	Client       *http.Client // sem seguir redirecionamentos; nil usa o padrão

	slots  chan struct{}
	queued atomic.Int32
}

func NewExecutor(allowedHosts []string, getenv func(string) string) *Executor {
	return &Executor{
		AllowedHosts: allowedHosts, Getenv: getenv,
		Client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		slots:  make(chan struct{}, maxInFlight),
	}
}

// Run executa com limite de concorrência: chamadas lentas não podem esgotar goroutines nem o banco.
func (e *Executor) Run(ctx context.Context, t Target, s Spec) Outcome {
	select {
	case e.slots <- struct{}{}:
	default:
		if e.queued.Add(1) > maxQueued {
			e.queued.Add(-1)
			return skipped("remediation queue full")
		}
		select {
		case e.slots <- struct{}{}:
			e.queued.Add(-1)
		case <-ctx.Done():
			e.queued.Add(-1)
			return skipped("remediation queue full")
		}
	}
	defer func() { <-e.slots }()
	return e.execute(ctx, t, s)
}

// Allowed: host (qualquer porta) ou host:porta presente na lista.
func Allowed(u *url.URL, allowed []string) bool {
	for _, h := range allowed {
		if strings.EqualFold(h, u.Host) || strings.EqualFold(h, u.Hostname()) {
			return true
		}
	}
	return false
}

func (e *Executor) execute(ctx context.Context, t Target, s Spec) Outcome {
	u, err := url.Parse(t.URL)
	if err != nil || !Allowed(u, e.AllowedHosts) {
		return skipped("destination not in REMEDIATION_ALLOWED_HOSTS")
	}
	started := time.Now()
	fail := func(reason string) Outcome {
		ms := int(time.Since(started).Milliseconds())
		return Outcome{Status: "failed", DurationMs: &ms, Error: &reason}
	}
	headers, err := ResolveHeaders(t.Headers, e.Getenv)
	if err != nil {
		return fail("Error: " + err.Error())
	}
	var body io.Reader
	if t.Method != "GET" && t.Method != "DELETE" {
		var raw []byte
		if t.Mode == "api" && t.BodyTemplate != nil && *t.BodyTemplate != "" {
			raw = []byte(RenderVars(*t.BodyTemplate, s.Vars))
		} else if raw, err = json.Marshal(s.Payload); err != nil {
			return fail("Error")
		}
		body = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(t.TimeoutMs)*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, t.Method, u.String(), body)
	if err != nil {
		return fail("Error")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.Client.Do(req)
	if err != nil {
		// Só a categoria: mensagens do cliente podem conter a URL.
		if errors.Is(err, context.DeadlineExceeded) {
			return fail("timeout")
		}
		return fail("Error")
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	_ = resp.Body.Close()
	ms, code := int(time.Since(started).Milliseconds()), resp.StatusCode
	out := Outcome{Status: "success", HTTPStatus: &code, DurationMs: &ms}
	if code < 200 || code > 299 {
		msg := fmt.Sprintf("HTTP %d", code)
		out.Status, out.Error = "failed", &msg
	}
	return out
}

// ResolveHeaders troca env:NOME pelo valor do ambiente; variável ausente é erro.
func ResolveHeaders(headers map[string]string, getenv func(string) string) (map[string]string, error) {
	out := make(map[string]string, len(headers))
	for name, value := range headers {
		if !envRef.MatchString(value) {
			out[name] = value
			continue
		}
		secret := getenv(value[4:])
		if secret == "" {
			return nil, fmt.Errorf("environment variable %s is not set", value[4:])
		}
		out[name] = secret
	}
	return out, nil
}

var varRef = regexp.MustCompile(`\{\{\s*([\w.]+)\s*\}\}`)

// RenderVars troca {{chave}} por valores escapados para JSON (o autor do modelo escreve as aspas).
func RenderVars(template string, vars map[string]any) string {
	return varRef.ReplaceAllStringFunc(template, func(m string) string {
		key := varRef.FindStringSubmatch(m)[1]
		text := ""
		if v := vars[key]; v != nil {
			text = fmt.Sprint(v)
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(text)
		s := strings.TrimSuffix(b.String(), "\n")
		return s[1 : len(s)-1]
	})
}
