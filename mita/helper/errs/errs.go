package errs

import "fmt"

type Invalid struct{ Msg string }

func (e Invalid) Error() string { return e.Msg }

func Invalidf(format string, args ...any) error {
	return Invalid{fmt.Sprintf(format, args...)}
}

type Delivery struct{ Msg string }

func (e Delivery) Error() string { return e.Msg }
