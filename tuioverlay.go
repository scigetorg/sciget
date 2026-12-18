package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// The TUI's overlays: Help, and About & commands for a container. Each is
// a scrollable box over the screen that takes all input until it closes.

// maxReadme is how much of a container's README About shows, in bytes.
const maxReadme = 64 << 10

// aboutMsg is a container's command list, for About load id.
type aboutMsg struct {
	id   int
	list commandList
	err  error
}

// overlayLine is one line of an overlay, with its style: "", "heading",
// "muted", "accent" or "err".
type overlayLine struct{ text, style string }

// openHelp opens Help, listing the CLI's commands as they are now.
func (m *model) openHelp() {
	m.closeOverlay()
	m.overlay, m.helpCLI = "help", cliCommands()
}

// cliCommands returns each visible top-level command's name and summary.
func cliCommands() [][2]string {
	root := newRootCommand()
	addHelpCommand(root)
	addCompletionCommand(root)
	var out [][2]string
	for _, c := range root.Commands() {
		if !c.Hidden {
			out = append(out, [2]string{c.Name(), c.Short})
		}
	}
	return out
}

// openAbout opens About & commands for the selected container and returns
// a command that reads its command list: afresh with the finder for an
// older build, since the cache holds the catalog build's, else through the
// cache.
func (m *model) openAbout() tea.Cmd {
	c, ok := m.selected()
	if !ok || len(c.modules) > 0 {
		return nil
	}
	m.closeOverlay()
	m.overlay, m.aboutLoading = "about", true
	m.aboutID++
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	m.aboutCancel = cancel
	id, cfg := m.aboutID, m.s.cfg
	return func() tea.Msg {
		defer cancel()
		list, err := aboutCommands(ctx, cfg, c)
		return aboutMsg{id: id, list: list, err: err}
	}
}

// aboutCommands returns c's command list, as a session reads it.
func aboutCommands(ctx context.Context, cfg config, c container) (commandList, error) {
	loc, err := locate(cfg, c)
	switch {
	case err != nil:
		return commandList{}, err
	case loc.older:
		return runFinder(ctx, cfg, loc.path)
	}
	return listCommands(ctx, cfg, c, loc)
}

// closeOverlay closes any overlay, stopping About's load and dropping
// what it read.
func (m *model) closeOverlay() {
	if m.aboutCancel != nil {
		m.aboutCancel()
	}
	m.aboutID++ // a load still running is dropped
	m.overlay, m.overlayTop, m.pressed = "", 0, target{}
	m.aboutCancel, m.aboutLoading, m.aboutList, m.aboutErr = nil, false, nil, nil
}

// overlayRect is the overlay's box, centred.
func (m model) overlayRect() rect {
	w, h := min(m.width-4, 80), min(m.height-4, 36)
	return rect{(m.width - w) / 2, (m.height - h) / 2, w, h}
}

// overlayBody is the box's text area: inside the border, above the footer
// rule and line.
func (m model) overlayBody() rect {
	r := m.overlayRect()
	return rect{r.x + 2, r.y + 1, r.w - 4, r.h - 4}
}

// closeMark is the "× Close" in the box's top edge.
func (m model) closeMark() rect {
	r := m.overlayRect()
	return rect{r.x + r.w - 11, r.y, 9, 1}
}

// handleOverlay handles msg while an overlay is open and the screen is
// big enough to show it. It reports whether msg was input the overlay took.
func (m *model) handleOverlay(msg tea.Msg) (bool, tea.Cmd) {
	if m.overlay == "" || m.layout().tooSmall {
		return false, nil
	}
	body := m.overlayBody()
	scroll := func(top int) {
		m.overlayTop = clamp(top, 0, max(0, len(m.overlayLines(body.w))-body.h))
	}
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch msg.String() {
		case "esc", "q", "enter", "f1":
			m.closeOverlay()
		case "?":
			if m.overlay == "help" {
				m.closeOverlay()
			}
		case "ctrl+c":
			m.closeOverlay()
			return true, m.quitOrWarn()
		case "up":
			scroll(m.overlayTop - 1)
		case "down":
			scroll(m.overlayTop + 1)
		case "pgup":
			scroll(m.overlayTop - body.h + 1)
		case "pgdown":
			scroll(m.overlayTop + body.h - 1)
		case "home":
			scroll(0)
		case "end":
			scroll(len(m.overlayLines(body.w)))
		}
	case tea.MouseWheelMsg:
		if msg.Button == tea.MouseWheelUp {
			scroll(m.overlayTop - 3)
		} else {
			scroll(m.overlayTop + 3)
		}
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft && (!m.overlayRect().has(msg.X, msg.Y) || m.closeMark().has(msg.X, msg.Y)) {
			m.closeOverlay()
		}
	case tea.MouseReleaseMsg, tea.PasteMsg:
	default:
		return false, nil
	}
	return true, nil
}

// overlayLines returns the open overlay's lines, wrapped to width.
func (m model) overlayLines(width int) []overlayLine {
	if m.overlay == "help" {
		return helpLines(width, m.helpCLI)
	}
	return m.aboutLines(width)
}

// helpLines returns Help's lines, with cli from cliCommands, wrapped to
// width.
func helpLines(width int, cli [][2]string) []overlayLine {
	var out []overlayLine
	heading := func(title string) {
		if len(out) > 0 {
			out = append(out, overlayLine{})
		}
		out = append(out, overlayLine{text: title, style: "heading"})
	}
	add := func(prefix, text string) {
		for _, line := range hang(prefix, text, width) {
			out = append(out, overlayLine{text: line})
		}
	}
	para := func(text string) { add("", text) }
	item := func(key, text string) { add(fmt.Sprintf("%-26s ", key), text) }

	heading("Navigation")
	item("Type anywhere", "Search by name, version, category or description")
	item("Tab, Shift+Tab", "Move between controls")
	item("Arrow keys", "Move within a list or the buttons")
	item("Enter or click", "Use the control")
	item("F1 or ?", "Open this help (? types into the search when it has focus and text)")
	item("Esc", "Close this help, or quit sciget")
	item("Ctrl+C", "Quit sciget")

	heading("Terminals")
	para("Open a terminal opens your own shell with the container's commands, as a session: your host tools stay available. For a module entry, it opens bash with its modules loaded.")
	para("Open container shell opens a shell inside the container, with its name and version in the prompt. Use it to work in the container's own environment.")
	para("Type exit in either to return.")

	heading("Sessions")
	para("+ Add to session stages a container for the next terminal; Clear session unstages them all. Open a terminal (+N) then opens one session with the selected container and the N staged ones.")
	para("Inside a session:")
	item("sciget add <tool/version>", "Add a container's commands")
	item("sciget session list", "List the session's containers")
	item("sciget session remove", "Remove a container's commands")
	item("sciget session clear", "Remove them all")
	item("sciget session which <cmd>", "Show which container provides a command")
	item("exit", "Leave the session")

	heading("CLI commands")
	for _, c := range cli {
		item("sciget "+c[0], c[1])
	}
	return out
}

// aboutLines returns About's lines for the selected container, wrapped to
// width.
func (m model) aboutLines(width int) []overlayLine {
	c, _ := m.selected()
	var out []overlayLine
	heading := func(title string) {
		if len(out) > 0 {
			out = append(out, overlayLine{})
		}
		out = append(out, overlayLine{text: title, style: "heading"})
	}
	add := func(prefix, text, style string) {
		for _, line := range hang(prefix, printable(text), width) {
			out = append(out, overlayLine{text: line, style: style})
		}
	}
	field := func(label, value string) {
		if value == "" {
			value = "none"
		}
		add(fmt.Sprintf("%-12s ", label), value, "")
	}

	heading("About")
	field("Name", c.name())
	field("Build", c.buildDate+" ("+c.fileName()+")")
	field("Catalog", c.catalog)
	field("Description", c.description)
	field("Categories", strings.Join(c.categories, ", "))
	field("Licence", strings.Join(c.licences, ", "))
	var dois []string
	for _, d := range c.dois {
		if !strings.HasPrefix(d, "http://") && !strings.HasPrefix(d, "https://") {
			d = "https://doi.org/" + d
		}
		dois = append(dois, d)
	}
	field("DOI", strings.Join(dois, ", "))
	var guis []string
	for _, e := range c.entries {
		guis = append(guis, e.label)
	}
	field("GUI apps", strings.Join(guis, ", "))
	field("Location", m.location)
	field("Module", m.module)

	heading("Use it from the command line")
	add("Session:          ", shellJoin([]string{"sciget", "shell", c.name()}), "accent")
	add("Container shell:  ", shellJoin([]string{"sciget", "shell", "--container", c.name()}), "")
	add("Run a command:    ", shellJoin([]string{"sciget", "exec", c.name()})+" <command>", "")
	if strings.HasPrefix(m.module, "module load ") {
		add("Module:           ", m.module, "")
	}

	heading("Commands and README")
	var missing notOnMachineError
	switch {
	case m.aboutLoading:
		out = append(out, overlayLine{text: m.spin.View() + " Reading its commands and README…", style: "accent"})
	case errors.As(m.aboutErr, &missing) && len(c.mirrors) > 0:
		add("", "Not on this machine yet; Install to see its commands and README", "muted")
	case errors.As(m.aboutErr, &missing):
		add("", "Not on this machine yet", "muted")
	case m.aboutErr != nil:
		add("", "Couldn't read its commands: "+m.aboutErr.Error(), "err")
	case m.aboutList != nil:
		excludes, _ := m.s.cfg.getList("finder_excludes")
		names, _ := moduleCommands(*m.aboutList, excludes)
		out = append(out, overlayLine{text: fmt.Sprintf("Commands (%d)", len(names)), style: "accent"})
		add("", strings.Join(names, ", "), "")
		out = append(out, overlayLine{}, overlayLine{text: "README", style: "accent"})
		readme, cut := truncateUTF8(m.aboutList.Help, maxReadme)
		if strings.TrimSpace(readme) == "" {
			add("", "This container has no /README.md", "muted")
			break
		}
		for _, line := range strings.Split(strings.TrimRight(readme, "\n"), "\n") {
			line = printable(strings.ReplaceAll(line, "\t", "    "))
			text := strings.TrimLeft(line, " ")
			add(strings.Repeat(" ", min(len(line)-len(text), width/2)), text, "")
		}
		if cut {
			add("", "… (the README is cut at 64 KiB)", "muted")
		}
	}
	return out
}

// truncateUTF8 cuts s to at most limit bytes on a rune boundary, and
// reports whether it cut.
func truncateUTF8(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit], true
}

// hang word-wraps text to width after prefix, indenting the lines after
// the first by prefix's width.
func hang(prefix, text string, width int) []string {
	lines := wrapAll(text, max(1, width-lipgloss.Width(prefix)))
	for i := range lines {
		lines[i] = prefix + lines[i]
		prefix = strings.Repeat(" ", lipgloss.Width(prefix))
	}
	return lines
}

// wrapAll word-wraps s to width, cutting words longer than a line; an
// empty s is one empty line.
func wrapAll(s string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(s) {
		for _, part := range chop(word, max(1, width)) {
			if line != "" && lipgloss.Width(line+" "+part) > width {
				lines = append(lines, line)
				line = ""
			}
			line = strings.TrimPrefix(line+" "+part, " ")
		}
	}
	return append(lines, line)
}

// viewOverlay draws the open overlay: a bordered box with its title and
// close mark, the visible lines, and a footer.
func (m model) viewOverlay(put draw) {
	if m.overlay == "" {
		return
	}
	r, body := m.overlayRect(), m.overlayBody()
	lines := m.overlayLines(body.w)
	top := clamp(m.overlayTop, 0, max(0, len(lines)-body.h))
	title := "Help"
	if m.overlay == "about" {
		c, _ := m.selected()
		title = "About · " + printable(c.name())
	}
	bg := lipgloss.NewStyle().Background(m.th.band)
	edge := bg.Inherit(m.th.accent)
	title = fit(title, r.w-16)
	rows := []string{edge.Render("┌─ ") + edge.Bold(true).Render(title) +
		edge.Render(" "+strings.Repeat("─", max(0, r.w-16-lipgloss.Width(title)))+" ") +
		bg.Inherit(m.th.muted).Bold(true).Render(" × Close ") + edge.Render("─┐")}
	styles := map[string]lipgloss.Style{"": m.th.text, "heading": m.th.heading, "muted": m.th.muted,
		"accent": m.th.accent.Bold(true), "err": m.th.err}
	for i := range body.h {
		text, style := "", ""
		if top+i < len(lines) {
			text, style = lines[top+i].text, lines[top+i].style
		}
		rows = append(rows, edge.Render("│ ")+bg.Inherit(styles[style]).Render(pad(fit(text, body.w), body.w))+edge.Render(" │"))
	}
	hint := "↑↓ PgUp PgDn or wheel to scroll · Esc to close"
	if len(lines) > body.h {
		hint = fmt.Sprintf("%d–%d of %d · ", top+1, min(len(lines), top+body.h), len(lines)) + hint
	}
	rows = append(rows, edge.Render("├"+strings.Repeat("─", r.w-2)+"┤"),
		edge.Render("│ ")+bg.Inherit(m.th.muted).Render(pad(fit(hint, body.w), body.w))+edge.Render(" │"),
		edge.Render("└"+strings.Repeat("─", r.w-2)+"┘"))
	put(r.x, r.y, strings.Join(rows, "\n"))
}
