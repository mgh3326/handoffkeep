package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/remote"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// The builds commands write and read the web build register (hk 12134). The
// address is a secret link: it comes from a file or stdin, never an argument,
// and no message here repeats an argument, because a mistyped call may hold it.

const buildsUsage = `usage: handoffkeep builds add|state|renew|list|show
  add     record an uploaded version
  state   move a build to another state
  renew   set the new address of the same bytes put up again
  list    list builds, newest first
  show    show one build
Output is JSON. No output holds an address; has_address says whether a row has one.`

var buildsHelp = map[string]string{
	"add": `usage: handoffkeep builds add --game G --name N --version V --kind K --repo OWNER/NAME --commit SHA --task ID --host H --changes TEXT
         [--address-file FILE|-] [--sha256 HEX --size BYTES] [--expires RFC3339]
  --game          [a-z0-9][a-z0-9-]*, at most 40
  --name          1..60 characters
  --version       1..40 of A-Z a-z 0-9 . _ + -
  --kind          trial | review | release_candidate
  --repo          owner/name
  --commit        full 40-character commit SHA
  --task          hk task id
  --host          vercel | cloudflare
  --changes       one line, 1..200 characters
  --address-file  file holding the https address, or - for stdin; the address is never an argument
  --sha256        digest of the uploaded bytes; needs --size
  --size          size of the uploaded bytes
  --expires       when the address stops working
A build starts in state first. A repeat with the same values answers duplicate: true.
Refused: web_build_conflict (same game and version, other values), web_build_address_in_use.`,
	"state": `usage: handoffkeep builds state ID STATE
  STATE: ` + strings.Join(store.WebBuildStates(), " | ") + `
Any state may follow any other, except that down is final (web_build_down). down removes the address.`,
	"renew": `usage: handoffkeep builds renew ID --address-file FILE|- [--expires RFC3339]
Sets the new address of a build that is not down. Without --expires the build has no expiry.
The address comes from a file or stdin, never from an argument.`,
	"list": `usage: handoffkeep builds list [--game G] [--state S] [--latest]
Newest first, 50 rows; next_after is set when there are more.
  --latest  only each game's newest build
  --state   ` + strings.Join(store.WebBuildStates(), " | "),
	"show": `usage: handoffkeep builds show ID`,
}

var buildsFlagNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,30}$`)

func buildsError(action, message string) error {
	return fmt.Errorf("builds %s: %s\n%s", action, message, buildsHelp[action])
}

// parseBuildsFlags parses one subcommand. splitArgs and the flag package quote
// what they were given, so their error text is not passed on.
func parseBuildsFlags(fs *flag.FlagSet, action string, args []string, valueFlags ...string) error {
	ordered, err := splitArgs(args, valueFlags...)
	if err != nil {
		return buildsError(action, "a flag is missing its value")
	}
	for _, arg := range ordered {
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if name == "h" || name == "help" || fs.Lookup(name) != nil {
			continue
		}
		if !buildsFlagNameRE.MatchString(name) {
			return buildsError(action, "unknown flag")
		}
		return buildsError(action, "flag provided but not defined: -"+name)
	}
	err = fs.Parse(ordered)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		return buildsError(action, "invalid flag value")
	}
	return err
}

// buildsAddressFileLimit is the most bytes an --address-file or stdin may hold.
const buildsAddressFileLimit = 4096

// readBuildAddress reads the address from a file or stdin. Its errors name no
// path: an address passed where the file name belongs must not be printed.
func readBuildAddress(path string, stdin io.Reader) (string, error) {
	r := stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return "", errors.New("cannot open the --address-file")
		}
		defer f.Close()
		r = f
	}
	// One byte past the limit: a longer file is refused, never cut to 4096.
	// The refusal names no content.
	body, err := io.ReadAll(io.LimitReader(r, buildsAddressFileLimit+1))
	if err != nil {
		return "", errors.New("cannot read the --address-file")
	}
	if len(body) > buildsAddressFileLimit {
		return "", fmt.Errorf("the --address-file is longer than %d bytes", buildsAddressFileLimit)
	}
	address := strings.TrimSpace(string(body))
	if address == "" {
		return "", errors.New("the --address-file is empty")
	}
	return address, nil
}

func buildsExpiry(value string) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, errors.New("--expires must be RFC3339")
	}
	return &at, nil
}

func buildsCmd(args []string, stdin io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(buildsUsage)
	}
	action, args := args[0], args[1:]
	if action == "-h" || action == "--help" || action == "help" {
		_, err := fmt.Fprintln(out, buildsUsage)
		return err
	}
	if buildsHelp[action] == "" {
		return errors.New(buildsUsage)
	}
	fs := flag.NewFlagSet("builds "+action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := remoteClient(fs)
	var in store.WebBuildInput
	var filter store.WebBuildFilter
	var addressFile, expires, task, size string
	var valueFlags []string
	stringFlag := func(p *string, name string) {
		fs.StringVar(p, name, "", "")
		valueFlags = append(valueFlags, name)
	}
	switch action {
	case "add":
		stringFlag(&in.Game, "game")
		stringFlag(&in.Name, "name")
		stringFlag(&in.Version, "version")
		stringFlag(&in.Kind, "kind")
		stringFlag(&in.Repo, "repo")
		stringFlag(&in.CommitSHA, "commit")
		stringFlag(&task, "task")
		stringFlag(&in.Host, "host")
		stringFlag(&in.Changes, "changes")
		stringFlag(&addressFile, "address-file")
		stringFlag(&in.SHA256, "sha256")
		stringFlag(&size, "size")
		stringFlag(&expires, "expires")
	case "renew":
		stringFlag(&addressFile, "address-file")
		stringFlag(&expires, "expires")
	case "list":
		stringFlag(&filter.Game, "game")
		stringFlag(&filter.State, "state")
		fs.BoolVar(&filter.Latest, "latest", false, "")
	}
	if err := parseBuildsFlags(fs, action, args, valueFlags...); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err = fmt.Fprintln(out, buildsHelp[action])
		}
		return err
	}
	wantArgs := map[string]int{"state": 2, "renew": 1, "show": 1}[action]
	if fs.NArg() != wantArgs {
		return buildsError(action, "wrong number of arguments")
	}
	var id int64
	if wantArgs > 0 {
		var err error
		if id, err = strconv.ParseInt(fs.Arg(0), 10, 64); err != nil || id < 1 {
			return buildsError(action, "ID must be a positive number")
		}
	}
	expiresAt, err := buildsExpiry(expires)
	if err != nil {
		return buildsError(action, err.Error())
	}
	var address string
	if addressFile != "" {
		if address, err = readBuildAddress(addressFile, stdin); err != nil {
			return buildsError(action, err.Error())
		}
	}
	switch action {
	case "add":
		if in.TaskID, err = strconv.ParseInt(task, 10, 64); err != nil || in.TaskID < 1 {
			return buildsError(action, "--task must be a task id")
		}
		if size != "" {
			n, err := strconv.ParseInt(size, 10, 64)
			if err != nil || n < 0 {
				return buildsError(action, "--size must be a number of bytes")
			}
			in.SizeBytes = &n
		}
		in.Address, in.ExpiresAt = address, expiresAt
	case "renew":
		if address == "" {
			return buildsError(action, "--address-file is required")
		}
	}
	if err := mustClient(c); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := runBuilds(ctx, c, action, id, in, filter, fs.Arg(1), store.WebBuildRenewal{Address: address, ExpiresAt: expiresAt})
	if err != nil {
		return err
	}
	return printJSON(out, result)
}

func runBuilds(ctx context.Context, c *remote.Client, action string, id int64, in store.WebBuildInput, filter store.WebBuildFilter, state string, renewal store.WebBuildRenewal) (any, error) {
	switch action {
	case "add":
		return c.AddWebBuild(ctx, in)
	case "state":
		return c.SetWebBuildState(ctx, id, state)
	case "renew":
		return c.RenewWebBuild(ctx, id, renewal)
	case "list":
		return c.ListWebBuilds(ctx, filter)
	}
	return c.GetWebBuild(ctx, id)
}
