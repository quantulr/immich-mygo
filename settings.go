package main

import (
	"log"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"immich-mygo/locales"
)

// The themes the settings choose from: the system's own, which is the
// preference left unset, or one of the two for good.
const (
	themeSystem = ""
	themeLight  = "light"
	themeDark   = "dark"
)

// applyTheme gives the window the theme the settings chose, or the system's
// own when the choice follows it.
func (a *app) applyTheme() {
	c := ui.Current()
	switch a.preferences.Theme {
	case themeLight:
		c.SetTheme(ui.LightTheme().WithPreferences(c.Preferences()))
	case themeDark:
		c.SetTheme(ui.DarkTheme().WithPreferences(c.Preferences()))
	default:
		c.SetTheme(nil)
	}
}

// refreshTheme gives the open windows the theme the settings chose.
func (a *app) refreshTheme() {
	for _, w := range []*mygo.Window{a.win, a.settings} {
		if w != nil {
			w.Update(a.applyTheme)
		}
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
		Title:     locales.SettingsTitle(),
		Width:     640,
		Height:    440,
		MinWidth:  640,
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
func (a *app) settingsView() {
	a.applyTheme()
	row := ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Stretch), style.Background(windowTint))
	row.Children(func() {
		ui.Column().Style(style.Width(sidebarWidth), style.NoShrink(true), style.Padding(0, 10, 10, 10)).DragWindow().
			Children(func() {
				a.settingsSidebar()
			})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Padding(8), style.Overflow(style.Clip)).DragWindow().Children(func() {
			ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Radius(12), style.Background(cardFace), style.BorderWidth(1), style.BorderColor(style.Palette.
				Border), style.Overflow(style.Clip)).Children(func() {
				a.settingsCardHeader()
				a.settingsBody()
			})
		})
	})
	a.windowControls(a.settings)
}

// settingsSidebar names the window and lists the settings' categories, as
// the main window's sidebar lists its sections.
func (a *app) settingsSidebar() {
	c := ui.Current()
	ui.Row().Style(style.Height(topBar), style.Dynamic(func() style.Attr {
		// Clear of the window's own controls, where the system draws them.
		lead := float32(6)
		if !ownControls {
			lead += c.TitleBar().Get().Left
		}
		return style.Padding(0, 2, 0, lead)
	}), style.Gap(10), style.Align(style.Center)).DragWindow().Children(func() {
		ui.Box().Style(style.Width(30), style.Height(30), style.Radius(8), style.Background(style.Hex("#ffffff")), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			if logo != nil {
				ui.Image(logo).Style(style.Width(26), style.Height(26))
			} else {
				ui.Text("I").Style(style.FontSize(16), style.FontWeight(style.Bold), style.TextColor(style.Palette.Accent))
			}
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
			ui.Text("Immich Mygo").Style(style.FontSize(14), style.FontWeight(600))
			ui.Text(locales.CommonSettings()).Style(style.FontSize(11), style.TextColor(style.Palette.TextMuted))
		})
	})
	ui.Column().Style(style.Gap(2), style.Margin(8, 0, 0, 0)).Children(func() {
		a.settingsNavRow(appearanceIcon, locales.SettingsAppearance())
	})
	ui.Spacer()
}

// settingsNavRow is a category of the settings, shown as the main window's
// sidebar shows the section it is on.
func (a *app) settingsNavRow(icon *ui.SVG, title string) {
	ui.Row().Style(style.Height(34), style.Padding(0, 10), style.Gap(9), style.Radius(7), style.Align(style.Center), style.Background(cardFace), style.BorderWidth(1), style.BorderColor(style.Palette.
		Border)).Label(title).Children(func() {
		ui.Icon(icon).Style(style.Width(15), style.Height(15), style.TextColor(style.Palette.Accent))
		ui.Text(title).Style(style.FontSize(13.5), style.TextColor(style.Palette.Text))
	})
}

// settingsCardHeader names the category shown, where the window controls
// sit over the main window's card.
func (a *app) settingsCardHeader() {
	ui.Row().Style(style.Height(headerH), style.NoShrink(true), style.Padding(0, 12, 0, 18), style.Gap(8), style.Align(style.Center)).DragWindow().Children(func() {
		ui.Text(locales.SettingsAppearance()).Style(style.FontSize(14), style.FontWeight(600))
	})
}

// settingsBody is what the category shown sets, in the manner of kero's
// settings: a soft panel of rows, each naming a setting with its control at
// the right, and a note beneath.
func (a *app) settingsBody() {
	ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Padding(20, 24)).Children(func() {
		ui.Column().Style(style.Gap(8)).Children(func() {
			ui.Column().Style(style.Radius(12), style.Background(settingsPanel), style.Padding(4, 16)).Children(func() {
				settingsRow(locales.SettingsTheme(), func() { a.themeSegmented() })
				settingsDivider()
				settingsRow(locales.SettingsLanguage(), func() { a.languageSegmented() })
			})
			ui.Text(locales.SettingsNote()).Style(style.FontSize(12), style.TextColor(style.Palette.
				TextMuted), style.LineHeight(1.35), style.Padding(0, 4))
		})
	})
}

// settingsPanel is the soft fill a group of settings stands on, as kero's
// groups do: a faint black in the light, a faint light in the dark.
var settingsPanel = style.LightDark(style.RGBA(0, 0, 0, 0.045), style.RGBA(255, 255, 255, 0.07))

// settingsRow is a row of a settings panel: what the setting is, and the
// control that sets it, at the right.
func settingsRow(label string, control func()) {
	ui.Row().Style(style.Padding(11, 0), style.Gap(16), style.Align(style.Center)).Children(func() {
		ui.Text(label).Style(style.FontSize(13.5), style.TextColor(style.Palette.Text), style.Grow(1), style.MinWidth(0))
		ui.Row().Style(style.NoShrink(true), style.Gap(8), style.Align(style.Center)).Children(control)
	})
}

// settingsDivider separates the rows of a settings panel, as macOS's
// settings do.
func settingsDivider() {
	ui.Box().Style(style.Height(1), style.NoShrink(true), style.Background(style.Palette.Text.Alpha(0.07)))
}

// themeSegmented is the theme choice.
func (a *app) themeSegmented() {
	labels := []string{locales.SettingsSystem(), locales.SettingsThemeLight(), locales.SettingsThemeDark()}
	settingsSegmented("settings-theme", locales.SettingsTheme(), labels, a.themeChoice(), a.setThemeChoice)
}

// languageSegmented is the language choice: the system's languages, or one
// of those the app is written in, named in itself so that whoever reads it
// finds theirs.
func (a *app) languageSegmented() {
	tags := append([]string{""}, mygo.App.Languages()...)
	labels := make([]string, len(tags))
	labels[0] = locales.SettingsSystem()
	for i, tag := range tags[1:] {
		labels[i+1] = i18n.Autonym(tag)
	}
	settingsSegmented("settings-language", locales.SettingsLanguage(), labels, a.languageChoice(), func(i int) {
		a.setLanguageChoice(tags[i])
	})
}

// settingsSegmented draws a choice as kero's appearance setting draws it: a
// soft track, the choice raised on a lighter fill, and thin separators
// between the others.
func settingsSegmented(key, label string, labels []string, choice int, choose func(int)) {
	c := ui.Current()
	selected := ui.NewSignal(choice)
	track := style.LightDark(style.RGBA(0, 0, 0, 0.06), style.RGBA(255, 255, 255, 0.07))
	thumb := style.LightDark(style.Hex("#ffffff"), style.RGBA(255, 255, 255, 0.2))
	seg := ui.SegmentedBase(selected)
	seg.Group.Key(key).Label(label).Style(style.Height(24), style.Padding(2), style.Radius(7),
		style.Background(track), style.Align(style.Center)).Children(func() {
		for n, text := range labels {
			if n > 0 {
				// A separator, where neither segment beside it is chosen.
				ui.Box().Style(style.Width(1), style.Height(12), style.NoShrink(true),
					style.Dynamic(func() style.Attr {
						i := selected.Get()
						if n != i && n-1 != i {
							return style.Background(style.Palette.Text.Alpha(0.14))
						}
						return style.Attr{}
					}))
			}
			sg := seg.Segment().Style(style.Height(style.Fill), style.Padding(0, 12), style.Radius(5),
				style.Align(style.Center), style.Justify(style.Center),
				style.Checked(style.Background(thumb)),
				style.Dynamic(func() style.Attr {
					if selected.Get() != n {
						return style.Attr{}
					}
					if c.Theme().Dark {
						return style.Shadow([]style.BoxShadow{{Y: 1, Blur: 1, Color: style.RGBA(0, 0, 0, 0.25)}})
					}
					return style.Shadow([]style.BoxShadow{
						{Y: 0.5, Blur: 1.5, Color: style.RGBA(0, 0, 0, 0.16)},
						{Spread: 0.5, Color: style.RGBA(0, 0, 0, 0.04)},
					})
				}))
			sg.Children(func() {
				ui.Text(text).Style(style.FontSize(12.5), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.TextColor(style.Palette.Text))
			})
		}
	})
	seg.Group.OnChange(func() { choose(selected.Peek()) })
}

// languageChoice is the segment the settings show chosen for the language:
// the system's, or the language chosen.
func (a *app) languageChoice() int {
	for i, tag := range mygo.App.Languages() {
		if tag == a.preferences.Language {
			return i + 1
		}
	}
	return 0
}

// setLanguageChoice saves the language of the segment chosen and shows the
// app in it at once; the empty tag follows the system's languages.
func (a *app) setLanguageChoice(tag string) {
	a.preferences.Language = tag
	if err := appPrefs.save(a.preferences); err != nil {
		log.Printf("saving the preferences: %v", err)
	}
	mygo.App.SetLocale(tag)
}

// retitleWindows gives the windows the titles of the language shown. The
// main window keeps the app's name; the settings window's title follows the
// language.
func (a *app) retitleWindows() {
	if a.settings != nil {
		a.settings.SetTitle(locales.SettingsTitle())
	}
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
	a.refreshTheme()
}
