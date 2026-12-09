package loop

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// BriefScope holds the parsed ```scope block from a lane brief.
type BriefScope struct {
	BaseCommit  string
	Owns        []string
	DoNotTouch  []string
	ParseErrors []string
}

var (
	noneOrDashRe   = regexp.MustCompile(`(?i)^(?:none|-)$`)
	badGlobCharsRe = regexp.MustCompile("[<>`\\s]")
)

func parseStrictGlobs(key, raw string, allowNone bool) ([]string, string) {
	if allowNone && raw == "none" {
		return []string{}, ""
	}
	parts := strings.Split(raw, ",")
	globs := make([]string, 0, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			return nil, fmt.Sprintf("%s: empty glob entry in '%s'", CodeBlockValue, key)
		}
		if noneOrDashRe.MatchString(token) {
			return nil, fmt.Sprintf("%s: '%s' cannot contain '%s' as a glob", CodeBlockValue, key, token)
		}
		if badGlobCharsRe.MatchString(token) {
			return nil, fmt.Sprintf("%s: malformed glob '%s' in '%s'", CodeBlockValue, token, key)
		}
		normalized := strings.TrimPrefix(token, "./")
		if normalized == "" {
			return nil, fmt.Sprintf("%s: malformed glob '%s' in '%s'", CodeBlockValue, token, key)
		}
		globs = append(globs, normalized)
	}
	if len(globs) == 0 {
		return nil, fmt.Sprintf("%s: '%s' must list at least one glob", CodeBlockValue, key)
	}
	return globs, ""
}

// ParseBriefScope parses the strict ```scope block from a lane brief; prose outside is ignored.
func ParseBriefScope(text string) BriefScope {
	lines, _, _, errMsg := ExtractFencedBlock(text, BlockScope)
	if errMsg != "" {
		return BriefScope{
			Owns:        []string{},
			DoNotTouch:  []string{},
			ParseErrors: []string{errMsg},
		}
	}
	values, _, parseErrors := parseStrictLines(BlockScope, lines, []string{"base", "owns", "deny"}, nil, "")
	scope := BriefScope{
		Owns:       []string{},
		DoNotTouch: []string{},
	}

	if baseRaw := values["base"]; baseRaw != "" {
		if !fullSHARe.MatchString(baseRaw) {
			parseErrors = append(parseErrors, fmt.Sprintf("%s: 'base' must be a full commit sha (40 or 64 hex) (got '%s')", CodeBlockValue, baseRaw))
		} else {
			scope.BaseCommit = baseRaw
		}
	}
	if ownsRaw := values["owns"]; ownsRaw != "" {
		globs, err := parseStrictGlobs("owns", ownsRaw, false)
		if err != "" {
			parseErrors = append(parseErrors, err)
		} else {
			scope.Owns = globs
		}
	}
	if denyRaw := values["deny"]; denyRaw != "" {
		globs, err := parseStrictGlobs("deny", denyRaw, true)
		if err != "" {
			parseErrors = append(parseErrors, err)
		} else {
			scope.DoNotTouch = globs
		}
	}
	if len(parseErrors) > 0 {
		scope.ParseErrors = parseErrors
	}
	return scope
}

// MatchesScopeRule reports whether a repo-relative filePath matches a file, directory prefix, or glob (*, **).
func MatchesScopeRule(filePath, rule string) bool {
	normalizedPath := strings.TrimRight(strings.TrimPrefix(filePath, "./"), "/")
	normalizedRule := strings.TrimRight(strings.TrimPrefix(rule, "./"), "/")
	if normalizedRule == "" {
		return false
	}
	if !strings.ContainsAny(normalizedRule, "*?[{\\") {
		return normalizedPath == normalizedRule || strings.HasPrefix(normalizedPath, normalizedRule+"/")
	}
	matched, err := doublestar.Match(normalizedRule, normalizedPath)
	if err != nil {
		return false
	}
	return matched
}
