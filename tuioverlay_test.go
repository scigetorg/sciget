package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// overlayText returns lines' text, one per line.
func overlayText(lines []overlayLine) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.text + "\n")
	}
	return b.String()
}

func TestHelpLines(t *testing.T) {
	const width = 76
	lines := helpLines(width, cliCommands())
	text := overlayText(lines)
	var headings []string
	for _, l := range lines {
		if lipgloss.Width(l.text) > width {
			t.Errorf("line %q is wider than %d", l.text, width)
		}
		if l.style == "heading" {
			headings = append(headings, l.text)
		}
	}
	if want := []string{"Navigation", "Terminals", "Sessions", "CLI commands"}; !slices.Equal(headings, want) {
		t.Errorf("headings %q, want %q", headings, want)
	}
	want := []string{"it opens bash", "inside the container", "+ Add to session", "Clear session",
		"Open a terminal (+N)", "sciget add <tool/version>", "sciget session list", "sciget session remove",
		"sciget session clear", "sciget session which", "sciget help ", "sciget completion "}
	root := newRootCommand()
	for _, c := range root.Commands() {
		if !c.Hidden {
			want = append(want, "sciget "+c.Name()+" ")
		}
	}
	for _, s := range want {
		if !strings.Contains(text, s) {
			t.Errorf("help lacks %q:\n%s", s, text)
		}
	}
	if strings.Contains(text, "sciget apptainer") {
		t.Error("help lists the hidden apptainer command")
	}
}

func TestAboutLines(t *testing.T) {
	const width = 76
	fsl := container{tool: "fsl", version: "6.0.3", image: "fsl_6.0.3", buildDate: "20200905", catalog: "neuro",
		categories: []string{"imaging", "registration"}, licences: []string{"FSL"},
		dois: []string{"10.1016/x", "https://example.org/paper"}, mirrors: []string{"https://example.org/{file}"},
		entries: []entry{{label: "fsleyesGUI", exec: "fsleyes"}}}
	bare := container{tool: "bare", version: "1", image: "bare_1", buildDate: "20200101", catalog: "lab"}
	list := &commandList{Found: []string{"bet", "flirt"}, Help: "# FSL\n\tindented\x1b[31mred\x07\n"}
	for _, tt := range []struct {
		name     string
		c        container
		location string
		module   string
		loading  bool
		list     *commandList
		err      error
		want     []string
		lacks    []string
	}{
		{name: "on this machine", c: fsl, location: onHere + " (downloaded)", module: "module load fsl/6.0.3", list: list,
			want: []string{"Name         fsl/6.0.3", "Build        20200905 (fsl_6.0.3_20200905)", "Catalog      neuro",
				"Categories   imaging, registration", "Licence      FSL",
				"DOI          https://doi.org/10.1016/x, https://example.org/paper", "GUI apps     fsleyes",
				"Location     On this machine (downloaded)", "sciget shell fsl/6.0.3", "sciget shell --container fsl/6.0.3",
				"sciget exec fsl/6.0.3 <command>", "Module:           module load fsl/6.0.3",
				"Commands (2)", "bet, flirt", "README", "# FSL", "    indentedred\n"},
			lacks: []string{"\x1b", "\x07", "\t"}},
		{name: "fields left empty", c: bare, location: notHere, module: "none", err: notOnMachineError{name: "bare/1"},
			want:  []string{"Licence      none", "DOI          none", "GUI apps     none", "Not on this machine yet\n"},
			lacks: []string{"Install", "Module:  "}},
		{name: "not on this machine, with mirrors", c: fsl, location: notHere, err: notOnMachineError{name: "fsl/6.0.3"},
			want: []string{"Not on this machine yet; Install to see its commands and README"}},
		{name: "loading", c: fsl, loading: true, want: []string{"Reading its commands and README…"}, lacks: []string{"Commands ("}},
		{name: "error", c: fsl, err: errors.New("listing the commands of fsl/6.0.3: boom"),
			want: []string{"Couldn't read its commands: listing the commands of fsl/6.0.3: boom"}},
		{name: "no README", c: fsl, list: &commandList{}, want: []string{"Commands (0)", "This container has no /README.md"}},
		{name: "README cut at 64 KiB", c: fsl, list: &commandList{Help: strings.Repeat("é", 40000)},
			want: []string{"… (the README is cut at 64 KiB)"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := testModel(t, 160, 45, []container{tt.c})
			m.location, m.module = tt.location, tt.module
			m.aboutLoading, m.aboutList, m.aboutErr = tt.loading, tt.list, tt.err
			lines := m.aboutLines(width)
			for _, l := range lines {
				if lipgloss.Width(l.text) > width {
					t.Errorf("line %q is wider than %d", l.text, width)
				}
			}
			text := overlayText(lines)
			for _, s := range tt.want {
				if !strings.Contains(text, s) {
					t.Errorf("About lacks %q:\n%s", s, text)
				}
			}
			for _, s := range tt.lacks {
				if strings.Contains(text, s) {
					t.Errorf("About has %q:\n%s", s, text)
				}
			}
		})
	}
}

func TestTruncateUTF8(t *testing.T) {
	for _, tt := range []struct {
		name    string
		s       string
		limit   int
		want    string
		wantCut bool
	}{
		{name: "short", s: "abc", limit: 3, want: "abc"},
		{name: "cut", s: "abcd", limit: 3, want: "abc", wantCut: true},
		{name: "cut before a split rune", s: "aé", limit: 2, want: "a", wantCut: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got, cut := truncateUTF8(tt.s, tt.limit); got != tt.want || cut != tt.wantCut {
				t.Errorf("truncateUTF8 = %q, %v; want %q, %v", got, cut, tt.want, tt.wantCut)
			}
		})
	}
}

func TestWrapAll(t *testing.T) {
	for _, tt := range []struct {
		name  string
		s     string
		width int
		want  []string
	}{
		{name: "empty", want: []string{""}, width: 5},
		{name: "words", s: "aa bb cc", width: 5, want: []string{"aa bb", "cc"}},
		{name: "a long word is cut, not shortened", s: "x abcdefghij y", width: 4, want: []string{"x", "abcd", "efgh", "ij y"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := wrapAll(tt.s, tt.width); !slices.Equal(got, tt.want) {
				t.Errorf("wrapAll = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOverlayInput(t *testing.T) {
	f1 := tea.KeyPressMsg{Code: tea.KeyF1}
	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	wheelDown := tea.MouseWheelMsg{X: 80, Y: 20, Button: tea.MouseWheelDown}
	for _, tt := range []struct {
		name        string
		loadErr     error
		msgs        []tea.Msg
		wantOverlay string
		wantTop     int
		wantSearch  string
		wantApps    int // apps shown, so a click that passed through shows
		wantQuit    bool
	}{
		{name: "F1 opens Help", msgs: []tea.Msg{f1}, wantOverlay: "help", wantApps: 2},
		{name: "? opens Help from an empty search", msgs: []tea.Msg{typed('?')}, wantOverlay: "help", wantApps: 2},
		{name: "? types into a search with focus and text", msgs: []tea.Msg{typed('f'), typed('?')},
			wantSearch: "f?"},
		{name: "? opens Help when the search has text but not focus", msgs: []tea.Msg{typed('f'), tab, typed('?')},
			wantOverlay: "help", wantSearch: "f", wantApps: 1},
		{name: "the Help pill opens Help on release", msgs: []tea.Msg{press(112, 1), release(112, 1)},
			wantOverlay: "help", wantApps: 2},
		{name: "Help in the empty state", loadErr: errNoCatalogs, msgs: []tea.Msg{f1}, wantOverlay: "help", wantApps: 2},
		{name: "Esc closes without quitting", msgs: []tea.Msg{f1, esc}, wantApps: 2},
		{name: "q closes", msgs: []tea.Msg{f1, typed('q')}, wantApps: 2},
		{name: "Enter closes", msgs: []tea.Msg{f1, enter}, wantApps: 2},
		{name: "F1 closes", msgs: []tea.Msg{f1, f1}, wantApps: 2},
		{name: "? closes Help", msgs: []tea.Msg{f1, typed('?')}, wantApps: 2},
		{name: "typing does not reach the search", msgs: []tea.Msg{f1, typed('x')}, wantOverlay: "help", wantApps: 2},
		{name: "a click outside closes and does not pass through", msgs: []tea.Msg{f1, press(5, 10), release(5, 10)},
			wantApps: 2},
		{name: "a click on the close mark closes", msgs: []tea.Msg{f1, press(110, 4)}, wantApps: 2},
		{name: "a click inside keeps it open", msgs: []tea.Msg{f1, press(80, 20)}, wantOverlay: "help", wantApps: 2},
		{name: "the wheel scrolls", msgs: []tea.Msg{f1, wheelDown}, wantOverlay: "help", wantTop: 3, wantApps: 2},
		{name: "Down and Home", msgs: []tea.Msg{f1, down, down, tea.KeyPressMsg{Code: tea.KeyHome}},
			wantOverlay: "help", wantApps: 2},
		{name: "PgDn scrolls a page, up to the end", msgs: []tea.Msg{f1, tea.KeyPressMsg{Code: tea.KeyPgDown}},
			wantOverlay: "help", wantTop: min(31, len(helpLines(76, cliCommands()))-32), wantApps: 2},
		{name: "Ctrl+C asks to quit", msgs: []tea.Msg{f1, ctrlC}, wantQuit: true, wantApps: 2},
		{name: "no Help when the screen is too small", msgs: []tea.Msg{tea.WindowSizeMsg{Width: 60, Height: 20}, f1},
			wantApps: 2},
		{name: "a shrunk screen closes Help and takes keys as usual", msgs: []tea.Msg{f1, tea.WindowSizeMsg{Width: 60, Height: 20}, esc},
			wantQuit: true, wantApps: 2},
		{name: "a screen shrunk and grown again has Help closed", msgs: []tea.Msg{f1, tea.WindowSizeMsg{Width: 60, Height: 20},
			tea.WindowSizeMsg{Width: 160, Height: 45}}, wantApps: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := tuiSettings{cacheDir: t.TempDir()}
			m := newModel(s, tuiContainers, tt.loadErr, tuiState{})
			m.handle(tea.WindowSizeMsg{Width: 160, Height: 45})
			var cmd tea.Cmd
			for _, msg := range tt.msgs {
				cmd = m.handle(msg)
			}
			if m.overlay != tt.wantOverlay || m.overlayTop != tt.wantTop || m.search.Value() != tt.wantSearch ||
				len(m.apps) != tt.wantApps {
				t.Errorf("overlay %q, top %d, search %q, apps %v", m.overlay, m.overlayTop, m.search.Value(), m.apps)
			}
			if isQuit(cmd) != tt.wantQuit {
				t.Errorf("quits: %v, want %v", !tt.wantQuit, tt.wantQuit)
			}
		})
	}
}

func TestAbout(t *testing.T) {
	gromacs := container{tool: "gromacs", version: "2025.2", catalog: "eessi", modules: []string{"EESSI/2025.06"}}
	t.Run("the About button opens it and reads the commands", func(t *testing.T) {
		m := launchModel(t)
		cmd := m.press(slices.Index(buttonKinds(m), "about"))
		if cmd == nil || m.overlay != "about" || !m.aboutLoading {
			t.Fatalf("command %v, overlay %q, loading %v", cmd != nil, m.overlay, m.aboutLoading)
		}
		m.handle(aboutMsg{id: m.aboutID - 1, list: commandList{Found: []string{"old"}}})
		if !m.aboutLoading || m.aboutList != nil {
			t.Errorf("an older load's reply was used: loading %v, list %v", m.aboutLoading, m.aboutList)
		}
		m.handle(aboutMsg{id: m.aboutID, list: commandList{Found: []string{"itksnap"}}})
		if m.aboutLoading || m.aboutList == nil || !slices.Equal(m.aboutList.Found, []string{"itksnap"}) {
			t.Errorf("loading %v, list %v", m.aboutLoading, m.aboutList)
		}
	})
	t.Run("closing drops the load", func(t *testing.T) {
		m := launchModel(t)
		m.openAbout()
		id := m.aboutID
		m.handle(esc)
		m.handle(aboutMsg{id: id, err: errors.New("late")})
		if m.overlay != "" || m.aboutLoading || m.aboutErr != nil || m.aboutCancel != nil {
			t.Errorf("overlay %q, loading %v, err %v", m.overlay, m.aboutLoading, m.aboutErr)
		}
	})
	t.Run("not for a module entry", func(t *testing.T) {
		m := testModel(t, 160, 45, []container{gromacs})
		if cmd := m.openAbout(); cmd != nil || m.overlay != "" || slices.Contains(buttonKinds(m), "about") {
			t.Errorf("command %v, overlay %q, buttons %v", cmd != nil, m.overlay, buttonKinds(m))
		}
	})
	for _, tt := range []struct {
		name        string
		containers  []container
		readErr     error
		wantOverlay string
	}{
		{name: "a refresh reads it again", containers: tuiContainers, wantOverlay: "about"},
		{name: "a refresh that cannot read the catalogs closes it", readErr: errors.New("broken")},
		{name: "a refresh that leaves an empty state closes it"},
		{name: "a refresh that makes the entry a module closes it",
			containers: []container{{tool: "itksnap", version: "4.4.0", catalog: "eessi", modules: []string{"EESSI/2025.06"}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := launchModel(t)
			m.openAbout()
			id := m.aboutID
			m.handle(aboutMsg{id: id, list: commandList{}})
			cmd := m.handle(refreshMsg{containers: tt.containers, readErr: tt.readErr})
			if m.overlay != tt.wantOverlay || m.aboutList != nil || m.aboutID == id ||
				(cmd != nil) != (tt.wantOverlay != "") || m.aboutLoading != (tt.wantOverlay != "") {
				t.Errorf("overlay %q, list %v, id %d (was %d), command %v, loading %v",
					m.overlay, m.aboutList, m.aboutID, id, cmd != nil, m.aboutLoading)
			}
		})
	}
}

func TestAboutCommands(t *testing.T) {
	cached := commandList{Found: []string{"cached"}}
	for _, tt := range []struct {
		name     string
		date     string // the build on this machine; "" for none
		want     commandList
		wantRuns int
		wantErr  bool
	}{
		{name: "the catalog's build reads the cache", date: "20200905", want: cached},
		{name: "an older build runs the finder", date: "20190101", want: finderWant, wantRuns: 1},
		{name: "not on this machine", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _, store := localCatalog(t)
			apptainer, runs := fakeFinderApptainer(t, false)
			if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{
				"cache_dir": filepath.Join(filepath.Dir(store), "cache"), "container_dir": store, "apptainer_path": apptainer,
			}); err != nil {
				t.Fatal(err)
			}
			cfg, err := readConfig()
			if err != nil {
				t.Fatal(err)
			}
			cachePath, err := commandCachePath(cfg, c)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cachePath, []byte(`{"found": ["cached"]}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.date != "" {
				layout, _, err := cfg.get("container_layout")
				if err != nil {
					t.Fatal(err)
				}
				built := c
				built.buildDate = tt.date
				makeContainerPath(t, store, layout, built, false)
			}
			got, err := aboutCommands(context.Background(), cfg, c)
			var missing notOnMachineError
			if tt.wantErr != errors.As(err, &missing) || !tt.wantErr && err != nil {
				t.Fatalf("err = %v, want not on this machine: %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) || runs() != tt.wantRuns {
				t.Errorf("got %+v after %d finder runs, want %+v after %d", got, runs(), tt.want, tt.wantRuns)
			}
			if data, err := os.ReadFile(cachePath); err != nil || string(data) != `{"found": ["cached"]}` {
				t.Errorf("cache = %q, %v; want it unchanged", data, err)
			}
		})
	}
}
