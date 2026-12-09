package loop

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	roundFileRe = regexp.MustCompile(`^round-.*\.md$`)
	roundNumRe  = regexp.MustCompile(`^round-(\d+)`)
)

func roundSortNum(name string) int {
	m := roundNumRe.FindStringSubmatch(name)
	if m == nil {
		return -1
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return -1
	}
	return n
}

type foundReceipt struct {
	file    string
	relPath string
	name    string
	mtime   time.Time
}

// Receipts finds and parses `.tmp/<task>/loop/round-*.md` under fsys, newest first.
func Receipts(fsys fs.FS, rootLabel, only string) []Receipt {
	if _, err := fs.Stat(fsys, ".tmp"); err != nil {
		return []Receipt{}
	}

	var tasks []string
	if only != "" {
		tasks = []string{only}
	} else {
		entries, err := fs.ReadDir(fsys, ".tmp")
		if err != nil {
			return []Receipt{}
		}
		for _, e := range entries {
			tasks = append(tasks, e.Name())
		}
	}

	var found []foundReceipt
	for _, task := range tasks {
		loopRel := ".tmp/" + task + "/loop"
		entries, err := fs.ReadDir(fsys, loopRel)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !roundFileRe.MatchString(name) {
				continue
			}
			rel := loopRel + "/" + name
			info, err := fs.Stat(fsys, rel)
			if err != nil {
				continue
			}
			found = append(found, foundReceipt{
				file:    filepath.Join(rootLabel, ".tmp", task, "loop", name),
				relPath: rel,
				name:    name,
				mtime:   info.ModTime(),
			})
		}
	}

	sortFoundReceipts(found)

	out := make([]Receipt, 0, len(found))
	for _, f := range found {
		data, err := fs.ReadFile(fsys, f.relPath)
		if err != nil {
			continue
		}
		out = append(out, ParseReceipt(f.file, string(data)))
	}
	return out
}

func sortFoundReceipts(found []foundReceipt) {
	sort.Slice(found, func(i, j int) bool {
		if !found[i].mtime.Equal(found[j].mtime) {
			return found[i].mtime.After(found[j].mtime)
		}
		ni, nj := roundSortNum(found[i].name), roundSortNum(found[j].name)
		if ni != nj {
			return ni > nj
		}
		return found[i].name > found[j].name
	})
}

// NewestRoundFile returns the newest `.tmp/<run>/loop/round-*.md` across roots, ignoring
// files last written before since: an older round file cannot be the asking block's output.
func NewestRoundFile(roots []string, run string, since time.Time) (string, bool) {
	if run == "" {
		return "", false
	}
	var found []foundReceipt
	for _, root := range roots {
		if root == "" {
			continue
		}
		loopDir := filepath.Join(root, ".tmp", run, "loop")
		entries, err := os.ReadDir(loopDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !roundFileRe.MatchString(name) {
				continue
			}
			full := filepath.Join(loopDir, name)
			info, err := os.Stat(full)
			if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(since) {
				continue
			}
			found = append(found, foundReceipt{
				file:  full,
				name:  name,
				mtime: info.ModTime(),
			})
		}
	}
	if len(found) == 0 {
		return "", false
	}
	sortFoundReceipts(found)
	return found[0].file, true
}

// Waiting filters list to the latest round per task that has an ask or ended waiting/blocked.
func Waiting(list []Receipt) []Receipt {
	seenTask := make(map[string]bool)
	latest := make([]Receipt, 0, len(list))
	for _, r := range list {
		key := filepath.Dir(r.File)
		if seenTask[key] {
			continue
		}
		seenTask[key] = true
		latest = append(latest, r)
	}
	out := make([]Receipt, 0)
	for _, r := range latest {
		if r.Ask != "" || r.Verdict == "waiting" || r.Verdict == "blocked" {
			out = append(out, r)
		}
	}
	return out
}

// RenderPacket formats waiting receipts as a markdown table or "nothing waits on the owner".
func RenderPacket(list []Receipt, root string) string {
	if len(list) == 0 {
		return "nothing waits on the owner"
	}
	prefix := strings.TrimRight(root, "/") + "/"
	lines := []string{
		"# Release packet",
		"",
		"| Round | Verdict | Waits for |",
		"| --- | --- | --- |",
	}
	for _, r := range list {
		round := strings.Replace(r.File, prefix, "", 1)
		verdict := r.Verdict
		if verdict == "" {
			verdict = "-"
		}
		ask := r.Ask
		if ask == "" {
			ask = "-"
		}
		lines = append(lines, fmt.Sprintf("| %s | %s | %s |", round, verdict, ask))
	}
	return strings.Join(lines, "\n")
}
