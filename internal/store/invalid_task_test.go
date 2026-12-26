package store

import (
	"errors"
	"testing"
)

func TestInvalidTaskMatchesByTypeNotText(t *testing.T) {
	if err := invalidTask("anything at all"); !errors.Is(err, ErrInvalidTask) || errors.Is(err, ErrInvalidTaskRelane) || err.Error() != "anything at all" {
		t.Fatalf("invalidTask: %v", err)
	}
	if !errors.Is(ErrInvalidTaskRelane, ErrInvalidTask) {
		t.Fatal("a malformed relane is an invalid task call")
	}
	if errors.Is(errors.New("invalid task relane"), ErrInvalidTask) {
		t.Fatal("matched by text")
	}
}
