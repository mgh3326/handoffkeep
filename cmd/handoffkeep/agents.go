package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/remote"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// The five outside agents (store.MCPServices) are reached through two command
// words that run this one code path. `agents` is the name. `dots` is the old
// word: it keeps working until hk 11632 removes it, so callers can move first.
// The word only changes the usage text, the request's agent flag and the
// stderr notice `dots` writes.
const (
	agentsWord = "agents"
	dotsWord   = "dots"
)

const dotsNotice = "handoffkeep dots is replaced by handoffkeep agents (request takes --agent)"

const dotsUsage = "usage: dots request --title TITLE --body BODY [--type CREATE_MOCKUP|CREATE_ASSET|REVIEW_IMPLEMENTATION] [--target-service <s>] [--requester-lane L] [--project P] [--idempotency-key KEY] [--option 'A|label' ...] [--option-attachment 'A|sha256[|caption]' ...] [--doc KEY ...]\n       dots results [--task N] [--issue ID]\n       dots reads [--since RFC3339] [--limit N]\n       dots adopt <id> --state accepted|partially_used|rejected|superseded [--ref R] [--superseded-by ID] [--canva-url U --canva-page P --canva-version V] [--note TEXT]\n       dots answer <task> --text <answer> [--requester-lane L] [--question-id N]\n       dots cancel <task> --reason REASON [--requester-lane L]\n\nNote: dots answer answers an open decision request, or a plain dots QUESTION with the request's requester lane (--requester-lane defaults to PANEWIRE_LANE); a question is answered once. With several questions open, --question-id names the reply (its id in dots_inbox).\nNote: A requester-lane comment alone does NOT resolve an open dots question (explicit beats implicit); use dots answer.\nNote: A requester-lane comment alone does NOT cancel a request; use dots cancel, which only the request's requester lane may run.\nNote: --option declares that the request ends in the operator's choice; its RESULT opens the decision."

const agentsUsage = "usage: agents request --agent <dots|duet|muse|pickle|gemini> --work draw|try|research|opinion --title TITLE --body BODY --needs none|operator|mac [--attachment SHA256 ...] [--screen-commit SHA --screen-date YYYY-MM-DD] [--keep TEXT] [--may-change TEXT] [--address https://...] [--type CREATE_MOCKUP|CREATE_ASSET|REVIEW_IMPLEMENTATION] [--requester-lane L] [--project P] [--idempotency-key KEY] [--option 'A|label' ...] [--option-attachment 'A|sha256[|caption]' ...] [--doc KEY ...]\n       agents results [--task N] [--issue ID]\n       agents reads [--since RFC3339] [--limit N]\n       agents adopt <id> --state accepted|partially_used|rejected|superseded [--ref R] [--superseded-by ID] [--canva-url U --canva-page P --canva-version V] [--note TEXT]\n       agents answer <task> --text <answer> [--requester-lane L] [--question-id N]\n       agents cancel <task> --reason REASON [--requester-lane L]\n\nNote: --agent names the outside agent that takes the request (dots, duet, muse, pickle or gemini); it is required.\nNote: --work names the kind of work and is required; the server refuses the request, naming every missing item, when the material of that kind is missing or an attachment cannot be opened. draw and opinion need --keep, --may-change and an attachment or --doc; try needs --address or an attachment; draw and try need the screen, except a --type CREATE_ASSET draw whose body's [입력] names its source material (an attachment sha256, an hk:doc key, or a 원본:/source: line), which needs no screen; opinion needs it when an attachment is a picture or a video; every work needs --needs (operator and mac may both be given).\nNote: agents answer answers an open decision request, or a plain QUESTION from an outside agent with the request's requester lane (--requester-lane defaults to PANEWIRE_LANE); a question is answered once. With several questions open, --question-id names the reply (its id in agent_inbox).\nNote: A requester-lane comment alone does NOT resolve an open question from an outside agent (explicit beats implicit); use agents answer.\nNote: A requester-lane comment alone does NOT cancel a request; use agents cancel, which only the request's requester lane may run.\nNote: --option declares that the request ends in the operator's choice; its RESULT opens the decision."

// agentSubcommands are the words after the command word, in usage order.
var agentSubcommands = []string{"request", "results", "reads", "adopt", "answer", "cancel"}

// agentNames is the closed list of outside agents, in registration order.
func agentNames() string { return strings.Join(store.MCPServices(), "|") }

// checkOutsideAgent refuses a missing or unregistered --agent before anything
// is sent; the message lists the five.
func checkOutsideAgent(agent string) error {
	if agent == "" {
		return fmt.Errorf("agents request requires --agent <%s>", agentNames())
	}
	if !store.ValidMCPService(agent) {
		return fmt.Errorf("unknown outside agent %q: --agent takes one of %s", agent, agentNames())
	}
	return nil
}

// agentRequestCmd files a request for one outside agent. `agents` names the
// agent with a required --agent; `dots` keeps its optional --target-service.
func agentRequestCmd(word string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet(word+" request", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := remoteClient(fs)
	var in store.DotsRequestInput
	var agent string
	if word == agentsWord {
		fs.StringVar(&agent, "agent", "", "outside agent that takes the request: "+agentNames())
	} else {
		fs.StringVar(&in.TargetService, "target-service", "", "요청을 받을 에이전트")
	}
	fs.StringVar(&in.Title, "title", "", "request title")
	fs.StringVar(&in.Body, "body", "", "request body")
	fs.StringVar(&in.RequesterLane, "requester-lane", "", "lane to notify")
	fs.StringVar(&in.Project, "project", "", "task project")
	fs.StringVar(&in.IdempotencyKey, "idempotency-key", "", "reuse to retry the same request")
	fs.StringVar(&in.Type, "type", "", "CREATE_MOCKUP, CREATE_ASSET or REVIEW_IMPLEMENTATION; a typed body needs the policy template whose [입력] names the commit SHA and capture environment, or for CREATE_ASSET the source material (an hk attachment sha256, an hk:doc key, or a 원본: description)")
	var optionValues, attachmentValues, docValues, fileValues, needsValues stringSliceFlag
	fs.StringVar(&in.Work, "work", "", "kind of work: draw, try, research or opinion")
	fs.Var(&fileValues, "attachment", "sha256 of an hk attachment the request is about; attached to the request task (repeatable, at most 20)")
	fs.StringVar(&in.ScreenCommit, "screen-commit", "", "commit the screen was taken from, 7 to 40 hex")
	fs.StringVar(&in.ScreenDate, "screen-date", "", "day (YYYY-MM-DD) or RFC3339 time of the screen, not in the future")
	fs.StringVar(&in.Keep, "keep", "", "what is fixed (one line)")
	fs.StringVar(&in.MayChange, "may-change", "", "what may change (one line)")
	fs.StringVar(&in.Address, "address", "", "https link to try")
	fs.Var(&needsValues, "needs", "who else is needed: none, operator or mac (operator and mac may both be given)")
	fs.Var(&optionValues, "option", "option A|label the request ends in the operator's choice between (repeatable, 1-6); the outside agent names its recommendation on RESULT")
	fs.Var(&attachmentValues, "option-attachment", "option A|sha256[|caption]: a picture, video or sound shown with that option (repeatable, at most 8 per option)")
	fs.Var(&docValues, "doc", "document key the request cites, recorded as a task reference (repeatable, at most 20); the document must exist")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if word == agentsWord {
		if err := checkOutsideAgent(agent); err != nil {
			return err
		}
		in.TargetService = agent
		if in.Work == "" {
			return errors.New("agents request requires --work draw|try|research|opinion")
		}
	}
	in.DocKeys, in.Attachments, in.Needs = docValues, fileValues, needsValues
	if fs.NArg() != 0 || in.Title == "" || in.Body == "" {
		return fmt.Errorf("%s request requires --title and --body", word)
	}
	if len(optionValues) > 0 {
		options := store.DecisionOptions{}
		for _, value := range optionValues {
			key, label, ok := strings.Cut(value, "|")
			if !ok {
				return errors.New("--option must be A|label")
			}
			options.Options = append(options.Options, store.DecisionOption{Key: strings.TrimSpace(key), Label: strings.TrimSpace(label)})
		}
		if err := attachOptionMedia(&options, attachmentValues); err != nil {
			return err
		}
		in.Options = options.Options
	} else if len(attachmentValues) > 0 {
		return errors.New("--option-attachment names no --option")
	}
	if in.RequesterLane == "" {
		in.RequesterLane = os.Getenv("PANEWIRE_LANE")
	}
	if in.RequesterLane == "" {
		return fmt.Errorf("%s request requires --requester-lane or PANEWIRE_LANE", word)
	}
	if err := mustClient(c); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if in.Project == "" {
		owners, err := c.ListProjectOwners(ctx)
		if err != nil {
			return err
		}
		var project string
		matches := 0
		for _, owner := range owners {
			if owner.DesignLane == in.RequesterLane {
				project = owner.Name
				matches++
			}
		}
		if matches == 1 {
			in.Project = project
		}
	}
	task, err := c.CreateDotsRequest(ctx, in)
	if err != nil {
		return err
	}
	answer := map[string]any{"task": task}
	if rows, ok := resultsWithoutUse(c, word, in.RequesterLane); ok {
		answer["results_without_use"] = rows
	}
	return printJSON(out, answer)
}

// resultWithoutUse is one entry of agents request's results_without_use.
type resultWithoutUse struct {
	store.DotsResultUse
	Record string `json:"record_command"`
}

// resultsWithoutUse reads the requester lane's recent results that have no
// recorded use. The request is already filed, so a failed read, such as from a
// server without this query, only leaves the field out.
func resultsWithoutUse(c *remote.Client, word, lane string) ([]resultWithoutUse, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	xs, err := c.ListDotsResultsWithoutUse(ctx, lane)
	if err != nil {
		return nil, false
	}
	rows := []resultWithoutUse{}
	for _, x := range xs {
		rows = append(rows, resultWithoutUse{x, fmt.Sprintf("handoffkeep %s adopt %d --state <accepted|partially_used|rejected> --ref <ref> --note <note>", word, x.ResultID)})
	}
	return rows, true
}

// agentCmd runs one `agents` or `dots` command. word picks the usage text and
// the name used in messages; both words run the same code.
//
//	agents request --agent A --title TITLE --body BODY
//	agents results --task N | --issue ROB-1
//	agents reads [--since RFC3339] [--limit N]
//	agents adopt ID --state S [--ref R] [--superseded-by ID] [--canva-url U --canva-page P --canva-version V] [--note TEXT]
//	agents answer TASK --text ANSWER [--requester-lane L]
//	agents cancel TASK --reason REASON [--requester-lane L]
func agentCmd(word string, args []string, out, errout io.Writer) error {
	usage := agentsUsage
	if word == dotsWord {
		usage = dotsUsage
		_, _ = fmt.Fprintln(errout, dotsNotice)
	}
	if len(args) == 0 || !slices.Contains(agentSubcommands, args[0]) {
		return errors.New(usage)
	}
	if args[0] == "request" {
		return agentRequestCmd(word, args[1:], out)
	}
	sub := args[0]
	fs := flag.NewFlagSet(word+" "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := remoteClient(fs)
	var (
		taskID     int64
		issue      string
		in         store.DotsAdoptionInput
		answerIn   store.DotsAnswerInput
		cancelIn   store.DotsCancelInput
		readsSince string
		readsLimit int
	)
	var valueFlags []string
	switch sub {
	case "results":
		fs.Int64Var(&taskID, "task", 0, "hk task id")
		fs.StringVar(&issue, "issue", "", "Linear issue identifier, such as ROB-1")
		valueFlags = []string{"task", "issue"}
	case "reads":
		fs.StringVar(&readsSince, "since", "", "RFC3339; only reads at or after this time")
		fs.IntVar(&readsLimit, "limit", 0, "at most N reads; the server default applies when unset")
		valueFlags = []string{"since", "limit"}
	case "adopt":
		fs.StringVar(&in.State, "state", "", "accepted, partially_used, rejected or superseded")
		fs.StringVar(&in.Ref, "ref", "", "what adopted it: a GitHub PR URL, hk:task/<id> or hk:doc <key>")
		fs.Int64Var(&in.SupersededBy, "superseded-by", 0, "id of the result that replaced it")
		fs.StringVar(&in.CanvaURL, "canva-url", "", "Canva design link, an https canva.com design URL; with --canva-page and --canva-version, for accepted or partially_used")
		fs.StringVar(&in.CanvaPage, "canva-page", "", "Canva page the adopted design is on")
		fs.StringVar(&in.CanvaVersion, "canva-version", "", "Canva version of that page")
		fs.StringVar(&in.Note, "note", "", "one line, at most 300 characters, on how it was used; shown on the request and to the agent")
		valueFlags = []string{"state", "ref", "superseded-by", "canva-url", "canva-page", "canva-version", "note"}
	case "answer":
		fs.StringVar(&answerIn.Text, "text", "", "answer text")
		fs.StringVar(&answerIn.RequesterLane, "requester-lane", "", "the request's requester lane when answering a plain QUESTION; defaults to PANEWIRE_LANE")
		fs.Int64Var(&answerIn.QuestionID, "question-id", 0, "the QUESTION reply id to answer when more than one is open (the reply's id in agent_inbox)")
		valueFlags = []string{"text", "requester-lane", "question-id"}
	case "cancel":
		fs.StringVar(&cancelIn.Reason, "reason", "", "why the request is cancelled (recorded on the task)")
		fs.StringVar(&cancelIn.RequesterLane, "requester-lane", "", "lane that filed the request; defaults to PANEWIRE_LANE, and must be that request's requester lane")
		valueFlags = []string{"reason", "requester-lane"}
	}
	ordered, err := splitArgs(args[1:], valueFlags...)
	if err != nil {
		return err
	}
	if err := fs.Parse(ordered); err != nil {
		return err
	}
	var id int64
	switch sub {
	case "results":
		if fs.NArg() != 0 || (taskID > 0) == (issue != "") || taskID < 0 {
			return fmt.Errorf("%s results takes exactly one of --task N or --issue ID", word)
		}
	case "reads":
		if fs.NArg() != 0 {
			return fmt.Errorf("%s reads takes no arguments", word)
		}
		if readsLimit < 0 {
			return fmt.Errorf("%s reads --limit must be positive", word)
		}
		if readsSince != "" {
			if _, err := time.Parse(time.RFC3339, readsSince); err != nil {
				return fmt.Errorf("%s reads --since must be an RFC3339 time", word)
			}
		}
	case "adopt":
		if fs.NArg() != 1 {
			return fmt.Errorf("%s adopt requires a result id", word)
		}
		if id, err = strconv.ParseInt(fs.Arg(0), 10, 64); err != nil || id < 1 {
			return errors.New("result id must be positive")
		}
		if in.State == "" {
			return fmt.Errorf("%s adopt requires --state", word)
		}
	case "answer":
		if fs.NArg() != 1 {
			return fmt.Errorf("%s answer requires a task id", word)
		}
		if id, err = strconv.ParseInt(fs.Arg(0), 10, 64); err != nil || id < 1 {
			return errors.New("task id must be positive")
		}
		if answerIn.Text == "" {
			return fmt.Errorf("%s answer requires --text", word)
		}
	case "cancel":
		if fs.NArg() != 1 {
			return fmt.Errorf("%s cancel requires a task id", word)
		}
		if id, err = strconv.ParseInt(fs.Arg(0), 10, 64); err != nil || id < 1 {
			return errors.New("task id must be positive")
		}
		if strings.TrimSpace(cancelIn.Reason) == "" {
			return fmt.Errorf("%s cancel requires --reason", word)
		}
		if cancelIn.RequesterLane == "" {
			cancelIn.RequesterLane = os.Getenv("PANEWIRE_LANE")
		}
		if cancelIn.RequesterLane == "" {
			return fmt.Errorf("%s cancel requires --requester-lane or PANEWIRE_LANE", word)
		}
	}
	if err := mustClient(c); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	switch sub {
	case "results":
		xs, err := c.ListDotsResults(ctx, taskID, issue)
		if err != nil {
			return err
		}
		return printJSON(out, map[string]any{"results": xs})
	case "reads":
		var since time.Time
		if readsSince != "" {
			since, _ = time.Parse(time.RFC3339, readsSince)
		}
		xs, err := c.ListDotsInboxReads(ctx, since, readsLimit)
		if err != nil {
			return err
		}
		answer := map[string]any{"reads": xs}
		if len(xs) > 0 {
			answer["last_read_at"] = xs[0].ReadAt
			if len(xs) > 1 {
				answer["gap_seconds"] = xs[0].ReadAt.Sub(xs[1].ReadAt).Seconds()
			}
		}
		return printJSON(out, answer)
	case "adopt":
		res, err := c.SetDotsAdoption(ctx, id, in)
		if err != nil {
			return err
		}
		return printJSON(out, res)
	case "answer":
		if answerIn.RequesterLane == "" {
			answerIn.RequesterLane = os.Getenv("PANEWIRE_LANE")
		}
		res, err := c.AnswerDots(ctx, id, answerIn.Text, answerIn.RequesterLane, answerIn.QuestionID)
		if err != nil {
			return err
		}
		return printJSON(out, res)
	case "cancel":
		task, err := c.CancelDotsRequest(ctx, id, cancelIn)
		if err != nil {
			return err
		}
		return printJSON(out, map[string]any{"task": task})
	default:
		return errors.New(usage)
	}
}
