package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/YoanWai/agent-manager/internal/config"
	"github.com/YoanWai/agent-manager/internal/keybind"
	"github.com/YoanWai/agent-manager/internal/plugin"
	uidialogs "github.com/YoanWai/agent-manager/internal/ui/dialogs"
	"github.com/YoanWai/agent-manager/internal/ui/presentation"
	uipreview "github.com/YoanWai/agent-manager/internal/ui/preview"
	uilaunch "github.com/YoanWai/agent-manager/internal/ui/spawn/launch"
	uisurface "github.com/YoanWai/agent-manager/internal/ui/surface"
	uitheme "github.com/YoanWai/agent-manager/internal/ui/theme"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// panelState is the plugin panels on offer and the one in the preview's place.
// The plugin draws on a worker of its own; this holds what it last drew.
type panelState struct {
	offered []plugin.Panel
	// live is the open panel, nil while the preview shows.
	live  *plugin.Live
	drawn plugin.Drawn
	// cursor is the line the keys act on, top the first one shown.
	cursor, top int
}

// panelHeadRows are the title and the rule over a panel's lines.
const panelHeadRows = 2

type panelMsg struct {
	from  *plugin.Live
	drawn plugin.Drawn
}

// panelToggle opens the panel whose key was pressed, or gives the open one the
// keyboard. A key the list has since been given stays the list's.
func (m *Model) panelToggle(msg tea.KeyMsg) (tea.Cmd, bool) {
	key := keybind.Normalize(msg.String())
	i := slices.IndexFunc(m.panel.offered, func(p plugin.Panel) bool { return p.Key == key })
	if _, taken := m.listKeys().ActionFor(key); i < 0 || taken || m.rail.Busy() {
		return nil, false
	}
	m.gens.foreground++
	if m.prefs.fullLayout {
		m.reportErr(m.panel.offered[i].Title + " needs the split layout: change it in Settings")
		return nil, true
	}
	m.takePanelKeys()
	if live := m.panel.live; live != nil && live.Name == m.panel.offered[i].Name {
		return nil, true
	}
	m.closePanel()
	m.takePanelKeys()
	m.added.world = m.pluginWorld()
	m.panel.live = m.panel.offered[i].Open(m.added.world)
	return nextPanel(m.panel.live), true
}

func (m *Model) closePanel() {
	if m.panel.live != nil {
		m.panel.live.Close()
	}
	m.panel = panelState{offered: m.panel.offered}
	m.dropPanelKeys()
}

// takePanelKeys points the keyboard at the panel, unless a card has it.
func (m *Model) takePanelKeys() bool {
	if len(m.surfaces) == 0 {
		m.push(&panelSurface{m})
	}
	top, _ := m.top()
	_, has := top.(*panelSurface)
	return has
}

func (m *Model) dropPanelKeys() {
	if top, ok := m.top(); ok {
		if _, has := top.(*panelSurface); has {
			m.Pop()
		}
	}
}

func nextPanel(live *plugin.Live) tea.Cmd {
	return func() tea.Msg {
		if drawn, open := live.Next(); open {
			return panelMsg{live, drawn}
		}
		return nil
	}
}

// syncPlugins tells the plugins that are running what changed in the list.
func (m *Model) syncPlugins() {
	if m.panel.live == nil && len(m.added.lists) == 0 {
		return
	}
	world := m.pluginWorld()
	if world.Selected == m.added.world.Selected && slices.Equal(world.Sessions, m.added.world.Sessions) {
		return
	}
	m.added.world = world
	if m.panel.live != nil {
		m.panel.live.See(world)
	}
	for _, added := range m.added.lists {
		if added.live != nil && !added.off {
			added.live.See(world)
		}
	}
}

// pluginWorld is the agents' sessions in the order of the list.
func (m *Model) pluginWorld() plugin.World {
	ids := m.rail.ListedAgentIDs()
	at := make(map[string]int, len(ids))
	for i, id := range ids {
		at[id] = i
	}
	world := plugin.World{Sessions: make([]plugin.Session, 0, len(ids))}
	if sess, ok := m.selected(); ok {
		world.Selected = sess.ID
	}
	for _, sess := range m.workspace.sessions {
		if _, listed := at[sess.ID]; !listed || sess.Archived {
			continue
		}
		world.Sessions = append(world.Sessions, plugin.Session{
			ID: sess.ID, Name: m.displayName(sess), Tool: sess.Tool, Status: sess.Status, Directory: m.sessionDir(sess), Group: sess.Group,
		})
	}
	slices.SortFunc(world.Sessions, func(a, b plugin.Session) int { return at[a.ID] - at[b.ID] })
	return world
}

func (m *Model) routePanelMsg(msg tea.Msg) (tea.Model, tea.Cmd, bool) {
	drew, ok := msg.(panelMsg)
	if !ok {
		return nil, nil, false
	}
	if i := slices.IndexFunc(m.added.lists, func(added *addedList) bool { return added.live == drew.from }); i >= 0 {
		return routed(m, m.takeCells(m.added.lists[i], drew.drawn))
	}
	if drew.from != m.panel.live {
		return routed(m, nil)
	}
	line := m.panelLine()
	m.panel.drawn = drew.drawn
	if i := slices.IndexFunc(drew.drawn.Lines, func(l plugin.Line) bool { return l.ID != "" && l.ID == line }); i >= 0 {
		m.panel.cursor = i
	}
	m.panel.cursor = nearestLine(drew.drawn.Lines, m.panel.cursor, 1)
	if drew.drawn.Err != nil {
		m.reportErr(drew.drawn.Err.Error())
	}
	return routed(m, tea.Batch(append(m.runPanelRequests(m.panel.live, drew.drawn.Requests), nextPanel(m.panel.live))...))
}

func (m *Model) runPanelRequests(from *plugin.Live, requests []any) []tea.Cmd {
	var cmds []tea.Cmd
	for _, request := range requests {
		cmds = append(cmds, m.runPanelRequest(from, request))
	}
	return cmds
}

func (m *Model) runPanelRequest(from *plugin.Live, request any) tea.Cmd {
	switch request := request.(type) {
	case plugin.Select:
		_, cmd, err := m.bringForward(request.ID, forwardSelect)
		if err != nil {
			m.reportErr(err.Error())
		}
		return cmd
	case plugin.Focus:
		_, cmd, err := m.bringForward(request.ID, forwardOpen)
		if err != nil {
			m.reportErr(err.Error())
		}
		return cmd
	case plugin.Spawn:
		return m.spawnForPanel(from, request)
	case plugin.Confirm:
		if m.listClear() && m.quick() == nil {
			question := presentation.EscapeControlsInline(request.Question)
			m.push(uidialogs.NewConfirmSurface(panelConfirm{m, from, request}, uidialogs.Confirm{Label: question}, m.prefs.glyphMode))
		}
	}
	return nil
}

// spawnForPanel starts a session next to the selected one: in its group, with
// that group's environment.
func (m *Model) spawnForPanel(from *plugin.Live, asked plugin.Spawn) tea.Cmd {
	names, index := m.cachedDefaultToolSelection()
	if asked.Tool == "" && len(names) > 0 {
		asked.Tool = names[index]
	}
	if !slices.Contains(names, asked.Tool) {
		m.reportErr(fmt.Sprintf("%s asked for a session with %q, which is not an enabled CLI", from.Plugin, asked.Tool))
		return nil
	}
	sess, _ := m.selected()
	defaults := m.spawnDefaults(sess.Group)
	m.clearErr()
	m.dispatchSpawn(uilaunch.Request{
		Kind: uilaunch.Plugin, ToolName: asked.Tool, Name: asked.Name, Group: sess.Group, Prompt: asked.Prompt,
		PickWorktree: asked.Worktree, WantWorktree: asked.Worktree, RawDir: asked.Directory,
		Choice: config.Choice{Model: asked.Model, Effort: asked.Effort},
		Base:   defaults.Base, Environment: defaults.Env, Pane: defaults.Pane,
	})
	return m.nextEffectCmd()
}

// panelConfirm is the card a panel's question is asked on.
type panelConfirm struct {
	*Model
	live  *plugin.Live
	asked plugin.Confirm
}

func (r panelConfirm) Paint(_, question, consequence string, _ bool, _ string) string {
	return r.confirmCard(presentation.EscapeControlsInline(cmp.Or(r.live.Title, r.live.String())), question, consequence, false, "yes")
}

func (r panelConfirm) Run() tea.Cmd {
	r.live.Accept(r.asked)
	return nil
}

func (m *Model) panelLine() string {
	if lines := m.panel.drawn.Lines; m.panel.cursor < len(lines) {
		return lines[m.panel.cursor].ID
	}
	return ""
}

// nearestLine is the first line from at that the cursor can stop on, looking
// the way of step first.
func nearestLine(lines []plugin.Line, at, step int) int {
	at = min(max(at, 0), max(len(lines)-1, 0))
	for _, way := range []int{step, -step} {
		for i := at; i >= 0 && i < len(lines); i += way {
			if lines[i].ID != "" {
				return i
			}
		}
	}
	return at
}

func (m *Model) movePanel(step int) {
	m.panel.cursor = nearestLine(m.panel.drawn.Lines, m.panel.cursor+step, max(min(step, 1), -1))
}

func (m *Model) panelRows() int { return max(m.listBodyHeight()-panelHeadRows, 1) }

func (m *Model) panelKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	m.gens.foreground++
	key := keybind.Normalize(msg.String())
	live := m.panel.live
	switch key {
	case "up", "k":
		m.movePanel(-1)
	case "down", "j":
		m.movePanel(1)
	case "pgup":
		m.movePanel(-m.panelRows())
	case "pgdn":
		m.movePanel(m.panelRows())
	case "home":
		m.movePanel(-len(m.panel.drawn.Lines))
	case "end":
		m.movePanel(len(m.panel.drawn.Lines))
	case "esc":
		m.dropPanelKeys()
	case live.Key:
		m.closePanel()
	default:
		if slices.ContainsFunc(live.Keys, func(own [2]string) bool { return own[0] == key }) {
			live.Press(key, m.panelLine())
			return true, nil
		}
		// The rest of the list's keys act on a row the user is not looking at.
		action, _ := m.listKeys().ActionFor(key)
		return !slices.Contains([]string{keybind.Help, keybind.Quit, keybind.Messages, keybind.Settings}, action), nil
	}
	return true, nil
}

// panelMouse runs the mouse over an open panel: the wheel and a click move the
// cursor, and a click on the line it is on presses the panel's first key.
func (m *Model) panelMouse(msg tea.MouseMsg) (tea.Cmd, bool) {
	if m.panel.live == nil || m.layout.split.ResizeMode || m.layout.split.Dragging || !m.onContentColumn(msg.X, msg.Y) {
		return nil, false
	}
	if tea.MouseEvent(msg).IsWheel() {
		m.movePanel(presentation.WheelStep(msg))
		return nil, true
	}
	if !isLeftPress(msg) {
		return nil, true
	}
	hadKeys := len(m.surfaces) > 0
	if !m.takePanelKeys() {
		return nil, true
	}
	start, _ := m.bodyYRange()
	line, lines := m.panel.top+msg.Y-start-panelHeadRows, m.panel.drawn.Lines
	if msg.Y-start < panelHeadRows || line >= len(lines) || lines[line].ID == "" {
		return nil, true
	}
	if hadKeys && line == m.panel.cursor && len(m.panel.live.Keys) > 0 {
		m.panel.live.Press(m.panel.live.Keys[0][0], lines[line].ID)
	}
	m.panel.cursor = line
	return nil, true
}

// panelLines paints the open panel in the preview's column.
func (m *Model) panelLines(width, height int) []contentLine {
	gutter, inner := strings.Repeat(" ", contentGutter), max(width-2*contentGutter, 0)
	p := &m.panel
	_, active := surfaceOf[*panelSurface](m)
	title, picked := uitheme.MutedStyle().Bold(true), uitheme.BlockHex()
	if active {
		title, picked = lipgloss.NewStyle().Foreground(uitheme.ColorAccent()).Bold(true), uitheme.SelectedHex()
	}
	lines, rows := p.drawn.Lines, max(height-panelHeadRows, 0)
	if p.drawn.Off != "" {
		lines = nil
		for _, line := range strings.Split(ansi.Wordwrap(p.drawn.Off, inner, ""), "\n") {
			lines = append(lines, plugin.Line{Spans: []plugin.Span{{Text: line, Style: "error"}}})
		}
	}
	if p.cursor == nearestLine(lines, 0, 1) {
		p.top = 0 // the cursor cannot reach a heading over the first line
	}
	p.top = max(min(p.top, p.cursor, len(lines)-rows), p.cursor-rows+1, 0)
	shown := lines[p.top:min(p.top+rows, len(lines))]
	place := ""
	if len(shown) < len(lines) {
		place = uitheme.SubtleStyle().Render(fmt.Sprintf("%d-%d of %d", p.top+1, p.top+len(shown), len(lines)))
	}
	out := make([]contentLine, 0, height)
	out = append(out, contentLine{Text: gutter + uipreview.FitColumns([]string{title.Render(presentation.EscapeControlsInline(p.live.Title))}, []string{place, ""}, inner)}, contentLine{Rule: true})
	for i, line := range shown {
		text := gutter + panelText(line, inner)
		if p.top+i == p.cursor && line.ID != "" {
			out = append(out, contentLine{Raw: true, Text: uitheme.Paint(text, width, picked)})
			continue
		}
		out = append(out, contentLine{Text: text})
	}
	for len(out) < height {
		out = append(out, contentLine{})
	}
	return out[:max(height, 0)]
}

func panelText(line plugin.Line, width int) string {
	var text strings.Builder
	for _, span := range line.Spans {
		cell := presentation.EscapeControlsInline(span.Text)
		if span.Width > 0 {
			cell = ansi.Truncate(cell, span.Width, "…")
			cell += strings.Repeat(" ", span.Width-ansi.StringWidth(cell))
		}
		text.WriteString(panelStyle(span.Style).Render(cell))
	}
	return ansi.Truncate(text.String(), width, "…")
}

func panelStyle(name string) lipgloss.Style {
	switch name {
	case "":
		return uitheme.ValueStyle()
	case "bright":
		return lipgloss.NewStyle().Foreground(uitheme.ColorBright()).Bold(true)
	case "muted":
		return uitheme.MutedStyle()
	case "subtle":
		return uitheme.SubtleStyle()
	case "accent":
		return lipgloss.NewStyle().Foreground(uitheme.ColorAccent())
	case "ok":
		return uitheme.DoneStyle()
	case "warn":
		return uitheme.WarnStyle()
	case "error":
		return uitheme.ErrStyle()
	}
	return lipgloss.NewStyle().Foreground(statusColor(name))
}

// withPanelKeys puts the keys plugins added first in the list's footer.
func (m *Model) withPanelKeys(section legendSection) legendSection {
	var pairs [][2]string
	var actions []bool
	for _, p := range m.panel.offered {
		pairs, actions = append(pairs, m.panelKeyHint(p.Key, p.Title)), append(actions, true)
	}
	for _, hint := range m.addedKeyHints() {
		pairs, actions = append(pairs, hint), append(actions, true)
	}
	section.Pairs, section.ActionPairs = append(pairs, section.Pairs...), append(actions, section.ActionPairs...)
	return section
}

func (m *Model) panelKeyHint(key, does string) [2]string {
	if parsed, err := keybind.Parse(key); err == nil {
		key = presentation.KeyLabel(m.prefs.glyphMode, parsed.Glyph())
	}
	return [2]string{key, presentation.EscapeControlsInline(does)}
}

// panelSurface is the keyboard while an open panel has it. The panel itself is
// painted with the list, so it stays when the keys go back.
type panelSurface struct{ m *Model }

func (s *panelSurface) Key(_ uisurface.Host, msg tea.KeyMsg) (bool, tea.Cmd) {
	return s.m.panelKey(msg)
}

// Mouse gives the list the keyboard back on a press outside the panel.
func (s *panelSurface) Mouse(_ uisurface.Host, msg tea.MouseMsg) tea.Cmd {
	if cmd, ok := s.m.panelMouse(msg); ok {
		return cmd
	}
	if msg.Action == tea.MouseActionPress && !tea.MouseEvent(msg).IsWheel() {
		s.m.dropPanelKeys()
	}
	_, cmd := s.m.listMouse(msg)
	return cmd
}

func (s *panelSurface) Click(uisurface.Host, int) tea.Cmd { return nil }

func (s *panelSurface) Wheel(uisurface.Host, tea.KeyMsg) tea.Cmd { return nil }

func (s *panelSurface) View(_ uisurface.Host, below string) string { return below }

func (s *panelSurface) Footer() [][2]string {
	live := s.m.panel.live
	pairs := make([][2]string, 0, len(live.Keys)+3)
	for _, own := range live.Keys {
		pairs = append(pairs, s.m.panelKeyHint(own[0], own[1]))
	}
	return append(pairs, [2]string{presentation.NavigationLabel(s.m.prefs.glyphMode, "↑↓"), "move"}, [2]string{"esc", "back to the list"}, s.m.panelKeyHint(live.Key, "close"))
}

func (s *panelSurface) Owner() uisurface.Owner { return uisurface.Manager }

func (s *panelSurface) Dismissible() bool { return false }

func (s *panelSurface) Leave(uisurface.Host) {}
