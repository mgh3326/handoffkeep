package ciworkflow_test

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// CI tiers (hk 2935, hk 3440,
// hk:doc decision/2026-11-07/fleet-ci-three-tiers-r2).
//
//	pr      a pull request: light jobs, hosted runners, no -race, both DBs
//	        in pr-store-db and mysql-store-shard. The merge gate.
//	main    every other event: the light jobs plus parallel main jobs, the Go
//	        suite against PostgreSQL WITHOUT -race, the migration smoke, the
//	        mutant suites and bundle freshness. Target under 10 minutes. Its
//	        aggregate is ci-ok.
//	deploy  suite=deploy only, off a pull request: deploy-linux (-race with
//	        PostgreSQL) and deploy-release (the release-build dry run). No
//	        macOS job (hk 9995). deploy.yml starts it
//	        from a green main run and publishes deploy-ok.
//
// These checks keep the PR tier light, keep PR code off self-hosted runners
// (the repository is public), keep -race/macOS/release out of the main tier,
// and keep the deploy tier off our machines.

// postGuard is the event half of every non-PR tier guard.
const postGuard = "github.event_name != 'pull_request'"

// mainGuard selects the main tier: every non-PR event, for the all/test suites.
const mainGuard = "github.event_name != 'pull_request' && contains(fromJSON('[\"all\",\"test\"]'), inputs.suite || 'all')"

// deployGuard selects the deploy tier: a suite=deploy dispatch or a call, never
// a pull request.
const deployGuard = "github.event_name != 'pull_request' && inputs.suite == 'deploy'"

// mainPush gates every self-hosted runner variable: only reviewed, merged code
// on a main push may reach one. A dispatch checks out an arbitrary ref, so it
// stays hosted.
const mainPush = "github.event_name == 'push' && github.ref == 'refs/heads/main'"

// ciOkIf is the hk 2924 condition: a run whose only non-success is cancelled
// or abandoned (no runner acquired, run 42061203904, hk 3155) skips ci-ok
// (unknown) instead of failing it.
const ciOkIf = "always() && (contains(needs.*.result, 'failure') || !(contains(needs.*.result, 'cancelled') || contains(needs.*.result, 'abandoned')))"

// ciOkIfCancelledOnly is the hk 2924 guard before hk 3155; it fails ci-ok on
// an abandoned job.
const ciOkIfCancelledOnly = "always() && (contains(needs.*.result, 'failure') || !contains(needs.*.result, 'cancelled'))"

type tierJob struct {
	Name        string         `yaml:"name"`
	If          string         `yaml:"if"`
	Env         map[string]any `yaml:"env"`
	RunsOn      any            `yaml:"runs-on"`
	Services    map[string]any `yaml:"services"`
	Needs       any            `yaml:"needs"`
	Uses        string         `yaml:"uses"`
	With        map[string]any `yaml:"with"`
	Steps       []step         `yaml:"steps"`
	Concurrency map[string]any `yaml:"concurrency"`
	Permissions map[string]any `yaml:"permissions"`
	Strategy    map[string]any `yaml:"strategy"`
}

type tierWorkflow struct {
	On          map[string]any     `yaml:"on"`
	Concurrency map[string]any     `yaml:"concurrency"`
	Permissions map[string]any     `yaml:"permissions"`
	Jobs        map[string]tierJob `yaml:"jobs"`
}

// unwrap strips the ${{ }} around a job-level if expression.
func unwrap(cond string) string {
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(cond), "${{"), "}}"))
}

func runsOnText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		parts := make([]string, len(x))
		for i, p := range x {
			parts[i] = fmt.Sprint(p)
		}
		return strings.Join(parts, ",")
	}
	return fmt.Sprint(v)
}

func needsList(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		out := make([]string, len(x))
		for i, p := range x {
			out[i] = fmt.Sprint(p)
		}
		return out
	}
	return nil
}

func hasRace(j tierJob) bool {
	for _, s := range j.Steps {
		if strings.Contains(s.Run, "-race") {
			return true
		}
	}
	return false
}

func stepRuns(j tierJob) string {
	var b strings.Builder
	for _, s := range j.Steps {
		b.WriteString(s.Run)
		b.WriteString("\n")
	}
	return b.String()
}

// tierOf classifies a ci.yml job: "deploy", "main" (non-PR only) or "pr".
// A PR-tier job may also run on other events; it is the light half either way.
func tierOf(name string, j tierJob) string {
	switch {
	case strings.Contains(j.If, deployGuard):
		return "deploy"
	case name == prStoreDB:
		return "pr"
	case strings.Contains(j.If, postGuard):
		return "main"
	}
	return "pr"
}

// selfHostedProblems reports, in any workflow, a job whose runner may be
// self-hosted without the main-push gate in its runs-on expression.
func selfHostedProblems(file string, wf tierWorkflow) []string {
	var out []string
	for name, j := range wf.Jobs {
		ro := runsOnText(j.RunsOn)
		if (strings.Contains(ro, "vars.") || strings.Contains(ro, "self-hosted")) && !strings.Contains(ro, "("+mainPush+" && vars.") {
			out = append(out, fmt.Sprintf("%s job %s: runs-on %q may be self-hosted outside a main push", file, name, ro))
		}
	}
	return out
}

// prRunnerProblems reports jobs a pull request reaches that could run on a
// self-hosted runner.
func prRunnerProblems(file string, wf tierWorkflow) []string {
	if _, ok := wf.On["pull_request"]; !ok {
		return nil
	}
	var out []string
	for name, j := range wf.Jobs {
		if strings.Contains(j.If, postGuard) {
			continue
		}
		ro := runsOnText(j.RunsOn)
		if strings.Contains(ro, "vars.") || strings.Contains(ro, "self-hosted") {
			out = append(out, fmt.Sprintf("%s job %s: pull requests reach it, runs-on %q may be self-hosted", file, name, ro))
		}
	}
	return out
}

// gitleaksScopeProblems pins hk 3145: off a pull request gitleaks-action runs
// `git log --all` over a fetch-depth 0 checkout, so every other branch and
// mergewake review ref in it is scanned too, and an old false positive there
// fails an unrelated run. The test job must delete every ref but HEAD, off
// pull requests only, in a step before the gitleaks step.
func gitleaksScopeProblems(wf tierWorkflow) []string {
	steps := wf.Jobs["test"].Steps
	scan, prune := -1, -1
	for i, s := range steps {
		if hasAction(s.Uses, "gitleaks/gitleaks-action") {
			scan = i
		}
		if strings.Contains(s.Run, "git update-ref") && strings.Contains(s.Run, "for-each-ref") && s.If == "${{ "+postGuard+" }}" {
			prune = i
		}
	}
	switch {
	case scan < 0:
		return []string{"test job must run gitleaks-action"}
	case prune < 0:
		return []string{"test job must delete every ref but HEAD, if " + postGuard + ", before gitleaks (hk 3145)"}
	case prune > scan:
		return []string{"test job: the ref-pruning step must come before the gitleaks step (hk 3145)"}
	}
	return nil
}

// prStoreDB is the one PR-tier job that starts PostgreSQL (hk 3193): on a pull
// request it tests every changed Go package with DB-backed tests, and
// store subpackages when internal/store or internal/testdb changed
// (hk 3528). It has no event guard, so it always reports a conclusion
// and can be a required check; only the suite selector may skip it.
const (
	prStoreDB      = "pr-store-db"
	prStoreDBName  = "pr: store + postgres"
	prStoreDBSuite = "${{ contains(fromJSON('[\"all\",\"test\"]'), inputs.suite || 'all') }}"
	// prStoreDBPackages feeds the decision step's selection to go test.
	prStoreDBPackages = "${{ steps.decide.outputs.packages }}"
)

// prStoreDBProblems checks the pr-store-db job in wf and its entry in the
// mergewake policy's required_checks.
func prStoreDBProblems(wf tierWorkflow, policy []byte) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf("pr-store-db: "+f, a...)) }
	j, ok := wf.Jobs[prStoreDB]
	if !ok {
		return []string{"ci.yml must have a pr-store-db job"}
	}
	if j.Name != prStoreDBName {
		add("name is %q, want %q", j.Name, prStoreDBName)
	}
	// (a) No event guard: only the suite selector may skip the job.
	if j.If != prStoreDBSuite {
		add("job-level if is %q, want only the suite selector %q", j.If, prStoreDBSuite)
	}
	if ro := runsOnText(j.RunsOn); ro != "ubuntu-latest" {
		add("runs-on is %q, want ubuntu-latest", ro)
	}
	// (b) No job-level postgres service: it would boot for every run,
	// including the ones the decision selects nothing for (hk 4342).
	// PostgreSQL is a docker container a step starts only on run=yes.
	if len(j.Services) > 0 {
		add("must not declare services; postgres starts in a step gated on the decision (hk 4342)")
	}
	if _, ok := j.Env["HANDOFFKEEP_TEST_NO_DB"]; ok {
		add("job sets HANDOFFKEEP_TEST_NO_DB")
	}
	var testStep, decideStep, gateStep, pgStep *step
	for i, s := range j.Steps {
		if _, ok := s.Env["HANDOFFKEEP_TEST_NO_DB"]; ok {
			add("step %d sets HANDOFFKEEP_TEST_NO_DB", i)
		}
		if strings.Contains(s.Run, "go test") {
			testStep = &j.Steps[i]
		}
		if strings.Contains(s.Run, "GITHUB_OUTPUT") {
			decideStep = &j.Steps[i]
		}
		if strings.Contains(s.Run, "main-linux covers it") {
			gateStep = &j.Steps[i]
		}
		if strings.Contains(s.Run, "docker run") && strings.Contains(s.Run, "postgres:17") {
			pgStep = &j.Steps[i]
		}
		// (e) Event data reaches the shell only through env:.
		if strings.Contains(s.Run, "${{") {
			add("step %d: run contains an expression; pass it through env:", i)
		}
	}
	// (b2) The event gate answers non-pull_request events before the
	// checkout, and the checkout and decision run only when it does not
	// say run=no (hk 4342).
	if gateStep == nil {
		add("needs an event gate step that writes run=no off pull_request (hk 4342)")
	} else {
		if fmt.Sprint(gateStep.Env["EVENT"]) != "${{ github.event_name }}" {
			add("the event gate must read EVENT from ${{ github.event_name }}")
		}
	}
	for i, s := range j.Steps {
		if !hasAction(s.Uses, "actions/checkout") || fmt.Sprint(s.With["ref"]) != "${{ inputs.ref }}" {
			continue
		}
		if s.If != "${{ steps.gate.outputs.run != 'no' }}" {
			add("step %d: the inputs.ref checkout must be gated on the event gate (hk 4342)", i)
		}
	}
	if decideStep != nil && decideStep.If != "${{ steps.gate.outputs.run != 'no' }}" {
		add("the decision step must be gated on the event gate (hk 4342)")
	}
	// (b3) PostgreSQL starts only when the decision selects packages.
	if pgStep == nil {
		add("needs a step that starts postgres:17 with docker run (hk 4342)")
	} else if pgStep.If != "${{ steps.decide.outputs.run == 'yes' }}" {
		add("the postgres step must run only when the decision says run=yes, got %q", pgStep.If)
	}
	if testStep == nil {
		add("needs a step that runs go test")
	} else {
		if fmt.Sprint(testStep.Env["HANDOFFKEEP_TEST_DB_URL"]) == "" || testStep.Env["HANDOFFKEEP_TEST_DB_URL"] == nil {
			add("the go test step must set HANDOFFKEEP_TEST_DB_URL")
		}
		// (c) Exactly the packages the decision step selected, no -race.
		if testStep.Env["PACKAGES"] != prStoreDBPackages {
			add("the go test step must take PACKAGES from %s", prStoreDBPackages)
		}
		if !strings.Contains(testStep.Run, "$PACKAGES") || !strings.Contains(testStep.Run, `go test -timeout 20m -count=1 -v "${pkgs[@]}"`) || !strings.Contains(testStep.Run, `grep -Fxv "$PWD/internal/store"`) {
			add("go test must run the selected $PACKAGES and name no package itself")
		}
		if strings.Contains(testStep.Run, "-race") {
			add("go test must not use -race")
		}
	}
	// (d) The decision step matches both directories, excludes the store
	// package and finds DB-backed packages by their internal/testdb import.
	if decideStep == nil {
		add("needs a decision step that writes to GITHUB_OUTPUT")
	} else {
		for _, pat := range []string{"internal/store/*", "internal/testdb/*", "internal/store) return", "ci-db-dirs.sh", "packages="} {
			if !strings.Contains(decideStep.Run, pat) {
				add("decision step must match %s", pat)
			}
		}
	}
	// (g) The policy requires the check by its name.
	var pol struct {
		RequiredChecks []string `yaml:"required_checks"`
	}
	if err := yaml.Unmarshal(policy, &pol); err != nil {
		add("policy.yaml: %v", err)
	} else if !slices.Contains(pol.RequiredChecks, prStoreDBName) {
		add("policy.yaml required_checks must include %q", prStoreDBName)
	}
	return out
}

// localActionProblems keeps hk 3629: ci.yml tests arbitrary refs (a
// ci-any-ref dispatch can name a commit that predates
// .github/actions/setup-go-cached, hk 255), so the composite Go action must
// come from the workflow revision — a sparse checkout of
// github.workflow_sha into ./workflow — never from the ref under test.
func localActionProblems(wf tierWorkflow) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf("ci.yml local action: "+f, a...)) }
	for name, j := range wf.Jobs {
		pinned := false
		for i, s := range j.Steps {
			if hasAction(s.Uses, "actions/checkout") &&
				fmt.Sprint(s.With["ref"]) == "${{ github.workflow_sha }}" &&
				fmt.Sprint(s.With["path"]) == "workflow" &&
				fmt.Sprint(s.With["sparse-checkout"]) == ".github/actions/setup-go-cached" {
				pinned = true
			}
			switch s.Uses {
			case "./.github/actions/setup-go-cached":
				add("job %s step %d uses the action from the ref under test; check out github.workflow_sha into workflow/ and use ./workflow/... (hk 3629)", name, i+1)
			case "./workflow/.github/actions/setup-go-cached":
				if !pinned {
					add("job %s step %d uses ./workflow/... with no earlier github.workflow_sha checkout of .github/actions/setup-go-cached (hk 3629)", name, i+1)
				}
			}
		}
	}
	return out
}

// mainTierProblems checks main-linux: the non-race PostgreSQL suite, the
// migration smoke, the mutants and the release-build dry run run there, and
// neither -race nor macOS do. The release build stays in the main tier for the
// transition (hk 3440): release.yml gates on ci-ok, so while that holds a
// green ci-ok must keep proving the release assets build.
func mainTierProblems(wf tierWorkflow) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf("main tier: "+f, a...)) }
	var mainJobs []string
	for name, j := range wf.Jobs {
		if tierOf(name, j) == "main" {
			mainJobs = append(mainJobs, name)
		}
	}
	sort.Strings(mainJobs)
	wantMain := []string{
		"main-migration", "main-migration-mysql", "main-packages", "main-quota-mutants",
		"main-release-dryrun", "main-reopen-mutants", "main-store-1", "main-store-2",
	}
	if !slices.Equal(mainJobs, wantMain) {
		return []string{fmt.Sprintf("main tier must be exactly %v, got %v", wantMain, mainJobs)}
	}
	for _, name := range wantMain {
		j := wf.Jobs[name]
		if unwrap(j.If) != mainGuard {
			add("job %s if is %q, want %q", name, j.If, mainGuard)
		}
		if hasRace(j) {
			add("job %s must not run -race (deploy tier owns it)", name)
		}
		ro := runsOnText(j.RunsOn)
		if !strings.Contains(ro, "("+mainPush+" && vars.HANDOFFKEEP_POST_LINUX_RUNNER)") || !strings.Contains(ro, ") || '") {
			add("job %s runs-on %q must read HANDOFFKEEP_POST_LINUX_RUNNER on a main push only, with a hosted fallback", name, ro)
		}
		// The mutants break the code MySQL runs, so their jobs take MySQL and
		// no PostgreSQL (hk 12507).
		if name == "main-reopen-mutants" || name == "main-quota-mutants" {
			out = append(out, mutantJobProblems(wf, name)...)
		} else if name != "main-release-dryrun" {
			engine := "postgres"
			if name == "main-migration-mysql" {
				engine = "mysql"
			}
			if _, ok := j.Services[engine]; !ok {
				add("job %s needs a %s service (hk 3478, hk 12356)", name, engine)
			}
			if fmt.Sprint(j.Env["HANDOFFKEEP_TEST_DB_URL"]) == "" {
				add("job %s must set HANDOFFKEEP_TEST_DB_URL", name)
			}
		} else if len(j.Services) > 0 {
			add("job %s must not declare services (release build needs no database)", name)
		}
	}

	for _, check := range []struct {
		job, needle, what string
	}{
		{"main-store-1", "scripts/store-test-shard.sh 1", "store shard 1 script"},
		{"main-store-2", "scripts/store-test-shard.sh 2", "store shard 2 script"},
		{"main-packages", "scripts/ci-db-non-store.sh", "non-store DB packages script"},
		{"main-migration", "scripts/test-task-expected-migration.sh", "migration and startup smoke"},
		{"main-migration-mysql", "scripts/test-task-expected-migration.sh", "migration and startup smoke on MySQL"},
		{"main-reopen-mutants", "scripts/task-reopen-mutants.py", "reopen mutants"},
		{"main-quota-mutants", "scripts/quota-mutants.py", "quota mutants"},
		{"main-release-dryrun", "scripts/test-build-release.sh", "release-build dry run"},
	} {
		j := wf.Jobs[check.job]
		if !strings.Contains(stepRuns(j), check.needle) {
			add("job %s must run %s (%s)", check.job, check.needle, check.what)
		}
	}
	return append(out, mysqlSmokeProblems(wf)...)
}

// mutantJobProblems checks a mutant job: mysql-store-shard's MySQL service is
// its only service, and it names that database and no PostgreSQL one.
func mutantJobProblems(wf tierWorkflow, name string) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(name+": "+f, a...)) }
	j := wf.Jobs[name]
	if len(j.Services) != 1 || !reflect.DeepEqual(j.Services["mysql"], any(mysqlService(wf))) {
		add("the only service must be mysql-store-shard's mysql service, got %v", j.Services)
	}
	if url := fmt.Sprint(j.Env["HANDOFFKEEP_TEST_MYSQL_URL"]); !strings.HasPrefix(url, "mysql://") {
		add("HANDOFFKEEP_TEST_MYSQL_URL is %q, want a mysql:// address", url)
	}
	envs := []map[string]any{j.Env}
	for _, s := range j.Steps {
		envs = append(envs, s.Env)
	}
	for _, env := range envs {
		if _, ok := env["HANDOFFKEEP_TEST_DB_URL"]; ok {
			add("must not set HANDOFFKEEP_TEST_DB_URL: the mutants run on MySQL only")
		}
	}
	return out
}

// mysqlService is the MySQL service every job shares: mysql-store-shard's.
func mysqlService(wf tierWorkflow) map[string]any {
	svc, _ := wf.Jobs["mysql-store-shard"].Services["mysql"].(map[string]any)
	return svc
}

// mysqlSmokeProblems checks main-migration-mysql (hk 12356): the migration
// smoke on a MySQL server set up as mysql-store-shard's, run from the workflow
// revision's scripts so a dispatch on an older ref still has a MySQL path.
func mysqlSmokeProblems(wf tierWorkflow) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf("main-migration-mysql: "+f, a...)) }
	j := wf.Jobs["main-migration-mysql"]
	if !reflect.DeepEqual(j.Services["mysql"], any(mysqlService(wf))) {
		add("the mysql service must be mysql-store-shard's")
	}
	if url := fmt.Sprint(j.Env["HANDOFFKEEP_TEST_DB_URL"]); !strings.HasPrefix(url, "mysql://") {
		add("HANDOFFKEEP_TEST_DB_URL is %q, want a mysql:// address", url)
	}
	scripts := false
	for _, s := range j.Steps {
		sparse := fmt.Sprint(s.With["sparse-checkout"])
		if hasAction(s.Uses, "actions/checkout") && s.With["path"] == "smoke-scripts" {
			scripts = s.With["ref"] == "${{ github.workflow_sha }}" &&
				strings.Contains(sparse, "scripts/test-task-expected-migration.sh") && strings.Contains(sparse, "scripts/smoke-db.sh")
		}
		if s.If != "" {
			add("step %q must not be conditional", s.Name)
		}
	}
	if !scripts {
		add("must check out the smoke script and scripts/smoke-db.sh at github.workflow_sha into smoke-scripts")
	}
	if !strings.Contains(stepRuns(j), "bash smoke-scripts/scripts/test-task-expected-migration.sh") {
		add("must run the workflow revision's smoke script")
	}
	return out
}

// schemaCompatProblems checks a schema-compat job, in deploy.yml or
// ci-any-ref.yml (hk 12356): one leg per engine, side by side, each starting
// only its own database, the MySQL one set up as mysql-store-shard's. The job
// keeps one id, so needs.schema-compat.result covers both legs.
func schemaCompatProblems(file string, job tierJob, ci tierWorkflow) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(file+": schema-compat: "+f, a...)) }
	if fmt.Sprint(job.Strategy["fail-fast"]) != "false" {
		add("strategy.fail-fast must be false, so one engine's failure does not cancel the other")
	}
	matrix, _ := job.Strategy["matrix"].(map[string]any)
	include, _ := matrix["include"].([]any)
	if len(matrix) != 1 || len(include) != 2 {
		add("the matrix must be exactly two included legs, got %v", matrix)
	}
	shard := mysqlService(ci)
	images := map[string]any{"postgres": "postgres:17", "mysql": shard["image"]}
	seen := map[string]bool{}
	for _, item := range include {
		leg, _ := item.(map[string]any)
		engine := fmt.Sprint(leg["engine"])
		if images[engine] == nil || seen[engine] {
			add("leg engine %q: want one postgres and one mysql leg", engine)
			continue
		}
		seen[engine] = true
		if url := fmt.Sprint(leg["url"]); !strings.HasPrefix(url, engine+"://") {
			add("the %s leg's url is %q", engine, url)
		}
		for name, image := range images {
			want := any("")
			if name == engine {
				want = image
			}
			if leg[name+"_image"] != want {
				add("the %s leg's %s_image is %v, want %q", engine, name, leg[name+"_image"], want)
			}
		}
	}
	for name := range images {
		svc, _ := job.Services[name].(map[string]any)
		if want := "${{ matrix." + name + "_image }}"; svc["image"] != want {
			add("services.%s.image is %v, want %q", name, svc["image"], want)
		}
	}
	mysql, _ := job.Services["mysql"].(map[string]any)
	for _, key := range []string{"env", "ports", "options"} {
		if !reflect.DeepEqual(mysql[key], shard[key]) {
			add("services.mysql.%s differs from mysql-store-shard's", key)
		}
	}
	if got := fmt.Sprint(job.Env["HANDOFFKEEP_TEST_DB_URL"]); got != "${{ matrix.url }}" {
		add("HANDOFFKEEP_TEST_DB_URL is %q, want the leg's ${{ matrix.url }}", got)
	}
	for _, s := range job.Steps {
		if s.If != "" {
			add("step %q must not be conditional: both legs run the same steps", s.Name)
		}
	}
	return out
}

// deployTierProblems checks the deploy tier in ci.yml: exactly the two
// deploy-* jobs, all hosted, the heavy checks among them, and none of them
// reachable from a pull request.
func deployTierProblems(wf tierWorkflow) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf("deploy tier: "+f, a...)) }
	var names []string
	for name, j := range wf.Jobs {
		if tierOf(name, j) != "deploy" {
			continue
		}
		names = append(names, name)
		if !strings.HasPrefix(name, "deploy-") {
			add("job %s: deploy-tier jobs are named deploy-*", name)
		}
		ro := runsOnText(j.RunsOn)
		if strings.Contains(ro, "vars.") || strings.Contains(ro, "self-hosted") {
			add("job %s: runs-on %q must be hosted; a dispatch can name any sha", name, ro)
		}
	}
	sort.Strings(names)
	if !slices.Equal(names, []string{"deploy-linux", "deploy-release"}) {
		return append(out, fmt.Sprintf("deploy tier must be exactly [deploy-linux deploy-release], got %v", names))
	}

	linux := wf.Jobs["deploy-linux"]
	if unwrap(linux.If) != deployGuard {
		add("deploy-linux if is %q, want %q", linux.If, deployGuard)
	}
	if _, ok := linux.Services["postgres"]; !ok {
		add("deploy-linux needs a postgres service")
	}
	if fmt.Sprint(linux.Env["HANDOFFKEEP_TEST_DB_URL"]) == "" {
		add("deploy-linux must set HANDOFFKEEP_TEST_DB_URL")
	}
	race := stepRuns(linux)
	for _, want := range []string{
		`go test -v -race -timeout 30m "${pkglist[@]}"`,
		"go test -v -race -timeout 30m ./internal/store -run",
		"scripts/package-test-shard.sh",
		"scripts/store-test-shard.sh",
	} {
		if !strings.Contains(race, want) {
			add("deploy-linux must run the -race suite against PostgreSQL in shards (missing %q, hk 6156)", want)
		}
	}

	rel := wf.Jobs["deploy-release"]
	if unwrap(rel.If) != deployGuard {
		add("deploy-release if is %q, want %q", rel.If, deployGuard)
	}
	if !strings.Contains(stepRuns(rel), "scripts/test-build-release.sh") {
		add("deploy-release must run the release-build dry run")
	}
	return out
}

// deployWorkflowProblems checks deploy.yml: what starts it, that it never
// cancels, its exact permissions, and that its one status writer publishes
// deploy-ok on the resolved target sha.
func deployWorkflowProblems(raw []byte) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf("deploy.yml: "+f, a...)) }
	var wf tierWorkflow
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		return []string{fmt.Sprintf("deploy.yml: %v", err)}
	}
	// hk 6156: the deploy tier starts with the main-push run. Its workflow_run
	// trigger exists only for a successful rerun of a main push's ci run (the
	// target job checks run_attempt), so a rerun that turns main green still
	// deploys. Without that rerun path a held promote never recovers.
	push, ok := wf.On["push"].(map[string]any)
	if !ok {
		add("must trigger on push (the main-push run, hk 6156)")
	} else if got := fmt.Sprint(push["branches"]); got != "[main]" {
		add("push.branches is %q, want [main]", got)
	}
	run, ok := wf.On["workflow_run"].(map[string]any)
	if !ok {
		add("must trigger on workflow_run of ci, so a rerun that turns main green deploys (hk 6156 review)")
	} else {
		if got := fmt.Sprint(run["workflows"]); got != "[ci]" {
			add("workflow_run.workflows is %q, want [ci]", got)
		}
		if got := fmt.Sprint(run["types"]); got != "[completed]" {
			add("workflow_run.types is %q, want [completed]", got)
		}
		if got := fmt.Sprint(run["branches"]); got != "[main]" {
			add("workflow_run.branches is %q, want [main]", got)
		}
	}
	// The rerun path must stay gated: a workflow_run that also deployed a
	// normal first attempt would deploy every main push twice (hk 6156 review).
	if target := unwrap(wf.Jobs["target"].If); !strings.Contains(target, "github.event.workflow_run.run_attempt > 1") {
		add("the target job must accept a workflow_run only for a rerun (run_attempt > 1), got %q", target)
	}
	if _, ok := wf.On["workflow_dispatch"]; !ok {
		add("must trigger on workflow_dispatch(sha)")
	}
	if fmt.Sprint(wf.Concurrency["cancel-in-progress"]) != "false" {
		add("concurrency.cancel-in-progress is %q, want false", wf.Concurrency["cancel-in-progress"])
	}
	// First attempts keep the deploy group. Reruns use a separate
	// never-cancel group so they cannot replace a pending newer push.
	group := fmt.Sprint(wf.Concurrency["group"])
	for _, want := range []string{
		"github.run_attempt > 1 && 'deploy-retry'",
		unwrap(wf.Jobs["target"].If),
		"'deploy'",
		"format('deploy-noop-{0}', github.run_id)",
	} {
		if !strings.Contains(group, want) {
			add("concurrency.group must contain %q, got %q", want, group)
		}
	}
	want := map[string]string{"contents": "read", "statuses": "write"}
	for k, v := range want {
		if fmt.Sprint(wf.Permissions[k]) != v {
			add("permissions.%s is %q, want %q", k, wf.Permissions[k], v)
		}
	}
	for k, v := range wf.Permissions {
		if _, ok := want[k]; !ok {
			add("permissions.%s=%v is wider than the deploy tier needs", k, v)
		}
	}

	call, ok := wf.Jobs["ci"]
	switch {
	case !ok:
		add("must call ci.yml from a ci job")
	case call.Uses != "./.github/workflows/ci.yml":
		add("ci job uses %q, want ./.github/workflows/ci.yml", call.Uses)
	case fmt.Sprint(call.With["suite"]) != "deploy":
		add("ci call must pass suite: deploy, got %q", call.With["suite"])
	}

	compat, ok := wf.Jobs["schema-compat"]
	if !ok {
		add("must have a schema-compat job (previous release on the target schema)")
	} else {
		if got := fmt.Sprint(needsList(compat.Needs)); got != "[target]" {
			add("schema-compat must need only target, got %s", got)
		}
		if !strings.Contains(stepRuns(compat), "scripts/test-previous-release-schema.sh") {
			add("schema-compat must run scripts/test-previous-release-schema.sh")
		}
		if v, ok := compat.Env["HANDOFFKEEP_TEST_DB_URL"]; !ok || fmt.Sprint(v) == "" {
			add("schema-compat must set HANDOFFKEEP_TEST_DB_URL")
		}
		if _, ok := compat.Services["postgres"]; !ok {
			add("schema-compat needs a postgres service")
		}
		if ro := runsOnText(compat.RunsOn); ro != "ubuntu-latest" {
			add("schema-compat runs-on is %q, want hosted ubuntu-latest", ro)
		}
		// The checkout must pin the workflow revision itself: a dispatch or a
		// re-run can name an old ref that predates the script, and the job has
		// to keep running (reviews on #237). github.workflow_sha is the commit
		// of the workflow file. The target reaches the script as TARGET_SHA,
		// which it builds from that commit.
		fullHistory, pinned := false, false
		for _, s := range compat.Steps {
			if !hasAction(s.Uses, "actions/checkout") {
				continue
			}
			if v, _ := s.With["ref"].(string); v != "" {
				if v != "${{ github.workflow_sha }}" {
					add("schema-compat checkout ref is %q, want ${{ github.workflow_sha }} so an old dispatch ref cannot drop the script", v)
				} else {
					pinned = true
				}
			}
			if fmt.Sprint(s.With["fetch-depth"]) == "0" {
				fullHistory = true
			}
		}
		if !pinned {
			add("schema-compat checkout must pin ref: ${{ github.workflow_sha }}")
		}
		if !fullHistory {
			add("schema-compat checkout needs fetch-depth: 0 so the target and base commits resolve")
		}
		// The script step itself must carry the target, and a step before it
		// must fetch the requested commits: fetch-depth 0 covers branch and
		// tag refs, not a commit no ref points at (review on #237).
		scriptTarget, fetched := false, false
		for _, s := range compat.Steps {
			if strings.Contains(s.Run, "scripts/test-previous-release-schema.sh") {
				scriptTarget = fmt.Sprint(s.Env["TARGET_SHA"]) == "${{ needs.target.outputs.sha }}"
			}
			if strings.Contains(s.Run, `git fetch --no-tags origin "$TARGET_SHA"`) {
				fetched = true
			}
		}
		if !scriptTarget {
			add("the schema-compat script step must pass TARGET_SHA=${{ needs.target.outputs.sha }}")
		}
		if !fetched {
			add("schema-compat must fetch TARGET_SHA explicitly (fetch-depth 0 does not cover an unreferenced commit)")
		}
	}

	status, ok := wf.Jobs["status"]
	if !ok {
		add("must have a status job")
		return out
	}
	if !strings.Contains(status.If, "always()") {
		add("the status job must run with always() so a failed tier reports failure")
	}
	needs := fmt.Sprint(needsList(status.Needs))
	if !strings.Contains(needs, "target") || !strings.Contains(needs, "ci") || !strings.Contains(needs, "schema-compat") {
		add("the status job must need target, ci and schema-compat, got %s", needs)
	}
	runs := stepRuns(status)
	if strings.Count(runs, "context=deploy-ok") != 1 {
		add("the status job must be the one writer of context=deploy-ok")
	}
	if strings.Contains(runs, "context=\"$CONTEXT\"") || strings.Contains(runs, "context=ci-ok") {
		add("the status job must publish only deploy-ok")
	}
	if !strings.Contains(runs, "statuses/${TARGET_SHA}") {
		add("the status must be posted to statuses/<target sha>")
	}
	if got := fmt.Sprint(status.Env["TARGET_SHA"]); got != "${{ needs.target.outputs.sha }}" {
		add("TARGET_SHA is %q, want the resolved target %q", got, "${{ needs.target.outputs.sha }}")
	}
	return append(out, promoteProblems(wf)...)
}

// promoteProblems checks deploy.yml's promote job (hk 3509): it runs only
// after a green tier, moves the deploy tag through deploy/hk-follow/hk-follow
// (whose gate hk-follow on the host repeats), and holds exactly the
// permissions a tag move needs. It never writes deploy-ok.
func promoteProblems(wf tierWorkflow) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf("deploy.yml: promote: "+f, a...)) }
	p, ok := wf.Jobs["promote"]
	if !ok {
		return []string{"deploy.yml: must have a promote job (hk 3509)"}
	}
	needs := needsList(p.Needs)
	for _, n := range []string{"target", "ci", "schema-compat", "status"} {
		if !slices.Contains(needs, n) {
			add("must need %s, got %v", n, needs)
		}
	}
	cond := unwrap(p.If)
	if strings.Contains(cond, "always()") {
		add("must not run with always(): a failed tier never promotes")
	}
	for _, n := range []string{"ci", "schema-compat", "status"} {
		if !strings.Contains(cond, "needs."+n+".result == 'success'") {
			add("if must require needs.%s.result == 'success', got %q", n, cond)
		}
	}
	want := map[string]string{"contents": "read", "actions": "read", "statuses": "write", "packages": "write"}
	for k, v := range want {
		if fmt.Sprint(p.Permissions[k]) != v {
			add("permissions.%s is %q, want %q", k, p.Permissions[k], v)
		}
	}
	for k, v := range p.Permissions {
		if _, ok := want[k]; !ok {
			add("permissions.%s=%v is wider than a tag move needs", k, v)
		}
	}
	if got := fmt.Sprint(p.Env["TARGET_SHA"]); got != "${{ needs.target.outputs.sha }}" {
		add("TARGET_SHA is %q, want the resolved target", got)
	}
	runs := stepRuns(p)
	if !strings.Contains(runs, `deploy/hk-follow/hk-follow promote "$TARGET_SHA"`) {
		add("must run deploy/hk-follow/hk-follow promote \"$TARGET_SHA\" (the shared gate)")
	}
	if strings.Contains(runs, "deploy-ok") || strings.Contains(runs, "imagetools") {
		add("must move the tag only through the gate script and never post deploy-ok")
	}
	pinned := false
	for _, s := range p.Steps {
		if hasAction(s.Uses, "actions/checkout") && fmt.Sprint(s.With["ref"]) == "${{ github.workflow_sha }}" {
			pinned = true
		}
	}
	if !pinned {
		add("checkout must pin ref: ${{ github.workflow_sha }} so an old dispatch runs this revision's gate")
	}
	return out
}

// The hk-follow decision tests run in the light tier, so a pull request that
// breaks the gate is red before it merges.
func TestHKFollowTestsRunInCI(t *testing.T) {
	var wf tierWorkflow
	if err := yaml.Unmarshal(readWorkflow(t, "ci.yml"), &wf); err != nil {
		t.Fatal(err)
	}
	j, ok := wf.Jobs["auto-tag-test"]
	if !ok || !strings.Contains(stepRuns(j), "bash deploy/hk-follow/test-hk-follow.sh") {
		t.Fatal("ci.yml auto-tag-test must run bash deploy/hk-follow/test-hk-follow.sh")
	}
}

// tierProblems checks ci.yml and ci-any-ref.yml against the tier contract,
// deploy.yml against the deploy-tier contract, and ci.yml's pr-store-db job
// against the mergewake policy.
func tierProblems(ci, anyRef, deploy, policy []byte) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	var wf tierWorkflow
	if err := yaml.Unmarshal(ci, &wf); err != nil {
		return []string{err.Error()}
	}
	for _, ev := range []string{"pull_request", "push", "workflow_call"} {
		if _, ok := wf.On[ev]; !ok {
			add("ci.yml must trigger on %s", ev)
		}
	}
	// The group is keyed on the ref and a newer push cancels the older run,
	// on a pull request and on main (operator 2026-11-06): the newest main
	// head ships, and a failure there is bisected and reverted by watch.
	if fmt.Sprint(wf.Concurrency["cancel-in-progress"]) != "true" || !strings.Contains(fmt.Sprint(wf.Concurrency["group"]), "github.ref") {
		add("ci.yml concurrency must key on github.ref and cancel the older run in progress")
	}
	// hk 6156: a deploy call from deploy.yml's push run carries the push event,
	// so only inputs.suite tells it apart from the main push run; without it
	// the two would share a group and cancel each other.
	if !strings.Contains(fmt.Sprint(wf.Concurrency["group"]), "inputs.suite") {
		add("ci.yml concurrency must key a called run on its run id when the caller is a push (inputs.suite, hk 6156)")
	}

	out = append(out, gitleaksScopeProblems(wf)...)
	out = append(out, prStoreDBProblems(wf, policy)...)
	out = append(out, localActionProblems(wf)...)
	out = append(out, mainTierProblems(wf)...)
	out = append(out, deployTierProblems(wf)...)
	out = append(out, deployWorkflowProblems(deploy)...)
	var dep tierWorkflow
	if err := yaml.Unmarshal(deploy, &dep); err == nil {
		out = append(out, schemaCompatProblems("deploy.yml", dep.Jobs["schema-compat"], wf)...)
	}

	for name, j := range wf.Jobs {
		if tierOf(name, j) != "pr" {
			continue
		}
		if hasRace(j) {
			add("job %s: pull requests reach it and it runs -race", name)
		}
		if len(j.Services) > 0 && name != prStoreDB && name != "mysql-store-shard" {
			add("job %s: pull requests reach it and it starts service containers", name)
		}
		if ro := runsOnText(j.RunsOn); ro != "ubuntu-latest" {
			add("job %s: pull requests reach it and runs-on is %q, want hosted ubuntu-latest", name, ro)
		}
	}

	ok, found := wf.Jobs["ci-ok"]
	switch {
	case !found:
		add("ci.yml must have a ci-ok aggregate job")
	default:
		if strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(ok.If), "${{"), "}}")) != ciOkIf {
			add("ci-ok if must be %q (hk 2924), got %q", ciOkIf, ok.If)
		}
		needs := map[string]bool{}
		for _, n := range needsList(ok.Needs) {
			needs[n] = true
		}
		for name := range wf.Jobs {
			// mysql-store is the required check's aggregate. It fails on a
			// cancelled leg, so ci-ok reads the legs instead (hk 6156).
			if name != "ci-ok" && name != "mysql-store" && !needs[name] {
				add("ci-ok must need %s", name)
			}
		}
	}

	var ar tierWorkflow
	if err := yaml.Unmarshal(anyRef, &ar); err != nil {
		return append(out, err.Error())
	}
	// A dispatch reaches the main tier only because its event is not
	// pull_request; an empty packages input retains the full suite for bisection.
	if _, ok := ar.On["pull_request"]; ok {
		add("ci-any-ref.yml must not trigger on pull_request")
	}
	calls := false
	for _, j := range ar.Jobs {
		calls = calls || j.Uses == "./.github/workflows/ci.yml"
	}
	if !calls {
		add("ci-any-ref.yml must call ci.yml")
	}
	// suite=deploy is a diagnostic: only deploy.yml may publish deploy-ok.
	if strings.Contains(string(anyRef), "deploy-ok") {
		add("ci-any-ref.yml must not publish deploy-ok")
	}
	if !strings.Contains(string(anyRef), "\n          - deploy\n") {
		add("ci-any-ref.yml suite options must include deploy")
	}
	out = append(out, schemaCompatProblems("ci-any-ref.yml", ar.Jobs["schema-compat"], wf)...)
	out = append(out, packageProblems(wf, ar)...)
	return out
}

func packageProblems(ci, anyRef tierWorkflow) []string {
	var out []string
	for _, item := range []struct {
		name, event string
		wf          tierWorkflow
	}{
		{"ci.yml", "workflow_call", ci}, {"ci-any-ref.yml", "workflow_dispatch", anyRef},
	} {
		event, _ := item.wf.On[item.event].(map[string]any)
		inputs, _ := event["inputs"].(map[string]any)
		input, _ := inputs["packages"].(map[string]any)
		if input == nil || input["type"] != "string" || input["default"] != "" {
			out = append(out, item.name+": packages must be a string with empty default")
		}
		for job, spec := range item.wf.Jobs {
			for _, step := range spec.Steps {
				if strings.Contains(step.Run, "inputs.packages") {
					out = append(out, item.name+" job "+job+": packages expression in run")
				}
			}
		}
	}
	for _, job := range []string{"ci", "status"} {
		if !strings.Contains(fmt.Sprint(anyRef.Jobs[job].Concurrency["group"]), "inputs.packages") {
			out = append(out, "ci-any-ref job "+job+": concurrency must include packages")
		}
	}
	status := false
	for _, step := range anyRef.Jobs["status"].Steps {
		if strings.Contains(step.Run, `if [[ -n "$PACKAGES" ]]; then CONTEXT=ci-ok-test-packages;`) {
			status = true
		}
	}
	if !status {
		out = append(out, "packages status must use ci-ok-test-packages")
	}
	return out
}

func readWorkflow(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func readPolicy(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".mergewake", "policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func allWorkflows(t *testing.T) []byte {
	t.Helper()
	return readWorkflow(t, "ci.yml")
}

func TestCITiers(t *testing.T) {
	for _, p := range tierProblems(allWorkflows(t), readWorkflow(t, "ci-any-ref.yml"), readWorkflow(t, "deploy.yml"), readPolicy(t)) {
		t.Error(p)
	}
}

// TestCITierMatrix pins which jobs run for each event and suite. It evaluates
// the real job-level if: expressions, so a job that silently moves between
// tiers (or out of all of them) fails here, not in production. ci-ok is judged
// by TestCIOkAggregate instead: its guard is about needs results.
func TestCITierMatrix(t *testing.T) {
	var wf tierWorkflow
	if err := yaml.Unmarshal(allWorkflows(t), &wf); err != nil {
		t.Fatal(err)
	}
	light := []string{"auto-tag-test", "build", "mysql-store", "mysql-store-shard", "pr-store-db", "test", "vitest"}
	// suite=test drops the vitest and build jobs (their own suite selectors).
	testOnly := []string{"auto-tag-test", "mysql-store", "mysql-store-shard", "pr-store-db", "test"}
	mainJobsList := []string{"main-migration", "main-migration-mysql", "main-packages", "main-quota-mutants", "main-release-dryrun", "main-reopen-mutants", "main-store-1", "main-store-2"}
	mainTier := append(append([]string{}, light...), mainJobsList...)
	mainTest := append(append([]string{}, testOnly...), mainJobsList...)
	deploy := []string{"deploy-linux", "deploy-release"}
	for _, c := range []struct {
		name, event, suite string
		want               []string
	}{
		{"pull-request", "pull_request", "all", light},
		{"pull-request-test", "pull_request", "test", testOnly},
		{"main-push", "push", "all", mainTier},
		{"main-push-test", "push", "test", mainTest},
		{"dispatch-all", "workflow_dispatch", "all", mainTier},
		{"any-ref-deploy", "workflow_dispatch", "deploy", deploy},
		{"deploy-main-push", "push", "deploy", deploy},
		{"deploy-called", "workflow_call", "deploy", deploy},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for name, j := range wf.Jobs {
				if name == "ci-ok" {
					continue
				}
				cond := unwrap(j.If)
				if cond == "" {
					got = append(got, name)
					continue
				}
				run, err := evalGuard(cond, c.event, c.suite)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if run {
					got = append(got, name)
				}
			}
			sort.Strings(got)
			want := append([]string{}, c.want...)
			sort.Strings(want)
			if !slices.Equal(got, want) {
				t.Fatalf("%s/%s runs %v, want %v", c.event, c.suite, got, want)
			}
		})
	}
}

// evalGuard evaluates the subset of the Actions expression language the job
// guards use, with github.event_name and inputs.suite substituted.
func evalGuard(expr, event, suite string) (bool, error) {
	atoms := []struct {
		text string
		val  bool
	}{
		{"github.event_name != 'pull_request'", event != "pull_request"},
		{"github.ref == 'refs/heads/main'", false},
		{"inputs.suite == 'deploy'", suite == "deploy"},
		{"inputs.suite != 'deploy'", suite != "deploy"},
		{`contains(fromJSON('["all","test"]'), inputs.suite || 'all')`, suite == "all" || suite == "test"},
		{`contains(fromJSON('["all","vitest"]'), inputs.suite || 'all')`, suite == "all" || suite == "vitest"},
		{`contains(fromJSON('["all","build"]'), inputs.suite || 'all')`, suite == "all" || suite == "build"},
		// The required-check aggregate runs even when a leg fails (hk 6156).
		{"always()", true},
	}
	for _, a := range atoms {
		expr = strings.ReplaceAll(expr, a.text, fmt.Sprint(a.val))
	}
	p := &boolParser{s: expr}
	v, err := p.or()
	if err != nil {
		return false, err
	}
	p.space()
	if p.i != len(p.s) {
		return false, fmt.Errorf("unsupported guard text at %d in %q", p.i, expr)
	}
	return v, nil
}

type boolParser struct {
	s string
	i int
}

func (p *boolParser) space() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}

func (p *boolParser) eat(tok string) bool {
	p.space()
	if strings.HasPrefix(p.s[p.i:], tok) {
		p.i += len(tok)
		return true
	}
	return false
}

func (p *boolParser) or() (bool, error) {
	v, err := p.and()
	for err == nil && p.eat("||") {
		var r bool
		r, err = p.and()
		v = v || r
	}
	return v, err
}

func (p *boolParser) and() (bool, error) {
	v, err := p.unary()
	for err == nil && p.eat("&&") {
		var r bool
		r, err = p.unary()
		v = v && r
	}
	return v, err
}

func (p *boolParser) unary() (bool, error) {
	switch {
	case p.eat("!"):
		v, err := p.unary()
		return !v, err
	case p.eat("("):
		v, err := p.or()
		if err == nil && !p.eat(")") {
			err = fmt.Errorf("missing ) at %d in %q", p.i, p.s)
		}
		return v, err
	case p.eat("true"):
		return true, nil
	case p.eat("false"):
		return false, nil
	}
	return false, fmt.Errorf("unsupported expression at %d in %q", p.i, p.s)
}

// TestDeployStatusVerdicts runs deploy.yml's status step against a fake gh:
// success and failure post deploy-ok on the target sha, a cancelled or
// abandoned tier posts nothing (the head reads unknown), and the context is
// never anything else. The previous-release schema check is part of the tier,
// so its result fails deploy-ok too.
func TestDeployStatusVerdicts(t *testing.T) {
	var wf tierWorkflow
	if err := yaml.Unmarshal(readWorkflow(t, "deploy.yml"), &wf); err != nil {
		t.Fatal(err)
	}
	steps := wf.Jobs["status"].Steps
	if len(steps) != 1 {
		t.Fatalf("deploy.yml status job has %d steps, want one", len(steps))
	}
	for _, c := range []struct {
		name, result, compat, state string // state "" means no status call at all
	}{
		{name: "success", result: "success", compat: "success", state: "success"},
		{name: "failure", result: "failure", compat: "success", state: "failure"},
		{name: "cancelled", result: "cancelled", compat: "success", state: ""},
		{name: "abandoned", result: "abandoned", compat: "success", state: ""},
		{name: "schema-compat-failure", result: "success", compat: "failure", state: "failure"},
		{name: "schema-compat-cancelled", result: "success", compat: "cancelled", state: ""},
		{name: "failure-beats-cancelled", result: "failure", compat: "cancelled", state: "failure"},
		// GitHub refuses a description over 140 characters, so an overlong
		// result must still post a short description.
		{name: "overlong-result", result: strings.Repeat("x", 300), compat: "success", state: "failure"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			call := filepath.Join(dir, "call")
			// One argument per line, so the description is read back whole.
			gh := fmt.Sprintf(`#!/bin/sh
for a in "$@"; do printf '%%s\n' "$a"; done > %q
`, call)
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(gh), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-euo", "pipefail", "-c", steps[0].Run)
			cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "GH_TOKEN=x", "GITHUB_REPOSITORY=o/r",
				"TARGET_SHA=abc123", "RESULT=" + c.result, "SCHEMA_COMPAT=" + c.compat,
				"RUN_URL=https://example/run"}
			if logs, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("status step failed: %v\n%s", err, logs)
			}
			b, err := os.ReadFile(call)
			if c.state == "" {
				if err == nil {
					t.Fatalf("cancelled/abandoned posted a status: %s", b)
				}
				return
			}
			if err != nil {
				t.Fatalf("no status posted for %s: %v", c.name, err)
			}
			got := string(b)
			for _, want := range []string{"statuses/abc123", "state=" + c.state, "context=deploy-ok"} {
				if !strings.Contains(got, want) {
					t.Errorf("status call %q lacks %q", got, want)
				}
			}
			start := strings.Index(got, "description=")
			if start < 0 {
				t.Fatalf("status call %q has no description", got)
			}
			desc := got[start+len("description="):]
			if i := strings.IndexByte(desc, '\n'); i >= 0 {
				desc = desc[:i]
			}
			if len(desc) > 140 {
				t.Errorf("status description is %d characters, GitHub allows 140: %q", len(desc), desc)
			}
		})
	}
}

// TestCITierJobInventory pins every job in each workflow by name: the
// before/after table in the pull request cannot promise that no check
// disappeared unless the inventory itself is checked.
func TestCITierJobInventory(t *testing.T) {
	for _, c := range []struct {
		file string
		want []string
	}{
		{"ci.yml", []string{"auto-tag-test", "build", "ci-ok", "deploy-linux", "deploy-release", "main-migration", "main-migration-mysql", "main-packages", "main-quota-mutants", "main-release-dryrun", "main-reopen-mutants", "main-store-1", "main-store-2", "mysql-store", "mysql-store-shard", "pr-store-db", "test", "vitest"}},
		{"deploy.yml", []string{"ci", "promote", "schema-compat", "status", "target"}},
	} {
		var wf tierWorkflow
		if err := yaml.Unmarshal(readWorkflow(t, c.file), &wf); err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		var got []string
		for name := range wf.Jobs {
			got = append(got, name)
		}
		sort.Strings(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s jobs = %v, want %v", c.file, got, c.want)
		}
	}
}

// No job a pull request reaches, in any workflow, may name a runner variable
// or a self-hosted label, and no job anywhere may reach one outside a main
// push.
func TestPullRequestsStayOnHostedRunners(t *testing.T) {
	dir := filepath.Join("..", "..", ".github", "workflows")
	for _, name := range workflowFiles(t, dir) {
		var wf tierWorkflow
		if err := yaml.Unmarshal(readWorkflow(t, name), &wf); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for job, spec := range wf.Jobs {
			for _, step := range spec.Steps {
				if strings.Contains(step.Run, "inputs.packages") {
					t.Errorf("%s job %s: packages expression in run", name, job)
				}
			}
		}
		for _, p := range append(prRunnerProblems(name, wf), selfHostedProblems(name, wf)...) {
			t.Error(p)
		}
	}
}

// Each mutant job passes as it is and fails with any PostgreSQL added or its
// MySQL service or address taken away.
func TestCIMutantJobsTakeMySQLOnly(t *testing.T) {
	for _, name := range []string{"main-quota-mutants", "main-reopen-mutants"} {
		for _, m := range []struct {
			name  string
			alter func(j *tierJob)
		}{
			{"postgres-service-added", func(j *tierJob) { j.Services["postgres"] = map[string]any{"image": "postgres:17"} }},
			{"mysql-service-dropped", func(j *tierJob) { delete(j.Services, "mysql") }},
			{"other-mysql-image", func(j *tierJob) {
				svc := maps.Clone(j.Services["mysql"].(map[string]any))
				svc["image"] = "mysql:8"
				j.Services["mysql"] = svc
			}},
			{"mysql-url-dropped", func(j *tierJob) { delete(j.Env, "HANDOFFKEEP_TEST_MYSQL_URL") }},
			{"postgres-url-on-job", func(j *tierJob) { j.Env["HANDOFFKEEP_TEST_DB_URL"] = "postgres://localhost/hk" }},
			{"postgres-url-on-step", func(j *tierJob) {
				j.Steps[len(j.Steps)-1].Env = map[string]any{"HANDOFFKEEP_TEST_DB_URL": "postgres://localhost/hk"}
			}},
		} {
			t.Run(name+"/"+m.name, func(t *testing.T) {
				var wf tierWorkflow
				if err := yaml.Unmarshal(allWorkflows(t), &wf); err != nil {
					t.Fatal(err)
				}
				if problems := mutantJobProblems(wf, name); len(problems) != 0 {
					t.Fatalf("the workflow as it is: %v", problems)
				}
				j := wf.Jobs[name]
				m.alter(&j)
				wf.Jobs[name] = j
				if len(mainTierProblems(wf)) == 0 {
					t.Fatal("the main tier checks accepted it")
				}
			})
		}
	}
}

// Each mutant breaks one rule; the checks must catch every one.
func TestCITierMutantsTurnRed(t *testing.T) {
	ci := string(allWorkflows(t))
	anyRef := readWorkflow(t, "ci-any-ref.yml")
	deploy := readWorkflow(t, "deploy.yml")
	policy := readPolicy(t)
	const storeIf = "    if: ${{ contains(fromJSON('[\"all\",\"test\"]'), inputs.suite || 'all') }}\n    name: 'pr: store + postgres'"
	const storeEnv = "          HANDOFFKEEP_TEST_DB_URL: postgres://handoffkeep:handoffkeep@localhost:5432/handoffkeep?sslmode=disable\n          PACKAGES: ${{ steps.decide.outputs.packages }}\n"
	for _, m := range []struct{ name, old, new string }{
		{"race-in-pr-test", "run: go test -timeout 10m ./...", "run: go test -race -timeout 10m ./..."},
		{"race-in-main-store-1", "      - name: go test store shard 1\n        env:\n          HANDOFFKEEP_SEARCH_LATENCY: ${{ inputs.packages == './internal/store' && '1' || '' }}\n        run: |\n          if [ -f scripts/store-test-shard.sh ]; then\n            RUN_REGEX=$(bash scripts/store-test-shard.sh 1 2)\n            go test -v -timeout 20m ./internal/store -run \"$RUN_REGEX\"", "      - name: go test store shard 1\n        env:\n          HANDOFFKEEP_SEARCH_LATENCY: ${{ inputs.packages == './internal/store' && '1' || '' }}\n        run: |\n          if [ -f scripts/store-test-shard.sh ]; then\n            RUN_REGEX=$(bash scripts/store-test-shard.sh 1 2)\n            go test -v -race -timeout 20m ./internal/store -run \"$RUN_REGEX\""},
		{"main-packages-race-only", `go test -v -timeout 15m "${pkgs[@]}"`, `go test -v -race -timeout 15m "${pkgs[@]}"`},
		{"self-hosted-pr-test", "'all') }}\n    runs-on: ubuntu-latest\n    timeout-minutes: 15\n", "'all') }}\n    runs-on: [self-hosted, linux]\n    timeout-minutes: 15\n"},
		{"runner-variable-pr-test", "'all') }}\n    runs-on: ubuntu-latest\n    timeout-minutes: 15\n", "'all') }}\n    runs-on: ${{ vars.HANDOFFKEEP_POST_LINUX_RUNNER || 'ubuntu-latest' }}\n    timeout-minutes: 15\n"},
		{"no-concurrency", "concurrency: {group:", "x-concurrency: {group:"},
		{"no-cancel-in-progress", "cancel-in-progress: true}", "cancel-in-progress: false}"},
		{"main-push-keeps-running", "cancel-in-progress: true}", `cancel-in-progress: "${{ github.event_name == 'pull_request' }}"}`},
		{"main-store-1-unguarded", "    if: ${{ " + mainGuard + " }}\n    name: 'main: store shard 1'", "    if: ${{ contains(fromJSON('[\"all\",\"test\"]'), inputs.suite || 'all') }}\n    name: 'main: store shard 1'"},
		{"deploy-linux-unguarded", "    if: ${{ " + deployGuard + " }}\n    name: 'deploy: race + postgres (shard ${{ matrix.shard }} of 4)'", "    if: ${{ contains(fromJSON('[\"all\",\"test\"]'), inputs.suite || 'all') }}\n    name: 'deploy: race + postgres (shard ${{ matrix.shard }} of 4)'"},
		{"deploy-linux-race-removed", `go test -v -race -timeout 30m "${pkglist[@]}"`, `go test -v -timeout 30m "${pkglist[@]}"`},
		{"deploy-release-dropped", "      - run: bash scripts/test-build-release.sh", "      - run: true"},
		// The main tier keeps the release build during the transition. Two
		// distinct anchors: ci.yml has it in both main-release-dryrun and deploy-release.
		{"main-release-dropped", "      - name: Release build dry run\n        run: bash scripts/test-build-release.sh\n", "      - name: Release build dry run\n        run: true\n"},
		{"main-migration-dropped", "        run: bash scripts/test-task-expected-migration.sh", "        run: true"},
		{"main-migration-mysql-dropped", "        run: bash smoke-scripts/scripts/test-task-expected-migration.sh", "        run: true"},
		{"main-migration-mysql-ref-script", "        run: bash smoke-scripts/scripts/test-task-expected-migration.sh", "        run: bash scripts/test-task-expected-migration.sh"},
		{"main-migration-mysql-on-postgres", "      HANDOFFKEEP_TEST_DB_URL: mysql://root:handoffkeep@localhost:3306/handoffkeep\n    services:", "      HANDOFFKEEP_TEST_DB_URL: postgres://handoffkeep:handoffkeep@localhost:5432/handoffkeep\n    services:"},
		{"main-migration-mysql-helper-not-checked-out", "            scripts/smoke-db.sh\n", ""},
		{"main-migration-mysql-not-in-ci-ok", "main-migration, main-migration-mysql, main-reopen-mutants,", "main-migration, main-reopen-mutants,"},
		{"main-reopen-mutants-dropped", "        run: python3 scripts/task-reopen-mutants.py", "        run: true"},
		{"ci-ok-always", "if: ${{ " + ciOkIf + " }}", "if: ${{ always() }}"},
		{"ci-ok-ignores-abandoned", "if: ${{ " + ciOkIf + " }}", "if: ${{ " + ciOkIfCancelledOnly + " }}"},
		{"self-hosted-on-dispatch", "main-store-1:\n    if: ${{ github.event_name != 'pull_request' && contains(fromJSON('[\"all\",\"test\"]'), inputs.suite || 'all') }}\n    name: 'main: store shard 1'\n    runs-on: ${{ (" + mainPush + " && vars.HANDOFFKEEP_POST_LINUX_RUNNER) || 'ubuntu-latest' }}", "main-store-1:\n    if: ${{ github.event_name != 'pull_request' && contains(fromJSON('[\"all\",\"test\"]'), inputs.suite || 'all') }}\n    name: 'main: store shard 1'\n    runs-on: ${{ vars.HANDOFFKEEP_POST_LINUX_RUNNER || 'ubuntu-latest' }}"},
		{"no-ref-pruning", "          git for-each-ref --format='delete %(refname)' | git update-ref --no-deref --stdin\n", "          true\n"},
		{"prune-on-pull-request-too", "        if: ${{ github.event_name != 'pull_request' }}\n        run: |\n          git checkout --detach", "        run: |\n          git checkout --detach"},
		{"pr-store-db-pr-only-if", storeIf, "    if: ${{ github.event_name == 'pull_request' && contains(fromJSON('[\"all\",\"test\"]'), inputs.suite || 'all') }}\n    name: 'pr: store + postgres'"},
		{"pr-store-db-no-db-url", storeEnv, "          PACKAGES: ${{ steps.decide.outputs.packages }}\n"},
		{"pr-store-db-race", `go test -timeout 20m -count=1 -v "${pkgs[@]}"`, `go test -race -timeout 20m -count=1 -v "${pkgs[@]}"`},
		{"pr-store-db-drops-testdb-path", "internal/store/*|internal/testdb/*)", "internal/store/*)"},
		{"pr-store-db-expr-in-run", `go test -timeout 20m -count=1 -v "${pkgs[@]}"`, `go test -timeout 20m -count=1 -v "${pkgs[@]}" -run '${{ github.head_ref }}'`},
		{"pr-store-db-ignores-selection", `go test -timeout 20m -count=1 -v "${pkgs[@]}"`, `go test -timeout 20m -count=1 -v ./internal/store/...`},
		{"pr-store-db-packages-not-from-decision", "          PACKAGES: ${{ steps.decide.outputs.packages }}\n", "          PACKAGES: ./internal/store/...\n"},
		{"pr-store-db-not-in-ci-ok", "needs: [test, pr-store-db, mysql-store-shard, vitest,", "needs: [test, mysql-store-shard, vitest,"},
		// hk 4342: a job-level service or an ungated docker step boots
		// PostgreSQL even when the decision selects nothing.
		{"pr-store-db-service-back", "    timeout-minutes: 25\n    steps:", "    timeout-minutes: 25\n    services:\n      postgres:\n        image: postgres:17\n    steps:"},
		{"pr-store-db-pg-ungated", "      - name: start PostgreSQL\n        if: ${{ steps.decide.outputs.run == 'yes' }}\n        run: |\n          docker run -d --name postgres \\", "      - name: start PostgreSQL\n        run: |\n          docker run -d --name postgres \\"},
		{"main-release-dryrun-has-service", "main-release-dryrun:\n    if:", "main-release-dryrun:\n    services:\n      postgres:\n        image: postgres:17\n    if:"},
		// hk 3629: the composite action must come from the workflow revision,
		// never from the ref under test (a pre-#255 sha has no such file).
		{"local-action-from-target-ref", "uses: ./workflow/.github/actions/setup-go-cached\n      - run: bash scripts/test-build-release.sh", "uses: ./.github/actions/setup-go-cached\n      - run: bash scripts/test-build-release.sh"},
		{"local-action-checkout-not-workflow-sha", "          ref: ${{ github.workflow_sha }}\n          path: workflow\n          sparse-checkout: .github/actions/setup-go-cached\n      - uses: ./workflow/.github/actions/setup-go-cached\n      - run: bash scripts/test-build-release.sh", "          ref: ${{ inputs.ref }}\n          path: workflow\n          sparse-checkout: .github/actions/setup-go-cached\n      - uses: ./workflow/.github/actions/setup-go-cached\n      - run: bash scripts/test-build-release.sh"},
	} {
		t.Run(m.name, func(t *testing.T) {
			if strings.Count(ci, m.old) != 1 {
				t.Fatalf("mutant anchor %q matches %d times", m.old, strings.Count(ci, m.old))
			}
			mutant := strings.Replace(ci, m.old, m.new, 1)
			problems := tierProblems([]byte(mutant), anyRef, deploy, policy)
			var wf tierWorkflow
			if err := yaml.Unmarshal([]byte(mutant), &wf); err == nil {
				problems = append(problems, prRunnerProblems("ci.yml", wf)...)
				problems = append(problems, selfHostedProblems("ci.yml", wf)...)
			}
			if len(problems) == 0 {
				t.Fatal("mutant passed the tier checks")
			}
		})
	}
	for _, m := range []struct {
		name, old, new string
		targetCI       bool
	}{
		{"packages-posts-ci-ok-test", "then CONTEXT=ci-ok-test-packages;", "then CONTEXT=ci-ok-test;", false},
		{"packages-concurrency-shared", "-${{ inputs.packages }}", "", false},
		{"packages-default-nonempty", "        default: ''\n        type: string\n# Three tiers", "        default: './internal/store'\n        type: string\n# Three tiers", true},
		{"deploy-ok-from-any-ref", `-f context="$CONTEXT"`, `-f context="$CONTEXT" -f context=deploy-ok`, false},
		{"deploy-suite-not-an-option", "\n          - deploy\n", "\n", false},
		{"any-ref-schema-compat-postgres-only", "          - engine: mysql\n", "          - engine: postgres\n", false},
	} {
		t.Run(m.name, func(t *testing.T) {
			a, b := ci, string(anyRef)
			target := &b
			if m.targetCI {
				target = &a
			}
			if !strings.Contains(*target, m.old) {
				t.Fatalf("mutant anchor %q missing", m.old)
			}
			*target = strings.Replace(*target, m.old, m.new, 1)
			if len(tierProblems([]byte(a), []byte(b), deploy, readPolicy(t))) == 0 {
				t.Fatal("mutant passed tier checks")
			}
		})
	}

	// deploy.yml mutants: each breaks one deploy-tier rule.
	for _, m := range []struct{ name, old, new string }{
		{"deploy-cancels", "cancel-in-progress: false", "cancel-in-progress: true"},
		{"deploy-one-group-per-run", "&& 'deploy') || format(", "&& format('deploy-{0}', github.run_id)) || format("},
		{"deploy-noop-joins-deploy-group", "format('deploy-noop-{0}', github.run_id)) }}", "'deploy' }}"},
		{"deploy-group-condition-drifts", "github.event.workflow_run.run_attempt > 1)) && 'deploy'", "github.event.workflow_run.run_attempt > 0)) && 'deploy'"},
		{"deploy-retry-group-joins-push-group", "github.run_attempt > 1 && 'deploy-retry'", "github.run_attempt > 1 && 'deploy'"},
		{"deploy-widens-permissions", "\n  statuses: write\njobs:", "\n  statuses: write\n  packages: write\njobs:"},
		{"deploy-drops-contents-read", "  contents: read\n  statuses: write", "  statuses: write"},
		{"deploy-workflow-run-without-rerun-gate", " && github.event.workflow_run.run_attempt > 1) }}", ") }}"},
		{"deploy-follows-any-branch", "    types: [completed]\n    branches: [main]\n", "    types: [completed]\n    branches: [main, develop]\n"},
		{"deploy-unpinned-context", "context=deploy-ok", "context=ci-ok"},
		{"deploy-status-on-dispatch-sha", "      TARGET_SHA: ${{ needs.target.outputs.sha }}\n      RESULT:", "      TARGET_SHA: ${{ github.sha }}\n      RESULT:"},
		{"deploy-status-without-always", "if: ${{ always() && needs.target.result == 'success' }}", "if: ${{ needs.target.result == 'success' }}"},
		{"deploy-call-without-suite", "      suite: deploy", "      suite: all"},
		{"deploy-schema-compat-dropped", "            bash scripts/test-previous-release-schema.sh \"$BASE\"\n          else\n            bash scripts/test-previous-release-schema.sh\n", "            true\n          else\n            true\n"},
		{"deploy-schema-compat-not-in-status", "needs: [target, ci, schema-compat]", "needs: [target, ci]"},
		{"deploy-schema-compat-no-db", "      HANDOFFKEEP_TEST_DB_URL: ${{ matrix.url }}\n", ""},
		{"deploy-schema-compat-one-db-for-both", "      HANDOFFKEEP_TEST_DB_URL: ${{ matrix.url }}\n", "      HANDOFFKEEP_TEST_DB_URL: postgres://handoffkeep:handoffkeep@localhost:5432/handoffkeep\n"},
		{"deploy-schema-compat-no-mysql-leg", "          - engine: mysql\n            suffix: ' (mysql)'\n            url: mysql://root:handoffkeep@localhost:3306/handoffkeep\n            postgres_image: ''\n            mysql_image: mysql:26.10.0@sha256:3819b2b23835c4a73c8b022fafc33c8095c0f81c929a8b7a84613d2fba6c52f5\n", ""},
		{"deploy-schema-compat-mysql-other-image", "            mysql_image: mysql:26.10.0@sha256:3819b2b23835c4a73c8b022fafc33c8095c0f81c929a8b7a84613d2fba6c52f5\n", "            mysql_image: mysql:8\n"},
		{"deploy-schema-compat-mysql-other-settings", "          --tmpfs /var/lib/mysql\n", ""},
		{"deploy-schema-compat-fail-fast", "      fail-fast: false\n", ""},
		{"deploy-schema-compat-leg-skips-the-check", "      - name: Previous release on the target schema\n", "      - name: Previous release on the target schema\n        if: ${{ matrix.engine == 'postgres' }}\n"},
		{"deploy-schema-compat-pins-target-ref", "          ref: ${{ github.workflow_sha }}", "          ref: ${{ needs.target.outputs.sha }}"},
		{"deploy-schema-compat-unpinned", "          ref: ${{ github.workflow_sha }}\n", ""},
		{"deploy-schema-compat-no-target-sha", "          # v* tag before the target.\n          TARGET_SHA: ${{ needs.target.outputs.sha }}\n", "          # v* tag before the target.\n"},
		{"deploy-schema-compat-no-fetch", "          git fetch --no-tags origin \"$TARGET_SHA\"\n", ""},
		{"promote-dropped", "  promote:\n", "  promote-gone:\n"},
		{"promote-always", "if: ${{ needs.ci.result == 'success' &&", "if: ${{ always() && needs.ci.result == 'success' &&"},
		{"promote-before-status", "needs: [target, ci, schema-compat, status]", "needs: [target, ci, schema-compat]"},
		{"promote-without-schema-compat", " && needs.schema-compat.result == 'success' && needs.status", " && needs.status"},
		{"promote-widens-permissions", "      packages: write\n", "      packages: write\n      contents: write\n"},
		{"promote-no-packages", "      packages: write\n", ""},
		{"promote-bypasses-gate", "          bash deploy/hk-follow/hk-follow promote \"$TARGET_SHA\"\n", "          docker buildx imagetools create --tag ghcr.io/x:deploy ghcr.io/x:$TARGET_SHA\n"},
		{"promote-dispatch-sha", "    env:\n      TARGET_SHA: ${{ needs.target.outputs.sha }}\n    steps:", "    env:\n      TARGET_SHA: ${{ github.sha }}\n    steps:"},
		{"promote-target-checkout", "          ref: '${{ github.workflow_sha }}'", "          ref: '${{ needs.target.outputs.sha }}'"},
	} {
		t.Run(m.name, func(t *testing.T) {
			src := string(deploy)
			if strings.Count(src, m.old) != 1 {
				t.Fatalf("mutant anchor %q matches %d times", m.old, strings.Count(src, m.old))
			}
			mutant := strings.Replace(src, m.old, m.new, 1)
			if len(tierProblems(allWorkflows(t), anyRef, []byte(mutant), policy)) == 0 {
				t.Fatal("mutant passed the deploy.yml checks")
			}
		})
	}

	// The policy must list the check by its name.
	t.Run("pr-store-db-not-required", func(t *testing.T) {
		old := "  - 'pr: store + postgres'\n"
		if strings.Count(string(policy), old) != 1 {
			t.Fatalf("mutant anchor %q matches %d times", old, strings.Count(string(policy), old))
		}
		mutant := strings.Replace(string(policy), old, "", 1)
		if len(tierProblems([]byte(ci), anyRef, deploy, []byte(mutant))) == 0 {
			t.Fatal("mutant passed the tier checks")
		}
	})
}

// The pruning step must come before gitleaks: moved behind it, the scan has
// already read every ref.
func TestCITierMutantPruneAfterGitleaksTurnsRed(t *testing.T) {
	ci := string(allWorkflows(t))
	start := strings.Index(ci, "      # Scan only the history reachable")
	scan := strings.Index(ci, "      - uses: gitleaks/gitleaks-action@")
	end := strings.Index(ci, "  vitest:\n")
	if start < 0 || scan < start || end < scan {
		t.Fatalf("mutant anchors out of order: %d %d %d", start, scan, end)
	}
	mutant := ci[:start] + ci[scan:end] + ci[start:scan] + ci[end:]
	if len(tierProblems([]byte(mutant), readWorkflow(t, "ci-any-ref.yml"), readWorkflow(t, "deploy.yml"), readPolicy(t))) == 0 {
		t.Fatal("mutant passed the tier checks")
	}
}

// TestImageCancelsSupersededMainRuns pins the fleet main-CI rule on image.yml
// (policy/fleet-ci-main-cancel): its concurrency is keyed on the ref and a
// newer push cancels the older run; a mutant without cancellation turns red.
func TestImageCancelsSupersededMainRuns(t *testing.T) {
	check := func(src []byte) []string {
		var wf tierWorkflow
		if err := yaml.Unmarshal(src, &wf); err != nil {
			t.Fatal(err)
		}
		var out []string
		if fmt.Sprint(wf.Concurrency["cancel-in-progress"]) != "true" || !strings.Contains(fmt.Sprint(wf.Concurrency["group"]), "github.ref") {
			out = append(out, "image.yml concurrency must key on github.ref and cancel the older run in progress")
		}
		return out
	}
	src := readWorkflow(t, "image.yml")
	if p := check(src); len(p) != 0 {
		t.Fatal(p)
	}
	mutant := strings.Replace(string(src), "cancel-in-progress: true}", "cancel-in-progress: false}", 1)
	if mutant == string(src) {
		t.Fatal("mutant did not apply")
	}
	if len(check([]byte(mutant))) == 0 {
		t.Fatal("image-keeps-running mutant stayed green")
	}
}

func TestMySQLStoreJobRunsPortAndDriftChecks(t *testing.T) {
	var wf tierWorkflow
	if err := yaml.Unmarshal(readWorkflow(t, "ci.yml"), &wf); err != nil {
		t.Fatal(err)
	}
	job, ok := wf.Jobs["mysql-store-shard"]
	if !ok {
		t.Fatal("missing mysql-store-shard job")
	}
	mysql, ok := job.Services["mysql"].(map[string]any)
	if !ok || !strings.HasPrefix(fmt.Sprint(mysql["image"]), "mysql:26.10.0@sha256:") {
		t.Fatalf("MySQL service must pin 26.10.0 by digest: %v", job.Services["mysql"])
	}
	if _, ok := job.Services["postgres"]; !ok {
		t.Fatal("schema drift check requires PostgreSQL")
	}
	if job.Env["HANDOFFKEEP_TEST_MYSQL_URL"] == nil || job.Env["HANDOFFKEEP_TEST_DB_URL"] == nil {
		t.Fatal("both database URLs are required")
	}
	run := stepRuns(job)
	// Each leg runs its shard of the whole store package with the mysql tag
	// (hk 5088, hk 6156): the only -run filter allowed is the shard regex,
	// which is dealt from the mysql-tagged list, so no leg narrows to the
	// MySQL-named tests.
	shardRun := `go test -p 2 -tags=mysql -v -timeout 30m -run "$RUN_REGEX" ./internal/store`
	if !strings.Contains(run, `scripts/store-test-shard.sh "$SHARD" "$SHARDS" mysql`) || !strings.Contains(run, shardRun) || strings.Count(run, " -run ") != 1 {
		t.Fatalf("MySQL store shard must run its mysql-tagged shard of the whole package: %s", run)
	}
}
