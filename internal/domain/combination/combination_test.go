package combination

import (
	"testing"
	"time"
)

func at(hms string) time.Time {
	t, err := time.Parse(time.RFC3339, "2026-01-01T"+hms+"Z")
	if err != nil {
		panic(err)
	}
	return t
}

func ptr[T any](v T) *T { return &v }

func TestRuleMet(t *testing.T) {
	cases := []struct {
		name            string
		cfg             RuleConfig
		alerting, total int
		want            bool
	}{
		{"and todos", RuleConfig{Rule: And}, 2, 2, true},
		{"and falta um", RuleConfig{Rule: And}, 1, 2, false},
		{"and sem componentes", RuleConfig{Rule: And}, 0, 0, false},
		{"or um", RuleConfig{Rule: Or}, 1, 3, true},
		{"or nenhum", RuleConfig{Rule: Or}, 0, 3, false},
		{"at_least exato", RuleConfig{Rule: AtLeast, MinCount: ptr(2)}, 2, 3, true},
		{"at_least acima", RuleConfig{Rule: AtLeast, MinCount: ptr(2)}, 3, 3, true},
		{"at_least abaixo", RuleConfig{Rule: AtLeast, MinCount: ptr(2)}, 1, 3, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := RuleMet(c.cfg, c.alerting, c.total)
			if err != nil || got != c.want {
				t.Fatalf("got %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

func TestAtLeastSemMinCountEErro(t *testing.T) {
	if _, err := RuleMet(RuleConfig{Rule: AtLeast}, 1, 3); err == nil {
		t.Fatal("esperava erro de configuração")
	}
}

func TestNext(t *testing.T) {
	now := at("10:02:00")
	since := at("10:00:00")
	cases := []struct {
		name string
		in   Input
		want Step
	}{
		{"ok com duração 0 vai direto a alert", Input{State: OK, Met: true, Now: now}, Step{Alert, &now, true}},
		{"ok com duração fica pending", Input{State: OK, Met: true, DurationSeconds: 120, Now: now}, Step{Pending, &now, true}},
		{"ok com regra falsa não muda", Input{State: OK, DurationSeconds: 120, Now: now}, Step{OK, nil, false}},
		{"pending vira alert e mantém o início", Input{State: Pending, SatisfiedSince: &since, Met: true, DurationSeconds: 120, Now: now}, Step{Alert, &since, true}},
		{"pending antes da duração", Input{State: Pending, SatisfiedSince: ptr(at("10:00:30")), Met: true, DurationSeconds: 120, Now: now}, Step{Pending, ptr(at("10:00:30")), false}},
		{"pending volta a ok e zera", Input{State: Pending, SatisfiedSince: &since, DurationSeconds: 120, Now: now}, Step{OK, nil, true}},
		{"alert segue alert", Input{State: Alert, SatisfiedSince: &since, Met: true, DurationSeconds: 120, Now: now}, Step{Alert, &since, false}},
		{"alert volta a ok", Input{State: Alert, SatisfiedSince: &since, DurationSeconds: 120, Now: now}, Step{OK, nil, true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Next(c.in)
			same := got.State == c.want.State && got.Changed == c.want.Changed &&
				(got.SatisfiedSince == nil) == (c.want.SatisfiedSince == nil) &&
				(got.SatisfiedSince == nil || got.SatisfiedSince.Equal(*c.want.SatisfiedSince))
			if !same {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestDuracaoDe300sPassaPorPendingEContaDoInstanteDaVolta(t *testing.T) {
	first := Next(Input{State: OK, Met: true, DurationSeconds: 300, Now: at("10:00:00")})
	if first.State != Pending {
		t.Fatalf("got %s", first.State)
	}
	early := Next(Input{State: first.State, SatisfiedSince: first.SatisfiedSince, Met: true, DurationSeconds: 300, Now: at("10:04:59")})
	if early.State != Pending {
		t.Fatalf("aos 299 s: %s", early.State)
	}
	done := Next(Input{State: early.State, SatisfiedSince: early.SatisfiedSince, Met: true, DurationSeconds: 300, Now: at("10:05:00")})
	if done.State != Alert {
		t.Fatalf("aos 300 s: %s", done.State)
	}
	dropped := Next(Input{State: Pending, SatisfiedSince: ptr(at("10:00:00")), DurationSeconds: 120, Now: at("10:01:00")})
	back := Next(Input{State: dropped.State, SatisfiedSince: dropped.SatisfiedSince, Met: true, DurationSeconds: 120, Now: at("10:02:00")})
	if back.State != Pending || !back.SatisfiedSince.Equal(at("10:02:00")) || !back.Changed {
		t.Fatalf("a contagem deveria recomeçar na volta: %+v", back)
	}
}
