package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/attachmentarchive"
	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/filelink"
	"github.com/mgh3326/handoffkeep/internal/hubforward"
	hkmcp "github.com/mgh3326/handoffkeep/internal/mcp"
	"github.com/mgh3326/handoffkeep/internal/remote"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/telemetry"
	"github.com/mgh3326/handoffkeep/internal/ui"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		reportError(os.Stderr, err)
		var exit exitCodeError
		if errors.As(err, &exit) {
			os.Exit(exit.code)
		}
		os.Exit(1)
	}
}
func run(args []string, out, errout io.Writer) error {
	remote.ForgetCachedCapabilities()
	if len(args) == 0 {
		return errors.New("usage: handoffkeep serve|sync|ledger|since|status|mcp|doc|attach|store-copy|tasks|tickets|decisions|placements|waits|lanes|dots|agents|services|builds|changes|youtrack|version")
	}
	switch args[0] {
	case "sync":
		return syncCmd(args[1:], out)
	case "ledger":
		return ledgerCmd(args[1:], out)
	case "since":
		return sinceCmd(args[1:], out)
	case "status":
		return statusCmd(args[1:], out)
	case "serve":
		return serve(args[1:], errout)
	case "store-copy":
		return storeCopyCmd(args[1:], out)
	case "mcp":
		return runMCP()
	case "doc":
		return docCmd(args[1:], out)
	case "attach", "attachments":
		return attachCmd(args[1:], out)
	case "translations":
		return translationsCmd(args[1:], out)
	case "tasks":
		return tasksCmdE(args[1:], out, errout)
	case "tickets":
		return ticketsCmd(args[1:], out)
	case "decisions":
		return decisionsCmd(args[1:], out)
	case "waits":
		return waitsCmd(args[1:], out)
	case "lanes":
		return lanesCmd(args[1:], out)
	case "placements":
		return placementsCmd(args[1:], out)
	case "dots", "agents":
		return agentCmd(args[0], args[1:], out, errout)
	case "jobs":
		return jobsCmd(args[1:], out)
	case "services":
		return servicesCmd(args[1:], out)
	case "builds":
		return buildsCmd(args[1:], os.Stdin, out)
	case "changes":
		return changesCmd(args[1:], out)
	case "youtrack", "yt":
		return youtrackCmd(args[1:], out)
	case "version", "--version":
		return versionCmd(args[1:], out)
	default:
		return errors.New("usage: handoffkeep serve|sync|ledger|since|status|mcp|doc|attach|store-copy|tasks|tickets|decisions|placements|waits|lanes|dots|agents|services|builds|changes|youtrack|version")
	}
}

// clientKeys are the env/config.env credentials every hk client is built
// from. Environment values win per key; config.env only fills keys the
// environment left unset.
type clientKeys struct {
	url, token                 string
	cfAccessID, cfAccessSecret string
}

func config() clientKeys {
	k := clientKeys{
		url:            os.Getenv("HANDOFFKEEP_URL"),
		token:          os.Getenv("HANDOFFKEEP_TOKEN"),
		cfAccessID:     os.Getenv("HANDOFFKEEP_CF_ACCESS_CLIENT_ID"),
		cfAccessSecret: os.Getenv("HANDOFFKEEP_CF_ACCESS_CLIENT_SECRET"),
	}
	if k.url != "" && k.token != "" && k.cfAccessID != "" && k.cfAccessSecret != "" {
		return k
	}
	home, _ := os.UserHomeDir()
	b, _ := os.ReadFile(filepath.Join(home, ".config/handoffkeep/config.env"))
	for _, l := range strings.Split(string(b), "\n") {
		key, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok {
			continue
		}
		switch key {
		case "HANDOFFKEEP_URL":
			if k.url == "" {
				k.url = v
			}
		case "HANDOFFKEEP_TOKEN":
			if k.token == "" {
				k.token = v
			}
		case "HANDOFFKEEP_CF_ACCESS_CLIENT_ID":
			if k.cfAccessID == "" {
				k.cfAccessID = v
			}
		case "HANDOFFKEEP_CF_ACCESS_CLIENT_SECRET":
			if k.cfAccessSecret == "" {
				k.cfAccessSecret = v
			}
		}
	}
	return k
}
func remoteClient(fs *flag.FlagSet) *remote.Client {
	k := config()
	c := &remote.Client{CFAccessClientID: k.cfAccessID, CFAccessClientSecret: k.cfAccessSecret}
	fs.StringVar(&c.URL, "url", k.url, "handoffkeep HTTP URL")
	fs.StringVar(&c.Token, "token", k.token, "handoffkeep bearer token")
	return c
}

// configuredClient builds the client for the paths that take no --url/--token
// flags — the mcp stdio server and the local comparison — so the
// optional CF Access service-token pair reaches those requests too.
func configuredClient() remote.Client {
	k := config()
	return remote.Client{URL: k.url, Token: k.token, CFAccessClientID: k.cfAccessID, CFAccessClientSecret: k.cfAccessSecret}
}
func mustClient(c *remote.Client) error {
	if c.URL == "" || c.Token == "" {
		return errors.New("HANDOFFKEEP_URL and HANDOFFKEEP_TOKEN are required (or ~/.config/handoffkeep/config.env)")
	}
	return remote.CFAccessPairError(c.CFAccessClientID, c.CFAccessClientSecret)
}
func printJSON(w io.Writer, v any) error { return json.NewEncoder(w).Encode(v) }

type refFlags []string

func (r *refFlags) String() string         { return strings.Join(*r, ",") }
func (r *refFlags) Set(value string) error { *r = append(*r, value); return nil }

// taskRefs builds a refs patch. Grade and tier go on the wire as
// refs.linear.{grade,tier} for one release (hk 4425): the CLI deploys before
// the server, and the previous server refuses an unknown refs.grade key. This
// server stores them as refs.grade/refs.tier too (store.syncLegacyGradeTier).
// The next release sends refs.grade/refs.tier.
func taskRefs(pr, headSHA, reportPath, jobID, grade, tier string) (*store.TaskRefs, bool) {
	x := &store.TaskRefs{PR: pr, HeadSHA: headSHA, ReportPath: reportPath, JobID: jobID}
	if grade != "" || tier != "" {
		x.Linear = &store.TaskLinear{Grade: grade, Tier: tier}
	}
	return x, pr != "" || headSHA != "" || reportPath != "" || jobID != "" || x.Linear != nil
}

func normalizeTaskArgs(args []string) ([]string, error) {
	valueFlags := map[string]bool{"--url": true, "--token": true, "--lane": true, "--parent-lane": true, "--state": true, "--title": true, "--title-ko": true, "--body-ko": true, "--kind": true, "--priority": true, "--expected": true, "--by": true, "--to": true, "--closure": true, "--evidence": true, "--note": true, "--reason": true, "--question": true, "--limit": true, "--pr": true, "--head-sha": true, "--report-path": true, "--job-id": true, "--no-job": true, "--option": true, "--recommended": true, "--tier": true, "--grade": true, "--origin-pr": true, "--origin-task": true, "--doc": true, "--project": true, "--area": true, "--parent": true, "--duplicate-of": true, "--link": true, "--milestone": true}
	flags, positional := []string{}, []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			flags = append(flags, arg)
			if valueFlags[arg] {
				i++
				if i >= len(args) {
					return nil, fmt.Errorf("%s requires a value", arg)
				}
				flags = append(flags, args[i])
			}
		} else {
			positional = append(positional, arg)
		}
	}
	return append(flags, positional...), nil
}

// taskCreateRequirements is the hint tasks add appends to a server-side
// invalid_context rejection. The kind set comes from the server's own
// vocabulary in internal/store so the hint cannot drift from it.
func taskCreateRequirements() string {
	return "tasks add requires --lane <name> and --title <text>, and --kind must be one of " + strings.Join(store.TaskKinds(), ", ")
}

// tasksHelp is the help tasks list -h and tasks search -h print instead of a
// bare "flag: help requested" (hk 6479): the usage plus the limits and
// allowed values the server enforces. Other subcommands keep the old output.
func tasksHelp(sub string) string {
	if sub == "search" {
		return tasksSearchUsage()
	}
	return tasksListUsage()
}

// tasksListUsage states what the default listing returns and what each
// filter accepts. The state and area sets come from the store's own
// vocabularies so the help cannot drift from them.
func tasksListUsage() string {
	return `usage: tasks list [--lane L] [--state S] [--parent-lane P] [--project P] [--area A] [--stalled] [--limit N]
  Lists the oldest tasks first, 20 by default.
  --limit accepts 1..1000 (default 20); the server names the parameter when it refuses one.
  --state accepts: ` + strings.Join(store.AcceptedStateNames(), ", ") + `.
  --area accepts the closed vocabulary listed by tasks areas; --stalled accepts true or false.`
}

// tasksSearchUsage states the duplicate check before tasks add: words across
// every state, relevance first, newest first within equal rank.
func tasksSearchUsage() string {
	return `usage: tasks search <words...> [--project P] [--state S | --open] [--lane L] [--limit N]
  Finds tasks by words across every state: the duplicate check before tasks add.
  Results come back by relevance, newest first within equal rank; no match exits 0 with {"tasks":[]}.
  Searches the title, the body and each comment, also in their Korean translations.
  Words may be in any order and any letter case, all in one of those; more than 8 words are one phrase.
  --limit accepts 1..50 (default 20).
  --state accepts: ` + strings.Join(store.AcceptedStateNames(), ", ") + `.
  --open keeps only unfinished tasks (everything but merged, deployed, completed, dropped and duplicate) and is exclusive with --state.`
}
func tasksCmd(args []string, out io.Writer) error {
	return tasksCmdE(args, out, os.Stderr)
}

func tasksCmdE(args []string, out, errout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: tasks add|list|search|export|claim|transition|reopen|return-closed|rebind|relane|project|projects|owner|owners|milestone|milestones|set-area|areas|set-priority|close-rule|parent|relate|unrelate|wait|unwait|backfill-hierarchy|order|order-request|order-ack|order-withdraw|doc-ref|decision-request|decision-resolve|show|comment|comments|disposition|event|sweep|drift|settle-merged|hygiene|intake|triage")
	}
	if args[0] == "disposition" {
		return dispositionCmd(args[1:], out)
	}
	if args[0] == "comment" || args[0] == "comments" {
		return taskCommentsCmd(args, os.Stdin, out)
	}
	if args[0] == "relane" {
		return taskRelaneCmd(args, os.Stdin, out)
	}
	if args[0] == "rebind" {
		return taskRebindCmd(args[1:], out)
	}
	if args[0] == "set-priority" {
		return taskPriorityCmd(args, out)
	}
	if args[0] == "close-rule" {
		return taskCloseRuleCmd(args, out)
	}
	if args[0] == "parent" {
		return taskParentCmd(args[1:], out)
	}
	if args[0] == "relate" || args[0] == "unrelate" {
		return taskRelationCmd(args, out)
	}
	if args[0] == "wait" || args[0] == "unwait" {
		return taskWaitCmd(args, out)
	}
	if args[0] == "backfill-hierarchy" {
		return taskBackfillHierarchyCmd(args[1:], out)
	}
	if args[0] == "project" || args[0] == "projects" {
		return taskProjectCmd(args, out, errout)
	}
	if args[0] == "owner" || args[0] == "owners" {
		return taskOwnerCmd(args, out)
	}
	if args[0] == "check-run" || args[0] == "check-runs" {
		return checkRunCmd(args, os.Stdin, out)
	}
	if args[0] == "milestone" || args[0] == "milestones" {
		return taskModelCmd(args, out)
	}
	if args[0] == "set-area" || args[0] == "areas" {
		return taskAreaCmd(args, out)
	}
	if args[0] == "doc-ref" {
		return taskDocRefCmd(args, out)
	}
	if args[0] == "order" {
		return taskOrderCmd(args, out)
	}
	if args[0] == "order-request" {
		return taskOrderRequestCmd(args, out)
	}
	if args[0] == "order-ack" {
		return taskOrderAckCmd(args, out)
	}
	if args[0] == "order-withdraw" {
		return taskOrderWithdrawCmd(args, out)
	}
	if args[0] == "decision-request" {
		return decisionRequestCmd(args, out)
	}
	if args[0] == "decision-resolve" {
		return decisionResolveCmd(args, out, errout)
	}
	if args[0] == "event" {
		return taskEventCmd(args[1:], out)
	}
	if args[0] == "sweep" {
		return taskSweepCmd(args[1:], out)
	}
	if args[0] == "drift" {
		return taskDriftCmd(args[1:], out)
	}
	if args[0] == "settle-merged" {
		return taskSettleMergedCmd(args[1:], out)
	}
	if args[0] == "hygiene" {
		return taskHygieneCmd(args[1:], out)
	}
	if args[0] == "intake" {
		return taskIntakeCmd(args[1:], out)
	}
	if args[0] == "triage" {
		return taskTriageCmd(args[1:], out)
	}
	if args[0] == "return-closed" {
		return taskReturnClosedCmd(args, out)
	}
	fs := flag.NewFlagSet("tasks "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := remoteClient(fs)
	lane := fs.String("lane", "", "task lane")
	parentLane := fs.String("parent-lane", "", "parent lane")
	milestone := fs.Int64("milestone", 0, "milestone id (tasks add and tasks list only)")
	state := fs.String("state", "", "task state (triage, backlog, unstarted, researching, developing, reviewing, merged, deployed, completed, dropped, duplicate, icebox; old names such as in_progress or hold are still accepted)")
	parentID := fs.Int64("parent", 0, "parent task id (tasks add only)")
	duplicateOf := fs.Int64("duplicate-of", 0, "task a duplicate transition points at (tasks transition --to duplicate)")
	link := fs.Int64("link", 0, "existing task to relate the new task to as related, answering the duplicate check (tasks add only)")
	newTask := fs.Bool("new", false, "file the task without the duplicate check (tasks add only)")
	set := fs.Bool("set", false, "apply a triage exit to the task's children still in triage (tasks transition only)")
	project := fs.String("project", "", "task project (required on add; an explicit empty value lists legacy no-project rows on list/export)")
	area := fs.String("area", "", "task area from the closed vocabulary listed by tasks areas (optional on add; an explicit empty value lists no-area rows on list)")
	title := fs.String("title", "", "task title")
	titleKo := fs.String("title-ko", "", "Korean title translation")
	bodyKo := fs.String("body-ko", "", "Korean body translation")
	kind := fs.String("kind", "implement", "task kind")
	priority := fs.Int("priority", 0, "1 urgent, 2 high, 3 normal, 4 low, 0 none; lists show 1 first and 0 last")
	expected := fs.String("expected", "", "expected task duration (for example 4h or 1d; tasks add only)")
	by := fs.String("by", "", "session label")
	to := fs.String("to", "", "target state")
	closure := fs.String("closure", "", "closure type")
	evidence := fs.String("evidence", "", "closure evidence")
	note := fs.String("note", "", "transition note")
	reason := fs.String("reason", "", "reason required for reopen")
	question := fs.String("question", "", "question required for needs_decision")
	limit := fs.Int("limit", 20, "maximum results")
	stalled := fs.Bool("stalled", false, "list only stalled tasks: started, not awaiting a decision, no activity within the server's started_stalled_hours (tasks list only)")
	open := fs.Bool("open", false, "search only unfinished tasks: everything but merged, deployed, completed, dropped and duplicate (tasks search only, exclusive with --state)")
	pr := fs.String("pr", "", "pull request reference; with --to merged from an open state before reviewing, the merged PR that delivered the task (hk checks its change record)")
	headSHA := fs.String("head-sha", "", "head revision reference")
	reportPath := fs.String("report-path", "", "report path reference")
	jobID := fs.String("job-id", "", "job reference")
	noJob := fs.String("no-job", "", "recorded reason a transition into a started state may run without refs.job_id (exclusive with --job-id)")
	originPR := fs.String("origin-pr", "", "merged pull request this task came from")
	originTask := fs.Int64("origin-task", 0, "task this task came from (a disposition item for an ordered follow-up)")
	bodyDoc := fs.String("doc", "", "hk document key holding the task body: key or key#section (tasks add only)")
	tier := fs.String("tier", "", "task tier, refs.tier (T0..T3)")
	grade := fs.String("grade", "", "task grade, refs.grade (SS..C)")
	var optionValues refFlags
	fs.Var(&optionValues, "option", "decision option A|label (repeatable)")
	recommended := fs.String("recommended", "", "recommended decision option key")
	noFreeAnswer := fs.Bool("no-free-answer", false, "disallow a free-form answer")
	parseArgs, err := normalizeTaskArgs(args[1:])
	if err != nil {
		return err
	}
	if err := fs.Parse(parseArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) && (args[0] == "list" || args[0] == "search") {
			fmt.Fprintln(out, tasksHelp(args[0]))
			return nil
		}
		return err
	}
	docFlagUsed, noJobSet, projectSet, areaSet, expectedSet := false, false, false, false, false
	milestoneSet := false
	parentSet, duplicateOfSet, stalledSet := false, false, false
	linkSet, kindSet, prioritySet := false, false, false
	closureSet := false
	openSet := false
	stateSet := false
	fs.Visit(func(item *flag.Flag) {
		switch item.Name {
		case "closure", "evidence":
			closureSet = true
		case "link":
			linkSet = true
		case "kind":
			kindSet = true
		case "priority":
			prioritySet = true
		}
		if item.Name == "stalled" {
			stalledSet = true
		}
		if item.Name == "open" {
			openSet = true
		}
		if item.Name == "state" {
			stateSet = true
		}
		if item.Name == "parent" {
			parentSet = true
		}
		if item.Name == "duplicate-of" {
			duplicateOfSet = true
		}
		if item.Name == "expected" {
			expectedSet = true
		}
		if item.Name == "doc" {
			docFlagUsed = true
		}
		if item.Name == "no-job" {
			noJobSet = true
		}
		if item.Name == "project" {
			projectSet = true
		}
		if item.Name == "area" {
			areaSet = true
		}
		if item.Name == "milestone" {
			milestoneSet = true
		}
	})
	noJobReason := ""
	if noJobSet {
		// An explicit empty flag is a caller mistake, not a request for the
		// exemption: refuse before any request is sent.
		noJobReason = strings.TrimSpace(*noJob)
		if noJobReason == "" {
			return errors.New("--no-job requires a non-empty reason")
		}
		switch args[0] {
		case "claim", "transition":
		default:
			return fmt.Errorf("--no-job is not accepted by tasks %s", args[0])
		}
	}
	// A task body is attached only when the task is filed; no other
	// subcommand writes body_doc, so the flag must not be silently ignored.
	if milestoneSet && ((args[0] != "add" && args[0] != "list") || *milestone < 1) {
		return errors.New("--milestone requires a positive milestone id and is accepted only by tasks add and tasks list")
	}
	if expectedSet && (args[0] != "add" || !store.ValidExpected(*expected)) {
		return errors.New("--expected requires a positive duration and is accepted only by tasks add")
	}
	if parentSet && (args[0] != "add" || *parentID < 1) {
		return errors.New("--parent requires a positive task id and is accepted only by tasks add (tasks parent changes an existing task)")
	}
	if linkSet && (args[0] != "add" || *link < 1) {
		return errors.New("--link requires a positive task id and is accepted only by tasks add")
	}
	if *newTask && args[0] != "add" {
		return errors.New("--new is accepted only by tasks add")
	}
	if linkSet && *newTask {
		return errors.New("--link and --new are exclusive")
	}
	if closureSet && args[0] != "transition" {
		return errors.New("--closure/--evidence are accepted only by tasks transition")
	}
	// --state is the list/add filter; a transition names its target with --to.
	// Refused here so no request is sent with the target missing.
	if stateSet && args[0] == "transition" {
		return errors.New("tasks transition takes --to <state>; --state is a list filter")
	}
	if *set && args[0] != "transition" {
		return errors.New("--set is accepted only by tasks transition")
	}
	if duplicateOfSet && (args[0] != "transition" || *duplicateOf < 1) {
		return errors.New("--duplicate-of requires a positive task id and is accepted only by tasks transition")
	}
	if stalledSet && args[0] != "list" {
		return errors.New("--stalled is accepted only by tasks list")
	}
	if openSet && args[0] != "search" {
		return errors.New("--open is accepted only by tasks search")
	}
	if docFlagUsed && args[0] != "add" {
		return errors.New("--doc is accepted only by tasks add")
	}
	if areaSet && args[0] != "add" && args[0] != "list" {
		return errors.New("--area is accepted only by tasks add and tasks list (tasks set-area changes an existing task)")
	}
	// The vocabulary is a code constant shared with the server, so a bad
	// value is refused here and no request is sent.
	if areaSet && (args[0] != "list" || *area != "") {
		if err := store.CheckTaskArea(area); err != nil {
			return err
		}
	}
	if err := mustClient(c); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	parseID := func() (int64, error) {
		if fs.NArg() != 1 {
			return 0, errors.New("task command requires id")
		}
		id, err := strconv.ParseInt(fs.Arg(0), 10, 64)
		if err != nil || id < 1 {
			return 0, errors.New("task id must be positive")
		}
		return id, nil
	}
	switch args[0] {
	case "add":
		if fs.NArg() != 0 {
			return errors.New("tasks add takes flags only")
		}
		if !projectSet || strings.TrimSpace(*project) == "" {
			return errors.New("tasks add requires --project <name> (the allowed set is listed by tasks projects)")
		}
		// Shape only: the document may be written after the task is filed.
		if *bodyDoc != "" && !store.ValidBodyDoc(*bodyDoc) {
			return errors.New("--doc must be a document key or key#section")
		}
		refs, _ := taskRefs(*pr, *headSHA, *reportPath, *jobID, *grade, *tier)
		refs.OriginPR, refs.OriginTask = *originPR, *originTask
		var areaTag *string
		if areaSet {
			areaTag = area
		}
		var expectedDuration *string
		if expectedSet {
			expectedDuration = expected
		}
		var parent *int64
		if *parentID > 0 {
			parent = parentID
		}
		var originalBody string
		if *bodyKo != "" {
			if *bodyDoc == "" {
				return errors.New("--body-ko requires --doc")
			}
			doc, found, err := c.GetDocument(ctx, strings.SplitN(*bodyDoc, "#", 2)[0])
			if err != nil {
				return err
			}
			if !found {
				return errors.New("--body-ko requires an existing document")
			}
			originalBody = doc.Body
		}
		var milestoneID *int64
		if milestoneSet {
			milestoneID = milestone
		}
		x, err := c.CreateTaskChecked(ctx, store.Task{ParentID: parent, Expected: expectedDuration, Lane: *lane, ParentLane: *parentLane, Title: *title, Kind: *kind, Priority: *priority, Refs: *refs, BodyDoc: *bodyDoc, Project: project, Area: areaTag, MilestoneID: milestoneID}, store.DuplicateCheck{Link: *link, New: *newTask})
		if err != nil {
			// invalid_context on create is a validation failure; append the
			// add requirements rather than leave a bare code to diagnose.
			var he *remote.HTTPError
			if errors.As(err, &he) && he.Code == "invalid_context" {
				return fmt.Errorf("%w — %s", err, taskCreateRequirements())
			}
			if remote.ErrorCode(err) == "similar_tasks" {
				return fmt.Errorf("%w — pass --link <id> to relate the new task to one of them, or --new to file it anyway", err)
			}
			return err
		}
		rows := []store.Translation{}
		if *titleKo != "" {
			rows = append(rows, store.Translation{Entity: "task", EntityID: strconv.FormatInt(x.ID, 10), Field: "title", Lang: "ko", SourceSHA256: store.SourceSHA256(x.Title), Text: *titleKo, Translator: "cli"})
		}
		if *bodyKo != "" {
			rows = append(rows, store.Translation{Entity: "task", EntityID: strconv.FormatInt(x.ID, 10), Field: "body", Lang: "ko", SourceSHA256: store.SourceSHA256(originalBody), Text: *bodyKo, Translator: "cli"})
		}
		translationError := ""
		if len(rows) > 0 {
			if _, err := c.PutTranslations(ctx, rows); err != nil {
				translationError = "translation_write_failed"
			}
		}
		return printJSON(out, struct {
			store.Task
			TranslationError string `json:"translation_error,omitempty"`
		}{x, translationError})
	case "list":
		if fs.NArg() != 0 {
			return errors.New("tasks list takes flags only")
		}
		var projectFilter *string
		if projectSet {
			projectFilter = project
		}
		var areaFilter *string
		if areaSet {
			areaFilter = area
		}
		var milestoneFilter *int64
		if milestoneSet {
			milestoneFilter = milestone
		}
		var xs []store.Task
		if *stalled || milestoneFilter != nil {
			xs, err = c.ListTasksFiltered(ctx, store.TaskQuery{Lane: *lane, State: *state, ParentLane: *parentLane, Project: projectFilter, Area: areaFilter, Stalled: *stalled, MilestoneID: milestoneFilter, Limit: *limit})
		} else {
			xs, err = c.ListTasks(ctx, *lane, *state, *parentLane, projectFilter, areaFilter, *limit)
		}
		if err != nil {
			return err
		}
		return printJSON(out, map[string]any{"tasks": xs})
	case "search":
		words := fs.Args()
		if len(words) == 0 {
			return errors.New(tasksSearchUsage())
		}
		if *open && strings.TrimSpace(*state) != "" {
			return errors.New("--open and --state are exclusive")
		}
		if *limit < 1 || *limit > 50 {
			return errors.New("tasks search --limit must be between 1 and 50")
		}
		var projectFilter *string
		if projectSet {
			projectFilter = project
		}
		xs, truncated, err := c.SearchTasks(ctx, strings.Join(words, " "), *lane, *state, projectFilter, *open, *limit)
		if err != nil {
			return err
		}
		if xs == nil {
			xs = []store.Task{}
		}
		if truncated {
			// A cut window can hide matches: say so rather than read as "no duplicate".
			return printJSON(out, map[string]any{"tasks": xs, "truncated": true})
		}
		return printJSON(out, map[string]any{"tasks": xs})
	case "export":
		if fs.NArg() != 0 {
			return errors.New("tasks export takes flags only")
		}
		// An unset --limit leaves the route's own default in force rather than
		// silently exporting fewer rows. An explicitly set --limit outside the
		// route's range is rejected here so an invalid export never leaves the
		// process.
		exportLimit := 0
		limitSet := false
		fs.Visit(func(item *flag.Flag) {
			if item.Name == "limit" {
				limitSet = true
				exportLimit = *limit
			}
		})
		if limitSet && (exportLimit < 1 || exportLimit > store.ExportLimitMax) {
			return fmt.Errorf("invalid_export_query: limit must be between 1 and %d", store.ExportLimitMax)
		}
		var projectFilter *string
		if projectSet {
			projectFilter = project
		}
		doc, err := c.ExportTasks(ctx, *lane, *state, *parentLane, projectFilter, exportLimit)
		if err != nil {
			return err
		}
		_, err = out.Write(doc)
		return err
	case "claim":
		id, err := parseID()
		if err != nil {
			return err
		}
		if noJobSet && *jobID != "" {
			return errors.New("--job-id and --no-job are exclusive")
		}
		x, err := c.ClaimTask(ctx, id, *by, *jobID, noJobReason)
		if err != nil {
			return err
		}
		return printJSON(out, x)
	case "reopen":
		id, err := parseID()
		if err != nil {
			return err
		}
		if strings.TrimSpace(*reason) == "" {
			return errors.New("tasks reopen requires --reason")
		}
		x, err := c.ReopenTask(ctx, id, *reason)
		if err != nil {
			return err
		}
		return printJSON(out, x)
	case "transition":
		id, err := parseID()
		if err != nil {
			return err
		}
		if noJobSet && *jobID != "" {
			return errors.New("--job-id and --no-job are exclusive")
		}
		usingOptions := len(optionValues) > 0 || *recommended != "" || *noFreeAnswer
		if usingOptions && *to != "needs_decision" {
			return errors.New("decision option flags require --to needs_decision")
		}
		if *to == "needs_decision" {
			if strings.TrimSpace(*question) == "" {
				return errors.New("tasks transition --to needs_decision requires --question")
			}
			if *note == "" {
				*note = *question
			}
		}
		refs, hasRefs := taskRefs(*pr, *headSHA, *reportPath, *jobID, *grade, *tier)
		if usingOptions {
			options, err := parseTaskDecisionOptions(optionValues, *recommended, *noFreeAnswer)
			if err != nil {
				return err
			}
			refs.DecisionOptions = &options
			hasRefs = true
		}
		if !hasRefs {
			refs = nil
		}
		in := store.TransitionInput{To: *to, Closure: *closure, Evidence: *evidence, Note: *note, Refs: refs, NoJob: noJobReason, DuplicateOf: *duplicateOf, Set: *set}
		// Leaving triage may carry the values the gate needs; only flags the
		// caller set are sent.
		if prioritySet {
			in.Priority = priority
		}
		if kindSet {
			in.Kind = *kind
		}
		if projectSet {
			in.Project = project
		}
		x, err := c.TransitionTaskWith(ctx, id, in)
		if err != nil {
			return err
		}
		return printJSON(out, x)
	case "show":
		id, err := parseID()
		if err != nil {
			return err
		}
		x, found, err := c.GetTask(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("not_found")
		}
		orders, err := openTaskOrders(ctx, c, id)
		if err != nil {
			return err
		}
		return printJSON(out, taskShowOutput{Task: x, OpenOrders: orders})
	default:
		return errors.New("usage: tasks add|list|search|export|claim|transition|reopen|return-closed|rebind|relane|project|projects|owner|owners|set-area|areas|set-priority|close-rule|parent|relate|unrelate|order|order-request|order-ack|order-withdraw|doc-ref|decision-request|decision-resolve|show|comment|comments|disposition|intake|triage")
	}
}

func parseTaskDecisionOptions(values []string, recommended string, noFreeAnswer bool) (store.DecisionOptions, error) {
	if len(values) == 0 {
		if recommended != "" {
			return store.DecisionOptions{}, errors.New("--recommended requires at least one --option")
		}
		if noFreeAnswer {
			return store.DecisionOptions{}, errors.New("--no-free-answer requires at least one --option")
		}
		return store.DecisionOptions{}, errors.New("decision options are required")
	}
	if len(values) > 6 {
		return store.DecisionOptions{}, errors.New("at most six --option values are allowed")
	}
	options := store.DecisionOptions{AllowFree: !noFreeAnswer}
	seen := map[string]bool{}
	for _, value := range values {
		key, label, found := strings.Cut(value, "|")
		key, label = strings.TrimSpace(key), strings.TrimSpace(label)
		if !found || strings.Contains(label, "|") || seen[key] {
			return store.DecisionOptions{}, errors.New("--option must be a unique A|label value")
		}
		seen[key] = true
		options.Options = append(options.Options, store.DecisionOption{Key: key, Label: label})
	}
	if recommended != "" {
		if len(recommended) != 1 || recommended[0] < 'A' || recommended[0] > 'F' || !seen[recommended] {
			return store.DecisionOptions{}, errors.New("--recommended must name a supplied option key")
		}
		for index := range options.Options {
			options.Options[index].Recommended = options.Options[index].Key == recommended
		}
	}
	// The detailed validator names the failing rule, e.g. a label over the
	// byte limit (bytes, not characters).
	if err := store.CheckDecisionOptionsDetailed(options); err != nil {
		return store.DecisionOptions{}, err
	}
	return options, nil
}

func normalizeDecisionArgs(args []string) ([]string, error) {
	valueFlags := map[string]bool{"--url": true, "--token": true, "--by": true, "--answer": true, "--note": true, "--no-job": true}
	flags, positional := []string{}, []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			flags = append(flags, arg)
			if valueFlags[arg] {
				i++
				if i >= len(args) {
					return nil, fmt.Errorf("%s requires a value", arg)
				}
				flags = append(flags, args[i])
			}
		} else {
			positional = append(positional, arg)
		}
	}
	return append(flags, positional...), nil
}

func decisionsCmd(args []string, out io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "ask":
			return decisionAskCmd(args[1:], out)
		case "list":
			return decisionListCmd(args[1:], out)
		case "snooze":
			return decisionSnoozeCmd(args[1:], out)
		case "backfill":
			return decisionBackfillCmd(args[1:], out)
		case "hygiene":
			return decisionHygieneCmd(args[1:], out)
		case "record":
			return decisionRecordCmd(args[1:], out)
		}
	}
	if len(args) == 0 || args[0] != "resolve" {
		return errors.New("usage: decisions resolve <task|escalation|lane> <id> --by <lane> --answer <answer> [--note <note>] [--no-inject]\n       " + decisionResolveRequestUsage + "\n       " + decisionAskUsage + "\n       " + decisionListUsage + "\n       " + decisionSnoozeUsage + "\n       " + decisionBackfillUsage + "\n       " + decisionHygieneUsage + "\n       " + decisionRecordUsage)
	}
	if len(args) > 1 && args[1] == "request" {
		return decisionResolveRequestCmd(args[2:], out)
	}
	fs := flag.NewFlagSet("decisions resolve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := remoteClient(fs)
	by := fs.String("by", "", "answering lane")
	answer := fs.String("answer", "", "decision answer")
	note := fs.String("note", "", "optional decision note")
	noInject := fs.Bool("no-inject", false, "mark the event delivered without injection")
	noJob := fs.String("no-job", "", "recorded reason for the resolved task (kept for old servers; the answer enters no started state)")
	parseArgs, err := normalizeDecisionArgs(args[1:])
	if err != nil {
		return err
	}
	if err := fs.Parse(parseArgs); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("decisions resolve requires a type and id")
	}
	id, err := strconv.ParseInt(fs.Arg(1), 10, 64)
	if err != nil || id < 1 {
		return errors.New("decision id must be positive")
	}
	if err := mustClient(c); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	event, err := c.ResolveDecision(ctx, fs.Arg(0), id, *by, *answer, *note, *noInject, strings.TrimSpace(*noJob))
	if err != nil {
		return err
	}
	return printJSON(out, event)
}

type exitCodeError struct {
	code int
	err  error
}

func (e exitCodeError) Error() string { return e.err.Error() }

// searchArgs permits the query before or after flags. The standard flag package
// stops parsing at a positional argument, so normalize its known value flags.
func searchArgs(args []string) ([]string, []string, error) {
	valueFlags := map[string]bool{"--url": true, "--token": true, "--session": true, "--limit": true, "--kind": true, "--scope": true}
	flags, positional := []string{}, []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			flags = append(flags, arg)
			if valueFlags[arg] {
				i++
				if i >= len(args) {
					return nil, nil, fmt.Errorf("%s requires a value", arg)
				}
				flags = append(flags, args[i])
			}
		} else {
			positional = append(positional, arg)
		}
	}
	return flags, positional, nil
}

func docCmd(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: doc put|get|list|import|prune|policy-index")
	}
	fs := flag.NewFlagSet("doc "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := remoteClient(fs)
	key := fs.String("key", "", "key")
	docID := fs.String("id", "", "document id")
	kind := fs.String("kind", "", "kind")
	session := fs.String("session", "", "session")
	job := fs.String("job", "", "job")
	task := fs.Int64("task", 0, "task id the document belongs to (put) or to filter by (list)")
	originClass := fs.String("origin-class", "", "how the document came to be: authored, job or import (put)")
	file := fs.String("file", "", "file")
	prefix := fs.String("prefix", "", "prefix")
	dir := fs.String("dir", "", "directory")
	glob := fs.String("glob", "**/*.md", "glob")
	apply := fs.Bool("apply", false, "apply changes")
	olderThan := fs.String("older-than", "", "prune: delete documents not updated for this many days, like 30d")
	limit := fs.Int("limit", 1000, "prune: most documents one run deletes")
	retention := fs.Bool("retention", false, "prune: delete retention-eligible review/mwr-* and screens/* (30d after merge/end); the dry run also classifies review/mwr-, briefs/mwr- and screens/mwr- by the review job's merged change (merge_link; reports/mwr- is kept), a leg apply uses only when switched on")
	dryRun := fs.Bool("dry-run", false, "prune: dry run (default without --apply)")
	afterID := fs.Int64("after-id", 0, "list: page by id, documents with id greater than this (0 starts)")
	if e := fs.Parse(args[1:]); e != nil {
		return e
	}
	taskSet, afterSet := false, false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "task":
			taskSet = true
		case "after-id":
			afterSet = true
		}
	})
	if taskSet && *task < 1 {
		return errors.New("--task must be a positive task id")
	}
	if (taskSet && args[0] != "put" && args[0] != "list") || (*originClass != "" && args[0] != "put") {
		return errors.New("--task applies to doc put and doc list, --origin-class to doc put")
	}
	if afterSet && (args[0] != "list" || *afterID < 0) {
		return errors.New("--after-id applies to doc list and must be >= 0")
	}
	ctx := context.Background()
	if e := mustClient(c); e != nil {
		return e
	}
	switch args[0] {
	case "put":
		if *kind == "" {
			*kind = "note"
		}
		b, e := os.ReadFile(*file)
		if e != nil {
			return e
		}
		doc := store.Document{Key: *key, Kind: *kind, Session: *session, Job: *job, Body: string(b), OriginClass: *originClass}
		if taskSet {
			doc.TaskID = task
		}
		v, changed, e := c.PutDocument(ctx, "", doc)
		if e != nil {
			return e
		}
		return printJSON(out, map[string]any{"document": v, "changed": changed})
	case "get":
		idSet := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "id" {
				idSet = true
			}
		})
		if idSet {
			if fs.NArg() != 0 {
				return errors.New("doc get --id cannot be combined with a key")
			}
			id, e := parseDocumentID(*docID)
			if e != nil {
				return e
			}
			v, ok, e := c.GetDocumentByID(ctx, id)
			if e != nil {
				return e
			}
			if !ok {
				return errors.New("not_found")
			}
			return printJSON(out, v)
		}
		if fs.NArg() != 1 {
			return errors.New("doc get requires key")
		}
		v, ok, e := c.GetDocument(ctx, fs.Arg(0))
		if e != nil {
			return e
		}
		if !ok {
			return errors.New("not_found")
		}
		return printJSON(out, v)
	case "list":
		var after *int64
		if afterSet {
			after = afterID
		}
		docs, next, e := c.ListDocuments(ctx, *prefix, *kind, *session, *task, after, 100)
		if e != nil {
			return e
		}
		if after == nil {
			return printJSON(out, docs)
		}
		return printJSON(out, map[string]any{"documents": docs, "next_after_id": next})
	case "policy-index":
		return docPolicyIndex(ctx, c, *apply, out)
	case "prune":
		if *retention {
			if *prefix != "" || *olderThan != "" {
				return errors.New("doc prune --retention takes no --prefix or --older-than (always 30d after merge/end)")
			}
			if *dryRun && *apply {
				return errors.New("doc prune --retention takes either --dry-run or --apply, not both")
			}
			if *limit < 1 || *limit > 100000 {
				return errors.New("doc prune --retention --limit must be 1 to 100000")
			}
			v, e := c.PruneRetention(ctx, *limit, *apply && !*dryRun)
			if e != nil {
				return e
			}
			return printJSON(out, v)
		}
		if *dryRun {
			return errors.New("doc prune --dry-run needs --retention")
		}
		days, e := parseDocOlderThan(*olderThan)
		if e != nil {
			return e
		}
		v, e := c.PruneDocuments(ctx, *prefix, days, *limit, *apply)
		if e != nil {
			return e
		}
		return printJSON(out, v)
	case "import":
		return importDocs(ctx, c, *dir, *glob, *apply, out)
	default:
		return errors.New("usage: doc put|get|list|import|prune")
	}
}

var docIDArg = regexp.MustCompile(`^#?([0-9]+)$`)

// parseDocumentID accepts a bare number or "#<n>" and rejects anything else —
// a mistyped key must fail loudly rather than be looked up as an id.
func parseDocumentID(arg string) (int64, error) {
	m := docIDArg.FindStringSubmatch(strings.TrimSpace(arg))
	if m == nil {
		return 0, errors.New("invalid document id")
	}
	id, e := strconv.ParseInt(m[1], 10, 64)
	if e != nil || id < 1 {
		return 0, errors.New("invalid document id")
	}
	return id, nil
}

func importDocs(ctx context.Context, c *remote.Client, dir, glob string, apply bool, out io.Writer) error {
	if dir == "" {
		return errors.New("doc import requires --dir")
	}
	n, rejected := 0, []map[string]string{}
	e := filepath.WalkDir(dir, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		key, _ := filepath.Rel(dir, path)
		key = filepath.ToSlash(key)
		if glob != "**/*.md" {
			ok, _ := filepath.Match(glob, key)
			if !ok {
				return nil
			}
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		kind, job := importKind(key)
		if !apply {
			n++
			return nil
		}
		_, _, e = c.PutDocument(ctx, "", store.Document{Key: key, Kind: kind, Job: job, Body: string(b)})
		if e != nil {
			if p, ok := remote.SecretPattern(e); ok {
				rejected = append(rejected, map[string]string{"key": key, "pattern": p})
				return nil
			}
			return e
		}
		n++
		return nil
	})
	if e != nil {
		return e
	}
	return printJSON(out, map[string]any{"dry_run": !apply, "matched": n, "rejected": rejected})
}
func importKind(key string) (string, string) {
	p := strings.Split(key, "/")
	job := ""
	if len(p) >= 3 && p[0] == "jobs" {
		job = p[1]
	}
	base := filepath.Base(key)
	if base == "brief.md" {
		return "brief", job
	}
	if base == "report.md" {
		return "report", job
	}
	if strings.HasPrefix(base, "answer-") {
		return "answer", job
	}
	return "note", job
}

func attachCmd(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: attach put|get|list|usage|migrate|archive|restore|drive-links")
	}
	if args[0] == "migrate" {
		return attachMigrateCmd(args[1:], out)
	}
	if args[0] == "archive" {
		return attachArchiveCmd(args[1:], out)
	}
	if args[0] == "restore" {
		return attachRestoreCmd(args[1:], out)
	}
	if args[0] == "drive-links" {
		return attachDriveLinksCmd(args[1:], out, attachmentarchive.SystemAttributes{})
	}
	fs := flag.NewFlagSet("attach "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := remoteClient(fs)
	doc := fs.String("doc", "", "document key")
	memory := fs.String("memory", "", "memory agent/name")
	task := fs.String("task", "", "hk task id")
	name := fs.String("name", "", "original filename")
	output := fs.String("o", "", "output path")
	// Permit the documented `attach get SHA -o file` form as well as flags first.
	valueFlags := map[string]bool{"--url": true, "--token": true, "--doc": true, "--memory": true, "--task": true, "--name": true, "-o": true}
	flags, positional := []string{}, []string{}
	for i := 1; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if valueFlags[a] {
				i++
				if i >= len(args) {
					return fmt.Errorf("%s requires a value", a)
				}
				flags = append(flags, args[i])
			}
		} else {
			positional = append(positional, a)
		}
	}
	if e := fs.Parse(append(flags, positional...)); e != nil {
		return e
	}
	if e := mustClient(c); e != nil {
		return e
	}
	ctx := context.Background()
	ref := ""
	n := 0
	if *doc != "" {
		ref = "document:" + *doc
		n++
	}
	if *memory != "" {
		ref = "memory:" + *memory
		n++
	}
	if *task != "" {
		ref = "task:" + *task
		n++
	}
	if n > 1 {
		return errors.New("only one attachment reference may be specified")
	}
	switch args[0] {
	case "put":
		if fs.NArg() != 1 {
			return errors.New("attach put requires a file")
		}
		p := fs.Arg(0)
		b, e := os.ReadFile(p)
		if e != nil {
			return e
		}
		if *name == "" {
			*name = filepath.Base(p)
		}
		contentType := attachmentMIME(*name)
		if contentType == "" {
			contentType = http.DetectContentType(b)
		}
		x, created, e := c.PutAttachment(ctx, "", *name, contentType, ref, b)
		if e != nil {
			return e
		}
		return printJSON(out, map[string]any{"sha256": x.SHA256, "size_bytes": x.SizeBytes, "url": "/v1/attachments/" + x.SHA256, "created": created})
	case "get":
		if fs.NArg() != 1 {
			return errors.New("attach get requires sha")
		}
		x, r, e := c.GetAttachment(ctx, fs.Arg(0))
		if e != nil {
			return e
		}
		defer r.Close()
		if *output == "" {
			_, e = io.Copy(out, r)
			return e
		}
		f, e := os.OpenFile(*output, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if e != nil {
			return e
		}
		defer f.Close()
		_, e = io.Copy(f, r)
		if e == nil {
			return printJSON(out, map[string]any{"sha256": x.SHA256, "output": *output})
		}
		return e
	case "list":
		xs, e := c.ListAttachments(ctx, ref, 100)
		if e != nil {
			return e
		}
		return printJSON(out, map[string]any{"attachments": xs})
	case "usage":
		u, e := c.AttachmentUsage(ctx)
		if e != nil {
			return e
		}
		return printJSON(out, u)
	default:
		return errors.New("usage: attach put|get|list|usage|migrate|archive|restore|drive-links")
	}
}

// attachMigrateCmd copies attachment objects between object-store prefixes.
// Rows whose hot copy was archived (hot_deleted_at set) are skipped and counted
// in skipped_hot_deleted: the hot-bytes fuse counts only hot rows, so migrating
// one would put a copy outside the fuse.
func attachMigrateCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("attach migrate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	from := fs.String("from", "", "source environment prefix")
	to := fs.String("to", "", "target environment prefix")
	apply := fs.Bool("apply", false, "copy and verify objects, then record target locations")
	if e := fs.Parse(args); e != nil {
		return e
	}
	if fs.NArg() != 0 || *from == "" || *to == "" {
		return errors.New("usage: attach migrate --from <env prefix> --to <env prefix> [--apply]")
	}
	sourceConfig, sourceOn, e := attachments.ConfigFromPrefix(*from)
	if e != nil {
		return e
	}
	targetConfig, targetOn, e := attachments.ConfigFromPrefix(*to)
	if e != nil {
		return e
	}
	if !sourceOn || !targetOn {
		return errors.New("source and target object-store environment prefixes must each define endpoint, bucket, access key id, and secret access key")
	}
	source, e := attachments.NewS3(sourceConfig)
	if e != nil {
		return e
	}
	target, e := attachments.NewS3(targetConfig)
	if e != nil {
		return e
	}
	dbURL := os.Getenv("HANDOFFKEEP_DB_URL")
	if dbURL == "" {
		return errors.New("HANDOFFKEEP_DB_URL is required")
	}
	open := store.OpenWithoutMigration
	if *apply {
		open = store.Open
	}
	st, e := open(context.Background(), dbURL)
	if e != nil {
		return e
	}
	defer st.Close()
	result, e := attachments.Migrate(context.Background(), st, source, target, attachments.ObjectLocation(targetConfig), *apply)
	if e != nil {
		return e
	}
	return printJSON(out, map[string]any{"dry_run": !*apply, "objects": result.Objects, "bytes": result.Bytes, "skipped_hot_deleted": result.SkippedHotDeleted})
}

func attachmentMIME(name string) string {
	return map[string]string{".json": "application/json", ".md": "text/markdown", ".csv": "text/csv", ".ndjson": "application/x-ndjson", ".log": "text/x-log", ".txt": "text/plain", ".html": "text/html", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".pdf": "application/pdf", ".mp4": "video/mp4", ".webm": "video/webm", ".wav": "audio/wav", ".mp3": "audio/mpeg"}[strings.ToLower(filepath.Ext(name))]
}

func validListen(addr string, tailnet bool) error {
	host, _, e := net.SplitHostPort(addr)
	if e != nil {
		return e
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return errors.New("listen address must be an IP address")
	}
	if tailnet {
		if ip.To4() == nil || ip.To4()[0] != 100 || ip.To4()[1] < 64 || ip.To4()[1] > 127 {
			return errors.New("--listen-tailnet accepts only 100.64.0.0/10")
		}
		return nil
	}
	if !ip.IsLoopback() {
		return errors.New("--listen accepts loopback only")
	}
	return nil
}

const (
	httpDrainBudget  = 10 * time.Second
	workerStopBudget = 5 * time.Second

	metricsListenEnv         = "HANDOFFKEEP_METRICS_LISTEN"
	metricsPortOffset        = 1000
	metricsReadHeaderTimeout = 5 * time.Second
)

// metricsListenAddress resolves the separate metrics listener address from
// HANDOFFKEEP_METRICS_LISTEN: "off" disables it, another value must be a
// loopback host:port (validListen's rule), and unset derives from --listen's
// host with its port + 1000. A --listen port of 0 or a derived port above
// 65535 leaves no listener.
func metricsListenAddress(listen, configured string) (string, bool, error) {
	configured = strings.TrimSpace(configured)
	if configured == "off" {
		return "", false, nil
	}
	if configured != "" {
		if err := validListen(configured, false); err != nil {
			return "", false, fmt.Errorf("HANDOFFKEEP_METRICS_LISTEN must be off or a loopback host:port: %w", err)
		}
		return configured, true, nil
	}
	host, portText, err := net.SplitHostPort(listen)
	if err != nil {
		return "", false, err
	}
	port, err := net.LookupPort("tcp", portText)
	if err != nil {
		return "", false, fmt.Errorf("cannot derive metrics listen port from --listen %q: %w", listen, err)
	}
	derived := port + metricsPortOffset
	if port == 0 || derived > 65535 {
		return "", false, nil
	}
	return net.JoinHostPort(host, strconv.Itoa(derived)), true, nil
}

// newMetricsBinding opens the separate metrics listener. A bind failure logs
// the one metrics line and returns nil: a metrics problem never stops the main
// server.
func newMetricsBinding(addr string, handler http.Handler) *serverBinding {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("metrics.listen_failed addr=%q err=%q", addr, err)
		return nil
	}
	return &serverBinding{
		server: &http.Server{
			Addr:              addr,
			Handler:           handler,
			ReadHeaderTimeout: metricsReadHeaderTimeout,
		},
		listener: listener,
	}
}

// metricsHandler answers only GET /metrics without a bearer token; every
// other method or path is 404.
func metricsHandler(server api.Server) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		server.WriteMetrics(w, r)
	})
}

type serverBinding struct {
	server   *http.Server
	listener net.Listener
}

type backgroundWorker interface {
	Run(context.Context)
}

type storeCloser interface {
	Close()
}

// chatRetentionWorker is the always-on retention job for operator chat. Every
// run deletes at most store.ChatPruneMaxDelete expired terminal-state rows
// per table so a single execution can never empty a table; non-terminal rows
// are never deleted regardless of age.
type placementRetentionWorker struct{ store *store.Store }

func (w placementRetentionWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		deleted, err := w.store.PrunePlacements(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("placement.prune_failed err=%q", err)
		} else if deleted > 0 {
			log.Printf("placement.pruned rows=%d", deleted)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type chatRetentionWorker struct {
	store    *store.Store
	interval time.Duration
}

const chatRetentionInterval = 24 * time.Hour

func (w chatRetentionWorker) Run(ctx context.Context) {
	if w.store == nil {
		return
	}
	interval := w.interval
	if interval <= 0 {
		interval = chatRetentionInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		deleted, err := w.store.PruneChat(ctx, store.ChatPruneMaxDelete)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("chat retention prune error: %v", err)
		} else if deleted > 0 {
			log.Printf("chat retention pruned %d rows", deleted)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// docRetentionWorker is the daily retention job for review/mwr-* and
// screens/* (hk 5057), plus review/mwr-*, briefs/mwr-* and screens/mwr-* by
// the merge link when store.DocRetentionMergeLinkApply is on (hk 6280;
// reports/mwr-* is kept). Every run deletes at most docRetentionWorkerLimit
// retention-eligible documents in DocRetentionBatch-sized transactions; a dry
// run is `handoffkeep doc prune --retention` without --apply.
type docRetentionWorker struct {
	store    *store.Store
	interval time.Duration
	limit    int
}

const (
	docRetentionInterval    = 24 * time.Hour
	docRetentionWorkerLimit = 5000
)

func (w docRetentionWorker) Run(ctx context.Context) {
	if w.store == nil {
		return
	}
	interval := w.interval
	if interval <= 0 {
		interval = docRetentionInterval
	}
	limit := w.limit
	if limit <= 0 {
		limit = docRetentionWorkerLimit
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		cutoff := time.Now().UTC().Add(-time.Duration(store.DocRetentionDays) * 24 * time.Hour)
		res, err := w.store.PruneRetention(ctx, cutoff, limit, true, "retention")
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("doc retention prune error: %v", err)
		} else if res.Deleted > 0 {
			log.Printf("doc retention pruned deleted=%d review=%d screens=%d merge_link=%d merge_link_apply=%t bytes=%d matched=%d skipped_bound=%d kept_active=%d", res.Deleted, res.ReviewDeleted, res.ScreensDeleted, res.MergeLinkDeleted, res.MergeLinkApply, res.Bytes, res.Matched, res.SkippedBound, res.KeptActive)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type serveOptions struct {
	bindings         []serverBinding
	metricsBindings  []serverBinding
	workers          []backgroundWorker
	store            storeCloser
	httpDrainBudget  time.Duration
	workerStopBudget time.Duration
}

// runServer owns the serving lifecycle. HTTP listeners stop accepting new
// connections first, active requests receive their drain budget, background
// workers are canceled only after that drain, and the store closes last.
func runServer(ctx context.Context, opts serveOptions) error {
	if len(opts.bindings) == 0 {
		return errors.New("at least one server binding is required")
	}
	if opts.httpDrainBudget <= 0 {
		opts.httpDrainBudget = httpDrainBudget
	}
	if opts.workerStopBudget <= 0 {
		opts.workerStopBudget = workerStopBudget
	}

	signalCtx, stopSignals := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	workerCtx, cancelWorkers := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelWorkers()

	var workerWG sync.WaitGroup
	for _, worker := range opts.workers {
		if worker == nil {
			continue
		}
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			worker.Run(workerCtx)
		}()
	}

	serveErrs := make(chan error, len(opts.bindings))
	for _, binding := range opts.bindings {
		if binding.server == nil || binding.listener == nil {
			cancelWorkers()
			return errors.New("server and listener are required")
		}
		go func(binding serverBinding) {
			err := binding.server.Serve(binding.listener)
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			serveErrs <- err
		}(binding)
	}

	metricsBindings := make([]serverBinding, 0, len(opts.metricsBindings))
	for _, binding := range opts.metricsBindings {
		if binding.server != nil && binding.listener != nil {
			metricsBindings = append(metricsBindings, binding)
		}
	}
	var metricsWG sync.WaitGroup
	for _, binding := range metricsBindings {
		metricsWG.Add(1)
		go func(binding serverBinding) {
			defer metricsWG.Done()
			err := binding.server.Serve(binding.listener)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("metrics.listen_failed addr=%q err=%q", binding.server.Addr, err)
			}
		}(binding)
	}

	var triggerErr error
	select {
	case <-signalCtx.Done():
	case triggerErr = <-serveErrs:
	}

	drainCtx, cancelDrain := context.WithTimeout(context.Background(), opts.httpDrainBudget)
	var drainWG sync.WaitGroup
	drainErrs := make(chan error, len(opts.bindings))
	for _, binding := range opts.bindings {
		drainWG.Add(1)
		go func(server *http.Server) {
			defer drainWG.Done()
			if err := server.Shutdown(drainCtx); err != nil {
				drainErrs <- err
			}
		}(binding.server)
	}
	metricsDrainErrs := make(chan error, len(metricsBindings))
	for _, binding := range metricsBindings {
		drainWG.Add(1)
		go func(server *http.Server) {
			defer drainWG.Done()
			if err := server.Shutdown(drainCtx); err != nil {
				metricsDrainErrs <- err
			}
		}(binding.server)
	}
	drainWG.Wait()
	cancelDrain()
	close(drainErrs)
	close(metricsDrainErrs)
	var lifecycleErr error
	for err := range drainErrs {
		lifecycleErr = errors.Join(lifecycleErr, err)
	}
	metricsDrainFailed := false
	for range metricsDrainErrs {
		metricsDrainFailed = true
	}
	if metricsDrainFailed {
		for _, binding := range metricsBindings {
			_ = binding.server.Close()
		}
	}
	metricsWG.Wait()
	if lifecycleErr != nil {
		// Shutdown already closed listeners. Close also cancels request contexts
		// so a handler honoring its context cannot outlive the bounded drain.
		for _, binding := range opts.bindings {
			_ = binding.server.Close()
		}
		for _, binding := range metricsBindings {
			_ = binding.server.Close()
		}
	}

	cancelWorkers()
	workersDone := make(chan struct{})
	go func() {
		workerWG.Wait()
		close(workersDone)
	}()
	workerCtxTimeout, cancelWorkerWait := context.WithTimeout(context.Background(), opts.workerStopBudget)
	select {
	case <-workersDone:
	case <-workerCtxTimeout.Done():
		lifecycleErr = errors.Join(lifecycleErr, errors.New("background workers did not stop within budget"))
	}
	cancelWorkerWait()

	if opts.store != nil {
		opts.store.Close()
	}
	return errors.Join(triggerErr, lifecycleErr)
}

func serve(args []string, errout io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(errout)
	listen := fs.String("listen", "127.0.0.1:8800", "loopback address")
	tail := fs.String("listen-tailnet", "", "optional tailnet address")
	stalledHours := fs.Int("started-stalled-hours", store.DefaultStartedStalledHours, "flag a started task stalled after this many hours without activity")
	iceboxDays := fs.Int("backlog-icebox-days", 0, "park backlog tasks idle this many days in icebox; 0 keeps the sweep off")
	if e := fs.Parse(args); e != nil {
		return e
	}
	if e := validAutomationFlags(*stalledHours, *iceboxDays); e != nil {
		return e
	}
	if e := validListen(*listen, false); e != nil {
		return e
	}
	if *tail != "" {
		if e := validListen(*tail, true); e != nil {
			return e
		}
	}
	metricsAddress, metricsEnabled, e := metricsListenAddress(*listen, os.Getenv(metricsListenEnv))
	if e != nil {
		return e
	}
	fileLinkOrigin, e := filelink.ParseOrigin(os.Getenv("HANDOFFKEEP_FILE_LINK_ORIGIN"))
	if e != nil {
		return e
	}
	var fileLinks *filelink.Links
	if fileLinkOrigin != "" {
		fileLinks = filelink.New(fileLinkOrigin, nil)
	}
	dbURL, auth := os.Getenv("HANDOFFKEEP_DB_URL"), os.Getenv("HANDOFFKEEP_AUTH_FILE")
	if dbURL == "" || auth == "" {
		return errors.New("HANDOFFKEEP_DB_URL and HANDOFFKEEP_AUTH_FILE are required")
	}
	retention, err := syncRetentionFromEnv()
	if err != nil {
		return err
	}
	ctx := context.Background()
	monitor, err := telemetry.FromEnv(buildVersion().Rev)
	if err != nil {
		return err
	}
	defer monitor.Close()
	st, e := store.OpenServing(ctx, dbURL)
	if e != nil {
		return e
	}
	closeStore := true
	defer func() {
		if closeStore {
			st.Close()
		}
	}()
	if e := st.SetStartedStalledHours(*stalledHours); e != nil {
		return e
	}
	tokens, quotaAccounts, e := api.LoadTokens(auth)
	if e != nil {
		return e
	}
	hostGrants, e := api.LoadHostGrants(auth, tokens)
	if e != nil {
		return e
	}
	jobOwners, e := api.LoadJobOwnerGrants(auth, tokens)
	if e != nil {
		return e
	}
	am, e := attachments.NewFromEnv(st)
	if e != nil {
		return e
	}
	yt, e := serveYouTrackFromEnv(st)
	if e != nil {
		return e
	}
	svc := api.Service{Store: st, Attachments: am, FileLinks: fileLinks, YouTrack: yt.search, SearchBackend: yt.searchBackend}
	workers := []backgroundWorker{chatRetentionWorker{store: st}, placementRetentionWorker{store: st}, syncRetentionWorker{store: st, retention: retention}, docRetentionWorker{store: st}}
	workers = append(workers, ytOpsAlertWorker{store: st})
	workers = append(workers, mysqlPoolWorker{store: st})
	if *iceboxDays > 0 {
		workers = append(workers, backlogSweepWorker{store: st, days: *iceboxDays})
	}
	workers = append(workers, lastActivityRepairWorker{store: st})
	if yt.comments != nil {
		workers = append(workers, yt.comments)
	}
	if am != nil && am.Enabled {
		workers = append(workers, attachmentStagingSweepWorker{am: am})
	}
	forwarder, e := notificationForwarderFromEnv(st)
	if e != nil {
		return e
	}
	if forwarder != nil {
		workers = append(workers, singletonWorker{store: st, id: store.HubForwardWorkerLock, worker: forwarder})
	}
	notifier, e := decisionNotifierFromEnv(st)
	if n, ok := notifier.(api.DecisionNotifier); ok && e == nil {
		st.SetConsoleURL(n.ConsoleURL)
	}
	if e != nil {
		return e
	}
	workers = append(workers, notifier)
	threads, e := taskThreadPosterFromEnv(st)
	if e != nil {
		return e
	}
	if threads != nil {
		workers = append(workers, singletonWorker{store: st, id: store.TaskThreadWorkerLock, worker: threads})
	}
	playroomNotes, e := playroomNotesFromEnv(st)
	if e != nil {
		return e
	}
	if playroomNotes != nil {
		workers = append(workers, singletonWorker{store: st, id: store.PlayroomNotesWorkerLock, worker: playroomNotes})
	}
	workers = append(workers, singletonWorker{store: st, id: store.DriftWorkerLock, worker: &driftWorker{store: st}})
	workers = append(workers, singletonWorker{store: st, id: store.LaneCheckWorkerLock, worker: &laneCheckWorker{store: st}})
	workers = append(workers, singletonWorker{store: st, id: store.TableStatsWorkerLock, worker: &tableStatsWorker{store: st}})
	workers = append(workers, singletonWorker{store: st, id: store.TaskCloseWorkerLock, worker: &taskCloseWorker{store: st}})
	workers = append(workers, singletonWorker{store: st, id: store.CheckRunDueWorkerLock, worker: &checkRunDueWorker{store: st}})
	uiHandler, e := uiFromEnv(st, am)
	if e != nil {
		return e
	}
	mcpAccess, mcpAccessServices, e := mcpAccessFromEnv()
	if e != nil {
		return e
	}
	discordRead, e := discordReadConfigFromEnv()
	if e != nil {
		return e
	}
	server := api.Server{Service: svc, Tokens: tokens, QuotaAccounts: quotaAccounts, HostGrants: hostGrants, JobOwners: jobOwners, UI: uiHandler, ClientRevisions: api.NewClientRevisions()}
	if monitor != nil {
		server.RequestMetrics = monitor.RequestMetrics()
	}
	handler := serverHandler(server, monitor, mcpAccess, mcpAccessServices, discordRead)
	addresses := []string{*listen}
	if *tail != "" {
		addresses = append(addresses, *tail)
	}
	bindings := make([]serverBinding, 0, len(addresses))
	for _, address := range addresses {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			for _, binding := range bindings {
				_ = binding.listener.Close()
			}
			return err
		}
		bindings = append(bindings, serverBinding{
			server:   &http.Server{Addr: address, Handler: handler},
			listener: listener,
		})
	}
	var metricsBindings []serverBinding
	if metricsEnabled {
		if binding := newMetricsBinding(metricsAddress, metricsHandler(server)); binding != nil {
			metricsBindings = append(metricsBindings, *binding)
		}
	}
	closeStore = false
	return runServer(ctx, serveOptions{bindings: bindings, metricsBindings: metricsBindings, workers: workers, store: st})
}

func serverHandler(server api.Server, monitor *telemetry.Monitor, mcpAccess *cfaccess.Verifier, mcpAccessServices map[string]string, discord ...hkmcp.DiscordReadConfig) http.Handler {
	if monitor != nil {
		server.RequestMetrics = monitor.RequestMetrics()
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", hkmcp.HTTPHandler(server.Service, server.Tokens, mcpAccess, mcpAccessServices, discord...))
	if server.Service.FileLinks != nil {
		// A nil *Manager would otherwise become a non-nil Backend interface and
		// panic on its first row read; the handler answers its fixed 500 instead.
		var attachmentsBackend filelink.Backend
		if server.Service.Attachments != nil {
			attachmentsBackend = server.Service.Attachments
		}
		mux.Handle("/f/{token}", server.Service.FileLinks.Handler(attachmentsBackend))
	}
	mux.Handle("/", server.Handler())
	return monitor.Handler(mux)
}

// mcpAccessFromEnv configures the second credential on /mcp. Incomplete
// configuration leaves that credential off, the same rule uiFromEnv follows;
// the bearer token path is unchanged. Configuration values are never logged.
func mcpAccessFromEnv() (*cfaccess.Verifier, map[string]string, error) {
	team := strings.TrimSpace(os.Getenv("HANDOFFKEEP_MCP_CF_TEAM_DOMAIN"))
	aud := strings.TrimSpace(os.Getenv("HANDOFFKEEP_MCP_CF_AUD"))
	emails := strings.TrimSpace(os.Getenv("HANDOFFKEEP_MCP_ALLOWED_EMAILS"))
	if team == "" || aud == "" || emails == "" {
		log.Printf("mcp.access disabled reason=incomplete_config team_domain_set=%t aud_set=%t allowlist_set=%t", team != "", aud != "", emails != "")
		return nil, nil, nil
	}
	services := map[string]string{aud: store.MCPServiceDots}
	names := []string{store.MCPServiceDots}
	var extras []string
	for _, service := range store.MCPServices() {
		if service == store.MCPServiceDots {
			continue
		}
		extra := strings.TrimSpace(os.Getenv("HANDOFFKEEP_MCP_CF_AUD_" + strings.ToUpper(service)))
		if extra == "" {
			continue
		}
		if _, duplicate := services[extra]; duplicate {
			log.Printf("mcp.access_services disabled reason=duplicate_aud")
			clear(services)
			services[aud] = store.MCPServiceDots
			names = names[:1]
			extras = nil
			break
		}
		services[extra] = service
		names = append(names, service)
		extras = append(extras, extra)
	}
	access, err := cfaccess.New(cfaccess.Config{
		TeamDomain:    team,
		AUD:           aud,
		ExtraAUDs:     extras,
		AllowedEmails: strings.Split(emails, ","),
	})
	if err != nil {
		return nil, nil, err
	}
	log.Printf("mcp.access enabled services=%s", strings.Join(names, ","))
	return access, services, nil
}

// uiFromEnv intentionally treats incomplete Cloudflare Access configuration as
// disabled. The API remains available, but api.Server does not register /ui.
func uiFromEnv(st *store.Store, am *attachments.Manager) (http.Handler, error) {
	team := strings.TrimSpace(os.Getenv("HANDOFFKEEP_UI_CF_TEAM_DOMAIN"))
	aud := strings.TrimSpace(os.Getenv("HANDOFFKEEP_UI_CF_AUD"))
	emails := strings.TrimSpace(os.Getenv("HANDOFFKEEP_UI_ALLOWED_EMAILS"))
	if team == "" || aud == "" || emails == "" {
		return nil, nil
	}
	access, err := cfaccess.New(cfaccess.Config{
		TeamDomain:          team,
		AUD:                 aud,
		AllowedEmails:       strings.Split(emails, ","),
		AllowedServiceNames: strings.Split(strings.TrimSpace(os.Getenv("HANDOFFKEEP_UI_ALLOWED_SERVICE_NAMES")), ","),
	})
	if err != nil {
		return nil, err
	}
	taskIssues, err := uiTaskIssuesFromEnv()
	if err != nil {
		return nil, err
	}
	config := ui.Config{
		Store:       st,
		Attachments: am,
		Access:      access,
		HubURL:      strings.TrimSpace(os.Getenv("HANDOFFKEEP_HUB_URL")),
		HubToken:    strings.TrimSpace(os.Getenv("HANDOFFKEEP_HUB_TOKEN")),
	}
	if taskIssues != nil {
		config.TaskIssues = taskIssues
		config.TaskIssuesTenant = taskIssues.Tenant()
	}
	return ui.New(config)
}

// discordDecisionsFromEnv returns nil when the channel is not configured;
// decision notices then settle unsent.
func discordDecisionsFromEnv() *api.DiscordWebhook {
	raw := strings.TrimSpace(os.Getenv("HANDOFFKEEP_DISCORD_DECISIONS_WEBHOOK_URL"))
	if raw == "" {
		return nil
	}
	webhook, err := api.ParseDiscordWebhookURL(raw)
	if err != nil {
		log.Printf("decision_discord.disabled err=%q", err.Error())
		return nil
	}
	return &api.DiscordWebhook{URL: webhook}
}

// decisionNotifierFromEnv always runs the decision request messages: without
// the webhook, what falls due settles unsent. HANDOFFKEEP_CONSOLE_URL and
// HANDOFFKEEP_DISCORD_OPERATOR_USER_ID are optional, but an invalid value of
// either stops the server, so a typo cannot silently drop every link or
// mention.
func decisionNotifierFromEnv(st *store.Store) (backgroundWorker, error) {
	console := ""
	if raw := strings.TrimSpace(os.Getenv("HANDOFFKEEP_CONSOLE_URL")); raw != "" {
		parsed, err := api.ParseConsoleURL(raw)
		if err != nil {
			return nil, err
		}
		console = parsed
	}
	operator := ""
	if raw := strings.TrimSpace(os.Getenv("HANDOFFKEEP_DISCORD_OPERATOR_USER_ID")); raw != "" {
		parsed, err := api.ParseDiscordOperatorUserID(raw)
		if err != nil {
			return nil, err
		}
		operator = parsed
	}
	return api.DecisionNotifier{Store: st, Discord: discordDecisionsFromEnv(), ConsoleURL: console, OperatorUserID: operator}, nil
}

// taskThreadPosterFromEnv builds the Discord task-thread poster (hk 3990,
// hk 4040, docs/task-threads.md). It posts as the bot
// HANDOFFKEEP_DISCORD_BOT_TOKEN into the forum
// HANDOFFKEEP_DISCORD_TASKS_FORUM_ID: an unset forum id keeps posting off
// even when the shared bot token is configured for another Discord feature;
// a forum id without a token or an invalid forum id stops the server.
// HANDOFFKEEP_DISCORD_TASKS_PROJECTS is a comma list of task projects
// (default store.DefaultTaskThreadProjects); the console URL and operator
// user id are the decisions channel's. No message quotes a value; the token
// is a credential.
func taskThreadPosterFromEnv(st *store.Store) (*api.TaskThreadPoster, error) {
	token := strings.TrimSpace(os.Getenv("HANDOFFKEEP_DISCORD_BOT_TOKEN"))
	forum := strings.TrimSpace(os.Getenv("HANDOFFKEEP_DISCORD_TASKS_FORUM_ID"))
	if forum == "" {
		return nil, nil
	}
	if token == "" {
		return nil, errors.New("HANDOFFKEEP_DISCORD_BOT_TOKEN must be set when HANDOFFKEEP_DISCORD_TASKS_FORUM_ID is")
	}
	forum, err := api.ParseDiscordSnowflake("HANDOFFKEEP_DISCORD_TASKS_FORUM_ID", forum)
	if err != nil {
		return nil, err
	}
	projects, err := parseTaskThreadProjects(os.Getenv("HANDOFFKEEP_DISCORD_TASKS_PROJECTS"))
	if err != nil {
		return nil, err
	}
	p := &api.TaskThreadPoster{Discord: &api.DiscordBot{Token: token}, ForumID: forum, Projects: projects}
	if st != nil {
		p.Store = st
	}
	if raw := strings.TrimSpace(os.Getenv("HANDOFFKEEP_CONSOLE_URL")); raw != "" {
		if p.ConsoleURL, err = api.ParseConsoleURL(raw); err != nil {
			return nil, err
		}
	}
	if raw := strings.TrimSpace(os.Getenv("HANDOFFKEEP_DISCORD_OPERATOR_USER_ID")); raw != "" {
		if p.OperatorUserID, err = api.ParseDiscordOperatorUserID(raw); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func discordReadConfigFromEnv() (hkmcp.DiscordReadConfig, error) {
	raw := strings.TrimSpace(os.Getenv("HANDOFFKEEP_DISCORD_READ_CHANNELS"))
	var channels []string
	if raw != "" {
		for _, id := range strings.Split(raw, ",") {
			id = strings.TrimSpace(id)
			if _, err := api.ParseDiscordSnowflake("HANDOFFKEEP_DISCORD_READ_CHANNELS", id); err != nil {
				return hkmcp.DiscordReadConfig{}, err
			}
			channels = append(channels, id)
		}
	}
	return hkmcp.DiscordReadConfig{Token: strings.TrimSpace(os.Getenv("HANDOFFKEEP_DISCORD_BOT_TOKEN")), Channels: channels}, nil
}

// parseTaskThreadProjects reads the comma list of projects with threads;
// blank means store.DefaultTaskThreadProjects.
func parseTaskThreadProjects(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		raw = store.DefaultTaskThreadProjects
	}
	var out []string
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !store.ValidProjectName(name) {
			return nil, fmt.Errorf("HANDOFFKEEP_DISCORD_TASKS_PROJECTS: %q is not a project name", name)
		}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil, errors.New("HANDOFFKEEP_DISCORD_TASKS_PROJECTS lists no project")
	}
	return out, nil
}

// notificationForwarderFromEnv is opt-in, separately from the hub settings the
// console already uses. Turning it on never flushes the backlog: rows created
// before HANDOFFKEEP_NOTIFICATION_FORWARD_SINCE (RFC3339, required) are
// settled as skipped instead of posted, and a restart with the same value
// sends nothing twice (hk 4986). A missing, unparsable or future cutoff
// refuses to start rather than guess one: defaulting to "now" would skip
// notices queued while the forwarder was down, and a future instant would
// skip every notice created until then.
func notificationForwarderFromEnv(st *store.Store) (backgroundWorker, error) {
	if strings.TrimSpace(os.Getenv("HANDOFFKEEP_NOTIFICATION_FORWARD")) != "on" {
		return nil, nil
	}
	url := strings.TrimSpace(os.Getenv("HANDOFFKEEP_HUB_URL"))
	token := strings.TrimSpace(os.Getenv("HANDOFFKEEP_HUB_TOKEN"))
	if url == "" || token == "" {
		log.Printf("notification_forward.disabled reason=no_hub")
		return nil, nil
	}
	raw := strings.TrimSpace(os.Getenv("HANDOFFKEEP_NOTIFICATION_FORWARD_SINCE"))
	if raw == "" {
		return nil, errors.New("HANDOFFKEEP_NOTIFICATION_FORWARD_SINCE must name the RFC3339 instant forwarding starts when HANDOFFKEEP_NOTIFICATION_FORWARD=on")
	}
	cutoff, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, fmt.Errorf("HANDOFFKEEP_NOTIFICATION_FORWARD_SINCE: %w", err)
	}
	cutoff = cutoff.UTC()
	if cutoff.After(time.Now().UTC().Add(time.Minute)) {
		return nil, fmt.Errorf("HANDOFFKEEP_NOTIFICATION_FORWARD_SINCE %q is in the future: it must be the instant forwarding starts, because every notice created before it is settled as skipped", raw)
	}
	return &hubforward.Forwarder{Store: st, URL: url, Token: token, Cutoff: cutoff}, nil
}

func runMCP() error {
	c := configuredClient()
	if c.URL == "" || c.Token == "" {
		return errors.New("mcp requires HANDOFFKEEP_URL and HANDOFFKEEP_TOKEN")
	}
	if err := remote.CFAccessPairError(c.CFAccessClientID, c.CFAccessClientSecret); err != nil {
		return err
	}
	discordRead, err := discordReadConfigFromEnv()
	if err != nil {
		return err
	}
	return hkmcp.NewStdio(c, "stdio", discordRead).Run(context.Background(), &mcp.StdioTransport{})
}

// reportError writes the one stderr line for a failed command. A store the
// server cannot reach, a write whose outcome is unknown, and a rolled-back
// transaction each get a short line that names the request_id to look up in
// the server log; every other error prints as it always has.
func reportError(w io.Writer, err error) {
	fmt.Fprintln(w, "handoffkeep:", errorText(err))
}

// errorText is the operator's text for a failed command, without the
// "handoffkeep:" prefix. A store failure keeps the wording that says whether
// anything was stored.
func errorText(err error) string {
	switch remote.ErrorCode(err) {
	case remote.CodeStoreUnavailable:
		return fmt.Sprintf("hk database unavailable (request_id=%s)", remote.ErrorRequestID(err))
	case remote.CodeStoreOutcomeUnknown:
		return fmt.Sprintf("hk database connection lost during the write; check whether it was stored before retrying (request_id=%s)", remote.ErrorRequestID(err))
	case remote.CodeStoreRetryable:
		return fmt.Sprintf("hk database busy, nothing stored; retry (request_id=%s)", remote.ErrorRequestID(err))
	default:
		return err.Error()
	}
}
