// SPDX-License-Identifier: GPL-3.0-only

package i18n

// Error is a problem with a translatable description. Err is what the system said,
// and may be nil.
type Error struct {
	Msg Message
	Err error
}

// NewError is an Error with the message key and its arguments, caused by err.
func NewError(err error, key string, args ...string) *Error {
	return &Error{Msg: Message{Key: key, Args: args}, Err: err}
}

func (e *Error) Error() string    { return New("en").M(e.Msg) }
func (e *Error) Unwrap() error    { return e.Err }
func (e *Error) Message() Message { return e.Msg }

// Detail is what the system said, in English, for the log of the service; the
// person gets Msg.
func (e *Error) Detail() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}
