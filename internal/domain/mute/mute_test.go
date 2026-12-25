package mute

import (
	"testing"
	"time"
)

var now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func TestIsMuted(t *testing.T) {
	at := func(s int) *time.Time { v := now.Add(time.Duration(s) * time.Second); return &v }
	if !IsMuted(at(1), now) {
		t.Fatal("deveria valer 1 s antes do fim")
	}
	if IsMuted(at(0), now) {
		t.Fatal("no instante final já expirou")
	}
	if IsMuted(nil, now) {
		t.Fatal("sem silêncio não vale")
	}
}

func TestUntil(t *testing.T) {
	if got := Until(90, now); !got.Equal(time.Date(2026, 1, 1, 13, 30, 0, 0, time.UTC)) {
		t.Fatalf("got %s", got)
	}
	if MaxMinutes != 10080 {
		t.Fatalf("MaxMinutes = %d", MaxMinutes)
	}
}
