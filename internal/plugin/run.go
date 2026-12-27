// Package plugin runs agent-manager's Lua plugins: the ones that ship with a
// release and the ones in the user's own plugin folder. A plugin registers
// what it adds through the am table, and the rest of the manager uses the
// result as if it were built in.
package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/arnodel/golua/lib/base"
	"github.com/arnodel/golua/lib/mathlib"
	"github.com/arnodel/golua/lib/packagelib"
	"github.com/arnodel/golua/lib/stringlib"
	"github.com/arnodel/golua/lib/tablelib"
	"github.com/arnodel/golua/lib/utf8lib"
	rt "github.com/arnodel/golua/runtime"
)

const (
	// tickLimit ends a stuck loop in about 0.05s and a stuck string.find in
	// about 0.15s. It counts Lua's own work, not time spent in a host function.
	tickLimit   = 10_000_000
	memoryLimit = 64 << 20
	// stepTimeout bounds a step that nothing else gives a deadline.
	stepTimeout = 900 * time.Millisecond
)

var errTooLong = errors.New("it was stopped, it took too long")

// run is a Lua state with a plugin's code in it. Each step of a CLI gets one of
// its own, so a slow step never holds up another. An open panel keeps one until
// it closes or fails, so nothing survives a call that was cut off.
type run struct {
	ctx context.Context
	lua *rt.Runtime
	// cli and panel are the tables the plugin handed am.cli and am.panel.
	cli   *rt.Table
	panel *rt.Table
	// column, keys and timers are what am.column, am.key and am.every were
	// given. loaded ends the time in which they can be.
	column rt.Value
	keys   []listKey
	timers []*timer
	loaded bool
	// live is what this state draws for, nil for any other use.
	live *Live
	// life ends with the state, and with it every program am.run started.
	life context.Context
	// programs counts what am.run was given and has not called back for, slots
	// is room for those that run at the same time, and round is the timer the
	// current call belongs to.
	programs int
	slots    chan struct{}
	round    *timer
	// hostErr is the last failure of a host function, kept so the caller gets
	// the error itself rather than the text Lua carries.
	hostErr error
	// late says where a step was when its time ran out.
	late    string
	cleanup []func()
}

// call loads the plugin's source and hands the state to use, all within one
// set of limits.
func (p Plugin) call(ctx context.Context, use func(*run) error) error {
	r := newRun()
	defer r.close()
	return r.within(ctx, func() error {
		if err := r.load(p.chunk(), p.text); err != nil {
			return err
		}
		return use(r)
	})
}

func newRun() *run {
	r := &run{lua: rt.New(io.Discard)}
	for _, lib := range []packagelib.Loader{base.LibLoader, stringlib.LibLoader, tablelib.LibLoader, mathlib.LibLoader, utf8lib.LibLoader} {
		if table, _ := lib.Load(r.lua); lib.Name != "" {
			r.lua.SetEnv(r.lua.GlobalEnv(), lib.Name, table)
		}
	}
	for _, blocking := range []string{"dofile", "loadfile", "collectgarbage"} {
		r.lua.SetEnv(r.lua.GlobalEnv(), blocking, rt.NilValue)
	}
	r.lua.SetEnv(r.lua.GlobalEnv(), "am", r.api())
	return r
}

func (r *run) close() {
	for _, clean := range r.cleanup {
		clean()
	}
}

func (r *run) load(name, source string) error {
	chunk, err := r.lua.CompileAndLoadLuaChunk(name, []byte(source), rt.TableValue(r.lua.GlobalEnv()))
	if err != nil {
		return err
	}
	_, err = rt.Call1(r.lua.MainThread(), rt.FunctionValue(chunk))
	r.loaded = true
	return err
}

// within runs do under a set of limits of its own. A host function's failure
// comes back as it was; any other error is the plugin's own.
func (r *run) within(ctx context.Context, do func() error) (err error) {
	r.ctx, r.hostErr, r.late = ctx, nil, ""
	defer func() {
		// A bug in the Lua engine must not take the manager down with it.
		if broken := recover(); broken != nil {
			err = &luaError{fmt.Sprintf("the Lua engine failed: %v", broken)}
		}
	}()
	limits := rt.RuntimeContextDef{HardLimits: rt.RuntimeResources{Cpu: tickLimit, Memory: memoryLimit}}
	_, err = r.lua.MainThread().CallContext(limits, do)
	return r.explain(err)
}

// luaError is a failure of the plugin itself, which counts against it.
type luaError struct{ reason string }

func (e *luaError) Error() string { return e.reason }

func (r *run) explain(err error) error {
	if err == nil {
		return nil
	}
	reason := strings.TrimPrefix(err.Error(), "error: ")
	switch {
	case r.late != "":
		reason = r.late
	case strings.HasPrefix(reason, "CPU limit"):
		reason = "it was stopped, it kept running without finishing"
	case strings.HasPrefix(reason, "memory limit"):
		reason = fmt.Sprintf("it was stopped, it used more than %d MB of memory", memoryLimit>>20)
	}
	if r.hostErr != nil && strings.HasSuffix(reason, r.hostErr.Error()) {
		return r.hostErr
	}
	return &luaError{reason}
}

// checkTime ends a step past stepTimeout. pcall catches that like any error,
// so what is left of the tick limit goes too, and the plugin's next turn ends.
func (r *run) checkTime(t *rt.Thread, function string) {
	if !errors.Is(context.Cause(r.ctx), errTooLong) {
		return
	}
	if r.late == "" {
		r.late = fmt.Sprintf("%s: %s was still being called after %s", errTooLong, function, stepTimeout)
	}
	t.RequireCPU(tickLimit / 10)
	t.TerminateContext("%s", r.late)
}

// host makes a Go function a plugin can call.
func (r *run) host(name string, do func(args []rt.Value) ([]rt.Value, error)) rt.Value {
	function := rt.NewGoFunction(func(t *rt.Thread, c *rt.GoCont) (rt.Cont, error) {
		t.RequireCPU(100)
		r.checkTime(t, name)
		out, err := do(c.Etc())
		r.checkTime(t, name)
		if err != nil {
			var misuse *luaError
			if !errors.As(err, &misuse) {
				r.hostErr = err
			}
			return nil, errors.New(err.Error())
		}
		return c.PushingNext(t.Runtime, out...), nil
	}, name, 0, true)
	rt.SolemnlyDeclareCompliance(rt.ComplyCpuSafe|rt.ComplyMemSafe|rt.ComplyIoSafe, function)
	return rt.FunctionValue(function)
}
