package ciworkflow_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestDeployInfraRetryWorkflowIsNarrowAndOneShot(t *testing.T) {
	body, err := os.ReadFile("../../.github/workflows/deploy-infra-retry.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		On          map[string]any `yaml:"on"`
		Permissions map[string]any `yaml:"permissions"`
		Jobs        map[string]struct {
			If    string `yaml:"if"`
			Steps []step `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(body, &wf); err != nil {
		t.Fatal(err)
	}
	run, ok := wf.On["workflow_run"].(map[string]any)
	if !ok || strings.TrimSpace(strings.Trim(fmt.Sprint(run["workflows"]), "[]")) != "deploy" ||
		strings.TrimSpace(strings.Trim(fmt.Sprint(run["types"]), "[]")) != "completed" {
		t.Fatalf("workflow_run must listen for completed deploy runs, got %#v", wf.On["workflow_run"])
	}
	job, ok := wf.Jobs["retry"]
	if !ok {
		t.Fatal("missing retry job")
	}
	for _, want := range []string{
		"github.event.workflow_run.conclusion == 'failure'",
		"github.event.workflow_run.run_attempt == 1",
		"github.event.workflow_run.event == 'push'",
		"github.event.workflow_run.head_branch == 'main'",
	} {
		if !strings.Contains(job.If, want) {
			t.Errorf("retry job if must contain %q, got %q", want, job.If)
		}
	}
	var runStep string
	for _, s := range job.Steps {
		runStep += "\n" + s.Run
	}
	for _, want := range []string{
		"scripts/deploy-infra-retry.sh retry-decision",
		"scripts/deploy-infra-retry.sh annotations",
		"repos/$REPOSITORY/commits/main",
		"head_sha:$run.head_sha",
		"gh run rerun \"$RUN_ID\" --failed",
	} {
		if !strings.Contains(runStep, want) {
			t.Errorf("retry workflow must contain %q", want)
		}
	}
	if fmt.Sprint(wf.Permissions["actions"]) != "write" || fmt.Sprint(wf.Permissions["checks"]) != "read" || fmt.Sprint(wf.Permissions["contents"]) != "read" {
		t.Errorf("permissions must be actions:write, checks:read and contents:read, got %#v", wf.Permissions)
	}
}

func TestDeployPromoteSkipsSupersededCancelledMainRun(t *testing.T) {
	body, err := os.ReadFile("../../.github/workflows/deploy.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				ID   string `yaml:"id"`
				If   string `yaml:"if"`
				Run  string `yaml:"run"`
				Name string `yaml:"name"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(body, &wf); err != nil {
		t.Fatal(err)
	}
	var promote string
	var waitSeen bool
	var downstreamGuards int
	for _, s := range wf.Jobs["promote"].Steps {
		promote += "\n" + s.Run
		if s.ID == "main-tier" {
			waitSeen = strings.Contains(s.Run, `echo "skip=true" >> "$GITHUB_OUTPUT"`) && !strings.Contains(s.Run, "exit 0")
		}
		if s.If == "${{ steps.main-tier.outputs.skip != 'true' }}" {
			downstreamGuards++
		}
	}
	for _, want := range []string{
		"scripts/deploy-infra-retry.sh promote-decision",
		"promote skipped: target $TARGET_SHA was superseded by main tip $main_tip",
	} {
		if !strings.Contains(promote, want) {
			t.Errorf("promote must contain %q", want)
		}
	}
	if !waitSeen {
		t.Error("main-tier step must publish skip=true without exiting, so later promotion steps can be skipped")
	}
	if downstreamGuards != 5 {
		t.Errorf("setup, build, buildx, login and promote steps must all guard on the skip output; found %d guards", downstreamGuards)
	}
	if !strings.Contains(promote, `commits/$TARGET_SHA/status`) {
		t.Error("wait step must preserve a successful ci-ok recovery status before skipping")
	}
}
