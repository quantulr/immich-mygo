package main

import (
	_ "embed"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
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
	// serverURLText, emailText and passwordText are what the flow's
	// fields edit; the values above follow them as the user types, and
	// the fields follow the values the flow sets.
	serverURLText *ui.Signal[string]
	checking      bool
	err           string
	version       string
	// attempt numbers the server checks, so that one that finishes after
	// the address changed is dropped.
	attempt int

	email        string
	emailText    *ui.Signal[string]
	password     string
	passwordText *ui.Signal[string]
	signingIn    bool
	loginErr     string
	authAttempt  int
	user         *account
	// storageErr tells what went wrong saving or reading the session in
	// the system's storage, where the flow itself went ahead.
	storageErr string
}

// serverField returns the field editing the server address, made from the
// address the flow holds.
func (l *loginState) serverField() *ui.Signal[string] {
	if l.serverURLText == nil {
		l.serverURLText = ui.NewSignal(l.serverURL)
	}
	return l.serverURLText
}

// setServerURL sets the address the flow holds, and the field editing it.
func (l *loginState) setServerURL(v string) {
	l.serverURL = v
	if l.serverURLText != nil {
		l.serverURLText.Set(v)
	}
}

// emailField returns the field editing the email, made from the email the
// flow holds.
func (l *loginState) emailField() *ui.Signal[string] {
	if l.emailText == nil {
		l.emailText = ui.NewSignal(l.email)
	}
	return l.emailText
}

// passwordField returns the field editing the password, made from the
// password the flow holds.
func (l *loginState) passwordField() *ui.Signal[string] {
	if l.passwordText == nil {
		l.passwordText = ui.NewSignal(l.password)
	}
	return l.passwordText
}

// setPassword sets the password the flow holds, and the field editing it.
func (l *loginState) setPassword(v string) {
	l.password = v
	if l.passwordText != nil {
		l.passwordText.Set(v)
	}
}

// syncFields takes what the fields hold into the flow's values, as the
// user's typing last left them.
func (l *loginState) syncFields() {
	if l.serverURLText != nil {
		l.serverURL = l.serverURLText.Peek()
	}
	if l.emailText != nil {
		l.email = l.emailText.Peek()
	}
	if l.passwordText != nil {
		l.password = l.passwordText.Peek()
	}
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

func (l *loginState) view(a *app) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(24)).DragWindow().Children(func() {
		card := ui.Column().Key("login-card").Style(style.Width(400), style.Padding(28), style.Gap(18), style.Radius(10), style.Background(style.Palette.
			Surface), style.BorderWidth(1), style.BorderColor(style.Palette.
			Border), style.Overflow(style.Clip), ui.Animate(&ui.Transition{Animation:

		// The card is centered: as a step changes its height, the
		// card's place moves with it, and the two go together.

		loginStepMotion, Position: true, Height: true})).ChildExit(style.Dynamic(func() style.Attr {
			a.rev.Get()
			dir := float32(l.dir)
			if dir == 0 {
				dir = 1
			}
			// The step leaving goes the way the flow turned.
			return style.Translate(0, -8*dir)
		}))

		card.Children(func() {
			l.header()
			ui.DynamicOn(func() loginStage {
				a.rev.Get()
				return l.stage
			}, func(stage loginStage) {
				// The step coming follows the way the flow turned: forward,
				// the card pushes up; back, it comes down.
				dir := float32(l.dir)
				if dir == 0 {
					dir = 1
				}
				ui.Column().Key("login-"+stageKey(stage)).Style(style.Gap(18),
					style.Enter(style.Translate(0, 8*dir)),
					style.Exit(style.Translate(0, -8*dir)),
					ui.Animate(&ui.Transition{Animation: loginStepMotion, Pose: true, ExitDuration: 170 * time.Millisecond})).
					Children(func() {
						switch stage {
						case stageRestoring:
							a.restoring()
						case stageCredentials:
							a.credentials()
						default:
							a.serverForm()
						}
					})
			})
		})
	})
}

// header shows the app's mark and name above every step of the flow.
func (l *loginState) header() {
	ui.Row().Style(style.Gap(12), style.Align(style.Center)).DragWindow().Children(func() {
		ui.Box().Style(style.Width(44), style.Height(44), style.Radius(12), style.Background(style.Hex("#ffffff")), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			if logo != nil {
				ui.Image(logo).Style(style.Width(36), style.Height(36))
			} else {
				ui.Text("I").Style(style.FontSize(22), style.FontWeight(style.Bold), style.TextColor(style.Palette.Accent))
			}
		})
		ui.Column().Style(style.Gap(2)).Children(func() {
			ui.Text("Immich Mygo").Style(style.FontSize(22), style.FontWeight(style.Bold))
			ui.Text(locales.LoginTagline()).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
		})
	})
}

// serverForm is the first step: the address of the server.
func (a *app) serverForm() {
	l := &a.login

	ui.Field(locales.LoginServerAddress(), func() {
		ui.TextInput(l.serverField()).
			Placeholder("https://photos.example.com").
			OnSubmit(a.connect).AutoFocus().
			OnChange(a.serverURLChanged)

	}).Description(locales.LoginServerHint()).
		Error(func() string {
			a.rev.Get()
			return l.err
		})
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.PrimaryButton(locales.LoginConnect()).Disabled(func() bool {
			a.rev.Get()
			return l.checking
		}).OnClick(a.connect)
		ui.Show(func() bool {
			a.rev.Get()
			return l.checking
		}, func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Spinner().Label(locales.LoginCheckingServer())
				ui.Text(locales.LoginCheckingServerEllipsis()).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
			})
		}, func() {
			ui.Show(func() bool {
				a.rev.Get()
				return l.version != ""
			}, func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(style.Palette.Success))
					ui.Text(func() string {
						a.rev.Get()
						return locales.LoginConnected(l.version)
					}).Style(style.FontSize(12), style.TextColor(style.Palette.Success))
				})
			})
		})
	})
}

// restoring is the step while the app checks the token of the last run.
func (a *app) restoring() {
	l := &a.login

	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Text(locales.LoginRestoring()).Style(style.FontSize(18), style.FontWeight(style.Bold))
		ui.Text(func() string {
			a.rev.Get()
			return l.serverURL
		}).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
	})
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Spinner().Label(locales.LoginRestoring())
		ui.Text(locales.LoginVerifying()).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
	})
	ui.Button(locales.CommonCancel()).OnClick(a.cancelRestore)
}

// credentials is the second step: the account on the checked server.
func (a *app) credentials() {
	l := &a.login

	ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
			ui.Text(locales.LoginAccount()).Style(style.FontSize(18), style.FontWeight(style.Bold))
			ui.Text(func() string {
				a.rev.Get()
				server := l.serverURL
				if l.version != "" {
					server += " · Immich " + l.version
				}
				return server
			}).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
		})
		ui.Button(locales.LoginChangeServer()).Disabled(func() bool {
			a.rev.Get()
			return l.signingIn
		}).OnClick(a.backToServer)
	})
	ui.Column().Style(style.Gap(14)).Children(func() {
		ui.Field(locales.LoginEmail(), func() {
			ui.TextInput(l.emailField()).
				Placeholder("you@example.com").
				OnSubmit(a.signIn).AutoFocus().
				OnChange(a.credentialsChanged).
				Disabled(func() bool {
					a.rev.Get()
					return l.signingIn
				})

		})
		ui.Field(locales.LoginPassword(), func() {
			ui.TextInput(l.passwordField()).
				Password(true).
				OnSubmit(a.signIn).
				OnChange(a.credentialsChanged).
				Disabled(func() bool {
					a.rev.Get()
					return l.signingIn
				})

		})
	})
	ui.Show(func() bool {
		a.rev.Get()
		return l.loginErr != ""
	}, func() {
		ui.Text(func() string {
			a.rev.Get()
			return l.loginErr
		}).Style(style.FontSize(12), style.TextColor(style.Palette.Danger))
	})
	ui.Show(func() bool {
		a.rev.Get()
		return l.storageErr != ""
	}, func() {
		ui.Text(func() string {
			a.rev.Get()
			return l.storageErr
		}).Style(style.FontSize(12), style.TextColor(style.Palette.Warning))
	})
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.PrimaryButton(locales.LoginSignIn()).Disabled(func() bool {
			a.rev.Get()
			return l.signingIn
		}).OnClick(a.signIn)
		ui.Show(func() bool {
			a.rev.Get()
			return l.signingIn
		}, func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Spinner().Label(locales.LoginSigningIn())
				ui.Text(locales.LoginSigningInEllipsis()).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
			})
		})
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
	a.changed()
}

// serverURLChanged forgets what the check of the previous address found,
// and drops its result if it is still running.
func (a *app) serverURLChanged() {
	l := &a.login
	l.syncFields()
	l.attempt++
	l.checking = false
	l.err = ""
	l.version = ""
	a.changed()
}

// credentialsChanged clears the error of the last attempt once the user
// changes what they sign in with.
func (a *app) credentialsChanged() {
	l := &a.login
	l.syncFields()
	l.loginErr = ""
	a.changed()
}

// connect checks the server the user typed: its Immich ping, and the
// version it runs. Slow work runs off the UI thread and publishes through
// app.update.
func (a *app) connect() {
	l := &a.login
	if l.checking {
		return
	}
	l.syncFields()
	base, err := normalizeServerURL(l.serverURL)
	if err != nil {
		l.err = err.Error()
		l.version = ""
		a.changed()
		return
	}
	// Show the address in its canonical form while checking it.
	l.setServerURL(base)
	l.checking = true
	l.err = ""
	l.version = ""
	l.attempt++
	attempt := l.attempt
	a.changed()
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
			l.setPassword("")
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
	l.syncFields()
	email := strings.TrimSpace(l.email)
	if email == "" {
		l.loginErr = locales.LoginEmailRequired()
		a.changed()
		return
	}
	if l.password == "" {
		l.loginErr = locales.LoginPasswordRequired()
		a.changed()
		return
	}
	l.loginErr = ""
	l.signingIn = true
	l.authAttempt++
	authAttempt := l.authAttempt
	a.changed()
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
			l.setPassword("")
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
	l.setPassword("")
	l.dir = -1
	l.stage = stageServer
	a.changed()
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
	l.setPassword("")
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
	a.changed()
}
