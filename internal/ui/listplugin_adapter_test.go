package ui

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/YoanWai/agent-manager/internal/keybind"
	"github.com/YoanWai/agent-manager/internal/plugin"
	"github.com/YoanWai/agent-manager/internal/testenv"
	"github.com/charmbracelet/x/ansi"
)

func startTestLists(tb testing.TB, m *Model, files map[string]string) {
	tb.Helper()
	dir := fstest.MapFS{}
	for name, text := range files {
		dir[name] = &fstest.MapFile{Data: []byte(text)}
	}
	offers, err := plugin.Load(dir)
	testenv.Must(tb, err)
	m.takeOffers(offers)
	m.startLists()
	for _, added := range m.added.lists {
		tb.Cleanup(added.live.Close)
	}
}

// drawList takes what a plugin does next into the model.
func drawList(tb testing.TB, m *Model, added *addedList) {
	tb.Helper()
	timeout := time.AfterFunc(3*time.Second, added.live.Close)
	defer timeout.Stop()
	drawn, open := added.live.Next()
	if !open {
		tb.Fatal("the plugin never drew")
	}
	m.routePanelMsg(panelMsg{added.live, drawn})
}

func TestTheUsersOwnLuaWinsAKeyAndTheListSaysSo(t *testing.T) {
	m := buildModel(t)
	m.layout.width, m.layout.height = 160, 40
	createSession(t, m, "alpha", t.TempDir(), "")
	createSession(t, m, "beta", t.TempDir(), "")
	m.selectSessionRow(t, "alpha")
	startTestLists(t, m, map[string]string{
		"init.lua": `
am.column(function(session) if session.name == "beta" then return { "±3", "warn" } end end)
am.key("n", "go to beta", function()
  for _, session in ipairs(am.sessions()) do if session.name == "beta" then am.select(session.id) end end
end)
am.key("z", "nothing", function() end)`,
		"plugins/first/plugin.lua":  `am.key("b", "first", function() end) am.key("g", "group", function() end)`,
		"plugins/second/plugin.lua": `am.key("b", "second", function() end) am.key("z", "second", function() end) am.key("l", "own", function() end)`,
	})
	var lost []string
	for _, key := range m.added.lost {
		lost = append(lost, key.Plugin+": "+key.Title)
	}
	want := []string{
		`init.lua: Key n belongs to your init.lua`,
		`first: Key g belongs to agent-manager's "new group"`,
		`second: Key b belongs to plugin "first"`,
		`second: Key z belongs to your init.lua`,
	}
	if strings.Join(lost, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lost = %s\nwant %s", strings.Join(lost, "\n"), strings.Join(want, "\n"))
	}

	own := m.added.lists[0]
	drawList(t, m, own)
	screen := ansi.Strip(preparedView(m))
	if !strings.Contains(screen, "beta ±3") || strings.Contains(screen, "n new") || !strings.Contains(screen, "n go to beta") {
		t.Fatalf("want the cell on beta's row and the footer naming the new key:\n%s", screen)
	}
	m.Update(key("n"))
	drawList(t, m, own)
	if selected, _ := m.selected(); selected.Name != "beta" {
		t.Fatalf("n selected %q, want beta", selected.Name)
	}

	// Failing for real would be on record for every later test.
	m.takeCells(own, plugin.Drawn{Off: "it failed"})
	if action, _ := m.listKeys().ActionFor("n"); action != keybind.NewSession {
		t.Fatalf("n does %q once init.lua is off, want agent-manager's own", action)
	}
	if strings.Contains(ansi.Strip(preparedView(m)), "±3") {
		t.Fatal("the cell should go with it")
	}
}

// At the start the list is empty until the first refresh, and a timer that ran
// before it would leave the rows bare for a whole period.
func TestATimersFirstRoundSeesTheSessions(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.workspace.sessions = nil
	m.rebuildRows()
	offers, err := plugin.Load(fstest.MapFS{"init.lua": {Data: []byte(`
local seen = 0
am.every(60, function() seen = #am.sessions() end)
am.column(function() if seen > 0 then return "saw " .. seen end end)`)}})
	testenv.Must(t, err)
	m.takeOffers(offers)
	m.Init()
	listing := m.refreshCmd()().(refreshMsg)
	listing.listedAt = m.freshListingAt()
	m.routeRefreshMsg(listing)
	own := m.added.lists[0]
	t.Cleanup(own.live.Close)
	drawList(t, m, own)
	if !strings.Contains(ansi.Strip(preparedView(m)), "saw 1") {
		t.Fatal("want the cell from the first round")
	}
}

// BenchmarkListCells is a repaint of 60 sessions: as it was, with a cell on
// every row, and with one of them changing each time, which repaints the list.
func BenchmarkListCells(b *testing.B) {
	for _, tc := range []struct {
		name            string
		cells, changing bool
	}{{"none", false, false}, {"cells", true, false}, {"changing", true, true}} {
		b.Run(tc.name, func(b *testing.B) {
			m := shotModel()
			m.layout.width, m.layout.height = 200, 60
			first := m.workspace.sessions[0]
			m.workspace.sessions = nil
			for i := range 60 {
				sess := first
				sess.ID, sess.Name = fmt.Sprintf("s%d", i), fmt.Sprintf("session-%d", i)
				m.workspace.sessions = append(m.workspace.sessions, sess)
			}
			m.rebuildRows()
			if tc.cells {
				startTestLists(b, m, map[string]string{"init.lua": `am.column(function() return { "±3", "warn" } end)`})
				drawList(b, m, m.added.lists[0])
			}
			m.prepareFrame()
			n := 0
			b.ResetTimer()
			for b.Loop() {
				if tc.changing {
					n++
					m.added.lists[0].cells["s0"] = plugin.Span{Text: fmt.Sprint(n % 10)}
					m.rebuildRows()
				}
				m.syncPlugins()
				m.prepareFrame()
			}
		})
	}
}
