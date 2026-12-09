package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/spf13/cobra"
)

var (
	rowRE              = regexp.MustCompile(`^\|\s*(\d{4}-\d{2}-\d{2})\s*\|\s*\[([^\]]+)\]\(([^)]+)\)\s*(?:\|\s*(.*?)\s*)?\|$`)
	markdownLinkRE     = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	leadingListCharsRE = regexp.MustCompile(`^[0-9.\-* >]+`)
	bucketDirRE        = regexp.MustCompile(`^\d{4}-\d{2}$`)
)

// indexRow represents one parsed row in a dated family index listing table.
type indexRow struct {
	Date       string
	LinkText   string
	LinkTarget string
	Extra      string
	Filename   string
	Raw        string
}

// indexFile represents a parsed index.md listing table plus surrounding lines.
type indexFile struct {
	Rows []indexRow
	Pre  []string
	Post []string
}

// docSummary holds extracted metadata for building a missing index row.
type docSummary struct {
	Title     string
	Severity  string
	RootCause string
	Verdict   string
	Rule      string
	Summary   string
}

func syncIndexesCommand(env *cli.Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sync-indexes",
		Short: "Synchronize dated family listing tables in docs/runbooks/ and docs/conversations/",
		Long: "Scan every dated family and add missing documents to the root and monthly\n" +
			"bucket index.md listing tables, newest first. Existing rows are kept.\n\n" +
			"Arguments are matched by inclusion (--check, --layout); unknown arguments\n" +
			"are ignored for parity with tools/sync-indexes.ts.",
		// Preserve tools/sync-indexes.ts argument matching by inclusion: unknown
		// flags and positional arguments are ignored rather than rejected.
		DisableFlagParsing: true,
		RunE: func(c *cobra.Command, args []string) error {
			if slices.Contains(args, "-h") || slices.Contains(args, "--help") {
				return c.Help()
			}
			runEnv := applyRootFlag(env, args)
			return runSyncIndexes(runEnv, slices.Contains(args, "--layout"), slices.Contains(args, "--check"))
		},
	}
	return cmd
}

// applyRootFlag honors --root passed after `sync-indexes` when DisableFlagParsing is active.
func applyRootFlag(env *cli.Env, args []string) *cli.Env {
	for i := 0; i < len(args); i++ {
		if args[i] == "--root" && i+1 < len(args) {
			cp := *env
			cp.RootDir = args[i+1]
			return &cp
		}
		if val, ok := strings.CutPrefix(args[i], "--root="); ok {
			cp := *env
			cp.RootDir = val
			return &cp
		}
	}
	return env
}

func runSyncIndexes(env *cli.Env, layout, check bool) error {
	root, err := env.Root()
	if err != nil {
		return err
	}
	docsDir := filepath.Join(root, "docs")

	misplaced, err := misplacedRecords(docsDir, root)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}
	if len(misplaced) > 0 {
		fmt.Fprintf(env.Stderr, "%d dated record(s) outside a YYYY-MM folder -- move each into its month (docs/spec.md):\n", len(misplaced))
		for _, f := range misplaced {
			fmt.Fprintf(env.Stderr, "  %s\n", f)
		}
	}
	if layout {
		if len(misplaced) > 0 {
			return &cli.ExitError{Code: cli.ExitFail}
		}
		fmt.Fprintln(env.Stdout, "kb layout: every dated record sits in a YYYY-MM folder")
		return nil
	}

	ts := formatTokyoLocal(env.Clock())
	changed, updated, err := syncIndexes(check, docsDir, root, ts)
	if err != nil {
		return &cli.ExitError{Code: cli.ExitFail, Err: err}
	}

	if check {
		if changed > 0 {
			fmt.Fprintf(env.Stderr, "%d index file(s) missing document rows -- run `uta kb sync-indexes`:\n", changed)
			for _, f := range updated {
				fmt.Fprintf(env.Stderr, "  %s\n", f)
			}
			return &cli.ExitError{Code: cli.ExitFail}
		}
		fmt.Fprintln(env.Stdout, "kb indexes: all listing tables up to date")
	} else if changed > 0 {
		fmt.Fprintf(env.Stdout, "synced %d index file(s):\n", changed)
		for _, f := range updated {
			fmt.Fprintf(env.Stdout, "  %s\n", f)
		}
	} else {
		fmt.Fprintln(env.Stdout, "kb indexes: already up to date")
	}

	if len(misplaced) > 0 {
		return &cli.ExitError{Code: cli.ExitFail}
	}
	return nil
}

// readSyncDoc reads top-level frontmatter scalars and body matching sync-indexes.ts.
func readSyncDoc(path string) (map[string]string, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	text := string(data)
	meta := make(map[string]string)
	if !strings.HasPrefix(text, "---\n") {
		return meta, text, nil
	}
	idx := strings.Index(text[3:], "\n---\n")
	if idx == -1 {
		return meta, text, nil
	}
	end := 3 + idx
	if end > 4 {
		for _, raw := range strings.Split(text[4:end], "\n") {
			if strings.TrimSpace(raw) == "" || strings.HasPrefix(raw, "- ") || strings.HasPrefix(raw, "  - ") || !strings.Contains(raw, ":") {
				continue
			}
			at := strings.IndexByte(raw, ':')
			key := strings.TrimSpace(raw[:at])
			value := strings.TrimSpace(raw[at+1:])
			if value != "" {
				if value[0] == '"' || value[0] == '\'' {
					meta[key] = stripOuterQuotes(value)
				} else {
					meta[key] = value
				}
			}
		}
	}
	return meta, text[end+5:], nil
}

func extractMetadata(docPath string) (docSummary, error) {
	meta, body, err := readSyncDoc(docPath)
	if err != nil {
		return docSummary{}, err
	}
	name := filepath.Base(docPath)
	title := meta["title"]
	if title == "" {
		title = strings.TrimSuffix(name, ".md")
	}

	var severity, rootCause, verdict string
	lines := strings.Split(body, "\n")
	for _, line := range lines {
		s := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(s, "**Severity**"); ok {
			severity = strings.TrimSpace(strings.SplitN(rest, "—", 2)[0])
		} else if rest, ok := strings.CutPrefix(s, "**Root cause**"); ok {
			rootCause = strings.TrimSpace(rest)
		} else if rest, ok := strings.CutPrefix(s, "**Verdict**"); ok {
			verdict = strings.Trim(rest, ": ")
		}
	}

	var rule, firstSummary string
	inWhy := false
	for _, line := range lines {
		s := strings.TrimSpace(line)
		if strings.HasPrefix(s, "### why") {
			inWhy = true
			continue
		}
		if inWhy && strings.HasPrefix(s, "###") {
			break
		}
		if inWhy && s != "" && !strings.HasPrefix(s, "#") {
			cleaned := strings.TrimSpace(leadingListCharsRE.ReplaceAllString(s, ""))
			if cleaned != "" && rule == "" {
				rule = cleaned
			}
		}
		if firstSummary == "" && s != "" && !hasAnyPrefix(s, "#", "---", "**", "|", "```", ":::") {
			firstSummary = s
		}
	}

	authored := strings.TrimSpace(meta["summary"])
	return docSummary{
		Title:     title,
		Severity:  firstNonEmpty(severity, "P2"),
		RootCause: firstNonEmpty(rootCause, "Unconfirmed"),
		Verdict:   firstNonEmpty(verdict, authored, firstSummary, "Completed audit."),
		Rule:      firstNonEmpty(rule, authored, firstSummary, "See document for details."),
		Summary:   firstNonEmpty(authored, firstSummary, "Document details."),
	}, nil
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func parseIndexFile(path string) (*indexFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	text := strings.TrimSuffix(string(data), "\n")
	lines := strings.Split(text, "\n")

	headerIdx := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "|") && !strings.Contains(line, "---") {
			headerIdx = i
			break
		}
	}
	if headerIdx == -1 {
		return nil, nil
	}

	var rows []indexRow
	endIdx := len(lines)
	for i := headerIdx + 2; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(trimmed, "|") {
			endIdx = i
			break
		}
		if m := rowRE.FindStringSubmatch(trimmed); m != nil {
			rows = append(rows, indexRow{
				Date:       m[1],
				LinkText:   m[2],
				LinkTarget: m[3],
				Extra:      m[4],
				Filename:   filepath.Base(m[3]),
				Raw:        lines[i],
			})
		}
	}
	preEnd := min(headerIdx+2, len(lines))
	return &indexFile{
		Rows: rows,
		Pre:  lines[:preEnd],
		Post: lines[endIdx:],
	}, nil
}

func formatRow(docPath, family string, isRoot bool, existing *indexRow) (string, error) {
	name := filepath.Base(docPath)
	date := name
	if len(date) > 10 {
		date = date[:10]
	}
	linkTarget := name
	if isRoot {
		linkTarget = filepath.Base(filepath.Dir(docPath)) + "/" + name
	}

	var linkText, extra string
	if existing != nil {
		linkText = existing.LinkText
		extra = existing.Extra
	} else {
		meta, err := extractMetadata(docPath)
		if err != nil {
			return "", err
		}
		linkText = meta.Title
		if family == "pitfalls" && strings.HasPrefix(linkText, date+" ") {
			linkText = strings.TrimSpace(linkText[len(date)+1:])
		}
		switch family {
		case "pitfalls":
			extra = meta.Rule
		case "audits":
			extra = meta.Verdict
		case "research", "conversations":
			extra = meta.Summary
		case "incidents":
			extra = meta.Severity + " | " + meta.RootCause
		}
	}

	extra = markdownLinkRE.ReplaceAllString(extra, "$1")
	if extra != "" {
		return fmt.Sprintf("| %s | [%s](%s) | %s |", date, linkText, linkTarget, extra), nil
	}
	return fmt.Sprintf("| %s | [%s](%s) |", date, linkText, linkTarget), nil
}

func updateModifiedTimestamp(text, ts string) string {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	inFrontmatter := false
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			if inFrontmatter {
				break
			}
			inFrontmatter = true
		} else if inFrontmatter && strings.HasPrefix(line, "modified:") {
			lines[i] = "modified: " + ts
			break
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

func insertMissingRows(parsed *indexFile, missing []string, family string, isRoot bool, reference map[string]indexRow) ([]string, error) {
	rows := slices.Clone(parsed.Rows)
	byNewest := slices.Clone(missing)
	sort.Slice(byNewest, func(i, j int) bool {
		x := filepath.Base(byNewest[i])
		y := filepath.Base(byNewest[j])
		xd, yd := x, y
		if len(xd) > 10 {
			xd = xd[:10]
		}
		if len(yd) > 10 {
			yd = yd[:10]
		}
		if yd != xd {
			return yd < xd
		}
		return y < x
	})

	for _, doc := range byNewest {
		filename := filepath.Base(doc)
		date := filename
		if len(date) > 10 {
			date = date[:10]
		}
		var refPtr *indexRow
		if ref, ok := reference[filename]; ok {
			refPtr = &ref
		}
		raw, err := formatRow(doc, family, isRoot, refPtr)
		if err != nil {
			return nil, err
		}
		newRow := indexRow{Date: date, Filename: filename, Raw: raw}
		at := -1
		for i, r := range rows {
			if r.Date <= date {
				at = i
				break
			}
		}
		if at == -1 {
			rows = append(rows, newRow)
		} else {
			rows = slices.Insert(rows, at, newRow)
		}
	}

	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Raw
	}
	return out, nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func familyDir(docsDir, family string) string {
	runbookDir := filepath.Join(docsDir, "runbooks", family)
	if isDir(runbookDir) {
		return runbookDir
	}
	return filepath.Join(docsDir, family)
}

func misplacedRecords(docsDir, root string) ([]string, error) {
	var misplaced []string
	var walk func(dir string, depth int, bucket bool) error
	walk = func(dir string, depth int, bucket bool) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, "_") {
				continue
			}
			full := filepath.Join(dir, name)
			if isDir(full) {
				if err := walk(full, depth+1, depth == 0 && bucketDirRE.MatchString(name)); err != nil {
					return err
				}
			} else if strings.HasSuffix(name, ".md") {
				allowed := (depth == 0 && name == "index.md") || (depth == 1 && bucket)
				if !allowed {
					misplaced = append(misplaced, relSlash(root, full))
				}
			}
		}
		return nil
	}
	for _, family := range DatedFamilies {
		dir := familyDir(docsDir, family)
		if isDir(dir) {
			if err := walk(dir, 0, false); err != nil {
				return nil, err
			}
		}
	}
	return misplaced, nil
}

func markdownIn(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".md") && name != "index.md" && !strings.HasPrefix(name, "_") {
			out = append(out, filepath.Join(dir, name))
		}
	}
	return out, nil
}

func syncIndexes(dryRun bool, docsDir, root, ts string) (int, []string, error) {
	changed := 0
	var updated []string

	writeIndex := func(path string, parsed *indexFile, rows []string) error {
		if !dryRun {
			combined := slices.Concat(parsed.Pre, rows, parsed.Post)
			content := updateModifiedTimestamp(strings.Join(combined, "\n")+"\n", ts)
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				return err
			}
		}
		changed++
		updated = append(updated, relSlash(root, path))
		return nil
	}

	for _, family := range DatedFamilies {
		famDir := familyDir(docsDir, family)
		if !isDir(famDir) {
			continue
		}
		rootIndex := filepath.Join(famDir, "index.md")
		parsedRoot, err := parseIndexFile(rootIndex)
		if err != nil {
			return 0, nil, err
		}
		if parsedRoot == nil {
			continue
		}

		rootRows := make(map[string]indexRow, len(parsedRoot.Rows))
		for _, r := range parsedRoot.Rows {
			rootRows[r.Filename] = r
		}
		bucketRows := make(map[string]indexRow)

		entries, err := os.ReadDir(famDir)
		if err != nil {
			return 0, nil, err
		}
		var buckets []string
		for _, entry := range entries {
			name := entry.Name()
			if bucketDirRE.MatchString(name) && isDir(filepath.Join(famDir, name)) {
				buckets = append(buckets, name)
			}
		}
		sort.Sort(sort.Reverse(sort.StringSlice(buckets)))

		var familyDocs []string
		for _, bucket := range buckets {
			bucketDir := filepath.Join(famDir, bucket)
			mdFiles, err := markdownIn(bucketDir)
			if err != nil {
				return 0, nil, err
			}
			familyDocs = append(familyDocs, mdFiles...)

			bucketIndex := filepath.Join(bucketDir, "index.md")
			parsedBucket, err := parseIndexFile(bucketIndex)
			if err != nil {
				return 0, nil, err
			}
			if parsedBucket == nil {
				continue
			}
			own := make(map[string]indexRow, len(parsedBucket.Rows))
			for _, r := range parsedBucket.Rows {
				own[r.Filename] = r
				bucketRows[r.Filename] = r
			}
			var missing []string
			for _, p := range mdFiles {
				if _, ok := own[filepath.Base(p)]; !ok {
					missing = append(missing, p)
				}
			}
			if len(missing) > 0 {
				rows, err := insertMissingRows(parsedBucket, missing, family, false, rootRows)
				if err != nil {
					return 0, nil, err
				}
				if err := writeIndex(bucketIndex, parsedBucket, rows); err != nil {
					return 0, nil, err
				}
			}
		}

		var missingInRoot []string
		for _, p := range familyDocs {
			if _, ok := rootRows[filepath.Base(p)]; !ok {
				missingInRoot = append(missingInRoot, p)
			}
		}
		if len(missingInRoot) > 0 {
			rows, err := insertMissingRows(parsedRoot, missingInRoot, family, true, bucketRows)
			if err != nil {
				return 0, nil, err
			}
			if err := writeIndex(rootIndex, parsedRoot, rows); err != nil {
				return 0, nil, err
			}
		}
	}

	return changed, updated, nil
}
