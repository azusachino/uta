// Package kb implements the `uta kb` command group: checking and fixing KB
// conventions in docs/, syncing dated family index tables, and regenerating
// catalog blocks in AGENTS.md and docs/catalog.md.
package kb

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Frontmatter key order: required keys first, then optional keys in strict order.
var (
	RequiredKeys = []string{
		"title",
		"created",
		"modified",
		"type",
		"status",
		"maturity",
		"tags",
	}
	OptionalKeys = []string{
		"aliases",
		"source",
		"author",
		"severity",
		"date",
		"diataxis",
		"summary",
	}
	FrontmatterOrder = slices.Concat(RequiredKeys, OptionalKeys)
)

var frontmatterOrderSet = toSet(FrontmatterOrder)

// Allowed frontmatter enum values.
var (
	ValidTypes = toSet([]string{
		"documentation",
		"plan",
		"index",
		"playbook",
		"sop",
		"incident",
		"audit",
		"conversation",
		"decision",
		"project",
		"research",
		"pitfall",
		"memory",
	})
	ValidStatuses = toSet([]string{
		"inbox",
		"active",
		"paused",
		"maintained",
		"resolved",
		"superseded",
	})
	ValidMaturities = toSet([]string{"seed", "developing", "stable"})
	ValidDiataxis   = toSet([]string{"tutorial", "how-to", "reference", "explanation"})
)

// typeDiataxis maps document types to their default diataxis value for --fix.
var typeDiataxis = map[string]string{
	"playbook":      "how-to",
	"sop":           "how-to",
	"plan":          "how-to",
	"incident":      "explanation",
	"audit":         "explanation",
	"conversation":  "explanation",
	"decision":      "explanation",
	"documentation": "explanation",
	"project":       "reference",
	"research":      "explanation",
	"pitfall":       "explanation",
	"memory":        "reference",
}

// requiredSections lists lowercase ### section headers required per type.
var requiredSections = map[string][]string{
	"decision": {
		"decision status",
		"context",
		"decision",
		"alternatives considered",
		"consequences",
	},
	"pitfall": {"tried", "why it failed", "do instead"},
}

// dirType maps a type-bearing family directory to its default frontmatter type.
var dirType = map[string]string{
	"playbooks":     "playbook",
	"sops":          "sop",
	"incidents":     "incident",
	"audits":        "audit",
	"plans":         "plan",
	"conversations": "conversation",
	"decisions":     "decision",
	"projects":      "project",
	"research":      "research",
	"pitfalls":      "pitfall",
	"memories":      "memory",
}

// DatedFamilies lists dated KB families in canonical sync-indexes order.
var DatedFamilies = []string{
	"audits",
	"conversations",
	"incidents",
	"pitfalls",
	"plans",
	"research",
}

var datedFamilySet = toSet(DatedFamilies)

// validCallouts lists supported Rspress/GitHub-Alerts container callout types.
var validCallouts = toSet([]string{
	"note",
	"tip",
	"important",
	"warning",
	"danger",
	"info",
	"details",
})

// frozenFamilies are historical records exempt from live make-target and tool-path guards.
// Every file in a frozen family is exempt, index.md included: sync-indexes copies each
// row's title and summary from its record, so an index row is history too. No live
// section in the workstation shares a frozen family's name (docs/runbooks/pitfalls is
// itself a dated family), so no index-only case needs the old stem exemption kept.
// decisions stays frozen: its ADRs name retired tools and targets, and making it live
// fails kb check on 17 existing records.
var frozenFamilies = func() map[string]bool {
	m := toSet(DatedFamilies)
	m["decisions"] = true
	return m
}()

// isFrozen reports whether a doc sits in a frozen family, at any stem.
func isFrozen(docsDir, docPath string) bool {
	section := sectionOf(docsDir, docPath)
	return section != "" && frozenFamilies[section]
}

func toSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, item := range items {
		m[item] = true
	}
	return m
}

// loadTags loads the canonical tag set from tools/tags.toml.
func loadTags(tomlPath string) (map[string]bool, error) {
	var raw map[string]map[string]struct {
		Description string `toml:"description"`
	}
	if _, err := toml.DecodeFile(tomlPath, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", tomlPath, err)
	}
	tags := make(map[string]bool)
	for _, group := range raw {
		for tag := range group {
			tags[tag] = true
		}
	}
	return tags, nil
}

// sectionOf returns the type-bearing family name for a file under docsDir,
// or "" if the file is at docs/ root or outside docsDir.
func sectionOf(docsDir, filePath string) string {
	rel, err := filepath.Rel(docsDir, filePath)
	if err != nil {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	var nonEmpty []string
	for _, p := range parts {
		if p != "" && p != "." {
			nonEmpty = append(nonEmpty, p)
		}
	}
	if len(nonEmpty) < 2 || nonEmpty[0] == ".." {
		return ""
	}
	if nonEmpty[0] == "runbooks" && len(nonEmpty) >= 3 {
		return nonEmpty[1]
	}
	return nonEmpty[0]
}

// tokyoLocation returns the Asia/Tokyo location, falling back to fixed JST (UTC+9).
func tokyoLocation() *time.Location {
	loc, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		return time.FixedZone("JST", 9*3600)
	}
	return loc
}

// formatTokyoLocal formats t in Asia/Tokyo as YYYY-MM-DDTHH:mm.
func formatTokyoLocal(t time.Time) string {
	return t.In(tokyoLocation()).Format("2006-01-02T15:04")
}
