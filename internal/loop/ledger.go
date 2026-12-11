package loop

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// BlockRecord represents one dispatched block line from `.tmp/<run>/blocks`.
type BlockRecord struct {
	ID    string
	Label string
	Role  string
	Model string
	At    string
}

var (
	modelFlagRe          = regexp.MustCompile(`--model\s+([^\s"]+)`)
	defaultWindowLabelRe = regexp.MustCompile(`^Window [0-9a-f]{8}$`)
)

// ParseBlocks parses `.tmp/<run>/blocks` content into BlockRecord entries.
func ParseBlocks(text string) []BlockRecord {
	var out []BlockRecord
	for _, line := range splitLines(text) {
		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}
		rec := BlockRecord{
			ID:    parts[0],
			Label: parts[0],
		}
		if len(parts) >= 2 {
			rec.Label = parts[1]
		}
		if len(parts) >= 3 {
			rec.Role = parts[2]
		}
		if len(parts) >= 4 {
			rec.Model = parts[3]
		}
		if len(parts) >= 5 {
			rec.At = parts[4]
		}
		out = append(out, rec)
	}
	return out
}

// ReadBlocks reads `.tmp/<run>/blocks`, returning (nil, false) if missing.
func ReadBlocks(root, run string) ([]BlockRecord, bool) {
	data, err := os.ReadFile(filepath.Join(root, ".tmp", run, "blocks"))
	if err != nil {
		return nil, false
	}
	return ParseBlocks(string(data)), true
}

// RecordBlock appends one block record to `<root>/.tmp/<run>/blocks`.
func RecordBlock(root, run string, block BlockRecord) error {
	dir := filepath.Join(root, ".tmp", run)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "blocks"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%s %s %s %s %s\n", block.ID, block.Label, block.Role, block.Model, block.At)
	return err
}

// DispatchedRun returns the run whose ledger records block as a dispatched agent (any role but
// `bg`), or "" when no run does. A worker's own `uta loop bg` uses it to inherit the run the lead
// dispatched it into, so the run's board and prune see the worker's gate blocks.
func DispatchedRun(root, block string) string {
	if block == "" {
		return ""
	}
	entries, err := os.ReadDir(filepath.Join(root, ".tmp"))
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), "session-") {
			continue
		}
		blocks, ok := ReadBlocks(root, e.Name())
		if !ok {
			continue
		}
		for _, b := range blocks {
			if b.ID == block && b.Role != "bg" {
				return e.Name()
			}
		}
	}
	return ""
}

// ResolveBlock finds target in blocks by exact ID first, then by unique label.
// If multiple blocks share label target, it returns (BlockRecord{}, matches, false).
func ResolveBlock(blocks []BlockRecord, target string) (matched BlockRecord, ambiguous []BlockRecord, ok bool) {
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].ID == target {
			return blocks[i], nil, true
		}
	}
	var byLabel []BlockRecord
	for _, b := range blocks {
		if b.Label == target {
			byLabel = append(byLabel, b)
		}
	}
	if len(byLabel) == 1 {
		return byLabel[0], nil, true
	}
	if len(byLabel) > 1 {
		return BlockRecord{}, byLabel, false
	}
	return BlockRecord{}, nil, false
}

// LaneFromLabel extracts the lane name from a block label by stripping `<run>-`.
// Returns "" when label is empty or equals id (legacy unlabelled block).
func LaneFromLabel(run, label, id string) string {
	if label == "" || label == id {
		return ""
	}
	if run != "" && strings.HasPrefix(label, run+"-") {
		return strings.TrimPrefix(label, run+"-")
	}
	return label
}

// RunOf finds the run whose blocks file lists target (by exact id first, else latest label).
func RunOf(root, target string) (run string, block BlockRecord, ok bool) {
	tmpDir := filepath.Join(root, ".tmp")
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return "", BlockRecord{}, false
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		blocks, found := ReadBlocks(root, entry.Name())
		if !found {
			continue
		}
		for i := len(blocks) - 1; i >= 0; i-- {
			if blocks[i].ID == target {
				return entry.Name(), blocks[i], true
			}
		}
		for i := len(blocks) - 1; i >= 0; i-- {
			if blocks[i].Label == target {
				return entry.Name(), blocks[i], true
			}
		}
	}
	return "", BlockRecord{}, false
}

// LogEvent appends `<now> <verb> <blockID>` to the owning run's events file.
func LogEvent(root, target, verb string) error {
	return LogEventAt(root, target, verb, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
}

// LogEventAt appends `<at> <verb> <blockID>` to the owning run's events file.
func LogEventAt(root, target, verb, at string) error {
	run, block, ok := RunOf(root, target)
	if !ok {
		return nil
	}
	return appendEventLine(root, run, fmt.Sprintf("%s %s %s\n", at, verb, block.ID))
}

func formatTokenField(v *int) string {
	if v == nil {
		return "-"
	}
	return strconv.Itoa(*v)
}

func parseTokenField(s string) (*int, bool) {
	if s == "-" {
		return nil, true
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return nil, false
	}
	return &v, true
}

// RecordTokens appends `<now> tokens <blockID> <in> <out>` to the owning run's events file.
func RecordTokens(root, target string, in, out int) error {
	return RecordTokensAt(root, target, in, out, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
}

// RecordTokensAt appends `<at> tokens <blockID> <in> <out>` to the owning run's events file.
func RecordTokensAt(root, target string, in, out int, at string) error {
	return RecordTokenCountsAt(root, target, &in, &out, at)
}

// RecordTokenCountsAt appends `<at> tokens <blockID> <in|-> <out|->` to the owning run's events file.
// When both in and out are nil, nothing is written.
func RecordTokenCountsAt(root, target string, in, out *int, at string) error {
	if in == nil && out == nil {
		return nil
	}
	run, block, ok := RunOf(root, target)
	if !ok {
		return nil
	}
	return appendEventLine(root, run, fmt.Sprintf("%s tokens %s %s %s\n", at, block.ID, formatTokenField(in), formatTokenField(out)))
}

// LogAllowStaleAt appends `<at> allow-stale <target> --allow-stale <commit>` to `<root>/.tmp/<run>/events`.
func LogAllowStaleAt(root, run, target, commit, at string) error {
	if strings.TrimSpace(commit) == "" {
		commit = "unknown"
	}
	return appendEventLine(root, run, fmt.Sprintf("%s allow-stale %s --allow-stale %s\n", at, target, commit))
}

func appendEventLine(root, run, line string) error {
	dir := filepath.Join(root, ".tmp", run)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "events"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(line)
	return err
}

// ModelOf extracts `--model <id>` from a launch command, or returns "default".
func ModelOf(command string) string {
	if m := modelFlagRe.FindStringSubmatch(command); m != nil {
		return m[1]
	}
	return "default"
}

// CliOf returns the base CLI binary name for a launch command, unwrapping shell -c "...".
func CliOf(command string) string {
	_, _, words, err := splitLaunchCommand(command)
	if err != nil || len(words) == 0 {
		return ""
	}
	return filepath.Base(words[0])
}

// ShortModel strips gateway path and `gemini-4-` family prefix from a model ID.
func ShortModel(model string) string {
	parts := strings.Split(model, "/")
	last := parts[len(parts)-1]
	return strings.TrimPrefix(last, "gemini-4-")
}

// TabLabel builds `<run> <lane>: <role> <cli> [<short-model>]` for a dispatched or bg block.
func TabLabel(run, label, role, command string) string {
	lane := strings.TrimPrefix(label, run+"-")
	if !strings.HasPrefix(label, run+"-") {
		lane = label
	}
	model := ModelOf(command)
	if model == "default" {
		return fmt.Sprintf("%s %s: %s %s", run, lane, role, CliOf(command))
	}
	return fmt.Sprintf("%s %s: %s %s %s", run, lane, role, CliOf(command), ShortModel(model))
}

// IsDefaultWindowLabel reports whether label is empty or rex's default `Window xxxxxxxx` label.
func IsDefaultWindowLabel(label string) bool {
	return label == "" || defaultWindowLabelRe.MatchString(label)
}

func isInterventionVerb(verb string) bool {
	return verb != "auto-trust" && verb != "tokens" && verb != "allow-stale"
}

// LatestTokenCounts returns the latest `tokens <in|-> <out|->` event recorded for blockID in run.
func LatestTokenCounts(root, run, blockID string) (in, out *int, ok bool) {
	data, err := os.ReadFile(filepath.Join(root, ".tmp", run, "events"))
	if err != nil {
		return nil, nil, false
	}
	for _, line := range splitLines(string(data)) {
		parts := strings.Fields(line)
		if len(parts) < 5 || parts[1] != "tokens" || parts[2] != blockID {
			continue
		}
		vIn, okIn := parseTokenField(parts[3])
		vOut, okOut := parseTokenField(parts[4])
		if !okIn || !okOut || (vIn == nil && vOut == nil) {
			continue
		}
		in, out, ok = vIn, vOut, true
	}
	return in, out, ok
}

// LatestTokens returns the latest `tokens <in> <out>` event recorded for blockID in run.
func LatestTokens(root, run, blockID string) (in, out int, ok bool) {
	pIn, pOut, found := LatestTokenCounts(root, run, blockID)
	if !found || pIn == nil || pOut == nil {
		return 0, 0, false
	}
	return *pIn, *pOut, true
}

type blockEvent struct {
	atRaw string
	at    time.Time
	hasAt bool
	verb  string
}

func readBlockEvents(root, run, blockID string) []blockEvent {
	data, err := os.ReadFile(filepath.Join(root, ".tmp", run, "events"))
	if err != nil {
		return nil
	}
	var out []blockEvent
	for _, line := range splitLines(string(data)) {
		parts := strings.Fields(line)
		if len(parts) < 3 || parts[2] != blockID {
			continue
		}
		t, parseErr := time.Parse(time.RFC3339Nano, parts[0])
		out = append(out, blockEvent{
			atRaw: parts[0],
			at:    t,
			hasAt: parseErr == nil,
			verb:  parts[1],
		})
	}
	return out
}

// Interventions returns the total number of logged intervention events for blockID in run.
func Interventions(root, run, blockID string) int {
	count := 0
	for _, ev := range readBlockEvents(root, run, blockID) {
		if isInterventionVerb(ev.verb) {
			count++
		}
	}
	return count
}

// RoundWindow computes the effective round_start and intervention count for a settled round.
// A round starts at its dispatch, or at the latest `send` to blockID at or before endedAt;
// the opening `send` itself and non-intervention events (`auto-trust`, `tokens`) are not counted.
func RoundWindow(root, run, blockID, dispatchedAt, endedAt string) (roundStart string, count int) {
	events := readBlockEvents(root, run, blockID)
	endTime, endErr := time.Parse(time.RFC3339Nano, endedAt)
	hasEnd := endErr == nil
	dispTime, dispErr := time.Parse(time.RFC3339Nano, dispatchedAt)
	hasDisp := dispErr == nil

	openIdx := -1
	for i, ev := range events {
		if ev.verb != "send" {
			continue
		}
		if hasEnd && ev.hasAt && ev.at.After(endTime) {
			continue
		}
		openIdx = i
	}

	if openIdx >= 0 {
		roundStart = events[openIdx].atRaw
		for i := openIdx + 1; i < len(events); i++ {
			ev := events[i]
			if !isInterventionVerb(ev.verb) {
				continue
			}
			if hasEnd && ev.hasAt && ev.at.After(endTime) {
				continue
			}
			count++
		}
		return roundStart, count
	}

	roundStart = dispatchedAt
	for _, ev := range events {
		if !isInterventionVerb(ev.verb) {
			continue
		}
		if hasEnd && ev.hasAt && ev.at.After(endTime) {
			continue
		}
		if hasDisp && ev.hasAt && ev.at.Before(dispTime) {
			continue
		}
		count++
	}
	return roundStart, count
}
