// Package config lê o ambiente uma vez e valida. Mensagens de erro citam só o nome da variável, nunca o valor.
package config

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

type Config struct {
	DatabaseURL         string
	Addr                string
	AuthUserHeader      string
	WebhookSecret       string // vazio = webhook desligado (nega tudo)
	CloudWatchTopicARNs []string
	AllowedHosts        []string // destinos permitidos para remediação ("host" ou "host:porta")
	LogLevel            string
}

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)

func list(v string) []string {
	out := []string{}
	for _, item := range strings.Split(v, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// Load valida o ambiente. `get` permite testar sem mexer no processo.
func Load(get func(string) string) (Config, error) {
	c := Config{
		DatabaseURL:    get("DATABASE_URL"),
		Addr:           get("ADDR"),
		AuthUserHeader: strings.ToLower(get("AUTH_USER_HEADER")),
		WebhookSecret:  get("WEBHOOK_SECRET"),
		LogLevel:       get("LOG_LEVEL"),
	}
	if u, err := url.Parse(c.DatabaseURL); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" {
		return c, fmt.Errorf("Invalid or missing environment variable: DATABASE_URL")
	}
	if c.Addr == "" {
		c.Addr = ":3000"
	}
	if c.AuthUserHeader == "" {
		c.AuthUserHeader = "x-forwarded-email"
	}
	if !headerName.MatchString(c.AuthUserHeader) {
		return c, fmt.Errorf("Invalid or missing environment variable: AUTH_USER_HEADER")
	}
	// Segredo compartilhado: mínimo de 16 caracteres para barrar valores triviais. Inválido desliga o webhook.
	if c.WebhookSecret != "" && len(c.WebhookSecret) < 16 {
		return c, fmt.Errorf("Invalid or missing environment variable: WEBHOOK_SECRET")
	}
	c.CloudWatchTopicARNs = list(get("CLOUDWATCH_TOPIC_ARNS"))
	for _, h := range list(get("REMEDIATION_ALLOWED_HOSTS")) {
		c.AllowedHosts = append(c.AllowedHosts, strings.ToLower(h))
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
	return c, nil
}

func FromEnv() (Config, error) { return Load(os.Getenv) }
