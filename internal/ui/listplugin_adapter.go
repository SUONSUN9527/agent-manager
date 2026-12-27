package ui

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/YoanWai/agent-manager/internal/keybind"
	"github.com/YoanWai/agent-manager/internal/plugin"
	uihelp "github.com/YoanWai/agent-manager/internal/ui/help"
	uinotices "github.com/YoanWai/agent-manager/internal/ui/notices"
	tea "github.com/charmbracelet/bubbletea"
)

// maxCellWidth keeps a plugin's cell from pushing the session's name out.
const maxCellWidth = 16

// addedState is what the user's own Lua and the plugins add to the list, the
// user's first.
type addedState struct {
	lists []*addedList
	// claims says who has each key an added panel or list wanted.
	claims map[string]string
	// lost names the keys that went to somebody else.
	lost []uinotices.PluginProblem
	// world is what the plugins were last told.
	world plugin.World
}

type addedList struct {
	plugin.List
	// keys are the ones it got.
	keys  [][2]string
	live  *plugin.Live
	cells map[string]plugin.Span
	off   bool
}

// loadPlugins takes what the user's own Lua and the plugins add to the screen.
func (m *Model) loadPlugins() {
	if m.services.configDir == "" {
		return
	}
	offers, err := plugin.Load(os.DirFS(m.services.configDir))
	if err != nil {
		m.reportErr("reading plugins: " + err.Error())
		return
	}
	m.takeOffers(offers)
	// A lost key is news the messages hold, not one to open them for.
	m.notices.PluginProblems = m.added.lost
}

func (m *Model) takeOffers(offers []plugin.Offer) {
	for _, offer := range offers {
		if p := offer.Panel; p != nil {
			if owner, ok := m.claimKey(p.Plugin, p.Key, p.Title); ok {
				m.panel.offered = append(m.panel.offered, *p)
			} else {
				p.Refused(fmt.Errorf("%s is left out: its key %q already belongs to %s", p.Plugin, p.Key, owner))
			}
		}
		if offer.List == nil {
			continue
		}
		added := &addedList{List: *offer.List}
		for _, key := range added.Keys {
			owner, ok := m.claimKey(added.Plugin, key[0], key[1])
			if !ok {
				m.lostKey(added.Name, key[0], owner, fmt.Sprintf("%s wanted %s for %q, but it already belongs to %s. The rest of it still works.", added.Plugin, key[0], key[1], owner))
				continue
			}
			added.keys = append(added.keys, key)
		}
		m.added.lists = append(m.added.lists, added)
	}
}

// claimKey gives a plugin a key nobody has. The user's own Lua also gets one
// of the manager's.
func (m *Model) claimKey(p plugin.Plugin, key, does string) (owner string, ok bool) {
	if owner, taken := m.added.claims[key]; taken {
		return owner, false
	}
	if action, taken := m.services.listKeys.ActionFor(key); taken {
		owner = fmt.Sprintf("agent-manager's %q", m.actionDoes(action))
		if !p.Own() {
			return owner, false
		}
		m.lostKey(p.Name, key, p.String(), fmt.Sprintf("%s uses %s for %q. That was %s.", capitalized(p.String()), key, does, owner))
	}
	if m.added.claims == nil {
		m.added.claims = map[string]string{}
	}
	m.added.claims[key] = p.String()
	return "", true
}

func (m *Model) lostKey(name, key, owner, reason string) {
	m.added.lost = append(m.added.lost, uinotices.PluginProblem{Title: fmt.Sprintf("Key %s belongs to %s", key, owner), Plugin: name, Reason: reason})
}

func (m *Model) actionDoes(name string) string {
	for _, action := range m.services.listKeys.Actions() {
		if action.Name == name {
			return action.Does
		}
	}
	return name
}

func capitalized(text string) string { return strings.ToUpper(text[:1]) + text[1:] }

// listKeys are the manager's keys in the list, less those the user's own Lua
// took. They come back when it is switched off.
func (m *Model) listKeys() keybind.Table {
	table := m.services.listKeys
	for _, p := range m.panel.offered {
		if p.Own() {
			table = table.Without(p.Key)
		}
	}
	for _, added := range m.added.lists {
		if added.Own() && !added.off {
			for _, key := range added.keys {
				table = table.Without(key[0])
			}
		}
	}
	return table
}

// addedKey runs a key a plugin added to the list. One the user has since given
// to the manager in Settings stays the manager's.
func (m *Model) addedKey(msg tea.KeyMsg) bool {
	key := keybind.Normalize(msg.String())
	if _, taken := m.listKeys().ActionFor(key); taken || m.rail.Busy() {
		return false
	}
	for _, added := range m.added.lists {
		if added.live != nil && !added.off && slices.ContainsFunc(added.keys, func(own [2]string) bool { return own[0] == key }) {
			m.gens.foreground++
			added.live.Press(key, "")
			return true
		}
	}
	return false
}

// startLists starts what is not running yet, once there is a list to look at.
func (m *Model) startLists() []tea.Cmd {
	var cmds []tea.Cmd
	for _, added := range m.added.lists {
		if added.live != nil {
			continue
		}
		added.live = added.Start(m.pluginWorld())
		cmds = append(cmds, nextPanel(added.live))
	}
	return cmds
}

// takeCells puts what a plugin drew for the list into it.
func (m *Model) takeCells(added *addedList, drawn plugin.Drawn) tea.Cmd {
	if drawn.Off != "" {
		added.live.Close()
		added.off, added.cells = true, nil
		m.added.lost = slices.DeleteFunc(m.added.lost, func(lost uinotices.PluginProblem) bool { return lost.Plugin == added.Name })
		m.rebuildRows()
		return nil
	}
	if drawn.Err != nil {
		m.reportErr(drawn.Err.Error())
	}
	added.cells = drawn.Cells
	m.rebuildRows()
	return tea.Batch(append(m.runPanelRequests(added.live, drawn.Requests), nextPanel(added.live))...)
}

// addedCell is what the plugins show on a session's row.
func (m *Model) addedCell(id string) string {
	var cells []string
	for _, added := range m.added.lists {
		if span, ok := added.cells[id]; ok {
			cells = append(cells, panelText(plugin.Line{Spans: []plugin.Span{span}}, maxCellWidth))
		}
	}
	return strings.Join(cells, " ")
}

func (m *Model) addedKeyHints() [][2]string {
	var hints [][2]string
	for _, added := range m.added.lists {
		if !added.off {
			for _, key := range added.keys {
				hints = append(hints, m.panelKeyHint(key[0], key[1]))
			}
		}
	}
	return hints
}

func (m *Model) addedKeyHelp() []uihelp.Panel {
	var sections []uihelp.Panel
	for _, added := range m.added.lists {
		if !added.off && len(added.keys) > 0 {
			sections = append(sections, uihelp.Panel{Title: added.String(), Keys: added.keys})
		}
	}
	return sections
}
