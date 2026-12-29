package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// taskModelCmd is the milestone surface: tasks milestone create <name>,
// tasks milestone update <id> [--name] [--description] [--order],
// tasks milestone <task-id>... --to <id> | --clear, and tasks milestones.
func taskModelCmd(args []string, out io.Writer) error {
	command := args[0]
	fs := flag.NewFlagSet("tasks "+command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := remoteClient(fs)
	to := fs.Int64("to", 0, "milestone id")
	clear := fs.Bool("clear", false, "clear the task's milestone")
	project := fs.String("project", "", "milestone project")
	name := fs.String("name", "", "milestone name")
	description := fs.String("description", "", "milestone description")
	order := fs.Int("order", 0, "milestone sort order")
	ordered, err := splitArgs(args[1:], "to", "project", "name", "description", "order")
	if err != nil {
		return err
	}
	if err = fs.Parse(ordered); err != nil {
		return err
	}
	if err = mustClient(c); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if command == "milestones" {
		if fs.NArg() != 0 {
			return errors.New("usage: tasks milestones [--project <project>]")
		}
		milestones, err := c.ListMilestones(ctx, *project)
		if err != nil {
			return err
		}
		if milestones == nil {
			milestones = []store.MilestoneSummary{}
		}
		return printJSON(out, map[string]any{"milestones": milestones})
	}
	present := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { present[f.Name] = true })
	switch {
	case fs.NArg() >= 1 && fs.Arg(0) == "create":
		if fs.NArg() != 2 || strings.TrimSpace(*project) == "" {
			return errors.New("usage: tasks milestone create <name> --project <project> [--description <d>] [--order <n>]")
		}
		result, err := c.CreateMilestone(ctx, store.ProjectMilestone{Project: *project, Name: fs.Arg(1), Description: *description, SortOrder: *order})
		if err != nil {
			return err
		}
		return printJSON(out, result)
	case fs.NArg() >= 1 && fs.Arg(0) == "update":
		if fs.NArg() != 2 {
			return errors.New("usage: tasks milestone update <id> [--name <n>] [--description <d>] [--order <n>]")
		}
		if present["project"] || present["to"] || present["clear"] {
			return errors.New("tasks milestone update takes --name, --description and --order; a milestone's project is fixed")
		}
		id, e := strconv.ParseInt(fs.Arg(1), 10, 64)
		if e != nil || id < 1 {
			return errors.New("milestone id must be positive")
		}
		var p store.MilestonePatch
		if present["name"] {
			p.Name = name
		}
		if present["description"] {
			p.Description = description
		}
		if present["order"] {
			p.SortOrder = order
		}
		if p.Name == nil && p.Description == nil && p.SortOrder == nil {
			return errors.New("tasks milestone update needs at least one of --name, --description or --order")
		}
		result, e := c.PatchMilestone(ctx, id, p)
		if e != nil {
			return e
		}
		return printJSON(out, result)
	}
	// Exactly one of --to <id> (an id that is set) and --clear. The presence
	// map decides, so --to=0 is refused rather than read as unset.
	toSet := present["to"]
	if toSet == *clear || (toSet && *to < 1) || fs.NArg() < 1 {
		return errors.New("usage: tasks milestone <task-id>... --to <milestone-id> | --clear")
	}
	// Every id is parsed before the first request, so a malformed one sends nothing.
	ids := make([]int64, 0, fs.NArg())
	for _, arg := range fs.Args() {
		id, e := strconv.ParseInt(arg, 10, 64)
		if e != nil || id < 1 {
			return fmt.Errorf("task id must be positive: %q", arg)
		}
		ids = append(ids, id)
	}
	var m *int64
	if !*clear {
		m = to
	}
	// One request per task, in the order given. At the first refusal it stops:
	// the tasks already set keep their milestone, and running the same line
	// again is safe because a task already in place does not change.
	results := make([]store.Task, 0, len(ids))
	for _, id := range ids {
		x, err := c.SetTaskMilestone(ctx, id, m)
		if err != nil {
			return &milestoneStopError{task: id, done: len(results), total: len(ids), cause: err}
		}
		results = append(results, x)
	}
	return printJSON(out, results)
}

// milestoneStopError is a bulk set that stopped at a refusal. It wraps nothing:
// a wrapped server error would let reportError replace this whole line with
// the cause's wording, which hides the task and the progress.
type milestoneStopError struct {
	task        int64
	done, total int
	cause       error
}

func (e *milestoneStopError) Error() string {
	return fmt.Sprintf("tasks milestone stopped at task %d after %d of %d set: %s", e.task, e.done, e.total, errorText(e.cause))
}
