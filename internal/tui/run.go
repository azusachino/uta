package tui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/azusachino/uta/internal/cli"
)

// Run starts model on the environment's streams. The interactive gate is the
// caller's business: a caller that reaches here has already asked Interactive.
func Run(env *cli.Env, model tea.Model) error {
	_, err := tea.NewProgram(model, tea.WithInput(env.Stdin), tea.WithOutput(env.Stdout)).Run()
	return err
}
