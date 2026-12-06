package main

import (
	"log"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// The themes the settings choose from: the system's own, which is the
// preference left unset, or one of the two for good.
const (
	themeSystem = ""
	themeLight  = "light"
	themeDark   = "dark"
)

// applyTheme gives the window the theme the settings chose, or the system's
// own when the choice follows it: a theme set for a build lasts that build
// only, so each build applies the choice again.
func (a *app) applyTheme(c *ui.Context) {
	switch a.preferences.Theme {
	case themeLight:
		c.SetTheme(ui.LightTheme().WithPreferences(c.Preferences()))
	case themeDark:
		c.SetTheme(ui.DarkTheme().WithPreferences(c.Preferences()))
	}
}

// openSettings shows the settings window over the main window, or brings it
// back in front when it is open. The window is laid out as the main one: a
// sidebar naming the settings and the category shown, and the category's
// card beside it.
func (a *app) openSettings() {
	if a.settings != nil {
		a.settings.Show()
		a.settings.Focus()
		return
	}
	win := mygo.NewWindow(framed(mygo.WindowOptions{
		Title:     "设置",
		Width:     640,
		Height:    440,
		MinWidth:  560,
		MinHeight: 360,
		Parent:    a.win,
		Content:   ui.View(a.settingsView),
	}))
	win.OnClosed(func() { a.settings = nil })
	a.settings = win
}

// settingsView is the settings window, in the main window's layout: the
// sidebar on the left, and the category's card beside it. Its theme is the
// one chosen, as the main window's is.
func (a *app) settingsView(c *ui.Context) {
	a.applyTheme(c)
	t := c.Theme()
	row := ui.Row(c).Fill().AlignItems(ui.Stretch).Background(windowTint(t))
	row.Children(func() {
		ui.Column(c).Width(sidebarWidth).Shrink(0).DragWindow().
			Padding(0, 10, 10, 10).Children(func() {
			a.settingsSidebar(c)
		})
		ui.Column(c).Grow(1).MinWidth(0).Padding(8).DragWindow().Clip().Children(func() {
			ui.Column(c).Grow(1).MinHeight(0).Radius(12).Background(cardFace(t)).
				Border(1, t.Border).Clip().Children(func() {
				a.settingsCardHeader(c)
				a.settingsBody(c)
			})
		})
	})
	a.windowControls(c, a.settings)
}

// settingsSidebar names the window and lists the settings' categories, as
// the main window's sidebar lists its sections.
func (a *app) settingsSidebar(c *ui.Context) {
	t := c.Theme()
	bar := c.TitleBar()
	lead := float32(6)
	if !ownControls {
		lead += bar.Left
	}
	ui.Row(c).Height(topBar).Padding(0, 2, 0, lead).Gap(10).AlignItems(ui.Center).DragWindow().Children(func() {
		ui.Box(c).Size(30, 30).Radius(8).Background(ui.Hex("#ffffff")).Center().Children(func() {
			if logo != nil {
				ui.Image(c, logo).Size(26, 26)
			} else {
				ui.Text(c, "I").FontSize(16).Bold().TextColor(t.Accent)
			}
		})
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, "Immich Mygo").FontSize(14).FontWeight(600)
			ui.Text(c, "设置").FontSize(11).TextColor(t.TextMuted)
		})
	})
	ui.Column(c).Gap(2).Margin(8, 0, 0, 0).Children(func() {
		a.settingsNavRow(c, appearanceIcon, "外观")
	})
	ui.Spacer(c)
}

// settingsNavRow is a category of the settings, shown as the main window's
// sidebar shows the section it is on.
func (a *app) settingsNavRow(c *ui.Context, icon *ui.SVG, title string) {
	t := c.Theme()
	ui.Row(c).Height(34).Padding(0, 10).Gap(9).Radius(7).AlignItems(ui.Center).
		Label(title).Background(cardFace(t)).Border(1, t.Border).Children(func() {
		ui.Icon(c, icon).Size(15, 15).TextColor(t.Accent)
		ui.Text(c, title).FontSize(13.5).TextColor(t.Text)
	})
}

// settingsCardHeader names the category shown, where the window controls
// sit over the main window's card.
func (a *app) settingsCardHeader(c *ui.Context) {
	ui.Row(c).Height(headerH).Shrink(0).Padding(0, 12, 0, 18).Gap(8).
		AlignItems(ui.Center).DragWindow().Children(func() {
		ui.Text(c, "外观").FontSize(14).FontWeight(600)
	})
}

// settingsBody is what the category shown sets, in the manner of kero's
// settings: a soft panel of rows, each naming a setting with its control at
// the right, and a note beneath.
func (a *app) settingsBody(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Grow(1).MinHeight(0).Padding(20, 24).Children(func() {
		ui.Column(c).Gap(8).Children(func() {
			ui.Column(c).Radius(12).Background(settingsPanel(t)).Padding(4, 16).Children(func() {
				settingsRow(c, "主题", func() { a.themeSegmented(c) })
			})
			ui.Text(c, "主题立即应用，并在下次启动时保留。").FontSize(12).
				TextColor(t.TextMuted).LineHeight(1.35).Padding(0, 4)
		})
	})
}

// settingsPanel is the soft fill a group of settings stands on, as kero's
// groups do: a faint black in the light, a faint light in the dark.
func settingsPanel(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(255, 255, 255, 0.07)
	}
	return ui.RGBA(0, 0, 0, 0.045)
}

// settingsRow is a row of a settings panel: what the setting is, and the
// control that sets it, at the right.
func settingsRow(c *ui.Context, label string, control func()) {
	t := c.Theme()
	ui.Row(c).Padding(11, 0).Gap(16).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(13.5).TextColor(t.Text).Grow(1).MinWidth(0)
		ui.Row(c).Shrink(0).Gap(8).AlignItems(ui.Center).Children(control)
	})
}

// themeSegmented is the theme choice, segmented as kero's appearance
// setting draws it: a soft track, the choice raised on a lighter fill, and
// thin separators between the others.
func (a *app) themeSegmented(c *ui.Context) {
	t := c.Theme()
	labels := []string{"跟随系统", "浅色", "深色"}
	i := a.themeChoice()
	track, thumb := ui.RGBA(0, 0, 0, 0.06), ui.Hex("#ffffff")
	if t.Dark {
		track, thumb = ui.RGBA(255, 255, 255, 0.07), ui.RGBA(255, 255, 255, 0.2)
	}
	seg := ui.SegmentedBase(c.Key("settings-theme"), &i, len(labels))
	seg.Track.Label("主题").Height(24).Padding(2).Radius(7).Background(track).AlignItems(ui.Center).Children(func() {
		for n, label := range labels {
			if n > 0 {
				// A separator, where neither segment beside it is chosen.
				sep := ui.Box(c).Width(1).Height(12).Shrink(0)
				if n != i && n-1 != i {
					sep.Background(t.Text.Alpha(0.14))
				}
			}
			s := seg.Segment(n).FillHeight().Padding(0, 12).Radius(5).Center()
			if n == i {
				s.Background(thumb)
				if t.Dark {
					s.Shadow(0, 1, 1, 0, ui.RGBA(0, 0, 0, 0.25))
				} else {
					s.Shadow(0, 0.5, 1.5, 0, ui.RGBA(0, 0, 0, 0.16)).
						Shadow(0, 0, 0, 0.5, ui.RGBA(0, 0, 0, 0.04))
				}
			}
			s.Children(func() {
				ui.Text(c, label).FontSize(12.5).SingleLine().Ellipsis("…").MinWidth(0).TextColor(t.Text)
			})
		}
	})
	// The choice lands after the control builds: take it then.
	seg.Track.OnChange(func() { a.setThemeChoice(i) })
}

// themeChoice is the segment the settings show chosen for the theme.
func (a *app) themeChoice() int {
	switch a.preferences.Theme {
	case themeLight:
		return 1
	case themeDark:
		return 2
	default:
		return 0
	}
}

// setThemeChoice saves the theme of the segment chosen, and redraws the main
// window in it.
func (a *app) setThemeChoice(choice int) {
	switch choice {
	case 1:
		a.preferences.Theme = themeLight
	case 2:
		a.preferences.Theme = themeDark
	default:
		a.preferences.Theme = themeSystem
	}
	if err := appPrefs.save(a.preferences); err != nil {
		log.Printf("saving the preferences: %v", err)
	}
	if a.win != nil {
		a.win.Update(func() {})
	}
}
