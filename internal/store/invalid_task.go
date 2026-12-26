package store

import "errors"

// ErrInvalidTask matches every plain refusal of a task call's input: the
// values break a rule and no sentinel names it. Its text is the wire code. A
// caller branches on it with errors.Is, never on the refusal's text, so
// rewording one cannot change an answer.
var ErrInvalidTask = errors.New("invalid_context")

// ErrInvalidTaskRelane is the refusal of a malformed RelaneTask call. It is an
// ErrInvalidTask that the batch relane reports by its own code.
var ErrInvalidTaskRelane = invalidTask("invalid task relane")

type invalidTaskError struct{ text string }

// invalidTask builds one refusal. text is store-authored and says what is
// wrong; it reaches logs and the CLI, not the wire.
func invalidTask(text string) error { return &invalidTaskError{text} }

func (e *invalidTaskError) Error() string        { return e.text }
func (e *invalidTaskError) Is(target error) bool { return target == ErrInvalidTask }
