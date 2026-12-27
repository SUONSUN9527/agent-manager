// Package clis is every agent CLI the manager supports. Those built in have a
// folder each, which holds all that is particular to the CLI, and a line
// below. The others are plugins, which add to these or replace one by its name.
package clis

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/YoanWai/agent-manager/clis/antigravity"
	"github.com/YoanWai/agent-manager/clis/claude"
	commandcode "github.com/YoanWai/agent-manager/clis/command-code"
	"github.com/YoanWai/agent-manager/clis/copilot"
	"github.com/YoanWai/agent-manager/clis/cursor"
	"github.com/YoanWai/agent-manager/clis/gemini"
	"github.com/YoanWai/agent-manager/clis/grok"
	"github.com/YoanWai/agent-manager/clis/hermes"
	"github.com/YoanWai/agent-manager/clis/kiro"
	"github.com/YoanWai/agent-manager/clis/muse"
	"github.com/YoanWai/agent-manager/clis/omp"
	"github.com/YoanWai/agent-manager/clis/opencode"
	"github.com/YoanWai/agent-manager/clis/pi"
	"github.com/YoanWai/agent-manager/internal/config"
	"github.com/YoanWai/agent-manager/internal/plugin"
	"github.com/YoanWai/agent-manager/internal/status"
	"github.com/YoanWai/agent-manager/plugins"
)

// folders lists the CLIs in the order the pickers show them.
var folders = []struct {
	name string
	cli  func() (config.CLI, error)
}{
	{"claude", claude.CLI},
	{"opencode", opencode.CLI},
	{"grok", grok.CLI},
	{"gemini", gemini.CLI},
	{"pi", pi.CLI},
	{"antigravity", antigravity.CLI},
	{"command-code", commandcode.CLI},
	{"copilot", copilot.CLI},
	{"cursor", cursor.CLI},
	{"hermes", hermes.CLI},
	{"kiro", kiro.CLI},
	{"muse", muse.CLI},
	{"omp", omp.CLI},
}

// Default is the configuration: these CLIs and those the plugins add, beside
// the manager's own tools. A plugin of the user's that does not load is left
// out, so one mistake in it cannot stop the manager from starting.
func Default() (config.Config, error) {
	byName := make(map[string]config.CLI, len(folders))
	for i, folder := range folders {
		cli, err := folder.cli()
		if err != nil {
			return config.Config{}, fmt.Errorf("clis/%s/cli.toml: %w", folder.name, err)
		}
		// The gaps leave a plugin room between two of these.
		cli.Order = (i + 1) * 10
		byName[folder.name] = cli
	}
	bundled, err := plugin.Find(plugins.Bundled)
	if err != nil {
		return config.Config{}, err
	}
	for _, p := range bundled {
		if byName[p.Name], err = p.CLI(); err != nil {
			return config.Config{}, err
		}
	}
	dir, err := config.Dir()
	if err != nil {
		return config.Config{}, err
	}
	own, err := plugin.Find(os.DirFS(filepath.Join(dir, "plugins")))
	if err != nil {
		return config.Config{}, err
	}
	for _, p := range own {
		cli, err := p.CLI()
		if errors.Is(err, plugin.ErrNoCLI) {
			continue
		}
		if err == nil {
			// The manager compiles every pattern at once, so a bad one is
			// caught here, while it can still be pinned on its plugin.
			_, err = status.NewEngine(config.Config{CLIs: map[string]config.CLI{p.Name: cli}})
		}
		if err != nil {
			p.Refused(err)
			continue
		}
		byName[p.Name] = cli
	}
	return config.New(byName)
}
