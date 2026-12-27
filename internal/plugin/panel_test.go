package plugin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/YoanWai/agent-manager/internal/testenv"
)

func openPanel(t *testing.T, source string) *Live {
	t.Helper()
	name := strings.ToLower(strings.ReplaceAll(t.Name()[4:], "/", "-"))
	panels, err := Panels(fstest.MapFS{name + "/plugin.lua": {Data: []byte(source)}})
	testenv.Must(t, err)
	if len(panels) != 1 {
		t.Fatalf("the panel did not load: %v", Problems())
	}
	live := panels[0].Open(World{Selected: "s1", Sessions: []Session{{ID: "s1", Name: "one", Status: "idle", Directory: t.TempDir()}}})
	t.Cleanup(live.Close)
	return live
}

// until reads what the panel does until done, and fails after three seconds.
func until(t *testing.T, live *Live, done func(Drawn) bool) Drawn {
	t.Helper()
	timeout := time.AfterFunc(3*time.Second, live.Close)
	defer timeout.Stop()
	for {
		drawn, open := live.Next()
		if !open {
			t.Fatal("the panel never got there")
		}
		if done(drawn) {
			return drawn
		}
	}
}

func text(drawn Drawn) string {
	var all strings.Builder
	for _, line := range drawn.Lines {
		for _, span := range line.Spans {
			all.WriteString(span.Text)
		}
		all.WriteString("\n")
	}
	return all.String()
}

func shows(want string) func(Drawn) bool {
	return func(drawn Drawn) bool { return strings.Contains(text(drawn), want) }
}

func TestAPanelDrawsRunsProgramsAndAsks(t *testing.T) {
	live := openPanel(t, `
local got = "nothing yet"
am.panel({
  title = "Demo", key = "b",
  keys = { { "enter", "ask", function(id)
    am.confirm("Start " .. id .. "?", function()
      am.spawn({ name = id, directory = am.selected().directory, worktree = true, prompt = "go" })
      am.focus(am.sessions()[1].id)
    end)
  end } },
  open = function()
    am.run({ "sh", "-c", "echo '[1, 2]'; exit 3" }, {}, function(result)
      got = result.error .. #am.from_json(result.stdout)
    end)
  end,
  view = function()
    return { "head", { id = "t1", { "T1", "accent", 8 }, " " .. am.selected().status }, got }
  end,
})`)
	drawn := until(t, live, shows("exit status 32"))
	if line := drawn.Lines[1]; line.ID != "t1" || line.Spans[0] != (Span{"T1", "accent", 8}) || line.Spans[1].Text != " idle" {
		t.Fatalf("line = %+v", line)
	}
	live.Press("enter", "t1")
	asked := until(t, live, func(d Drawn) bool { return len(d.Requests) == 1 }).Requests[0].(Confirm)
	if asked.Question != "Start t1?" {
		t.Fatalf("question = %q", asked.Question)
	}
	live.Accept(asked)
	requests := until(t, live, func(d Drawn) bool { return len(d.Requests) == 2 }).Requests
	if spawn, ok := requests[0].(Spawn); !ok || spawn.Name != "t1" || !spawn.Worktree || spawn.Directory == "" || requests[1] != (Focus{"s1"}) {
		t.Fatalf("requests = %+v", requests)
	}
}

// Every call the UI makes has to return at once whatever the plugin is doing,
// and a plugin that goes on failing has to end up switched off, with its name.
func TestABadPanelNeverHoldsUpItsCaller(t *testing.T) {
	for name, tc := range map[string]struct{ view, want string }{
		"loop":  {`while true do end`, "kept running without finishing"},
		"error": {`return nil .. "x"`, "plugin.lua:"},
		"shape": {`return { { { "x", "pink" } } }`, `no style named "pink"`},
	} {
		t.Run(name, func(t *testing.T) {
			live := openPanel(t, `am.panel({ key = "b", keys = { { "r", "x", function() end } }, view = function() `+tc.view+` end })`)
			for range 50 {
				start := time.Now()
				live.Press("r", "")
				live.See(World{})
				if took := time.Since(start); took > 20*time.Millisecond {
					t.Fatalf("a key took %s", took)
				}
			}
			drawn := until(t, live, func(d Drawn) bool { return d.Off != "" })
			if !strings.Contains(drawn.Off, tc.want) || !strings.Contains(drawn.Off, `"`+live.Name+`"`) {
				t.Fatalf("off = %q, want %q and the plugin's name", drawn.Off, tc.want)
			}
		})
	}
}

func TestAProgramThatNeverAnswersLeavesThePanelWorking(t *testing.T) {
	live := openPanel(t, `
local note, presses = "waiting", 0
am.panel({
  key = "b", keys = { { "r", "count", function() presses = presses + 1 end } },
  open = function() am.run({ "sleep", "60" }, { timeout = 1 }, function(result) note = result.error end) end,
  view = function() return { note .. " " .. presses } end,
})`)
	until(t, live, shows("waiting 0"))
	live.Press("r", "")
	until(t, live, shows("waiting 1"))
	until(t, live, shows("sleep did not finish within 1 s 1"))
}

func TestAPanelStartsOverAfterAFailure(t *testing.T) {
	live := openPanel(t, `
local presses = 0
am.panel({
  key = "b", keys = { { "r", "count", function() presses = presses + 1 end }, { "x", "break", function() error("broken") end } },
  view = function() return { "pressed " .. presses } end,
})`)
	live.Press("r", "")
	until(t, live, shows("pressed 1"))
	live.Press("x", "")
	failed := until(t, live, func(d Drawn) bool { return d.Err != nil })
	if !strings.Contains(failed.Err.Error(), "broken") || !strings.Contains(failed.Err.Error(), "key x") {
		t.Fatalf("err = %v, want what failed and why", failed.Err)
	}
	if !shows("pressed 0")(failed) {
		until(t, live, shows("pressed 0"))
	}
}

func TestAMistakeInAPanelIsNamedWhenItLoads(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"no-view":   {`am.panel({ key = "b" })`, "want a function named view"},
		"no-key":    {`am.panel({ view = function() end })`, "want a key that opens it"},
		"misspelt":  {`am.panel({ key = "b", vieuw = 1, view = function() end })`, `unknown key "vieuw"`},
		"Bad Name":  {`am.panel({ key = "b", view = function() end })`, "a name takes lowercase"},
		"taken-key": {`am.panel({ key = "b", keys = { { "j", "x", function() end } }, view = function() end })`, `"j" is already in use`},
	} {
		_, err := Panels(fstest.MapFS{name + "/plugin.lua": {Data: []byte(tc.text)}})
		testenv.Must(t, err)
		reason := ""
		for _, problem := range Problems() {
			if problem.Plugin == name {
				reason = problem.Reason
			}
		}
		if !strings.Contains(reason, tc.want) {
			t.Errorf("%s: reason = %q, want %q", name, reason, tc.want)
		}
	}
}

func TestTheExamplePanelShowsARepo(t *testing.T) {
	panels, err := Panels(os.DirFS("../../examples/plugins"))
	testenv.Must(t, err)
	if len(panels) != 1 {
		t.Fatalf("the example did not load: %v", Problems())
	}
	repo := t.TempDir()
	for _, words := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first\tone"}} {
		testenv.Must(t, os.WriteFile(filepath.Join(repo, "notes.txt"), []byte("x"), 0o644))
		cmd := exec.Command("git", words...)
		cmd.Dir = repo
		testenv.Must(t, cmd.Run())
	}
	live := panels[0].Open(World{Selected: "s1", Sessions: []Session{{ID: "s1", Directory: repo}}})
	t.Cleanup(live.Close)
	drawn := until(t, live, shows("first\tone"))
	live.Press("enter", drawn.Lines[0].ID)
	until(t, live, shows("A  notes.txt"))
}
