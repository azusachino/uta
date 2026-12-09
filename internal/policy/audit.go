package policy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// AuditRecord is one redacted decision: the verdict and why, never the changed
// paths, labels, environment or config values.
type AuditRecord struct {
	Timestamp string `json:"timestamp"`
	Action    string `json:"action"`
	Repo      string `json:"repo"`
	Verdict   string `json:"verdict"`
	Rule      string `json:"rule"`
	Reason    string `json:"reason"`
}

// AppendAudit appends rec to the JSONL audit log at path, creating it if needed.
func AppendAudit(path string, rec AuditRecord) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode audit record: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("audit dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open audit log: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return fmt.Errorf("write audit log: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close audit log: %w", err)
	}
	return nil
}
