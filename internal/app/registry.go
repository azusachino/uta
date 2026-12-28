package app

import (
	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/feature/git"
	"github.com/azusachino/uta/internal/feature/host"
	"github.com/azusachino/uta/internal/feature/kb"
	"github.com/azusachino/uta/internal/feature/loop"
	"github.com/azusachino/uta/internal/feature/policy"
	"github.com/azusachino/uta/internal/feature/pr"
	"github.com/azusachino/uta/internal/feature/repo"
	"github.com/azusachino/uta/internal/feature/runner"
	"github.com/azusachino/uta/internal/feature/scratch"
	"github.com/azusachino/uta/internal/feature/site"
	"github.com/azusachino/uta/internal/feature/skills"
	"github.com/azusachino/uta/internal/feature/toolchain"
	"github.com/azusachino/uta/internal/feature/trilium"
	"github.com/azusachino/uta/internal/feature/version"
	"github.com/spf13/cobra"
)

// Feature constructs a top-level command group from the shared Env.
type Feature func(env *cli.Env) *cobra.Command

// features is the single registry of uta command groups.
// Add new packages under internal/feature/ here; features never import app or each other.
var features = []Feature{
	version.Command,
	host.Command,
	loop.Command,
	policy.Command,
	git.Command,
	pr.Command,
	repo.Command,
	runner.Command,
	kb.Command,
	scratch.Command,
	skills.Command,
	toolchain.Command,
	trilium.Command,
	site.Command,
}
