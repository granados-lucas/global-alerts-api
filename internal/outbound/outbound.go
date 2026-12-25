// Package outbound valida a chamada de saída configurável, compartilhada por remediações e automações de combinação.
// Segredos nunca ficam no banco: cabeçalho sensível só aceita referência "env:NOME".
package outbound

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/granados-lucas/global-alerts-api/internal/apperr"
)

type Input struct {
	Name          string            `json:"name"`
	Mode          string            `json:"mode"`
	URL           string            `json:"url"`
	Method        *string           `json:"method"`
	Headers       map[string]string `json:"headers"`
	BodyTemplate  *string           `json:"bodyTemplate"`
	TimeoutMs     *int              `json:"timeoutMs"`
	Enabled       *bool             `json:"enabled"`
	TriggerStates []string          `json:"triggerStates"`
}

// Call é a chamada já validada, com os padrões aplicados.
type Call struct {
	Name          string            `json:"name"`
	Mode          string            `json:"mode"`
	URL           string            `json:"url"`
	Method        string            `json:"method"`
	Headers       map[string]string `json:"headers"`
	BodyTemplate  *string           `json:"bodyTemplate"`
	TimeoutMs     int               `json:"timeoutMs"`
	Enabled       bool              `json:"enabled"`
	TriggerStates []string          `json:"triggerStates"`
}

var (
	sensitiveHeader = regexp.MustCompile(`(?i)authorization|token|secret|key|cookie|password`)
	envRef          = regexp.MustCompile(`^env:[A-Z][A-Z0-9_]*$`)
	headerName      = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	methods         = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
)

// Normalize valida e aplica os padrões. `triggers` são os estados aceitos como gatilho; o padrão é ["alert"].
func Normalize(in Input, triggers []string, prefix string) (Call, []apperr.Issue) {
	var issues []apperr.Issue
	bad := func(path, msg string) { issues = append(issues, apperr.Issue{Path: prefix + path, Message: msg}) }

	c := Call{Name: strings.TrimSpace(in.Name), Mode: in.Mode, URL: in.URL, Method: "POST", Headers: map[string]string{}, BodyTemplate: in.BodyTemplate, TimeoutMs: 5000, Enabled: true}
	if len(c.Name) < 1 || len(c.Name) > 100 {
		bad("name", "must have 1 to 100 characters")
	}
	if c.Mode != "webhook" && c.Mode != "api" {
		bad("mode", "must be webhook or api")
	}
	if u, err := url.Parse(in.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		bad("url", "must be an http or https URL")
	} else if u.User != nil {
		bad("url", "credentials in URL are not allowed")
	}
	if in.Method != nil {
		c.Method = *in.Method
		if !slices.Contains(methods, c.Method) {
			bad("method", "must be GET, POST, PUT, PATCH or DELETE")
		}
	}
	for name, value := range in.Headers {
		switch {
		case !headerName.MatchString(name):
			bad("headers."+name, "invalid header name")
		case len(value) > 2000:
			bad("headers."+name, "must have at most 2000 characters")
		case sensitiveHeader.MatchString(name) && !envRef.MatchString(value):
			bad("headers", "header "+name+" must use an env:NAME reference")
		}
		c.Headers[name] = value
	}
	if c.BodyTemplate != nil && len(*c.BodyTemplate) > 4000 {
		bad("bodyTemplate", "must have at most 4000 characters")
	}
	if in.TimeoutMs != nil {
		c.TimeoutMs = *in.TimeoutMs
		if c.TimeoutMs < 100 || c.TimeoutMs > 15000 {
			bad("timeoutMs", "must be between 100 and 15000")
		}
	}
	if in.Enabled != nil {
		c.Enabled = *in.Enabled
	}
	c.TriggerStates = in.TriggerStates
	if c.TriggerStates == nil {
		c.TriggerStates = []string{"alert"}
	}
	if len(c.TriggerStates) == 0 {
		bad("triggerStates", "must have at least one state")
	}
	for _, s := range c.TriggerStates {
		if !slices.Contains(triggers, s) {
			bad("triggerStates", "invalid state "+s)
		}
	}
	// mode webhook sempre envia POST com o payload padrão.
	if c.Mode == "webhook" && (c.Method != "POST" || (c.BodyTemplate != nil && *c.BodyTemplate != "")) {
		bad("", "mode webhook always sends POST with the standard payload")
	}
	return c, issues
}
