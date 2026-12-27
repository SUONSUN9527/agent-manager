package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/YoanWai/agent-manager/internal/agentsession"
	"github.com/YoanWai/agent-manager/internal/catalog"
	"github.com/YoanWai/agent-manager/internal/sessionreport"
	"github.com/YoanWai/agent-manager/internal/tmux"
	rt "github.com/arnodel/golua/runtime"
)

// table makes a Lua table from name and value pairs.
func table(pairs ...any) *rt.Table {
	made := rt.NewTable()
	for i := 0; i < len(pairs); i += 2 {
		made.Set(str(pairs[i].(string)), pairs[i+1].(rt.Value))
	}
	return made
}

func textArg(args []rt.Value, i int, what string) (string, error) {
	if i < len(args) {
		if text, ok := args[i].TryString(); ok {
			return text, nil
		}
	}
	return "", &luaError{fmt.Sprintf("argument %d: want %s, a string", i+1, what)}
}

// api is the am table: what every plugin can call.
func (r *run) api() rt.Value {
	return rt.TableValue(table(
		"cli", r.host("am.cli", func(args []rt.Value) ([]rt.Value, error) {
			if len(args) == 0 || args[0].Type() != rt.TableType || r.cli != nil {
				return nil, &luaError{"am.cli takes one table, once per plugin"}
			}
			r.cli = args[0].AsTable()
			return nil, nil
		}),
		"quote", r.host("am.quote", func(args []rt.Value) ([]rt.Value, error) {
			text, err := textArg(args, 0, "the text to quote")
			return []rt.Value{str(tmux.ShellQuote(text))}, err
		}),
		"to_json", r.host("am.to_json", func(args []rt.Value) ([]rt.Value, error) {
			if len(args) == 0 {
				return nil, &luaError{"am.to_json takes a value"}
			}
			value, err := r.fromLua(args[0], 0)
			if err != nil {
				return nil, err
			}
			var out bytes.Buffer
			encoder := json.NewEncoder(&out)
			encoder.SetEscapeHTML(false)
			if err := encoder.Encode(value); err != nil {
				return nil, &luaError{err.Error()}
			}
			return []rt.Value{str(strings.TrimSuffix(out.String(), "\n"))}, nil
		}),
		"realpath", r.host("am.realpath", func(args []rt.Value) ([]rt.Value, error) {
			path, err := textArg(args, 0, "a path")
			return []rt.Value{str(agentsession.ResolvePath(path))}, err
		}),
		"files", r.host("am.files", r.files),
		"first_record", r.host("am.first_record", r.firstRecord),
		"from_json", r.host("am.from_json", func(args []rt.Value) ([]rt.Value, error) {
			text, err := textArg(args, 0, "the JSON to read")
			if err != nil {
				return nil, err
			}
			decoder := json.NewDecoder(strings.NewReader(text))
			decoder.UseNumber()
			var value any
			if err := decoder.Decode(&value); err != nil {
				return nil, &luaError{"not JSON: " + err.Error()}
			}
			return []rt.Value{r.toLua(value)}, nil
		}),
		"panel", r.host("am.panel", func(args []rt.Value) ([]rt.Value, error) {
			if len(args) == 0 || args[0].Type() != rt.TableType || r.panel != nil {
				return nil, &luaError{"am.panel takes one table, once per plugin"}
			}
			r.panel = args[0].AsTable()
			return nil, nil
		}),
		"column", r.atLoad("am.column", r.setColumn),
		"key", r.atLoad("am.key", r.addKey),
		"every", r.atLoad("am.every", r.addTimer),
		"select", r.inPanel("am.select", r.selectSession),
		"sessions", r.inPanel("am.sessions", r.sessions),
		"selected", r.inPanel("am.selected", r.selected),
		"run", r.inPanel("am.run", r.runProgram),
		"confirm", r.inPanel("am.confirm", r.confirm),
		"focus", r.inPanel("am.focus", r.focus),
		"spawn", r.inPanel("am.spawn", r.spawn),
	))
}

// files lists the files anywhere under a directory whose name matches a
// pattern, leaving out those last written before since when it is given.
func (r *run) files(args []rt.Value) ([]rt.Value, error) {
	root, err := textArg(args, 0, "a directory")
	if err != nil {
		return nil, err
	}
	pattern, err := textArg(args, 1, "a file name pattern")
	if err != nil {
		return nil, err
	}
	var since time.Time
	if len(args) > 2 && !args[2].IsNil() {
		stamp, ok := args[2].TryInt()
		if !ok {
			return nil, &luaError{"argument 3: want a time in whole nanoseconds"}
		}
		since = time.Unix(0, stamp)
	}
	var found []any
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if err := r.ctx.Err(); err != nil {
			return err
		}
		matched, err := filepath.Match(pattern, entry.Name())
		if err != nil {
			return &luaError{fmt.Sprintf("bad pattern %q", pattern)}
		}
		if !matched {
			return nil
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().Before(since) {
			return err
		}
		found = append(found, map[string]any{"path": path, "time": json.Number(fmt.Sprint(info.ModTime().UnixNano()))})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return []rt.Value{r.toLua(found)}, nil
}

// firstRecord reads named fields, such as payload.cwd, from the JSON object on
// a file's first line. A field that is missing or no string is nil, and so is
// every field of a line that is no object: any process can write the file. Only
// these fields enter Lua, whose memory limit a few thousand whole records of
// 20KB would reach.
func (r *run) firstRecord(args []rt.Value) ([]rt.Value, error) {
	path, err := textArg(args, 0, "a path")
	if err != nil {
		return nil, err
	}
	line, err := agentsession.FirstLine(path)
	if err != nil {
		return nil, err
	}
	var record map[string]any
	_ = json.Unmarshal(line, &record)
	fields := make([]rt.Value, 0, len(args)-1)
	for i := range args[1:] {
		name, err := textArg(args, i+1, "a field name")
		if err != nil {
			return nil, err
		}
		var value any = record
		for part := range strings.SplitSeq(name, ".") {
			object, _ := value.(map[string]any)
			value = object[part]
		}
		text, isText := value.(string)
		if !isText {
			fields = append(fields, rt.NilValue)
			continue
		}
		fields = append(fields, r.toLua(text))
	}
	return fields, nil
}

// launchTable is where and how a session starts. Its environment holds the
// tokens of the session's profile, so a plugin asks for a variable by name
// and is never handed the whole of it.
func (r *run) launchTable(cwd string, env agentsession.Env) *rt.Table {
	return table(
		"cwd", str(cwd),
		"env", r.host("launch.env", func(args []rt.Value) ([]rt.Value, error) {
			name, err := textArg(args, 0, "a variable's name")
			if value := env.Get(name); err == nil && value != "" {
				return []rt.Value{str(value)}, nil
			}
			return nil, err
		}),
		"home", r.host("launch.home", func([]rt.Value) ([]rt.Value, error) {
			home, err := env.HomeDir()
			return []rt.Value{str(home)}, err
		}),
	)
}

// reportCommand is the command a hook of the CLI runs to report, from the
// JSON it is given, which conversation the agent is on.
func (r *run) reportCommand(target sessionreport.Target) rt.Value {
	return r.host("launch.report_command", func(args []rt.Value) ([]rt.Value, error) {
		key, err := textArg(args, 0, "the field that holds the id")
		if err != nil {
			return nil, err
		}
		command := sessionreport.HookCommand(target, key)
		if len(args) > 1 {
			if options, ok := args[1].TryTable(); ok && rt.Truth(options.Get(str("spawned"))) {
				command += " " + sessionreport.SpawnedFlag
			}
		}
		return []rt.Value{str(command)}, nil
	})
}

// jsonrpc starts command and returns the function that calls it. The program
// ends with the step.
func (r *run) jsonrpc(command, dir string, vars map[string]string) rt.Value {
	return r.host("launch.jsonrpc", func([]rt.Value) ([]rt.Value, error) {
		process, err := catalog.Start(command, dir, false, vars)
		if err != nil {
			return nil, err
		}
		r.cleanup = append(r.cleanup, process.Stop)
		client := &catalog.RPC{Process: process}
		if err := client.Initialize(r.ctx); err != nil {
			return nil, err
		}
		return []rt.Value{r.host("call", func(args []rt.Value) ([]rt.Value, error) {
			method, err := textArg(args, 0, "a method")
			if err != nil {
				return nil, err
			}
			var params any = map[string]any{}
			if len(args) > 1 {
				if params, err = r.fromLua(args[1], 0); err != nil {
					return nil, err
				}
			}
			var raw json.RawMessage
			if err := client.Call(r.ctx, method, params, &raw); err != nil {
				return nil, err
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			var answer any
			if err := decoder.Decode(&answer); err != nil {
				return nil, fmt.Errorf("%s: %w", method, err)
			}
			return []rt.Value{r.toLua(answer)}, nil
		})}, nil
	})
}
