package main

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"time"

	"github.com/egoist/mygo/ui"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"immich-mygo/immichapi"
	"immich-mygo/locales"
)

// memory is one On This Day memory: the year it remembers, how many assets
// it holds, and the first of them as its cover.
type memory struct {
	ID    string
	Year  int
	Count int
	Cover *photo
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
	// day is the local date the memories loaded for, "2006-01-02", so that
	// the page loads again for a new day.
	day string
	// open is the page showing: the section's own, or the people's or the
	// memories' page.
	open exploreOpen
	// peopleGrid scrolls the people's page, keeping its place as it shows.
	peopleGrid ui.GridState
}

// The Explore page's spacing and sizes, in DIPs. explorePeoplePreview bounds
// the faces its own page shows in one row: it builds them all each frame, so
// it shows the first of the alphabet, in the order fetchPeople returns them,
// and the people's page shows them all.
const (
	explorePad        = 16
	exploreSectionGap = 26
	exploreHeaderGap  = 10

	memoryCardW      = 184
	memoryCoverRatio = 4.0 / 3.0
	memoryCardGap    = 12
	memoryNoteMinH   = 160

	explorePersonW       = 88
	explorePersonFace    = 64
	explorePersonGap     = 12
	explorePersonNoteH   = 96
	explorePeoplePreview = 24

	explorePagePersonW    = 112
	explorePagePersonH    = 116
	explorePagePersonFace = 72

	memoryPageSize = 100
	memoryMaxPages = 10
)

// fetchOnThisDayMemories reads the On This Day memories of day off the
// server: one for each year that has photos of the day.
func fetchOnThisDayMemories(base, token string, day time.Time) ([]*memory, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, err
	}
	forDate := openapi_types.Date{Time: day}
	typ := immichapi.OnThisDay
	order := immichapi.MemorySearchOrderDesc
	size, page := memoryPageSize, 1
	var memories []*memory
	for {
		params := &immichapi.SearchMemoriesParams{
			For: &forDate, Type: &typ, Order: &order, Page: &page, Size: &size,
		}
		resp, err := client.SearchMemoriesWithResponse(ctx, params)
		if err != nil {
			return nil, requestError(err)
		}
		if err := statusErr(resp.StatusCode(), resp.Status(), locales.ErrNoMemories()); err != nil {
			return nil, err
		}
		if resp.JSON200 == nil {
			return nil, errors.New(locales.ErrServerNoMemories())
		}
		batch := *resp.JSON200
		for i := range batch {
			d := &batch[i]
			if len(d.Assets) == 0 {
				// The assets of a memory can be gone, as the trash or the
				// account's access took them: it shows nothing without one.
				continue
			}
			year := d.Data.Year
			if year == 0 {
				year = d.MemoryAt.Year()
			}
			memories = append(memories, &memory{
				ID:    d.Id.String(),
				Year:  year,
				Count: len(d.Assets),
				Cover: &photo{ID: d.Assets[0].Id.String()},
			})
		}
		if len(batch) < size || page >= memoryMaxPages {
			break
		}
		page++
	}
	sort.SliceStable(memories, func(i, j int) bool {
		return memories[i].Year > memories[j].Year
	})
	return memories, nil
}

// loadExplore loads the memories of the day off the UI thread, publishing
// them through app.update. The covers already loaded stay with the memories
// that hold them.
func (a *app) loadExplore() {
	ex := &a.main.explore
	if ex.loading || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	now := time.Now()
	ex.loading, ex.stale, ex.err = true, false, nil
	ex.attempt++
	attempt := ex.attempt
	day := now.Format("2006-01-02")
	base, token := a.login.serverURL, a.login.user.Token
	old := make(map[string]*photo, len(ex.memories))
	for _, m := range ex.memories {
		if m.Cover != nil {
			old[m.Cover.ID] = m.Cover
		}
	}
	go func() {
		memories, err := fetchOnThisDayMemories(base, token, now)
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

// explorePage shows the Explore section: its own page, or the people's or
// the memories' page that its sections open.
func (a *app) explorePage(c *ui.Context) {
	switch a.main.explore.open {
	case exploreOpenPeople:
		a.explorePeoplePage(c)
	case exploreOpenMemories:
		a.exploreMemoriesPage(c)
	default:
		a.exploreHome(c)
	}
}

// exploreHome shows the section's own page: one row of the day's memories
// and one of the people the account knows, each with the way to its page
// for the rest. The cards and faces themselves open nothing yet.
func (a *app) exploreHome(c *ui.Context) {
	ui.Column(c).Fill().Children(func() {
		ui.Scroll(c.Key("explore-page")).Grow(1).MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().
				Padding(explorePad, explorePad, explorePad+12, explorePad).
				Gap(exploreSectionGap).Children(func() {
				a.exploreMemories(c)
				a.explorePeople(c)
			})
		})
	})
}

// exploreMemories is the page's On This Day section: a row of the day's
// memories, a card a year, with the way to all of them beside its name.
func (a *app) exploreMemories(c *ui.Context) {
	ex := &a.main.explore
	ui.Column(c).FillWidth().Gap(exploreHeaderGap).Children(func() {
		var viewAll func()
		if ex.err == nil && ex.loaded && len(ex.memories) > 0 {
			viewAll = a.openExploreMemories
		}
		a.exploreSectionHeader(c, locales.ExploreOnThisDay(), "explore-all-memories", viewAll)
		switch {
		case ex.err != nil:
			title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.retryExploreMemories
			if errors.Is(ex.err, errSessionExpired) {
				title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
			}
			a.exploreNote(c, errorIcon, title, ex.err.Error(), action, fn, memoryNoteMinH, false)
		case !ex.loaded:
			a.exploreNote(c, nil, locales.CommonLoadingEllipsis(), "", "", nil, memoryNoteMinH, true)
		case len(ex.memories) == 0:
			a.exploreNote(c, photosIcon, locales.ExploreMemoriesEmpty(), "",
				locales.CommonRefresh(), a.retryExploreMemories, memoryNoteMinH, false)
		default:
			ui.ScrollHorizontal(c.Key("explore-memory-row")).FillWidth().
				Gap(memoryCardGap).Children(func() {
				for _, m := range ex.memories {
					a.memoryCard(c, m)
				}
			})
		}
	})
}

// memoryCard shows one year's memory: its cover, the year, and how many
// photos it holds.
func (a *app) memoryCard(c *ui.Context, m *memory) {
	t := c.Theme()
	ex := &a.main.explore
	ui.Column(c.Key("explore-memory-" + m.ID)).Width(memoryCardW).Shrink(0).Gap(6).
		Children(func() {
			cover := ui.Box(c).FillWidth().AspectRatio(memoryCoverRatio).Radius(12).Clip().
				Background(t.SurfaceHover)
			if m.Cover != nil {
				switch {
				case m.Cover.Bm != nil:
					a.thumbs.touch(m.Cover)
				case cover.InView() && !m.Cover.loading && !m.Cover.failed:
					a.loadThumbnail(m.Cover, &ex.attempt)
				}
			}
			if m.Cover != nil && m.Cover.Bm != nil {
				cover.Children(func() { ui.Image(c, m.Cover.Bm).Fill().Fit(ui.Cover) })
			} else {
				cover.Center().Children(func() {
					ui.Icon(c, photosIcon).Size(20, 20).TextColor(t.TextMuted)
				})
			}
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Text(c, locales.YearTitle(strconv.Itoa(m.Year))).Grow(1).MinWidth(0).
					SingleLine().Ellipsis("…").FontSize(13).FontWeight(600).TextColor(t.Text)
				ui.Text(c, locales.CountItems(m.Count)).SingleLine().
					FontSize(11.5).TextColor(t.TextMuted)
			})
		})
}

// explorePeople is the page's people section: one row of the faces the
// account knows, with the way to all of them beside its name.
func (a *app) explorePeople(c *ui.Context) {
	people := &a.main.people
	ui.Column(c).FillWidth().Gap(exploreHeaderGap).Children(func() {
		var viewAll func()
		if people.err == nil && people.loaded && len(people.people) > 0 {
			viewAll = a.openExplorePeople
		}
		a.exploreSectionHeader(c, locales.CommonPeople(), "explore-all-people", viewAll)
		switch {
		case people.err != nil:
			title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.retryExplorePeople
			if errors.Is(people.err, errSessionExpired) {
				title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
			}
			a.exploreNote(c, errorIcon, title, people.err.Error(), action, fn, explorePersonNoteH, false)
		case !people.loaded:
			a.exploreNote(c, nil, locales.LoadingPeopleEllipsis(), "", "", nil, explorePersonNoteH, true)
		case len(people.people) == 0:
			a.exploreNote(c, personIcon, locales.ExplorePeopleEmpty(), "",
				locales.CommonRefresh(), a.retryExplorePeople, explorePersonNoteH, false)
		default:
			shown := people.people
			if len(shown) > explorePeoplePreview {
				shown = shown[:explorePeoplePreview]
			}
			ui.ScrollHorizontal(c.Key("explore-people-row")).FillWidth().
				Gap(explorePersonGap).Children(func() {
				for _, p := range shown {
					a.explorePerson(c, p)
				}
			})
		}
	})
}

// exploreSectionHeader names a section of the page's own, with the way to
// its page when viewAll is not nil.
func (a *app) exploreSectionHeader(c *ui.Context, title, key string, viewAll func()) {
	t := c.Theme()
	ui.Row(c).FillWidth().Height(24).AlignItems(ui.Center).Children(func() {
		ui.Text(c, title).FontSize(15).FontWeight(600).TextColor(t.Text)
		ui.Spacer(c)
		if viewAll == nil {
			return
		}
		label := locales.CommonViewAll()
		b := ui.ButtonBase(c.Key(key)).Height(22).Padding(0, 6).Radius(6).
			Label(label).Tooltip(label)
		switch {
		case b.Pressed():
			b.Background(t.SurfacePressed)
		case b.Hovered():
			b.Background(t.SurfaceHover)
		}
		b.Children(func() {
			ui.Text(c, label).FontSize(12).TextColor(t.TextMuted).SingleLine()
		})
		if b.Clicked() {
			viewAll()
		}
	})
}

// explorePerson shows one person of the preview: their face and name, in a
// tile of the row.
func (a *app) explorePerson(c *ui.Context, p *person) {
	t := c.Theme()
	ui.Column(c.Key("explore-person-" + p.ID)).Width(explorePersonW).Shrink(0).Gap(6).
		Children(func() {
			ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
				a.explorePersonFace(c, p, explorePersonFace)
			})
			ui.Text(c, personLabel(p)).FillWidth().MinWidth(0).SingleLine().Ellipsis("…").
				TextAlign(ui.Center).FontSize(12).FontWeight(500).TextColor(t.Text)
		})
}

// explorePersonFace is a person's round face, as wide as size, loading it
// when it comes into view.
func (a *app) explorePersonFace(c *ui.Context, p *person, size float32) {
	t := c.Theme()
	face := ui.Box(c).Size(size, size).Shrink(0).
		Radius(size / 2).Clip().Background(t.SurfaceHover)
	if face.InView() {
		a.loadPersonThumb(p, &a.main.people.attempt)
	}
	if p.Bm != nil {
		face.Children(func() { ui.Image(c, p.Bm).Fill().Fit(ui.Cover) })
	} else {
		face.Center().Children(func() {
			ui.Icon(c, personIcon).Size(size*0.6, size*0.6).TextColor(t.TextMuted)
		})
	}
}

// openExplorePeople shows the people's page, asking for the people unless
// they loaded already.
func (a *app) openExplorePeople() {
	a.main.explore.open = exploreOpenPeople
	a.loadPeopleIfNeeded()
}

// openExploreMemories shows the memories' page, asking for the day's
// memories unless they loaded already.
func (a *app) openExploreMemories() {
	a.main.explore.open = exploreOpenMemories
	a.loadExploreIfNeeded()
}

// closeExplorePage returns from a page the section opened to its own.
func (a *app) closeExplorePage() {
	a.main.explore.open = exploreHome
}

// explorePeoplePage shows every person the account knows, a round face and
// name each, in a grid that builds the faces in view.
func (a *app) explorePeoplePage(c *ui.Context) {
	people := &a.main.people
	switch {
	case people.err != nil:
		title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.retryExplorePeople
		if errors.Is(people.err, errSessionExpired) {
			title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
		}
		a.emptyState(c, errorIcon, title, people.err.Error(), action, fn)
	case !people.loaded:
		a.loadingState(c)
	case len(people.people) == 0:
		a.emptyState(c, personIcon, locales.ExplorePeopleEmpty(), "",
			locales.CommonRefresh(), a.retryExplorePeople)
	default:
		ui.Column(c).Fill().
			Padding(explorePad, explorePad, explorePad+12, explorePad).Children(func() {
			ui.GridView(c, &a.main.explore.peopleGrid, len(people.people),
				explorePagePersonW, explorePagePersonH, func(i int) {
					a.explorePersonCell(c, people.people[i])
				}).Grow(1).MinHeight(0)
		})
	}
}

// explorePersonCell shows one person of the people's page: their face and
// name, in a cell of the grid.
func (a *app) explorePersonCell(c *ui.Context, p *person) {
	t := c.Theme()
	ui.Column(c.Key("explore-all-person-" + p.ID)).Fill().Gap(8).
		AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		a.explorePersonFace(c, p, explorePagePersonFace)
		ui.Text(c, personLabel(p)).FillWidth().MinWidth(0).SingleLine().Ellipsis("…").
			TextAlign(ui.Center).FontSize(12).FontWeight(500).TextColor(t.Text)
	})
}

// exploreMemoriesPage shows every memory of the day, a card a year.
func (a *app) exploreMemoriesPage(c *ui.Context) {
	ex := &a.main.explore
	switch {
	case ex.err != nil:
		title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.retryExploreMemories
		if errors.Is(ex.err, errSessionExpired) {
			title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
		}
		a.emptyState(c, errorIcon, title, ex.err.Error(), action, fn)
	case !ex.loaded:
		a.loadingState(c)
	case len(ex.memories) == 0:
		a.emptyState(c, photosIcon, locales.ExploreMemoriesEmpty(), "",
			locales.CommonRefresh(), a.retryExploreMemories)
	default:
		ui.Column(c).Fill().Children(func() {
			ui.Scroll(c.Key("explore-memories-page")).Grow(1).MinHeight(0).Children(func() {
				ui.Row(c).FillWidth().Wrap().Gap(memoryCardGap).GapY(memoryCardGap).
					Padding(explorePad, explorePad, explorePad+12, explorePad).
					AlignItems(ui.Start).Children(func() {
					for _, m := range ex.memories {
						a.memoryCard(c, m)
					}
				})
			})
		})
	}
}

// exploreNote shows how a section of the page is loading, empty, or failed,
// in the room it takes so that the section below does not move.
func (a *app) exploreNote(c *ui.Context, icon *ui.SVG, title, detail, action string,
	fn func(), minH float32, spinner bool) {
	t := c.Theme()
	ui.Column(c).FillWidth().MinHeight(minH).Center().Gap(6).Padding(12).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			switch {
			case spinner:
				ui.Spinner(c).Size(14, 14).Label(title)
			case icon != nil:
				ui.Icon(c, icon).Size(18, 18).TextColor(t.TextMuted)
			}
			ui.Text(c, title).FontSize(12.5).TextColor(t.TextMuted)
		})
		if detail != "" {
			ui.Text(c, detail).FontSize(11.5).TextColor(t.TextMuted).
				MaxWidth(420).TextAlign(ui.Center)
		}
		if action != "" && fn != nil {
			ui.PrimaryButton(c, action).OnClick(fn)
		}
	})
}
