package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"reflect"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/YoanWai/agent-manager/internal/agentsession"
	"github.com/YoanWai/agent-manager/internal/catalog"
	"github.com/YoanWai/agent-manager/internal/config"
	"github.com/YoanWai/agent-manager/internal/hooks"
	"github.com/YoanWai/agent-manager/internal/mcpreg"
	"github.com/YoanWai/agent-manager/internal/sessionreport"
	rt "github.com/arnodel/golua/runtime"
)

const (
	fileName = "plugin.lua"
	// maxFailures in a row switch a plugin off until the manager restarts.
	maxFailures = 3
)

// validName is what a plugin's folder may be called. A CLI plugin's name ends
// up in command lines and in session rows.
var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Plugin is one plugin's code.
type Plugin struct {
	Name string
	text string
}

func New(name, text string) Plugin { return Plugin{Name: name, text: text} }

// Find reads the plugins in dir, a folder each, less any it cannot read.
func Find(dir fs.FS) ([]Plugin, error) {
	files, err := fs.Glob(dir, "*/"+fileName)
	if err != nil {
		return nil, err
	}
	var found []Plugin
	for _, file := range files {
		p := New(path.Dir(file), "")
		text, err := fs.ReadFile(dir, file)
		if err != nil {
			p.Refused(fmt.Errorf("%s did not load: %w", p, err))
			continue
		}
		p.text = string(text)
		found = append(found, p)
	}
	return found, nil
}

func (p Plugin) checkName() error {
	if !validName.MatchString(p.Name) || p.Name == config.TerminalTool {
		return fmt.Errorf("plugin %q: a name takes lowercase letters, digits and dashes", p.Name)
	}
	return nil
}

// steps are the functions a CLI plugin can have, each with the config.Adapter
// field it fills.
var steps = map[string]func(Plugin, *config.Adapter){
	"prepare":       func(p Plugin, a *config.Adapter) { a.Prepare = p.prepare },
	"mcp":           func(p Plugin, a *config.Adapter) { a.MCP = p.mcp },
	"report":        func(p Plugin, a *config.Adapter) { a.Report = p.report },
	"conversations": func(p Plugin, a *config.Adapter) { a.Conversations = agentsession.Listing(p.conversations) },
	"models":        func(p Plugin, a *config.Adapter) { a.Models = p.models },
}

// ErrNoCLI is what CLI returns for a plugin that adds something else.
var ErrNoCLI = errors.New("the plugin registers no CLI")

// CLI runs the plugin and returns the CLI it registers.
func (p Plugin) CLI() (config.CLI, error) {
	var cli config.CLI
	if err := p.checkName(); err != nil {
		return cli, err
	}
	noCLI := false
	err := p.call(context.Background(), func(r *run) error {
		switch {
		case r.cli == nil && r.panel == nil && !r.addsToList():
			return &luaError{"it adds nothing: it calls none of am.cli, am.panel, am.column, am.key and am.every"}
		case r.cli == nil:
			noCLI = true
			return nil
		}
		settings := rt.NewTable()
		if err := each(r.cli, func(key, value rt.Value) error {
			name, _ := key.ToString()
			if value.Type() != rt.FunctionType {
				if name == "order" {
					order, _ := value.TryInt()
					cli.Order = int(order)
					return nil
				}
				settings.Set(key, value)
				return nil
			}
			fill, known := steps[name]
			if !known {
				return &luaError{fmt.Sprintf("agent-manager calls no function named %q", name)}
			}
			fill(p, &cli.Adapter)
			return nil
		}); err != nil {
			return err
		}
		return r.decode(p.Name, rt.TableValue(settings), reflect.ValueOf(&cli).Elem(), "toml")
	})
	if err != nil {
		return config.CLI{}, fmt.Errorf("%s did not load: %w", p, err)
	}
	if noCLI {
		return config.CLI{}, ErrNoCLI
	}
	return cli, nil
}

// step calls one of the plugin's functions with what arguments makes, and
// hands its result to read while the Lua state is still there.
func (p Plugin) step(ctx context.Context, name string, arguments func(*run) []rt.Value, read func(*run, rt.Value) error) error {
	if err := p.off(); err != nil {
		return err
	}
	err := p.call(ctx, func(r *run) error {
		result, err := rt.Call1(r.lua.MainThread(), r.cli.Get(str(name)), arguments(r)...)
		if err != nil {
			return err
		}
		return read(r, result)
	})
	return p.judge(name, err)
}

func (p Plugin) commandStep(ctx context.Context, name string, arguments func(*run) []rt.Value) (string, error) {
	var command string
	err := p.step(ctx, name, arguments, func(r *run, result rt.Value) error {
		return r.decode("its result", result, reflect.ValueOf(&command).Elem(), "")
	})
	return command, err
}

func brief() (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(context.Background(), stepTimeout, errTooLong)
}

func (p Plugin) prepare(command string) (string, error) {
	ctx, cancel := brief()
	defer cancel()
	return p.commandStep(ctx, "prepare", func(*run) []rt.Value { return []rt.Value{str(command)} })
}

func (p Plugin) mcp(ctx context.Context, exe, _, command string, _ map[string]string) (string, error) {
	return p.commandStep(ctx, "mcp", func(*run) []rt.Value {
		server := table("name", str(mcpreg.ServerName), "exe", str(exe), "session_env", str(hooks.EnvSessionID))
		return []rt.Value{str(command), rt.TableValue(server)}
	})
}

func (p Plugin) report(target sessionreport.Target, command string, env map[string]string) (string, error) {
	ctx, cancel := brief()
	defer cancel()
	return p.commandStep(ctx, "report", func(r *run) []rt.Value {
		launch := r.launchTable(target.Cwd, env)
		launch.Set(str("report_command"), r.reportCommand(target))
		return []rt.Value{str(command), rt.TableValue(launch)}
	})
}

// conversations leaves out an id the plugin should not have returned, since
// ids reach command lines.
func (p Plugin) conversations(query agentsession.Query) ([]agentsession.Candidate, error) {
	ctx, cancel := brief()
	defer cancel()
	var listed []struct {
		ID   string `lua:"id"`
		Time int64  `lua:"time"`
	}
	err := p.step(ctx, "conversations", func(r *run) []rt.Value {
		launch := r.launchTable(query.Cwd, query.Env)
		if !query.Since.IsZero() {
			launch.Set(str("since"), rt.IntValue(query.Since.UnixNano()))
		}
		return []rt.Value{rt.TableValue(launch)}
	}, func(r *run, result rt.Value) error {
		return r.decode("its result", result, reflect.ValueOf(&listed).Elem(), "lua")
	})
	if err != nil {
		return nil, err
	}
	var found []agentsession.Candidate
	for _, entry := range listed {
		if agentsession.ValidSessionID(entry.ID) && !query.Claimed[entry.ID] {
			found = append(found, agentsession.Candidate{ID: entry.ID, ModTime: time.Unix(0, entry.Time)})
		}
	}
	return found, nil
}

func (p Plugin) models(ctx context.Context, command, dir string, vars map[string]string) (catalog.Catalog, error) {
	var offered catalog.Catalog
	err := p.step(ctx, "models", func(r *run) []rt.Value {
		launch := r.launchTable(dir, vars)
		launch.Set(str("jsonrpc"), r.jsonrpc(command, dir, vars))
		return []rt.Value{rt.TableValue(launch)}
	}, func(r *run, result rt.Value) error {
		return r.decode("its result", result, reflect.ValueOf(&offered).Elem(), "json")
	})
	if err != nil {
		return catalog.Catalog{}, err
	}
	return offered, nil
}

// Problem is a plugin that is not running, and why.
type Problem struct {
	Title  string
	Plugin string
	Reason string
}

// pluginStep is one function of a plugin. Each is counted apart, so one that
// always fails is not covered for by another that works.
type pluginStep struct {
	Plugin
	step string
}

// health is how each plugin has been doing in this process.
var health = struct {
	sync.Mutex
	failures map[pluginStep]int
	problems map[Plugin]Problem
}{failures: map[pluginStep]int{}, problems: map[Plugin]Problem{}}

// Problems lists the plugins that did not load or were switched off, by name.
func Problems() []Problem {
	health.Lock()
	defer health.Unlock()
	list := make([]Problem, 0, len(health.problems))
	for _, problem := range health.problems {
		list = append(list, problem)
	}
	slices.SortFunc(list, func(a, b Problem) int { return cmp.Compare(a.Plugin, b.Plugin) })
	return list
}

func (p Plugin) problem(reason string) Problem {
	title := "Plugin " + p.Name
	if p.Own() {
		title = "Your " + ConfigFile
	}
	return Problem{Title: title + " is not running", Plugin: p.Name, Reason: reason}
}

// Refused records a plugin the manager goes on without.
func (p Plugin) Refused(err error) {
	health.Lock()
	defer health.Unlock()
	health.problems[p] = p.problem(err.Error())
}

func (p Plugin) off() error {
	health.Lock()
	defer health.Unlock()
	if problem, isOff := health.problems[p]; isOff {
		return errors.New(problem.Reason)
	}
	return nil
}

// judge counts the plugin's own failures and switches it off at the third in
// a row. A file it could not read or a CLI that gave no answer is not one.
func (p Plugin) judge(step string, err error) error {
	health.Lock()
	defer health.Unlock()
	at := pluginStep{p, step}
	var own *luaError
	if !errors.As(err, &own) {
		if err == nil {
			delete(health.failures, at)
		}
		return err
	}
	err = fmt.Errorf("%s failed in %s: %w", p, step, err)
	health.failures[at]++
	if health.failures[at] >= maxFailures {
		health.problems[p] = p.problem(fmt.Sprintf("%s is switched off until agent-manager restarts, it failed %d times in a row: %s: %s", p, maxFailures, step, own.reason))
	}
	return err
}
