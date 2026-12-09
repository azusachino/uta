package repo

import (
	"fmt"
	"slices"
	"strings"

	"github.com/azusachino/uta/internal/cli"
	"github.com/azusachino/uta/internal/tui"
	"github.com/azusachino/uta/internal/workstation"
)

// pickSelection opens the catalog picker and returns what the person chose: one
// entry name, or a group's name, never both. The picker is reached only by an
// explicit flag because a missing argument already means "the whole catalog" for
// these verbs, and a selected name or group beside it would be silently dropped.
func pickSelection(env *cli.Env, cat *workstation.Catalog, given []string, group, title string) (names []string, pickedGroup string, err error) {
	if len(given) > 0 || group != "" {
		return nil, "", &cli.ExitError{
			Code: cli.ExitUsage,
			Err:  fmt.Errorf("--pick chooses the selection, so it cannot be combined with names or -g"),
		}
	}
	if !tui.Interactive(env) {
		return nil, "", &cli.ExitError{
			Code: cli.ExitUsage,
			Err:  fmt.Errorf("--pick needs UTA_INTERACTIVE=1 and a terminal on both stdin and stdout"),
		}
	}

	items := make([]tui.PickerItem, 0, len(cat.RepoOrder)+len(cat.Groups))
	for _, name := range cat.RepoOrder {
		repo := cat.Repos[name]
		desc := strings.TrimSpace(strings.Join([]string{repo.Class, repo.Gist}, " · "))
		items = append(items, tui.PickerItem{Value: name, Title: name, Desc: desc, Kind: "entry"})
	}
	for _, name := range groupOrder(cat) {
		items = append(items, tui.PickerItem{
			Value: name,
			Title: name,
			Desc:  fmt.Sprintf("group · %d entries", len(cat.Groups[name])),
			Kind:  "group",
		})
	}

	chosen, err := tui.RunPicker(env, title, items, 0, 0)
	if err != nil {
		return nil, "", err
	}
	if chosen.Kind == "group" {
		return nil, chosen.Value, nil
	}
	return []string{chosen.Value}, "", nil
}

// groupOrder sorts group names so the picker's rows do not move between runs.
func groupOrder(cat *workstation.Catalog) []string {
	names := make([]string, 0, len(cat.Groups))
	for name := range cat.Groups {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
