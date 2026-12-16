package loop

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// RecordVersion is the schema version embedded in `.tmp/<task>/run.jsonl`.
const RecordVersion = 1

// RecordKind identifies an event kind in the closed run-record event set.
type RecordKind string

const (
	KindRun      RecordKind = "run"
	KindSlice    RecordKind = "slice"
	KindLane     RecordKind = "lane"
	KindDispatch RecordKind = "dispatch"
	KindRound    RecordKind = "round"
	KindNote     RecordKind = "note"
	KindDecision RecordKind = "decision"
	KindDistill  RecordKind = "distill"
	KindBound    RecordKind = "bound"
	KindStop     RecordKind = "stop"
	KindClose    RecordKind = "close"
)

var validRecordKinds = map[RecordKind]bool{
	KindRun:      true,
	KindSlice:    true,
	KindLane:     true,
	KindDispatch: true,
	KindRound:    true,
	KindNote:     true,
	KindDecision: true,
	KindDistill:  true,
	KindBound:    true,
	KindStop:     true,
	KindClose:    true,
}

var validDistillTargets = map[string]bool{
	"check":     true,
	"skill":     true,
	"pitfall":   true,
	"memory":    true,
	"adr":       true,
	"follow-up": true,
}

var validSliceStatuses = map[string]bool{
	"queued":  true,
	"working": true,
	"done":    true,
	"blocked": true,
	"stopped": true,
}

var validLaneStatuses = map[string]bool{
	"working": true,
	"done":    true,
	"idle":    true,
	"blocked": true,
	"stopped": true,
	"removed": true,
	"merged":  true,
	"parked":  true,
}

var validRoundVerdicts = map[string]bool{
	"done":            true,
	"progress":        true,
	"waiting":         true,
	"blocked":         true,
	"PASS":            true,
	"FAIL":            true,
	"UNPROVEN":        true,
	"APPROVE":         true,
	"REQUEST_CHANGES": true,
}

var gateSlugRe = regexp.MustCompile(`[^a-z0-9]+`)

// ErrDuplicateRecord indicates an idempotent natural key or explicit event id already exists.
var ErrDuplicateRecord = errors.New("duplicate record event")

// ErrInvalidRecord indicates a malformed line, unknown version/kind, or missing required field.
var ErrInvalidRecord = errors.New("invalid record event")

// RecordCheck represents one check command and exit code inside a round event.
type RecordCheck struct {
	Cmd  string `json:"cmd"`
	Exit int    `json:"exit"`
}

// RecordEvent is one JSONL line in `.tmp/<task>/run.jsonl`.
type RecordEvent struct {
	V            int           `json:"v"`
	At           string        `json:"at"`
	Kind         RecordKind    `json:"kind"`
	ID           string        `json:"id,omitempty"`
	Run          string        `json:"run,omitempty"`
	Goal         string        `json:"goal,omitempty"`
	GoalDoneWhen string        `json:"goal_done_when,omitempty"`
	OwningRecord string        `json:"owning_record,omitempty"`
	Host         string        `json:"host,omitempty"`
	Clock        string        `json:"clock,omitempty"`
	Slice        int           `json:"slice,omitempty"`
	Title        string        `json:"title,omitempty"`
	DoneWhen     string        `json:"done_when,omitempty"`
	Lane         string        `json:"lane,omitempty"`
	DependsOn    []int         `json:"depends_on,omitempty"`
	Status       string        `json:"status,omitempty"`
	Commit       string        `json:"commit,omitempty"`
	PR           string        `json:"pr,omitempty"`
	Worktree     string        `json:"worktree,omitempty"`
	Base         string        `json:"base,omitempty"`
	Owns         []string      `json:"owns,omitempty"`
	Deny         []string      `json:"deny,omitempty"`
	Role         string        `json:"role,omitempty"`
	Model        string        `json:"model,omitempty"`
	Block        string        `json:"block,omitempty"`
	Cwd          string        `json:"cwd,omitempty"`
	Round        int           `json:"round,omitempty"`
	Verdict      string        `json:"verdict,omitempty"`
	Checks       []RecordCheck `json:"checks,omitempty"`
	Cost         *int          `json:"cost,omitempty"`
	Findings     *int          `json:"findings,omitempty"`
	Text         string        `json:"text,omitempty"`
	By           string        `json:"by,omitempty"`
	Topic        string        `json:"topic,omitempty"`
	Target       string        `json:"target,omitempty"`
	Evidence     string        `json:"evidence,omitempty"`
	Gate         string        `json:"gate,omitempty"`
	Fail         *int          `json:"fail,omitempty"`
	Max          *int          `json:"max,omitempty"`
	Bound        string        `json:"bound,omitempty"`
	Proved       string        `json:"proved,omitempty"`
}

// ValidateRunSlug verifies that a run slug is non-empty and contains no path separators or whitespace.
func ValidateRunSlug(run string) error {
	if strings.TrimSpace(run) == "" {
		return fmt.Errorf("%w: run slug is required", ErrInvalidRecord)
	}
	if badSlugRe.MatchString(run) || strings.Contains(run, "..") {
		return fmt.Errorf("%w: run slug %q must be a simple slug", ErrInvalidRecord, run)
	}
	return nil
}

// IsValidFullSHA reports whether s is a 40-character hexadecimal git SHA.
func IsValidFullSHA(s string) bool {
	return fullSHARe.MatchString(s)
}

// RecordPaths returns the `.tmp/<run>/run.jsonl` and `.tmp/<run>/run.md` paths under base.
func RecordPaths(base, run string) (jsonlPath, mdPath string) {
	dir := filepath.Join(base, ".tmp", run)
	return filepath.Join(dir, "run.jsonl"), filepath.Join(dir, "run.md")
}

// ParseRecordLine parses and validates one JSONL line from `run.jsonl`.
func ParseRecordLine(line string) (RecordEvent, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return RecordEvent{}, fmt.Errorf("%w: invalid json: %v", ErrInvalidRecord, err)
	}
	var ev RecordEvent
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		return RecordEvent{}, fmt.Errorf("%w: decode event: %v", ErrInvalidRecord, err)
	}
	if err := ValidateRecordEvent(ev); err != nil {
		return RecordEvent{}, err
	}
	return ev, nil
}

// ValidateRecordEvent validates schema version, closed kind set, and required per-kind fields.
func ValidateRecordEvent(ev RecordEvent) error {
	if ev.V != RecordVersion {
		return fmt.Errorf("%w: unsupported version v=%d (expected %d)", ErrInvalidRecord, ev.V, RecordVersion)
	}
	if strings.TrimSpace(ev.At) == "" {
		return fmt.Errorf("%w: missing required field 'at'", ErrInvalidRecord)
	}
	if _, err := time.Parse(time.RFC3339Nano, ev.At); err != nil {
		return fmt.Errorf("%w: invalid 'at' timestamp %q", ErrInvalidRecord, ev.At)
	}
	if !validRecordKinds[ev.Kind] {
		return fmt.Errorf("%w: unknown kind %q", ErrInvalidRecord, ev.Kind)
	}

	switch ev.Kind {
	case KindRun:
		if err := ValidateRunSlug(ev.Run); err != nil {
			return err
		}
	case KindSlice:
		if ev.Slice <= 0 {
			return fmt.Errorf("%w: slice requires positive 'slice'", ErrInvalidRecord)
		}
		if ev.Status != "" && !validSliceStatuses[ev.Status] {
			return fmt.Errorf("%w: invalid slice status %q", ErrInvalidRecord, ev.Status)
		}
		if ev.Commit != "" && ev.Commit != "none" && !IsValidFullSHA(ev.Commit) {
			return fmt.Errorf("%w: invalid slice commit %q (expected full commit sha or 'none')", ErrInvalidRecord, ev.Commit)
		}
		for _, dep := range ev.DependsOn {
			if dep <= 0 {
				return fmt.Errorf("%w: slice depends_on entries must be positive integers", ErrInvalidRecord)
			}
		}
	case KindLane:
		if strings.TrimSpace(ev.Lane) == "" {
			return fmt.Errorf("%w: lane requires 'lane'", ErrInvalidRecord)
		}
		if ev.Status != "" && !validLaneStatuses[ev.Status] {
			return fmt.Errorf("%w: invalid lane status %q", ErrInvalidRecord, ev.Status)
		}
		if ev.Base != "" && !IsValidFullSHA(ev.Base) {
			return fmt.Errorf("%w: invalid lane base %q (expected full commit sha)", ErrInvalidRecord, ev.Base)
		}
	case KindDispatch:
		if strings.TrimSpace(ev.Lane) == "" {
			return fmt.Errorf("%w: dispatch requires 'lane'", ErrInvalidRecord)
		}
		if strings.TrimSpace(ev.Role) == "" {
			return fmt.Errorf("%w: dispatch requires 'role'", ErrInvalidRecord)
		}
		if strings.TrimSpace(ev.Model) == "" {
			return fmt.Errorf("%w: dispatch requires 'model'", ErrInvalidRecord)
		}
		if strings.TrimSpace(ev.Block) == "" {
			return fmt.Errorf("%w: dispatch requires 'block'", ErrInvalidRecord)
		}
	case KindRound:
		if ev.Slice <= 0 {
			return fmt.Errorf("%w: round requires positive 'slice'", ErrInvalidRecord)
		}
		if ev.Round <= 0 {
			return fmt.Errorf("%w: round requires positive 'round'", ErrInvalidRecord)
		}
		if strings.TrimSpace(ev.Role) == "" {
			return fmt.Errorf("%w: round requires 'role'", ErrInvalidRecord)
		}
		if strings.TrimSpace(ev.Model) == "" {
			return fmt.Errorf("%w: round requires 'model'", ErrInvalidRecord)
		}
		if !validRoundVerdicts[ev.Verdict] {
			return fmt.Errorf("%w: round has invalid verdict %q", ErrInvalidRecord, ev.Verdict)
		}
		if ev.Findings != nil && *ev.Findings < 0 {
			return fmt.Errorf("%w: round 'findings' cannot be negative", ErrInvalidRecord)
		}
		if ev.Commit != "" && ev.Commit != "none" && !IsValidFullSHA(ev.Commit) {
			return fmt.Errorf("%w: invalid round commit %q (expected full commit sha or 'none')", ErrInvalidRecord, ev.Commit)
		}
		for _, c := range ev.Checks {
			if strings.TrimSpace(c.Cmd) == "" || c.Exit < 0 || c.Exit > 3 {
				return fmt.Errorf("%w: round check entry %+v is invalid", ErrInvalidRecord, c)
			}
		}
		if ev.Cost != nil && *ev.Cost < 0 {
			return fmt.Errorf("%w: round cost cannot be negative", ErrInvalidRecord)
		}
	case KindNote:
		if strings.TrimSpace(ev.Text) == "" {
			return fmt.Errorf("%w: note requires 'text'", ErrInvalidRecord)
		}
	case KindDecision:
		if strings.TrimSpace(ev.Text) == "" {
			return fmt.Errorf("%w: decision requires 'text'", ErrInvalidRecord)
		}
	case KindDistill:
		if !validDistillTargets[ev.Target] {
			return fmt.Errorf("%w: distill requires 'target' (check|skill|pitfall|memory|adr|follow-up), got %q", ErrInvalidRecord, ev.Target)
		}
		if strings.TrimSpace(ev.Text) == "" {
			return fmt.Errorf("%w: distill requires 'text'", ErrInvalidRecord)
		}
	case KindBound:
		if ev.Slice <= 0 {
			return fmt.Errorf("%w: bound requires positive 'slice'", ErrInvalidRecord)
		}
		if strings.TrimSpace(ev.Gate) == "" {
			return fmt.Errorf("%w: bound requires 'gate'", ErrInvalidRecord)
		}
		if ev.Fail == nil || *ev.Fail < 0 {
			return fmt.Errorf("%w: bound requires non-negative 'fail'", ErrInvalidRecord)
		}
		if ev.Max == nil || *ev.Max <= 0 {
			return fmt.Errorf("%w: bound requires positive 'max'", ErrInvalidRecord)
		}
	case KindStop:
		if strings.TrimSpace(ev.Bound) == "" {
			return fmt.Errorf("%w: stop requires 'bound'", ErrInvalidRecord)
		}
		if strings.TrimSpace(ev.Proved) == "" {
			return fmt.Errorf("%w: stop requires 'proved'", ErrInvalidRecord)
		}
	case KindClose:
		if strings.TrimSpace(ev.Block) == "" {
			return fmt.Errorf("%w: close requires 'block'", ErrInvalidRecord)
		}
	}
	return nil
}

// ReadRecordLog reads and validates every line of `run.jsonl`.
func ReadRecordLog(jsonlPath string) ([]RecordEvent, error) {
	data, err := os.ReadFile(jsonlPath)
	if err != nil {
		return nil, err
	}
	raw := strings.ReplaceAll(string(data), "\r\n", "\n")
	raw = strings.TrimSuffix(raw, "\n")
	if raw == "" {
		return nil, fmt.Errorf("%w: %s is empty (expected first line with kind 'run')", ErrInvalidRecord, jsonlPath)
	}
	lines := strings.Split(raw, "\n")
	events := make([]RecordEvent, 0, len(lines))
	slicesSeen := make(map[int]bool)
	lanesSeen := make(map[string]bool)
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			return nil, fmt.Errorf("%w: %s line %d is blank", ErrInvalidRecord, jsonlPath, i+1)
		}
		ev, err := ParseRecordLine(line)
		if err != nil {
			return nil, fmt.Errorf("%s line %d: %w", jsonlPath, i+1, err)
		}
		if i == 0 && ev.Kind != KindRun {
			return nil, fmt.Errorf("%w: %s line 1 must have kind 'run' (got %q)", ErrInvalidRecord, jsonlPath, ev.Kind)
		}
		switch ev.Kind {
		case KindSlice:
			if !slicesSeen[ev.Slice] {
				if strings.TrimSpace(ev.Title) == "" || strings.TrimSpace(ev.DoneWhen) == "" {
					return nil, fmt.Errorf("%s line %d: %w: initial slice %d requires 'title' and 'done_when'", jsonlPath, i+1, ErrInvalidRecord, ev.Slice)
				}
				slicesSeen[ev.Slice] = true
			}
		case KindLane:
			if !lanesSeen[ev.Lane] {
				if strings.TrimSpace(ev.Worktree) == "" || !IsValidFullSHA(ev.Base) {
					return nil, fmt.Errorf("%s line %d: %w: initial lane %q requires 'worktree' and valid 'base'", jsonlPath, i+1, ErrInvalidRecord, ev.Lane)
				}
				lanesSeen[ev.Lane] = true
			}
		}
		events = append(events, ev)
	}
	return events, nil
}

// MarshalRecordEvent encodes one event as compact single-line JSON with no HTML escaping.
func MarshalRecordEvent(ev RecordEvent) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ev); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// PrepareRecordEvent validates ev against existing events, enforces creation requirements
// and natural-key idempotency, and fills in a derived id when omitted.
func PrepareRecordEvent(existing []RecordEvent, ev RecordEvent) (RecordEvent, error) {
	if err := ValidateRecordEvent(ev); err != nil {
		return RecordEvent{}, err
	}
	if ev.Kind == KindRun {
		if len(existing) > 0 {
			return RecordEvent{}, fmt.Errorf("%w: run event already exists", ErrDuplicateRecord)
		}
		if ev.ID == "" {
			ev.ID = "run-" + ev.Run
		}
		return ev, nil
	}
	if len(existing) == 0 {
		return RecordEvent{}, fmt.Errorf("%w: log has no initial 'run' event", ErrInvalidRecord)
	}

	usedIDs := make(map[string]bool, len(existing))
	noteCount := 0
	decisionCount := 0
	distillCount := 0
	stopCount := 0
	slicesMap := make(map[int]*SliceState)
	lanesMap := make(map[string]*LaneState)
	roundsSeen := make(map[string]bool)

	for _, prev := range existing {
		if prev.ID != "" {
			usedIDs[prev.ID] = true
		}
		switch prev.Kind {
		case KindNote:
			noteCount++
		case KindDecision:
			decisionCount++
		case KindDistill:
			distillCount++
		case KindStop:
			stopCount++
		case KindSlice:
			applySliceEvent(slicesMap, prev)
		case KindLane:
			applyLaneEvent(lanesMap, prev)
		case KindRound:
			roundsSeen[fmt.Sprintf("%d-%d", prev.Slice, prev.Round)] = true
		}
	}

	if ev.ID != "" && usedIDs[ev.ID] {
		return RecordEvent{}, fmt.Errorf("%w: id %q already exists", ErrDuplicateRecord, ev.ID)
	}

	switch ev.Kind {
	case KindSlice:
		cur, exists := slicesMap[ev.Slice]
		if !exists {
			if strings.TrimSpace(ev.Title) == "" {
				return RecordEvent{}, fmt.Errorf("%w: new slice %d requires --title", ErrInvalidRecord, ev.Slice)
			}
			if strings.TrimSpace(ev.DoneWhen) == "" {
				return RecordEvent{}, fmt.Errorf("%w: new slice %d requires --done-when", ErrInvalidRecord, ev.Slice)
			}
			if ev.Status == "" {
				ev.Status = "queued"
			}
			if ev.ID == "" {
				ev.ID = fmt.Sprintf("slice-%d", ev.Slice)
			}
		} else {
			if ev.Status == "" {
				ev.Status = cur.Status
			}
			if sameSliceUpdate(cur, ev) {
				return RecordEvent{}, fmt.Errorf("%w: slice-%d already has status %q and matching fields", ErrDuplicateRecord, ev.Slice, cur.Status)
			}
			if ev.ID == "" {
				cand := fmt.Sprintf("slice-%d:%s", ev.Slice, ev.Status)
				if usedIDs[cand] {
					n := 2
					for usedIDs[fmt.Sprintf("%s:%d", cand, n)] {
						n++
					}
					cand = fmt.Sprintf("%s:%d", cand, n)
				}
				ev.ID = cand
			}
		}

	case KindLane:
		cur, exists := lanesMap[ev.Lane]
		if !exists {
			if strings.TrimSpace(ev.Worktree) == "" {
				return RecordEvent{}, fmt.Errorf("%w: new lane %q requires --worktree", ErrInvalidRecord, ev.Lane)
			}
			if !IsValidFullSHA(ev.Base) {
				return RecordEvent{}, fmt.Errorf("%w: new lane %q requires --base <full sha>", ErrInvalidRecord, ev.Lane)
			}
			if ev.Status == "" {
				ev.Status = "working"
			}
			if ev.ID == "" {
				ev.ID = "lane-" + ev.Lane
			}
		} else {
			if ev.Status == "" {
				ev.Status = cur.Status
			}
			if sameLaneUpdate(cur, ev) {
				return RecordEvent{}, fmt.Errorf("%w: lane-%s already has status %q and matching fields", ErrDuplicateRecord, ev.Lane, cur.Status)
			}
			if ev.ID == "" {
				cand := fmt.Sprintf("lane-%s:%s", ev.Lane, ev.Status)
				if usedIDs[cand] {
					n := 2
					for usedIDs[fmt.Sprintf("%s:%d", cand, n)] {
						n++
					}
					cand = fmt.Sprintf("%s:%d", cand, n)
				}
				ev.ID = cand
			}
		}

	case KindDispatch:
		if ev.ID == "" {
			ev.ID = "dispatch-" + ev.Block
		}

	case KindRound:
		key := fmt.Sprintf("%d-%d", ev.Slice, ev.Round)
		if roundsSeen[key] {
			return RecordEvent{}, fmt.Errorf("%w: round-%s already exists", ErrDuplicateRecord, key)
		}
		if ev.ID == "" {
			ev.ID = "round-" + key
		}

	case KindNote:
		if ev.ID == "" {
			n := noteCount + 1
			for usedIDs[fmt.Sprintf("note-%d", n)] {
				n++
			}
			ev.ID = fmt.Sprintf("note-%d", n)
		}

	case KindDecision:
		if ev.ID == "" {
			n := decisionCount + 1
			for usedIDs[fmt.Sprintf("decision-%d", n)] {
				n++
			}
			ev.ID = fmt.Sprintf("decision-%d", n)
		}

	case KindDistill:
		if ev.ID == "" {
			n := distillCount + 1
			for usedIDs[fmt.Sprintf("distill-%d", n)] {
				n++
			}
			ev.ID = fmt.Sprintf("distill-%d", n)
		}

	case KindBound:
		if ev.ID == "" {
			slug := strings.Trim(gateSlugRe.ReplaceAllString(strings.ToLower(ev.Gate), "-"), "-")
			if slug == "" {
				slug = "gate"
			}
			ev.ID = fmt.Sprintf("bound-%d-%s-%d", ev.Slice, slug, *ev.Fail)
		}

	case KindStop:
		if ev.ID == "" {
			n := stopCount + 1
			for usedIDs[fmt.Sprintf("stop-%d", n)] {
				n++
			}
			ev.ID = fmt.Sprintf("stop-%d", n)
		}

	case KindClose:
		if ev.ID == "" {
			ev.ID = "close-" + ev.Block
		}
	}

	if ev.ID != "" && usedIDs[ev.ID] {
		return RecordEvent{}, fmt.Errorf("%w: %s already exists", ErrDuplicateRecord, ev.ID)
	}
	return ev, nil
}

// AppendRecordEvent validates, deduplicates, and appends one event line to jsonlPath.
func AppendRecordEvent(jsonlPath string, ev RecordEvent) ([]RecordEvent, RecordEvent, error) {
	existing, err := ReadRecordLog(jsonlPath)
	if err != nil {
		return nil, RecordEvent{}, err
	}
	prepared, err := PrepareRecordEvent(existing, ev)
	if err != nil {
		return nil, RecordEvent{}, err
	}
	line, err := MarshalRecordEvent(prepared)
	if err != nil {
		return nil, RecordEvent{}, err
	}
	f, err := os.OpenFile(jsonlPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, RecordEvent{}, err
	}
	_, writeErr := f.WriteString(line)
	closeErr := f.Close()
	if writeErr != nil {
		return nil, RecordEvent{}, writeErr
	}
	if closeErr != nil {
		return nil, RecordEvent{}, closeErr
	}
	return append(existing, prepared), prepared, nil
}

// AppendRecordIfPresent appends ev to `<base>/.tmp/<run>/run.jsonl` and re-renders `run.md`
// only when `run.jsonl` already exists. If `run.jsonl` does not exist, it returns (false, nil)
// without creating any files.
func AppendRecordIfPresent(base, run string, ev RecordEvent) (bool, error) {
	jsonlPath, mdPath := RecordPaths(base, run)
	if _, err := os.Stat(jsonlPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	all, _, err := AppendRecordEvent(jsonlPath, ev)
	if err != nil {
		return false, err
	}
	rendered := RenderRecordMarkdown(all)
	if err := os.WriteFile(mdPath, []byte(rendered), 0o644); err != nil {
		return true, err
	}
	return true, nil
}

func sameSliceUpdate(cur *SliceState, ev RecordEvent) bool {
	if ev.Status != cur.Status {
		return false
	}
	if ev.Title != "" && ev.Title != cur.Title {
		return false
	}
	if ev.DoneWhen != "" && ev.DoneWhen != cur.DoneWhen {
		return false
	}
	if ev.Lane != "" && ev.Lane != cur.Lane {
		return false
	}
	if ev.Commit != "" && ev.Commit != cur.Commit {
		return false
	}
	if ev.PR != "" && ev.PR != cur.PR {
		return false
	}
	if len(ev.DependsOn) > 0 && !slices.Equal(ev.DependsOn, cur.DependsOn) {
		return false
	}
	return true
}

func sameLaneUpdate(cur *LaneState, ev RecordEvent) bool {
	if ev.Status != cur.Status {
		return false
	}
	if ev.Worktree != "" && ev.Worktree != cur.Worktree {
		return false
	}
	if ev.Base != "" && ev.Base != cur.Base {
		return false
	}
	if len(ev.Owns) > 0 && !slices.Equal(ev.Owns, cur.Owns) {
		return false
	}
	if len(ev.Deny) > 0 && !slices.Equal(ev.Deny, cur.Deny) {
		return false
	}
	return true
}

// SliceState holds the folded state of one slice.
type SliceState struct {
	Slice     int    `json:"slice"`
	Title     string `json:"title"`
	DoneWhen  string `json:"done_when"`
	Lane      string `json:"lane,omitempty"`
	DependsOn []int  `json:"depends_on,omitempty"`
	Status    string `json:"status"`
	Commit    string `json:"commit,omitempty"`
	PR        string `json:"pr,omitempty"`
}

// LaneState holds the folded state of one lane.
type LaneState struct {
	Lane     string   `json:"lane"`
	Worktree string   `json:"worktree"`
	Base     string   `json:"base"`
	Owns     []string `json:"owns,omitempty"`
	Deny     []string `json:"deny,omitempty"`
	Status   string   `json:"status"`
}

// DispatchState represents a working dispatched block.
type DispatchState struct {
	Block string `json:"block"`
	Lane  string `json:"lane"`
	Role  string `json:"role"`
	Model string `json:"model"`
	Cwd   string `json:"cwd,omitempty"`
	At    string `json:"at"`
}

// BoundState holds the current failure or round count for one bound.
type BoundState struct {
	Slice int    `json:"slice"`
	Gate  string `json:"gate"`
	Fail  int    `json:"fail"`
	Max   int    `json:"max"`
	Left  int    `json:"left"`
}

// RoundState holds a summarized round record for tick output.
type RoundState struct {
	At       string        `json:"at"`
	Slice    int           `json:"slice"`
	Round    int           `json:"round"`
	Role     string        `json:"role"`
	Model    string        `json:"model"`
	Verdict  string        `json:"verdict"`
	Commit   string        `json:"commit,omitempty"`
	Checks   []RecordCheck `json:"checks,omitempty"`
	Cost     *int          `json:"cost,omitempty"`
	Findings *int          `json:"findings,omitempty"`
}

// DecisionState holds one active shared-context decision for the run.
type DecisionState struct {
	At       string `json:"at"`
	Topic    string `json:"topic,omitempty"`
	By       string `json:"by,omitempty"`
	Text     string `json:"text"`
	Evidence string `json:"evidence,omitempty"`
}

// DistillState holds one upward distillation candidate for the outer loop.
type DistillState struct {
	At       string `json:"at"`
	Target   string `json:"target"`
	Text     string `json:"text"`
	Evidence string `json:"evidence,omitempty"`
}

// StopState holds one stop event.
type StopState struct {
	At     string `json:"at"`
	Bound  string `json:"bound"`
	Proved string `json:"proved"`
}

// TickState is the deterministic aggregation of `.tmp/<task>/run.jsonl`.
type TickState struct {
	V             int             `json:"v"`
	Run           string          `json:"run"`
	Goal          string          `json:"goal,omitempty"`
	GoalDoneWhen  string          `json:"goal_done_when,omitempty"`
	OwningRecord  string          `json:"owning_record,omitempty"`
	Host          string          `json:"host,omitempty"`
	Clock         string          `json:"clock,omitempty"`
	Slices        []SliceState    `json:"slices"`
	SliceCounts   map[string]int  `json:"slice_counts"`
	Lanes         []LaneState     `json:"lanes"`
	WorkingBlocks []DispatchState `json:"working_blocks"`
	Bounds        []BoundState    `json:"bounds"`
	Rounds        int             `json:"rounds"`
	LatestRound   *RoundState     `json:"latest_round,omitempty"`
	Notes         int             `json:"notes"`
	Decisions     []DecisionState `json:"decisions,omitempty"`
	Distill       []DistillState  `json:"distill,omitempty"`
	Stops         []StopState     `json:"stops"`
}

func applySliceEvent(m map[int]*SliceState, ev RecordEvent) {
	s, ok := m[ev.Slice]
	if !ok {
		s = &SliceState{Slice: ev.Slice}
		m[ev.Slice] = s
	}
	if ev.Title != "" {
		s.Title = ev.Title
	}
	if ev.DoneWhen != "" {
		s.DoneWhen = ev.DoneWhen
	}
	if ev.Lane != "" {
		s.Lane = ev.Lane
	}
	if len(ev.DependsOn) > 0 {
		s.DependsOn = slices.Clone(ev.DependsOn)
	}
	if ev.Status != "" {
		s.Status = ev.Status
	}
	if ev.Commit != "" {
		s.Commit = ev.Commit
	}
	if ev.PR != "" {
		s.PR = ev.PR
	}
}

func applyLaneEvent(m map[string]*LaneState, ev RecordEvent) *LaneState {
	l, ok := m[ev.Lane]
	if !ok {
		l = &LaneState{Lane: ev.Lane}
		m[ev.Lane] = l
	}
	if ev.Worktree != "" {
		l.Worktree = ev.Worktree
	}
	if ev.Base != "" {
		l.Base = ev.Base
	}
	if len(ev.Owns) > 0 {
		l.Owns = slices.Clone(ev.Owns)
	}
	if len(ev.Deny) > 0 {
		l.Deny = slices.Clone(ev.Deny)
	}
	if ev.Status != "" {
		l.Status = ev.Status
	}
	return l
}

// NoProgressMax is the per-slice progress bound from the autoloop skill: a slice stops after
// this many rounds in a row whose findings count does not beat the slice's best so far. The
// writer's gates are the train set and the verifier's findings the held-out test, so a slice
// runs while the test improves rather than for a fixed number of rounds (decision 0010).
const NoProgressMax = 2

// NoProgressGate names the progress bound in tick output.
const NoProgressGate = "no progress"

type sliceProgress struct {
	best   int
	streak int
}

// AggregateTick folds a validated run event log into TickState.
func AggregateTick(events []RecordEvent) TickState {
	state := TickState{
		V:             RecordVersion,
		SliceCounts:   make(map[string]int),
		Slices:        []SliceState{},
		Lanes:         []LaneState{},
		WorkingBlocks: []DispatchState{},
		Bounds:        []BoundState{},
		Stops:         []StopState{},
	}

	slicesMap := make(map[int]*SliceState)
	lanesMap := make(map[string]*LaneState)
	var laneOrder []string

	type boundKey struct {
		slice int
		gate  string
	}
	boundsMap := make(map[boundKey]*BoundState)
	var boundOrder []boundKey
	progress := make(map[int]*sliceProgress)
	var progressOrder []int
	var dispatches []DispatchState

	for _, ev := range events {
		switch ev.Kind {
		case KindRun:
			state.Run = ev.Run
			state.Goal = ev.Goal
			state.GoalDoneWhen = ev.GoalDoneWhen
			state.OwningRecord = ev.OwningRecord
			state.Host = ev.Host
			state.Clock = ev.Clock

		case KindSlice:
			applySliceEvent(slicesMap, ev)

		case KindLane:
			_, existed := lanesMap[ev.Lane]
			l := applyLaneEvent(lanesMap, ev)
			if !existed {
				laneOrder = append(laneOrder, ev.Lane)
			}
			if l.Status != "" && l.Status != "working" {
				dispatches = removeLaneDispatches(dispatches, ev.Lane)
			}

		case KindDispatch:
			dispatches = append(dispatches, DispatchState{
				Block: ev.Block,
				Lane:  ev.Lane,
				Role:  ev.Role,
				Model: ev.Model,
				Cwd:   ev.Cwd,
				At:    ev.At,
			})

		case KindRound:
			state.Rounds++
			r := RoundState{
				At:       ev.At,
				Slice:    ev.Slice,
				Round:    ev.Round,
				Role:     ev.Role,
				Model:    ev.Model,
				Verdict:  ev.Verdict,
				Commit:   ev.Commit,
				Checks:   slices.Clone(ev.Checks),
				Cost:     ev.Cost,
				Findings: ev.Findings,
			}
			state.LatestRound = &r
			if ev.Findings != nil {
				p, seen := progress[ev.Slice]
				switch {
				case !seen:
					progress[ev.Slice] = &sliceProgress{best: *ev.Findings}
					progressOrder = append(progressOrder, ev.Slice)
				case *ev.Findings < p.best:
					p.best = *ev.Findings
					p.streak = 0
				default:
					p.streak++
				}
			}
			lane := ev.Lane
			if lane == "" {
				if s, ok := slicesMap[ev.Slice]; ok {
					lane = s.Lane
				}
			}
			dispatches = settleDispatch(dispatches, ev.Block, lane, ev.Role)

		case KindNote:
			state.Notes++

		case KindDecision:
			state.Decisions = append(state.Decisions, DecisionState{
				At:       ev.At,
				Topic:    ev.Topic,
				By:       ev.By,
				Text:     ev.Text,
				Evidence: ev.Evidence,
			})

		case KindDistill:
			state.Distill = append(state.Distill, DistillState{
				At:       ev.At,
				Target:   ev.Target,
				Text:     ev.Text,
				Evidence: ev.Evidence,
			})

		case KindBound:
			k := boundKey{slice: ev.Slice, gate: ev.Gate}
			b, ok := boundsMap[k]
			if !ok {
				b = &BoundState{Slice: ev.Slice, Gate: ev.Gate}
				boundsMap[k] = b
				boundOrder = append(boundOrder, k)
			}
			b.Fail = *ev.Fail
			b.Max = *ev.Max
			left := b.Max - b.Fail
			if left < 0 {
				left = 0
			}
			b.Left = left

		case KindStop:
			state.Stops = append(state.Stops, StopState{
				At:     ev.At,
				Bound:  ev.Bound,
				Proved: ev.Proved,
			})

		case KindClose:
			dispatches = removeBlockDispatches(dispatches, ev.Block)
		}
	}

	sliceNums := make([]int, 0, len(slicesMap))
	for n := range slicesMap {
		sliceNums = append(sliceNums, n)
	}
	sort.Ints(sliceNums)
	for _, n := range sliceNums {
		s := *slicesMap[n]
		state.Slices = append(state.Slices, s)
		state.SliceCounts[s.Status]++
	}

	for _, name := range laneOrder {
		state.Lanes = append(state.Lanes, *lanesMap[name])
	}

	state.WorkingBlocks = dispatches

	for _, k := range boundOrder {
		state.Bounds = append(state.Bounds, *boundsMap[k])
	}
	sort.Ints(progressOrder)
	for _, n := range progressOrder {
		if _, hasExplicit := boundsMap[boundKey{slice: n, gate: NoProgressGate}]; hasExplicit {
			continue
		}
		streak := progress[n].streak
		left := NoProgressMax - streak
		if left < 0 {
			left = 0
		}
		state.Bounds = append(state.Bounds, BoundState{
			Slice: n,
			Gate:  NoProgressGate,
			Fail:  streak,
			Max:   NoProgressMax,
			Left:  left,
		})
	}

	return state
}

func removeBlockDispatches(dispatches []DispatchState, block string) []DispatchState {
	if block == "" {
		return dispatches
	}
	out := dispatches[:0]
	for _, d := range dispatches {
		if d.Block != block {
			out = append(out, d)
		}
	}
	return out
}

func removeLaneDispatches(dispatches []DispatchState, lane string) []DispatchState {
	out := dispatches[:0]
	for _, d := range dispatches {
		if d.Lane != lane {
			out = append(out, d)
		}
	}
	return out
}

func settleDispatch(dispatches []DispatchState, block, lane, role string) []DispatchState {
	if block != "" {
		for i, d := range dispatches {
			if d.Block == block {
				return append(dispatches[:i], dispatches[i+1:]...)
			}
		}
	}
	if lane != "" {
		for i, d := range dispatches {
			if d.Lane == lane && d.Role == role {
				return append(dispatches[:i], dispatches[i+1:]...)
			}
		}
	}
	var matching []int
	for i, d := range dispatches {
		if d.Role == role {
			matching = append(matching, i)
		}
	}
	if len(matching) == 1 {
		i := matching[0]
		return append(dispatches[:i], dispatches[i+1:]...)
	}
	return dispatches
}

// RenderTick formats TickState into a one-screen summary.
func RenderTick(state TickState) string {
	var b strings.Builder
	goal := nonEmptyOr(state.Goal, "none")
	fmt.Fprintf(&b, "run: %s — %s\n", state.Run, goal)

	if len(state.Slices) == 0 {
		b.WriteString("slices: none\n")
	} else {
		var parts []string
		for _, st := range []string{"done", "working", "queued", "blocked", "stopped"} {
			if c := state.SliceCounts[st]; c > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", c, st))
			}
		}
		fmt.Fprintf(&b, "slices: %s (total %d)\n", strings.Join(parts, ", "), len(state.Slices))
	}

	if len(state.Lanes) == 0 {
		b.WriteString("lanes: none\n")
	} else {
		var parts []string
		for _, l := range state.Lanes {
			parts = append(parts, fmt.Sprintf("%s (%s)", l.Lane, l.Status))
		}
		fmt.Fprintf(&b, "lanes: %s\n", strings.Join(parts, ", "))
	}

	if len(state.WorkingBlocks) == 0 {
		b.WriteString("working blocks: none\n")
	} else {
		var parts []string
		for _, wb := range state.WorkingBlocks {
			parts = append(parts, fmt.Sprintf("%s (%s, role=%s, model=%s)", wb.Block, wb.Lane, wb.Role, wb.Model))
		}
		fmt.Fprintf(&b, "working blocks: %s\n", strings.Join(parts, "; "))
	}

	if len(state.Bounds) == 0 {
		b.WriteString("bounds left: none\n")
	} else {
		var parts []string
		for _, bd := range state.Bounds {
			parts = append(parts, fmt.Sprintf("slice %d %s %d/%d (%d left)", bd.Slice, bd.Gate, bd.Fail, bd.Max, bd.Left))
		}
		fmt.Fprintf(&b, "bounds left: %s\n", strings.Join(parts, "; "))
	}

	if state.LatestRound == nil {
		b.WriteString("latest round: none\n")
	} else {
		lr := state.LatestRound
		commit := nonEmptyOr(lr.Commit, "none")
		if IsValidFullSHA(commit) {
			commit = short12(commit)
		}
		fmt.Fprintf(&b, "latest round: slice %d round %d %s %s (%s)\n", lr.Slice, lr.Round, lr.Role, lr.Verdict, commit)
	}

	if len(state.Stops) == 0 {
		b.WriteString("stops: none\n")
	} else {
		var parts []string
		for _, st := range state.Stops {
			parts = append(parts, fmt.Sprintf("%s (%s)", st.Bound, st.Proved))
		}
		fmt.Fprintf(&b, "stops: %s\n", strings.Join(parts, "; "))
	}

	if len(state.Decisions) > 0 {
		var parts []string
		for _, d := range state.Decisions {
			if d.Topic != "" {
				parts = append(parts, fmt.Sprintf("[%s] %s", d.Topic, d.Text))
			} else {
				parts = append(parts, d.Text)
			}
		}
		fmt.Fprintf(&b, "decisions: %s\n", strings.Join(parts, "; "))
	}

	if len(state.Distill) > 0 {
		var parts []string
		for _, d := range state.Distill {
			parts = append(parts, fmt.Sprintf("[%s] %s", d.Target, d.Text))
		}
		fmt.Fprintf(&b, "distill: %s\n", strings.Join(parts, "; "))
	}

	return b.String()
}

// RenderRecordMarkdown deterministically renders `.tmp/<task>/run.md` from a validated event log.
func RenderRecordMarkdown(events []RecordEvent) string {
	var runEv RecordEvent
	slicesMap := make(map[int]*SliceState)
	lanesMap := make(map[string]*LaneState)
	var laneOrder []string
	var rounds []RecordEvent
	var notes []RecordEvent
	var decisions []RecordEvent
	var distills []RecordEvent
	type boundKey struct {
		slice int
		gate  string
	}
	boundsMap := make(map[boundKey]BoundState)
	var boundOrder []boundKey
	var stops []RecordEvent

	for _, ev := range events {
		switch ev.Kind {
		case KindRun:
			runEv = ev
		case KindSlice:
			applySliceEvent(slicesMap, ev)
		case KindLane:
			_, existed := lanesMap[ev.Lane]
			applyLaneEvent(lanesMap, ev)
			if !existed {
				laneOrder = append(laneOrder, ev.Lane)
			}
		case KindRound:
			rounds = append(rounds, ev)
		case KindNote:
			notes = append(notes, ev)
		case KindDecision:
			decisions = append(decisions, ev)
		case KindDistill:
			distills = append(distills, ev)
		case KindBound:
			k := boundKey{slice: ev.Slice, gate: ev.Gate}
			if _, ok := boundsMap[k]; !ok {
				boundOrder = append(boundOrder, k)
			}
			left := *ev.Max - *ev.Fail
			if left < 0 {
				left = 0
			}
			boundsMap[k] = BoundState{
				Slice: ev.Slice,
				Gate:  ev.Gate,
				Fail:  *ev.Fail,
				Max:   *ev.Max,
				Left:  left,
			}
		case KindStop:
			stops = append(stops, ev)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Run record: %s\n\n", runEv.Run)
	fmt.Fprintf(&b, "Rendered from `.tmp/%s/run.jsonl`. Do not edit by hand; write through `uta loop record`.\n\n", runEv.Run)
	fmt.Fprintf(&b, "- Owning record: %s\n", nonEmptyOr(runEv.OwningRecord, "none"))
	fmt.Fprintf(&b, "- Host: %s\n", nonEmptyOr(runEv.Host, "none"))
	fmt.Fprintf(&b, "- Clock: %s\n", nonEmptyOr(runEv.Clock, "none"))
	fmt.Fprintf(&b, "- Goal: %s\n", nonEmptyOr(runEv.Goal, "none"))
	fmt.Fprintf(&b, "- Goal done-when: %s\n\n", nonEmptyOr(runEv.GoalDoneWhen, "none"))

	b.WriteString("## Slice queue\n\n")
	b.WriteString("| # | Slice | Done-when | Lane | Depends on | Status | Commit | PR |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	sliceNums := make([]int, 0, len(slicesMap))
	for n := range slicesMap {
		sliceNums = append(sliceNums, n)
	}
	sort.Ints(sliceNums)
	for _, n := range sliceNums {
		s := slicesMap[n]
		deps := "none"
		if len(s.DependsOn) > 0 {
			depStrs := make([]string, len(s.DependsOn))
			for i, d := range s.DependsOn {
				depStrs[i] = strconv.Itoa(d)
			}
			deps = strings.Join(depStrs, ", ")
		}
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s | %s |\n",
			s.Slice,
			mdCell(s.Title),
			mdCell(s.DoneWhen),
			mdCell(nonEmptyOr(s.Lane, "-")),
			deps,
			mdCell(s.Status),
			mdCell(nonEmptyOr(s.Commit, "-")),
			mdCell(nonEmptyOr(s.PR, "-")),
		)
	}

	b.WriteString("\n## Lanes and ownership\n\n")
	b.WriteString("| Lane | Worktree | Base commit | Owns | Do not touch | Status |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- |\n")
	for _, name := range laneOrder {
		l := lanesMap[name]
		owns := "-"
		if len(l.Owns) > 0 {
			owns = strings.Join(l.Owns, ", ")
		}
		deny := "-"
		if len(l.Deny) > 0 {
			deny = strings.Join(l.Deny, ", ")
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n",
			mdCell(l.Lane),
			mdCell(l.Worktree),
			mdCell(l.Base),
			mdCell(owns),
			mdCell(deny),
			mdCell(l.Status),
		)
	}

	b.WriteString("\n## Rounds\n\n")
	b.WriteString("| Time | Slice | Round | Role | Model | Verdict | Commit | Evidence | Cost |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, r := range rounds {
		evidence := "none"
		if len(r.Checks) > 0 {
			entries := make([]string, len(r.Checks))
			for i, c := range r.Checks {
				entries[i] = fmt.Sprintf("%s => %d", c.Cmd, c.Exit)
			}
			evidence = strings.Join(entries, "; ")
		}
		cost := "-"
		if r.Cost != nil {
			cost = strconv.Itoa(*r.Cost)
		}
		verdict := r.Verdict
		if r.Findings != nil {
			verdict = fmt.Sprintf("%s (%d findings)", r.Verdict, *r.Findings)
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %s | %s | %s | %s | %s | %s |\n",
			mdCell(r.At),
			r.Slice,
			r.Round,
			mdCell(r.Role),
			mdCell(r.Model),
			mdCell(verdict),
			mdCell(nonEmptyOr(r.Commit, "none")),
			mdCell(evidence),
			cost,
		)
	}

	b.WriteString("\n## Decisions and handoffs\n\n")
	if len(notes) == 0 && len(decisions) == 0 {
		b.WriteString("- none\n")
	} else {
		for _, d := range decisions {
			prefix := d.At
			if d.Topic != "" {
				prefix += " [" + mdInline(d.Topic) + "]"
			}
			if d.By != "" {
				prefix += " " + mdInline(d.By)
			}
			if d.Evidence != "" {
				fmt.Fprintf(&b, "- %s: %s (evidence: %s)\n", prefix, mdInline(d.Text), mdInline(d.Evidence))
			} else {
				fmt.Fprintf(&b, "- %s: %s\n", prefix, mdInline(d.Text))
			}
		}
		for _, n := range notes {
			if n.By != "" {
				fmt.Fprintf(&b, "- %s %s: %s\n", n.At, n.By, mdInline(n.Text))
			} else {
				fmt.Fprintf(&b, "- %s: %s\n", n.At, mdInline(n.Text))
			}
		}
	}

	if len(distills) > 0 {
		b.WriteString("\n## Distillation candidates\n\n")
		for _, d := range distills {
			if d.Evidence != "" {
				fmt.Fprintf(&b, "- %s [%s]: %s (evidence: %s)\n", d.At, mdInline(d.Target), mdInline(d.Text), mdInline(d.Evidence))
			} else {
				fmt.Fprintf(&b, "- %s [%s]: %s\n", d.At, mdInline(d.Target), mdInline(d.Text))
			}
		}
	}

	b.WriteString("\n## Bounds\n\n")
	if len(boundOrder) == 0 {
		b.WriteString("- none\n")
	} else {
		for _, k := range boundOrder {
			bd := boundsMap[k]
			fmt.Fprintf(&b, "- Slice %d gate failures: `%s` %d/%d\n", bd.Slice, mdInline(bd.Gate), bd.Fail, bd.Max)
		}
	}

	b.WriteString("\n## Stops\n\n")
	if len(stops) == 0 {
		b.WriteString("- none\n")
	} else {
		for _, st := range stops {
			fmt.Fprintf(&b, "- %s: %s — proved: %s\n", st.At, mdInline(st.Bound), mdInline(st.Proved))
		}
	}

	return b.String()
}

func nonEmptyOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func mdInline(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

func mdCell(s string) string {
	s = mdInline(s)
	return strings.ReplaceAll(s, "|", `\|`)
}
