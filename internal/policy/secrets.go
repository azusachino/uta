package policy

import (
	"encoding/base64"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
)

// Finding is one secret-scan hit. It names the rule, file and line, never the
// secret value.
type Finding struct {
	Rule string `json:"rule"`
	File string `json:"file"`
	Line int    `json:"line"`
}

// secretPattern is the shape of a well-known token.
type secretPattern struct {
	rule string
	re   *regexp.Regexp
}

var secretPatterns = []secretPattern{
	{"github-token", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}|\bgh[pousr]_[A-Za-z0-9]{36,}`)},
	{"sk-key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`)},
	{"private-key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)},
	{"telegram-bot-token", regexp.MustCompile(`\b\d{8,10}:[A-Za-z0-9_-]{35}\b`)},
}

// hunkHeader matches "@@ -a[,b] +c[,d] @@". An omitted count means 1.
var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// secretNeedle is one encoded form of a known secret that the scan looks for.
type secretNeedle struct {
	rule string
	text string
}

// ScanDiff scans the added lines of a unified diff, such as
// `git log -p origin/<base>..HEAD`, for well-known secret patterns and for the
// literal, hex and base64 forms of each knownSecrets value. Every secret that a
// range introduces appears on an added line, so removed lines are not scanned.
func ScanDiff(diff string, knownSecrets []string) []Finding {
	needles := knownSecretNeedles(knownSecrets)
	var findings []Finding
	var file string
	var oldLeft, newLeft, newLine int
	for _, text := range strings.Split(diff, "\n") {
		if oldLeft > 0 || newLeft > 0 {
			// Inside a hunk a "+++ " line is content, so the counts decide, not the prefix.
			switch {
			case strings.HasPrefix(text, "+"):
				newLeft--
				newLine++
				findings = append(findings, scanLine(text[1:], file, newLine, needles)...)
			case strings.HasPrefix(text, "-"):
				oldLeft--
			case strings.HasPrefix(text, `\`):
				// "\ No newline at end of file" belongs to no side.
			default:
				oldLeft--
				newLeft--
				newLine++
			}
			continue
		}
		if m := hunkHeader.FindStringSubmatch(text); m != nil {
			oldLeft = hunkCount(m[1])
			newLine, _ = strconv.Atoi(m[2])
			newLine--
			newLeft = hunkCount(m[3])
			continue
		}
		if name, ok := strings.CutPrefix(text, "+++ "); ok {
			file = strings.TrimPrefix(name, "b/")
		}
	}
	return findings
}

func hunkCount(s string) int {
	if s == "" {
		return 1
	}
	n, _ := strconv.Atoi(s)
	return n
}

// scanLine reports each rule that content matches, once per rule.
func scanLine(content, file string, line int, needles []secretNeedle) []Finding {
	seen := map[string]bool{}
	var out []Finding
	add := func(rule string) {
		if !seen[rule] {
			seen[rule] = true
			out = append(out, Finding{Rule: rule, File: file, Line: line})
		}
	}
	for _, p := range secretPatterns {
		if p.re.MatchString(content) {
			add(p.rule)
		}
	}
	for _, n := range needles {
		if strings.Contains(content, n.text) {
			add(n.rule)
		}
	}
	return out
}

// knownSecretNeedles returns the literal, hex and base64 forms of each secret.
// Empty secrets are skipped, since an empty needle matches every line.
func knownSecretNeedles(secrets []string) []secretNeedle {
	var out []secretNeedle
	for _, s := range secrets {
		if s == "" {
			continue
		}
		lower := hex.EncodeToString([]byte(s))
		out = append(out,
			secretNeedle{"known-secret-literal", s},
			secretNeedle{"known-secret-hex", lower},
			secretNeedle{"known-secret-hex", strings.ToUpper(lower)},
		)
		for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
			// The secret can start at any offset within a 3-byte group of a larger
			// blob, so prefix k zero bytes (k = 0..2) to put it at group offset k.
			// The first ceil(8k/6) chars encode the prefix, and the last char can
			// depend on bytes after the secret, so both are dropped.
			for k := range 3 {
				raw := enc.EncodeToString(append(make([]byte, k), s...))
				cut := (8*k + 5) / 6
				if len(raw) <= cut+1 {
					continue
				}
				out = append(out, secretNeedle{"known-secret-base64", raw[cut : len(raw)-1]})
			}
		}
	}
	return out
}
