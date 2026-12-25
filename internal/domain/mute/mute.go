// Package mute reúne as regras do silêncio: sempre com prazo, porque um silêncio esquecido esconde incidentes de verdade.
package mute

import "time"

const (
	MinMinutes = 1
	MaxMinutes = 7 * 24 * 60
)

// IsMuted diz se o silêncio ainda vale. Ele vale até `until`, exclusive; o provedor o encerra sozinho nesse instante.
func IsMuted(until *time.Time, now time.Time) bool {
	return until != nil && until.After(now)
}

func Until(minutes int, now time.Time) time.Time {
	return now.Add(time.Duration(minutes) * time.Minute)
}
