package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// pullModel returns launchModel's model with itksnap not on this machine
// and its config file at a temporary path.
func pullModel(t *testing.T) model {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("SCIGET_CONFIG", path)
	m := launchModel(t)
	m.location = notHere
	m.s.cfg = config{path: path, overrides: map[string]string{}}
	return m
}

func TestTUIPull(t *testing.T) {
	t.Run("Install button", func(t *testing.T) {
		for _, tt := range []struct{ location, module, want string }{
			{location: notHere, want: "install"},
			{location: onHere + " (downloaded)", module: "none · Install makes one", want: "install"},
			{location: onHere + " (an older build)", module: "module load itksnap/4.4.0", want: "install"},
			{location: onHere + " (downloaded)", module: "module load itksnap/4.4.0 (from an older build · Install updates it)", want: "install"},
			{location: onHere + " (downloaded)", module: "module load itksnap/4.4.0", want: "stage"},
			{location: onHere + " (neuro share)", module: "the neuro share's own modules", want: "stage"},
		} {
			m := pullModel(t)
			m.location, m.module = tt.location, tt.module
			if kinds := buttonKinds(m); kinds[len(kinds)-2] != tt.want || kinds[len(kinds)-1] != "about" {
				t.Errorf("%s, %s: buttons %v, want %s before about", tt.location, tt.module, kinds, tt.want)
			}
		}
	})
	t.Run("without mirrors", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.json")
		t.Setenv("SCIGET_CONFIG", path)
		containers := slices.Clone(tuiContainers)
		containers[len(containers)-1].mirrors = nil // itksnap
		withoutMirrors := func(location, module string) model {
			m := testModel(t, 160, 45, containers)
			m.selectName("itksnap", "4.4.0")
			m.locFor, m.location, m.module = "itksnap/4.4.0", location, module
			return m
		}
		for _, tt := range []struct{ location, module, want string }{
			{location: notHere, want: "gui"},
			{location: onHere + " (an older build)", module: "module load itksnap/4.4.0", want: "stage"},
			{location: onHere + " (downloaded)", module: "none · Install makes one", want: "install"},
			{location: "couldn't check: permission denied", module: "none · Install makes one", want: "gui"},
		} {
			if kinds := buttonKinds(withoutMirrors(tt.location, tt.module)); kinds[len(kinds)-2] != tt.want {
				t.Errorf("%s, %s: buttons %v, want %s before about", tt.location, tt.module, kinds, tt.want)
			}
		}
		m := withoutMirrors(notHere, "")
		m.s.cfg = config{path: path, overrides: map[string]string{"auto_pull": "true"}}
		if cmd := m.launch(1); cmd != nil || m.asking != "" || len(m.pulls) != 0 ||
			!strings.Contains(m.statusFor().detail, "nothing to run") {
			t.Errorf("command %v, asking %q, pulls %d, status %+v", cmd != nil, m.asking, len(m.pulls), m.statusFor())
		}
	})
	t.Run("Install of an older build asks first", func(t *testing.T) {
		m := pullModel(t)
		m.location, m.module = onHere+" (an older build)", "module load itksnap/4.4.0"
		if m.press(len(m.buttons()) - 2); m.asking != "itksnap/4.4.0" || len(m.pulls) != 0 {
			t.Errorf("asking %q, pulls %d", m.asking, len(m.pulls))
		}
	})
	t.Run("a required checksum that is missing is not asked about", func(t *testing.T) {
		m := pullModel(t)
		m.s.cfg.overrides["require_checksum"] = "true"
		if cmd := m.launch(0); cmd != nil || m.asking != "" || len(m.pulls) != 0 ||
			!strings.Contains(m.statusFor().detail, "require_checksum is true") {
			t.Errorf("command %v, asking %q, pulls %d, status %+v", cmd != nil, m.asking, len(m.pulls), m.statusFor())
		}
	})
	t.Run("no", func(t *testing.T) {
		m := pullModel(t)
		m.launch(0)
		if cmd := m.press(2); cmd != nil || m.asking != "" || len(m.pulls) != 0 || buttonKinds(m)[0] != "terminal" {
			t.Errorf("command %v, asking %q, pulls %d, buttons %v", cmd != nil, m.asking, len(m.pulls), buttonKinds(m))
		}
	})
	t.Run("yes starts a download, and nothing launches after", func(t *testing.T) {
		m := pullModel(t)
		m.launch(1)
		if cmd := m.press(1); cmd == nil || len(m.pulls) != 1 || m.launches[0].action != "Install" ||
			!slices.Equal(buttonKinds(m), []string{"cancel"}) {
			t.Fatalf("command %v, pulls %d, launches %v, buttons %v", cmd != nil, len(m.pulls), m.launches, buttonKinds(m))
		}
		if auto, _ := m.s.cfg.getBool("auto_pull"); auto {
			t.Error("yes saved auto_pull")
		}
		m.handle(pullDoneMsg{id: m.pulls[0].id, loc: location{path: "/store/x.simg"}})
		if len(m.pulls) != 0 || m.launches[0].state != "finished" || m.waiting != nil || m.locFor != "" {
			t.Errorf("pulls %d, launch %+v, waiting %+v, locFor %q", len(m.pulls), m.launches[0], m.waiting, m.locFor)
		}
	})
	t.Run("always saves auto_pull", func(t *testing.T) {
		m := pullModel(t)
		m.launch(0)
		m.press(0)
		if auto, _ := m.s.cfg.getBool("auto_pull"); !auto || len(m.pulls) != 1 {
			t.Errorf("auto_pull %v, pulls %d", auto, len(m.pulls))
		}
		if saved, err := loadConfig(m.s.cfg.path); err != nil || saved.overrides["auto_pull"] != "true" {
			t.Errorf("saved %v, %v", saved.overrides, err)
		}
	})
	t.Run("a click half done when the download ends is forgotten", func(t *testing.T) {
		m := pullModel(t)
		m.s.cfg.overrides["auto_pull"] = "true"
		m.launch(0)
		m.pressed = target{ctl: buttonsControl, index: 0} // pressed on Cancel
		m.handle(pullDoneMsg{id: m.pulls[0].id, loc: location{path: "/x"}})
		if m.pressed != (target{}) {
			t.Errorf("pressed %+v, want it forgotten", m.pressed)
		}
	})
	t.Run("a failed save changes nothing", func(t *testing.T) {
		m := pullModel(t)
		// A read-only config file can be read but not saved.
		if err := os.WriteFile(m.s.cfg.path, []byte("{}"), 0o400); err != nil {
			t.Fatal(err)
		}
		m.launch(0)
		m.press(0)
		if auto, _ := m.s.cfg.getBool("auto_pull"); auto || len(m.pulls) != 0 || !strings.HasPrefix(m.statusFor().detail, "Couldn't save auto_pull") {
			t.Errorf("auto_pull %v, pulls %d, status %+v", auto, len(m.pulls), m.statusFor())
		}
		m.launch(0)
		if m.asking == "" {
			t.Error("the next launch did not ask")
		}
	})
	t.Run("parallel_pulls is a limit", func(t *testing.T) {
		m := pullModel(t)
		m.s.cfg.overrides["parallel_pulls"] = "1"
		m.pulls = []*pullRun{{name: "other/1", cancel: func() {}}}
		m.s.cfg.overrides["auto_pull"] = "true"
		if cmd := m.launch(0); cmd != nil || len(m.pulls) != 1 || !strings.Contains(m.statusFor().detail, "wait for one to finish") {
			t.Errorf("command %v, pulls %d, status %+v", cmd != nil, len(m.pulls), m.statusFor())
		}
	})
	t.Run("quit asks, then stops the pulls and quits", func(t *testing.T) {
		m := pullModel(t)
		m.s.cfg.overrides["auto_pull"] = "true"
		m.launch(0)
		cancelled := false
		m.pulls[0].cancel = func() { cancelled = true }
		if cmd := m.quitOrWarn(); cmd != nil || m.statusFor().state != "quit" || m.quitting {
			t.Fatalf("first press: command %v, status %+v", cmd != nil, m.statusFor())
		}
		if cmd := m.quitOrWarn(); cmd != nil || !m.quitting || !cancelled {
			t.Fatalf("second press: command %v, quitting %v, cancelled %v", cmd != nil, m.quitting, cancelled)
		}
		cmd := m.handle(pullDoneMsg{id: m.pulls[0].id, err: context.Canceled})
		if cmd == nil {
			t.Fatal("no quit once the pull stopped")
		}
		if _, ok := cmd().(tea.QuitMsg); !ok || m.launches[0].detail != "Install cancelled" {
			t.Errorf("message %T, launch %+v", cmd(), m.launches[0])
		}
	})
	t.Run("progress updates the active install and done formats warnings", func(t *testing.T) {
		m := pullModel(t)
		m.s.cfg.overrides["container_dir"] = "/store"
		m.s.cfg.overrides["auto_pull"] = "true"
		m.launch(0)
		p := m.pulls[0]
		cmd := m.handle(pullProgressMsg{id: p.id, host: "mirror.example", done: 2_500_000, total: 10_000_000})
		if cmd == nil {
			t.Fatal("handlePull(pullProgressMsg) did not return a follow-up waitProgress command")
		}
		wantProgress := "Downloading itksnap/4.4.0 from mirror.example to /store: 2.5 MB of 10.0 MB (25%)"
		if got := m.launches[0].detail; got != wantProgress {
			t.Errorf("progress detail = %q, want %q", got, wantProgress)
		}
		m.handle(pullDoneMsg{
			id:        p.id,
			loc:       location{path: "/store/itksnap.simg"},
			installed: "Installed itksnap/4.4.0: module itksnap/4.4.0, 1 command",
			warnings:  []string{"no checksum in catalog"},
		})
		wantDone := "Installed itksnap/4.4.0: module itksnap/4.4.0, 1 command · /store/itksnap.simg · warning: no checksum in catalog"
		if got := m.launches[0]; got.state != "finished" || got.detail != wantDone {
			t.Errorf("done launch = %+v, want finished with %q", got, wantDone)
		}
	})
	t.Run("install failure records the error", func(t *testing.T) {
		m := pullModel(t)
		m.s.cfg.overrides["auto_pull"] = "true"
		m.launch(0)
		m.handle(pullDoneMsg{id: m.pulls[0].id, err: context.DeadlineExceeded})
		if got := m.launches[0]; len(m.pulls) != 0 || got.state != "failed" ||
			got.detail != "Couldn't install: "+context.DeadlineExceeded.Error() {
			t.Errorf("pulls %d, launch %+v", len(m.pulls), got)
		}
	})
}

func TestStaging(t *testing.T) {
	press := func(m *model, kind string) {
		t.Helper()
		i := slices.Index(buttonKinds(*m), kind)
		if i < 0 {
			t.Fatalf("no %s button in %v", kind, buttonKinds(*m))
		}
		m.press(i)
	}
	t.Run("a staged version of the same tool is replaced", func(t *testing.T) {
		m := testModel(t, 160, 45, tuiContainers)
		m.selectName("fsl", "6.0.7")
		m.locFor, m.location = "fsl/6.0.7", onHere+" (downloaded)"
		m.staged = []string{"fsl/6.0.3", "itksnap/4.4.0"}
		press(&m, "stage")
		if want := []string{"itksnap/4.4.0", "fsl/6.0.7"}; !slices.Equal(m.staged, want) {
			t.Errorf("staged %q, want %q", m.staged, want)
		}
		press(&m, "stage") // now Remove from session
		press(&m, "clear")
		if len(m.staged) != 0 {
			t.Errorf("staged %q after Clear", m.staged)
		}
	})
	t.Run("a refresh drops names no longer offered", func(t *testing.T) {
		m := testModel(t, 160, 45, tuiContainers)
		m.staged = []string{"fsl/6.0.3", "gone/1", "hidden/1"}
		m.setContainers(tuiContainers, nil)
		if want := []string{"fsl/6.0.3"}; !slices.Equal(m.staged, want) {
			t.Errorf("staged %q, want %q", m.staged, want)
		}
	})
}
