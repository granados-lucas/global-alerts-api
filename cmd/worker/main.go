// Comando worker: chama a API em intervalos fixos para avaliar as combinações (as durações só completam com ele)
// e, opcionalmente, reconciliar com a fonte. Roda como um Deployment separado; uma falha não derruba o laço.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	url := flag.String("url", os.Getenv("API_URL"), "endereço da API (ou API_URL)")
	evaluate := flag.Duration("evaluate-every", 30*time.Second, "intervalo da avaliação de combinações (0 desliga)")
	reconcile := flag.Duration("reconcile-every", 0, "intervalo da reconciliação (0 desliga)")
	header := flag.String("identity-header", envOr("AUTH_USER_HEADER", "x-forwarded-email"), "cabeçalho de identidade (auditoria)")
	identity := flag.String("identity", "worker@job", "valor do cabeçalho de identidade")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if *url == "" || (*evaluate <= 0 && *reconcile <= 0) {
		fmt.Fprintln(os.Stderr, "informe --url e ao menos um intervalo")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	c := &caller{base: strings.TrimRight(*url, "/"), header: *header, identity: *identity, log: log, http: &http.Client{Timeout: 30 * time.Second}}

	done := make(chan struct{}, 2)
	loop := func(every time.Duration, path, body string) {
		if every <= 0 {
			done <- struct{}{}
			return
		}
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			c.post(ctx, path, body)
			select {
			case <-ctx.Done():
				done <- struct{}{}
				return
			case <-t.C:
			}
		}
	}
	go loop(*evaluate, "/api/combinations/evaluate", "")
	go loop(*reconcile, "/api/reconciliation", `{"trigger":"schedule"}`)
	<-done
	<-done
}

type caller struct {
	base, header, identity string
	log                    *slog.Logger
	http                   *http.Client
}

func (c *caller) post(ctx context.Context, path, body string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, strings.NewReader(body))
	if err != nil {
		c.log.Error("requisição inválida", "path", path)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(c.header, c.identity)
	resp, err := c.http.Do(req)
	if err != nil {
		c.log.Error("API inalcançável", "path", path)
		return
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 400 {
		c.log.Error("API recusou", "path", path, "status", resp.StatusCode, "body", string(out))
		return
	}
	c.log.Info("ok", "path", path, "status", resp.StatusCode, "body", string(out))
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
