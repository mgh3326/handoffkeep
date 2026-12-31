package tests

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Static guards for the image pipeline (task #519). These assert the parts of
// the Dockerfile / .dockerignore / image workflow that must stay true for the
// deploy runbook's vcs-stamp verification and the public-repo supply-chain
// rules. Mutating them must fail here, not in production:
//   - adding -buildvcs=false (or GOFLAGS equivalent) to the Dockerfile
//   - excluding .git from the Docker build context
//   - copying anything but the built binary into the final image stage
//   - using a tag/branch-pinned (unpinned) third-party action

func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(body)
}

func TestDockerfileKeepsVCSStamping(t *testing.T) {
	body := readRepoFile(t, "Dockerfile")
	var instructions []string
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			instructions = append(instructions, line)
		}
	}
	lower := strings.ToLower(strings.Join(instructions, "\n"))
	if strings.Contains(lower, "buildvcs=false") || strings.Contains(lower, "buildvcs = false") {
		t.Fatal("Dockerfile disables VCS stamping; the image binary must carry vcs.revision")
	}
	if !regexp.MustCompile(`(?m)^COPY \. \.$`).MatchString(body) {
		t.Fatal("Dockerfile build stage must `COPY . .` so .git reaches `go build` for VCS stamping")
	}
}

func TestDockerignoreKeepsGitInContext(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", ".dockerignore"))
	if os.IsNotExist(err) {
		return // no .dockerignore: context keeps everything, .git included
	}
	if err != nil {
		t.Fatalf("read .dockerignore: %v", err)
	}
	for i, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pat := strings.TrimPrefix(line, "!")
		switch {
		case pat == ".git" || pat == ".git/" || strings.HasPrefix(pat, ".git/"):
			t.Fatalf(".dockerignore:%d excludes %q — .git must stay in the build context for vcs.revision", i+1, line)
		case pat == ".*" || pat == "**" || pat == "/" || pat == "*":
			t.Fatalf(".dockerignore:%d pattern %q would exclude .git from the build context", i+1, line)
		}
	}
}

func TestDockerfileFinalStageCopiesOnlyBinary(t *testing.T) {
	body := readRepoFile(t, "Dockerfile")
	lastFrom := -1
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(line)), "FROM ") {
			lastFrom = i
		}
	}
	if lastFrom < 0 {
		t.Fatal("Dockerfile has no FROM")
	}
	for i := lastFrom + 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(strings.ToUpper(line), "COPY") && !strings.Contains(line, "--from=") {
			t.Fatalf("Dockerfile final stage line %d copies build context into the image: %q (only --from=<stage> binary copies allowed)", i+1, line)
		}
	}
}

func TestImageWorkflowPinsActionsBySHA(t *testing.T) {
	body := readRepoFile(t, filepath.Join(".github", "workflows", "image.yml"))
	uses := regexp.MustCompile(`(?m)uses:\s*([^\s#]+)`)
	for _, m := range uses.FindAllStringSubmatch(body, -1) {
		ref := m[1]
		at := strings.LastIndex(ref, "@")
		if at < 0 {
			t.Fatalf("workflow uses unpinned action %q", ref)
		}
		if ok, _ := regexp.MatchString(`^[0-9a-f]{40}$`, ref[at+1:]); !ok {
			t.Fatalf("workflow action %q is not pinned to a full commit SHA", ref)
		}
	}
}

func TestImageWorkflowContract(t *testing.T) {
	body := readRepoFile(t, filepath.Join(".github", "workflows", "image.yml"))
	for _, want := range []string{
		"contents: read",
		"packages: write",
		"verify-image-vcs.sh",
		"docker run --rm",
		"${{ github.sha }}",
		"${{ env.IMAGE }}:main",
		"linux/amd64",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("image workflow missing %q", want)
		}
	}
	// Push must be gated to pushes to main — PRs build only.
	if !strings.Contains(body, "github.event_name == 'push' && github.ref == 'refs/heads/main'") {
		t.Fatal("image workflow push step is not gated to push events on refs/heads/main")
	}
}

// imageStep is the part of a step in .github/workflows/image.yml that the
// push-retry test reads.
type imageStep struct {
	ID              string         `yaml:"id"`
	Name            string         `yaml:"name"`
	If              string         `yaml:"if"`
	Run             string         `yaml:"run"`
	Uses            string         `yaml:"uses"`
	Env             map[string]any `yaml:"env"`
	With            map[string]any `yaml:"with"`
	ContinueOnError any            `yaml:"continue-on-error"`
}

// TestImageWorkflowPushRetry pins the one retry of the GHCR push (hk 12173).
// The first push step has continue-on-error: true so that its failure can be
// retried; the retry runs only when that step's outcome is failure on a main
// push, after a warning-and-wait step. Only the first push may carry
// continue-on-error: the retry, the wait and the build, vcs and smoke steps
// must fail the job.
func TestImageWorkflowPushRetry(t *testing.T) {
	var wf struct {
		Jobs struct {
			Image struct {
				Steps []imageStep `yaml:"steps"`
			} `yaml:"image"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, filepath.Join(".github", "workflows", "image.yml"))), &wf); err != nil {
		t.Fatalf("parse image workflow: %v", err)
	}
	steps := wf.Jobs.Image.Steps
	indexOf := func(id string) int {
		for i, s := range steps {
			if s.ID == id {
				return i
			}
		}
		t.Fatalf("image workflow has no step with id %q", id)
		return -1
	}
	first, retry := indexOf("push"), indexOf("push-retry")
	if retry-1 <= first {
		t.Fatalf("retry step (index %d) must come after the first push (index %d) and its wait step", retry, first)
	}
	wait := steps[retry-1]

	const mainPush = "github.event_name == 'push' && github.ref == 'refs/heads/main'"
	const firstFailed = "steps.push.outcome == 'failure'"
	if !strings.Contains(steps[retry].If, firstFailed) {
		t.Errorf("retry if = %q, want it conditioned on %q (outcome, not conclusion)", steps[retry].If, firstFailed)
	}
	if !strings.Contains(steps[retry].If, mainPush) {
		t.Errorf("retry if = %q, want it conditioned on the main push %q", steps[retry].If, mainPush)
	}
	if wait.If != steps[retry].If {
		t.Errorf("wait step if = %q, want the retry's condition %q", wait.If, steps[retry].If)
	}
	if !strings.Contains(wait.Run, "::warning::") || !strings.Contains(wait.Run, "sleep 30") {
		t.Errorf("wait step must print a ::warning:: and sleep 30; run = %q", wait.Run)
	}

	if steps[first].Uses == "" || steps[first].Uses != steps[retry].Uses {
		t.Errorf("retry uses %q, want the first push's pinned action %q", steps[retry].Uses, steps[first].Uses)
	}
	if !reflect.DeepEqual(steps[first].With, steps[retry].With) {
		t.Errorf("retry with = %v, want the first push's with = %v", steps[retry].With, steps[first].With)
	}
	if !reflect.DeepEqual(steps[first].Env, steps[retry].Env) {
		t.Errorf("retry env = %v, want the first push's env = %v", steps[retry].Env, steps[first].Env)
	}
	if steps[first].ContinueOnError != true {
		t.Errorf("first push step continue-on-error = %v, want true; its failure must reach the retry", steps[first].ContinueOnError)
	}
	for i, s := range steps {
		if i == first {
			continue
		}
		if s.ContinueOnError != nil {
			t.Errorf("step %d (%q) has continue-on-error; only the first push may", i, s.Name)
		}
	}
}
