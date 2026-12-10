package loop

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// BlockKind identifies a strict fenced block type.
type BlockKind string

const (
	BlockScope   BlockKind = "scope"
	BlockReceipt BlockKind = "receipt"
	BlockReport  BlockKind = "report"
	BlockReview  BlockKind = "review"
)

var (
	placeholderRe      = regexp.MustCompile(`<paths, one line>|<full (?:40-hex |commit )?sha|done \| progress|PASS \| FAIL|APPROVE \| REQUEST_CHANGES|<path>:<line>`)
	receiptPathRe      = regexp.MustCompile(`^(?:[●⏺]\s*)?RECEIPT:\s*(.*)$`)
	pathFragmentRe     = regexp.MustCompile(`^[~.\w@+%/-]+$`)
	stripLeftBorderRe  = regexp.MustCompile(`^\s*[│┃║|]\s?`)
	stripRightBorderRe = regexp.MustCompile(`\s*[│┃║]\s*$`)
	boxRuleOnlyRe      = regexp.MustCompile(`^[\s─━═╭╮╰╯┌┐└┘├┤┬┴┼-]*$`)
	fenceOpenRe        = regexp.MustCompile("^```(.*)$")
	fenceCloseRe       = regexp.MustCompile("^```[ \t]*$")
	screenFenceOpenRe  = regexp.MustCompile(`^(\s*)` + "```" + `(receipt|report|review)[ \t]*$`)
	screenFenceCloseRe = regexp.MustCompile(`^\s*` + "```" + `[ \t]*$`)
	screenBlockKeyRe   = regexp.MustCompile(`^(?:changed|checks|commit|verdict|next|ask|checked-at|findings|not-checked|finding|decision|head|gates|merged|comment-url):`)
	placeholderAngleRe = regexp.MustCompile(`^<.+>$`)
)

// ReceiptPointer represents a RECEIPT: <path> pointer found on a terminal screen.
type ReceiptPointer struct {
	Path    string
	Missing bool
	// Unresolved marks a relative pointer whose pane directory is unknown. It is
	// never resolved against the caller's own directory: that reads a same-named
	// file from the wrong checkout.
	Unresolved bool
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Split(s, "\n")
}

func plain(line string) string {
	stripped := stripLeftBorderRe.ReplaceAllString(line, "")
	stripped = stripRightBorderRe.ReplaceAllString(stripped, "")
	if boxRuleOnlyRe.MatchString(stripped) {
		return ""
	}
	return stripped
}

func stripPointerQuotes(s string) string {
	s = strings.NewReplacer("`", "", "\"", "", "'", "").Replace(s)
	return strings.TrimSpace(s)
}

func pointerCandidates(screen string) []string {
	rawLines := splitLines(screen)
	plainLines := make([]string, len(rawLines))
	for i, l := range rawLines {
		plainLines[i] = plain(l)
	}
	for i := len(plainLines) - 1; i >= 0; i-- {
		match := receiptPathRe.FindStringSubmatch(strings.TrimSpace(plainLines[i]))
		if match == nil {
			continue
		}
		first := stripPointerQuotes(match[1])
		start := i + 1
		if first == "" && start < len(plainLines) {
			// A bare `RECEIPT:` whose whole path wrapped onto the lines below.
			if next := stripPointerQuotes(plainLines[start]); strings.Contains(next, "/") && pathFragmentRe.MatchString(next) {
				first = next
				start++
			}
		}
		if first == "" || placeholderAngleRe.MatchString(first) {
			continue
		}
		candidates := []string{first}
		for j := start; j < len(plainLines); j++ {
			next := stripPointerQuotes(plainLines[j])
			if next == "" || !pathFragmentRe.MatchString(next) {
				break
			}
			candidates = append(candidates, candidates[len(candidates)-1]+next)
		}
		return candidates
	}
	return nil
}

// ResolveReceipt resolves the last RECEIPT: <path> pointer on screen against cwd.
func ResolveReceipt(screen, cwd string, exists func(string) bool) *ReceiptPointer {
	if exists == nil {
		exists = func(string) bool { return false }
	}
	rawCandidates := pointerCandidates(screen)
	if len(rawCandidates) == 0 {
		return nil
	}
	home, _ := os.UserHomeDir()
	candidates := make([]string, len(rawCandidates))
	for i, raw := range rawCandidates {
		expanded := raw
		if strings.HasPrefix(raw, "~/") && home != "" {
			expanded = filepath.Join(home, raw[2:])
		} else if raw == "~" && home != "" {
			expanded = home
		}
		switch {
		case filepath.IsAbs(expanded):
			candidates[i] = filepath.Clean(expanded)
		case cwd == "":
			candidates[i] = expanded
		default:
			candidates[i] = filepath.Join(cwd, expanded)
		}
	}
	unresolved := cwd == ""
	for _, cand := range candidates {
		if !filepath.IsAbs(cand) {
			// A relative candidate with no pane directory decides nothing, not even
			// whether the file exists: the stat would run in the lead's checkout.
			return &ReceiptPointer{Path: cand, Missing: true, Unresolved: unresolved}
		}
		if exists(cand) {
			return &ReceiptPointer{Path: cand, Missing: false}
		}
	}
	return &ReceiptPointer{Path: candidates[0], Missing: true}
}

// FindFencedBlocks locates all closed fenced blocks of kind and reports whether an opening fence of kind was left unclosed.
func FindFencedBlocks(text string, kind BlockKind) (blocks [][]string, unclosed bool) {
	lines := splitLines(text)
	inFence := false
	recording := false
	var current []string
	for _, line := range lines {
		if !inFence {
			if open := fenceOpenRe.FindStringSubmatch(line); open != nil {
				inFence = true
				recording = strings.TrimSpace(open[1]) == string(kind)
				current = nil
			}
			continue
		}
		if fenceCloseRe.MatchString(line) {
			if recording {
				blocks = append(blocks, current)
			}
			inFence = false
			recording = false
			current = nil
			continue
		}
		if recording {
			current = append(current, line)
		}
	}
	return blocks, inFence && recording
}

// HasFencedBlock reports whether text contains any closed or unclosed fenced block of kind.
func HasFencedBlock(text string, kind BlockKind) bool {
	if doc, isJSON := jsonBlock(text); isJSON {
		return doc.errMsg == "" && doc.kind == kind
	}
	blocks, unclosed := FindFencedBlocks(text, kind)
	return len(blocks) > 0 || unclosed
}

// block is one strict fenced block: the lines to validate and, when the block was written as
// JSON, the checks that document already carries as entries.
type block struct {
	lines     []string
	checks    []CheckEntry
	hasChecks bool
	checkErrs []string
}

// extractBlock extracts the single closed block of kind. A JSON document is rendered as the
// strict lines of the same kind, keeping its checks as the entries it spells out.
func extractBlock(text string, kind BlockKind) (blk block, raw, code, errMsg string) {
	if doc, isJSON := jsonBlock(text); isJSON {
		if doc.errMsg != "" {
			return block{}, "", CodeBlockMissing, doc.errMsg
		}
		if doc.kind != kind {
			return block{}, "", CodeBlockMissing, fmt.Sprintf("%s: missing %s (JSON kind is %q)", CodeBlockMissing, kind, doc.kind)
		}
		blk = block{lines: doc.lines, checks: doc.checks, hasChecks: doc.hasChecks, checkErrs: doc.checkErrs}
		return blk, fencedFromJSON(kind, doc.lines), "", ""
	}
	blocks, unclosed := FindFencedBlocks(text, kind)
	if unclosed {
		return block{}, "", CodeBlockMissing, fmt.Sprintf("%s: unclosed ```%s block", CodeBlockMissing, kind)
	}
	if len(blocks) == 0 {
		return block{}, "", CodeBlockMissing, fmt.Sprintf("%s: missing ```%s block", CodeBlockMissing, kind)
	}
	if len(blocks) > 1 {
		return block{}, "", CodeBlockDuplicate, fmt.Sprintf("%s: expected exactly one ```%s block (found %d)", CodeBlockDuplicate, kind, len(blocks))
	}
	blk = block{lines: blocks[0]}
	return blk, fmt.Sprintf("```%s\n%s\n```\n", kind, strings.Join(blocks[0], "\n")), "", ""
}

// ExtractFencedBlock extracts the single closed fenced block of kind, or returns a check:block-* error.
func ExtractFencedBlock(text string, kind BlockKind) (lines []string, raw, code, errMsg string) {
	blk, raw, code, errMsg := extractBlock(text, kind)
	return blk.lines, raw, code, errMsg
}

// ExtractBlockFromFile extracts the single ```receipt, ```report, or ```review block from text.
func ExtractBlockFromFile(text string) (string, bool) {
	if doc, isJSON := jsonBlock(text); isJSON {
		if doc.errMsg != "" {
			return "", false
		}
		return fencedFromJSON(doc.kind, doc.lines), true
	}
	var foundKind BlockKind
	var foundLines []string
	total := 0
	for _, kind := range []BlockKind{BlockReceipt, BlockReport, BlockReview} {
		blocks, unclosed := FindFencedBlocks(text, kind)
		if unclosed {
			return "", false
		}
		total += len(blocks)
		if len(blocks) == 1 {
			foundKind = kind
			foundLines = blocks[0]
		}
	}
	if total != 1 {
		return "", false
	}
	return fmt.Sprintf("```%s\n%s\n```\n", foundKind, strings.Join(foundLines, "\n")), true
}

// ExtractReceipt returns the last closed ```receipt, ```report, or ```review block on a TUI screen.
func ExtractReceipt(screen string) (string, bool) {
	rawLines := splitLines(screen)
	var candidates []string
	var activeKind string
	var activeIndent string
	var blockLines []string

	for _, rawLine := range rawLines {
		line := plain(rawLine)
		if activeKind == "" {
			if open := screenFenceOpenRe.FindStringSubmatch(line); open != nil {
				activeIndent = open[1]
				activeKind = open[2]
				blockLines = nil
			}
			continue
		}
		if screenFenceCloseRe.MatchString(line) {
			var joined []string
			for _, l := range blockLines {
				trimmedEnd := strings.TrimRight(l, " \t\r")
				if trimmedEnd == "" {
					continue
				}
				if screenBlockKeyRe.MatchString(trimmedEnd) || len(joined) == 0 {
					joined = append(joined, trimmedEnd)
				} else {
					joined[len(joined)-1] += " " + strings.TrimSpace(trimmedEnd)
				}
			}
			body := strings.Join(joined, "\n")
			if body != "" && !placeholderRe.MatchString(body) {
				candidates = append(candidates, fmt.Sprintf("```%s\n%s\n```\n", activeKind, body))
			}
			activeKind = ""
			activeIndent = ""
			blockLines = nil
			continue
		}
		deindented := line
		if activeIndent != "" && strings.HasPrefix(line, activeIndent) {
			deindented = line[len(activeIndent):]
		}
		blockLines = append(blockLines, deindented)
	}
	if len(candidates) == 0 {
		return "", false
	}
	return candidates[len(candidates)-1], true
}
