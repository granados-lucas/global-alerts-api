// Package apperr reúne os erros de negócio que a camada HTTP converte em respostas (400, 404, 409, 501, 502, 503).
package apperr

import (
	"errors"
	"fmt"
)

type Kind int

const (
	Validation    Kind = iota // 400
	NotFound                  // 404
	Conflict                  // 409
	NotConfigured             // 503
	Unsupported               // 501
	BadGateway                // 502
)

type Issue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

type Error struct {
	Kind    Kind
	Message string
	Issues  []Issue
}

func (e *Error) Error() string { return e.Message }

func New(kind Kind, message string) *Error { return &Error{Kind: kind, Message: message} }

func Newf(kind Kind, format string, args ...any) *Error {
	return New(kind, fmt.Sprintf(format, args...))
}

func NotFoundf(format string, args ...any) *Error { return Newf(NotFound, format, args...) }

func Conflictf(format string, args ...any) *Error { return Newf(Conflict, format, args...) }

// Invalid é uma falha de validação com os campos que a causaram.
func Invalid(issues ...Issue) *Error {
	return &Error{Kind: Validation, Message: "validation failed", Issues: issues}
}

// InvalidRule é uma regra de entrada violada que não é de um campo só (400 com a mensagem direta).
func InvalidRule(message string) *Error { return New(Validation, message) }

func As(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}
