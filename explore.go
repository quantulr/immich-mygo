package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"immich-mygo/immichapi"
	"immich-mygo/locales"
)

// memory is one memory: the day it marks, the year it remembers, how many
// assets it holds, the first of them as its cover, whether the account saved
// it, and when the server first shows it.
type memory struct {
	ID     string
	Year   int
	Count  int
	Cover  *photo
	Saved  bool
	At     time.Time
	ShowAt *time.Time
	Type   immichapi.MemoryType
	Person string
}

// memoryUpcoming tells whether the server shows a memory only later, as the
// Immich web client groups memories: those it has not shown yet come first.
func memoryUpcoming(m *memory, now time.Time) bool {
	return m.ShowAt != nil && m.ShowAt.After(now)
}

// memoryLaneTitle names a memory as the Immich web client does: how many
// years ago a memory of the day is, the date of a memory of another day, or
// whose birthday it is.
func memoryLaneTitle(m *memory, now time.Time) string {
	switch m.Type {
	case immichapi.OnThisDay:
		if m.At.Day() == now.Day() && m.At.Month() == now.Month() {
			return locales.YearsAgo(max(now.Year()-m.Year, 0))
		}
		return formatDate(m.At, "yMMMd")
	case immichapi.Birthday:
		if m.Person != "" {
			return locales.BirthdayMemoryTitle(m.Person)
		}
	}
	return locales.CommonUnknown()
}

// exploreOpen is which page of the Explore section shows: the section's
// own, or one of the two pages its sections open.
type exploreOpen int

const (
	exploreHome exploreOpen = iota
	exploreOpenPeople
	exploreOpenMemories
)

// exploreState is the Explore section's memories, and how loading them went.
type exploreState struct {
	memories []*memory
	loading  bool
	loaded   bool
	err      error
	// attempt numbers the loads, so that a memory's cover finishing after a
	// newer load started is dropped.
	attempt int
	// stale tells that the account's assets changed since the memories
	// loaded, which showing them loads again.
	stale bool
	// gen numbers the loaded memory lists, so that the memories' page
	// builds its grid anew when a load replaces them.
	gen int
	// total is how many memories the account holds, as the server counts
	// them, which the memories' page names above its grid.
	total int
	// day is the local date the memories loaded for, "2006-01-02", so that
	// the page loads again for a new day.
	day string
	// open is the page showing: the section's own, or the people's or the
	// memories' page.
	open exploreOpen
	// filtersOpen shows the memories page's filter panel under the title
	// bar's button, and upcoming is its choice: whether to show the
	// memories the server has not shown yet.
	filtersOpen *ui.Signal[bool]
	upcoming    *ui.Signal[bool]
}

func newExploreState() exploreState {
	return exploreState{
		filtersOpen: ui.NewSignal(false),
		upcoming:    ui.NewSignal(false),
	}
}

// The Explore page's spacing and sizes, in DIPs. explorePeoplePreview bounds
// the faces its own page shows in one row: it builds them all each frame, so
// it shows the first of the alphabet, in the order fetchPeople returns them,
// and the people's page shows them all.
const (
	explorePad        = 16
	exploreSectionGap = 26
	exploreHeaderGap  = 10

	memoryCardW      = 240
	memoryCoverRatio = 4.0 / 3.0
	memoryCardGap    = 12
	memoryNoteMinH   = 160
	// memoryTitleFade is how far up the shade at a card's foot reaches, and
	// memoryTitleInset how far its title sits from its edges.
	memoryTitleFade  = 76
	memoryTitleInset = 14

	explorePersonW       = 88
	explorePersonFace    = 64
	explorePersonGap     = 12
	explorePersonNoteH   = 96
	explorePeoplePreview = 24

	explorePagePersonW    = 112
	explorePagePersonH    = 116
	explorePagePersonFace = 72

	// memoryPageCols is how many tiles the memories' page shows in a row,
	// across its width, as the Immich web client shows them on a wide window.
	memoryPageCols     = 3
	explorePageMemoryH = 196

	// memoryFetchSize is how many memories the page asks for at once, as
	// the Immich web client does: the newest of them, over all dates.
	memoryFetchSize = 250
)

// memoriesFilterMotion is how the memories page's filter panel comes and
// goes: it fades in as it grows out of its button's corner, and goes the
// same way, a little quicker.
var memoriesFilterMotion = ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.CubicBezier(0.25, 1, 0.5, 1)}

// fetchMemories reads the account's memories and how many there are, as the
// Immich web client reads them: the newest memoryFetchSize, in order, over
// all dates and types, and the count of them all. The upcoming ones come
// first, as the server orders them, for the memories' page to group them.
// Unless showUpcoming says so, the memories the server shows later are left
// out, as the web client's filter leaves them out by default.
func fetchMemories(base, token string, showUpcoming bool) ([]*memory, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, 0, err
	}
	order := immichapi.MemorySearchOrderDesc
	size, page := memoryFetchSize, 1
	params := &immichapi.SearchMemoriesParams{Order: &order, Page: &page, Size: &size}
	statsParams := &immichapi.MemoriesStatisticsParams{Order: &order}
	if !showUpcoming {
		isUpcoming := false
		params.IsUpcoming = &isUpcoming
		statsParams.IsUpcoming = &isUpcoming
	}
	resp, err := client.SearchMemoriesWithResponse(ctx, params)
	if err != nil {
		return nil, 0, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(), locales.ErrNoMemories()); err != nil {
		return nil, 0, err
	}
	if resp.JSON200 == nil {
		return nil, 0, errors.New(locales.ErrServerNoMemories())
	}
	var memories []*memory
	for i := range *resp.JSON200 {
		d := &(*resp.JSON200)[i]
		if len(d.Assets) == 0 {
			// The assets of a memory can be gone, as the trash or the
			// account's access took them: it shows nothing without one.
			continue
		}
		year := d.Data.Year
		if year == 0 {
			year = d.MemoryAt.Year()
		}
		m := &memory{
			ID:     d.Id.String(),
			Year:   year,
			Count:  len(d.Assets),
			Cover:  &photo{ID: d.Assets[0].Id.String()},
			Saved:  d.IsSaved,
			At:     d.MemoryAt,
			ShowAt: d.ShowAt,
			Type:   d.Type,
		}
		if d.Data.PersonName != nil {
			m.Person = *d.Data.PersonName
		}
		memories = append(memories, m)
	}
	// The count above the grid comes from the server's statistics, which
	// cover memories beyond the fetched page; when they do not come, the
	// page counts what it holds.
	total := len(memories)
	if stats, err := client.MemoriesStatisticsWithResponse(ctx, statsParams); err == nil &&
		stats.JSON200 != nil && stats.JSON200.Total > total {
		total = stats.JSON200.Total
	}
	return memories, total, nil
}

// loadExplore loads the account's memories off the UI thread, publishing
// them through app.update. The covers already loaded stay with the memories
// that hold them.
func (a *app) loadExplore() {
	ex := &a.main.explore
	if ex.loading || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	ex.loading, ex.stale, ex.err = true, false, nil
	ex.attempt++
	attempt := ex.attempt
	a.changed()
	day := time.Now().Format("2006-01-02")
	base, token := a.login.serverURL, a.login.user.Token
	showUpcoming := a.preferences.ShowUpcomingMemories
	old := make(map[string]*photo, len(ex.memories))
	for _, m := range ex.memories {
		if m.Cover != nil {
			old[m.Cover.ID] = m.Cover
		}
	}
	go func() {
		memories, total, err := fetchMemories(base, token, showUpcoming)
		a.update(func() {
			if attempt != ex.attempt {
				return
			}
			ex.loading = false
			if err != nil {
				ex.err = err
				return
			}
			for _, m := range memories {
				if p := old[m.Cover.ID]; p != nil {
					m.Cover = p
				}
			}
			ex.memories = memories
			ex.gen++
			ex.total = total
			ex.loaded = true
			ex.day = day
			if ex.stale {
				a.loadExplore()
			}
		})
	}()
}

// loadExploreIfNeeded loads the memories unless they loaded already for
// today, and asks again after a load that failed or a change since.
func (a *app) loadExploreIfNeeded() {
	ex := &a.main.explore
	if ex.loading {
		return
	}
	if ex.loaded && !ex.stale && ex.day == time.Now().Format("2006-01-02") {
		return
	}
	a.loadExplore()
}

// retryExploreMemories asks for the memories again after a load that failed.
func (a *app) retryExploreMemories() {
	a.main.explore.err = nil
	a.loadExplore()
}

// retryExplorePeople asks for the people again after a load that failed.
func (a *app) retryExplorePeople() {
	a.main.people.err = nil
	a.loadPeople()
}

// memoriesUpcomingChanged keeps the memories page's filter choice, and asks
// for the memories again for it: with the memories the server shows later,
// or without them, as the Immich web client's filter does.
func (a *app) memoriesUpcomingChanged() {
	a.preferences.ShowUpcomingMemories = a.main.explore.upcoming.Peek()
	if err := appPrefs.save(a.preferences); err != nil {
		log.Printf("saving the preferences: %v", err)
	}
	// A load on its way read the old choice: the load after it reads the
	// new one, and this one starts at once when nothing is loading.
	a.main.explore.stale = true
	a.loadExplore()
}

// memoriesFilterControl is the title bar's filter button over the memories
// page, and the panel it opens: whether to show the memories the server has
// not shown yet, as the Immich web client offers.
func (a *app) memoriesFilterControl() {
	ex := &a.main.explore

	label := locales.SearchFilters()
	b := ui.ButtonBase().Key("explore-memories-filter").Style(s.Width(28), s.Height(26), s.Radius(6), s.Align(s.Center), s.Justify(s.Center),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
		s.Pressed(s.Background(s.Palette.SurfacePressed)),
		s.Dynamic(func() s.Attr {
			if ex.filtersOpen.Get() {
				return s.Background(s.Palette.SurfaceHover)
			}
			return s.Attr{}
		})).Label(label).Tooltip(label)
	b.Children(func() { ui.Icon(filterIcon).Style(s.Width(15), s.Height(15), s.TextColor(s.Palette.TextMuted)) })
	b.OnClick(func() {
		ex.filtersOpen.Set(!ex.filtersOpen.Peek())
		a.changed()
	})
	ui.PopoverBase(b, ex.filtersOpen, func(panel ui.Element) {
		// It comes in and goes by scale and fade, from the corner it is
		// attached by, never a blur: MyGo paints a blurred element into a
		// layer of its own, where the glass would read an empty backdrop.
		panel.Style(s.Width(280), s.Overflow(s.Clip), s.Radius(14), s.Padding(14),
			s.Origin(1, 0),
			s.Enter(s.Scale(0.96), s.Opacity(0), s.Translate(0, -4)),
			s.Exit(s.Scale(0.96), s.Opacity(0), s.Translate(0, -4)),
			ui.Animate(&ui.Transition{Animation: memoriesFilterMotion, Pose: true, Opacity: true, Colors: true, ExitDuration: 110 * time.Millisecond})).
			Material(glass.Glass{})
		panel.Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				ui.Text(label).Style(s.FontSize(13), s.FontWeight(600), s.TextColor(s.Palette.Text))
				ui.Row().Style(s.Width(s.Fill), s.Height(24), s.Gap(10), s.Align(s.Center)).Children(func() {
					ui.Text(locales.MemoriesShowUpcoming()).Style(s.FontSize(12.5), s.TextColor(s.Palette.
						Text), s.Grow(1), s.MinWidth(0))
					ui.Switch(ex.upcoming, locales.MemoriesShowUpcoming()).Key("explore-memories-show-upcoming").
						OnChange(a.memoriesUpcomingChanged)
				})
			})
		})
	}, ui.Placement{Side: ui.SideBottom, Align: s.End, Offset: 6})
}

// explorePage shows the Explore section: its own page, or the people's or
// the memories' page that its sections open.
func (a *app) explorePage() {
	ui.DynamicOn(func() exploreOpen {
		a.rev.Get()
		return a.main.explore.open
	}, func(open exploreOpen) {
		switch open {
		case exploreOpenPeople:
			a.explorePeoplePage()
		case exploreOpenMemories:
			a.exploreMemoriesPage()
		default:
			a.exploreHome()
		}
	})
}

// exploreHome shows the section's own page: one row of the account's
// memories and one of the people it knows, each with the way to its page
// for the rest. The cards and faces themselves open nothing yet.
func (a *app) exploreHome() {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.ScrollView().Key("explore-page").Style(s.Grow(1), s.MinHeight(0)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(explorePad, explorePad, explorePad+12, explorePad), s.Gap(exploreSectionGap)).Children(func() {
				a.exploreMemories()
				a.explorePeople()
			})
		})
	})
}

// exploreMemories is the page's memories section: a row of them, a card a
// lane, with the way to all of them beside its name.
func (a *app) exploreMemories() {
	ex := &a.main.explore
	ui.Column().Style(s.Width(s.Fill), s.Gap(exploreHeaderGap)).Children(func() {
		a.exploreSectionHeader(locales.ExploreOnThisDay(), "explore-all-memories",
			func() bool { return ex.err == nil && ex.loaded && len(ex.memories) > 0 },
			a.openExploreMemories)
		ui.Show(func() bool { a.rev.Get(); return ex.err != nil }, func() {
			title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.retryExploreMemories
			if errors.Is(ex.err, errSessionExpired) {
				title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
			}
			a.exploreNote(errorIcon, title, ex.err.Error(), action, fn, memoryNoteMinH, false)
		}, func() {
			ui.Show(func() bool { a.rev.Get(); return !ex.loaded }, func() {
				a.exploreNote(nil, locales.CommonLoadingEllipsis(), "", "", nil, memoryNoteMinH, true)
			}, func() {
				ui.Show(func() bool { a.rev.Get(); return len(ex.memories) == 0 }, func() {
					a.exploreNote(photosIcon, locales.ExploreMemoriesEmpty(), "",
						locales.CommonRefresh(), a.retryExploreMemories, memoryNoteMinH, false)
				}, func() {
					ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Width(s.Fill), s.Gap(memoryCardGap)).Key("explore-memory-row").
						Children(func() {
							ui.For(func() []*memory {
								a.rev.Get()
								return ex.memories
							}, func(m *memory) string { return m.ID }, a.memoryCard)
						})
				})
			})
		})
	})
}

// memoryCard shows one memory in the page's row: its cover filling a card,
// with its title over a shade at the card's foot.
func (a *app) memoryCard(m *memory) {
	cover := ui.Box().Key("explore-memory-"+m.ID).Style(s.Width(memoryCardW), s.NoShrink(true), s.AspectRatio(memoryCoverRatio), s.Radius(12), s.Overflow(s.Clip), s.Background(s.Palette.
		SurfaceHover), s.Align(s.Center), s.Justify(s.Center))
	a.memoryCover(cover, m)
}

// memoryTile shows one memory in the memories' page: its cover filling a
// cell of the page's grid.
func (a *app) memoryTile(m *memory) {
	cover := ui.Box().Key("explore-all-memory-"+m.ID).
		Style(s.Height(explorePageMemoryH), s.Radius(12), s.Overflow(s.Clip), s.Background(s.Palette.
			SurfaceHover), s.Align(s.Center), s.Justify(s.Center))
	a.memoryCover(cover, m)
}

// memoryGroupTitle names a group of the memories' page across its grid, as
// the Immich web client names the memories it has not shown yet and the rest.
func (a *app) memoryGroupTitle(key, title string) {
	ui.Text(title).Key(key).Style(s.ColumnSpan(int16(memoryPageCols)), s.FontSize(15), s.FontWeight(600), s.TextColor(s.Palette.
		Text))
}

// memoryCover fills a memory's card with its thumbnail, the heart of a
// saved memory at its top, and its title over a shade at its foot, as the
// Immich web client shows memories.
func (a *app) memoryCover(cover ui.Element, m *memory) {
	ex := &a.main.explore
	shown := cover.InView(ui.InViewOptions{})
	ui.Effect(func() {
		a.rev.Get()
		if m.Cover == nil {
			return
		}
		if m.Cover.Bm != nil {
			a.thumbs.touch(m.Cover)
			return
		}
		if shown.Get() && !m.Cover.loading && !m.Cover.failed {
			a.loadThumbnail(m.Cover, &ex.attempt)
		}
	})
	ui.Show(func() bool {
		a.rev.Get()
		return m.Cover != nil && m.Cover.Bm != nil
	}, func() {
		cover.Children(func() { ui.Image(m.Cover.Bm).Fit(ui.Cover).Style(s.Width(s.Fill), s.Height(s.Fill)) })
	}, func() {
		cover.Children(func() {
			ui.Icon(photosIcon).Style(s.Width(24), s.Height(24), s.TextColor(s.Palette.TextMuted))
		})
	})
	if m.Saved {
		cover.Children(func() {
			ui.Box().Style(s.Position(s.Absolute), s.Left(memoryTitleInset), s.Top(memoryTitleInset)).
				IgnoreInput(true).Children(func() {
				ui.Icon(favoritesOnIcon).Style(s.Width(18), s.Height(18), s.TextColor(s.RGBA(255, 255, 255, 0.95)))
			})
		})
	}
	cover.Children(func() {
		ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(0), s.Height(memoryTitleFade), ui.GradientFill(ui.LinearGradient{From: s.RGBA(0, 0, 0, 0.55), To: s.RGBA(0, 0, 0, 0), Angle: 0})).IgnoreInput(true)

	})
	title := memoryLaneTitle(m, time.Now())
	cover.Children(func() {
		ui.Box().Style(s.Position(s.Absolute), s.Left(memoryTitleInset), s.Right(memoryTitleInset), s.Bottom(memoryTitleInset-4)).IgnoreInput(true).Children(func() {
			ui.Text(title).Style(s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"), s.FontSize(15), s.FontWeight(500), s.TextColor(s.RGBA(255, 255, 255, 0.96)))
		})
	})
}

// explorePeople is the page's people section: one row of the faces the
// account knows, with the way to all of them beside its name.
func (a *app) explorePeople() {
	people := &a.main.people
	ui.Column().Style(s.Width(s.Fill), s.Gap(exploreHeaderGap)).Children(func() {
		a.exploreSectionHeader(locales.CommonPeople(), "explore-all-people",
			func() bool { return people.err == nil && people.loaded && len(people.people) > 0 },
			a.openExplorePeople)
		ui.Show(func() bool { a.rev.Get(); return people.err != nil }, func() {
			title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.retryExplorePeople
			if errors.Is(people.err, errSessionExpired) {
				title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
			}
			a.exploreNote(errorIcon, title, people.err.Error(), action, fn, explorePersonNoteH, false)
		}, func() {
			ui.Show(func() bool { a.rev.Get(); return !people.loaded }, func() {
				a.exploreNote(nil, locales.LoadingPeopleEllipsis(), "", "", nil, explorePersonNoteH, true)
			}, func() {
				ui.Show(func() bool { a.rev.Get(); return len(people.people) == 0 }, func() {
					a.exploreNote(personIcon, locales.ExplorePeopleEmpty(), "",
						locales.CommonRefresh(), a.retryExplorePeople, explorePersonNoteH, false)
				}, func() {
					ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Width(s.Fill), s.Gap(explorePersonGap)).Key("explore-people-row").
						Children(func() {
							ui.For(func() []*person {
								a.rev.Get()
								shown := people.people
								if len(shown) > explorePeoplePreview {
									shown = shown[:explorePeoplePreview]
								}
								return shown
							}, func(p *person) string { return p.ID }, a.explorePerson)
						})
				})
			})
		})
	})
}

// exploreSectionHeader names a section of the page's own, with the way to
// its page while has tells there is one.
func (a *app) exploreSectionHeader(title, key string, has func() bool, open func()) {
	ui.Row().Style(s.Width(s.Fill), s.Height(24), s.Align(s.Center)).Children(func() {
		ui.Text(title).Style(s.FontSize(15), s.FontWeight(600), s.TextColor(s.Palette.Text))
		ui.Spacer()
		ui.Show(func() bool {
			a.rev.Get()
			return has()
		}, func() {
			label := locales.CommonViewAll()
			b := ui.ButtonBase().Key(key).Style(s.Height(22), s.Padding(0, 6), s.Radius(6),
				s.Hover(s.Background(s.Palette.SurfaceHover)),
				s.Pressed(s.Background(s.Palette.SurfacePressed))).
				Label(label).Tooltip(label)
			b.Children(func() {
				ui.Text(label).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
			})
			b.OnClick(open)
		})
	})
}

// explorePerson shows one person of the preview: their face, and their name
// beneath it when they have one, in a tile of the row. The text keeps its
// line without a name, so the faces of the row stay level.
func (a *app) explorePerson(p *person) {
	ui.Column().Key("explore-person-"+p.ID).Style(s.Width(explorePersonW), s.NoShrink(true), s.Gap(6)).
		Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center)).Children(func() {
				a.explorePersonFace(p, explorePersonFace)
			})
			ui.Text(func() string {
				a.rev.Get()
				return p.Name
			}).Style(s.Width(s.Fill), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"), s.TextAlign(s.Center), s.FontSize(12), s.FontWeight(500), s.TextColor(s.Palette.
				Text))
		})
}

// explorePersonFace is a person's round face, as wide as size, loading it
// when it comes into view.
func (a *app) explorePersonFace(p *person, size float32) {
	face := ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true), s.Radius(size/2), s.Overflow(s.Clip), s.Background(s.Palette.
		SurfaceHover), s.Align(s.Center), s.Justify(s.Center))
	shown := face.InView(ui.InViewOptions{})
	ui.Effect(func() {
		a.rev.Get()
		if shown.Get() {
			a.loadPersonThumb(p, &a.main.people.attempt)
		}
	})
	ui.Show(func() bool {
		a.rev.Get()
		return p.Bm != nil
	}, func() {
		face.Children(func() { ui.Image(p.Bm).Fit(ui.Cover).Style(s.Width(s.Fill), s.Height(s.Fill)) })
	}, func() {
		face.Children(func() {
			ui.Icon(personIcon).Style(s.Width(size*0.6), s.Height(size*0.6), s.TextColor(s.Palette.TextMuted))
		})
	})
}

// openExplorePeople shows the people's page, asking for the people unless
// they loaded already.
func (a *app) openExplorePeople() {
	a.main.explore.open = exploreOpenPeople
	a.changed()
	a.loadPeopleIfNeeded()
}

// openExploreMemories shows the memories' page, asking for the memories
// unless they loaded already.
func (a *app) openExploreMemories() {
	ex := &a.main.explore
	ex.open = exploreOpenMemories
	ex.filtersOpen.Set(false)
	a.changed()
	a.loadExploreIfNeeded()
}

// closeExplorePage returns from a page the section opened to its own.
func (a *app) closeExplorePage() {
	ex := &a.main.explore
	ex.open = exploreHome
	ex.filtersOpen.Set(false)
	a.changed()
}

// explorePeoplePage shows every person the account knows, a round face and
// name each, in a grid that builds the faces in view.
func (a *app) explorePeoplePage() {
	people := &a.main.people
	ui.Show(func() bool { a.rev.Get(); return people.err != nil }, func() {
		title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.retryExplorePeople
		if errors.Is(people.err, errSessionExpired) {
			title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
		}
		a.emptyState(errorIcon, title, people.err.Error(), action, fn)
	}, func() {
		ui.Show(func() bool { a.rev.Get(); return !people.loaded }, func() {
			a.loadingState()
		}, func() {
			ui.Show(func() bool { a.rev.Get(); return len(people.people) == 0 }, func() {
				a.emptyState(personIcon, locales.ExplorePeopleEmpty(), "",
					locales.CommonRefresh(), a.retryExplorePeople)
			}, func() {
				ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(explorePad, explorePad, explorePad+12, explorePad)).Children(func() {
					ui.GridView(func() []*person {
						a.rev.Get()
						return people.people
					}, func(p *person) string { return p.ID }, func(p *person, _ ui.ListRow) {
						a.explorePersonCell(p)
					}).CellSize(explorePagePersonW, explorePagePersonH).Style(s.Grow(1), s.MinHeight(0))
				})
			})
		})
	})
}

// explorePersonCell shows one person of the people's page: their face, and
// their name beneath it when they have one, in a cell of the grid. The text
// keeps its line without a name, so the faces of the grid stay level.
func (a *app) explorePersonCell(p *person) {
	ui.Column().Key("explore-all-person-"+p.ID).Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		a.explorePersonFace(p, explorePagePersonFace)
		ui.Text(func() string {
			a.rev.Get()
			return p.Name
		}).Style(s.Width(s.Fill), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"), s.TextAlign(s.Center), s.FontSize(12), s.FontWeight(500), s.TextColor(s.Palette.
			Text))
	})
}

// exploreMemoriesPage shows every memory the account holds, a tile each, in
// a grid across the page. As the Immich web client groups them, the memories
// the server has not shown yet come first under their own name, and the rest
// under theirs; without an upcoming memory the page has no group names.
func (a *app) exploreMemoriesPage() {
	ex := &a.main.explore
	ui.Show(func() bool { a.rev.Get(); return ex.err != nil }, func() {
		title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.retryExploreMemories
		if errors.Is(ex.err, errSessionExpired) {
			title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
		}
		a.emptyState(errorIcon, title, ex.err.Error(), action, fn)
	}, func() {
		ui.Show(func() bool { a.rev.Get(); return !ex.loaded }, func() {
			a.loadingState()
		}, func() {
			ui.Show(func() bool { a.rev.Get(); return len(ex.memories) == 0 }, func() {
				a.emptyState(photosIcon, locales.ExploreMemoriesEmpty(), "",
					locales.CommonRefresh(), a.retryExploreMemories)
			}, func() {
				ui.DynamicOn(func() int {
					a.rev.Get()
					return ex.gen
				}, func(int) {
					a.exploreMemoriesGrid()
				})
			})
		})
	})
}

// exploreMemoriesGrid lays out the memories' page: its tiles across the
// page, under the names of the groups the server orders them in.
func (a *app) exploreMemoriesGrid() {
	ex := &a.main.explore
	now := time.Now()
	upcoming := 0
	for _, m := range ex.memories {
		if memoryUpcoming(m, now) {
			upcoming++
		}
	}
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.ScrollView().Key("explore-memories-page").Style(s.Grow(1), s.MinHeight(0)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(explorePad, explorePad, explorePad+12, explorePad)).Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.Columns(s.Repeat(memoryPageCols, s.Fr(1))), s.Gap(memoryCardGap)).
					Children(func() {
						if upcoming > 0 {
							a.memoryGroupTitle("explore-memories-upcoming",
								locales.MemoriesUpcoming())
						}
						for i, m := range ex.memories {
							if upcoming > 0 && i == upcoming {
								a.memoryGroupTitle("explore-memories-current",
									locales.MemoriesCurrent())
							}
							a.memoryTile(m)
						}
					})
			})
		})
	})
}

// exploreNote shows how a section of the page is loading, empty, or failed,
// in the room it takes so that the section below does not move.
func (a *app) exploreNote(icon *ui.SVG, title, detail, action string,
	fn func(), minH float32, spinner bool) {
	ui.Column().Style(s.Width(s.Fill), s.MinHeight(minH), s.Align(s.Center), s.Justify(s.Center), s.Gap(6), s.Padding(12)).Children(func() {
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			switch {
			case spinner:
				ui.Spinner().Style(s.Width(14), s.Height(14)).Label(title)
			case icon != nil:
				ui.Icon(icon).Style(s.Width(18), s.Height(18), s.TextColor(s.Palette.TextMuted))
			}
			ui.Text(title).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
		})
		if detail != "" {
			ui.Text(detail).Style(s.FontSize(11.5), s.TextColor(s.Palette.TextMuted), s.MaxWidth(420), s.TextAlign(s.Center))
		}
		if action != "" && fn != nil {
			ui.PrimaryButton(action).OnClick(fn)
		}
	})
}
