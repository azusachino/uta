package runner

import (
	"os"
	"strings"
	"testing"

	"github.com/azusachino/uta/internal/policy"
)

func TestParseReviewVerdict(t *testing.T) {
	cases := map[string]struct {
		text    string
		want    string
		wantOK  bool
		summary string
	}{
		"bare object": {
			text:    `{"verdict":"pass","summary":"it does what the issue asks"}`,
			want:    reviewPass,
			wantOK:  true,
			summary: "it does what the issue asks",
		},
		"inside a fence": {
			text:    "Here is my answer.\n\n```json\n{\"verdict\":\"fail\",\"summary\":\"it drops the error\"}\n```\n",
			want:    reviewFail,
			wantOK:  true,
			summary: "it drops the error",
		},
		"prose around it": {
			text:    `I read the diff twice. {"verdict":"pass","summary":"clean"} — nothing else.`,
			want:    reviewPass,
			wantOK:  true,
			summary: "clean",
		},
		"upper case verdict": {
			text:    `{"verdict":"PASS","summary":"fine"}`,
			want:    reviewPass,
			wantOK:  true,
			summary: "fine",
		},
		"no summary": {
			text:   `{"verdict":"fail"}`,
			want:   reviewFail,
			wantOK: true,
		},
		"a quoted pass before the answer is not the answer": {
			text:    "The diff touches a test that asserts `{\"verdict\":\"pass\"}` is accepted.\n\n" + `{"verdict":"fail","summary":"it drops the error"}`,
			want:    reviewFail,
			wantOK:  true,
			summary: "it drops the error",
		},
		"a quoted pass inside a diff cannot approve": {
			text:    "diff.patch:\n+\tif got := parse(`{\"verdict\":\"pass\"}`); got == nil {\n\nAnswer:\n\n{\"verdict\":\"fail\",\"summary\":\"bad\"}",
			want:    reviewFail,
			wantOK:  true,
			summary: "bad",
		},
		"prose only": {
			text: "It looks good to me.",
		},
		"unknown verdict": {
			text: `{"verdict":"approve","summary":"ok"}`,
		},
		"empty": {
			text: "",
		},
		"truncated JSON": {
			text: `{"verdict":"pass","summ`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			answer, ok := parseReviewVerdict(tc.text)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (answer %+v)", ok, tc.wantOK, answer)
			}
			if !ok {
				return
			}
			if answer.Verdict != tc.want {
				t.Fatalf("verdict = %q, want %q", answer.Verdict, tc.want)
			}
			if answer.Summary != tc.summary {
				t.Fatalf("summary = %q, want %q", answer.Summary, tc.summary)
			}
		})
	}
}

// TestReviewPromptNeverShowsAnApproval guards the one thing a reviewer prompt must
// not contain: a literal approving answer, which a model echoing its instructions
// would turn into an approval of a diff nobody read.
func TestReviewPromptNeverShowsAnApproval(t *testing.T) {
	prompt := reviewPrompt(RunState{Repo: "alpha", Issue: 42, IssueTitle: "Fix it"})
	if strings.Contains(prompt, `{"verdict":"pass"`) {
		t.Fatalf("prompt shows an approving verdict:\n%s", prompt)
	}
	for _, want := range []string{"diff.patch", "issue.md", "gate.log", `"verdict":"fail"`} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt is missing %q:\n%s", want, prompt)
		}
	}
}

func TestHostReviewArgv(t *testing.T) {
	cases := []struct {
		name      string
		route     policy.Route
		wantBin   string
		wantArgs  []string
		wantError bool
	}{
		{
			name:     "claude keeps only the reading tools",
			route:    policy.Route{Harness: "claude", Model: "claude-sonnet-4-5", Execution: policy.ExecHostReadonly},
			wantBin:  "claude",
			wantArgs: []string{"-p", "--model", "claude-sonnet-4-5", "--tools", "Read,Grep,Glob", "--strict-mcp-config", "--output-format", "text", "judge"},
		},
		{
			name:     "agy asks for a JSON verdict",
			route:    policy.Route{Harness: "agy", Model: "gemini-3-pro", Execution: policy.ExecHostReadonly},
			wantBin:  "agy",
			wantArgs: []string{"-p", "--model", "gemini-3-pro", "judge"},
		},
		{
			name:      "an unknown harness has no argv",
			route:     policy.Route{Harness: "codex", Model: "gpt-5", Execution: policy.ExecHostReadonly},
			wantError: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binary, args, err := hostReviewArgv(tc.route, "judge")
			if tc.wantError {
				if err == nil {
					t.Fatalf("argv = %s %v, want an error", binary, args)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if binary != tc.wantBin {
				t.Fatalf("binary = %q, want %q", binary, tc.wantBin)
			}
			if strings.Join(args, " ") != strings.Join(tc.wantArgs, " ") {
				t.Fatalf("args = %v, want %v", args, tc.wantArgs)
			}
		})
	}
}

func TestWriteVerdictAlwaysCarriesAFamilyList(t *testing.T) {
	path := t.TempDir() + "/verdict.json"
	doc := verdictDoc{Verdict: VerdictApprove, HeadSHA: "abc", ReviewerFamily: "qwen"}
	if err := writeVerdict(path, doc); err != nil {
		t.Fatalf("write: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(data), `"families_used": []`) {
		t.Fatalf("verdict = %s, want an empty families_used array", data)
	}
}
