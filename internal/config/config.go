// Package config lê o ambiente uma vez e valida. Mensagens de erro citam só o nome da variável, nunca o valor.
package config

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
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
	// Datadog: credenciais da API (silenciar e reconciliar). Nil = desligado.
	Datadog *DatadogAPI
}

type DatadogAPI struct{ BaseURL, APIKey, AppKey string }

// Sites da API do Datadog. Outro destino só pelo override explícito DD_API_BASE_URL (testes e simulador).
var datadogSites = []string{"datadoghq.com", "us3.datadoghq.com", "us5.datadoghq.com", "datadoghq.eu", "ap1.datadoghq.com", "ap2.datadoghq.com", "uk1.datadoghq.com", "ddog-gov.com", "us2.ddog-gov.com"}

func invalid(name string) error {
	return fmt.Errorf("Invalid or missing environment variable: %s", name)
}

func datadogAPI(get func(string) string) (*DatadogAPI, error) {
	key, app := get("DD_API_KEY"), get("DD_APP_KEY")
	if key == "" || app == "" {
		return nil, nil
	}
	d := &DatadogAPI{APIKey: strings.TrimSpace(key), AppKey: strings.TrimSpace(app)}
	for name, v := range map[string]string{"DD_API_KEY": d.APIKey, "DD_APP_KEY": d.AppKey} {
		if len(v) < 8 || len(v) > 200 {
			return nil, invalid(name)
		}
	}
	if override := get("DD_API_BASE_URL"); override != "" {
		u, err := url.Parse(override)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, invalid("DD_API_BASE_URL")
		}
		d.BaseURL = strings.TrimRight(override, "/")
		return d, nil
	}
	site := get("DD_SITE")
	if site == "" {
		site = "datadoghq.com"
	}
	if !slices.Contains(datadogSites, site) {
		return nil, invalid("DD_SITE")
	}
	d.BaseURL = "https://api." + site
	return d, nil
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
	var err error
	if c.Datadog, err = datadogAPI(get); err != nil {
		return c, err
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
	return c, nil
}

func FromEnv() (Config, error) { return Load(os.Getenv) }
