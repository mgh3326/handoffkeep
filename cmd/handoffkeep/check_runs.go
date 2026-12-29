package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func checkRunCmd(args []string, stdin io.Reader, out io.Writer) error {
	action := "list"
	args0 := args[0]
	args = args[1:]
	if args0 == "check-run" {
		if len(args) == 0 {
			return errors.New("check-run add | replace N | show N | due")
		}
		action, args = args[0], args[1:]
		if action == "list" {
			return errors.New("use tasks check-runs --project P")
		}
	}
	fs := flag.NewFlagSet("tasks "+args0, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := remoteClient(fs)
	project := fs.String("project", "", "project")
	var file string
	var number, merges, hours int64
	var limit int
	var off bool
	switch action {
	case "list":
		fs.IntVar(&limit, "limit", 20, "runs to read (1..100)")
	case "add":
		fs.Int64Var(&number, "number", 0, "first run number")
		fallthrough
	case "replace":
		fs.StringVar(&file, "file", "", "JSON file or -")
	case "show":
	case "due":
		fs.Int64Var(&merges, "merges", 0, "merge threshold")
		fs.Int64Var(&hours, "hours", 0, "hour threshold")
		fs.BoolVar(&off, "off", false, "remove rule")
	default:
		return errors.New("check-run add | replace N | show N | due")
	}
	ordered, err := splitArgs(args, "project", "limit", "number", "file", "merges", "hours")
	if err != nil {
		return err
	}
	if err = fs.Parse(ordered); err != nil {
		return err
	}
	if *project == "" {
		return errors.New("--project required")
	}
	seen := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	if action == "show" || action == "replace" {
		number, err = strconv.ParseInt(fs.Arg(0), 10, 64)
		if err != nil || number < 1 || fs.NArg() != 1 {
			return fmt.Errorf("check-run %s requires a positive number", action)
		}
	} else if fs.NArg() != 0 {
		return errors.New("unexpected check-run argument")
	}
	if err = mustClient(c); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var result any
	switch action {
	case "list":
		runs, e := c.ListCheckRuns(ctx, *project, limit)
		result, err = map[string]any{"runs": runs}, e
	case "show":
		result, err = c.GetCheckRun(ctx, *project, number)
	case "due":
		var rule *store.CheckRunRule
		if seen["merges"] || seen["hours"] || seen["off"] {
			if off && (seen["merges"] || seen["hours"]) || !off && (merges < 1 || hours < 1) {
				return errors.New("due requires --merges M --hours H (both positive) or --off")
			}
			rule = &store.CheckRunRule{Merges: merges, Hours: hours, Off: off}
		}
		result, err = c.CheckRunDue(ctx, *project, rule)
	case "add", "replace":
		if file == "" {
			return errors.New("--file required")
		}
		if file != "-" {
			f, e := os.Open(file)
			if e != nil {
				return e
			}
			defer f.Close()
			stdin = f
		}
		var input store.CheckRunFile
		fileBytes := &io.LimitedReader{R: stdin, N: store.DocumentWireMaxBytes + 1}
		dec := json.NewDecoder(fileBytes)
		dec.DisallowUnknownFields()
		if err = dec.Decode(&input); err != nil {
			return fmt.Errorf("--file: %w", err)
		}
		if dec.Decode(new(json.RawMessage)) != io.EOF || fileBytes.N == 0 {
			return errors.New("--file: expected one JSON object")
		}
		in := store.CheckRunInput(input)
		if action == "add" {
			var first *int64
			if seen["number"] {
				first = &number
			}
			result, err = c.AddCheckRun(ctx, *project, first, in)
		} else {
			result, err = c.ReplaceCheckRun(ctx, *project, number, in)
		}
	}
	if err != nil {
		return err
	}
	return printJSON(out, result)
}
