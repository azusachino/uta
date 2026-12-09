package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/sys"
)

var (
	selfClosingComponentRE = regexp.MustCompile(`<([A-Z][A-Za-z]*)\b[^>\x60]*?/>`)
	isoPrefixRE            = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-`)
	kebabRE                = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	localDatetimeRE        = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$`)
	legacyLocalDatetimeRE  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$`)
	datetimePartsRE        = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})$`)

	calloutFenceRE    = regexp.MustCompile(`^:::(\w+)`)
	legacyCalloutRE   = regexp.MustCompile(`^>\s*\[!(\w+)\](?:\s+(.*))?$`)
	indexRowDateRE    = regexp.MustCompile(`(?m)^\|\s*(\d{4}-\d{2}-\d{2})\s*\|`)
	wikilinkRE        = regexp.MustCompile(`\[\[\s*([^\[\]|]+?)\s*(?:\|\s*([^\[\]]+?)\s*)?\]\]`)
	codeFenceRE       = regexp.MustCompile("^\\s*(`{3,}|~{3,})(.*)$")
	makeTargetLineRE  = regexp.MustCompile(`^([A-Za-z0-9][\w.-]*(?:[ \t]+[A-Za-z0-9][\w.-]*)*)[ \t]*:`)
	makeIncludeLineRE = regexp.MustCompile(`^(-?)include[ \t]+(.+?)[ \t]*$`)
	makeCommandRE     = regexp.MustCompile(`(?:^|[\s;&|(])make[ \t]+([A-Za-z][\w.-]*)`)
	toolPathRE        = regexp.MustCompile(`tools/[\w./-]*\.[a-z]+\b`)
	canonTagSpacesRE  = regexp.MustCompile(`[\s_-]+`)
)

var shellFences = toSet([]string{"", "bash", "sh", "shell", "console", "fish", "zsh"})

// CheckEnv provides runtime dependencies needed during KB validation and fixing.
type CheckEnv struct {
	Root    string
	DocsDir string
	Tags    map[string]bool
	Now     time.Time
	Runner  sys.Runner
}

func splitDocLines(text string) []string {
	lines := splitCRLF(text)
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// proseOnly blanks out fenced and inline code with spaces, keeping newline
// positions intact so line numbers match the original body.
func proseOnly(body string) string {
	b := []byte(body)
	// Pass 1: blank fenced code blocks matching /^(```|~~~).*?^\1[^\n]*$/gms.
	i := 0
	for i < len(b) {
		atLineStart := i == 0 || b[i-1] == '\n'
		if atLineStart && (bytes.HasPrefix(b[i:], []byte("```")) || bytes.HasPrefix(b[i:], []byte("~~~"))) {
			token := b[i : i+3]
			if closeEnd, ok := findClosingFenceLineEnd(b, i+3, token); ok {
				for k := i; k < closeEnd; k++ {
					if b[k] != '\n' {
						b[k] = ' '
					}
				}
				i = closeEnd
				continue
			}
		}
		i++
	}
	// Pass 2: blank inline code matching /`[^`\n]*`/g.
	for idx := 0; idx < len(b); idx++ {
		if b[idx] != '`' {
			continue
		}
		end := idx + 1
		for end < len(b) && b[end] != '`' && b[end] != '\n' {
			end++
		}
		if end < len(b) && b[end] == '`' {
			for k := idx; k <= end; k++ {
				b[k] = ' '
			}
			idx = end
		}
	}
	return string(b)
}

func findClosingFenceLineEnd(b []byte, from int, token []byte) (int, bool) {
	for j := from; j < len(b); j++ {
		if b[j-1] == '\n' && bytes.HasPrefix(b[j:], token) {
			end := j + len(token)
			for end < len(b) && b[end] != '\n' {
				end++
			}
			return end, true
		}
	}
	return 0, false
}

func parseLocalDatetime(value string) (string, bool) {
	m := datetimePartsRE.FindStringSubmatch(value)
	if m == nil {
		return "", false
	}
	year, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	day, _ := strconv.Atoi(m[3])
	hour, _ := strconv.Atoi(m[4])
	minute, _ := strconv.Atoi(m[5])
	if month < 1 || month > 12 || hour > 23 || minute > 59 {
		return "", false
	}
	t := time.Date(year, time.Month(month), day, hour, minute, 0, 0, time.UTC)
	if t.Year() != year || int(t.Month()) != month || t.Day() != day || t.Hour() != hour || t.Minute() != minute {
		return "", false
	}
	return fmt.Sprintf("%s-%s-%sT%s:%s", m[1], m[2], m[3], m[4], m[5]), true
}

func gitDate(runner sys.Runner, root, filePath string, first bool) string {
	if runner == nil {
		return ""
	}
	res, err := runner.Run(context.Background(), sys.Cmd{
		Name: "git",
		Args: []string{"log", "--format=%ad", "--date=format-local:%Y-%m-%dT%H:%M", "--", filePath},
		Dir:  root,
	})
	if err != nil {
		return ""
	}
	var dates []string
	for _, ln := range strings.Split(res.Stdout, "\n") {
		if strings.TrimSpace(ln) != "" {
			dates = append(dates, ln)
		}
	}
	if len(dates) == 0 {
		return ""
	}
	if first {
		return dates[len(dates)-1]
	}
	return dates[0]
}

// canonTag normalizes a tag string into lowercase kebab-case.
func canonTag(tag string) string {
	s := strings.TrimSpace(strings.ToLower(tag))
	s = canonTagSpacesRE.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

// checkDoc validates (and optionally mutates in place to fix) a single Doc.
func checkDoc(doc *Doc, fix bool, cenv CheckEnv) (errors, warns []string, changed bool) {
	if !doc.HadFrontmatter {
		if !fix {
			errors = append(errors, "no frontmatter")
		} else {
			ext := filepath.Ext(doc.Path)
			stem := strings.TrimSuffix(filepath.Base(doc.Path), ext)
			heading := strings.ReplaceAll(stem, "-", " ")
			for _, ln := range splitDocLines(doc.Body) {
				if strings.HasPrefix(ln, "# ") {
					heading = strings.TrimSpace(ln[2:])
					break
				}
			}
			created := gitDate(cenv.Runner, cenv.Root, doc.Path, true)
			if created == "" {
				created = "1970-01-01T00:00"
			}
			modified := gitDate(cenv.Runner, cenv.Root, doc.Path, false)
			if modified == "" {
				modified = created
			}
			section := sectionOf(cenv.DocsDir, doc.Path)
			defaultType := dirType[section]
			if defaultType == "" {
				defaultType = "documentation"
			}
			doc.Meta = map[string]MetaValue{
				"title":    heading,
				"created":  created,
				"modified": modified,
				"type":     defaultType,
				"status":   "maintained",
				"maturity": "stable",
				"tags":     []string{defaultType},
			}
			doc.Order = slices.Clone(RequiredKeys)
			doc.HadFrontmatter = true
			changed = true
			warns = append(warns, "frontmatter added -- review title and tags")
		}
	}

	for _, key := range RequiredKeys {
		if _, ok := doc.Meta[key]; !ok {
			errors = append(errors, "missing required key: "+key)
		}
	}

	now := formatTokyoLocal(cenv.Now)
	for _, key := range []string{"created", "modified"} {
		val, ok := doc.Meta[key].(string)
		if ok && localDatetimeRE.MatchString(val) {
			if parsed, valid := parseLocalDatetime(val); valid && parsed == val {
				if val > now {
					errors = append(errors, fmt.Sprintf("%s %s is in the future (Asia/Tokyo time)", key, val))
				}
				continue
			}
		}
		if fix && ok && legacyLocalDatetimeRE.MatchString(val) {
			if converted, valid := parseLocalDatetime(val); valid {
				doc.Meta[key] = converted
				changed = true
				continue
			}
		}
		errors = append(errors, fmt.Sprintf("%s must be a valid local ISO 8601 timestamp in YYYY-MM-DDTHH:mm form", key))
	}

	docType, hasDocType := doc.Meta["type"].(string)
	if docType != "index" {
		if _, hasDiataxis := doc.Meta["diataxis"]; !hasDiataxis {
			if fix {
				def := typeDiataxis[docType]
				if def == "" {
					def = "explanation"
				}
				doc.Meta["diataxis"] = def
				if !slices.Contains(doc.Order, "diataxis") {
					doc.Order = append(doc.Order, "diataxis")
				}
				changed = true
				warns = append(warns, fmt.Sprintf("diataxis added by default (%s) -- review", def))
			} else {
				errors = append(errors, "missing required key: diataxis (required except for type: index)")
			}
		}
	}

	enumChecks := []struct {
		key     string
		allowed map[string]bool
	}{
		{"type", ValidTypes},
		{"status", ValidStatuses},
		{"maturity", ValidMaturities},
		{"diataxis", ValidDiataxis},
	}
	for _, ec := range enumChecks {
		if val, ok := doc.Meta[ec.key].(string); ok && !ec.allowed[val] {
			errors = append(errors, fmt.Sprintf("%s: '%s' not one of [%s]", ec.key, val, formatSortedSet(ec.allowed)))
		}
	}

	if rawTags, hasTags := doc.Meta["tags"]; hasTags {
		if tags, isSeq := rawTags.([]string); isSeq {
			deduped := make([]string, 0, len(tags))
			seenTag := make(map[string]bool, len(tags))
			for _, t := range tags {
				ct := canonTag(t)
				if !(hasDocType && ct == docType) && !seenTag[ct] {
					seenTag[ct] = true
					deduped = append(deduped, ct)
				}
			}
			if !slices.Equal(deduped, tags) {
				if fix {
					doc.Meta["tags"] = deduped
					changed = true
				} else {
					errors = append(errors, fmt.Sprintf(
						"tags %s -> %s (canonical spelling/dedup, never duplicate `type`)",
						jsonStringSlice(tags), jsonStringSlice(deduped),
					))
				}
			}
			if len(deduped) == 0 {
				errors = append(errors, "tags is empty -- every note needs a subject")
			}
			unknownSet := make(map[string]bool)
			for _, t := range deduped {
				if !cenv.Tags[t] {
					unknownSet[t] = true
				}
			}
			if len(unknownSet) > 0 {
				errors = append(errors, fmt.Sprintf(
					"unknown tag(s) [%s] -- add to tools/tags.toml first, never invented silently",
					formatSortedSet(unknownSet),
				))
			}
		} else {
			errors = append(errors, "tags must be a block sequence, not a scalar")
		}
	}

	stem := strings.TrimSuffix(filepath.Base(doc.Path), filepath.Ext(doc.Path))
	if reqSecs := requiredSections[docType]; len(reqSecs) > 0 && stem != "index" {
		present := make(map[string]bool)
		for _, ln := range splitDocLines(doc.Body) {
			if strings.HasPrefix(ln, "### ") {
				present[strings.ToLower(strings.TrimSpace(ln[4:]))] = true
			}
		}
		var missing []string
		for _, s := range reqSecs {
			if !present[s] {
				missing = append(missing, s)
			}
		}
		if len(missing) > 0 {
			if fix {
				stubs := make([]string, len(missing))
				for i, s := range missing {
					stubs[i] = "### " + s + "\n"
				}
				doc.Body = strings.TrimRight(doc.Body, "\n") + "\n\n" + strings.Join(stubs, "\n\n") + "\n"
				changed = true
				warns = append(warns, fmt.Sprintf("added missing section header(s): %s -- fill them in", strings.Join(missing, ", ")))
			} else {
				errors = append(errors, "missing required section(s): "+strings.Join(missing, ", "))
			}
		}
	}

	bare := isoPrefixRE.ReplaceAllString(stem, "")
	if !kebabRE.MatchString(bare) {
		errors = append(errors, "filename not lowercase kebab-case: "+stem)
	}
	section := sectionOf(cenv.DocsDir, doc.Path)
	if section != "" && datedFamilySet[section] && stem != "index" {
		if !isoPrefixRE.MatchString(stem) {
			errors = append(errors, section+" filenames must start with their ISO date")
		} else {
			date := stem[:10]
			if title, ok := doc.Meta["title"].(string); ok && !strings.HasPrefix(title, date) {
				if fix {
					doc.Meta["title"] = date + " " + title
					changed = true
				} else {
					errors = append(errors, "title must be prefixed with its ISO date: "+date)
				}
			}
		}
	}

	var unknownKeys []string
	seenUnknown := make(map[string]bool)
	for _, k := range doc.Order {
		if !frontmatterOrderSet[k] && !seenUnknown[k] {
			if _, ok := doc.Meta[k]; ok {
				seenUnknown[k] = true
				unknownKeys = append(unknownKeys, k)
			}
		}
	}
	// Include any keys in Meta that were not in Order.
	if len(doc.Meta) > len(doc.Order) {
		var extraMeta []string
		for k := range doc.Meta {
			if !frontmatterOrderSet[k] && !seenUnknown[k] {
				extraMeta = append(extraMeta, k)
			}
		}
		sort.Strings(extraMeta)
		unknownKeys = append(unknownKeys, extraMeta...)
	}
	if len(unknownKeys) > 0 {
		errors = append(errors, "unknown frontmatter key(s): "+strings.Join(unknownKeys, ", "))
	}

	canonOrd := canonicalOrder(doc)
	if doc.HadFrontmatter && !slices.Equal(doc.Order, canonOrd) {
		if fix {
			changed = true
		} else {
			errors = append(errors, "frontmatter keys not in canonical order (run `make kb-fix`)")
		}
	}

	lines := splitDocLines(doc.Body)
	sortedCallouts := formatSortedSet(validCallouts)
	for i, line := range lines {
		if legacyCalloutRE.MatchString(line) {
			if fix {
				warns = append(warns, fmt.Sprintf("line %d: converted legacy blockquote callout to ::: syntax", i+1))
			} else {
				errors = append(errors, fmt.Sprintf("line %d: legacy blockquote callout -- use ::: container syntax", i+1))
			}
			continue
		}
		m := calloutFenceRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		kind := m[1]
		lower := strings.ToLower(kind)
		if !validCallouts[lower] {
			replacement := "note"
			if lower == "abstract" {
				replacement = "info"
			}
			if fix {
				warns = append(warns, fmt.Sprintf("line %d: folded unknown callout :::%s into :::%s", i+1, kind, replacement))
			} else {
				errors = append(errors, fmt.Sprintf(
					"line %d: unknown callout type :::%s -- not one of [%s], fold it into :::%s",
					i+1, kind, sortedCallouts, replacement,
				))
			}
		} else if kind != lower {
			errors = append(errors, fmt.Sprintf("line %d: callout type must be lowercase: :::%s", i+1, kind))
		}
	}

	prose := proseOnly(doc.Body)
	for _, m := range selfClosingComponentRE.FindAllStringSubmatchIndex(prose, -1) {
		tag := prose[m[2]:m[3]]
		line := strings.Count(doc.Body[:m[0]], "\n") + 1
		errors = append(errors, fmt.Sprintf(
			"line %d: self-closing <%s /> swallows the rest of the page in Markdown -- close it explicitly: <%s ...></%s>",
			line, tag, tag, tag,
		))
	}

	if fix {
		if newBody, converted := convertLegacyCallouts(doc.Body); converted {
			doc.Body = newBody
			changed = true
			lines = splitDocLines(doc.Body)
		}
		folded := false
		for i, line := range lines {
			m := calloutFenceRE.FindStringSubmatchIndex(line)
			if m == nil {
				continue
			}
			kind := line[m[2]:m[3]]
			lower := strings.ToLower(kind)
			if validCallouts[lower] {
				continue
			}
			replacement := "note"
			if lower == "abstract" {
				replacement = "info"
			}
			lines[i] = ":::" + replacement + line[m[1]:]
			folded = true
		}
		if folded {
			suffix := ""
			if strings.HasSuffix(doc.Body, "\n") {
				suffix = "\n"
			}
			doc.Body = strings.Join(lines, "\n") + suffix
			changed = true
		}
	}

	return errors, warns, changed
}

// convertLegacyCallouts rewrites `> [!TYPE] title` blockquote callouts into
// `:::type title` container fences.
func convertLegacyCallouts(body string) (string, bool) {
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	changed := false
	i := 0

	for i < len(lines) {
		m := legacyCalloutRE.FindStringSubmatch(lines[i])
		if m == nil {
			out = append(out, lines[i])
			i++
			continue
		}
		changed = true
		kind := strings.ToLower(m[1])
		if !validCallouts[kind] {
			if kind == "abstract" {
				kind = "info"
			} else {
				kind = "note"
			}
		}
		title := strings.TrimSpace(m[2])
		if title != "" {
			out = append(out, ":::"+kind+" "+title)
		} else {
			out = append(out, ":::"+kind)
		}
		i++
		var block []string
		for i < len(lines) {
			if strings.TrimSpace(lines[i]) == "" {
				nxt := ""
				if i+1 < len(lines) {
					nxt = lines[i+1]
				}
				if strings.HasPrefix(nxt, ">") && !legacyCalloutRE.MatchString(nxt) {
					block = append(block, "")
					i++
					continue
				}
				break
			}
			if !strings.HasPrefix(lines[i], ">") || legacyCalloutRE.MatchString(lines[i]) {
				break
			}
			content := lines[i][1:]
			content = strings.TrimPrefix(content, " ")
			block = append(block, content)
			i++
		}
		for len(block) > 0 && strings.TrimSpace(block[len(block)-1]) == "" {
			block = block[:len(block)-1]
		}
		out = append(out, block...)
		out = append(out, ":::")
	}

	return strings.Join(out, "\n"), changed
}

// checkIndexCoverage verifies that dated buckets have index.md and warns on
// entries missing from their own or family index listing table.
func checkIndexCoverage(docs []*Doc, root, docsDir string) (errors, warnings []string) {
	indexBody := make(map[string]string)
	for _, d := range docs {
		if filepath.Base(d.Path) == "index.md" {
			indexBody[filepath.Dir(d.Path)] = d.Body
		}
	}

	datedBuckets := make(map[string]bool)
	for _, d := range docs {
		section := sectionOf(docsDir, d.Path)
		if filepath.Base(d.Path) != "index.md" && section != "" && datedFamilySet[section] {
			datedBuckets[filepath.Dir(d.Path)] = true
		}
	}
	missingBuckets := make([]string, 0, len(datedBuckets))
	for b := range datedBuckets {
		if _, ok := indexBody[b]; !ok {
			missingBuckets = append(missingBuckets, b)
		}
	}
	sort.Strings(missingBuckets)
	for _, bucket := range missingBuckets {
		errors = append(errors, relSlash(root, bucket)+": dated bucket has no index.md")
	}

	for _, d := range docs {
		section := sectionOf(docsDir, d.Path)
		if filepath.Base(d.Path) == "index.md" || section == "" || dirType[section] == "" {
			continue
		}
		if section == "memories" || d.Meta["status"] == "superseded" {
			continue
		}
		name := filepath.Base(d.Path)
		ownDir := filepath.Dir(d.Path)
		if ownIndex, ok := indexBody[ownDir]; ok && !strings.Contains(ownIndex, name) {
			warnings = append(warnings, fmt.Sprintf("%s: missing from %s/index.md's listing table", d.Rel, relSlash(root, ownDir)))
		}
		if datedFamilySet[section] {
			familyDir := filepath.Dir(ownDir)
			if familyIndex, ok := indexBody[familyDir]; ok && !strings.Contains(familyIndex, name) {
				warnings = append(warnings, fmt.Sprintf("%s: missing from %s/index.md's listing table", d.Rel, relSlash(root, familyDir)))
			}
		}
	}

	return errors, warnings
}

// checkIndexOrder ensures dated family index listing tables read newest-first.
func checkIndexOrder(docs []*Doc, docsDir string) []string {
	var errors []string
	for _, d := range docs {
		section := sectionOf(docsDir, d.Path)
		if filepath.Base(d.Path) != "index.md" || section == "" || !datedFamilySet[section] {
			continue
		}
		matches := indexRowDateRE.FindAllStringSubmatch(d.Body, -1)
		for i := 0; i+1 < len(matches); i++ {
			newer := matches[i][1]
			older := matches[i+1][1]
			if newer < older {
				errors = append(errors, fmt.Sprintf("%s: listing table is not newest-first (%s listed above %s)", d.Rel, newer, older))
				break
			}
		}
	}
	return errors
}

// findCodeSpans returns [start, end] byte intervals for inline code spans matching /(`+).*?\1/g.
func findCodeSpans(line string) [][2]int {
	var spans [][2]int
	pos := 0
	for pos < len(line) {
		idx := strings.IndexByte(line[pos:], '`')
		if idx == -1 {
			break
		}
		start := pos + idx
		runLen := 1
		for start+runLen < len(line) && line[start+runLen] == '`' {
			runLen++
		}
		matched := false
		for k := runLen; k >= 1; k-- {
			needle := strings.Repeat("`", k)
			closeRel := strings.Index(line[start+k:], needle)
			if closeRel != -1 {
				end := start + k + closeRel + k
				spans = append(spans, [2]int{start, end})
				pos = end
				matched = true
				break
			}
		}
		if !matched {
			pos = start + runLen
		}
	}
	return spans
}

func stripCodeSpans(line string) string {
	spans := findCodeSpans(line)
	if len(spans) == 0 {
		return line
	}
	var b strings.Builder
	b.Grow(len(line))
	last := 0
	for _, sp := range spans {
		b.WriteString(line[last:sp[0]])
		last = sp[1]
	}
	b.WriteString(line[last:])
	return b.String()
}

// unresolvedWikilinks returns unique missing wikilink stems from Markdown text nodes.
func unresolvedWikilinks(body string, targets map[string]bool) []string {
	var missing []string
	seenMissing := make(map[string]bool)
	type fenceState struct {
		ch byte
		n  int
	}
	var fence *fenceState

	for _, line := range splitDocLines(body) {
		if marker := codeFenceRE.FindStringSubmatch(line); marker != nil {
			token := marker[1]
			if fence == nil {
				fence = &fenceState{ch: token[0], n: len(token)}
			} else if token[0] == fence.ch && len(token) >= fence.n && strings.TrimSpace(marker[2]) == "" {
				fence = nil
			}
			continue
		}
		if fence != nil {
			continue
		}
		text := stripCodeSpans(line)
		for _, m := range wikilinkRE.FindAllStringSubmatch(text, -1) {
			stem := strings.TrimSpace(m[1])
			if !targets[stem] && !seenMissing[stem] {
				seenMissing[stem] = true
				missing = append(missing, stem)
			}
		}
	}
	return missing
}

func checkWikilinks(docs []*Doc, allPaths []string) []string {
	targets := make(map[string]bool, len(allPaths))
	for _, p := range allPaths {
		stem := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		if stem != "index" {
			targets[stem] = true
		}
	}
	var errors []string
	for _, doc := range docs {
		for _, stem := range unresolvedWikilinks(doc.Body, targets) {
			errors = append(errors, fmt.Sprintf("%s: unresolved wikilink [[%s]] -- no docs/**/*.md file has that stem", doc.Rel, stem))
		}
	}
	return errors
}

// makeTargets collects target names from makefile and its recursive includes.
func makeTargets(makefile string, seen map[string]bool) map[string]bool {
	if seen == nil {
		seen = make(map[string]bool)
	}
	if seen[makefile] {
		return map[string]bool{}
	}
	info, err := os.Stat(makefile)
	if err != nil || info.IsDir() {
		return map[string]bool{}
	}
	seen[makefile] = true
	data, err := os.ReadFile(makefile)
	if err != nil {
		return map[string]bool{}
	}
	targets := make(map[string]bool)
	text := string(data)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if m := makeTargetLineRE.FindStringSubmatchIndex(line); m != nil {
			// Emulate `:(?!=)` negative lookahead so `NAME := val` is not treated as a target.
			if m[1] < len(line) && line[m[1]] == '=' {
				continue
			}
			for _, t := range strings.Fields(line[m[2]:m[3]]) {
				targets[t] = true
			}
		}
		if m := makeIncludeLineRE.FindStringSubmatch(line); m != nil {
			incPath := filepath.Join(filepath.Dir(makefile), m[2])
			for t := range makeTargets(incPath, seen) {
				targets[t] = true
			}
		}
	}
	return targets
}

type mention struct {
	line  int
	value string
}

func makeMentions(body string) []mention {
	return codeMentions(body, func(text string) []string {
		matches := makeCommandRE.FindAllStringSubmatch(text, -1)
		out := make([]string, 0, len(matches))
		for _, m := range matches {
			out = append(out, m[1])
		}
		return out
	})
}

func isToolPathPrevChar(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '.' || b == '/' || b == '-'
}

func toolPathMentions(body string) []mention {
	return codeMentions(body, func(text string) []string {
		var out []string
		for _, loc := range toolPathRE.FindAllStringIndex(text, -1) {
			if loc[0] > 0 && isToolPathPrevChar(text[loc[0]-1]) {
				continue
			}
			out = append(out, text[loc[0]:loc[1]])
		}
		return out
	})
}

func codeMentions(body string, extract func(string) []string) []mention {
	var found []mention
	type fenceState struct {
		ch      byte
		n       int
		isShell bool
	}
	var fence *fenceState
	lines := splitDocLines(body)

	for idx, line := range lines {
		lineno := idx + 1
		if marker := codeFenceRE.FindStringSubmatch(line); marker != nil {
			token := marker[1]
			if fence == nil {
				info := strings.ToLower(strings.TrimSpace(marker[2]))
				fence = &fenceState{ch: token[0], n: len(token), isShell: shellFences[info]}
			} else if token[0] == fence.ch && len(token) >= fence.n && strings.TrimSpace(marker[2]) == "" {
				fence = nil
			}
			continue
		}
		if fence != nil {
			if fence.isShell {
				for _, val := range extract(line) {
					found = append(found, mention{line: lineno, value: val})
				}
			}
			continue
		}
		for _, sp := range findCodeSpans(line) {
			inner := strings.Trim(line[sp[0]:sp[1]], "`")
			for _, val := range extract(inner) {
				found = append(found, mention{line: lineno, value: val})
			}
		}
	}
	return found
}

func checkMakeTargets(docs []*Doc, targets map[string]bool, docsDir string) []string {
	var errors []string
	for _, doc := range docs {
		if isFrozen(docsDir, doc.Path) {
			continue
		}
		for _, m := range makeMentions(doc.Body) {
			if !targets[m.value] {
				line := doc.BodyLine - 1 + m.line
				errors = append(errors, fmt.Sprintf(
					"%s:%d: make %s is not a target in the Makefile or its includes",
					doc.Rel, line, m.value,
				))
			}
		}
	}
	return errors
}

func checkToolPaths(docs []*Doc, root, docsDir string) []string {
	var errors []string
	for _, doc := range docs {
		if isFrozen(docsDir, doc.Path) {
			continue
		}
		if sectionOf(docsDir, doc.Path) == "projects" || doc.Meta["status"] == "superseded" {
			continue
		}
		for _, m := range toolPathMentions(doc.Body) {
			if _, err := os.Stat(filepath.Join(root, m.value)); err != nil {
				line := doc.BodyLine - 1 + m.line
				errors = append(errors, fmt.Sprintf(
					"%s:%d: %s does not exist; name the current file or drop the path",
					doc.Rel, line, m.value,
				))
			}
		}
	}
	return errors
}

func checkLinks(docs []*Doc, allPaths []string, root, docsDir string) []string {
	var out []string
	out = append(out, checkWikilinks(docs, allPaths)...)
	out = append(out, checkMakeTargets(docs, makeTargets(filepath.Join(root, "Makefile"), nil), docsDir)...)
	out = append(out, checkToolPaths(docs, root, docsDir)...)
	return out
}

func formatSortedSet(m map[string]bool) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		keys[i] = "'" + k + "'"
	}
	return strings.Join(keys, ", ")
}

func jsonStringSlice(items []string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(items)
	return strings.TrimSuffix(buf.String(), "\n")
}

func relSlash(root, p string) string {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(rel)
}

// collectMarkdownFiles gathers all .md files under dir, skipping _-prefixed entries, sorted.
func collectMarkdownFiles(dir string) ([]string, error) {
	var out []string
	var walk func(string) error
	walk = func(d string) error {
		entries, err := os.ReadDir(d)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, "_") {
				continue
			}
			full := filepath.Join(d, name)
			if entry.IsDir() {
				if err := walk(full); err != nil {
					return err
				}
			} else if entry.Type().IsRegular() && strings.HasSuffix(name, ".md") {
				out = append(out, full)
			}
		}
		return nil
	}
	if err := walk(dir); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// runCheck executes `uta kb check` or `uta kb fix` and returns an exit error on failure.
func runCheck(env *cli.Env, fix bool, paths []string) error {
	root, err := env.Root()
	if err != nil {
		return err
	}
	docsDir := filepath.Join(root, "docs")
	tagsPath := filepath.Join(root, "tools", "tags.toml")
	tags, err := loadTags(tagsPath)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitUsage, Err: err}
	}

	allPaths, err := collectMarkdownFiles(docsDir)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}

	targets := allPaths
	if len(paths) > 0 {
		targets = make([]string, len(paths))
		for i, p := range paths {
			abs, err := filepath.Abs(p)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
			targets[i] = abs
		}
	}

	cenv := CheckEnv{
		Root:    root,
		DocsDir: docsDir,
		Tags:    tags,
		Now:     env.Clock(),
		Runner:  env.Runner,
	}

	failed := 0
	docs := make([]*Doc, 0, len(targets))
	for _, target := range targets {
		rawBytes, err := os.ReadFile(target)
		if err != nil {
			return &cli.ExitError{Code: cli.ExitFail, Err: err}
		}
		rawText := string(rawBytes)
		doc := parseDocText(root, target, rawText)
		docs = append(docs, doc)

		errs, warns, changed := checkDoc(doc, fix, cenv)
		if fix && changed {
			if err := os.WriteFile(target, []byte(renderDoc(doc)), 0o644); err != nil {
				return &cli.ExitError{Code: cli.ExitFail, Err: err}
			}
		} else if fix && doc.HadFrontmatter {
			fresh := renderDoc(doc)
			if fresh != rawText {
				if err := os.WriteFile(target, []byte(fresh), 0o644); err != nil {
					return &cli.ExitError{Code: cli.ExitFail, Err: err}
				}
				changed = true
			}
		}
		if changed {
			fmt.Fprintf(env.Stdout, "fixed  %s\n", doc.Rel)
		}
		for _, w := range warns {
			fmt.Fprintf(env.Stderr, "warn   %s: %s\n", doc.Rel, w)
		}
		for _, e := range errs {
			fmt.Fprintf(env.Stderr, "error  %s: %s\n", doc.Rel, e)
			failed++
		}
	}

	covErrs, covWarns := checkIndexCoverage(docs, root, docsDir)
	for _, w := range covWarns {
		fmt.Fprintf(env.Stderr, "warn   %s\n", w)
	}
	var crossErrs []string
	crossErrs = append(crossErrs, covErrs...)
	crossErrs = append(crossErrs, checkIndexOrder(docs, docsDir)...)
	crossErrs = append(crossErrs, checkLinks(docs, allPaths, root, docsDir)...)
	for _, e := range crossErrs {
		fmt.Fprintf(env.Stderr, "error  %s\n", e)
		failed++
	}

	if failed > 0 {
		fmt.Fprintf(env.Stderr, "\n%d convention error(s) -- run `make kb-fix`, or see docs/kb-conventions.md\n", failed)
		return &cli.ExitError{Code: cli.ExitFail}
	}
	fmt.Fprintf(env.Stdout, "kb: %d document(s) conform\n", len(targets))
	return nil
}
