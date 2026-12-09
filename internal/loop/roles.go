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
type Template struct {
	Command string
	Block   string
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
	return Template{
		Command: cmd,
		Block:   block,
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

// WithModel replaces the `--model` argument in command with model.
func WithModel(command, model string) (string, error) {
	shell, _, words, err := splitLaunchCommand(command)
	if err != nil {
		return "", err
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
