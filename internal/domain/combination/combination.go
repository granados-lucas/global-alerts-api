// Package combination traz a regra e o estado de uma combinação de alertas: funções puras, sem banco nem relógio.
package combination

import (
	"errors"
	"time"
)

type Rule string

const (
	And     Rule = "and"
	Or      Rule = "or"
	AtLeast Rule = "at_least"
)

// State: Pending = regra satisfeita, mas a duração exigida ainda não se cumpriu.
type State string

const (
	OK      State = "ok"
	Pending State = "pending"
	Alert   State = "alert"
)

type RuleConfig struct {
	Rule     Rule
	MinCount *int // só para AtLeast
}

var ErrMinCount = errors.New("at_least requires minCount")

// RuleMet diz se a regra vale com `alerting` componentes alertando, de `total`.
func RuleMet(c RuleConfig, alerting, total int) (bool, error) {
	switch c.Rule {
	case And:
		return total >= 1 && alerting == total, nil
	case Or:
		return alerting >= 1, nil
	default:
		if c.MinCount == nil {
			return false, ErrMinCount
		}
		return alerting >= *c.MinCount, nil
	}
}

type Input struct {
	State           State
	SatisfiedSince  *time.Time
	Met             bool
	DurationSeconds int
	Now             time.Time
}

type Step struct {
	State          State
	SatisfiedSince *time.Time
	Changed        bool
}

// Next dá o próximo estado, dado se a regra vale agora e há quanto tempo vale (SatisfiedSince).
func Next(in Input) Step {
	if !in.Met {
		return Step{State: OK, Changed: in.State != OK}
	}
	if in.State == Alert {
		return Step{State: Alert, SatisfiedSince: in.SatisfiedSince}
	}
	since := in.Now
	if in.State == Pending && in.SatisfiedSince != nil {
		since = *in.SatisfiedSince
	}
	if in.Now.Sub(since) >= time.Duration(in.DurationSeconds)*time.Second {
		return Step{State: Alert, SatisfiedSince: &since, Changed: true}
	}
	return Step{State: Pending, SatisfiedSince: &since, Changed: in.State != Pending}
}
