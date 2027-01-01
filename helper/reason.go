package main

import (
	"errors"
	"fmt"
)

// reason: why it did not work out, as a code. The translation is in the extension, in _locales
// under the same name, args are put into it in order.
type reason struct {
	Code string   `json:"code"`
	Args []string `json:"args,omitempty"`
}

// coded is an error with a code for the extension. Its text goes only to the log.
type coded interface {
	error
	why() reason
}

type failure struct {
	reason
	text  string
	cause error // what led to it, may be absent
}

func (f *failure) why() reason   { return f.reason }
func (f *failure) Unwrap() error { return f.cause }
func (f *failure) Error() string {
	if f.cause != nil {
		return f.text + ": " + f.cause.Error()
	}
	return f.text
}

// because makes an error with a code. args go into both the text and the translation.
func because(code, text string, args ...any) error {
	f := &failure{reason: reason{Code: code}, text: fmt.Sprintf(text, args...)}
	for _, a := range args {
		f.Args = append(f.Args, fmt.Sprint(a))
	}
	return f
}

// dueTo adds to the error cause at which step it happened.
func dueTo(cause error, code, text string) error {
	return &failure{reason: reason{Code: code}, text: text, cause: cause}
}

// reasonsOf breaks an error down into codes, from the general to the particular. A foreign error goes last as it is.
func reasonsOf(err error) []reason {
	var list []reason
	for err != nil {
		var c coded
		if !errors.As(err, &c) {
			return append(list, reason{Code: "detail", Args: []string{err.Error()}})
		}
		list = append(list, c.why())
		err = errors.Unwrap(c)
	}
	return list
}
