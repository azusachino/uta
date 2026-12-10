package loop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/shlex"
	"gopkg.in/yaml.v3"
)

// Template holds a parsed role template's launch command, optional block kind, and standing instructions.
// Reviews lists the roles this role reviews (frontmatter `reviews: writer,writer-pi`);
// dispatch refuses it when it resolves to a reviewed role's family (#7).
type Template struct {
	Command string
	Block   string
	Reviews []string
	Body    string
}

var validTemplateBlocks = map[string]bool{
	"receipt": true,
	"report":  true,
	"review":  true,
	"prose":   true,
}

// ParseTemplate extracts frontmatter `command:` and optional `block:` (via YAML) and body from a role template markdown file.
func ParseTemplate(text string) (Template, error) {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return Template{}, errors.New("template has no frontmatter command")
	}
	rest := normalized[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return Template{}, errors.New("template has no frontmatter command")
	}
	fmText := rest[:end]
	bodyText := rest[end+len("\n---"):]
	bodyText = strings.TrimPrefix(bodyText, "\n")

	var fm struct {
		Command string `yaml:"command"`
		Block   string `yaml:"block"`
		Reviews string `yaml:"reviews"`
	}
	if err := yaml.Unmarshal([]byte(fmText), &fm); err != nil {
		return Template{}, fmt.Errorf("parse template frontmatter: %w", err)
	}
	cmd := strings.TrimSpace(fm.Command)
	if cmd == "" {
		return Template{}, errors.New("template has no frontmatter command")
	}
	block := strings.TrimSpace(fm.Block)
	if block != "" && !validTemplateBlocks[block] {
		return Template{}, fmt.Errorf("unknown template block %q (expected receipt|report|review|prose)", block)
	}
	var reviews []string
	for _, r := range strings.Split(fm.Reviews, ",") {
		if r = strings.TrimSpace(r); r != "" {
			reviews = append(reviews, r)
		}
	}
	return Template{
		Command: cmd,
		Block:   block,
		Reviews: reviews,
		Body:    strings.TrimSpace(bodyText),
	}, nil
}

// RoleCLI returns the base CLI binary name from `<wsRoot>/.agents/agents/<role>.md`, or "".
func RoleCLI(wsRoot, role string) string {
	if wsRoot == "" || role == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(wsRoot, ".agents", "agents", role+".md"))
	if err != nil {
		return ""
	}
	tpl, err := ParseTemplate(string(data))
	if err != nil {
		return ""
	}
	return CliOf(tpl.Command)
}

// IsProseRole reports whether role has no fenced block contract.
// It consults `<wsRoot>/.agents/agents/<role>.md`'s `block:` frontmatter when set,
// falling back to built-in prose roles (`advisor*`, `reader*`) when absent.
func IsProseRole(wsRoot, role string) bool {
	if wsRoot != "" && role != "" {
		if data, err := os.ReadFile(filepath.Join(wsRoot, ".agents", "agents", role+".md")); err == nil {
			if tpl, err := ParseTemplate(string(data)); err == nil && tpl.Block != "" {
				return tpl.Block == "prose"
			}
		}
	}
	return role == "advisor" || strings.HasPrefix(role, "advisor-") ||
		role == "reader" || strings.HasPrefix(role, "reader-")
}

// ExpandRole replaces `<workstation>` tokens in a template body with root.
func ExpandRole(body, root string) string {
	return strings.ReplaceAll(body, "<workstation>", root)
}

func isWrapperShell(bin string) bool {
	return bin == "fish" || bin == "sh" || bin == "bash" || bin == "zsh"
}

// splitLaunchCommand splits command using POSIX shell lexing, unwrapping `<shell> -c "<inner>"`.
func splitLaunchCommand(command string) (shell, inner string, words []string, err error) {
	top, err := shlex.Split(strings.TrimSpace(command))
	if err != nil {
		return "", "", nil, fmt.Errorf("split launch command: %w", err)
	}
	if len(top) == 3 && isWrapperShell(top[0]) && top[1] == "-c" {
		innerWords, err := shlex.Split(top[2])
		if err != nil {
			return "", "", nil, fmt.Errorf("split wrapped command: %w", err)
		}
		return top[0], top[2], innerWords, nil
	}
	return "", strings.TrimSpace(command), top, nil
}

func promptFlag(bin string) ([]string, error) {
	switch bin {
	case "agy":
		return []string{"-i"}, nil
	case "pi":
		return []string{"--"}, nil
	case "claude":
		return nil, nil
	default:
		return nil, fmt.Errorf("no first-message form known for %s: add one to launchArgv", bin)
	}
}

// LaunchArgv builds argv for launching command with message as its first prompt.
// A `fish -c "..."` (or sh/bash/zsh) wrapper is preserved with the message passed as `$argv[1]` / `"$1"`.
func LaunchArgv(command, message string) ([]string, error) {
	shell, inner, words, err := splitLaunchCommand(command)
	if err != nil {
		return nil, err
	}
	if len(words) == 0 {
		return nil, errors.New("empty launch command")
	}
	flag, err := promptFlag(filepath.Base(words[0]))
	if err != nil {
		return nil, err
	}
	// Only a CLI that takes no first-message flag is at risk: agy and pi put a
	// flag (and for agy a value) between the list and the prompt, which ends the
	// list themselves.
	if variadic := trailingVariadic(words); variadic != "" && len(flag) == 0 {
		return nil, fmt.Errorf("template command ends in %s, whose values would swallow the prompt; end it with a fixed flag instead (for example --model)", variadic)
	}
	if shell == "" {
		out := make([]string, 0, len(words)+len(flag)+1)
		out = append(out, words...)
		out = append(out, flag...)
		out = append(out, message)
		return out, nil
	}
	ref := `"$1"`
	if shell == "fish" {
		ref = "$argv[1]"
	}
	parts := append([]string{inner}, flag...)
	parts = append(parts, ref)
	script := strings.Join(parts, " ")
	if shell == "fish" {
		return []string{shell, "-c", script, message}, nil
	}
	return []string{shell, "-c", script, shell, message}, nil
}

// knownVariadicFlags are options that take a list, so a prompt appended straight
// after their values becomes another value instead of the first message.
var knownVariadicFlags = map[string]bool{
	"--allowedTools":     true,
	"--disallowedTools":  true,
	"--allowed-tools":    true,
	"--disallowed-tools": true,
	"--tools":            true,
	"--mcp-config":       true,
	"--betas":            true,
	"--add-dir":          true,
}

// trailingVariadic reports the list flag whose values would swallow the prompt: the
// last flag-word in command, when it is variadic and nothing but its values follow.
func trailingVariadic(words []string) string {
	last := ""
	for _, word := range words {
		if strings.HasPrefix(word, "--") {
			last = word
		}
	}
	if knownVariadicFlags[last] {
		return last
	}
	return ""
}

// families name a vendor: two surfaces from different families do not share blind
// spots, which is why a review may not come from the writer's own family.
func FamilyForBin(bin string) string {
	switch bin {
	case "claude":
		return "anthropic"
	case "agy":
		return "" // also serves other vendors' models, so the model decides
	case "pi":
		return "" // a router: the model decides, not the binary
	default:
		return ""
	}
}

// FamilyForModel names the vendor a model belongs to, or "" when it is not one we
// can place.
func FamilyForModel(model string) string {
	name := strings.ToLower(model)
	switch {
	case strings.HasPrefix(name, "claude"), strings.Contains(name, "opus"),
		strings.Contains(name, "sonnet"), strings.Contains(name, "haiku"):
		return "anthropic"
	case strings.HasPrefix(name, "gpt"), strings.HasPrefix(name, "o1"),
		strings.HasPrefix(name, "o3"), strings.HasPrefix(name, "o4"), strings.HasPrefix(name, "codex"):
		return "openai"
	case strings.HasPrefix(name, "gemini"), strings.HasPrefix(name, "gemma"):
		return "google"
	}
	return ""
}

// FamilyOf resolves a launch command's vendor: the model's family when the
// model names one, else the CLI's fixed family (claude only; agy and pi route).
func FamilyOf(command string) string {
	if f := FamilyForModel(ModelOf(command)); f != "" {
		return f
	}
	return FamilyForBin(CliOf(command))
}

// familyOfRecord resolves a recorded block's vendor the same way, falling back
// to its role template's CLI when the recorded model names no family.
func familyOfRecord(wsRoot string, b BlockRecord) string {
	if f := FamilyForModel(b.Model); f != "" {
		return f
	}
	return FamilyForBin(RoleCLI(wsRoot, b.Role))
}

// CheckReviewsFamily refuses a reviewer that shares a family with a role it
// reviews and that this run already dispatched. Unknown families never refuse:
// only a proved same-family pairing blocks the dispatch (#7).
func CheckReviewsFamily(wsRoot string, blocks []BlockRecord, role, command string, reviews []string) error {
	if len(reviews) == 0 {
		return nil
	}
	reviewer := FamilyOf(command)
	if reviewer == "" {
		return nil
	}
	for _, b := range blocks {
		if !slices.Contains(reviews, b.Role) {
			continue
		}
		writer := familyOfRecord(wsRoot, b)
		if writer != "" && writer == reviewer {
			return fmt.Errorf("role %s reviews %s, but both resolve to the %s family (%s ran %s, %s runs %s): a reviewer must not share the writer's family; dispatch it on another family's CLI or model", role, b.Role, reviewer, b.Role, b.Model, role, ModelOf(command))
		}
	}
	return nil
}

// checkModelForBin refuses a model its template's CLI cannot run: swapping the
// `--model` value does not swap the CLI, so a gpt model on a claude template only
// fails later, in a rex block nobody is watching.
func checkModelForBin(bin, model string) error {
	binFamily, modelFamily := FamilyForBin(filepath.Base(bin)), FamilyForModel(model)
	if binFamily == "" || modelFamily == "" || binFamily == modelFamily {
		return nil
	}
	return fmt.Errorf("%s cannot run %s (a %s model): the template's CLI does not switch with --model; give the role a template for that CLI", filepath.Base(bin), model, modelFamily)
}

// WithModel replaces the `--model` argument in command with model.
func WithModel(command, model string) (string, error) {
	shell, _, words, err := splitLaunchCommand(command)
	if err != nil {
		return "", err
	}
	if len(words) > 0 {
		if err := checkModelForBin(words[0], model); err != nil {
			return "", err
		}
	}
	idx := slices.Index(words, "--model")
	if idx < 0 || idx+1 >= len(words) {
		return "", errors.New("template command has no --model to replace")
	}
	updated := slices.Clone(words)
	updated[idx+1] = model
	joined := strings.Join(updated, " ")
	if shell != "" {
		return fmt.Sprintf(`%s -c "%s"`, shell, joined), nil
	}
	return joined, nil
}
