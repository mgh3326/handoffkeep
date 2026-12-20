package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"strconv"
	"strings"
	"time"
)

const returnClosedUsage = "usage: tasks return-closed <id> --reason <text>"

// taskReturnClosedCmd serves "tasks return-closed <id> --reason <text>" (hk 9492).
func taskReturnClosedCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("tasks return-closed", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := remoteClient(fs)
	reason := fs.String("reason", "", "reason for returning the task")
	ordered, err := splitArgs(args[1:], "reason")
	if err != nil {
		return err
	}
	if err := fs.Parse(ordered); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New(returnClosedUsage)
	}
	id, err := strconv.ParseInt(fs.Arg(0), 10, 64)
	if err != nil || id < 1 {
		return errors.New("task id must be positive")
	}
	if strings.TrimSpace(*reason) == "" {
		return errors.New("tasks return-closed requires --reason")
	}
	if err := mustClient(c); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	x, returned, err := c.ReturnTaskFromClosedChanges(ctx, id, *reason)
	if err != nil {
		return err
	}
	return printJSON(out, map[string]any{"task": x, "returned": returned})
}
