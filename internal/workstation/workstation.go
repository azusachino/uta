package workstation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// CatalogFile is the filename that marks a workstation root.
const CatalogFile = "platform.toml"

// ErrRootNotFound is returned when no platform.toml is found from UTA_ROOT or CWD.
var ErrRootNotFound = errors.New("workstation root not found (no platform.toml)")

// FindRoot resolves the workstation root from UTA_ROOT, or walks up from the
// current working directory until it finds platform.toml.
func FindRoot() (string, error) {
	if envRoot := os.Getenv("UTA_ROOT"); envRoot != "" {
		return ValidateRoot(envRoot)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get working directory: %w", err)
	}
	return FindRootFrom(cwd)
}

// FindRootFrom walks up from startDir until it finds platform.toml.
func FindRootFrom(startDir string) (string, error) {
	dir, err := filepath.Abs(startDir)
	if err != nil {
		return "", fmt.Errorf("resolve path %q: %w", startDir, err)
	}
	for {
		if hasCatalog(dir) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrRootNotFound
		}
		dir = parent
	}
}

// ValidateRoot verifies that dir contains platform.toml and returns its clean absolute path.
func ValidateRoot(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve workstation root %q: %w", dir, err)
	}
	if !hasCatalog(abs) {
		return "", fmt.Errorf("invalid workstation root %q: missing %s", abs, CatalogFile)
	}
	return abs, nil
}

func hasCatalog(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, CatalogFile))
	return err == nil && !info.IsDir()
}
