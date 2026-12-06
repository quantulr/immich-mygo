package main

import (
	_ "embed"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"immich-mygo/locales"
)

//go:embed resources/icon.png
var iconPNG []byte

// logo is the app's icon, decoded once. It is nil if the icon cannot be
// decoded, and the card shows a letter instead.
var logo = func() *ui.Bitmap {
	b, err := ui.DecodeBitmap(iconPNG)
	if err != nil {
		return nil
	}
	return b
}()

// loginStage is the step of the login flow the card shows.
type loginStage uint8

const (
	stageServer loginStage = iota
	stageRestoring
	stageCredentials
	stageSignedIn
)

// loginState is the login flow: the server address the user types, what
// checking it found, and the credentials they sign in with.
type loginState struct {
	stage loginStage
	// dir is the way the flow last went: 1 forward, -1 back to a step
	// already seen. The steps coming and going follow it.
	dir int

	serverURL string
	checking  bool
	err       string
	version   string
	// attempt numbers the server checks, so that one that finishes after
	// the address changed is dropped.
	attempt int

	email       string
	password    string
	signingIn   bool
	loginErr    string
	authAttempt int
	user        *account
	// storageErr tells what went wrong saving or reading the session in
	// the system's storage, where the flow itself went ahead.
	storageErr string
}

// loginStepMotion is how one step of the login flow comes as another goes:
// a quick slide with a little spring, as a page pushed onto a stack.
var loginStepMotion = ui.Animation{Spring: ui.SpringOptions{Duration: 300 * time.Millisecond, Bounce: 0.08}}

// stageKey tells the steps of the flow apart as they come and go.
func stageKey(s loginStage) string {
	switch s {
	case stageRestoring:
		return "restoring"
	case stageCredentials:
		return "credentials"
	case stageSignedIn:
		return "signed-in"
	default:
		return "server"
	}
}

func (l *loginState) view(c *ui.Context, a *app) {
	t := c.Theme()
	dir := float32(l.dir)
	if dir == 0 {
		dir = 1
	}
	// The step leaving goes the way the flow turned, and the one coming
	// follows it: forward, the card pushes up; back, it comes down.
	step := ui.ElementTransition{
		Animation:    &loginStepMotion,
		Enter:        &ui.Motion{Y: 8 * dir},
		Exit:         &ui.Motion{Y: -8 * dir},
		ExitDuration: 170 * time.Millisecond,
	}
	ui.Column(c).Fill().Center().Padding(24).DragWindow().Children(func() {
		card := ui.Column(c.Key("login-card")).Width(400).Padding(28).Gap(18).Radius(10).
			Background(t.Surface).Border(1, t.Border).Clip().
			// The card is centered: as a step changes its height, the
			// card's place moves with it, and the two go together.
			ChildExit(ui.Motion{Y: -8 * dir}).
			Transition(ui.ElementTransition{
				Animation: &loginStepMotion,
				Position:  true,
				Height:    true,
			})
		card.Children(func() {
			l.header(c)
			stage := ui.Column(c.Key("login-" + stageKey(l.stage))).Gap(18).Transition(step)
			stage.Children(func() {
				switch l.stage {
				case stageRestoring:
					a.restoring(c)
				case stageCredentials:
					a.credentials(c)
				default:
					a.serverForm(c)
				}
			})
		})
	})
}

// header shows the app's mark and name above every step of the flow.
func (l *loginState) header(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Gap(12).AlignItems(ui.Center).DragWindow().Children(func() {
		ui.Box(c).Size(44, 44).Radius(12).Background(ui.Hex("#ffffff")).Center().Children(func() {
			if logo != nil {
				ui.Image(c, logo).Size(36, 36)
			} else {
				ui.Text(c, "I").FontSize(22).Bold().TextColor(t.Accent)
			}
		})
		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, "Immich Mygo").FontSize(22).Bold()
			ui.Text(c, locales.LoginTagline()).FontSize(12).TextColor(t.TextMuted)
		})
	})
}

// serverForm is the first step: the address of the server.
func (a *app) serverForm(c *ui.Context) {
	l := &a.login
	t := c.Theme()
	ui.Field(c, locales.LoginServerAddress(), func() {
		ui.TextInput(c, &l.serverURL).
			Placeholder("https://photos.example.com").
			AutoFocus().
			OnChange(a.serverURLChanged).
			OnSubmit(a.connect)
	}).Description(locales.LoginServerHint()).
		Error(l.err)
	ui.Column(c).Gap(10).Children(func() {
		ui.PrimaryButton(c, locales.LoginConnect()).Disabled(l.checking).OnClick(a.connect)
		if l.checking {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(c).Label(locales.LoginCheckingServer())
				ui.Text(c, locales.LoginCheckingServerEllipsis()).FontSize(12).TextColor(t.TextMuted)
			})
		} else if l.version != "" {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Size(8, 8).Radius(4).Background(t.Success)
				ui.Text(c, locales.LoginConnected(l.version)).FontSize(12).TextColor(t.Success)
			})
		}
	})
}

// restoring is the step while the app checks the token of the last run.
func (a *app) restoring(c *ui.Context) {
	l := &a.login
	t := c.Theme()
	ui.Column(c).Gap(6).Children(func() {
		ui.Text(c, locales.LoginRestoring()).FontSize(18).Bold()
		ui.Text(c, l.serverURL).FontSize(12).TextColor(t.TextMuted).SingleLine()
	})
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Spinner(c).Label(locales.LoginRestoring())
		ui.Text(c, locales.LoginVerifying()).FontSize(12).TextColor(t.TextMuted)
	})
	ui.Button(c, locales.CommonCancel()).OnClick(a.cancelRestore)
}

// credentials is the second step: the account on the checked server.
func (a *app) credentials(c *ui.Context) {
	l := &a.login
	t := c.Theme()
	ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).Gap(2).Children(func() {
			ui.Text(c, locales.LoginAccount()).FontSize(18).Bold()
			server := l.serverURL
			if l.version != "" {
				server += " · Immich " + l.version
			}
			ui.Text(c, server).FontSize(12).TextColor(t.TextMuted).SingleLine()
		})
		ui.Button(c, locales.LoginChangeServer()).Disabled(l.signingIn).OnClick(a.backToServer)
	})
	ui.Column(c).Gap(14).Children(func() {
		ui.Field(c, locales.LoginEmail(), func() {
			ui.TextInput(c, &l.email).
				Placeholder("you@example.com").
				AutoFocus().
				Disabled(l.signingIn).
				OnChange(a.credentialsChanged).
				OnSubmit(a.signIn)
		})
		ui.Field(c, locales.LoginPassword(), func() {
			ui.TextInput(c, &l.password).
				Password().
				Disabled(l.signingIn).
				OnChange(a.credentialsChanged).
				OnSubmit(a.signIn)
		})
	})
	if l.loginErr != "" {
		ui.Text(c, l.loginErr).FontSize(12).TextColor(t.Danger)
	}
	if l.storageErr != "" {
		ui.Text(c, l.storageErr).FontSize(12).TextColor(t.Warning)
	}
	ui.Column(c).Gap(10).Children(func() {
		ui.PrimaryButton(c, locales.LoginSignIn()).Disabled(l.signingIn).OnClick(a.signIn)
		if l.signingIn {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(c).Label(locales.LoginSigningIn())
				ui.Text(c, locales.LoginSigningInEllipsis()).FontSize(12).TextColor(t.TextMuted)
			})
		}
	})
}

// prepareSession loads what the login flow needs from the last run,
// before the window shows. It reads the file only: the token, which may
// make the system ask the user something, comes from the credential
// store off the UI thread in restoreSession.
func (a *app) prepareSession() {
	if p, err := appPrefs.load(); err != nil {
		log.Printf("loading the preferences: %v", err)
	} else {
		a.preferences = p
	}
	meta, err := sessions.loadMeta()
	if err != nil {
		log.Printf("loading the saved session: %v", err)
		return
	}
	if meta.ServerURL == "" {
		return
	}
	l := &a.login
	l.serverURL = meta.ServerURL
	l.version = meta.Version
	l.email = meta.UserEmail
	l.stage = stageRestoring
}

// restoreSession signs in with the token of the last run, once the window
// exists. The token is verified with the server, which also tells whether
// the account changed.
func (a *app) restoreSession() {
	l := &a.login
	token, err := sessions.token()
	if err != nil {
		log.Printf("reading the saved token: %v", err)
		a.update(func() {
			if l.stage != stageRestoring {
				return
			}
			l.dir = 1
			l.stage = stageCredentials
			l.storageErr = locales.LoginStorageReadFailed(err.Error())
		})
		return
	}
	if token == "" {
		a.update(func() {
			if l.stage != stageRestoring {
				return
			}
			l.dir = 1
			l.stage = stageCredentials
		})
		return
	}

	base := l.serverURL
	user, err := fetchAccount(base, token)
	a.update(func() {
		if l.stage != stageRestoring {
			// Cancelled, or signed in by another step.
			return
		}
		l.user = nil
		switch {
		case err == nil:
			l.user = user
			l.loginErr = ""
			l.storageErr = ""
			l.stage = stageSignedIn
			a.enterMain()
		case errors.Is(err, errSessionExpired):
			if err := sessions.clearToken(); err != nil {
				log.Printf("clearing the expired token: %v", err)
			}
			l.dir = 1
			l.stage = stageCredentials
			l.loginErr = locales.ErrSessionExpired()
		default:
			// The token may be good, the server reachable later: keep it.
			l.dir = 1
			l.stage = stageCredentials
			l.loginErr = locales.LoginRestoreFailed(err.Error())
		}
	})
}

// cancelRestore stops waiting for the token check and asks for the
// password instead.
func (a *app) cancelRestore() {
	l := &a.login
	l.dir = 1
	l.stage = stageCredentials
	l.loginErr = ""
}

// serverURLChanged forgets what the check of the previous address found,
// and drops its result if it is still running.
func (a *app) serverURLChanged() {
	l := &a.login
	l.attempt++
	l.checking = false
	l.err = ""
	l.version = ""
}

// credentialsChanged clears the error of the last attempt once the user
// changes what they sign in with.
func (a *app) credentialsChanged() {
	a.login.loginErr = ""
}

// connect checks the server the user typed: its Immich ping, and the
// version it runs. Slow work runs off the UI thread and publishes through
// app.update.
func (a *app) connect() {
	l := &a.login
	if l.checking {
		return
	}
	base, err := normalizeServerURL(l.serverURL)
	if err != nil {
		l.err = err.Error()
		l.version = ""
		return
	}
	// Show the address in its canonical form while checking it.
	l.serverURL = base
	l.checking = true
	l.err = ""
	l.version = ""
	l.attempt++
	attempt := l.attempt
	go func() {
		info, err := pingImmich(base)
		a.update(func() {
			if attempt != l.attempt {
				// The address changed while the check ran.
				return
			}
			l.checking = false
			if err != nil {
				l.err = err.Error()
				return
			}
			l.version = info.version
			l.loginErr = ""
			l.password = ""
			l.dir = 1
			l.stage = stageCredentials
		})
	}()
}

// signIn signs in on the checked server with the email and password the
// user typed, then keeps the session for the next run. Slow work runs off
// the UI thread and publishes through app.update.
func (a *app) signIn() {
	l := &a.login
	if l.signingIn {
		return
	}
	email := strings.TrimSpace(l.email)
	if email == "" {
		l.loginErr = locales.LoginEmailRequired()
		return
	}
	if l.password == "" {
		l.loginErr = locales.LoginPasswordRequired()
		return
	}
	l.loginErr = ""
	l.signingIn = true
	l.authAttempt++
	authAttempt := l.authAttempt
	base, version, password := l.serverURL, l.version, l.password
	go func() {
		user, err := loginImmich(base, email, password)
		if err != nil {
			a.update(func() {
				if authAttempt != l.authAttempt {
					return
				}
				l.signingIn = false
				l.loginErr = err.Error()
			})
			return
		}
		meta := storedSession{
			ServerURL: base,
			Version:   version,
			UserID:    user.ID,
			UserName:  user.Name,
			UserEmail: user.Email,
			IsAdmin:   user.Admin,
		}
		storageErr := ""
		if err := sessions.save(meta, user.Token); err != nil {
			storageErr = locales.LoginSaveFailed(err.Error())
		}
		a.update(func() {
			if authAttempt != l.authAttempt {
				return
			}
			l.signingIn = false
			l.user = user
			l.password = ""
			l.loginErr = ""
			l.storageErr = storageErr
			l.stage = stageSignedIn
			a.enterMain()
		})
	}()
}

// backToServer returns to the server step, ending the attempt to sign in.
func (a *app) backToServer() {
	l := &a.login
	l.authAttempt++
	l.signingIn = false
	l.loginErr = ""
	l.password = ""
	l.dir = -1
	l.stage = stageServer
}

// signOut signs out of the server and returns to the login step. The
// server invalidates the token in the background; the saved session
// loses its token now, keeping only what the next run prefills.
func (a *app) signOut() {
	a.stopFollowingServer()
	l := &a.login
	l.authAttempt++
	l.signingIn = false
	l.loginErr = ""
	l.password = ""
	if l.user != nil && l.user.Token != "" {
		base, token := l.serverURL, l.user.Token
		go logoutImmich(base, token)
	}
	if err := sessions.clearToken(); err != nil {
		log.Printf("clearing the saved token: %v", err)
		l.storageErr = locales.LoginClearFailed(err.Error())
	} else {
		l.storageErr = ""
	}
	a.stopGIF()
	a.main = mainState{}
	a.thumbs.clear()
	a.closeVideoServer()
	if a.win != nil {
		a.win.SetMinimumSize(460, 480)
		a.win.SetSize(480, 520)
	}
	l.user = nil
	l.dir = -1
	l.stage = stageCredentials
}
