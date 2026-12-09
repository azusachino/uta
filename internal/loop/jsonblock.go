package loop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// jsonDoc is a JSON receipt, report or review rendered as the strict lines of the fenced
// block of the same kind, plus the checks the document already carries as entries.
// errMsg is set when the text looks like JSON but cannot be read as one of these documents.
type jsonDoc struct {
	kind      BlockKind
	lines     []string
	checks    []CheckEntry
	hasChecks bool
	checkErrs []string
	errMsg    string
}

// checksKey is the strict key holding the checks of a block: `checks:` for a receipt or a
// report, `gates:` for a review.
func checksKey(kind BlockKind) string {
	if kind == BlockReview {
		return "gates"
	}
	return "checks"
}

// jsonBlock reads a whole-file JSON receipt, report or review and renders it as the strict
// `key: value` lines of the fenced block of the same kind, so both forms go through one
// validator. isJSON is false when text is not a JSON object.
func jsonBlock(text string) (doc jsonDoc, isJSON bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "{") {
		return jsonDoc{}, false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return jsonDoc{errMsg: fmt.Sprintf("%s: invalid JSON: %v", CodeBlockMissing, err)}, true
	}
	k, _ := obj["kind"].(string)
	switch BlockKind(k) {
	case BlockReceipt, BlockReport, BlockReview:
	default:
		return jsonDoc{errMsg: fmt.Sprintf("%s: JSON needs \"kind\": \"receipt\" | \"report\" | \"review\" (got %q)", CodeBlockMissing, k)}, true
	}
	doc.kind = BlockKind(k)
	delete(obj, "kind")

	var findings []string
	if raw, ok := obj["findings"].([]any); ok {
		// An array of findings is the list; the strict block wants its count plus one `finding:` line each.
		for _, f := range raw {
			findings = append(findings, jsonFinding(f))
		}
		obj["findings"] = json.Number(fmt.Sprint(len(raw)))
	}

	// A checks array is already structured, so it is validated item by item and the joined
	// line below is only what capture prints and a fenced block is written as.
	if raw, ok := obj[checksKey(doc.kind)].([]any); ok {
		doc.hasChecks = true
		doc.checks, doc.checkErrs = jsonChecks(raw)
	}

	keys := make([]string, 0, len(obj))
	for key := range obj {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value, ok := jsonValue(key, obj[key])
		if !ok {
			continue
		}
		doc.lines = append(doc.lines, key+": "+value)
	}
	for _, f := range findings {
		doc.lines = append(doc.lines, "finding: "+f)
	}
	return doc, true
}

// jsonChecks validates the checks a JSON document carries as structured entries.
func jsonChecks(items []any) ([]CheckEntry, []string) {
	entries := make([]CheckEntry, 0, len(items))
	var errs []string
	for _, item := range items {
		parsed, err := jsonChecksItem(item)
		if err != "" {
			errs = append(errs, err)
			continue
		}
		entries = append(entries, parsed...)
	}
	return entries, errs
}

// jsonChecksItem validates one checks array item. An object holds the command and its exit
// code as separate fields, so a command may contain the ';' a fenced `checks:` line reserves
// as its entry separator. A string item is a fenced line fragment and may hold several entries.
func jsonChecksItem(item any) ([]CheckEntry, string) {
	if m, ok := item.(map[string]any); ok {
		command, ok := m["command"].(string)
		if !ok || strings.TrimSpace(command) == "" {
			return nil, fmt.Sprintf("%s: JSON 'checks' item needs a \"command\" string: %s", CodeBlockValue, jsonText(m))
		}
		number, ok := m["exit"].(json.Number)
		if !ok {
			return nil, fmt.Sprintf("%s: JSON 'checks' item needs an integer \"exit\": %s", CodeBlockValue, jsonText(m))
		}
		exit, ok := checkExit(number.String())
		if !ok {
			return nil, fmt.Sprintf("%s: JSON 'checks' item exit code must be an integer 0-3: %s", CodeBlockValue, jsonText(m))
		}
		return []CheckEntry{{Command: oneLine(command), ExitCode: exit}}, ""
	}
	text, ok := item.(string)
	if !ok {
		text = jsonText(item)
	}
	return parseStrictChecks(text)
}

// jsonText renders one JSON value compactly, for an error message.
func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// jsonValue flattens one JSON value onto a single strict-block value.
func jsonValue(key string, v any) (string, bool) {
	switch t := v.(type) {
	case nil:
		return "", false
	case string:
		return oneLine(t), true
	case json.Number:
		return t.String(), true
	case bool:
		return fmt.Sprint(t), true
	case []any:
		if len(t) == 0 {
			return "none", true
		}
		parts := make([]string, 0, len(t))
		for _, item := range t {
			parts = append(parts, jsonCheck(item))
		}
		sep := ", "
		if key == "checks" || key == "gates" {
			sep = "; " // the strict checks separator
		}
		return strings.Join(parts, sep), true
	default:
		b, _ := json.Marshal(t)
		return string(b), true
	}
}

// jsonCheck renders an array item: a string as is, a {command, exit} object as `command => exit`.
func jsonCheck(v any) string {
	if m, ok := v.(map[string]any); ok {
		if cmd, ok := m["command"].(string); ok {
			return fmt.Sprintf("%s => %v", oneLine(cmd), m["exit"])
		}
	}
	s, _ := jsonValue("", v)
	return s
}

// jsonFinding renders a {path, line, what, fix} object as `path:line — what — fix`.
func jsonFinding(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		s, _ := jsonValue("", v)
		return s
	}
	str := func(key string) string {
		s, _ := jsonValue(key, m[key])
		return s
	}
	return fmt.Sprintf("%s:%s — %s — %s", str("path"), str("line"), str("what"), str("fix"))
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " ")), " ")
}

// fencedFromJSON renders a JSON block as the fenced text capture prints.
func fencedFromJSON(kind BlockKind, lines []string) string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "```%s\n%s\n```\n", kind, strings.Join(lines, "\n"))
	return b.String()
}
