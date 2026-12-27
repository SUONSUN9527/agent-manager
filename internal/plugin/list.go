package plugin

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"time"

	"github.com/YoanWai/agent-manager/internal/keybind"
	rt "github.com/arnodel/golua/runtime"
)

// ConfigFile is the user's own Lua, beside the plugins folder.
const ConfigFile = "init.lua"

// pluginsDir holds the user's plugins.
const pluginsDir = "plugins"

// List is what a plugin adds to the session list: a cell on its rows and keys.
type List struct {
	Plugin
	// Keys are the keys it wants, each with what it does.
	Keys [][2]string
}

// Offer is what one plugin adds to the manager's screen, nil where it adds
// nothing.
type Offer struct {
	Panel *Panel
	List  *List
}

// Load runs the user's own Lua in dir and then the plugins by name. One that
// does not load is recorded as a problem and left out.
func Load(dir fs.FS) ([]Offer, error) {
	var found []Plugin
	own := New(ConfigFile, "")
	text, err := fs.ReadFile(dir, ConfigFile)
	switch {
	case err == nil:
		own.text = string(text)
		found = append(found, own)
	case !errors.Is(err, fs.ErrNotExist):
		own.Refused(fmt.Errorf("%s did not load: %w", own, err))
	}
	folder, err := fs.Sub(dir, pluginsDir)
	if err != nil {
		return nil, err
	}
	installed, err := Find(folder)
	if err != nil {
		return nil, err
	}
	var offers []Offer
	for _, p := range append(found, installed...) {
		offer, err := p.offer()
		if err != nil {
			p.Refused(err)
			continue
		}
		offers = append(offers, offer)
	}
	return offers, nil
}

func (p Plugin) offer() (Offer, error) {
	var offer Offer
	if !p.Own() {
		if err := p.checkName(); err != nil {
			return offer, err
		}
	}
	ctx, cancel := brief()
	defer cancel()
	err := p.call(ctx, func(r *run) error {
		if r.panel != nil {
			offer.Panel = &Panel{Plugin: p, Title: p.Name}
			if err := r.describe(offer.Panel); err != nil {
				return err
			}
		}
		if r.addsToList() {
			offer.List = &List{Plugin: p}
			for _, bound := range r.keys {
				offer.List.Keys = append(offer.List.Keys, bound.name)
			}
		}
		return nil
	})
	if err != nil {
		err = fmt.Errorf("%s did not load: %w", p, err)
	}
	return offer, err
}

// Start runs what the plugin adds to the list until it is closed.
func (l List) Start(world World) *Live {
	return open(Panel{Plugin: l.Plugin, Keys: l.Keys}, true, world)
}

// Select asks to move the list's cursor to a session.
type Select struct{ ID string }

type listKey struct {
	name [2]string
	run  rt.Value
}

// timer is one am.every. programs counts what its last round is waiting for.
type timer struct {
	every    time.Duration
	run      rt.Value
	programs int
}

func (r *run) addsToList() bool {
	return !r.column.IsNil() || len(r.keys) > 0 || len(r.timers) > 0
}

// atLoad makes a host function that registers something, which only counts
// while the file itself runs.
func (r *run) atLoad(name string, do func([]rt.Value) error) rt.Value {
	return r.host(name, func(args []rt.Value) ([]rt.Value, error) {
		if r.loaded {
			return nil, &luaError{name + " works at the top level of the file, not in a function called later"}
		}
		return nil, do(args)
	})
}

func (r *run) setColumn(args []rt.Value) error {
	if len(args) != 1 || args[0].Type() != rt.FunctionType || !r.column.IsNil() {
		return &luaError{"am.column takes one function, once per file"}
	}
	r.column = args[0]
	return nil
}

func (r *run) addKey(args []rt.Value) error {
	if len(args) != 3 || args[2].Type() != rt.FunctionType {
		return &luaError{"am.key takes a key, what it does and a function"}
	}
	spec, err := textArg(args, 0, "a key")
	if err != nil {
		return err
	}
	does, err := textArg(args, 1, "what the key does")
	if err != nil {
		return err
	}
	key, err := keybind.Parse(spec)
	if err != nil {
		return &luaError{"am.key: " + err.Error()}
	}
	for _, bound := range r.keys {
		if bound.name[0] == key.String() {
			return &luaError{fmt.Sprintf("am.key: %q is bound twice", key)}
		}
	}
	r.keys = append(r.keys, listKey{[2]string{key.String(), does}, args[2]})
	return nil
}

// addTimer takes nothing under 5 seconds: a plugin may work for almost two
// seconds each time, and its rounds must not pile up.
func (r *run) addTimer(args []rt.Value) error {
	if len(args) != 2 || args[1].Type() != rt.FunctionType {
		return &luaError{"am.every takes a number of seconds and a function"}
	}
	seconds, ok := args[0].TryInt()
	if !ok || seconds < 5 || seconds > 86400 {
		return &luaError{"am.every: want whole seconds from 5 to 86400"}
	}
	r.timers = append(r.timers, &timer{every: time.Duration(seconds) * time.Second, run: args[1]})
	return nil
}

func (r *run) selectSession(args []rt.Value) ([]rt.Value, error) {
	id, err := textArg(args, 0, "a session's id")
	if err == nil {
		r.live.asked = append(r.live.asked, Select{ID: id})
	}
	return nil, err
}

// tick calls a timer's function now and then every so often, for as long as
// the state it belongs to lives. A round still waiting for its programs makes
// the next one wait.
func (l *Live) tick(life <-chan struct{}, r *run, t *timer) {
	ticker := time.NewTicker(t.every)
	defer ticker.Stop()
	for {
		l.push(event{name: "am.every", from: r, do: func(r *run) error {
			if t.programs > 0 {
				return nil
			}
			return r.during(t, t.run)
		}})
		select {
		case <-life:
			return
		case <-ticker.C:
		}
	}
}

// during calls a function whose programs count for a timer, if any.
func (r *run) during(t *timer, function rt.Value, arguments ...rt.Value) error {
	r.round = t
	defer func() { r.round = nil }()
	return r.callLua(function, arguments...)
}

// cells asks the plugin what to show on each session's row.
func (r *run) cells() (map[string]Span, error) {
	cells := map[string]Span{}
	if r.column.IsNil() {
		return cells, nil
	}
	for _, session := range r.live.seen.Sessions {
		result, err := rt.Call1(r.lua.MainThread(), r.column, r.sessionTable(session))
		if err != nil {
			return nil, err
		}
		if result.IsNil() {
			continue
		}
		if cells[session.ID], err = r.span("column", result); err != nil {
			return nil, err
		}
	}
	return cells, nil
}

// Own reports the user's own file, which is not a plugin somebody made.
func (p Plugin) Own() bool { return p.Name == ConfigFile }

func (p Plugin) String() string {
	if p.Own() {
		return "your " + ConfigFile
	}
	return fmt.Sprintf("plugin %q", p.Name)
}

// chunk is how Lua's own messages name the file.
func (p Plugin) chunk() string {
	if p.Own() {
		return ConfigFile
	}
	return path.Join(p.Name, fileName)
}
