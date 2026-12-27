package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/YoanWai/agent-manager/internal/keybind"
	"github.com/YoanWai/agent-manager/internal/status"
	rt "github.com/arnodel/golua/runtime"
)

const (
	// maxPrograms is how many programs of one panel run at a time.
	maxPrograms = 8
	// maxWaiting is how many of them can wait for their turn.
	maxWaiting = 1000
	// maxOutput is how much of a program's output is kept.
	maxOutput      = 16 << 20
	programTimeout = 10 * time.Second
)

// Panel is a part of the manager's screen a plugin draws, with keys of its own.
type Panel struct {
	Plugin
	Title string
	// Key opens and closes the panel from the list.
	Key string
	// Keys are the panel's own keys, each with what it does.
	Keys [][2]string
}

// PanelMoves are the keys that move a panel's cursor or leave it, which the
// manager answers itself.
var PanelMoves = []string{"up", "down", "k", "j", "pgup", "pgdn", "home", "end", "esc", "ctrl+c"}

// PanelStyles are the styles a panel's text can have.
// A session's status is one too, in the color the list gives it.
var PanelStyles = []string{"", "bright", "muted", "subtle", "accent", "ok", "warn", "error",
	status.Starting, status.Working, status.Waiting, status.Finished, status.Idle, status.Errored, status.Dead, status.Flagged}

// describe reads what am.panel was given.
func (r *run) describe(panel *Panel) error {
	if r.panel.Get(str("view")).Type() != rt.FunctionType {
		return &luaError{"panel: want a function named view"}
	}
	if err := each(r.panel, func(key, value rt.Value) error {
		name, _ := key.ToString()
		switch name {
		case "title":
			return r.decode("panel.title", value, reflect.ValueOf(&panel.Title).Elem(), "")
		case "key":
			var err error
			panel.Key, err = r.keyName("panel.key", value)
			return err
		case "open", "update", "view":
			if value.Type() != rt.FunctionType {
				return &luaError{fmt.Sprintf("panel.%s: want a function, got a %s", name, value.TypeName())}
			}
			return nil
		case "keys":
			return r.describeKeys(panel, value)
		}
		return &luaError{fmt.Sprintf("panel: unknown key %q", name)}
	}); err != nil {
		return err
	}
	if panel.Key == "" {
		return &luaError{"panel: want a key that opens it"}
	}
	return nil
}

func (r *run) describeKeys(panel *Panel, value rt.Value) error {
	list, ok := value.TryTable()
	if !ok {
		return &luaError{"panel.keys: want a list"}
	}
	for i := int64(1); i <= list.Len(); i++ {
		at := fmt.Sprintf("panel.keys[%d]", i)
		entry, ok := list.Get(rt.IntValue(i)).TryTable()
		if !ok || entry.Get(rt.IntValue(3)).Type() != rt.FunctionType {
			return &luaError{at + ": want a key, what it does and a function"}
		}
		key, err := r.keyName(at+"[1]", entry.Get(rt.IntValue(1)))
		if err != nil {
			return err
		}
		if slices.Contains(PanelMoves, key) || slices.ContainsFunc(panel.Keys, func(taken [2]string) bool { return taken[0] == key }) {
			return &luaError{fmt.Sprintf("%s: the key %q is already in use in a panel", at, key)}
		}
		var does string
		if err := r.decode(at+"[2]", entry.Get(rt.IntValue(2)), reflect.ValueOf(&does).Elem(), ""); err != nil {
			return err
		}
		panel.Keys = append(panel.Keys, [2]string{key, does})
	}
	return nil
}

func (r *run) keyName(at string, value rt.Value) (string, error) {
	var name string
	if err := r.decode(at, value, reflect.ValueOf(&name).Elem(), ""); err != nil {
		return "", err
	}
	key, err := keybind.Parse(name)
	if err != nil {
		return "", &luaError{fmt.Sprintf("%s: %v", at, err)}
	}
	return key.String(), nil
}

// World is what a panel can see of the manager.
type World struct {
	// Selected is the id of the session under the list's cursor.
	Selected string
	Sessions []Session
}

type Session struct{ ID, Name, Tool, Status, Directory, Group string }

// Line is one line a panel drew. The cursor stops on those with an ID.
type Line struct {
	ID    string
	Spans []Span
}

// Span is text in one of PanelStyles, cut or filled to Width when it has one.
type Span struct {
	Text, Style string
	Width       int
}

// Drawn is what a panel last drew and what it asked for since.
type Drawn struct {
	Lines []Line
	// Cells is what to show on the list's rows, by session.
	Cells map[string]Span
	// Requests are Focus, Select, Spawn and Confirm values, in order.
	Requests []any
	// Err is a failure since the last time.
	Err error
	// Off is why the plugin is switched off, empty while it runs.
	Off string
}

// Focus asks to open a session.
type Focus struct{ ID string }

// Spawn asks to start a session.
type Spawn struct {
	Name      string `lua:"name"`
	Tool      string `lua:"tool"`
	Directory string `lua:"directory"`
	Worktree  bool   `lua:"worktree"`
	Model     string `lua:"model"`
	Effort    string `lua:"effort"`
	Prompt    string `lua:"prompt"`
}

// Confirm asks the user a question; Live.Accept passes on a yes.
type Confirm struct {
	Question string
	yes      event
}

// event is one call into an open panel.
type event struct {
	name string
	// from is the state the call belongs to. A panel that failed since has
	// another, which knows nothing of it.
	from *run
	do   func(*run) error
}

// Live is an open panel, or a plugin's part of the session list while the
// manager runs. A worker of its own runs the plugin, so what calls these
// methods never waits for it.
type Live struct {
	Panel
	list  bool
	ctx   context.Context
	close context.CancelFunc
	wake  chan struct{}
	ready chan struct{}

	mu     sync.Mutex
	queue  []event
	world  World
	drawn  Drawn
	unseen bool

	// The worker's own: the Lua state, and what the current call asked for.
	state *run
	asked []any
	seen  World
}

// Open starts the panel.
func (p Panel) Open(world World) *Live { return open(p, false, world) }

func open(p Panel, list bool, world World) *Live {
	l := &Live{Panel: p, list: list, world: world, wake: make(chan struct{}, 1), ready: make(chan struct{}, 1)}
	l.ctx, l.close = context.WithCancel(context.Background())
	l.push(event{name: "open"})
	go l.work()
	return l
}

func (l *Live) Close() { l.close() }

// See passes on a change in the manager. Changes that come in while the plugin
// is busy reach it as one.
func (l *Live) See(world World) {
	l.mu.Lock()
	l.world = world
	waiting := l.unseen
	l.unseen = true
	l.mu.Unlock()
	if !waiting {
		l.push(event{name: "update", do: func(r *run) error {
			if l.list {
				return nil
			}
			return r.optional("update")
		}})
	}
}

// Press runs one of the panel's keys on the line under the cursor.
func (l *Live) Press(key, line string) {
	index := slices.IndexFunc(l.Keys, func(own [2]string) bool { return own[0] == key })
	l.push(event{name: "key " + key, do: func(r *run) error {
		if l.list {
			return r.callLua(r.keys[index].run)
		}
		entry := r.panel.Get(str("keys")).AsTable().Get(rt.IntValue(int64(index + 1))).AsTable()
		argument := rt.NilValue
		if line != "" {
			argument = str(line)
		}
		return r.callLua(entry.Get(rt.IntValue(3)), argument)
	}})
}

// Accept answers a Confirm with yes.
func (l *Live) Accept(asked Confirm) { l.push(asked.yes) }

// Next waits for the panel to draw or ask for something. It returns false once
// the panel is closed.
func (l *Live) Next() (Drawn, bool) {
	select {
	case <-l.ctx.Done():
		return Drawn{}, false
	case <-l.ready:
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	drawn := l.drawn
	l.drawn.Requests, l.drawn.Err = nil, nil
	return drawn, true
}

func (l *Live) push(e event) {
	l.mu.Lock()
	l.queue = append(l.queue, e)
	l.mu.Unlock()
	signal(l.wake)
}

func signal(waiting chan struct{}) {
	select {
	case waiting <- struct{}{}:
	default:
	}
}

func (l *Live) work() {
	defer l.drop()
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-l.wake:
		}
		for l.ctx.Err() == nil && l.next() {
		}
	}
}

// next runs the oldest event and draws the panel after it. A failure starts
// the plugin over, until it has failed often enough to be switched off.
func (l *Live) next() bool {
	l.mu.Lock()
	if len(l.queue) == 0 {
		l.mu.Unlock()
		return false
	}
	e := l.queue[0]
	l.queue = l.queue[1:]
	l.seen = l.world
	if e.name == "update" {
		l.unseen = false
	}
	l.mu.Unlock()
	if e.from != nil && e.from != l.state {
		return true
	}
	if err := l.off(); err != nil {
		l.mu.Lock()
		l.drawn.Off = err.Error()
		l.mu.Unlock()
		signal(l.ready)
		return true
	}
	var drawn Drawn
	err := l.start()
	if err == nil && e.do != nil {
		err = l.handle(e.name, e.do)
	}
	switch {
	case err != nil:
	case l.list:
		err = l.handle("am.column", func(r *run) (err error) {
			drawn.Cells, err = r.cells()
			return err
		})
	default:
		err = l.handle("view", func(r *run) error {
			result, err := rt.Call1(r.lua.MainThread(), r.panel.Get(str("view")))
			if err != nil {
				return err
			}
			drawn.Lines, err = r.lines(result)
			return err
		})
	}
	if err == nil {
		l.publish(drawn, nil)
		return true
	}
	l.drop()
	l.mu.Lock()
	l.queue, l.unseen = []event{{name: "open"}}, false
	l.mu.Unlock()
	l.publish(Drawn{}, err)
	return true
}

// start loads the plugin if it is not running.
func (l *Live) start() error {
	if l.state != nil {
		return nil
	}
	l.state = newRun()
	l.state.live = l
	life, end := context.WithCancel(l.ctx)
	l.state.life, l.state.cleanup, l.state.slots = life, []func(){end}, make(chan struct{}, maxPrograms)
	err := l.handle("open", func(r *run) error {
		if err := r.load(l.chunk(), l.text); err != nil || l.list {
			return err
		}
		return r.optional("open")
	})
	if err == nil && l.list {
		for _, t := range l.state.timers {
			go l.tick(life.Done(), l.state, t)
		}
	}
	return err
}

func (l *Live) drop() {
	if l.state != nil {
		l.state.close()
	}
	l.state, l.asked = nil, nil
}

// handle runs one call within the limits. Nobody but the user can deal with
// what goes wrong here, so every failure is the plugin's.
func (l *Live) handle(name string, do func(*run) error) error {
	ctx, cancel := context.WithTimeoutCause(l.ctx, stepTimeout, errTooLong)
	defer cancel()
	err := l.state.within(ctx, func() error { return do(l.state) })
	var own *luaError
	if err != nil && !errors.As(err, &own) {
		err = &luaError{err.Error()}
	}
	return l.judge(name, err)
}

// publish hands on what the plugin drew. The list is repainted only when a cell
// changed, since a column's programs come back one by one.
func (l *Live) publish(drawn Drawn, err error) {
	l.mu.Lock()
	same := l.list && err == nil && len(l.asked) == 0 && maps.Equal(l.drawn.Cells, drawn.Cells)
	l.drawn.Requests = append(l.drawn.Requests, l.asked...)
	if err == nil {
		l.drawn.Lines, l.drawn.Cells = drawn.Lines, drawn.Cells
	} else {
		l.drawn.Err = err
	}
	l.mu.Unlock()
	l.asked = nil
	if !same {
		signal(l.ready)
	}
}

func (r *run) optional(name string) error {
	if function := r.panel.Get(str(name)); !function.IsNil() {
		return r.callLua(function)
	}
	return nil
}

func (r *run) callLua(function rt.Value, arguments ...rt.Value) error {
	_, err := rt.Call1(r.lua.MainThread(), function, arguments...)
	return err
}

// lines reads what a panel's view returned: a list of lines, each a string or
// a table of spans, themselves a string or a text, style and width.
func (r *run) lines(value rt.Value) ([]Line, error) {
	list, ok := value.TryTable()
	if !ok {
		return nil, &luaError{"view: want a list of lines, got a " + value.TypeName()}
	}
	lines := make([]Line, 0, list.Len())
	for i := int64(1); i <= list.Len(); i++ {
		at, entry := fmt.Sprintf("line %d", i), list.Get(rt.IntValue(i))
		if text, ok := entry.TryString(); ok {
			lines = append(lines, Line{Spans: []Span{{Text: text}}})
			continue
		}
		table, ok := entry.TryTable()
		if !ok {
			return nil, &luaError{at + ": want a string or a table, got a " + entry.TypeName()}
		}
		var line Line
		if id := table.Get(str("id")); !id.IsNil() {
			if line.ID, ok = id.TryString(); !ok {
				return nil, &luaError{at + ": want a string for its id"}
			}
		}
		for j := int64(1); j <= table.Len(); j++ {
			span, err := r.span(at, table.Get(rt.IntValue(j)))
			if err != nil {
				return nil, err
			}
			line.Spans = append(line.Spans, span)
		}
		lines = append(lines, line)
	}
	return lines, nil
}

func (r *run) span(at string, value rt.Value) (Span, error) {
	r.lua.RequireCPU(10)
	if text, ok := value.TryString(); ok {
		return Span{Text: text}, nil
	}
	table, ok := value.TryTable()
	if !ok {
		return Span{}, &luaError{at + ": want text or a table of text, style and width"}
	}
	var span Span
	if span.Text, ok = table.Get(rt.IntValue(1)).TryString(); !ok {
		return Span{}, &luaError{at + ": want text first in a table of text, style and width"}
	}
	if style := table.Get(rt.IntValue(2)); !style.IsNil() {
		if span.Style, ok = style.TryString(); !ok || !slices.Contains(PanelStyles, span.Style) {
			name, _ := style.ToString()
			return Span{}, &luaError{fmt.Sprintf("%s: no style named %q", at, name)}
		}
	}
	if width := table.Get(rt.IntValue(3)); !width.IsNil() {
		whole, ok := width.TryInt()
		if !ok || whole < 0 || whole > 1000 {
			return Span{}, &luaError{at + ": want a width from 0 to 1000"}
		}
		span.Width = int(whole)
	}
	return span, nil
}

// inPanel makes a host function that only an open panel can call.
func (r *run) inPanel(name string, do func([]rt.Value) ([]rt.Value, error)) rt.Value {
	return r.host(name, func(args []rt.Value) ([]rt.Value, error) {
		if r.live == nil {
			return nil, &luaError{name + " works in a function that agent-manager calls, not while the file loads"}
		}
		return do(args)
	})
}

func (r *run) sessionTable(session Session) rt.Value {
	return r.toLua(map[string]any{
		"id": session.ID, "name": session.Name, "tool": session.Tool,
		"status": session.Status, "directory": session.Directory, "group": session.Group,
	})
}

func (r *run) sessions([]rt.Value) ([]rt.Value, error) {
	list := rt.NewTable()
	for i, session := range r.live.seen.Sessions {
		list.Set(rt.IntValue(int64(i+1)), r.sessionTable(session))
	}
	return []rt.Value{rt.TableValue(list)}, nil
}

func (r *run) selected([]rt.Value) ([]rt.Value, error) {
	for _, session := range r.live.seen.Sessions {
		if session.ID == r.live.seen.Selected {
			return []rt.Value{r.sessionTable(session)}, nil
		}
	}
	return []rt.Value{rt.NilValue}, nil
}

func (r *run) focus(args []rt.Value) ([]rt.Value, error) {
	id, err := textArg(args, 0, "a session's id")
	if err == nil {
		r.live.asked = append(r.live.asked, Focus{ID: id})
	}
	return nil, err
}

func (r *run) spawn(args []rt.Value) ([]rt.Value, error) {
	if len(args) == 0 {
		return nil, &luaError{"am.spawn takes a table"}
	}
	var request Spawn
	if err := r.decode("am.spawn", args[0], reflect.ValueOf(&request).Elem(), "lua"); err != nil {
		return nil, err
	}
	if request.Name == "" || request.Directory == "" {
		return nil, &luaError{"am.spawn: want a name and a directory"}
	}
	r.live.asked = append(r.live.asked, request)
	return nil, nil
}

func (r *run) confirm(args []rt.Value) ([]rt.Value, error) {
	question, err := textArg(args, 0, "a question")
	if err != nil {
		return nil, err
	}
	if len(args) < 2 || args[1].Type() != rt.FunctionType {
		return nil, &luaError{"argument 2: want the function to call on a yes"}
	}
	then := args[1]
	r.live.asked = append(r.live.asked, Confirm{Question: question, yes: event{
		name: "am.confirm", from: r, do: func(r *run) error { return r.callLua(then) },
	}})
	return nil, nil
}

// runProgram starts a program and hands its result to a function once it ends,
// so a slow one holds up neither the panel nor the manager.
func (r *run) runProgram(args []rt.Value) ([]rt.Value, error) {
	var command []string
	options := struct {
		Directory string `lua:"directory"`
		Timeout   int64  `lua:"timeout"`
	}{Timeout: int64(programTimeout / time.Second)}
	if len(args) != 3 || args[2].Type() != rt.FunctionType {
		return nil, &luaError{"am.run takes a list of words, a table of options and a function"}
	}
	if err := r.decode("the command", args[0], reflect.ValueOf(&command).Elem(), ""); err != nil {
		return nil, err
	}
	if err := r.decode("the options", args[1], reflect.ValueOf(&options).Elem(), "lua"); err != nil {
		return nil, err
	}
	if len(command) == 0 || options.Timeout <= 0 || options.Timeout > 3600 {
		return nil, &luaError{"am.run: want a command, and a timeout from 1 to 3600 seconds"}
	}
	if r.programs >= maxWaiting {
		return nil, &luaError{fmt.Sprintf("am.run: %d programs are waiting already", maxWaiting)}
	}
	r.programs++
	round := r.round
	if round != nil {
		round.programs++
	}
	life, live, then, slots := r.life, r.live, args[2], r.slots
	go func() {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-life.Done():
			return
		}
		ctx, stop := context.WithTimeout(life, time.Duration(options.Timeout)*time.Second)
		defer stop()
		result := execute(ctx, command, options.Directory, options.Timeout)
		live.push(event{name: "am.run " + command[0], from: r, do: func(r *run) error {
			r.programs--
			if round != nil {
				round.programs--
			}
			return r.during(round, then, r.toLua(result))
		}})
	}()
	return nil, nil
}

// execute runs a program to its end. The result's error is there whenever the
// program did not succeed.
func execute(ctx context.Context, command []string, directory string, seconds int64) map[string]any {
	var stdout, stderr capped
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = directory, &stdout, &stderr, time.Second
	err := cmd.Run()
	result := map[string]any{"stdout": stdout.String(), "stderr": stderr.String()}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		result["error"] = fmt.Sprintf("%s did not finish within %d s", command[0], seconds)
	case stdout.full || stderr.full:
		result["error"] = fmt.Sprintf("%s printed more than %d MB", command[0], maxOutput>>20)
	case err != nil:
		said, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		result["error"] = strings.TrimSuffix(fmt.Sprintf("%s: %v: %s", command[0], err, said), ": ")
	}
	return result
}

// capped keeps the first maxOutput bytes, so a program that never stops
// printing cannot use up the manager's memory.
type capped struct {
	bytes.Buffer
	full bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.full = c.full || c.Len()+len(p) > maxOutput; c.full {
		return len(p), nil
	}
	return c.Buffer.Write(p)
}
