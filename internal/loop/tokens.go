package loop

import (
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	agyTokensRe    = regexp.MustCompile(`(\d[\d,]*(?:\.\d+)?[kKmM]?)\s+in\s*[·•|/,-]?\s*(\d[\d,]*(?:\.\d+)?[kKmM]?)\s+out`)
	claudeTokensRe = regexp.MustCompile(`(?m)(?:^|[\s·•|│┃║↓↑])(\d[\d,]*(?:\.\d+)?[kKmM]?)\s+tokens(?:\s*[·•|│┃║]|\s*$)`)
	piTokensRe     = regexp.MustCompile(`↑\s*(\d[\d,]*(?:\.\d+)?[kKmM]?)\s+↓\s*(\d[\d,]*(?:\.\d+)?[kKmM]?)`)
)

func parseTokenNumber(raw string) (int, bool) {
	s := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	if s == "" {
		return 0, false
	}
	mult := 1.0
	last := s[len(s)-1]
	switch last {
	case 'k', 'K':
		mult = 1000
		s = s[:len(s)-1]
	case 'm', 'M':
		mult = 1_000_000
		s = s[:len(s)-1]
	}
	val, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0, false
	}
	return int(math.Round(val * mult)), true
}

func lastPairMatch(screen string, re *regexp.Regexp) (idx int, in, out *int, ok bool) {
	indices := re.FindAllStringSubmatchIndex(screen, -1)
	for i := len(indices) - 1; i >= 0; i-- {
		m := indices[i]
		inVal, okIn := parseTokenNumber(screen[m[2]:m[3]])
		outVal, okOut := parseTokenNumber(screen[m[4]:m[5]])
		if okIn && okOut {
			return m[0], &inVal, &outVal, true
		}
	}
	return -1, nil, nil, false
}

// ParseAgyTokens extracts (in, out, true) from an agy status line (`51,997 in · 5,010 out`).
// Status lines without in/out counts (such as `2% used · 20.3K used · 1`) return (nil, nil, false).
func ParseAgyTokens(screen string) (in, out *int, found bool) {
	_, in, out, found = lastPairMatch(screen, agyTokensRe)
	return in, out, found
}

// ParsePiTokens extracts (in, out, true) from a pi status bar (`↑32k ↓7.3k`).
func ParsePiTokens(screen string) (in, out *int, found bool) {
	_, in, out, found = lastPairMatch(screen, piTokensRe)
	return in, out, found
}

// ParseClaudeTokens extracts (in, nil, true) from a Claude Code turn summary (`28446 tokens`).
// Output tokens are not reported separately by Claude Code, so out is nil rather than an invented zero.
func ParseClaudeTokens(screen string) (in, out *int, found bool) {
	indices := claudeTokensRe.FindAllStringSubmatchIndex(screen, -1)
	for i := len(indices) - 1; i >= 0; i-- {
		m := indices[i]
		val, ok := parseTokenNumber(screen[m[2]:m[3]])
		if ok {
			return &val, nil, true
		}
	}
	return nil, nil, false
}

// ParseAgentTokens parses screen token counts for agent ("agy", "claude", "pi"), or tries all
// known shapes when agent is empty. Returns (nil, nil, false) when no usage line is present.
func ParseAgentTokens(agent, screen string) (in, out *int, found bool) {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "agy":
		return ParseAgyTokens(screen)
	case "claude":
		return ParseClaudeTokens(screen)
	case "pi":
		return ParsePiTokens(screen)
	case "":
		bestIdx := -1
		var bestIn, bestOut *int
		for _, re := range []*regexp.Regexp{agyTokensRe, piTokensRe} {
			if idx, pIn, pOut, ok := lastPairMatch(screen, re); ok && idx > bestIdx {
				bestIdx = idx
				bestIn, bestOut = pIn, pOut
			}
		}
		indices := claudeTokensRe.FindAllStringSubmatchIndex(screen, -1)
		for i := len(indices) - 1; i >= 0; i-- {
			m := indices[i]
			if m[0] <= bestIdx {
				break
			}
			if val, ok := parseTokenNumber(screen[m[2]:m[3]]); ok {
				bestIdx = m[0]
				bestIn = &val
				bestOut = nil
				break
			}
		}
		if bestIdx < 0 {
			return nil, nil, false
		}
		return bestIn, bestOut, true
	default:
		return nil, nil, false
	}
}

// ParseTokens extracts (in, out, true) from an agy, pi, or claude status line.
// When multiple matches appear on screen, the last match wins.
func ParseTokens(screen string) (in, out int, ok bool) {
	pIn, pOut, found := ParseAgentTokens("", screen)
	if !found {
		return 0, 0, false
	}
	var inVal, outVal int
	if pIn != nil {
		inVal = *pIn
	}
	if pOut != nil {
		outVal = *pOut
	}
	return inVal, outVal, true
}

func sameOrResolvedDir(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	ra, errA := filepath.EvalSymlinks(ca)
	rb, errB := filepath.EvalSymlinks(cb)
	return errA == nil && errB == nil && ra == rb
}

// IsTrustDialog reports whether screen shows cli's ("agy" or "claude") folder-trust dialog
// for a directory listed in trustedDirs.
func IsTrustDialog(cli, screen, cwd string, trustedDirs []string) bool {
	if len(trustedDirs) == 0 {
		return false
	}
	dirTrusted := false
	for _, d := range trustedDirs {
		if cwd != "" && sameOrResolvedDir(cwd, d) {
			dirTrusted = true
			break
		}
	}
	if !dirTrusted {
		return false
	}
	return IsFolderTrustDialog(cli, screen)
}

// IsFolderTrustDialog reports whether screen shows cli's ("agy" or "claude") folder-trust
// dialog, whatever directories are trusted. It is what a fresh agent shows before it reports
// any program status.
func IsFolderTrustDialog(cli, screen string) bool {
	if cli != "agy" && cli != "claude" {
		return false
	}

	lower := strings.ToLower(screen)
	hasPrompt := strings.Contains(lower, "do you trust") ||
		strings.Contains(lower, "project you created") ||
		strings.Contains(lower, "trust the files") ||
		strings.Contains(lower, "trust this folder") ||
		strings.Contains(lower, "trust this workspace")
	if !hasPrompt {
		return false
	}

	switch cli {
	case "claude":
		return strings.Contains(lower, "yes,") ||
			strings.Contains(lower, "no, exit") ||
			strings.Contains(lower, "no, i'll exit") ||
			strings.Contains(lower, "enter to confirm")
	case "agy":
		return strings.Contains(lower, "yes") ||
			strings.Contains(lower, "confirm") ||
			strings.Contains(lower, "no")
	default:
		return false
	}
}
