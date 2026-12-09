package kb

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// MetaValue holds a frontmatter value: either a string scalar or a []string sequence.
type MetaValue = any

var flowSeqRE = regexp.MustCompile(`^(\w[\w-]*):\s*\[(.*)\]\s*$`)

// Doc represents one parsed KB Markdown document.
type Doc struct {
	Path           string
	Rel            string
	Meta           map[string]MetaValue
	Order          []string
	Body           string
	HadFrontmatter bool
	// BodyLine is the 1-based file line where Body starts.
	BodyLine int
}

// splitFrontmatter splits optional YAML frontmatter from body text.
func splitFrontmatter(text string) (lines []string, body string, had bool) {
	if !strings.HasPrefix(text, "---\n") {
		return nil, text, false
	}
	idx := strings.Index(text[3:], "\n---\n")
	if idx == -1 {
		return nil, text, false
	}
	end := 3 + idx
	var fmText string
	if end > 4 {
		fmText = text[4:end]
	}
	rawLines := splitCRLF(fmText)
	return rawLines, text[end+5:], true
}

func splitCRLF(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Split(s, "\n")
}

func stripOuterQuotes(s string) string {
	return strings.Trim(s, `"'`)
}

// parseMeta parses minimal YAML frontmatter (scalars and block/flow sequences)
// matching tools/kb/frontmatter.ts.
func parseMeta(lines []string) (map[string]MetaValue, []string) {
	meta := make(map[string]MetaValue)
	var order []string
	var key string

	for _, raw := range lines {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if (strings.HasPrefix(raw, "  - ") || strings.HasPrefix(raw, "- ")) && key != "" {
			if _, ok := meta[key]; !ok {
				meta[key] = []string{}
			}
			if existing, ok := meta[key].([]string); ok {
				idx := strings.Index(raw, "- ")
				meta[key] = append(existing, strings.TrimSpace(raw[idx+2:]))
			}
			continue
		}
		colonIdx := strings.Index(raw, ":")
		if colonIdx == -1 {
			continue
		}
		key = strings.TrimSpace(raw[:colonIdx])
		value := strings.TrimSpace(raw[colonIdx+1:])
		order = append(order, key)
		if flow := flowSeqRE.FindStringSubmatch(strings.TrimSpace(raw)); flow != nil {
			parts := strings.Split(flow[2], ",")
			items := make([]string, 0, len(parts))
			for _, part := range parts {
				trimmed := strings.TrimSpace(part)
				if trimmed != "" {
					items = append(items, stripOuterQuotes(trimmed))
				}
			}
			meta[key] = items
		} else if value != "" {
			if value[0] == '"' || value[0] == '\'' {
				meta[key] = stripOuterQuotes(value)
			} else {
				meta[key] = value
			}
		} else {
			meta[key] = []string{}
		}
	}
	return meta, order
}

// loadDoc reads and parses a Markdown document from disk.
func loadDoc(root, filePath string) (*Doc, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	return parseDocText(root, filePath, string(data)), nil
}

func parseDocText(root, filePath, text string) *Doc {
	lines, body, had := splitFrontmatter(text)
	meta, order := parseMeta(lines)
	prefix := text[:len(text)-len(body)]
	bodyLine := strings.Count(prefix, "\n") + 1
	rel, err := filepath.Rel(root, filePath)
	if err != nil {
		rel = filePath
	}
	return &Doc{
		Path:           filePath,
		Rel:            filepath.ToSlash(rel),
		Meta:           meta,
		Order:          order,
		Body:           body,
		HadFrontmatter: had,
		BodyLine:       bodyLine,
	}
}

// canonicalOrder returns doc.Meta keys in canonical frontmatter order,
// preserving any unknown keys after known ones in their original order.
func canonicalOrder(doc *Doc) []string {
	var extra []string
	for _, k := range doc.Order {
		if !frontmatterOrderSet[k] {
			extra = append(extra, k)
		}
	}
	combined := slices.Concat(FrontmatterOrder, extra)
	out := make([]string, 0, len(combined))
	for _, k := range combined {
		if _, ok := doc.Meta[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

// renderDoc renders a Doc back into frontmatter + body UTF-8 text.
func renderDoc(doc *Doc) string {
	out := []string{"---"}
	for _, key := range canonicalOrder(doc) {
		val, ok := doc.Meta[key]
		if !ok {
			continue
		}
		if seq, isSeq := val.([]string); isSeq {
			out = append(out, key+":")
			for _, item := range seq {
				out = append(out, "  - "+item)
			}
		} else {
			text, _ := val.(string)
			quote := strings.Contains(text, ": ") ||
				strings.HasSuffix(text, ":") ||
				(len(text) > 0 && strings.ContainsRune(`"'[{`, rune(text[0])))
			if quote {
				out = append(out, key+`: "`+text+`"`)
			} else {
				out = append(out, key+": "+text)
			}
		}
	}
	out = append(out, "---", "")
	return strings.Join(out, "\n") + "\n" + strings.TrimLeft(doc.Body, "\n")
}
