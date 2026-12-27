package plugin

import (
	"io/fs"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/YoanWai/agent-manager/internal/agentsession"
	"github.com/YoanWai/agent-manager/internal/testenv"
)

func load(t *testing.T, body string) (Plugin, agentsession.Store) {
	t.Helper()
	p := New(strings.ToLower(strings.ReplaceAll(t.Name()[4:], "/", "-")), `am.cli({ label = "Acme", conversations = function(launch) `+body+` end })`)
	cli, err := p.CLI()
	testenv.Must(t, err)
	return p, cli.Conversations
}

// underRace reports the race detector, which slows Lua down some twentyfold.
func underRace() bool {
	info, _ := debug.ReadBuildInfo()
	return info != nil && slices.Contains(info.Settings, debug.BuildSetting{Key: "-race", Value: "true"})
}

// Status for every session is read on one goroutine, so whatever a plugin does
// there has to end within a second, and the message has to say whose it is.
func TestABadStepIsCutOffAndNamed(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"loop":          {`while true do end`, "kept running without finishing"},
		"caught-loop":   {`while true do pcall(function() while true do end end) end`, "kept running without finishing"},
		"stuck-pattern": {`string.find(string.rep("a", 40), string.rep("a-", 30) .. "b")`, "kept running without finishing"},
		"memory":        {`local t = {} while true do t[#t + 1] = string.rep("x", 1000) .. #t end`, "more than 64 MB"},
		"host-calls":    {`while true do pcall(am.files, "/", "[") pcall(am.files, "/proc", "x") end`, "am.files was still being called"},
		"own-table":     {`local t = {} t[1] = t return am.to_json(t)`, "nested too deep"},
		"error":         {`local x = nil return x.y`, "plugin.lua:1:"},
		"wrong-result":  {`return { { id = 5 } }`, "its result[1].id: want a string, got a number"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, store := load(t, tc.body)
			start := time.Now()
			_, err := store.Snapshot(agentsession.Launch{Cwd: t.TempDir()})
			if took := time.Since(start); took > 1500*time.Millisecond && !underRace() {
				t.Errorf("took %s", took)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), `"`+p.Name+`"`) {
				t.Fatalf("err = %v, want %q and the plugin's name", err, tc.want)
			}
		})
	}
}

func TestAPluginThatKeepsFailingIsSwitchedOff(t *testing.T) {
	p, store := load(t, `if launch.env("BREAK") then error("broken") end return am.files(launch.cwd .. launch.env("SUB"), "*") and {}`)
	broken := agentsession.Launch{Cwd: t.TempDir(), Env: agentsession.Env{"BREAK": "1"}}
	fine := agentsession.Launch{Cwd: t.TempDir(), Env: agentsession.Env{"SUB": "/"}}
	noFolder := agentsession.Launch{Cwd: t.TempDir(), Env: agentsession.Env{"SUB": "/missing"}}
	run := func(launch agentsession.Launch, times int) (err error) {
		for range times {
			_, err = store.Snapshot(launch)
		}
		return err
	}
	_ = run(broken, maxFailures-1)
	testenv.Must(t, run(fine, 1))
	_ = run(broken, maxFailures-1)
	if err := run(noFolder, maxFailures); err == nil || p.off() != nil {
		t.Fatalf("a folder that is missing: err = %v, switched off = %v; want an error that does not count", err, p.off())
	}
	_ = run(broken, 1)
	err := run(fine, 1)
	if err == nil || !strings.Contains(err.Error(), "switched off") || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("err = %v, want the plugin switched off and why", err)
	}
	for _, problem := range Problems() {
		if problem.Plugin == p.Name && problem.Reason == err.Error() {
			return
		}
	}
	t.Fatalf("problems = %v, want %s", Problems(), p.Name)
}

func TestAnUnreadablePluginLeavesTheOthersRunning(t *testing.T) {
	found, err := Find(fstest.MapFS{
		"unreadable/plugin.lua": {Mode: fs.ModeDir},
		"works/plugin.lua":      {Data: []byte(`am.cli({})`)},
	})
	if err != nil || len(found) != 1 || found[0].Name != "works" {
		t.Fatalf("found %v, %v; want only the one that can be read", found, err)
	}
	if !slices.ContainsFunc(Problems(), func(p Problem) bool { return p.Plugin == "unreadable" }) {
		t.Fatalf("problems = %v, want the unreadable plugin named", Problems())
	}
}

func TestAMistakeInAPluginIsNamedWhenItLoads(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"syntax":           {"am.cli({", "syntax-error"},
		"key":              {`am.cli({ lable = "x" })`, `unknown key "lable"`},
		"nested-key":       {`am.cli({ rules = { { state = "waiting", patern = "x" } } })`, `rules[1]: unknown key "patern"`},
		"function":         {`am.cli({ modles = function() end })`, `no function named "modles"`},
		"type":             {`am.cli({ command = 5 })`, "command: want a string, got a number"},
		"nothing":          {``, "calls neither am.cli nor am.panel"},
		"loop":             {`while true do end`, "kept running without finishing"},
		"../escape; touch": {`am.cli({})`, "a name takes"},
		"terminal":         {`am.cli({})`, "a name takes"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := New(name, tc.text).CLI()
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("err = %v, want the plugin's name", err)
			}
			if name != "syntax" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			t.Log(err)
		})
	}
}
