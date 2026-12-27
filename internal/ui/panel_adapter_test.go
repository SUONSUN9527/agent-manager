package ui

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/YoanWai/agent-manager/internal/plugin"
	"github.com/YoanWai/agent-manager/internal/testenv"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// openTestPanel opens a panel plugin the way its key does and waits until it
// has drawn.
func openTestPanel(tb testing.TB, m *Model, source string) {
	tb.Helper()
	panels, err := plugin.Panels(fstest.MapFS{"demo/plugin.lua": {Data: []byte(source)}})
	testenv.Must(tb, err)
	if len(panels) != 1 {
		tb.Fatalf("the panel did not load: %v", plugin.Problems())
	}
	m.panel.offered = panels
	m.panelToggle(key(panels[0].Key))
	tb.Cleanup(m.closePanel)
	drawPanel(tb, m)
}

// drawPanel takes what the panel does next into the model.
func drawPanel(tb testing.TB, m *Model) tea.Cmd {
	tb.Helper()
	live := m.panel.live
	timeout := time.AfterFunc(3*time.Second, live.Close)
	defer timeout.Stop()
	drawn, open := live.Next()
	if !open {
		tb.Fatal("the panel never drew")
	}
	_, cmd, _ := m.routePanelMsg(panelMsg{live, drawn})
	return cmd
}

const listPanel = `
local opened = "none"
am.panel({
  title = "Demo", key = "b",
  keys = { { "enter", "open it", function(id) opened = id end } },
  view = function()
    local lines = { "opened " .. opened }
    for i = 1, 100 do lines[#lines + 1] = { id = "t" .. i, { "T" .. i, "accent", 8 }, { "a task with a title of some length", nil, 60 }, { "waiting", "waiting" } } end
    return lines
  end,
})`

func TestAPanelTakesKeysAndMouseInThePreviewsPlace(t *testing.T) {
	m := buildModel(t)
	m.layout.width, m.layout.height = 120, 40
	createSession(t, m, "alpha", t.TempDir(), "")
	createSession(t, m, "beta", t.TempDir(), "")
	m.selectSessionRow(t, "alpha")
	before, _ := m.paneTargetSize()
	openTestPanel(t, m, listPanel)
	screen := func() string { return ansi.Strip(preparedView(m)) }
	if s := screen(); !strings.Contains(s, "opened none") || !strings.Contains(s, "↵ open it") || !strings.Contains(s, "alpha") {
		t.Fatalf("want the panel beside the list, its keys in the footer:\n%s", s)
	}
	if after, _ := m.paneTargetSize(); after != before {
		t.Fatalf("the panel resized the agents' panes from %d to %d", before, after)
	}

	m.Update(key("j"))
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	drawPanel(t, m)
	if !strings.Contains(screen(), "opened t2") {
		t.Fatalf("enter should act on the second task:\n%s", screen())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnd})
	if !strings.Contains(screen(), "T100") {
		t.Fatalf("end should scroll to the last task:\n%s", screen())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyHome})
	if !strings.Contains(screen(), "opened t2") {
		t.Fatalf("home should show the heading over the first task:\n%s", screen())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnd})
	screen()

	x, y := m.layout.width-20, m.layout.height/2
	wheel := tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress}
	m.Update(wheel)
	if got := m.panelLine(); got != "t99" {
		t.Fatalf("the wheel left the cursor on %s, want t99", got)
	}
	leftClick(m, x, y)
	picked := m.panelLine()
	leftClick(m, x, y)
	drawPanel(t, m)
	if picked == "t99" || !strings.Contains(ansi.Strip(panelText(m.panel.drawn.Lines[0], 80)), "opened "+picked) {
		t.Fatalf("a second click on %s should open it, got %q", picked, panelText(m.panel.drawn.Lines[0], 80))
	}

	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	selected, _ := m.selected()
	m.Update(key("j"))
	m.Update(key("k"))
	m.Update(key("k"))
	if after, _ := m.selected(); after.ID == selected.ID && len(m.workspace.sessions) > 1 {
		m.Update(key("j"))
		if after, _ = m.selected(); after.ID == selected.ID {
			t.Fatal("after esc the arrows should move the list's cursor")
		}
	}
	if !strings.Contains(screen(), "Demo") {
		t.Fatal("after esc the panel should stay")
	}
	m.Update(key("b"))
	m.Update(key("b"))
	if m.panel.live != nil || strings.Contains(screen(), "T100") {
		t.Fatal("the panel's key should close it")
	}
}

func TestAPanelCannotTakeAKeyInUse(t *testing.T) {
	m := buildModel(t)
	if owner, taken := m.panelKeyOwner("b"); taken {
		t.Fatalf("b should be free, it belongs to %s", owner)
	}
	if _, taken := m.panelKeyOwner("n"); !taken {
		t.Fatal("n belongs to the list")
	}
	m.panel.offered = []plugin.Panel{{Plugin: plugin.Plugin{Name: "first"}, Key: "b"}}
	if owner, _ := m.panelKeyOwner("b"); owner != "plugin first" {
		t.Fatalf("b belongs to %q, want the plugin that has it", owner)
	}
}

// BenchmarkPanelFrame is a repaint of the split with the preview and with a
// panel of 100 tasks in its place.
func BenchmarkPanelFrame(b *testing.B) {
	for _, panel := range []bool{false, true} {
		b.Run(fmt.Sprintf("panel=%t", panel), func(b *testing.B) {
			m := shotModel()
			m.layout.width, m.layout.height = 200, 60
			m.workspace.preview = strings.Repeat("an agent output line with a complete reply\n", 60)
			if panel {
				openTestPanel(b, m, listPanel)
			}
			b.ResetTimer()
			for b.Loop() {
				m.prepareFrame()
			}
		})
	}
}
