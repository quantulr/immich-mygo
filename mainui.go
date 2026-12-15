package main

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/loading"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"immich-mygo/locales"
)

// sidebarWidth is how wide the sidebar opens, in DIPs.
const sidebarWidth = 248

// sidebarMotion is how the sidebar comes and goes, as kero's does: a
// curve that lands quickly, without a spring's crawl under a pixel.
var sidebarMotion = ui.Animation{Duration: 260 * time.Millisecond, Ease: ui.CubicBezier(0.25, 1, 0.5, 1)}

// searchMotion is the quick expansion of the header's search field.
var searchMotion = ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.CubicBezier(0.25, 1, 0.5, 1)}

// albumMenuMotion is how an album's context menu materializes: a short,
// critically damped spring, so that it lands from the point it opened at
// without overshooting.
var albumMenuMotion = ui.Animation{Spring: ui.SpringOptions{Duration: 200 * time.Millisecond}}

// albumPickPop is the spring of the mark that comes up on a chosen photo,
// in the picker and in the timeline's selection: a tap confirms, so only a
// hint of bounce.
var albumPickPop = ui.Animation{Spring: ui.SpringOptions{Duration: 240 * time.Millisecond, Bounce: 0.12}}

// albumPickFade is how the veil over a chosen photo, in the picker or the
// timeline's selection, fades.
var albumPickFade = ui.Animation{Duration: 140 * time.Millisecond, Ease: ui.EaseOut}

// selectVeil fades the veil over a chosen tile in and out.
var selectVeil = style.Of(
	style.Enter(style.Opacity(0)),
	style.Exit(style.Opacity(0)),
	ui.Animate(&ui.Transition{Animation: albumPickFade, Opacity: true, ExitDuration: 90 * time.Millisecond}),
)

// selectCheck springs a chosen tile's check up, and lets it shrink away.
var selectCheck = style.Of(
	style.Enter(style.Scale(0.4)),
	style.Exit(style.Scale(0.6)),
	ui.Animate(&ui.Transition{Animation: albumPickPop, Pose: true, ExitDuration: 90 * time.Millisecond}),
)

// selectDragSlop is how far the pointer moves on a tile of the selection
// before the press becomes a drag choosing the tiles it goes over.
const selectDragSlop = 3

// selectionShade is the shade the selection's bar casts over the photos,
// deeper in the dark.
var selectionShade = style.LightDark(style.RGBA(0, 0, 0, 0.22), style.RGBA(0, 0, 0, 0.5))

// selectBarMotion is how the selection's bar comes up from the card's edge,
// and goes back down: a spring short enough to answer the tap that opened
// it, with a hint of bounce at the end.
var selectBarMotion = ui.Animation{Spring: ui.SpringOptions{Duration: 260 * time.Millisecond, Bounce: 0.08}}

// photoMatch is the identity a photo's thumbnail shares with its image
// page, which tells the frames that the two are one. It is the thumbnail's
// only as the grid that holds it: cols is how many columns that grid had,
// section which section it stood in, and page which of the card's pages
// showed it. A grid that fits another number makes its tiles anew, and a
// page or a section switched shows others: flying from them would lift the
// picture out of the page, over the card's header.
type photoMatch struct {
	id      string
	cols    int
	section section
	page    cardPage
}

// cardPage tells which page the card shows: its section, the results of
// the search, the page choosing photos for an album, or the photos similar
// to the one the image page shows.
type cardPage uint8

const (
	cardPageSection cardPage = iota
	cardPageSearch
	cardPagePick
	cardPageSimilar
)

// photoFlight is how a photo goes between its thumbnail and the image
// page: from the one's box to the other's, its picture scaled on the way.
// cols, section and page are where the grid held the thumbnail, which the
// page takes from the tile it was opened from.
func photoFlight(id string, cols int, section section, page cardPage) *ui.Transition {
	return &ui.Transition{
		Animation:    ui.Animation{Duration: 260 * time.Millisecond, Ease: ui.CubicBezier(0.25, 1, 0.5, 1)},
		Match:        photoMatch{id: id, cols: cols, section: section, page: page},
		Fly:          true,
		ScaleContent: true,
		// Colors is on, leaving Position and Size off: a tile goes where
		// the grid puts it at once, and only the flight moves it.
		Colors: true,
	}
}

// photoStage is the style of the card's stage: the image page fades in
// over the timeline as a photo flies in, and the timeline back over it as
// the photo returns.
var photoStage = style.Of(
	style.Enter(style.Opacity(0)),
	style.Exit(style.Opacity(0)),
	ui.Animate(&ui.Transition{
		Animation: ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.CubicBezier(0.25, 1, 0.5, 1)},
		Opacity:   true,
		Colors:    true,
	}),
)

// section is a page the main window's sidebar leads to.
type section uint8

const (
	sectionPhotos section = iota
	sectionFavorites
	sectionAlbums
	sectionExplore
	sectionTrash
)

func (s section) title() string {
	switch s {
	case sectionFavorites:
		return locales.CommonFavorites()
	case sectionAlbums:
		return locales.CommonAlbums()
	case sectionExplore:
		return locales.CommonExplore()
	case sectionTrash:
		return locales.CommonTrash()
	default:
		return locales.CommonPhotos()
	}
}

// feed is what a section shows, and how loading it went.
type feed struct {
	// days are the timeline's days, newest first, their assets loading as
	// the section shows them; source says whose days they are.
	days    []*timelineDay
	source  timelineSource
	albums  []*album
	loading bool
	loaded  bool
	err     error
	// attempt numbers the loads, so that one that finishes after a newer
	// one started is dropped.
	attempt int
	// stale tells that the server told of changes since this feed loaded,
	// which showing it loads again.
	stale bool
	// carried are the photos whose thumbnails the feed showed before it
	// loaded again, by asset ID, whose pixels the fresh days take instead
	// of loading them anew.
	carried map[string]*photo
	// scroll keeps where the feed's list showed, across the image page and
	// the list being made again, which take it with them.
	scroll *ui.ScrollState
	// pageAt is where the glide a page key started is going, so that a
	// page pressed again before it ends goes on from there, not from
	// where the glide has got to.
	pageAt float32
}

// albumReveal is an asset the image page's details opened an album for:
// the album page scrolls the asset to the middle of the list, lights it up
// against the rest of the window, and lets the light go out by itself.
type albumReveal struct {
	album string
	asset string
	// day is the asset's capture-local day, "2006-01-02": the day's month
	// names the bucket to load when no day loaded holds the asset.
	day string
	// located tells that the page scrolled to the asset and shows it in the
	// spotlight; done tells that the spotlight went out, which ends the
	// reveal. missing tells that the album holds no day the page can show
	// it in, so that the page stops asking. retried tells that the month
	// naming its day has been loaded once more to look for it.
	located bool
	done    bool
	missing bool
	retried bool
}

// peopleList is the people the search's people picker offers, and how
// loading them went.
type peopleList struct {
	people  []*person
	loading bool
	loaded  bool
	err     error
	// attempt numbers the loads, so that one that finishes after a newer
	// one started is dropped.
	attempt int
}

// searchWidth is how wide the search field opens, and the panel of filter
// conditions beneath it; searchFiltersH is how tall that panel grows, in
// DIPs.
const (
	searchWidth    = 280
	searchFiltersH = 276
	// searchPickerH is how tall the panel grows with the album picker in
	// place of the conditions; searchPeoplePickerH is the taller one the
	// people grid takes.
	searchPickerH       = 336
	searchPeoplePickerH = 412
	// searchPersonFace is how wide a face is in the people grid, and its
	// tile with it: about the panel's content in three columns, less the
	// padding the grid's cells carry. Half of it rounds the face to a
	// circle.
	searchPersonFace = 72
	// searchPersonCellW and searchPersonCellH size a cell of the picker's
	// grid: three share the panel's content, and a cell holds the face, the
	// name under it, and the padding the grid's cells carry.
	searchPersonCellW = 72
	searchPersonCellH = 109
)

// searchPickAlbum is the album row's way into the picker: a choice that
// opens it, not a condition of a search. searchMultiAlbum is the row's
// value while it asks for albums chosen in the picker, which no option of
// the drop-down holds. searchNoAlbum is its choice of the assets that no
// album holds.
const (
	searchPickAlbum  = "pick"
	searchMultiAlbum = "multi"
	searchNoAlbum    = "-"
)

// searchState is the header's expandable search field, and the panel of
// filter conditions it opens beneath itself.
type searchState struct {
	open  *ui.Signal[bool]
	query *ui.Signal[string]
	// filtersOpen shows the filter panel; filtersShown tells that this
	// widening opened it once, so that a search submitted from it does not
	// open it again. filtersGrown tells that the panel is at its height.
	filtersOpen  *ui.Signal[bool]
	filtersShown bool
	filtersGrown bool
	// focused and focusPending follow the field: whether it had the focus,
	// which a loss of it closes the search from, and whether the click
	// that opened it still asks for it. albumSearchPending and
	// personSearchPending ask for the focus of a picker's field.
	focused             bool
	focusPending        bool
	albumSearchPending  bool
	personSearchPending bool
	// mediaType and favorite are the filter conditions chosen: 0 for all,
	// 1 for the first choice, and 2 for the second. albumIDs are the albums
	// the search asks for, noAlbum asks for the assets that no album holds,
	// and albumName is the name of the one chosen, which the row shows.
	// albumPick is what the row's drop-down shows, which choosing the picker
	// opens instead of a condition, and albumsTried tells that the albums
	// the picker offers were asked for, once. mode is the way the words are
	// searched, and modeChosen tells that the user chose it rather than the
	// server's machine learning deciding it.
	mediaType   *ui.Signal[int]
	favorite    *ui.Signal[int]
	albumIDs    []string
	noAlbum     bool
	albumName   string
	albumPick   *ui.Signal[string]
	albumsTried bool
	// albumPicker shows the albums in place of the conditions; albumQuery
	// narrows them by name. albumMulti tells that a click adds an album to
	// the choice rather than choosing it alone.
	albumPicker *ui.Signal[bool]
	albumQuery  *ui.Signal[string]
	albumMulti  *ui.Signal[bool]
	// personIDs are the people the search asks for; personPicker shows the
	// people in place of the conditions, and personQuery narrows them by
	// name. personMulti tells that a click adds a person to the choice
	// rather than choosing them alone.
	personIDs    []string
	personPicker *ui.Signal[bool]
	personQuery  *ui.Signal[string]
	personMulti  *ui.Signal[bool]
	mode         *ui.Signal[int]
	modeChosen   bool
}

func newSearchState() searchState {
	return searchState{
		open:         ui.NewSignal(false),
		query:        ui.NewSignal(""),
		filtersOpen:  ui.NewSignal(false),
		mediaType:    ui.NewSignal(0),
		favorite:     ui.NewSignal(0),
		albumPick:    ui.NewSignal(""),
		albumPicker:  ui.NewSignal(false),
		albumQuery:   ui.NewSignal(""),
		albumMulti:   ui.NewSignal(false),
		personPicker: ui.NewSignal(false),
		personQuery:  ui.NewSignal(""),
		personMulti:  ui.NewSignal(false),
		mode:         ui.NewSignal(0),
	}
}

// searchResults is the page a search opens in place of the section: what it
// asked for, its photos as one loaded day the image page walks, and how its
// pages loaded.
type searchResults struct {
	open     bool
	request  searchRequest
	feed     feed
	total    int
	nextPage int
	more     bool
	moreErr  error
}

// similarResults is the page of photos like one of the account's, which the
// image page's title bar opened: the photos as one loaded day the image page
// walks, the asset they are like, and how their pages loaded.
type similarResults struct {
	sourceID string
	feed     feed
	total    int
	nextPage int
	more     bool
	moreErr  error
}

// albumBackdrop is where an album the image page's details opened returns
// to: the image page it left, the section behind it, the album that page
// browsed, with the days and the search results it showed, and the similar
// photos it may have opened.
type albumBackdrop struct {
	viewer      *viewer
	section     section
	album       *album
	albumFeed   feed
	results     searchResults
	search      searchState
	similar     *similarResults
	similarBack *viewer
}

// albumRenameState is the dialog that gives an album of the grid another
// name: the album it renames, the name being typed, and how saving it
// went. seq tells the save in flight from one started after it.
type albumRenameState struct {
	open  *ui.Signal[bool]
	album *album
	value *ui.Signal[string]
	err   string
	busy  bool
	seq   int
}

// albumDeleteState is the alert that asks before an album of the grid is
// deleted from the server.
type albumDeleteState struct {
	open  *ui.Signal[bool]
	album *album
}

func newAlbumRenameState() albumRenameState {
	return albumRenameState{open: ui.NewSignal(false), value: ui.NewSignal("")}
}

func newAlbumDeleteState() albumDeleteState {
	return albumDeleteState{open: ui.NewSignal(false)}
}

// uploadStatus is how one file of a local upload went.
type uploadStatus uint8

const (
	uploadWaiting uploadStatus = iota
	uploadSending
	uploadDone
	// uploadDuplicate is a file the server held already, out of the
	// trash, which the album took as it would a new one.
	uploadDuplicate
	uploadFailed
	uploadTrashed
)

// uploadFile is one file of a local upload: its name and size, how much of
// it reached the server, and how that went.
type uploadFile struct {
	path   string
	name   string
	size   int64
	sent   int64
	status uploadStatus
	err    string
}

// albumUpload is the local uploads into albums: the files the user chose,
// how far each came, and what the album's part is doing. The tasks of
// earlier uploads stay, so that a new upload joins the list rather than
// taking it over.
type albumUpload struct {
	// open tells that the task list shows over the window.
	open  *ui.Signal[bool]
	busy  bool
	seq   int
	album string
	total int
	done  int
	// batchStart is where the files of the upload under way begin: the
	// tasks of earlier uploads lead the list, and the progress counts this
	// upload's alone.
	batchStart int
	files      []uploadFile
	// adding tells that the files are in and the album is taking them.
	adding bool
	// summaryErr and summaryWarn mark how the last upload went, which the
	// title bar's tasks button shows: the error's icon for a failure, and
	// the warning's for files that were already in the trash.
	summaryErr  bool
	summaryWarn bool
}

func newAlbumUpload() albumUpload {
	return albumUpload{open: ui.NewSignal(false)}
}

// selectState is the timeline's choice of many assets at once: the ones
// chosen, the timeline they belong to, and the request that takes them all.
// albumPick shows the albums they can be added to.
type selectState struct {
	on     bool
	chosen *ui.Set[string]
	// feed is the timeline the choice was made in; leaving it ends the
	// choice.
	feed *feed
	// album is the album the choice was opened to add its photos to, from
	// the grid's menu, which the bar adds them to straight; nil for a
	// choice made from the header, whose bar picks an album.
	album *album
	// busy tells that a request is on its way, which action names for the
	// bar. seq numbers the requests, so that one finishing after the
	// choice ended still applies its change, without closing a newer one.
	busy   bool
	action string
	seq    int
	// albumPick shows the albums of the dialog that adds the chosen to one.
	albumPick *ui.Signal[bool]
	// trashDelete shows the alert that asks before the chosen assets of
	// the trash are deleted for good.
	trashDelete *ui.Signal[bool]
	// tiles are the timeline's tiles built, which a drag looks in for the
	// photo under the pointer; drag is the drag choosing them, and dragClick
	// the tile whose click a drag just ended, which the click must not toggle.
	tiles     []selectTile
	drag      *selectDrag
	dragClick string
}

// selectTile is a tile of the timeline built, which a drag reads to find the
// photo under the pointer. Its element lasts as long as the tile shows.
type selectTile struct {
	id   string
	feed *feed
	el   ui.Element
}

// selectDrag is a drag choosing tiles of the timeline's selection: the
// photos from the one the pointer pressed to the one under it, as a
// Shift-click would choose them, while those it leaves go out again.
type selectDrag struct {
	feed *feed
	// anchor is the photo pressed, start where the pointer pressed, and at
	// where it last moved.
	anchor string
	start  ui.Point
	at     ui.Point
	// hit is the photo under the pointer the drag chose last.
	hit string
	// moved tells that the pointer went past the slop, so that the press is a
	// drag and not a click.
	moved bool
	// span are the photos the drag chose, the ones it takes back as it leaves
	// them.
	span []string
}

func newSelectState() selectState {
	return selectState{
		chosen:      ui.NewSet[string](),
		albumPick:   ui.NewSignal(false),
		trashDelete: ui.NewSignal(false),
	}
}

// mainState is the main window: the section shown, and each section's
// content, loaded once and kept.
type mainState struct {
	section   section
	photos    feed
	favorites feed
	albums    feed
	// trash is the section's page of the assets in the server's trash.
	trash feed
	// trashDays is how many days the server keeps a trashed asset before
	// deleting it for good, 0 until the trash page reads the server's
	// configuration; trashDaysBusy tells that it is on its way.
	trashDays     int
	trashDaysBusy bool
	// trashAt is when the server's trash took each asset, by asset ID: the
	// time the record last changed, as Immich tells no trash time of its
	// own. A tile asks for one when the page shows it.
	trashAt map[string]time.Time
	// trashAsked are the assets the page asked for, a failed ask among
	// them, so that a tile does not ask on every frame; trashAsking are
	// those on their way now.
	trashAsked  map[string]bool
	trashAsking map[string]bool
	// explore is the Explore page: the day's memories and the people,
	// loaded when it first shows.
	explore exploreState
	// albumOpen is the album shown from the grid, and albumFeed the days
	// it loads into. albumBack is what an album opened from the image
	// page's details returns to instead of the grid. albumQuery narrows
	// the grid to the albums whose names hold it.
	albumOpen  *album
	albumFeed  feed
	albumBack  *albumBackdrop
	albumQuery *ui.Signal[string]
	// albumReveal is the asset the image page's details opened the album
	// for, which the page shows in the middle of the list, in a spotlight
	// that goes out by itself.
	albumReveal *albumReveal
	// albumRename and albumDelete are the dialogs of the grid: the one
	// gives an album another name, the other asks before deleting it.
	albumRename albumRenameState
	albumDelete albumDeleteState
	// albumMenu is the album whose context menu shows.
	albumMenu *album
	// upload is a local upload on its way into an album, whose files the
	// task list floats over the window while the title bar's button shows
	// or hides it.
	upload albumUpload
	// selection is the timeline's choice of many assets at once, with the
	// bar that acts on them.
	selection selectState
	// viewer is the image page shown in place of the timeline, or nil.
	viewer *viewer
	// similar is the page of photos like the one the image page shows, or
	// nil; similarBack is the image page it returns to.
	similar     *similarResults
	similarBack *viewer
	// sidebarHidden hides the sidebar, which the card's header then offers
	// to bring back. sidebarAnim is how far it shows, 0 to 1, which the
	// header reads.
	sidebarHidden bool
	sidebarAnim   *ui.Animated
	// avatar is the user's profile image once it loads; avatarFailed tells
	// a load that failed, which leaves their initial in its place.
	avatar       *ui.Bitmap
	avatarFailed bool
	// search is the header's expandable search field, and results the page
	// its searches open. people are the people its people picker offers.
	search  searchState
	results searchResults
	people  peopleList
	// clipEnabled tells that the server searches images by meaning, as its
	// machine learning does; without it, a search reads file names until
	// the user chooses another way.
	clipEnabled bool
}

func newMainState() mainState {
	return mainState{
		explore:     newExploreState(),
		albumQuery:  ui.NewSignal(""),
		albumRename: newAlbumRenameState(),
		albumDelete: newAlbumDeleteState(),
		upload:      newAlbumUpload(),
		selection:   newSelectState(),
		search:      newSearchState(),
	}
}

func (m *mainState) current() *feed {
	switch m.section {
	case sectionFavorites:
		return &m.favorites
	case sectionAlbums:
		if m.albumOpen != nil {
			return &m.albumFeed
		}
		return &m.albums
	case sectionTrash:
		return &m.trash
	default:
		return &m.photos
	}
}

// The window's title bar is hidden (framed): these are where its contents
// sit, as kero measures its own. barMid is the line the sidebar's header,
// the card's header and the window controls center on.
const (
	barMid    = 30
	topBar    = 2 * barMid
	headerH   = 2 * (barMid - 8) // the card's header, clear of its edge
	controlsW = 3*28 + 2*2
)

// photoTileH is the height of a tile of the timeline, photoMinW the least
// width it takes, and photoGap the room between tiles: as many columns as
// fit across the card.
const (
	photoTileH = 128
	photoMinW  = 148
	photoGap   = 8
	// selectionBarH is the height of the bar of the timeline's selection,
	// which floats over the bottom of the card.
	selectionBarH = 44
)

// The icons of the main window, on 16 as kero's, in the text's color.
var (
	photosIcon    = svgIcon(`<rect x="2" y="3" width="12" height="10" rx="2"/><circle cx="5.6" cy="6.4" r="1.1"/><path d="M3 11.6l3.2-3 2.4 2.2 1.7-1.5 2.7 2.3"/>`)
	favoritesIcon = svgIcon(`<path d="M8 13.1S2.6 9.8 2.6 6.2A3 3 0 0 1 8 4.3a3 3 0 0 1 5.4 1.9c0 3.6-5.4 6.9-5.4 6.9z"/>`)
	// similarIcon draws two photos overlapping, for the similar photos the
	// title bar offers.
	similarIcon = svgIcon(`<rect x="1.8" y="2.6" width="9" height="8" rx="1.6"/><rect x="5.2" y="5.4" width="9" height="8" rx="1.6"/>`)
	// favoritesOnIcon is the heart filled, for the asset that is one.
	favoritesOnIcon  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="currentColor"><path d="M8 13.1S2.6 9.8 2.6 6.2A3 3 0 0 1 8 4.3a3 3 0 0 1 5.4 1.9c0 3.6-5.4 6.9-5.4 6.9z"/></svg>`))
	albumsIcon       = svgIcon(`<rect x="2.5" y="3.5" width="11" height="9" rx="2"/><path d="M2.5 10l3-2.4 2.4 1.9 2-1.4 3.6 2.4"/>`)
	exploreIcon      = svgIcon(`<circle cx="8" cy="8" r="5.6"/><path d="M6.1 9.9l1.2-3.5 3.5-1.2-1.2 3.5z"/>`)
	filterIcon       = svgIcon(`<path d="M2.8 3.4h10.4L9.1 8.2v4.4l-2.2 1.1V8.2z"/>`)
	addPhotosIcon    = svgIcon(`<rect x="1.8" y="2.8" width="8.6" height="8.6" rx="1.6"/><path d="M1.8 9l2.5-2.1 2.1 1.7 1.6-1.2 2.4 1.8"/><path d="M12.4 8.4v5.2"/><path d="M9.8 11h5.2"/>`)
	minusPhotosIcon  = svgIcon(`<rect x="1.8" y="2.8" width="8.6" height="8.6" rx="1.6"/><path d="M1.8 9l2.5-2.1 2.1 1.7 1.6-1.2 2.4 1.8"/><path d="M9.8 11h5.2"/>`)
	uploadIcon       = svgIcon(`<path d="M8 10.4V2.8"/><path d="M5.1 5.6L8 2.7l2.9 2.9"/><path d="M2.9 9.6v2.5a1.4 1.4 0 0 0 1.4 1.4h7.4a1.4 1.4 0 0 0 1.4-1.4V9.6"/>`)
	renameIcon       = svgIcon(`<path d="M3.1 12.9l.8-3.1 7.3-7.3a1.5 1.5 0 0 1 2.1 0l.2.2a1.5 1.5 0 0 1 0 2.1l-7.3 7.3z"/><path d="M9.8 3.9l2.3 2.3"/>`)
	deleteIcon       = svgIcon(`<path d="M3.2 4.6h9.6"/><path d="M6.4 4.6V3.4a.9.9 0 0 1 .9-.9h1.4a.9.9 0 0 1 .9.9v1.2"/><path d="M4.7 4.6l.6 8a1 1 0 0 0 1 .9h3.4a1 1 0 0 0 1-.9l.6-8"/><path d="M6.8 7v4"/><path d="M9.2 7v4"/>`)
	restoreTrashIcon = svgIcon(`<path d="M3.5 8.5a4.6 4.6 0 1 0 1.6-3.8"/><path d="M2.9 2.9v3.4h3.4"/>`)
	clockIcon        = svgIcon(`<circle cx="8" cy="8" r="5.6"/><path d="M8 4.9V8l2.2 1.4"/>`)
	searchIcon       = svgIcon(`<circle cx="7.1" cy="7.1" r="4.1"/><path d="M10.2 10.2l3.3 3.3"/>`)
	signOutIcon      = svgIcon(`<path d="M6.6 3H4.7A1.7 1.7 0 0 0 3 4.7v6.6A1.7 1.7 0 0 0 4.7 13h1.9"/><path d="M10.2 5.4L12.8 8l-2.6 2.6"/><path d="M6.6 8h6.2"/>`)
	errorIcon        = svgIcon(`<circle cx="8" cy="8" r="5.6"/><path d="M8 5.2v3.4"/><path d="M8 10.9v.1"/>`)
	sidebarIcon      = svgIcon(`<rect x="2" y="3" width="12" height="10" rx="2"/><path d="M6 3v10"/>`)
	settingsIcon     = svgIcon(`<path d="M2.6 5h3.1"/><path d="M9.1 5h4.3"/><path d="M2.6 11h6.3"/><path d="M12.5 11h.9"/><circle cx="7.7" cy="5" r="1.5"/><circle cx="10.9" cy="11" r="1.5"/>`)
	appearanceIcon   = svgIcon(`<circle cx="8" cy="8" r="3.1"/><path d="M8 1.8v1.4"/><path d="M8 12.8v1.4"/><path d="M1.8 8h1.4"/><path d="M12.8 8h1.4"/><path d="M3.6 3.6l1 1"/><path d="M11.4 11.4l1 1"/><path d="M12.4 3.6l-1 1"/><path d="M4.6 11.4l-1 1"/>`)
	backIcon         = svgIcon(`<path d="M9.8 3.5L5.3 8l4.5 4.5"/><path d="M5.5 8h7"/>`)
	forwardIcon      = svgIcon(`<path d="M6.2 3.5L10.7 8l-4.5 4.5"/><path d="M10.5 8h-7"/>`)
	chevronDownIcon  = svgIcon(`<path d="M4.2 6.3L8 10l3.8-3.7"/>`)
	checkIcon        = svgIcon(`<path d="M3.3 8.4l3.1 3.1 6.3-7"/>`)
	personIcon       = svgIcon(`<circle cx="8" cy="5.3" r="2.6"/><path d="M3.2 13.3a4.8 4.8 0 0 1 9.6 0"/>`)
	selectIcon       = svgIcon(`<rect x="2.5" y="2.5" width="11" height="11" rx="3"/><path d="M5.3 8.2l1.8 1.8 3.5-3.9"/>`)
	copyIcon         = svgIcon(`<rect x="5.8" y="5.8" width="7.4" height="7.4" rx="1.3"/><path d="M4.6 10.2H4.1A1.5 1.5 0 0 1 2.6 8.7V4.1A1.5 1.5 0 0 1 4.1 2.6h4.6a1.5 1.5 0 0 1 1.5 1.5v.5"/>`)
	minusIcon        = svgIcon(`<path d="M4 8h8"/>`)
	plusIcon         = svgIcon(`<path d="M8 4v8"/><path d="M4 8h8"/>`)
	infoIcon         = svgIcon(`<circle cx="8" cy="8" r="5.6"/><path d="M8 7.2v3.4"/><path d="M8 4.9v.1"/>`)
	brokenImageIcon  = svgIcon(`<rect x="1.8" y="2.8" width="12.4" height="10.4" rx="2"/><circle cx="5.3" cy="6.2" r="1"/><path d="M1.8 11.6l3-2.7 2.3 1.8"/><path d="M9.3 2.8L8 5.7l1.7 1.5-1.5 1.9 1.4 1.7-.9 2.4"/>`)
	playIcon         = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><path d="M5 3.4l7 4.6-7 4.6z" fill="currentColor"/></svg>`))
	pauseIcon        = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><path d="M4.6 3.2h2.2v9.6H4.6zM9.2 3.2h2.2v9.6H9.2z" fill="currentColor"/></svg>`))
	livePhotoIcon    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 109.9608154296875 110.1083984375"><g transform="matrix(1 0 0 1 -8.740190429687573 90.2841796875)"><path d="M 63.7207 -90.1367 C 62.3047 -90.1367 61.0352 -88.8672 61.0352 -87.4023 C 61.0352 -85.9863 62.3047 -84.7656 63.7207 -84.7656 C 65.2344 -84.7656 66.4062 -85.9863 66.4062 -87.4023 C 66.4062 -88.8672 65.2344 -90.1367 63.7207 -90.1367 Z M 54.5898 -89.3555 C 53.1738 -89.3555 51.9043 -88.0371 51.9043 -86.5723 C 51.9043 -85.1562 53.1738 -83.9355 54.5898 -83.9355 C 56.1523 -83.9355 57.2754 -85.1562 57.2754 -86.5723 C 57.2754 -88.0371 56.1523 -89.3555 54.5898 -89.3555 Z M 72.8516 -89.3555 C 71.2891 -89.3555 70.166 -88.0371 70.166 -86.5723 C 70.166 -85.1562 71.2891 -83.9355 72.8516 -83.9355 C 74.2676 -83.9355 75.5371 -85.1562 75.5371 -86.5723 C 75.5371 -88.0371 74.2676 -89.3555 72.8516 -89.3555 Z M 45.8008 -87.0117 C 44.3848 -87.0117 43.1152 -85.6934 43.1152 -84.2285 C 43.1152 -82.8125 44.3848 -81.5918 45.8008 -81.5918 C 47.3633 -81.5918 48.4863 -82.8125 48.4863 -84.2285 C 48.4863 -85.6934 47.3633 -87.0117 45.8008 -87.0117 Z M 81.6406 -87.0117 C 80.0781 -87.0117 78.9062 -85.6934 78.9062 -84.2285 C 78.9062 -82.8125 80.0781 -81.5918 81.6406 -81.5918 C 83.0566 -81.5918 84.3262 -82.8125 84.3262 -84.2285 C 84.3262 -85.6934 83.0566 -87.0117 81.6406 -87.0117 Z M 37.5488 -83.1055 C 36.1328 -83.1055 34.8633 -81.8359 34.8633 -80.3711 C 34.8633 -78.9551 36.1328 -77.7344 37.5488 -77.7344 C 39.1113 -77.7344 40.2344 -78.9551 40.2344 -80.3711 C 40.2344 -81.8359 39.1113 -83.1055 37.5488 -83.1055 Z M 89.8926 -83.1055 C 88.3301 -83.1055 87.1582 -81.8359 87.1582 -80.3711 C 87.1582 -78.9551 88.3301 -77.7344 89.8926 -77.7344 C 91.3086 -77.7344 92.5781 -78.9551 92.5781 -80.3711 C 92.5781 -81.8359 91.3086 -83.1055 89.8926 -83.1055 Z M 30.0293 -77.8809 C 28.6621 -77.8809 27.3438 -76.6113 27.3438 -75.1465 C 27.3438 -73.7305 28.6621 -72.5098 30.0293 -72.5098 C 31.5918 -72.5098 32.7637 -73.7305 32.7637 -75.1465 C 32.7637 -76.6113 31.5918 -77.8809 30.0293 -77.8809 Z M 97.3633 -77.8809 C 95.8496 -77.8809 94.6777 -76.6113 94.6777 -75.1465 C 94.6777 -73.7305 95.8496 -72.5098 97.3633 -72.5098 C 98.7793 -72.5098 100.098 -73.7305 100.098 -75.1465 C 100.098 -76.6113 98.7793 -77.8809 97.3633 -77.8809 Z M 63.7207 4.88281 C 85.8398 4.88281 103.76 -12.9883 103.76 -35.1562 C 103.76 -57.1777 85.7422 -75.1465 63.7207 -75.1465 C 41.5039 -75.1465 23.6816 -57.2754 23.6816 -35.1562 C 23.6816 -12.8418 41.4551 4.88281 63.7207 4.88281 Z M 23.6328 -71.4355 C 22.2168 -71.4355 20.8984 -70.166 20.8984 -68.7012 C 20.8984 -67.2852 22.2168 -66.0645 23.6328 -66.0645 C 25.1465 -66.0645 26.3184 -67.2852 26.3184 -68.7012 C 26.3184 -70.166 25.1465 -71.4355 23.6328 -71.4355 Z M 103.809 -71.4355 C 102.295 -71.4355 101.123 -70.166 101.123 -68.7012 C 101.123 -67.2852 102.295 -66.0645 103.809 -66.0645 C 105.225 -66.0645 106.543 -67.2852 106.543 -68.7012 C 106.543 -70.166 105.225 -71.4355 103.809 -71.4355 Z M 63.7207 -0.488281 C 44.3848 -0.488281 29.0527 -15.8203 29.0527 -35.1562 C 29.0527 -54.3457 44.5312 -69.7754 63.7207 -69.7754 C 82.8125 -69.7754 98.3398 -54.248 98.3398 -35.1562 C 98.3398 -15.918 82.9102 -0.488281 63.7207 -0.488281 Z M 18.4082 -63.9648 C 16.9922 -63.9648 15.7227 -62.6465 15.7227 -61.1816 C 15.7227 -59.7656 16.9922 -58.5449 18.4082 -58.5449 C 19.9219 -58.5449 21.0938 -59.7656 21.0938 -61.1816 C 21.0938 -62.6465 19.9219 -63.9648 18.4082 -63.9648 Z M 109.033 -63.9648 C 107.52 -63.9648 106.348 -62.6465 106.348 -61.1816 C 106.348 -59.7656 107.52 -58.5449 109.033 -58.5449 C 110.449 -58.5449 111.719 -59.7656 111.719 -61.1816 C 111.719 -62.6465 110.449 -63.9648 109.033 -63.9648 Z M 14.5508 -55.6641 C 13.1348 -55.6641 11.8652 -54.3945 11.8652 -52.9297 C 11.8652 -51.5137 13.1348 -50.293 14.5508 -50.293 C 16.1133 -50.293 17.2363 -51.5137 17.2363 -52.9297 C 17.2363 -54.3945 16.1133 -55.6641 14.5508 -55.6641 Z M 112.891 -55.6641 C 111.328 -55.6641 110.205 -54.3945 110.205 -52.9297 C 110.205 -51.5137 111.328 -50.293 112.891 -50.293 C 114.307 -50.293 115.576 -51.5137 115.576 -52.9297 C 115.576 -54.3945 114.307 -55.6641 112.891 -55.6641 Z M 51.9043 -22.168 C 51.9043 -19.3848 53.8574 -18.3594 56.543 -19.873 L 78.9551 -32.666 C 81.2988 -33.9844 81.2988 -36.377 78.9551 -37.6953 L 56.543 -50.5371 C 53.9062 -52.002 51.9043 -51.0254 51.9043 -48.2422 Z M 12.207 -46.9238 C 10.791 -46.9238 9.52148 -45.6055 9.52148 -44.1406 C 9.52148 -42.7246 10.791 -41.5039 12.207 -41.5039 C 13.7695 -41.5039 14.9414 -42.7246 14.9414 -44.1406 C 14.9414 -45.6055 13.7695 -46.9238 12.207 -46.9238 Z M 115.234 -46.9238 C 113.672 -46.9238 112.5 -45.6055 112.5 -44.1406 C 112.5 -42.7246 113.672 -41.5039 115.234 -41.5039 C 116.65 -41.5039 117.92 -42.7246 117.92 -44.1406 C 117.92 -45.6055 116.65 -46.9238 115.234 -46.9238 Z M 116.016 -37.8418 C 114.453 -37.8418 113.281 -36.5723 113.281 -35.1074 C 113.281 -33.6914 114.453 -32.4707 116.016 -32.4707 C 117.432 -32.4707 118.701 -33.6914 118.701 -35.1074 C 118.701 -36.5723 117.432 -37.8418 116.016 -37.8418 Z M 11.4258 -37.8418 C 10.0098 -37.8418 8.74023 -36.5723 8.74023 -35.1074 C 8.74023 -33.6914 10.0098 -32.4707 11.4258 -32.4707 C 12.9883 -32.4707 14.1113 -33.6914 14.1113 -35.1074 C 14.1113 -36.5723 12.9883 -37.8418 11.4258 -37.8418 Z M 12.207 -23.3887 C 13.7695 -23.3887 14.9414 -24.6582 14.9414 -26.123 C 14.9414 -27.5391 13.7695 -28.7598 12.207 -28.7598 C 10.791 -28.7598 9.52148 -27.5391 9.52148 -26.123 C 9.52148 -24.6582 10.791 -23.3887 12.207 -23.3887 Z M 115.234 -23.3887 C 116.65 -23.3887 117.92 -24.6582 117.92 -26.123 C 117.92 -27.5391 116.65 -28.7598 115.234 -28.7598 C 113.672 -28.7598 112.5 -27.5391 112.5 -26.123 C 112.5 -24.6582 113.672 -23.3887 115.234 -23.3887 Z M 14.5508 -14.5996 C 16.1133 -14.5996 17.2363 -15.918 17.2363 -17.3828 C 17.2363 -18.7988 16.1133 -20.0195 14.5508 -20.0195 C 13.1348 -20.0195 11.8652 -18.7988 11.8652 -17.3828 C 11.8652 -15.918 13.1348 -14.5996 14.5508 -14.5996 Z M 112.891 -14.5996 C 114.307 -14.5996 115.576 -15.918 115.576 -17.3828 C 115.576 -18.7988 114.307 -20.0195 112.891 -20.0195 C 111.328 -20.0195 110.205 -18.7988 110.205 -17.3828 C 110.205 -15.918 111.328 -14.5996 112.891 -14.5996 Z M 18.4082 -6.34766 C 19.9219 -6.34766 21.0938 -7.61719 21.0938 -9.08203 C 21.0938 -10.498 19.9219 -11.7188 18.4082 -11.7188 C 16.9922 -11.7188 15.7227 -10.498 15.7227 -9.08203 C 15.7227 -7.61719 16.9922 -6.34766 18.4082 -6.34766 Z M 109.033 -6.34766 C 110.449 -6.34766 111.719 -7.61719 111.719 -9.08203 C 111.719 -10.498 110.449 -11.7188 109.033 -11.7188 C 107.52 -11.7188 106.348 -10.498 106.348 -9.08203 C 106.348 -7.61719 107.52 -6.34766 109.033 -6.34766 Z M 23.6328 1.12305 C 25.1465 1.12305 26.3184 -0.146484 26.3184 -1.61133 C 26.3184 -3.02734 25.1465 -4.24805 23.6328 -4.24805 C 22.2168 -4.24805 20.8984 -3.02734 20.8984 -1.61133 C 20.8984 -0.146484 22.2168 1.12305 23.6328 1.12305 Z M 103.809 1.12305 C 105.225 1.12305 106.543 -0.146484 106.543 -1.61133 C 106.543 -3.02734 105.225 -4.24805 103.809 -4.24805 C 102.295 -4.24805 101.123 -3.02734 101.123 -1.61133 C 101.123 -0.146484 102.295 1.12305 103.809 1.12305 Z M 30.0293 7.61719 C 31.5918 7.61719 32.7637 6.29883 32.7637 4.83398 C 32.7637 3.41797 31.5918 2.19727 30.0293 2.19727 C 28.6621 2.19727 27.3438 3.41797 27.3438 4.83398 C 27.3438 6.29883 28.6621 7.61719 30.0293 7.61719 Z M 97.3633 7.61719 C 98.7793 7.61719 100.098 6.29883 100.098 4.83398 C 100.098 3.41797 98.7793 2.19727 97.3633 2.19727 C 95.8496 2.19727 94.6777 3.41797 94.6777 4.83398 C 94.6777 6.29883 95.8496 7.61719 97.3633 7.61719 Z M 37.5488 12.793 C 39.1113 12.793 40.2344 11.5234 40.2344 10.0586 C 40.2344 8.64258 39.1113 7.42188 37.5488 7.42188 C 36.1328 7.42188 34.8633 8.64258 34.8633 10.0586 C 34.8633 11.5234 36.1328 12.793 37.5488 12.793 Z M 89.8926 12.793 C 91.3086 12.793 92.5781 11.5234 92.5781 10.0586 C 92.5781 8.64258 91.3086 7.42188 89.8926 7.42188 C 88.3301 7.42188 87.1582 8.64258 87.1582 10.0586 C 87.1582 11.5234 88.3301 12.793 89.8926 12.793 Z M 45.8008 16.6992 C 47.3633 16.6992 48.4863 15.4297 48.4863 13.9648 C 48.4863 12.5488 47.3633 11.2793 45.8008 11.2793 C 44.3848 11.2793 43.1152 12.5488 43.1152 13.9648 C 43.1152 15.4297 44.3848 16.6992 45.8008 16.6992 Z M 81.6406 16.6992 C 83.0566 16.6992 84.3262 15.4297 84.3262 13.9648 C 84.3262 12.5488 83.0566 11.2793 81.6406 11.2793 C 80.0781 11.2793 78.9062 12.5488 78.9062 13.9648 C 78.9062 15.4297 80.0781 16.6992 81.6406 16.6992 Z M 54.5898 19.043 C 56.1523 19.043 57.2754 17.7734 57.2754 16.3086 C 57.2754 14.8926 56.1523 13.6719 54.5898 13.6719 C 53.1738 13.6719 51.9043 14.8926 51.9043 16.3086 C 51.9043 17.7734 53.1738 19.043 54.5898 19.043 Z M 72.8516 19.043 C 74.2676 19.043 75.5371 17.7734 75.5371 16.3086 C 75.5371 14.8926 74.2676 13.6719 72.8516 13.6719 C 71.2891 13.6719 70.166 14.8926 70.166 16.3086 C 70.166 17.7734 71.2891 19.043 72.8516 19.043 Z M 63.7207 19.8242 C 65.2344 19.8242 66.4062 18.5547 66.4062 17.0898 C 66.4062 15.6738 65.2344 14.4531 63.7207 14.4531 C 62.3047 14.4531 61.0352 15.6738 61.0352 17.0898 C 61.0352 18.5547 62.3047 19.8242 63.7207 19.8242 Z"></path></g></svg>`))
	soundIcon        = svgIcon(`<path d="M3 6.1h2.3L8.6 3.4v9.2L5.3 9.9H3z"/><path d="M10.8 6.3a2.4 2.4 0 0 1 0 3.4"/><path d="M12.4 4.9a4.7 4.7 0 0 1 0 6.2"/>`)
	mutedIcon        = svgIcon(`<path d="M3 6.1h2.3L8.6 3.4v9.2L5.3 9.9H3z"/><path d="M11 6.4l3 3.2"/><path d="M14 6.4l-3 3.2"/>`)

	minimizeIcon = svgIcon(`<path d="M3.5 8h9"/>`)
	maximizeIcon = svgIcon(`<rect x="3.5" y="3.5" width="9" height="9" rx="1.5"/>`)
	restoreIcon  = svgIcon(`<rect x="3.5" y="5.5" width="7" height="7" rx="1.2"/><path d="M5.5 3.5h5.5a1.5 1.5 0 0 1 1.5 1.5v5.5"/>`)
	closeIcon    = svgIcon(`<path d="M4 4l8 8"/><path d="M12 4l-8 8"/>`)
)

// svgIcon draws an icon of the app's own on 16, as a toolbar glyph.
func svgIcon(shapes string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" stroke-linejoin="round">` + shapes + `</svg>`))
}

// mainView is the window after a login: a sidebar on the left, and the
// section's card beside it, as kero draws its own. The sidebar slides
// away in whole pixels as it hides, the card taking its room.
func (a *app) mainView() {
	progress := ui.AnimateTo(func() float32 {
		a.rev.Get()
		return b2f(!a.main.sidebarHidden)
	}, sidebarMotion)
	a.main.sidebarAnim = progress
	sideW := func() float32 {
		return float32(math.Round(float64(sidebarWidth * min(max(progress.Get(), 0), 1))))
	}
	ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Stretch), style.Background(windowTint)).Children(func() {
		ui.Row().Style(style.Width(func() style.Length { return style.Length(sideW()) }), style.NoShrink(true), style.Align(style.Stretch), style.Overflow(style.ClipX)).Children(func() {
			// The tint and the drag area belong to this column, which the
			// row stretches to the window's height: a column of its own
			// would be no taller than what the sidebar lists.
			ui.Column().Style(style.Width(sidebarWidth), style.NoShrink(true), style.Padding(0, 10, 10, 10), style.Dynamic(func() style.Attr {
				return style.Of(
					style.Margin(0, 0, 0, sideW()-sidebarWidth),
					style.Opacity(0.4+0.6*progress.Get()),
				)
			})).DragWindow().
				Children(func() {
					a.mainSidebar()
				})
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Padding(8), style.Overflow(style.Clip)).DragWindow().Children(func() {
			ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Radius(12), style.Background(cardFace), style.BorderWidth(1), style.BorderColor(style.Palette.
				Border), style.Overflow(style.Clip)).Children(func() {
				a.cardHeader()
				a.cardBody()
				a.selectBar()
			})
		})
	})
}

// b2f is 1 for true, 0 for false, as animations take it.
func b2f(b bool) float32 {
	if b {
		return 1
	}
	return 0
}

// pointerState follows whether the pointer is over an element and whether
// its main button holds it, for a style that needs one look to win over
// another, as a chosen row's over its hover.
type pointerState struct {
	hover *ui.Signal[bool]
	press *ui.Signal[bool]
}

// trackPointer gives el handlers that keep p current.
func trackPointer(el ui.Element, p *pointerState) {
	el.OnHover(func(in bool) { p.hover.Set(in) })
	el.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				p.press.Set(true)
			}
		case ui.PointerRelease, ui.PointerCancel:
			p.press.Set(false)
		}
	})
}

func newPointerState() *pointerState {
	return &pointerState{hover: ui.NewSignal(false), press: ui.NewSignal(false)}
}

// The window's fills, made once: they follow the theme as they paint.
var (
	// windowTint is the window's fill behind the sidebar and around the
	// card: one color for all that is not content, a shade off the card's
	// in the light, the theme's background in the dark.
	windowTint = style.LightDark(style.Hex("#eceef4"), style.Palette.Background)
	// cardFace is the card's fill: white in the light, the theme's surface
	// in the dark, where it stands above the window.
	cardFace = style.LightDark(style.Palette.Background, style.Palette.Surface)
	// rowHover is what a sidebar row's fill becomes under the pointer.
	rowHover = style.LightDark(style.RGBA(0, 0, 0, 0.045), style.RGBA(255, 255, 255, 0.06))
	// rowPress is what a sidebar row's fill becomes while the pointer holds
	// it.
	rowPress = style.LightDark(style.RGBA(0, 0, 0, 0.08), style.RGBA(255, 255, 255, 0.10))
)

// mainSidebar lists where the app goes, and who is signed in, in the
// column mainView wraps.
func (a *app) mainSidebar() {
	c := ui.Current()
	bar := c.TitleBar()
	// The room the traffic lights take on macOS, before the header's own
	// edge; the window controls elsewhere sit over the card's header.
	lead := func() float32 {
		if ownControls {
			return 6
		}
		return 6 + bar.Get().Left
	}
	ui.Row().Style(style.Height(topBar), style.Dynamic(func() style.Attr {
		return style.Padding(0, 2, 0, lead())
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
			ui.Text(serverName(a.login.serverURL)).Style(style.FontSize(11), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
		})
		a.iconButton(sidebarIcon, locales.AppHideSidebar(), a.toggleSidebar)
	})
	ui.Column().Style(style.Gap(2), style.Margin(8, 0, 0, 0)).Children(func() {
		a.sideSection(sectionPhotos, photosIcon)
		a.sideSection(sectionFavorites, favoritesIcon)
		a.sideSection(sectionAlbums, albumsIcon)
		a.sideSection(sectionExplore, exploreIcon)
		// The trash stands apart from the pages of the timeline.
		ui.Box().Style(style.Height(1), style.Background(style.Palette.Border), style.Margin(6, 8, 6, 8))
		a.sideSection(sectionTrash, deleteIcon)
	})
	ui.Spacer()
	ui.Show(func() bool {
		a.rev.Get()
		return a.login.storageErr != ""
	}, func() {
		ui.Text(func() string {
			a.rev.Get()
			return a.login.storageErr
		}).Style(style.FontSize(11), style.TextColor(style.Palette.Warning), style.MaxWidth(220), style.Margin(0, 0, 8, 0))
	})
	a.sideUser()
}

// sideSection is a row of the sidebar: a page of the app.
func (a *app) sideSection(s section, icon *ui.SVG) {
	selected := func() bool {
		a.rev.Get()
		return a.main.section == s
	}
	ptr := newPointerState()
	row := ui.Row().Style(style.Height(34), style.Padding(0, 10), style.Gap(9), style.Radius(7), style.Align(style.Center), style.Dynamic(func() style.Attr {
		switch {
		case selected():
			return style.Of(style.Background(cardFace), style.BorderWidth(1), style.BorderColor(style.Palette.Border))
		case ptr.press.Get():
			return style.Background(rowPress)
		case ptr.hover.Get():
			return style.Background(rowHover)
		}
		return style.Attr{}
	})).Label(s.title())
	trackPointer(row, ptr)
	row.Children(func() {
		ui.Icon(icon).Style(style.Width(15), style.Height(15), style.TextColor(func() style.Color {
			if selected() {
				return style.Palette.Accent
			}
			return style.Palette.TextMuted
		}))
		ui.Text(s.title()).Style(style.FontSize(13.5), style.TextColor(func() style.Color {
			if selected() {
				return style.Palette.Text
			}
			return style.Palette.TextMuted
		}))
	})
	row.OnClick(func() {
		a.selectSection(s)
	})
}

// sideUser shows who is signed in, and signs them out.
func (a *app) sideUser() {
	name, email := locales.AppUserYou(), ""
	if a.login.user != nil {
		if a.login.user.Name != "" {
			name = a.login.user.Name
		}
		email = a.login.user.Email
	}
	ui.Row().Style(style.Height(42), style.Padding(0, 6), style.Gap(9), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Width(28), style.Height(28), style.Radius(14), style.Overflow(style.Clip), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			ui.Show(func() bool {
				a.rev.Get()
				return a.main.avatar != nil
			}, func() {
				ui.Image(a.main.avatar).Fit(ui.Cover).Style(style.Width(style.Fill), style.Height(style.Fill)).Label(locales.AppAvatar())
			}, func() {
				ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Palette.Accent), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Text(initial(name, email)).Style(style.FontSize(12), style.FontWeight(style.Bold), style.TextColor(style.Palette.AccentText))
				})
			})
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
			ui.Text(name).Style(style.FontSize(12.5), style.SingleLine(true), style.Ellipsis("…"))
			if email != "" {
				ui.Text(email).Style(style.FontSize(10.5), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
			}
		})
		a.iconButton(settingsIcon, locales.CommonSettings(), a.openSettings)
		b := ui.ButtonBase().Style(style.Width(26), style.Height(26), style.Radius(6), style.Align(style.Center), style.Justify(style.Center), style.Hover(style.Background(style.Palette.SurfaceHover)), style.Pressed(style.Background(style.Palette.SurfacePressed))).Label(locales.AppSignOut()).Tooltip(locales.AppSignOut())
		b.Children(func() {
			ui.Icon(signOutIcon).Style(style.Width(15), style.Height(15), style.TextColor(style.Palette.TextMuted))
		})
		b.OnClick(func() {
			a.signOut()
		})
	})
}

// cardHeader names the section shown, and offers to load it again, and over
// a timeline to choose its assets. It is the window's title bar too, and
// keeps room at its right for the window controls over it. As the sidebar
// hides, the button that brings it back comes at its left, and the title
// makes room. An album open from the grid names itself here, with the way
// back to the grid and with the ways to take more photos, from the library
// or from the disk, and the image page names its day, with the way back to
// the timeline.
func (a *app) cardHeader() {
	pad := func() float32 {
		return 18 + 34*(1-a.main.sidebarAnim.Get())
	}
	h := ui.Row().Style(style.Height(headerH), style.NoShrink(true), style.Dynamic(func() style.Attr {
		return style.Padding(0, 12, 0, pad())
	}), style.Gap(8), style.Align(style.Center)).DragWindow()
	h.Children(func() {
		ui.Show(func() bool {
			a.rev.Get()
			return a.main.sidebarAnim.Get() < 0.5
		}, func() {
			ui.Row().Style(style.Position(style.Absolute), style.Left(6), style.Top(0), style.Bottom(0), style.Align(style.Center), style.Opacity(func() float32 {
				return max(0, 1-2*a.main.sidebarAnim.Get())
			})).Children(func() {
				a.iconButton(sidebarIcon, locales.AppShowSidebar(), a.toggleSidebar)
			})
		})
		ui.Show(func() bool {
			a.rev.Get()
			return a.headerBackLabel() != ""
		}, func() {
			back := a.iconButton(backIcon, locales.AppBack(), a.headerBackAction)
			back.Label(func() string {
				a.rev.Get()
				return a.headerBackLabel()
			})
			back.Tooltip(func() string {
				a.rev.Get()
				return a.headerBackLabel()
			})
		})
		ui.Text(func() string {
			a.rev.Get()
			title, _, _ := a.headerText()
			return title
		}).Style(style.FontSize(15), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
		ui.Show(func() bool {
			a.rev.Get()
			_, week, _ := a.headerText()
			return week != ""
		}, func() {
			ui.Text(func() string {
				a.rev.Get()
				_, week, _ := a.headerText()
				return week
			}).Style(style.FontSize(11.5), style.TextColor(style.Palette.TextMuted))
		})
		ui.Show(func() bool {
			a.rev.Get()
			_, _, count := a.headerText()
			return count != ""
		}, func() {
			ui.Text(func() string {
				a.rev.Get()
				_, _, count := a.headerText()
				return count
			}).Style(style.FontSize(11.5), style.TextColor(style.Palette.TextMuted))
		})
		// The button stays, hidden while no task is there, so that the
		// task list it anchors is made once with the header.
		a.uploadStatusButton()
		ui.Show(func() bool {
			a.rev.Get()
			return a.refreshing()
		}, func() {
			// The page loads: the body keeps what it showed or shows
			// its own loading state, and the title bar tells it too.
			loading.BouncingDots(loading.Options{Size: 12, Color: style.Palette.TextMuted}).
				Label(locales.AppRefreshing())
		})
		ui.Spacer()
		ui.Show(func() bool {
			a.rev.Get()
			return !a.pickingForAlbum() && a.main.section == sectionAlbums &&
				a.main.albumOpen != nil && a.main.viewer == nil && !a.main.results.open
		}, func() {
			// An open album takes more photos: from the library, chosen on
			// its own timeline, and from the disk.
			a.iconButton(addPhotosIcon, locales.AppAddPhotos(), func() { a.beginAlbumAdd(a.main.albumOpen) })
			a.iconButton(uploadIcon, locales.AppUploadPhotos(), func() { a.beginAlbumUpload(a.main.albumOpen) })
		})
		ui.Show(func() bool {
			a.rev.Get()
			return !a.pickingForAlbum()
		}, func() {
			ui.Show(func() bool {
				a.rev.Get()
				return a.main.section == sectionExplore && a.main.explore.open == exploreOpenMemories
			}, func() {
				a.memoriesFilterControl()
			})
			a.searchControl()
		})
		ui.Show(func() bool {
			a.rev.Get()
			return a.main.viewer != nil && !a.pickingForAlbum()
		}, func() {
			ui.DynamicOn(func() *viewer {
				a.rev.Get()
				return a.main.viewer
			}, func(v *viewer) {
				if v != nil {
					if v.feed != &a.main.trash {
						// The trash restores or deletes its assets, not marks
						// them as favorites.
						a.favoriteButton(v)
					}
					a.similarButton(v)
					a.detailsButton(v)
					a.deleteButton(v)
				}
			})
		})
		ui.Show(func() bool {
			a.rev.Get()
			return a.main.viewer == nil && !a.pickingForAlbum() && a.timelineShown()
		}, func() {
			a.selectButton()
		})
		if ownControls {
			ui.Box().Style(style.Width(controlsW + 6))
		}
	})
}

// headerBackLabel names what the header's back button goes back to, and ""
// while the card has no way back.
func (a *app) headerBackLabel() string {
	switch {
	case a.pickingForAlbum():
		return locales.AppCancelAdd()
	case a.main.viewer != nil:
		if a.main.similar != nil && a.main.viewer.feed == &a.main.similar.feed {
			return locales.AppBackSimilar()
		}
		if a.main.viewer.feed == &a.main.results.feed {
			return locales.AppBackResults()
		}
		return locales.AppBackTimeline()
	case a.main.similar != nil:
		return locales.AppBackPhoto()
	case a.main.results.open:
		return locales.AppBack()
	case a.main.section == sectionAlbums && a.main.albumOpen != nil:
		if a.main.albumBack != nil {
			return locales.AppBackPhoto()
		}
		return locales.AppBackAlbum()
	case a.main.section == sectionExplore && a.main.explore.open != exploreHome:
		return locales.AppBackExplore()
	}
	return ""
}

// headerBackAction goes back from what the card shows, as the header's
// back button says.
func (a *app) headerBackAction() {
	switch {
	case a.pickingForAlbum():
		a.cancelAlbumPick()
	case a.main.viewer != nil:
		a.closeViewer()
	case a.main.similar != nil:
		a.closeSimilar()
	case a.main.results.open:
		a.closeSearch()
	case a.main.section == sectionAlbums && a.main.albumOpen != nil:
		a.closeAlbum()
	case a.main.section == sectionExplore && a.main.explore.open != exploreHome:
		a.closeExplorePage()
	}
}

// headerText is what the header names: the section, or what stands in
// place of it, with the week and the count beside it.
func (a *app) headerText() (title, week, count string) {
	title = a.main.section.title()
	switch {
	case a.pickingForAlbum():
		title = locales.AppPickPhotos()
	case a.main.viewer != nil:
		title, week = a.viewerCaption()
		count = a.viewerCounter()
	case a.main.similar != nil:
		title = locales.SimilarTitle()
		if n := a.main.similar.total; n > 0 {
			count = locales.CountItems(n)
		}
	case a.main.section == sectionAlbums && a.main.albumOpen != nil && !a.main.results.open:
		title = a.main.albumOpen.Name
		if n := a.albumCount(); n > 0 {
			count = locales.CountItems(n)
		}
	case a.main.results.open:
		title = locales.CommonSearch()
		if n := a.main.results.total; n > 0 {
			count = locales.CountItems(n)
		}
	case a.main.section == sectionExplore && a.main.explore.open != exploreHome:
		switch a.main.explore.open {
		case exploreOpenPeople:
			title = locales.CommonPeople()
			if people := &a.main.people; people.loaded && len(people.people) > 0 {
				count = locales.CountPersons(len(people.people))
			}
		case exploreOpenMemories:
			title = locales.ExploreOnThisDay()
			if ex := &a.main.explore; ex.loaded && ex.total > 0 {
				count = locales.CountMemories(ex.total)
			}
		}
	}
	return title, week, count
}

// refreshing tells that the page the title bar names is loading: its old
// content stays while the server's answer comes.
func (a *app) refreshing() bool {
	switch {
	case a.pickingForAlbum():
		return a.main.photos.loading
	case a.main.viewer != nil || a.main.results.open || a.main.similar != nil:
		return false
	case a.main.section == sectionExplore:
		return a.main.explore.loading || (a.main.people.loading && !a.main.people.loaded)
	default:
		return a.main.current().loading
	}
}

// uploadStatusButton is the title bar's way into the upload tasks: it
// counts the files and tells while they are on their way, and shows or
// hides their list. It shows only while there are tasks, and the list
// floats below it.
func (a *app) uploadStatusButton() ui.Element {
	u := &a.main.upload
	b := ui.ButtonBase().Key("upload-tasks-button").Style(style.Height(22), style.Padding(0, 6), style.Gap(6), style.Radius(6), style.Align(style.Center),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Pressed(style.Background(style.Palette.SurfacePressed)),
		style.Dynamic(func() style.Attr {
			if u.open.Get() {
				return style.Background(style.Palette.SurfaceHover)
			}
			return style.Attr{}
		})).Hidden(func() bool {
		a.rev.Get()
		return len(u.files) == 0
	})
	b.Label(func() string {
		a.rev.Get()
		words, tip := a.uploadStatusWords()
		return locales.LabelWithTip(words, tip)
	})
	b.Tooltip(func() string {
		a.rev.Get()
		_, tip := a.uploadStatusWords()
		return tip
	})
	b.Children(func() {
		ui.Show(func() bool {
			a.rev.Get()
			return u.busy
		}, func() {
			ui.Spinner().Style(style.Width(11), style.Height(11)).Label(locales.UploadUploading())
		}, func() {
			ui.Show(func() bool {
				a.rev.Get()
				return u.summaryErr
			}, func() {
				ui.Icon(errorIcon).Style(style.Width(12), style.Height(12), style.TextColor(style.Palette.Danger))
			}, func() {
				ui.Show(func() bool {
					a.rev.Get()
					return u.summaryWarn
				}, func() {
					ui.Icon(errorIcon).Style(style.Width(12), style.Height(12), style.TextColor(style.Palette.Warning))
				}, func() {
					ui.Icon(uploadIcon).Style(style.Width(12), style.Height(12), style.TextColor(style.Palette.TextMuted))
				})
			})
		})
		ui.Text(func() string {
			a.rev.Get()
			words, _ := a.uploadStatusWords()
			return words
		}).Style(style.FontSize(11.5), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
	})
	b.OnClick(func() {
		u.open.Set(!u.open.Peek())
		a.changed()
	})
	a.uploadTasks(b)
	return b
}

// uploadStatusWords are what the title bar's tasks button says, and its
// tooltip.
func (a *app) uploadStatusWords() (words, tip string) {
	u := &a.main.upload
	tip = locales.AppShowTaskList()
	if u.open.Get() {
		tip = locales.AppHideTaskList()
	}
	words = locales.UploadTaskCount(len(u.files))
	switch {
	case u.adding:
		words = locales.AddingToAlbum()
	case u.busy:
		words = locales.UploadProgressCount(u.done, u.total)
	}
	return words, tip
}

// albumCount is how many assets the open album holds: what the grid knew
// of it, or the days as they load.
func (a *app) albumCount() int {
	f := &a.main.albumFeed
	if !f.loaded {
		if a.main.albumOpen != nil {
			return a.main.albumOpen.Count
		}
		return 0
	}
	n := 0
	for _, d := range f.days {
		n += d.count
	}
	return n
}

// toggleSidebar hides the sidebar, or brings it back. The view runs once,
// so the change has to reach the bindings that read it: the animation
// follows a.rev, and nothing else tells it the sidebar's state changed.
func (a *app) toggleSidebar() {
	a.main.sidebarHidden = !a.main.sidebarHidden
	a.changed()
}

// iconButton is a quiet square button with an icon, as in a toolbar.
func (a *app) iconButton(icon *ui.SVG, label string, fn func()) ui.Element {
	b := ui.ButtonBase().Style(style.Width(28), style.Height(26), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Pressed(style.Background(style.Palette.SurfacePressed))).Label(label).Tooltip(label)
	b.Children(func() {
		ui.Icon(icon).Style(style.Width(15), style.Height(15), style.TextColor(style.Palette.TextMuted))
	})
	b.OnClick(func() {
		fn()
	})
	return b
}

// timelineShown tells that the card shows a timeline, whose assets the
// selection chooses. While the selection is on, the header keeps the way
// out of it, even over a timeline that emptied as it acted.
func (a *app) timelineShown() bool {
	if a.main.viewer != nil || a.main.results.open {
		return false
	}
	if a.main.section == sectionAlbums && a.main.albumOpen == nil {
		return false
	}
	if a.main.section == sectionExplore {
		// Its page shows no timeline of its own to choose.
		return false
	}
	f := a.main.current()
	return a.main.selection.on || (f.loaded && len(f.days) > 0)
}

// selectButton is the header's way into the timeline's selection, and out
// of it: once it is on, the button shows the accent of the choice and a
// check.
func (a *app) selectButton() {
	ui.Show(func() bool {
		a.rev.Get()
		return !a.main.selection.on
	}, func() {
		a.iconButton(selectIcon, locales.AppPickPhotos(), a.beginSelect)
	}, func() {
		b := ui.ButtonBase().Style(style.Width(28), style.Height(26), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
			style.Background(style.Palette.Accent.Alpha(0.14)),
			style.Hover(style.Background(style.Palette.Accent.Alpha(0.2))),
			style.Pressed(style.Background(style.Palette.Accent.Alpha(0.26)))).Label(locales.AppDoneSelecting()).Tooltip(locales.AppDoneSelecting())
		b.Children(func() {
			ui.Icon(checkIcon).Style(style.Width(15), style.Height(15), style.TextColor(style.Palette.Accent))
		})
		b.OnClick(func() {
			a.endSelectShown()
		})
	})
}

// windowControls are the window's minimize, maximize and close buttons,
// which the hidden title bar leaves the view to draw (ownControls), as
// kero draws its own: over the card's header in the main view, and at the
// login window's top right. The settings window draws them too.
func (a *app) windowControls(win *mygo.Window) {
	if !ownControls {
		return
	}
	// The view is built once, before a saved session restores or a login
	// ends: where the buttons sit follows the stage as a binding, or they
	// stay at the login window's corner over the main view's card.
	loginView := func() bool {
		a.rev.Get()
		return win == a.win && a.login.stage != stageSignedIn
	}
	ui.Row().Style(style.Position(style.Absolute),
		style.Right(func() float32 {
			if loginView() {
				return 10
			}
			return 18
		}),
		style.Top(func() float32 {
			if loginView() {
				return 10
			}
			return barMid - 13
		}),
		style.Gap(2), style.Align(style.Center)).DragWindow().Children(func() {
		a.controlButtons(win)
	})
}

// controlButtons are the window controls' three buttons.
func (a *app) controlButtons(win *mygo.Window) {
	minimize := a.controlButton(minimizeIcon, locales.AppMinimize())
	minimize.OnClick(func() {
		if win != nil {
			win.Minimize()
		}
	})

	maximized := ui.NewSignal(win != nil && win.IsMaximized())
	if win != nil {
		win.OnMaximize(func() { maximized.Set(true) })
		win.OnUnmaximize(func() { maximized.Set(false) })
	}
	ui.Show(maximized.Get, func() {
		restore := a.controlButton(restoreIcon, locales.AppRestore())
		// The system's maximize button for the pointer, which brings
		// Windows 11's snap layouts as it rests there.
		restore.MaximizeButton()
		restore.OnClick(func() {
			if win != nil {
				win.Unmaximize()
			}
		})
	}, func() {
		maximize := a.controlButton(maximizeIcon, locales.AppMaximize())
		maximize.MaximizeButton()
		maximize.OnClick(func() {
			if win != nil {
				win.Maximize()
			}
		})
	})

	close := ui.ButtonBase().Style(style.Width(28), style.Height(26), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
		style.TextColor(style.Palette.TextMuted),
		style.Hover(style.Background(style.Palette.Danger), style.TextColor(style.Hex("#ffffff"))),
		style.Pressed(style.Background(style.Palette.Danger), style.TextColor(style.Hex("#ffffff")))).Label(locales.AppCloseWindow()).Tooltip(locales.AppCloseWindow())
	close.Children(func() {
		ui.Icon(closeIcon).Style(style.Width(15), style.Height(15))
	})
	close.OnClick(func() {
		if win != nil {
			win.Close()
		}
	})
}

// searchControl is the header's search button: clicking the magnifying
// glass expands it into a search field, which closes when it loses the
// focus while empty; once widened, the field opens a panel of filter
// conditions beneath itself.
func (a *app) searchControl() {
	s := &a.main.search
	progress := ui.AnimateTo(func() float32 { return b2f(s.open.Get()) }, searchMotion)
	row := ui.Row().Key("header-search").Style(style.Height(28), style.NoShrink(true), style.Overflow(style.ClipX), style.Align(style.Center), style.Width(func() style.Length {
		return style.Length(28 + (searchWidth-28)*progress.Get())
	}))
	row.Children(func() {
		ui.Show(func() bool {
			return s.open.Get() || progress.Get() >= 0.01
		}, func() {
			field := ui.SearchField(s.query).
				Placeholder(locales.AppSearchPhotos())
			// The field takes the focus as it appears, which the click
			// asked for.
			if s.focusPending {
				field.AutoFocus()
				s.focusPending = false
			}
			field.OnSubmit(func() {
				a.runSearch()
			})
			field.OnFocus(func(in bool) {
				if in {
					s.focused = true
				}
			})
			// It closes when it loses the focus while empty, unless the
			// filter panel or the results keep it.
			field.OnFocusLeave(func() {
				if strings.TrimSpace(s.query.Peek()) == "" && !s.filtersOpen.Peek() && !a.main.results.open {
					s.open.Set(false)
					s.focused = false
				}
			})
			// The results keep the field, and a press in it brings the
			// filter conditions back, as the search bar of a page offers
			// them.
			field.OnPressInside(func() {
				if a.main.results.open && !s.filtersOpen.Peek() {
					s.filtersOpen.Set(true)
					s.filtersShown = true
					s.filtersGrown = false
				}
			})
			field.Key("header-search-field").Style(style.Grow(1), style.MinWidth(0), style.Radius(14)).Label(locales.AppSearchPhotos())
		}, func() {
			b := ui.ButtonBase().Style(style.Width(28), style.Height(26), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
				style.Hover(style.Background(style.Palette.SurfaceHover)),
				style.Pressed(style.Background(style.Palette.SurfacePressed))).
				Label(locales.CommonSearch()).Tooltip(locales.AppSearchPhotos())
			b.Children(func() {
				ui.Icon(searchIcon).Style(style.Width(15), style.Height(15), style.TextColor(style.Palette.TextMuted))
			})
			b.OnClick(func() {
				s.open.Set(true)
				s.focusPending = true
				s.focused = false
			})
		})
	})
	// The filter panel comes once the field has widened, and grows
	// downward from its first frame. A search submitted from the panel
	// leaves it closed for the rest of this widening.
	ui.Watch(func() bool {
		open := s.open.Get()
		p := progress.Get()
		return open && !s.filtersOpen.Peek() && !s.filtersShown && p > 0.999
	}, func(due, _ bool) {
		if due {
			s.filtersOpen.Set(true)
			s.filtersShown = true
			s.filtersGrown = false
		}
	})
	// Closing the search puts the panel and the pickers away, and the
	// albums the picker offers are asked for the first time it opens.
	ui.Watch(s.open.Get, func(open, _ bool) {
		if !open {
			s.filtersOpen.Set(false)
			s.filtersShown = false
			s.albumPicker.Set(false)
			s.albumQuery.Set("")
			s.albumSearchPending = false
			s.personPicker.Set(false)
			s.personQuery.Set("")
			s.personSearchPending = false
			return
		}
		if !s.albumsTried {
			s.albumsTried = true
			// The picker shares the albums of the grid, covers and all.
			if f := &a.main.albums; (!f.loaded || f.stale) && !f.loading {
				a.loadAlbums(f)
			}
		}
	})
	a.searchFilters(row)
}

// searchFilters is the panel of filter conditions below the search field. It
// opens once the field has widened, grows downward, and closes when pressed
// outside or dismissed with Escape: with the whole search, unless the
// results keep the field.
func (a *app) searchFilters(anchor ui.Element) {
	s := &a.main.search
	ui.PopoverBase(anchor, s.filtersOpen, func(panel ui.Element) {
		h := ui.NewAnimated(float32(0), searchMotion)
		target := func() float32 {
			switch {
			case s.albumPicker.Get():
				return searchPickerH
			case s.personPicker.Get():
				return searchPeoplePickerH
			}
			return searchFiltersH
		}
		// The panel grows from the field downward once it is up.
		ui.Current().After(0, func() { h.Set(target()) })
		ui.Watch(func() int {
			switch {
			case s.albumPicker.Get():
				return 1
			case s.personPicker.Get():
				return 2
			}
			return 0
		}, func(_, _ int) { h.Set(target()) })
		panel.Style(style.Margin(6, 0, 0, 0), style.Width(searchWidth), style.Height(func() float32 {
			return h.Get()
		}), style.Overflow(style.Clip), style.Radius(16)).Material(glass.Glass{})
		panel.Children(func() {
			ui.Show(s.albumPicker.Get, func() {
				a.searchAlbumPicker()
			}, func() {
				ui.Show(s.personPicker.Get, func() {
					a.searchPersonPicker()
				}, func() {
					ui.Column().Style(style.Gap(10), style.Padding(12)).Children(func() {
						ui.Row().Style(style.Height(18), style.Align(style.Center)).Children(func() {
							ui.Text(locales.SearchFilters()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(style.Palette.Text))
							ui.Spacer()
							a.clearFiltersButton()
						})
						a.searchModeRow()
						a.searchFilterRow(locales.SearchType(), s.mediaType, locales.CommonAll(), locales.CommonPhotos(), locales.CommonVideos())
						a.searchFilterRow(locales.SearchFavorite(), s.favorite, locales.CommonAll(), locales.SearchFavorited(), locales.SearchNotFavorited())
						a.searchPersonRow()
						a.searchAlbumRow()
						ui.Row().Style(style.Height(30)).Children(func() {
							ui.PrimaryButton(locales.CommonSearch()).Style(style.Width(style.Fill), style.Height(style.Fill)).Disabled(func() bool {
								a.rev.Get()
								return strings.TrimSpace(s.query.Get()) == "" && s.mediaType.Get() == 0 && s.favorite.Get() == 0 &&
									len(s.albumIDs) == 0 && !s.noAlbum && len(s.personIDs) == 0
							}).OnClick(a.runSearch)
						})
					})
				})
			})
		})
	}, ui.Placement{Side: ui.SideBottom, Align: style.End, Offset: 6})
	// A panel put away, by a press outside or Escape, leaves the pickers
	// and what they asked for behind; the results keep the search field,
	// which the page's back button closes instead.
	ui.Watch(s.filtersOpen.Get, func(open, _ bool) {
		if open {
			return
		}
		s.albumPicker.Set(false)
		s.albumQuery.Set("")
		s.albumSearchPending = false
		s.personPicker.Set(false)
		s.personQuery.Set("")
		s.personSearchPending = false
		if !a.main.results.open {
			s.open.Set(false)
			s.focused = false
			s.focusPending = false
		}
	})
}

// searchFilterRow is one filter condition: its name, and the choices.
func (a *app) searchFilterRow(label string, selected *ui.Signal[int], choices ...string) {
	ui.Row().Style(style.Height(28), style.Align(style.Center), style.Gap(8)).Children(func() {
		a.glassRowLabel(label)
		glassSegmented(selected, choices...).Style(style.Grow(1), style.MinWidth(0)).
			Label(locales.SearchFilterBy(label))
	})
}

// searchModeRow is the way the words are searched: by the meaning of the
// images, by their file names, or by the text OCR read of them.
func (a *app) searchModeRow() {
	s := &a.main.search
	ui.Row().Style(style.Height(28), style.Align(style.Center), style.Gap(8)).Children(func() {
		a.glassRowLabel(locales.SearchMethod())
		seg := glassSegmented(s.mode, locales.SearchSmart(), locales.SearchFilename(), locales.SearchOCR()).Style(style.Grow(1), style.MinWidth(0)).
			Label(locales.SearchChooseMethod())
		seg.OnChange(func() {
			s.modeChosen = true
		})
	})
}

// searchAlbumRow is the album filter: any album, any of the albums, or the
// assets that no album holds.
func (a *app) searchAlbumRow() {
	ui.Row().Key("search-albums").Style(style.Height(28), style.Align(style.Center), style.Gap(8)).Children(func() {
		a.glassRowLabel(locales.SearchAlbum())
		a.searchAlbumSelect()
	})
}

// searchAlbumSelect is the drop-down of the album row: any album, the
// assets that no album holds, or the way into the picker. It is on the
// glass as the segmented controls are: a faint well for the trigger, and a
// pill for the option under the pointer or the keys.
func (a *app) searchAlbumSelect() {
	s := &a.main.search
	well, pill, _, hover, press := glassControlFaces()
	sel := ui.SelectBase(s.albumPick)
	trigger := sel.Trigger.Style(style.Height(28), style.Padding(0, 10), style.Radius(6),
		style.Grow(1), style.MinWidth(0), style.Background(well),
		style.Hover(style.Background(hover)), style.Pressed(style.Background(press))).Label(locales.SearchFilterByAlbum())
	trigger.Children(func() {
		ui.Text(func() string {
			a.rev.Get()
			return a.searchAlbumLabel()
		}).Style(style.SingleLine(true), style.FontSize(13.5), style.TextColor(style.Palette.Text))
		ui.Spacer()
		ui.Icon(chevronDownIcon).Style(style.Width(12), style.Height(12), style.TextColor(style.Palette.Text.Alpha(0.6)))
	})
	sel.Popup(func(panel ui.Element) {
		panel.Style(style.Padding(4), style.Height(3*27+8), style.Radius(12), style.Overflow(style.Clip)).Material(glass.Glass{})
		ui.Column().Style(style.Gap(1), style.Width(style.Fill)).Children(func() {
			a.searchAlbumItem(sel, "", locales.CommonAll(), pill)
			a.searchAlbumItem(sel, searchNoAlbum, locales.SearchNoAlbum(), pill)
			a.searchAlbumItem(sel, searchPickAlbum, locales.SearchChooseAlbum(), pill)
		})
	})
	// A choice from the user sets the signal; the row keeps showing the
	// condition it had while the picker opens.
	sel.Trigger.OnChange(func() {
		switch s.albumPick.Peek() {
		case searchPickAlbum:
			// The picker takes the row's place instead of choosing a
			// condition; the row goes on showing the choice it had.
			s.albumPicker.Set(true)
			s.albumQuery.Set("")
			s.albumSearchPending = true
			switch {
			case s.albumMulti.Peek() && len(s.albumIDs) > 0:
				s.albumPick.Set(searchMultiAlbum)
			case len(s.albumIDs) > 0:
				s.albumPick.Set(s.albumIDs[0])
			case s.noAlbum:
				s.albumPick.Set(searchNoAlbum)
			default:
				s.albumPick.Set("")
			}
		case searchNoAlbum:
			s.albumIDs = nil
			s.albumName = ""
			s.noAlbum = true
		default:
			s.albumIDs = nil
			s.albumName = ""
			s.noAlbum = false
		}
		a.changed()
	})
}

// searchAlbumItem is one option of the album drop-down.
func (a *app) searchAlbumItem(sel *ui.SelectParts[string], value, label string, pill style.Color) {
	item := sel.Item(value).Style(style.Height(26), style.Padding(0, 8), style.Radius(5), style.Align(style.Center), style.Focused(style.Background(pill)))
	item.Children(func() {
		ui.Text(label).Style(style.SingleLine(true), style.FontSize(13.5), style.TextColor(style.Palette.Text))
	})
}

// searchAlbumPicker shows the albums in the panel in place of the
// conditions, each with its cover and a check when chosen, a field that
// narrows them by name, and a switch between choosing one album and
// choosing several. A click chooses the album alone and returns to the
// conditions, or adds it to the choice or takes it out when the switch is
// on.
func (a *app) searchAlbumPicker() {
	s := &a.main.search
	well, pill, _, hover, press := glassControlFaces()
	ui.Column().Style(style.Gap(10), style.Padding(12), style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Row().Style(style.Height(20), style.Align(style.Center), style.Gap(6)).Children(func() {
			back := ui.ButtonBase().Style(style.Width(18), style.Height(18), style.Radius(4),
				style.Hover(style.Background(hover)), style.Pressed(style.Background(press))).Label(locales.SearchBackToFilters())
			back.Children(func() {
				ui.Icon(backIcon).Style(style.Width(14), style.Height(14), style.TextColor(style.Palette.Text.Alpha(0.7)))
			})
			back.OnClick(func() {
				s.albumPicker.Set(false)
				s.albumQuery.Set("")
				s.albumSearchPending = false
				a.changed()
			})
			ui.Text(locales.SearchChooseAlbumTitle()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(style.Palette.Text))
			ui.Spacer()
			ui.Show(func() bool {
				a.rev.Get()
				return len(s.albumIDs) > 0 || s.noAlbum
			}, func() {
				clear := ui.ButtonBase().Style(style.Height(18), style.Padding(0, 6), style.Radius(4),
					style.Hover(style.Background(hover)), style.Pressed(style.Background(press))).Label(locales.SearchClearAlbum())
				clear.Children(func() {
					ui.Text(locales.CommonClear()).Style(style.FontSize(12), style.TextColor(style.Palette.Text.Alpha(0.7)))
				})
				clear.OnClick(func() {
					s.albumIDs, s.noAlbum, s.albumName = nil, false, ""
					s.albumPick.Set("")
					a.changed()
				})
			})
			ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
				ui.Text(locales.SearchMultiSelect()).Style(style.FontSize(12), style.TextColor(style.Palette.Text.Alpha(0.7)))
				multi := ui.Switch(s.albumMulti, "").Key("search-album-multi").Label(locales.SearchMultiSelectAlbums())
				multi.OnChange(func() {
					switch {
					case !s.albumMulti.Peek() && len(s.albumIDs) > 1:
						// Single-select keeps the album chosen last.
						last := s.albumIDs[len(s.albumIDs)-1]
						s.albumIDs = []string{last}
						s.albumName = a.albumNameOf(last)
						s.albumPick.Set(last)
					case !s.albumMulti.Peek() && len(s.albumIDs) == 1:
						s.albumPick.Set(s.albumIDs[0])
					case s.albumMulti.Peek() && len(s.albumIDs) > 0:
						s.albumPick.Set(searchMultiAlbum)
					}
					a.changed()
				})
			})
		})
		field := ui.SearchField(s.albumQuery).
			Placeholder(locales.SearchFilterAlbums()).Key("search-album-field").
			Style(style.Height(28), style.Radius(6), style.Background(well), style.BorderWidth(0), style.BorderColor(style.Transparent)).
			Label(locales.SearchFilterAlbums())
		if s.albumSearchPending {
			field.AutoFocus()
			s.albumSearchPending = false
		}
		ui.Show(func() bool {
			a.rev.Get()
			return len(a.filteredAlbums()) == 0
		}, func() {
			ui.Box().Style(style.Grow(1), style.MinHeight(0), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text(func() string {
					a.rev.Get()
					msg := locales.SearchNoMatchingAlbums()
					switch {
					case a.main.albums.loading:
						msg = locales.LoadingAlbumsEllipsis()
					case a.main.albums.err != nil:
						msg = locales.SearchAlbumsFailed()
					}
					return msg
				}).Style(style.FontSize(12.5), style.TextColor(style.Palette.TextMuted))
			})
		}, func() {
			ui.ScrollView().Style(style.Grow(1), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Gap(1), style.Width(style.Fill)).Children(func() {
					ui.For(func() []*album {
						a.rev.Get()
						return a.filteredAlbums()
					}, func(al *album) string { return al.ID }, func(al *album) {
						a.searchAlbumChoice(al, pill, hover, press)
					})
				})
			})
		})
	})
}

// searchAlbumChoice is one album of the picker: its cover, its name, and
// the check of the ones chosen. A click chooses it alone, and closes the
// picker, or with multi-select adds it to the choice, or takes it out.
func (a *app) searchAlbumChoice(al *album, pill, hover, press style.Color) {
	s := &a.main.search
	chosen := func() bool {
		a.rev.Get()
		return slices.Contains(s.albumIDs, al.ID)
	}
	ptr := newPointerState()
	row := ui.ButtonBase().Key("search-album-"+al.ID).Style(style.Height(36), style.Width(style.Fill), style.Padding(0, 6), style.Gap(8), style.Align(style.Center), style.Radius(5),
		style.Dynamic(func() style.Attr {
			switch {
			case chosen():
				return style.Background(pill)
			case ptr.press.Get():
				return style.Background(press)
			case ptr.hover.Get():
				return style.Background(hover)
			}
			return style.Attr{}
		})).Label(al.Name)
	trackPointer(row, ptr)
	row.Children(func() {
		cover := ui.Box().Style(style.Width(26), style.Height(26), style.NoShrink(true), style.Radius(6), style.Overflow(style.Clip), style.Background(style.Palette.SurfaceHover), style.Align(style.Center), style.Justify(style.Center))
		cover.Children(func() {
			ui.Show(func() bool {
				a.rev.Get()
				return al.Bm != nil
			}, func() {
				ui.Image(al.Bm).Fit(ui.Cover).Style(style.Width(style.Fill), style.Height(style.Fill))
			}, func() {
				ui.Icon(albumsIcon).Style(style.Width(14), style.Height(14), style.TextColor(style.Palette.TextMuted))
			})
		})
		ui.Text(al.Name).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"), style.FontSize(13), style.FontWeight(500), style.TextColor(style.Palette.Text))
		ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true)).Children(func() {
			ui.Show(chosen, func() {
				ui.Icon(checkIcon).Style(style.Width(14), style.Height(14), style.TextColor(style.Palette.Text.Alpha(0.8)))
			})
		})
	})
	row.OnClick(func() {
		if !s.albumMulti.Peek() {
			s.albumIDs = []string{al.ID}
			s.albumName = al.Name
			s.noAlbum = false
			s.albumPick.Set(al.ID)
			s.albumPicker.Set(false)
			s.albumQuery.Set("")
			s.albumSearchPending = false
			a.changed()
			return
		}
		if i := slices.Index(s.albumIDs, al.ID); i >= 0 {
			s.albumIDs = slices.Delete(s.albumIDs, i, i+1)
		} else {
			s.albumIDs = append(s.albumIDs, al.ID)
			s.noAlbum = false
		}
		s.albumName = ""
		if len(s.albumIDs) == 1 {
			s.albumName = a.albumNameOf(s.albumIDs[0])
		}
		switch {
		case len(s.albumIDs) > 0:
			s.albumPick.Set(searchMultiAlbum)
		case s.noAlbum:
			s.albumPick.Set(searchNoAlbum)
		default:
			s.albumPick.Set("")
		}
		a.changed()
	})
}

// albumNameOf returns the name of the album the feed holds, or "".
func (a *app) albumNameOf(id string) string {
	for _, al := range a.main.albums.albums {
		if al.ID == id {
			return al.Name
		}
	}
	return ""
}

// filteredAlbums returns the albums that the picker offers: those whose
// name holds what its field asked for.
func (a *app) filteredAlbums() []*album {
	albums := a.main.albums.albums
	q := strings.ToLower(strings.TrimSpace(a.main.search.albumQuery.Peek()))
	if q == "" {
		return albums
	}
	shown := make([]*album, 0, len(albums))
	for _, al := range albums {
		if strings.Contains(strings.ToLower(al.Name), q) {
			shown = append(shown, al)
		}
	}
	return shown
}

// searchAlbumLabel is what the album row shows: the albums chosen, or their
// condition in words.
func (a *app) searchAlbumLabel() string {
	s := &a.main.search
	switch {
	case s.noAlbum:
		return locales.SearchNoAlbum()
	case len(s.albumIDs) == 0:
		return locales.CommonAll()
	case len(s.albumIDs) == 1 && s.albumName != "":
		return s.albumName
	case len(s.albumIDs) == 1:
		return locales.CountAlbums(1)
	}
	return locales.CountAlbums(len(s.albumIDs))
}

// searchPersonRow is the people filter: any person, or the people chosen in
// its picker.
func (a *app) searchPersonRow() {
	ui.Row().Key("search-persons").Style(style.Height(28), style.Align(style.Center), style.Gap(8)).Children(func() {
		a.glassRowLabel(locales.SearchPerson())
		a.searchPersonSelect()
	})
}

// searchPersonSelect is the people row's way into its picker, drawn on the
// glass as the album drop-down is: a faint well that shows the choice.
func (a *app) searchPersonSelect() {
	s := &a.main.search
	well, _, _, hover, press := glassControlFaces()
	b := ui.ButtonBase().Key("search-person-select").Style(style.Height(28), style.Padding(0, 10), style.Radius(6), style.Grow(1), style.MinWidth(0), style.Background(well),
		style.Hover(style.Background(hover)), style.Pressed(style.Background(press))).
		Label(locales.SearchFilterByPersons())
	b.Children(func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center)).Children(func() {
			a.searchPersonSummary()
		})
		ui.Icon(chevronDownIcon).Style(style.Width(12), style.Height(12), style.TextColor(style.Palette.Text.Alpha(0.6)))
	})
	b.OnClick(func() {
		s.personPicker.Set(true)
		s.personQuery.Set("")
		s.personSearchPending = true
		a.loadPeopleIfNeeded()
		a.changed()
	})
}

// searchPersonPicker shows the people in the panel in place of the
// conditions, as a grid of faces with their names: a field narrows them by
// name, and a switch chooses between one person and several. A click
// chooses the person alone and returns to the conditions, or adds them to
// the choice or takes them out when the switch is on.
func (a *app) searchPersonPicker() {
	s := &a.main.search
	well, pill, _, hover, press := glassControlFaces()
	ui.Column().Style(style.Gap(10), style.Padding(12), style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Row().Style(style.Height(20), style.Align(style.Center), style.Gap(6)).Children(func() {
			back := ui.ButtonBase().Style(style.Width(18), style.Height(18), style.Radius(4),
				style.Hover(style.Background(hover)), style.Pressed(style.Background(press))).Label(locales.SearchBackToFilters())
			back.Children(func() {
				ui.Icon(backIcon).Style(style.Width(14), style.Height(14), style.TextColor(style.Palette.Text.Alpha(0.7)))
			})
			back.OnClick(func() {
				s.personPicker.Set(false)
				s.personQuery.Set("")
				s.personSearchPending = false
				a.changed()
			})
			ui.Text(locales.SearchChoosePersonTitle()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(style.Palette.Text))
			ui.Spacer()
			ui.Show(func() bool {
				a.rev.Get()
				return len(s.personIDs) > 0
			}, func() {
				clear := ui.ButtonBase().Style(style.Height(18), style.Padding(0, 6), style.Radius(4),
					style.Hover(style.Background(hover)), style.Pressed(style.Background(press))).Label(locales.SearchClearPerson())
				clear.Children(func() {
					ui.Text(locales.CommonClear()).Style(style.FontSize(12), style.TextColor(style.Palette.Text.Alpha(0.7)))
				})
				clear.OnClick(func() {
					s.personIDs = nil
					a.changed()
				})
			})
			ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
				ui.Text(locales.SearchMultiSelect()).Style(style.FontSize(12), style.TextColor(style.Palette.Text.Alpha(0.7)))
				multi := ui.Switch(s.personMulti, "").Key("search-person-multi").Label(locales.SearchMultiSelectPersons())
				multi.OnChange(func() {
					if !s.personMulti.Peek() && len(s.personIDs) > 1 {
						// Single-select keeps the person chosen last.
						last := s.personIDs[len(s.personIDs)-1]
						s.personIDs = []string{last}
					}
					a.changed()
				})
			})
		})
		field := ui.SearchField(s.personQuery).
			Placeholder(locales.SearchFilterPersons()).Key("search-person-field").
			Style(style.Height(28), style.Radius(6), style.Background(well), style.BorderWidth(0), style.BorderColor(style.Transparent)).
			Label(locales.SearchFilterPersons())
		if s.personSearchPending {
			field.AutoFocus()
			s.personSearchPending = false
		}
		ui.Show(func() bool {
			a.rev.Get()
			return len(a.filteredPeople()) == 0
		}, func() {
			ui.Box().Style(style.Grow(1), style.MinHeight(0), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text(func() string {
					a.rev.Get()
					msg := locales.SearchNoMatchingPersons()
					switch {
					case a.main.people.loading:
						msg = locales.LoadingPeopleEllipsis()
					case a.main.people.err != nil:
						msg = locales.SearchPersonsFailed()
					}
					return msg
				}).Style(style.FontSize(12.5), style.TextColor(style.Palette.TextMuted))
			})
		}, func() {
			// The grid builds the tiles that show, not all the people: a
			// face loads as its tile is made, and the tiles a scroll makes
			// are made as they come, so a server with thousands of people
			// opens the picker as fast as one with a few. The cells carry
			// the spacing between the tiles, so the grid keeps none of its
			// own and the tiles fill the panel's content.
			ui.GridView(func() []*person {
				a.rev.Get()
				return a.filteredPeople()
			}, func(p *person) string { return p.ID }, func(p *person, _ ui.ListRow) {
				a.searchPersonTile(p, pill, hover, press)
			}).CellSize(searchPersonCellW, searchPersonCellH).ItemLabel(personLabel).
				Style(style.Grow(1), style.MinHeight(0), style.Padding(0), style.Gap(0))
		})
	})
}

// searchPersonTile is one person of the picker's grid: their face, their
// name beneath it when they have one, and a check over the people chosen. A
// click chooses them alone, and closes the picker, or with multi-select adds
// them to the choice, or takes them out. The tile is as wide as the face
// wherever the grid puts it, so the last row's tile, alone in its row, is
// no wider than the others. The text keeps its line without a name, so the
// tiles of a row stay even.
func (a *app) searchPersonTile(p *person, pill, hover, press style.Color) {
	s := &a.main.search
	chosen := func() bool {
		a.rev.Get()
		return slices.Contains(s.personIDs, p.ID)
	}
	ptr := newPointerState()
	tile := ui.ButtonBase().Key("search-person-"+p.ID).Style(style.Width(searchPersonFace), style.Radius(6), style.Gap(5),
		style.Dynamic(func() style.Attr {
			switch {
			case chosen():
				return style.Background(pill)
			case ptr.press.Get():
				return style.Background(press)
			case ptr.hover.Get():
				return style.Background(hover)
			}
			return style.Attr{}
		})).Label(personLabel(p))
	trackPointer(tile, ptr)
	tile.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(5)).Children(func() {
			face := ui.Box().Style(style.Width(style.Fill), style.AspectRatio(1), style.Radius(searchPersonFace/2), style.Overflow(style.Clip), style.Background(style.Palette.SurfaceHover), style.Align(style.Center), style.Justify(style.Center))
			// The face asks for its thumbnail as it comes into view, and
			// again whenever the state changes, as a load landing does: the
			// loads allowed at once go to the faces made first, and the
			// others wait for a later frame.
			shown := face.InView(ui.InViewOptions{})
			ui.Effect(func() {
				a.rev.Get()
				if shown.Get() {
					a.loadPersonThumb(p, &a.main.people.attempt)
				}
			})
			face.Children(func() {
				ui.Show(func() bool {
					a.rev.Get()
					return p.Bm != nil
				}, func() {
					ui.Image(p.Bm).Fit(ui.Cover).Style(style.Width(style.Fill), style.Height(style.Fill))
				}, func() {
					ui.Icon(personIcon).Style(style.Width(20), style.Height(20), style.TextColor(style.Palette.TextMuted))
				})
			})
			ui.Text(p.Name).Style(style.Width(style.Fill), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"), style.TextAlign(style.Center), style.FontSize(12), style.FontWeight(500), style.TextColor(style.Palette.Text))
		})
		ui.Show(chosen, func() {
			ui.Box().Style(style.Position(style.Absolute), style.Right(4), style.Top(4), style.Width(18), style.Height(18), style.Radius(9), style.Background(style.Palette.Accent), style.Align(style.Center), style.Justify(style.Center)).IgnoreInput(true).Children(func() {
				ui.Icon(checkIcon).Style(style.Width(10), style.Height(10), style.TextColor(style.Palette.AccentText))
			})
		})
	})
	tile.OnClick(func() {
		if !s.personMulti.Peek() {
			s.personIDs = []string{p.ID}
			s.personPicker.Set(false)
			s.personQuery.Set("")
			s.personSearchPending = false
			a.changed()
			return
		}
		if i := slices.Index(s.personIDs, p.ID); i >= 0 {
			s.personIDs = slices.Delete(s.personIDs, i, i+1)
		} else {
			s.personIDs = append(s.personIDs, p.ID)
		}
		a.changed()
	})
}

// filteredPeople returns the people that the picker offers: those whose
// name holds what its field asked for.
func (a *app) filteredPeople() []*person {
	people := a.main.people.people
	q := strings.ToLower(strings.TrimSpace(a.main.search.personQuery.Peek()))
	if q == "" {
		return people
	}
	shown := make([]*person, 0, len(people))
	for _, p := range people {
		if strings.Contains(strings.ToLower(p.Name), q) {
			shown = append(shown, p)
		}
	}
	return shown
}

// searchPersonSummary shows the people the search asks for as their faces:
// one person's face and name, or the faces of the first few and, past
// those, how many there are. It reads "all" while no person is chosen.
func (a *app) searchPersonSummary() {
	s := &a.main.search
	ui.Show(func() bool {
		a.rev.Get()
		return len(s.personIDs) == 0
	}, func() {
		ui.Text(locales.CommonAll()).Style(style.SingleLine(true), style.FontSize(13.5), style.TextColor(style.Palette.Text))
	}, func() {
		ui.Show(func() bool {
			a.rev.Get()
			return len(s.personIDs) == 1
		}, func() {
			ui.DynamicOn(func() string {
				a.rev.Get()
				if len(s.personIDs) == 1 {
					return s.personIDs[0]
				}
				return ""
			}, func(id string) {
				p := a.personOf(id)
				a.personFace(p, 20)
				ui.Text(func() string {
					a.rev.Get()
					name := locales.CountPersons(1)
					if p != nil && p.Name != "" {
						name = p.Name
					}
					return name
				}).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"), style.FontSize(13.5), style.TextColor(style.Palette.Text))
			})
		}, func() {
			// The faces lead; the count follows when not all of them fit.
			ui.DynamicOn(func() string {
				a.rev.Get()
				return strings.Join(s.personIDs, ",")
			}, func(key string) {
				ids := strings.Split(key, ",")
				shown := min(len(ids), 4)
				for i := 0; i < shown; i++ {
					a.personFace(a.personOf(ids[i]), 20)
				}
				if shown < len(ids) {
					ui.Text(locales.CountPersons(len(ids))).Style(style.SingleLine(true), style.FontSize(13.5), style.TextColor(style.Palette.Text))
				}
			})
		})
	})
}

// personFace draws a person's face in a round box, their silhouette while
// the thumbnail loads or when there is none.
func (a *app) personFace(p *person, size float32) {
	face := ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true), style.Radius(size/2), style.Overflow(style.Clip), style.Background(style.Palette.SurfaceHover), style.Align(style.Center), style.Justify(style.Center))
	if p != nil {
		// The face asks for its thumbnail again whenever the state changes,
		// as a load landing does: the loads allowed at once may have turned
		// it away when it was made.
		ui.Effect(func() {
			a.rev.Get()
			a.loadPersonThumb(p, &a.main.people.attempt)
		})
	}
	face.Children(func() {
		ui.Show(func() bool {
			a.rev.Get()
			return p != nil && p.Bm != nil
		}, func() {
			ui.Image(p.Bm).Fit(ui.Cover).Style(style.Width(style.Fill), style.Height(style.Fill))
		}, func() {
			ui.Icon(personIcon).Style(style.Width(size*0.6), style.Height(size*0.6), style.TextColor(style.Palette.TextMuted))
		})
	})
}

// personOf returns the person the people list holds, or nil.
func (a *app) personOf(id string) *person {
	for _, p := range a.main.people.people {
		if p.ID == id {
			return p
		}
	}
	return nil
}

// personLabel is what a person is called: their name, or that they have
// none yet.
func personLabel(p *person) string {
	if p.Name != "" {
		return p.Name
	}
	return locales.SearchUnnamedPerson()
}

// glassRowLabel names a row of the filter panel. It is larger and darker
// than secondary text, which the glass washes out.
func (a *app) glassRowLabel(label string) {
	ui.Text(label).Style(style.Width(34), style.NoShrink(true), style.FontSize(13), style.FontWeight(500), style.TextColor(style.Palette.Text.Alpha(0.7)))
}

// glassSegmented is a segmented control for the filter panel. Its track is
// a faint well instead of a face of its own, and the chosen segment a soft
// pill raised from it, so that the control sits on the glass rather than
// cutting a hole in it. Its words are one size below a button's, in the
// text color, as the glass thins secondary text.
func glassSegmented(selected *ui.Signal[int], labels ...string) ui.Element {
	well, pill, shadow, hover, press := glassControlFaces()
	parts := ui.SegmentedBase(selected)
	track := parts.Group.Style(style.Align(style.Stretch), style.Padding(2), style.Gap(2), style.Radius(6), style.Background(well))
	track.Children(func() {
		for i, label := range labels {
			seg := parts.Segment()
			ptr := newPointerState()
			seg.Style(style.Grow(1), style.Justify(style.Center), style.Padding(3, 8), style.Radius(4), style.Dynamic(func() style.Attr {
				switch {
				case selected.Get() == i:
					return style.Of(style.Background(pill), style.Shadow(style.BoxShadow{X: 0, Y: 1, Blur: 2, Spread: 0, Color: shadow}))
				case ptr.press.Get():
					return style.Background(press)
				case ptr.hover.Get():
					return style.Background(hover)
				}
				return style.Attr{}
			}))
			trackPointer(seg, ptr)
			seg.Children(func() {
				ui.Text(label).Style(style.SingleLine(true), style.FontSize(13.5),
					style.FontWeight(func() style.Weight {
						if selected.Get() == i {
							return style.Semibold
						}
						return style.Regular
					}),
					style.TextColor(func() style.Color {
						if selected.Get() == i {
							return style.Palette.Text
						}
						return style.Palette.Text.Alpha(0.78)
					}))
			})
		}
	})
	return track
}

// The faces of the controls on the glass panel: the well of a segmented
// control's track, the pill of its chosen segment and the pill's shadow,
// and the faint hover and press of everything else. They are made once,
// and follow the theme as they paint.
var (
	glassWell   = style.LightDark(style.RGBA(0, 0, 0, 0.06), style.RGBA(255, 255, 255, 0.07))
	glassPill   = style.LightDark(style.RGBA(255, 255, 255, 0.9), style.RGBA(255, 255, 255, 0.16))
	glassShadow = style.LightDark(style.RGBA(0, 0, 0, 0.1), style.RGBA(0, 0, 0, 0.3))
	glassHover  = style.LightDark(style.RGBA(0, 0, 0, 0.05), style.RGBA(255, 255, 255, 0.06))
	glassPress  = style.LightDark(style.RGBA(0, 0, 0, 0.09), style.RGBA(255, 255, 255, 0.1))
)

// glassControlFaces are the faces of the controls on the glass panel.
func glassControlFaces() (well, pill, shadow, hover, press style.Color) {
	return glassWell, glassPill, glassShadow, glassHover, glassPress
}

// clearFiltersButton takes every filter condition back to all.
func (a *app) clearFiltersButton() {
	s := &a.main.search
	_, _, _, hover, press := glassControlFaces()
	b := ui.ButtonBase().Style(style.Height(18), style.Padding(0, 6), style.Radius(4),
		style.Hover(style.Background(hover)), style.Pressed(style.Background(press))).Label(locales.CommonClearFilters())
	b.Children(func() {
		ui.Text(locales.CommonClear()).Style(style.FontSize(12), style.TextColor(style.Palette.Text.Alpha(0.7)))
	})
	b.OnClick(func() {
		s.mediaType.Set(0)
		s.favorite.Set(0)
		s.albumIDs, s.noAlbum, s.albumName = nil, false, ""
		s.albumPick.Set("")
		s.personIDs = nil
		a.changed()
	})
}

// controlButton is one of the window's own buttons: quiet, and lighting
// under the pointer.
func (a *app) controlButton(icon *ui.SVG, label string) ui.Element {
	b := ui.ButtonBase().Style(style.Width(28), style.Height(26), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
		style.TextColor(style.Palette.TextMuted),
		style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)),
		style.Pressed(style.Background(style.Palette.SurfacePressed), style.TextColor(style.Palette.Text))).Label(label).Tooltip(label)
	b.Children(func() {
		ui.Icon(icon).Style(style.Width(15), style.Height(15))
	})
	return b
}

// cardBody shows the section: its days, its albums, the image page, or how
// loading them went. The image page and the section cross-fade in a box
// that stays, so that a photo may fly from its tile to the page and back.
func (a *app) cardBody() {
	stage := ui.Box().Key("card-stage").Style(style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip))
	// The stage's size outlives the image page: the page places its photo by
	// it on the first frame, when the box it makes over the stage is not laid
	// out yet. Read from that box, the photo would be built a frame late, and
	// miss the match with its tile.
	stageSize := stage.Size()
	stage.Children(func() {
		ui.DynamicOn(func() *viewer {
			a.rev.Get()
			return a.main.viewer
		}, func(v *viewer) {
			if v == nil {
				ui.Box().Key("card-section").Style(style.Position(style.Absolute), style.Width(style.Fill), style.Height(style.Fill), photoStage).Children(func() {
					a.sectionPage()
				})
				return
			}
			ui.Box().Key("card-photo-page").Style(style.Position(style.Absolute), style.Width(style.Fill), style.Height(style.Fill), photoStage).Children(func() {
				a.photoPage(v, stageSize)
			})
		})
	})
}

// pageKind tells which page the card shows. A photo's tile is the one the
// image page came from only in the page that showed it: another page shows
// other tiles, and moving between them does not fly a photo over the card's
// header.
func (a *app) pageKind() cardPage {
	switch {
	case a.main.similar != nil:
		return cardPageSimilar
	case a.main.results.open:
		return cardPageSearch
	case a.pickingForAlbum():
		return cardPagePick
	}
	return cardPageSection
}

// sectionPage shows what the card's stage holds besides the image page: the
// results of the search, the album picker, the photos similar to the one the
// image page shows, or the section itself.
func (a *app) sectionPage() {
	ui.DynamicOn(func() cardPage {
		a.rev.Get()
		return a.pageKind()
	}, func(page cardPage) {
		switch page {
		case cardPageSearch:
			a.searchPage()
		case cardPagePick:
			a.albumPickPage()
		case cardPageSimilar:
			a.similarPage()
		default:
			a.sectionBody()
		}
	})
}

// sectionBodyKey tells which page the card's section shows: the section and
// album shown, and how its load went.
type sectionBodyKey struct {
	section section
	album   bool
	state   uint8
}

// sectionBody shows the section the sidebar names.
func (a *app) sectionBody() {
	ui.DynamicOn(func() sectionBodyKey {
		a.rev.Get()
		k := sectionBodyKey{section: a.main.section, album: a.main.albumOpen != nil}
		if k.section == sectionExplore {
			return k
		}
		f := a.main.current()
		switch {
		case f.err != nil:
			k.state = 1
		case !f.loaded && !f.loading:
			k.state = 2
		case !f.loaded:
			k.state = 3
		case k.section == sectionAlbums && !k.album:
			if len(f.albums) == 0 {
				k.state = 4
			}
		default:
			if len(f.days) == 0 {
				k.state = 4
			}
		}
		return k
	}, func(k sectionBodyKey) {
		if k.section == sectionExplore {
			a.explorePage()
			return
		}
		f := a.main.current()
		switch k.state {
		case 1:
			title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.refreshSection
			if errors.Is(f.err, errSessionExpired) {
				title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
			}
			a.emptyState(errorIcon, title, f.err.Error(), action, fn)
		case 2:
			a.emptyState(photosIcon, locales.EmptyNothing(), "", locales.CommonRefresh(), a.refreshSection)
		case 3:
			a.loadingState()
		case 4:
			if k.section == sectionAlbums && !k.album {
				a.emptyState(albumsIcon, locales.EmptyAlbums(), locales.EmptyAlbumsDetail(), locales.CommonRefresh(), a.refreshSection)
				return
			}
			if k.section == sectionAlbums {
				a.emptyState(albumsIcon, locales.EmptyAlbum(), locales.EmptyAlbumDetail(), locales.CommonRefresh(), a.refreshSection)
				return
			}
			if k.section == sectionTrash {
				a.emptyState(deleteIcon, locales.EmptyTrash(), locales.EmptyTrashDetail(), locales.CommonRefresh(), a.refreshSection)
				return
			}
			title, detail := locales.EmptyPhotos(), locales.EmptyPhotosDetail()
			if k.section == sectionFavorites {
				title, detail = locales.EmptyFavorites(), locales.EmptyFavoritesDetail()
			}
			a.emptyState(favoritesIcon, title, detail, locales.CommonRefresh(), a.refreshSection)
		default:
			if k.section == sectionAlbums && !k.album {
				a.albumsPage(f)
				return
			}
			a.timeline(f)
		}
	})
}

// pickingForAlbum tells that the card shows the page that chooses photos
// for an album, in place of the section.
func (a *app) pickingForAlbum() bool {
	s := &a.main.selection
	return s.on && s.album != nil
}

// cancelAlbumPick leaves the page choosing photos for an album, back to the
// section it opened over.
func (a *app) cancelAlbumPick() {
	a.endSelectShown()
}

// albumPickPage shows the user's timeline to choose the photos an album
// takes: the page stands in place of the section, which stays where it was.
func (a *app) albumPickPage() {
	f := &a.main.photos
	switch {
	case f.err != nil:
		title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.refreshAlbumPick
		if errors.Is(f.err, errSessionExpired) {
			title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
		}
		a.emptyState(errorIcon, title, f.err.Error(), action, fn)
	case !f.loaded && !f.loading, f.loaded && len(f.days) == 0:
		a.emptyState(photosIcon, locales.EmptyPhotos(),
			locales.EmptyPhotosDetail(), locales.CommonRefresh(), a.refreshAlbumPick)
	case !f.loaded:
		a.loadingState()
	default:
		a.timeline(f)
	}
}

// refreshAlbumPick loads the timeline the page chooses photos from again.
func (a *app) refreshAlbumPick() {
	f := &a.main.photos
	if f.loading {
		return
	}
	f.err = nil
	a.loadTimeline(f)
}

// loadingState shows that the section is on its way.
func (a *app) loadingState() {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(10)).Children(func() {
		ui.Spinner().Label(locales.CommonLoading())
		ui.Text(locales.CommonLoadingEllipsis()).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
	})
}

// emptyState centers a message in the card, with an action.
func (a *app) emptyState(icon *ui.SVG, title, detail, action string, fn func()) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(6), style.Padding(24)).Children(func() {
		ui.Box().Style(style.Width(48), style.Height(48), style.Radius(12), style.Background(style.Palette.SurfaceHover), style.Align(style.Center), style.Justify(style.Center), style.Margin(0, 0, 8, 0)).Children(func() {
			ui.Icon(icon).Style(style.Width(22), style.Height(22), style.TextColor(style.Palette.TextMuted))
		})
		ui.Text(title).Style(style.FontSize(17), style.FontWeight(600))
		if detail != "" {
			ui.Text(detail).Style(style.FontSize(12.5), style.TextColor(style.Palette.TextMuted), style.MaxWidth(400), style.TextAlign(style.Center))
		}
		ui.Box().Style(style.Height(6))
		ui.PrimaryButton(action).OnClick(fn)
	})
}

// timelineRow is a row of the timeline's list: a day's heading, or a row
// of its photos. n is how many photos the day showed as the row was laid
// out, and cols how many fit across.
type timelineRow struct {
	day   *timelineDay
	index int
	row   int
	n     int
	cols  int
	key   timelineRowKey
}

// timeline shows the section's days: a heading a day, its photos under it
// in rows the card fits, and the heading held at the top as they scroll
// under it. A day loads as its heading comes into view.
func (a *app) timeline(f *feed) {
	// The list is made anew as the image page opens over the section: the
	// scroll state outlives it, and puts it back where it showed.
	if f.scroll == nil {
		f.scroll = ui.NewScrollState()
	}
	// The rows are a memo: a state change that leaves them as they are,
	// as each thumbnail loading does, must not make the list take them
	// anew. A list made anew forgets the heights it measured, and a wheel
	// in that frame scrolls by estimates far from them.
	rows := ui.NewMemoFunc(func() []timelineRow {
		a.rev.Get()
		cols := a.timelineCols()
		out := make([]timelineRow, 0, len(f.days)*2)
		for i, d := range f.days {
			n := d.count
			if d.loaded {
				n = len(d.photos)
			}
			out = append(out, timelineRow{day: d, index: i, n: n, cols: cols, key: timelineRowKey{day: d.key}})
			for k := 1; k <= (n+cols-1)/cols; k++ {
				out = append(out, timelineRow{day: d, index: i, row: k, n: n, cols: cols, key: timelineRowKey{day: d.key, row: k}})
			}
		}
		return out
	}, slices.Equal)
	// The bar of the selection floats over the list's end: while it shows,
	// the list keeps room beneath its last row to scroll clear of it.
	bottom := func() float32 {
		a.rev.Get()
		if a.main.selection.on {
			return 12 + selectionBarH + 16
		}
		return 12
	}
	list := ui.List(rows, func(r timelineRow) timelineRowKey { return r.key }, func(r timelineRow, lr ui.ListRow) {
		d := r.day
		if r.row == 0 {
			a.dayHeading(f, r.index, d)
			return
		}
		from := (r.row - 1) * r.cols
		to := min(from+r.cols, r.n)
		ui.Box().Style(style.Columns(style.Repeat(r.cols, style.Fr(1))), style.Gap(photoGap), style.Margin(0, 0, photoGap, 0)).Children(func() {
			for j := from; j < to; j++ {
				a.photoTile(f, r.index, d, j, r.cols)
			}
		})
	}).Header(func(r timelineRow) bool {
		return r.row == 0
	}).EstimatedRowHeight(photoTileH + photoGap)
	list.Style(style.Grow(1), style.Dynamic(func() style.Attr {
		// No padding at the top: a scroll container clips to its padding box,
		// so rows scrolled above the content box would paint in a top
		// padding strip, above the heading pinned at the content box's top.
		return style.Padding(0, 12, bottom(), 12)
	})).TrackScroll(f.scroll)
	// The album page the image page's details opened scrolls to the photo it
	// opened for once its row shows, into the middle of the list, and lights
	// it up against the rest of the window. The list scrolls to the row by
	// index, measuring the rows above it rather than estimating them, which
	// lands it wherever the page had scrolled to before.
	ui.Watch(func() int {
		a.rev.Get()
		return a.albumRevealRow(f)
	}, func(row, prev int) {
		if row < 0 {
			return
		}
		list.ScrollTo(row, style.Center)
		r := a.main.albumReveal
		if r == nil {
			return
		}
		r.located = true
		a.changed()
		// The spotlight goes out by itself, and the reveal with it.
		ui.Current().After(albumSpotlightLife, func() {
			if a.main.albumReveal != r || !r.located {
				return
			}
			r.located = false
			r.done = true
			a.changed()
		})
	})
	// MyGo's keys page a list at once, with no glide; the section's pages
	// go as the wheel does. A window shortcut yields to what the focus
	// takes, and a dialog's layer above holds it.
	size := list.Size()
	ui.Shortcut(0, ui.KeyPageDown, func() { a.pageScroll(f, size, 1) })
	ui.Shortcut(0, ui.KeyPageUp, func() { a.pageScroll(f, size, -1) })
}

// pageScroll glides the feed's list by a page, dir telling the way. As
// MyGo's keys page, a page keeps a line of the last one in view, which
// size, the list's box, measures.
func (a *app) pageScroll(f *feed, size ui.Reader[ui.Size], dir float32) {
	h := size.Get().Height
	if h <= 0 {
		return
	}
	y := f.scroll.Y()
	if f.scroll.Scrolling() {
		// Pressed again mid-glide, the next page goes on from where the
		// glide is heading, not from where it has got to.
		y = f.pageAt
	}
	y = max(0, min(y+dir*max(h-40, h/2), f.scroll.MaxY()))
	f.pageAt = y
	f.scroll.ScrollTo(0, y, ui.Smooth)
}

// searchPage shows the results of the header's search: a grid of what
// matched, more pages coming as it scrolls to its end. What it shows follows
// the state of the results as they load: the page is made once, when the
// search opens, and stays the search's while its pages land.
func (a *app) searchPage() {
	r := &a.main.results
	f := &r.feed
	failed := func() bool { a.rev.Get(); return f.err != nil }
	loaded := func() bool { a.rev.Get(); return f.loaded }
	empty := func() bool {
		a.rev.Get()
		return len(f.days) == 0 || len(f.days[0].photos) == 0
	}
	ui.Show(failed, func() {
		title, action, fn := locales.SearchFailed(), locales.CommonRetry(), a.refreshSearch
		if errors.Is(f.err, errSessionExpired) {
			title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
		}
		a.emptyState(errorIcon, title, f.err.Error(), action, fn)
	}, func() {
		ui.Show(loaded, func() {
			ui.Show(empty, func() {
				a.emptyState(searchIcon, locales.CommonNoResults(), locales.SearchNoResultsDetail(), locales.AppBack(), a.closeSearch)
			}, func() {
				a.searchGrid(f)
			})
		}, func() {
			a.loadingState()
		})
	})
}

// searchRow is a row of the results' list: a row of the grid, or the footer
// of the pages still to come. cols tells the width it was laid out for.
type searchRow struct {
	row  int
	cols int
}

// searchGrid shows the results in the rows the card fits, with a footer for
// the pages still to come.
func (a *app) searchGrid(f *feed) {
	// As the timeline's: the list goes as the image page opens over it, and
	// the state brings it back where it showed.
	if f.scroll == nil {
		f.scroll = ui.NewScrollState()
	}
	rows := func() []searchRow {
		a.rev.Get()
		cols := a.timelineCols()
		n := len(f.days[0].photos)
		out := make([]searchRow, (n+cols-1)/cols)
		for i := range out {
			out[i] = searchRow{row: i, cols: cols}
		}
		r := &a.main.results
		if r.nextPage > 0 || r.more || r.moreErr != nil {
			out = append(out, searchRow{row: -1, cols: cols})
		}
		return out
	}
	list := ui.List(rows, func(r searchRow) searchRow { return r }, func(r searchRow, _ ui.ListRow) {
		if r.row < 0 {
			a.searchFooter()
			return
		}
		d := f.days[0]
		from := r.row * r.cols
		to := min(from+r.cols, len(d.photos))
		ui.Box().Style(style.Columns(style.Repeat(r.cols, style.Fr(1))), style.Gap(photoGap), style.Margin(0, 0, photoGap, 0)).Children(func() {
			for j := from; j < to; j++ {
				a.photoTile(f, 0, d, j, r.cols)
			}
		})
	})
	list.EndReached(func(int) { a.loadSearchMoreIfNeeded() })
	list.Style(style.Grow(1), style.Padding(12))
	list.TrackScroll(f.scroll)
}

// searchFooter is the last row of the results: a page on its way, or one
// that failed and asks for another try.
func (a *app) searchFooter() {
	r := &a.main.results

	row := ui.Row().Style(style.Height(40), style.Align(style.Center), style.Justify(style.Center), style.Gap(8))
	row.Children(func() {
		ui.Show(func() bool {
			a.rev.Get()
			return r.moreErr != nil
		}, func() {
			ui.Text(locales.LoadMoreFailed()).Style(style.FontSize(11.5), style.TextColor(style.Palette.Danger))
		}, func() {
			ui.Show(func() bool {
				a.rev.Get()
				return r.more
			}, func() {
				ui.Spinner().Style(style.Width(14), style.Height(14)).Label(locales.CommonLoadingMore())
				ui.Text(locales.CommonLoadingMoreEllipsis()).Style(style.FontSize(11.5), style.TextColor(style.Palette.TextMuted))
			})
		})
	})
	row.OnClick(func() {
		if r.moreErr == nil {
			return
		}
		r.moreErr = nil
		a.loadSearchPage(r.nextPage)
		a.changed()
	})
}

// loadSearchMoreIfNeeded loads the page after the results as the list shows
// their end, until it has more than the card or the server has no more.
func (a *app) loadSearchMoreIfNeeded() {
	r := &a.main.results
	if !r.feed.loaded || r.nextPage == 0 || r.more || r.moreErr != nil {
		return
	}
	a.loadSearchPage(r.nextPage)
}

// similarRow is a row of the similar photos' list: a row of the grid, or the
// footer of the pages still to come.
type similarRow struct {
	row  int
	cols int
}

// similarPage shows the photos Immich finds like the one the image page
// shows: a grid of them, more pages coming as it scrolls to its end.
func (a *app) similarPage() {
	s := a.main.similar
	if s == nil {
		return
	}
	// Escape returns to the page the similar photos were opened from, as
	// the header's back button does.
	ui.Overlay(func() {
		ui.Box().OverlayShortcut(0, ui.KeyEscape, func() { a.closeSimilar() })
	})
	f := &s.feed
	failed := func() bool { a.rev.Get(); return f.err != nil }
	loaded := func() bool { a.rev.Get(); return f.loaded }
	empty := func() bool {
		a.rev.Get()
		return len(f.days) == 0 || len(f.days[0].photos) == 0
	}
	ui.Show(failed, func() {
		title, action, fn := locales.SimilarFailed(), locales.CommonRetry(), a.refreshSimilar
		if errors.Is(f.err, errSessionExpired) {
			title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
		}
		a.emptyState(errorIcon, title, f.err.Error(), action, fn)
	}, func() {
		ui.Show(loaded, func() {
			ui.Show(empty, func() {
				a.emptyState(similarIcon, locales.CommonNoResults(), locales.SimilarNoResultsDetail(), locales.AppBackPhoto(), a.closeSimilar)
			}, func() {
				a.similarGrid(f)
			})
		}, func() {
			a.loadingState()
		})
	})
}

// similarGrid shows the photos in the rows the card fits, with a footer for
// the pages still to come.
func (a *app) similarGrid(f *feed) {
	// As the timeline's: the list goes as the image page opens over it, and
	// the state brings it back where it showed.
	if f.scroll == nil {
		f.scroll = ui.NewScrollState()
	}
	rows := func() []similarRow {
		a.rev.Get()
		cols := a.timelineCols()
		n := len(f.days[0].photos)
		out := make([]similarRow, (n+cols-1)/cols)
		for i := range out {
			out[i] = similarRow{row: i, cols: cols}
		}
		s := a.main.similar
		if s == nil {
			return nil
		}
		if s.nextPage > 0 || s.more || s.moreErr != nil {
			out = append(out, similarRow{row: -1, cols: cols})
		}
		return out
	}
	list := ui.List(rows, func(r similarRow) similarRow { return r }, func(r similarRow, _ ui.ListRow) {
		if r.row < 0 {
			a.similarFooter()
			return
		}
		d := f.days[0]
		from := r.row * r.cols
		to := min(from+r.cols, len(d.photos))
		ui.Box().Style(style.Columns(style.Repeat(r.cols, style.Fr(1))), style.Gap(photoGap), style.Margin(0, 0, photoGap, 0)).Children(func() {
			for j := from; j < to; j++ {
				a.photoTile(f, 0, d, j, r.cols)
			}
		})
	})
	list.EndReached(func(int) { a.loadSimilarMoreIfNeeded() })
	list.Style(style.Grow(1), style.Padding(12))
	list.TrackScroll(f.scroll)
}

// similarFooter is the last row of the similar photos: a page on its way, or
// one that failed and asks for another try.
func (a *app) similarFooter() {
	s := a.main.similar

	row := ui.Row().Style(style.Height(40), style.Align(style.Center), style.Justify(style.Center), style.Gap(8))
	row.Children(func() {
		ui.Show(func() bool {
			a.rev.Get()
			return s.moreErr != nil
		}, func() {
			ui.Text(locales.LoadMoreFailed()).Style(style.FontSize(11.5), style.TextColor(style.Palette.Danger))
		}, func() {
			ui.Show(func() bool {
				a.rev.Get()
				return s.more
			}, func() {
				ui.Spinner().Style(style.Width(14), style.Height(14)).Label(locales.CommonLoadingMore())
				ui.Text(locales.CommonLoadingMoreEllipsis()).Style(style.FontSize(11.5), style.TextColor(style.Palette.TextMuted))
			})
		})
	})
	row.OnClick(func() {
		if s.moreErr == nil {
			return
		}
		s.moreErr = nil
		a.loadSimilarPage(s.nextPage)
		a.changed()
	})
}

// loadSimilarMoreIfNeeded loads the page after the similar photos as the
// list shows their end, until it has more than the card or the server has no
// more.
func (a *app) loadSimilarMoreIfNeeded() {
	s := a.main.similar
	if s == nil || !s.feed.loaded || s.nextPage == 0 || s.more || s.moreErr != nil {
		return
	}
	a.loadSimilarPage(s.nextPage)
}

// loadSimilarPage loads one page of the photos like the asset off the UI
// thread, the first or the one after those shown, publishing it through
// app.update.
func (a *app) loadSimilarPage(page int) {
	s := a.main.similar
	if s == nil || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	f := &s.feed
	if page <= 1 {
		if f.loading {
			return
		}
		f.loading = true
		f.loaded = false
		f.err = nil
		f.attempt++
	} else {
		if s.more || s.nextPage == 0 {
			return
		}
		s.more = true
		s.moreErr = nil
	}
	attempt := f.attempt
	base, token, id := a.login.serverURL, a.login.user.Token, s.sourceID
	go func() {
		photos, total, next, err := fetchSimilarPage(base, token, id, page)
		a.update(func() {
			if a.main.similar != s || attempt != f.attempt {
				return
			}
			if page <= 1 {
				f.loading = false
				if err != nil {
					f.err = err
					return
				}
				f.loaded = true
				f.days = []*timelineDay{{
					key: "similar", loaded: true, photos: photos, count: len(photos),
				}}
				s.total = total
				s.nextPage = next
				return
			}
			s.more = false
			if err != nil {
				s.moreErr = err
				if errors.Is(err, errSessionExpired) {
					f.err = err
				}
				return
			}
			if len(f.days) == 0 {
				return
			}
			d := f.days[0]
			if appendSearchPhotos(d, photos) == 0 {
				s.nextPage = 0
				return
			}
			d.count = len(d.photos)
			s.total = total
			s.nextPage = next
		})
	}()
}

// refreshSimilar loads the similar photos again, from the first page.
func (a *app) refreshSimilar() {
	s := a.main.similar
	if s == nil || s.feed.loading {
		return
	}
	attempt := s.feed.attempt
	s.feed = feed{attempt: attempt}
	s.total = 0
	s.nextPage = 0
	s.more = false
	s.moreErr = nil
	a.loadSimilarPage(1)
}

// timelineRowKey tells the rows of the timeline apart: the day they show,
// and the row within it.
type timelineRowKey struct {
	day string
	row int
}

// timelineDayRows is how many rows a day takes: its heading, and a row per
// cols photos.
func timelineDayRows(d *timelineDay, cols int) int {
	n := d.count
	if d.loaded {
		n = len(d.photos)
	}
	return 1 + (n+cols-1)/cols
}

// timelineCols is how many photos the card fits across: the window less
// the sidebar, the card's edge and padding, and the list's.
func (a *app) timelineCols() int {
	winW := ui.Current().Size().Get().Width
	p := 1.0
	if a.main.sidebarAnim != nil {
		p = math.Min(math.Max(float64(a.main.sidebarAnim.Get()), 0), 1)
	}
	sideW := math.Round(sidebarWidth * p)
	avail := float64(winW) - sideW - 2*8 - 2 - 2*12
	cols := int((avail + photoGap) / (photoMinW + photoGap))
	return max(cols, 1)
}

// dayHeading heads a day of the timeline: its date and weekday, and what
// it holds. It stays at the top of the list while its day scrolls under
// it, and asks for the day as it comes into view.
func (a *app) dayHeading(f *feed, i int, d *timelineDay) {
	c := ui.Current()
	title, week := bucketTitle(d.key, time.Now())
	if d.placeholder {
		// The month has not split into its days yet: its heading names the
		// month, not the first day of it.
		title, week = bucketMonthTitle(d.bucket, time.Now()), ""
	}
	// A day the timeline shows loads as its heading comes into view, and so
	// does one that kept its photos while its bucket changed, which the
	// count alone already took in. The next frame shows that it is on its
	// way.
	if (!d.loaded || d.reload) && !d.loading && d.err == nil && d.bucket != "" {
		a.loadDay(f, i)
		c.After(0, a.changed)
	}
	h := ui.Row().Style(style.Height(40), style.Align(style.Center), style.Gap(8), style.Background(cardFace))
	h.Children(func() {
		ui.Text(title).Style(style.FontSize(14), style.FontWeight(600))
		ui.Show(week != "", func() {
			ui.Text(week).Style(style.FontSize(11.5), style.TextColor(style.Palette.TextMuted))
		})
		ui.Spacer()
		ui.Text(func() string {
			a.rev.Get()
			switch {
			case d.err != nil:
				return locales.LoadFailedRetry()
			case d.loading && !d.loaded:
				return locales.CommonLoadingEllipsis()
			}
			return locales.CountItems(d.count)
		}).Style(style.FontSize(11.5), style.TextColor(func() style.Color {
			a.rev.Get()
			if d.err != nil {
				return style.Palette.Danger
			}
			return style.Palette.TextMuted
		}))
	})
	h.OnClick(func() {
		if d.err == nil {
			return
		}
		d.err = nil
		// A day that kept its photos while a fresh load failed loads
		// them again.
		d.reload = d.reload || d.loaded
		a.loadDay(f, i)
		a.changed()
	})
}

// photoTile is one photo of the timeline, its thumbnail once it loads, and
// for a video how long it runs. A click opens it on the image page, or,
// while the timeline chooses, takes it into the selection or out of it.
// cols is how many columns the row it stands in fits: the flight between
// the tile and the image page is tied to the grid's columns, its section
// and its page.
func (a *app) photoTile(f *feed, day int, d *timelineDay, j, cols int) {
	s := &a.main.selection
	// Where the tile stands, which the image page it opens takes for its
	// flight: a page or a section changed behind it holds other tiles.
	sec, page := a.main.section, a.pageKind()
	tile := ui.Box().Style(style.Height(photoTileH), style.Radius(8), style.Overflow(style.Clip), style.Background(style.Palette.SurfaceHover))
	var p *photo
	if d.loaded && j < len(d.photos) {
		p = d.photos[j]
	}
	// A press shows at once, rather than when the viewer opens.
	pressed := ui.NewSignal(false)
	if p != nil {
		label := locales.TilePhotoNumber(j + 1)
		if p.Video {
			label = locales.TileVideoNumber(j + 1)
		}
		tile.Label(func() string {
			a.rev.Get()
			if s.on && s.chosen.Has(p.ID) {
				return label + locales.CommonSelectedSuffix()
			}
			return label
		})
		// Only while the timeline chooses is there anything to tell: a
		// plain tile opens the photo, which its click already shows.
		tile.Tooltip(func() string {
			a.rev.Get()
			if s.on {
				return locales.CommonSelect()
			}
			return ""
		})
		tile.Style(style.Cursor(style.CursorPointer))
		// The drag choosing the selection's tiles reads this tile where it
		// shows: its element leaves the window when its row scrolls away.
		a.main.selection.tiles = append(a.main.selection.tiles, selectTile{id: p.ID, feed: f, el: tile})
		// Only what the timeline shows has a thumbnail, and the cache
		// keeps what it shows lately. The tile asks again whenever the
		// state changes, as a load landing does: the loads allowed at
		// once go to the tiles made first, and the others wait for a
		// later frame.
		ui.Effect(func() {
			a.rev.Get()
			if f.source.trashed && a.main.trashDays > 0 {
				a.requestTrashTime(p)
			}
			switch {
			case p.Bm != nil:
				a.thumbs.touch(p)
			case !p.loading && !p.failed:
				a.requestThumbnail(f, p)
			}
		})
		tile.OnPointer(func(ev ui.PointerEvent) {
			if ev.Button != 0 {
				return
			}
			switch ev.Kind {
			case ui.PointerPress:
				pressed.Set(true)
				a.startSelectDrag(f, p, ev)
			case ui.PointerMove:
				// The pressed tile hears the moves of the press, wherever the
				// pointer goes: the drag finds the tiles under it itself.
				a.moveSelectDrag(f, ev)
			case ui.PointerRelease, ui.PointerCancel:
				pressed.Set(false)
				a.endSelectDrag(f, p, tile, ev, ev.Kind == ui.PointerCancel)
			}
		})
	}
	tile.Children(func() {
		ui.Show(func() bool {
			a.rev.Get()
			return p != nil && p.Bm != nil
		}, func() {
			ui.Image(p.Bm).Fit(ui.Cover).Style(style.Width(style.Fill), style.Height(style.Fill), ui.Animate(photoFlight(p.ID, cols, sec, page)))
			if p.Video {
				a.videoBadge(p.Duration)
			} else if p.Live {
				a.livePhotoBadge()
			}
		}, func() {
			icon := photosIcon
			if p != nil {
				if p.Video {
					icon = playIcon
				} else if p.Live {
					icon = livePhotoIcon
				}
			}
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Icon(icon).Style(style.Width(20), style.Height(20), style.TextColor(style.Palette.TextMuted))
			})
		})
		ui.Show(func() bool {
			a.rev.Get()
			return p != nil && p.Favorite && !f.source.favorites
		}, func() {
			a.favoriteBadge()
		})
		ui.Show(func() bool {
			a.rev.Get()
			return p != nil && f.source.trashed && a.trashTimeShown(p.ID)
		}, func() {
			a.trashDaysBadge(p.ID)
		})
		ui.Show(func() bool {
			a.rev.Get()
			return p != nil && a.albumPhotoSpotlit(f, p.ID)
		}, func() {
			a.albumSpotlight(tile)
		})
		ui.Show(func() bool {
			a.rev.Get()
			return s.on && p != nil
		}, func() {
			a.photoSelectMark(p.ID)
		})
		ui.Show(pressed.Get, func() {
			// Last, so that the marks beside it keep their places, and out
			// of the pointer's way, so that the tile keeps the click.
			ui.Box().Style(style.Position(style.Absolute), style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGBA(0, 0, 0, 0.10))).IgnoreInput(true)
		})
	})
	tile.OnClick(func() {
		if p == nil {
			return
		}
		if s.on {
			// A drag that ended on the tile chose it already.
			if s.dragClick == p.ID {
				s.dragClick = ""
				return
			}
			s.chosen.Toggle(p.ID)
			a.changed()
			return
		}
		a.openPhoto(f, day, j, cols, sec, page)
	})
}

// photoSelectMark marks a tile of the timeline's selection: an empty circle
// on every tile, and over the chosen ones a check that springs up, and a
// veil that dims the photo.
func (a *app) photoSelectMark(id string) {
	s := &a.main.selection
	ui.Box().Key("select-dot").Style(style.Position(style.Absolute), style.Left(6), style.Top(6), style.Width(20), style.Height(20), style.Radius(10), style.Background(style.RGBA(0, 0, 0, 0.3)), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.85))).
		IgnoreInput(true)
	ui.Show(func() bool {
		a.rev.Get()
		return s.on && s.chosen.Has(id)
	}, func() {
		ui.Box().Key("select-veil").Style(style.Position(style.Absolute), style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGBA(0, 0, 0, 0.18)), selectVeil).IgnoreInput(true)
		mark := ui.Box().Key("select-check").Style(style.Position(style.Absolute), style.Left(6), style.Top(6), style.Width(20), style.Height(20), style.Radius(10), style.Background(style.Palette.
			Accent), style.Align(style.Center), style.Justify(style.Center), selectCheck).IgnoreInput(true)
		mark.Children(func() {
			ui.Icon(checkIcon).Style(style.Width(11), style.Height(11), style.TextColor(style.Palette.AccentText))
		})
	})
}

// albumSpotlightLife is how long the album page keeps the spotlight on the
// photo the image page's details opened it for, before it fades away.
const albumSpotlightLife = 2600 * time.Millisecond

// albumPhotoSpotlit tells that the tile is the photo the image page's
// details opened the album for, which the spotlight lights up.
func (a *app) albumPhotoSpotlit(f *feed, id string) bool {
	r := a.main.albumReveal
	return r != nil && r.located && !r.done && r.asset == id && f == &a.main.albumFeed
}

// albumSpotlight dims the window around a tile of the album page and rings
// it in the accent color, so that the place the image page's details opened
// the album for shows among the rest. It goes out by itself.
func (a *app) albumSpotlight(tile ui.Element) {
	ui.Overlay(func() {
		ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Top(0),
			style.Width(style.Fill), style.Height(style.Fill)).
			Material(&albumSpotlightPaint{tile: tile}).IgnoreInput(true)
	})
}

// albumSpotlightPaint paints the album page's spotlight: the window dimmed but
// for the tile, which a ring in the accent color outlines, pulsing, until
// the light fades out with albumSpotlightLife.
type albumSpotlightPaint struct {
	tile  ui.Element
	start time.Time
}

func (m *albumSpotlightPaint) PaintMaterial(p *ui.Painter, box ui.Rect, _ [4]float32) {
	now := p.Now()
	if m.start.IsZero() {
		m.start = now
	}
	elapsed := max(now.Sub(m.start), 0)
	if elapsed >= albumSpotlightLife {
		return
	}
	fade := float32(1)
	if rem := albumSpotlightLife - elapsed; rem < 400*time.Millisecond {
		fade = float32(rem) / float32(400*time.Millisecond)
	}
	dim := style.RGBA(0, 0, 0, 0.42*fade)
	hole := m.tile.Bounds()
	if hole.W <= 0 || hole.H <= 0 {
		// Not laid out yet: dim it all, and punch the hole next frame.
		p.Fill(box, dim, 0)
		p.RepaintNext()
		return
	}
	// Dim the window but for the tile, whose rounded corners the hole
	// follows: the two subpaths, filled evenly, leave it out.
	var spot ui.Path
	spot.MoveTo(box.X, box.Y).LineTo(box.X+box.W, box.Y).
		LineTo(box.X+box.W, box.Y+box.H).LineTo(box.X, box.Y+box.H).Close()
	{
		const radius = 8
		x, y, w, h := hole.X, hole.Y, hole.W, hole.H
		spot.MoveTo(x+radius, y).LineTo(x+w-radius, y).QuadTo(x+w, y, x+w, y+radius).
			LineTo(x+w, y+h-radius).QuadTo(x+w, y+h, x+w-radius, y+h).
			LineTo(x+radius, y+h).QuadTo(x, y+h, x, y+h-radius).
			LineTo(x, y+radius).QuadTo(x, y, x+radius, y).Close()
	}
	p.FillPath(spot.FillRule(ui.EvenOdd), dim)
	// The ring pulses in the accent color, a soft halo around it; it holds
	// still where the desktop asks for less motion.
	phase := float32(1)
	if !p.ReduceMotion() {
		phase = 0.5 + 0.5*float32(math.Sin(float64(elapsed)/float64(800*time.Millisecond)*2*math.Pi))
	}
	accent := p.Theme().Accent
	p.Shadow(hole, 8, 0, 0, 10+10*phase, 3, accent.Alpha(0.18*fade))
	p.Border(hole, accent.Alpha((0.45+0.55*phase)*fade), 2+2*phase, 8)
	p.RepaintNext()
}

// favoriteBadge marks a favorite's tile as one; the favorites page leaves
// it out, where every tile is a favorite's.
func (a *app) favoriteBadge() {
	ui.Box().Style(style.Position(style.Absolute), style.Right(6), style.Top(6), style.Width(20), style.Height(20), style.Radius(10), style.Background(style.RGBA(0, 0, 0, 0.55)), style.Align(style.Center), style.Justify(style.Center)).Label(locales.CommonFavorited()).Children(func() {
		ui.Icon(favoritesOnIcon).Style(style.Width(12), style.Height(12), style.TextColor(style.Hex("#ffffff")))
	})
}

// trashTimeShown tells that a tile of the trash can count down: the server's
// days are known, and so is when its trash took the asset.
func (a *app) trashTimeShown(id string) bool {
	if a.main.trashDays <= 0 {
		return false
	}
	at, ok := a.main.trashAt[id]
	return ok && !at.IsZero()
}

// trashDaysText is the countdown a tile of the trash shows: the days the
// server keeps the asset before deleting it for good.
func (a *app) trashDaysText(id string) string {
	at, ok := a.main.trashAt[id]
	if !ok || at.IsZero() {
		return ""
	}
	return locales.TrashDaysLeft(trashDaysLeft(a.main.trashDays, at, time.Now()))
}

// trashDaysBadge marks a tile of the trash with the days it has left before
// the server deletes it for good.
func (a *app) trashDaysBadge(id string) {
	ui.Row().Style(style.Position(style.Absolute), style.Right(6), style.Bottom(6), style.Height(20), style.Padding(0, 6), style.Gap(4), style.Radius(10), style.Background(style.RGBA(0, 0, 0, 0.55)), style.Align(style.Center)).Children(func() {
		ui.Icon(clockIcon).Style(style.Width(10), style.Height(10), style.TextColor(style.Hex("#ffffff")))
		ui.Text(func() string {
			a.rev.Get()
			return a.trashDaysText(id)
		}).Style(style.FontSize(10.5), style.TextColor(style.Hex("#ffffff")))
	})
}

// videoBadge marks a video tile, and how long it runs.
func (a *app) videoBadge(ms int) {
	ui.Row().Style(style.Position(style.Absolute), style.Left(6), style.Bottom(6), style.Height(20), style.Padding(0, 6), style.Gap(4), style.Radius(10), style.Background(style.RGBA(0, 0, 0, 0.55)), style.Align(style.Center)).Children(func() {
		ui.Icon(playIcon).Style(style.Width(9), style.Height(9), style.TextColor(style.Hex("#ffffff")))
		if ms > 0 {
			ui.Text(durationLabel(ms)).Style(style.FontSize(10.5), style.TextColor(style.Hex("#ffffff")))
		}
	})
}

// livePhotoBadge marks a live photo's tile: a still the server keeps a
// video of, as the image page tells.
func (a *app) livePhotoBadge() {
	ui.Box().Style(style.Position(style.Absolute), style.Left(6), style.Bottom(6), style.Width(20), style.Height(20), style.Radius(10), style.Background(style.RGBA(0, 0, 0, 0.55)), style.Align(style.Center), style.Justify(style.Center)).Label(locales.CommonLivePhoto()).Children(func() {
		ui.Icon(livePhotoIcon).Style(style.Width(13), style.Height(13), style.TextColor(style.Hex("#ffffff")))
	})
}

// beginSelect starts choosing the assets of the timeline shown.
func (a *app) beginSelect() {
	if !a.timelineShown() {
		return
	}
	s := &a.main.selection
	a.pruneSelectTiles()
	s.on = true
	s.feed = a.main.current()
	s.album = nil
	s.chosen.Clear()
	s.busy, s.action = false, ""
	s.albumPick.Set(false)
	s.trashDelete.Set(false)
	a.changed()
}

// selectionInAlbum tells that the selection chooses what an open album's
// page shows, whose photos can leave the album.
func (a *app) selectionInAlbum() bool {
	return a.main.albumOpen != nil && a.main.selection.feed == &a.main.albumFeed
}

// selectionInTrash tells that the selection chooses the assets of the
// server's trash, which the bar restores or deletes for good.
func (a *app) selectionInTrash() bool {
	return a.main.selection.feed == &a.main.trash
}

// endSelect leaves choosing, and takes the marks away. A request already on
// its way goes on, and applies what it changes; it just no longer closes a
// choice that began after it.
func (a *app) endSelect() {
	s := &a.main.selection
	s.seq++
	s.on, s.busy, s.action = false, false, ""
	s.chosen.Clear()
	s.feed = nil
	s.album = nil
	s.drag, s.dragClick = nil, ""
	s.albumPick.Set(false)
	s.trashDelete.Set(false)
	a.changed()
}

// endSelectShown leaves choosing, and loads the section again if the server
// told of changes while the choice kept it from loading.
func (a *app) endSelectShown() {
	a.endSelect()
	a.reloadShown()
}

// startSelectDrag begins the drag choosing the timeline's tiles, from the
// photo the pointer pressed. The press still toggles the photo as a click
// unless the pointer moves, which moveSelectDrag follows.
func (a *app) startSelectDrag(f *feed, p *photo, ev ui.PointerEvent) {
	s := &a.main.selection
	s.dragClick = ""
	if !s.on || p == nil || s.feed != f {
		s.drag = nil
		return
	}
	s.drag = &selectDrag{feed: f, anchor: p.ID, start: ev.Window, at: ev.Window}
}

// moveSelectDrag follows the pointer dragging over the timeline, choosing
// the photos from the one pressed to the one under it, once it went past the
// slop that tells a drag from a click.
func (a *app) moveSelectDrag(f *feed, ev ui.PointerEvent) {
	s := &a.main.selection
	d := s.drag
	if d == nil || d.feed != f {
		return
	}
	if !d.moved {
		dx, dy := ev.Window.X-d.start.X, ev.Window.Y-d.start.Y
		if dx*dx+dy*dy < selectDragSlop*selectDragSlop {
			return
		}
		d.moved = true
	}
	d.at = ev.Window
	a.selectDragTo(d)
}

// endSelectDrag ends a drag choosing the timeline's tiles. A drag that moved
// and ended on the tile it pressed keeps its click from toggling the photo:
// the drag chose it already.
func (a *app) endSelectDrag(f *feed, p *photo, tile ui.Element, ev ui.PointerEvent, canceled bool) {
	s := &a.main.selection
	d := s.drag
	if d == nil || d.feed != f {
		return
	}
	s.drag = nil
	if canceled || !d.moved || p == nil || p.ID != d.anchor {
		return
	}
	if tile.Bounds().Contains(ev.Window) {
		s.dragClick = d.anchor
	}
}

// selectDragTo chooses the photos from the drag's anchor to the one under
// the pointer, in the order the timeline shows them, and gives back the ones
// the drag chose before but the range no longer holds.
func (a *app) selectDragTo(d *selectDrag) {
	s := &a.main.selection
	id := a.selectTileAt(d.feed, d.at)
	if id == "" || id == d.hit {
		return
	}
	var photos []*photo
	for _, day := range d.feed.days {
		if day.loaded {
			photos = append(photos, day.photos...)
		}
	}
	from, to := -1, -1
	for i, p := range photos {
		if p.ID == d.anchor {
			from = i
		}
		if p.ID == id {
			to = i
		}
	}
	if from < 0 || to < 0 {
		return
	}
	d.hit = id
	if from > to {
		from, to = to, from
	}
	in := make(map[string]struct{}, to-from+1)
	for i := from; i <= to; i++ {
		in[photos[i].ID] = struct{}{}
	}
	changed := false
	prev := d.span
	d.span = nil
	for _, pid := range prev {
		if _, ok := in[pid]; !ok && s.chosen.Set(pid, false) {
			changed = true
		}
	}
	for i := from; i <= to; i++ {
		pid := photos[i].ID
		d.span = append(d.span, pid)
		if s.chosen.Set(pid, true) {
			changed = true
		}
	}
	if changed {
		a.changed()
	}
}

// selectTileAt is the photo the timeline shows under p, the window's point,
// as a drag reads it: the last built of the tiles holding it, and none while
// the point is between tiles.
func (a *app) selectTileAt(f *feed, p ui.Point) string {
	s := &a.main.selection
	live := s.tiles[:0]
	id := ""
	for _, t := range s.tiles {
		if !t.el.Valid() {
			continue
		}
		live = append(live, t)
		if t.feed == f && t.el.Bounds().Contains(p) {
			id = t.id
		}
	}
	s.tiles = live
	return id
}

// pruneSelectTiles drops the tiles that left the window, which a drag would
// not find anyway, so that the ones built over a long browsing do not pile
// up.
func (a *app) pruneSelectTiles() {
	s := &a.main.selection
	live := s.tiles[:0]
	for _, t := range s.tiles {
		if t.el.Valid() {
			live = append(live, t)
		}
	}
	s.tiles = live
}

// chosenPhotos are the photos of the timeline that the selection holds.
func (a *app) chosenPhotos() []*photo {
	s := &a.main.selection
	if s.feed == nil {
		return nil
	}
	out := make([]*photo, 0, s.chosen.Len())
	for _, d := range s.feed.days {
		for _, p := range d.photos {
			if s.chosen.Has(p.ID) {
				out = append(out, p)
			}
		}
	}
	return out
}

// allChosenFavorite tells that every chosen asset has the favorite mark,
// which makes the bar's button take it away instead.
func (a *app) allChosenFavorite() bool {
	photos := a.chosenPhotos()
	if len(photos) == 0 || len(photos) != a.main.selection.chosen.Len() {
		return false
	}
	for _, p := range photos {
		if !p.Favorite {
			return false
		}
	}
	return true
}

// chosenAssets are the IDs the selection holds, and the same as a set.
func chosenAssets(s *selectState) ([]string, map[string]struct{}) {
	ids := make([]string, 0, s.chosen.Len())
	set := make(map[string]struct{}, s.chosen.Len())
	for _, id := range s.chosen.Keys() {
		ids = append(ids, id)
		set[id] = struct{}{}
	}
	return ids, set
}

// dropPhotos takes the assets out of the loaded days of a feed, and the
// days they leave empty, telling how many it took out.
func dropPhotos(f *feed, ids map[string]struct{}) int {
	if f == nil {
		return 0
	}
	dropped := 0
	days := f.days[:0]
	for _, d := range f.days {
		if d.loaded {
			before := len(d.photos)
			d.photos = slices.DeleteFunc(d.photos, func(p *photo) bool {
				_, ok := ids[p.ID]
				return ok
			})
			dropped += before - len(d.photos)
			d.count = len(d.photos)
			if len(d.photos) == 0 {
				continue
			}
		}
		days = append(days, d)
	}
	f.days = days
	return dropped
}

// dropPhotosEverywhere takes the assets out of every timeline loaded, so
// that a section opened after the change does not show them.
func (a *app) dropPhotosEverywhere(ids map[string]struct{}) {
	dropPhotos(&a.main.photos, ids)
	dropPhotos(&a.main.favorites, ids)
	dropPhotos(&a.main.albumFeed, ids)
	dropPhotos(&a.main.results.feed, ids)
	if s := a.main.similar; s != nil {
		if n := dropPhotos(&s.feed, ids); n > 0 && s.total > 0 {
			s.total -= min(n, s.total)
		}
	}
}

// markFavorites sets the favorite mark on the assets of a selection in
// every timeline loaded, which holds its own copy of them.
func (a *app) markFavorites(ids map[string]struct{}, favorite bool) {
	feeds := [...]*feed{
		&a.main.photos, &a.main.favorites, &a.main.albumFeed, &a.main.results.feed,
	}
	for _, f := range feeds {
		for _, d := range f.days {
			for _, p := range d.photos {
				if _, ok := ids[p.ID]; ok {
					p.Favorite = favorite
				}
			}
		}
	}
}

// selectBar is the bar of the timeline's selection, floating over the
// bottom of the card, and the dialogs its actions open. It is built at the
// card's level, so that it stays over the list as the list scrolls.
func (a *app) selectBar() {
	// The view is built once, while nothing is chosen: the bar comes and
	// goes with the selection, as a binding, rather than being left out.
	ui.Show(func() bool {
		a.rev.Get()
		return a.main.selection.on
	}, func() {
		// Escape leaves the selection, and Delete moves the chosen assets to
		// the trash at once, or deletes those of the trash for good after
		// asking, unless a dialog or a focused field handles the key first.
		ui.Overlay(func() {
			keys := ui.Box()
			keys.OverlayShortcut(0, ui.KeyEscape, func() {
				a.endSelectShown()
			})
			keys.OverlayShortcut(0, ui.KeyDelete, func() {
				a.deleteChosen()
			})
		})
		a.selectionBar()
		a.selectionDialogs()
	})
}

// selectionBar draws the floating bar: how many assets are chosen, and the
// actions that take them all, on Liquid Glass as the albums' menus.
func (a *app) selectionBar() {
	s := &a.main.selection
	// The glass lights its own rim but casts no shadow: over the photos,
	// the shade gives it the depth it needs.
	//
	// It rises from the card's edge and fades in as it comes, and sinks
	// and fades out as it goes. It comes in without a blur, as the albums'
	// menus do: MyGo paints a blurred element into a layer of its own,
	// where the glass would read an empty backdrop and show as an opaque
	// pane until the blur ends.
	// Only where the bar is animates: its size shows at once, as the count
	// and the buttons' words change it. Animating the size lays the content
	// out at each width on the way, and the count, a fraction short of its
	// words while the box grows, wraps to two lines and back.
	bar := ui.Row().Key("select-bar").Style(style.Position(style.Absolute), style.Bottom(16), style.Left(style.Percent(50)),
		style.Height(selectionBarH), style.Padding(6, 8), style.Gap(2), style.Radius(selectionBarH/2), style.Align(style.Center),
		style.TranslatePercent(-50, 0),
		style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: selectionShade}),
		style.Enter(style.Y(20), style.Opacity(0)),
		style.Exit(style.Y(20), style.Opacity(0)),
		ui.Animate(&ui.Transition{Animation: selectBarMotion, Pose: true})).
		Material(glass.Glass{})
	bar.Children(func() {
		ui.Show(func() bool {
			a.rev.Get()
			return s.busy
		}, func() {
			ui.Spinner().Style(style.Width(14), style.Height(14)).Label(s.action)
		})
		ui.Text(func() string {
			return locales.CountSelected(s.chosen.Len())
		}).Style(style.FontSize(12.5), style.FontWeight(600), style.Padding(0, 6), style.SingleLine(true), style.TextColor(func() style.Color {
			if s.chosen.Len() > 0 {
				return style.Palette.Accent
			}
			return style.Palette.TextMuted
		}))
		ui.Box().Style(style.Width(1), style.Height(18), style.Background(style.Palette.Text.Alpha(0.16)))
		if s.album != nil {
			// The page that chooses for an album acts on nothing but adding
			// to it, which names the album.
			a.selectionAction(func() *ui.SVG { return addPhotosIcon }, func() string {
				return albumPickLabel(s.album.Name)
			}, false, func() bool {
				a.rev.Get()
				return s.chosen.Len() == 0 || s.busy
			}, func() { a.addChosenToAlbum(s.album) })
			return
		}
		disabled := func() bool {
			a.rev.Get()
			return s.chosen.Len() == 0 || s.busy
		}
		if a.selectionInTrash() {
			// The trash restores its assets, or deletes them for good after
			// an alert asks.
			a.selectionAction(func() *ui.SVG { return restoreTrashIcon }, func() string {
				return locales.TrashRestore()
			}, false, disabled, a.restoreChosen)
			a.selectionAction(func() *ui.SVG { return deleteIcon }, func() string {
				return locales.DeletePermanently()
			}, true, disabled, a.deleteChosen)
			return
		}
		a.selectionAction(func() *ui.SVG {
			if a.allChosenFavorite() {
				return favoritesOnIcon
			}
			return favoritesIcon
		}, func() string {
			if a.allChosenFavorite() {
				return locales.CommonUnfavorite()
			}
			return locales.CommonFavorite()
		}, false, disabled, a.setChosenFavorite)
		a.selectionAction(func() *ui.SVG { return addPhotosIcon }, func() string {
			return locales.SelectionAddToAlbum()
		}, false, disabled, a.openAlbumPick)
		if a.selectionInAlbum() {
			// The photos of an album's page can leave that album, which
			// keeps them on the server.
			a.selectionAction(func() *ui.SVG { return minusPhotosIcon }, func() string {
				return locales.SelectionRemoveFromAlbum()
			}, false, disabled, a.removeChosenFromAlbum)
		}
		a.selectionAction(func() *ui.SVG { return deleteIcon }, func() string {
			return locales.SelectionTrash()
		}, true, disabled, a.trashChosen)
	})
}

// albumPickLabel words the add of the page that chooses photos for an
// album: its name, short enough for the bar.
func albumPickLabel(name string) string {
	if r := []rune(name); len(r) > 12 {
		name = string(r[:12]) + "…"
	}
	return locales.AlbumAddTo(name)
}

// selectionAction is a button of the bar: its glyph and its words on the
// glass, quiet until the pointer comes, and in the warning's color for the
// one that removes. The glyph, the words and whether it acts follow the
// selection as they change.
func (a *app) selectionAction(icon func() *ui.SVG, label func() string, danger bool, disabled func() bool, fn func()) {
	_, _, _, hover, press := glassControlFaces()
	b := ui.ButtonBase().Style(style.Height(32), style.Padding(0, 10), style.Gap(6), style.Radius(16), style.Align(style.Center),
		style.Hover(style.Background(hover)), style.Pressed(style.Background(press))).
		Label(label).Tooltip(label).Disabled(disabled)
	ink := style.Palette.Text.Alpha(0.86)
	if danger {
		ink = style.Palette.Danger
	}
	b.Children(func() {
		ui.Icon(icon).Style(style.Width(14), style.Height(14), style.TextColor(ink))
		ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(ink), style.SingleLine(true))
	})
	b.OnClick(func() {
		fn()
	})
}

// selectionDialogs shows what the bar's actions ask: the albums the chosen
// assets can be added to, and whether the trash deletes them for good.
func (a *app) selectionDialogs() {
	s := &a.main.selection
	ui.AlertDialog(s.trashDelete, func() string {
		a.rev.Get()
		return locales.TrashDeleteTitle(s.chosen.Len())
	}, locales.TrashDeleteDetail(),
		ui.AlertButton{Label: locales.CommonCancel()},
		ui.AlertButton{Label: locales.DeletePermanently(), Destructive: true, OnClick: a.deleteChosenPermanently})
	ui.Dialog(s.albumPick, func(panel ui.Element) {
		a.selectionAlbumDialog(panel)
	})
}

// selectionAlbumDialog lists the albums the chosen assets can be added to.
func (a *app) selectionAlbumDialog(panel ui.Element) {
	c := ui.Current()
	s := &a.main.selection
	f := &a.main.albums

	// The dialog grows with the albums it lists, up to eight rows, so that
	// a few do not sit in a tall empty panel.
	panel.Style(style.Dynamic(func() style.Attr {
		a.rev.Get()
		winW, winH := c.Size().Get().Width, c.Size().Get().Height
		rows := float32(min(max(len(f.albums), 3), 8))
		height := min(max(96+rows*40, 240), 420)
		height = min(height, winH-120)
		return style.Of(style.Width(min(360, winW-96)), style.Height(height))
	}))
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Gap(10)).Children(func() {
		ui.Text(func() string {
			return locales.AddToAlbumTitle(s.chosen.Len())
		}).Style(style.FontSize(15), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
		ui.Box().Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			ui.Show(func() bool {
				a.rev.Get()
				return f.err != nil
			}, func() {
				a.dialogMessage(locales.LoadAlbumsFailed(f.err.Error()),
					style.Palette.Danger, locales.CommonRetry(), func() { a.loadAlbums(f) })
			}, func() {
				ui.Show(func() bool {
					a.rev.Get()
					return !f.loaded
				}, func() {
					ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							ui.Spinner().Label(locales.LoadingAlbums())
							ui.Text(locales.LoadingAlbumsEllipsis()).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
						})
					})
				}, func() {
					ui.Show(func() bool {
						a.rev.Get()
						return len(f.albums) == 0
					}, func() {
						a.dialogMessage(locales.NoAlbumsCreate(),
							style.Palette.TextMuted, "", nil)
					}, func() {
						a.selectionAlbumList(f)
					})
				})
			})
		})
		ui.Row().Style(style.Height(30), style.Align(style.Center)).Children(func() {
			ui.Spacer()
			ui.Button(locales.CommonCancel()).OnClick(func() {
				s.albumPick.Set(false)
			})
		})
	})
}

// selectionAlbumList is the dialog's list of albums: a click adds the
// chosen assets to the one clicked.
func (a *app) selectionAlbumList(f *feed) {
	ui.List(func() []*album {
		a.rev.Get()
		return f.albums
	}, func(al *album) string { return al.ID }, func(al *album, _ ui.ListRow) {
		row := ui.Row().Style(style.Height(40), style.Padding(0, 8), style.Gap(10), style.Radius(8), style.Align(style.Center), style.Cursor(style.CursorPointer),
			style.Hover(style.Background(style.Palette.SurfaceHover)),
			style.Pressed(style.Background(style.Palette.SurfacePressed))).
			Label(locales.AlbumAddTo(al.Name))
		row.Children(func() {
			ui.Box().Style(style.Width(26), style.Height(26), style.Radius(6), style.Background(style.Palette.SurfaceHover), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Icon(albumsIcon).Style(style.Width(14), style.Height(14), style.TextColor(style.Palette.TextMuted))
			})
			ui.Text(al.Name).Style(style.FontSize(13), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
			ui.Spacer()
			ui.Text(locales.CountItems(al.Count)).Style(style.FontSize(11.5), style.TextColor(style.Palette.TextMuted))
		})
		row.OnClick(func() {
			a.addChosenToAlbum(al)
		})
	}).Style(style.Grow(1))
}

// setChosenFavorite marks the chosen assets as favorites, or takes the mark
// away when all of them have it already, through the server.
func (a *app) setChosenFavorite() {
	s := &a.main.selection
	if s.busy || s.chosen.Len() == 0 || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	favorite := !a.allChosenFavorite()
	ids, set := chosenAssets(s)
	s.seq++
	seq := s.seq
	s.busy = true
	if favorite {
		s.action = locales.Favoriting()
	} else {
		s.action = locales.Unfavoriting()
	}
	a.changed()
	base, token := a.login.serverURL, a.login.user.Token
	a.expectFavoriteEcho(ids, favorite)
	go func() {
		err := setAssetsFavorite(base, token, ids, favorite)
		a.update(func() {
			if s.seq == seq {
				s.busy, s.action = false, ""
			}
			if err != nil {
				if favorite {
					a.notice = locales.FavoriteFailed(err.Error())
				} else {
					a.notice = locales.UnfavoriteFailed(err.Error())
				}
				return
			}
			a.markFavorites(set, favorite)
			if !favorite {
				// The favorites page no longer holds them.
				dropPhotos(&a.main.favorites, set)
			}
			if favorite {
				a.notice = locales.FavoritedCount(len(ids))
			} else {
				a.notice = locales.UnfavoritedCount(len(ids))
			}
			if s.seq == seq {
				a.endSelectShown()
			}
		})
	}()
}

// trashChosen moves the chosen assets to the server's trash, and takes them
// out of the timeline.
func (a *app) trashChosen() {
	s := &a.main.selection
	if s.busy || s.chosen.Len() == 0 || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	ids, set := chosenAssets(s)
	s.seq++
	seq := s.seq
	s.busy, s.action = true, locales.MovingToTrash()
	a.changed()
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		err := moveAssetsToTrash(base, token, ids)
		a.update(func() {
			if s.seq == seq {
				s.busy, s.action = false, ""
			}
			if err != nil {
				a.notice = locales.MoveToTrashFailed(err.Error())
				return
			}
			a.dropPhotosEverywhere(set)
			a.notice = locales.MovedToTrashCount(len(ids))
			if s.seq == seq {
				a.endSelectShown()
			}
		})
	}()
}

// deleteChosen deletes the chosen assets: those of the trash for good,
// after an alert asks, and those of a timeline into the trash at once.
func (a *app) deleteChosen() {
	if !a.selectionInTrash() {
		a.trashChosen()
		return
	}
	s := &a.main.selection
	if s.busy || s.chosen.Len() == 0 {
		return
	}
	s.trashDelete.Set(true)
}

// restoreChosen takes the chosen assets out of the server's trash, which
// returns them to the timeline.
func (a *app) restoreChosen() {
	s := &a.main.selection
	if s.busy || s.chosen.Len() == 0 || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	ids, set := chosenAssets(s)
	s.seq++
	seq := s.seq
	s.busy, s.action = true, locales.Restoring()
	a.changed()
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		err := restoreTrashedAssets(base, token, ids)
		a.update(func() {
			if s.seq == seq {
				s.busy, s.action = false, ""
			}
			if err != nil {
				a.notice = locales.RestoreFailed(err.Error())
				return
			}
			dropPhotos(&a.main.trash, set)
			for id := range set {
				delete(a.main.trashAt, id)
				delete(a.main.trashAsked, id)
			}
			// The assets are back in the timeline, whose pages load again
			// when shown.
			a.main.photos.stale = true
			a.main.favorites.stale = true
			a.main.albumFeed.stale = true
			a.main.albums.stale = true
			a.main.explore.stale = true
			a.notice = locales.RestoredCount(len(ids))
			if s.seq == seq {
				a.endSelectShown()
			}
		})
	}()
}

// deleteChosenPermanently deletes the chosen assets of the trash from the
// server for good.
func (a *app) deleteChosenPermanently() {
	s := &a.main.selection
	if s.busy || s.chosen.Len() == 0 || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	ids, set := chosenAssets(s)
	s.seq++
	seq := s.seq
	s.busy, s.action = true, locales.DeletingPermanently()
	a.changed()
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		err := deleteAssetsPermanently(base, token, ids)
		a.update(func() {
			if s.seq == seq {
				s.busy, s.action = false, ""
			}
			if err != nil {
				a.notice = locales.DeletePermanentlyFailed(err.Error())
				return
			}
			dropPhotos(&a.main.trash, set)
			a.dropPhotosEverywhere(set)
			for id := range set {
				delete(a.main.trashAt, id)
				delete(a.main.trashAsked, id)
			}
			a.main.albums.stale = true
			a.notice = locales.DeletedPermanentlyCount(len(ids))
			if s.seq == seq {
				a.endSelectShown()
			}
		})
	}()
}

// openAlbumPick shows the albums the chosen assets can be added to,
// loading them the first time.
func (a *app) openAlbumPick() {
	s := &a.main.selection
	if s.busy || s.chosen.Len() == 0 {
		return
	}
	s.albumPick.Set(true)
	if f := &a.main.albums; (!f.loaded || f.stale) && !f.loading && f.err == nil {
		a.loadAlbums(f)
	}
	a.changed()
}

// addChosenToAlbum adds the assets of the selection to the album clicked in
// its dialog, through the server.
func (a *app) addChosenToAlbum(al *album) {
	s := &a.main.selection
	if s.busy || s.chosen.Len() == 0 || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	ids, _ := chosenAssets(s)
	name := al.Name
	s.albumPick.Set(false)
	s.seq++
	seq := s.seq
	s.busy, s.action = true, locales.AddingToAlbum()
	a.changed()
	base, token := a.login.serverURL, a.login.user.Token
	a.expectAlbumEcho(al.ID)
	go func() {
		res, err := addAssetsToAlbum(base, token, al.ID, ids)
		a.update(func() {
			if s.seq == seq {
				s.busy, s.action = false, ""
			}
			if err != nil {
				a.forgetAlbumEcho(al.ID)
				a.notice = locales.AddToAlbumFailed(err.Error())
				return
			}
			a.notice = albumAddNotice(name, res, len(ids))
			a.refreshAlbums()
			if s.seq == seq {
				// The assets are in the album: show it.
				a.revealAlbum(al)
			}
		})
	}()
}

// removeChosenFromAlbum takes the chosen assets out of the album shown,
// through the server, and out of its days. The assets stay on the server,
// outside the album.
func (a *app) removeChosenFromAlbum() {
	s := &a.main.selection
	al := a.main.albumOpen
	if s.busy || s.chosen.Len() == 0 || al == nil ||
		a.login.user == nil || a.login.user.Token == "" {
		return
	}
	ids, _ := chosenAssets(s)
	name := al.Name
	s.seq++
	seq := s.seq
	s.busy, s.action = true, locales.RemovingFromAlbum()
	a.changed()
	base, token := a.login.serverURL, a.login.user.Token
	a.expectAlbumEcho(al.ID)
	go func() {
		removed, err := removeAssetsFromAlbum(base, token, al.ID, ids)
		a.update(func() {
			if s.seq == seq {
				s.busy, s.action = false, ""
			}
			if err != nil {
				a.forgetAlbumEcho(al.ID)
				a.notice = locales.RemoveFromAlbumFailed(err.Error())
				return
			}
			set := make(map[string]struct{}, len(removed))
			for _, id := range removed {
				set[id] = struct{}{}
			}
			if a.main.albumFeed.source.album == al.ID {
				dropPhotos(&a.main.albumFeed, set)
			}
			al.Count -= len(removed)
			if al.Count < 0 {
				al.Count = 0
			}
			notice := locales.RemovedFromAlbumCount(len(removed), name)
			if failed := len(ids) - len(removed); failed > 0 {
				notice += locales.RemovedFromAlbumFailedCount(failed)
			}
			a.notice = notice
			if s.seq == seq {
				a.endSelectShown()
			}
		})
	}()
}

// loadDay loads the bucket of the timeline a day, or the stand-in month of
// its days, belongs to, off the UI thread, publishing it through app.update.
// The days of one bucket load together, once: a stand-in month becomes its
// days, and a kept day reloads with them. The thumbnails load as the tiles
// show, not with the bucket.
func (a *app) loadDay(f *feed, i int) {
	if i < 0 || i >= len(f.days) || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	d := f.days[i]
	if d.loading || d.err != nil || (d.loaded && !d.reload) || d.bucket == "" {
		return
	}
	bucket := d.bucket
	// Every day of the bucket shares the load: one of them on its way stops
	// another from asking.
	for _, g := range f.days {
		if g.bucket == bucket && g.loading {
			return
		}
	}
	for _, g := range f.days {
		if g.bucket == bucket {
			g.loading, g.reload = true, false
		}
	}
	attempt := f.attempt
	base, token, src := a.login.serverURL, a.login.user.Token, f.source
	go func() {
		days, err := fetchBucketDays(base, token, bucket, src)
		a.update(func() {
			if attempt != f.attempt {
				return
			}
			start, end := bucketRange(f.days, bucket)
			if err != nil {
				// The days of the bucket fail together: none of them asks
				// again by itself, and a click on any heading retries.
				for j := start; start >= 0 && j < end; j++ {
					g := f.days[j]
					g.loading, g.err = false, err
				}
				if errors.Is(err, errSessionExpired) {
					f.err = err
				}
				return
			}
			if start < 0 {
				// The bucket went as the load ran: no photo dropped while
				// it came asks for it back.
				return
			}
			for _, g := range days {
				a.carryThumbs(f, g.photos)
			}
			out := make([]*timelineDay, 0, len(f.days)-(end-start)+len(days))
			out = append(out, f.days[:start]...)
			out = append(out, days...)
			out = append(out, f.days[end:]...)
			f.days = out
			// A move of the image page into the bucket, waiting for it,
			// enters its nearest day now.
			if v := a.main.viewer; v != nil && v.feed == f && d.placeholder &&
				v.pendingKey == d.key {
				step := v.pendingDelta
				v.pendingKey, v.pendingDelta = "", 0
				from := start
				if step < 0 && len(days) > 0 {
					from = start + len(days) - 1
				}
				a.viewerStepDay(f, from, step)
			}
			// A day the album page was opened for may have come with it.
			a.revealAlbumPhoto()
		})
	}()
}

// bucketRange is where the days of a bucket sit in the timeline, start to
// end, the end not included; a bucket that holds none is -1, -1.
func bucketRange(days []*timelineDay, bucket string) (int, int) {
	start := -1
	for i, d := range days {
		if d.bucket != bucket {
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start < 0 {
		return -1, -1
	}
	end := start
	for end < len(days) && days[end].bucket == bucket {
		end++
	}
	return start, end
}

// albumFilterW is how wide the field that filters the albums by name is.
const albumFilterW = 260

// gridAlbums are the albums of the grid whose names hold what the filter
// field says.
func (a *app) gridAlbums(f *feed) []*album {
	q := strings.ToLower(strings.TrimSpace(a.main.albumQuery.Get()))
	if q == "" {
		return f.albums
	}
	out := make([]*album, 0, len(f.albums))
	for _, al := range f.albums {
		if strings.Contains(strings.ToLower(al.Name), q) {
			out = append(out, al)
		}
	}
	return out
}

// albumsPage shows the grid of albums, under the field that narrows it to
// the albums whose names hold what is typed.
func (a *app) albumsPage(f *feed) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		a.albumDialogs()
		ui.Row().Style(style.Height(28), style.Margin(12, 12, 0, 12)).Children(func() {
			ui.SearchField(a.main.albumQuery).
				Placeholder(locales.AlbumFilter()).Key("album-filter").
				Style(style.Width(albumFilterW), style.Radius(14)).
				Label(locales.AlbumFilter())
		})
		ui.Show(func() bool {
			a.rev.Get()
			return len(a.gridAlbums(f)) == 0
		}, func() {
			ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(6), style.Padding(24)).Children(func() {
				ui.Text(locales.SearchNoMatchingAlbums()).Style(style.FontSize(15), style.FontWeight(600))
				ui.Text(locales.AlbumFilterEmpty()).Style(style.FontSize(12.5), style.TextColor(style.Palette.
					TextMuted), style.MaxWidth(400), style.TextAlign(style.Center))
			})
		}, func() {
			a.albumGrid(f)
		})
	})
}

// albumGrid shows the albums of the grid: a cover, a name and its count.
// A click opens the album's days; a press dims its cover at once.
func (a *app) albumGrid(f *feed) {
	ui.GridView(func() []*album {
		a.rev.Get()
		return a.gridAlbums(f)
	}, func(al *album) string { return al.ID }, func(al *album, _ ui.ListRow) {
		cell := ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Gap(4), style.Cursor(style.CursorPointer)).Label(al.Name)
		pressed := ui.NewSignal(false)
		// The cell holds the press where its click is: a pointer handler
		// on the cover would make the cover the press's target, and the
		// cell's click, which opens the album, would never come.
		cell.OnPointer(func(ev ui.PointerEvent) {
			if ev.Button != 0 {
				return
			}
			switch ev.Kind {
			case ui.PointerPress:
				pressed.Set(true)
			case ui.PointerRelease, ui.PointerCancel:
				pressed.Set(false)
			}
		})
		cell.Children(func() {
			// The cover is made in the cell's column: made beside it, it
			// takes no room of its own, and the image in it shows at no size.
			cover := ui.Box().Style(style.Grow(1), style.MinHeight(0), style.Radius(10), style.Overflow(style.Clip), style.Background(style.Palette.SurfaceHover))
			cover.Children(func() {
				ui.Show(func() bool {
					a.rev.Get()
					return al.Bm != nil
				}, func() {
					ui.Image(al.Bm).Fit(ui.Cover).Style(style.Width(style.Fill), style.Height(style.Fill))
				}, func() {
					ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						ui.Icon(albumsIcon).Style(style.Width(20), style.Height(20), style.TextColor(style.Palette.TextMuted))
					})
				})
				ui.Show(pressed.Get, func() {
					ui.Box().Style(style.Position(style.Absolute), style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGBA(0, 0, 0, 0.10))).IgnoreInput(true)
				})
			})
			ui.Text(al.Name).Style(style.FontSize(12.5), style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"))
			ui.Text(func() string {
				a.rev.Get()
				return locales.CountItems(al.Count)
			}).Style(style.FontSize(11), style.TextColor(style.Palette.TextMuted))
		})
		a.albumContextMenu(cell, al)
		cell.OnClick(func() {
			a.openAlbum(al, nil)
		})
	}).CellSize(168, 176).Style(style.Grow(1), style.Margin(12, 0, 0, 0), style.Padding(0, 12, 12, 12))
}

// albumContextMenu gives an album of the grid its context menu, drawn in
// the window on Liquid Glass: uploading photos from disk, adding photos
// already on the server, and the changes that need the server.
func (a *app) albumContextMenu(target ui.Element, al *album) {
	m := ui.ContextMenuBase(target, al.menu())
	// Another album's menu opened since: this one closes.
	ui.Watch(al.menu().Get, func(open, _ bool) {
		if !open {
			return
		}
		if prev := a.main.albumMenu; prev != nil && prev != al {
			prev.menu().Set(false)
		}
		a.main.albumMenu = al
	})
	m.Popup(func(panel ui.Element) {
		a.albumMenuPanel(m, panel, al)
	})
}

// albumMenuShade is the shade an album's menu casts over the grid, deeper
// in the dark.
var albumMenuShade = style.LightDark(style.RGBA(0, 0, 0, 0.22), style.RGBA(0, 0, 0, 0.5))

// albumMenuPanel fills the glass of an album's context menu with its items:
// each a glyph and its name, the last to delete the album in the warning's
// color.
func (a *app) albumMenuPanel(m *ui.MenuParts, panel ui.Element, al *album) {
	// The glass lights its own rim but casts no shadow, as the system's
	// does not: over the busy grid, the shade gives it the depth it needs.
	//
	// It grows out of the point it opened at, as a menu does from the
	// pointer. It comes in by scale and fade, never a blur: MyGo paints
	// a blurred element into a layer of its own, where the glass would
	// read an empty backdrop and show as an opaque pane until the blur
	// ends.
	panel.Style(style.Padding(5), style.Gap(1), style.MinWidth(188), style.Radius(14),
		style.Shadow(style.BoxShadow{X: 0, Y: 10, Blur: 30, Spread: 0, Color: albumMenuShade}),
		style.Origin(0, 0),
		style.Enter(style.Scale(0.92), style.Opacity(0)),
		style.Exit(style.Scale(0.92), style.Opacity(0)),
		ui.Animate(&ui.Transition{Animation: albumMenuMotion, Pose: true, Opacity: true, Colors: true, Shadow: true})).
		Material(glass.Glass{})
	panel.Children(func() {
		a.albumMenuItem(m, uploadIcon, locales.AlbumUploadLocal(), style.Palette.Text, func() { a.beginAlbumUpload(al) })
		a.albumMenuItem(m, addPhotosIcon, locales.AlbumAddPhotosMenu(), style.Palette.Text, func() { a.beginAlbumAdd(al) })
		ui.Box().Style(style.Height(1), style.AlignSelf(style.Stretch), style.Margin(4, 2), style.Background(style.Palette.
			Border.Alpha(0.7)))
		a.albumMenuItem(m, renameIcon, locales.AlbumRenameMenu(), style.Palette.Text, func() { a.beginAlbumRename(al) })
		a.albumMenuItem(m, deleteIcon, locales.AlbumDeleteMenu(), style.Palette.Danger, func() { a.beginAlbumDelete(al) })
	})
}

// albumMenuItem is one item of the album menu: a glyph, a name, and a
// highlight that reads on the glass. The pointer going down on it deepens
// the highlight at once, before the choice lands on release.
func (a *app) albumMenuItem(m *ui.MenuParts, icon *ui.SVG, label string, ink style.Color, fn func()) {
	_, _, _, hover, press := glassControlFaces()
	item := m.Item().Style(style.Height(30), style.Padding(0, 9), style.Gap(9), style.Radius(8), style.Align(style.Center),
		style.Hover(style.Background(hover)), style.Focused(style.Background(hover)),
		style.Pressed(style.Background(press)))
	item.Children(func() {
		ui.Icon(icon).Style(style.Width(14), style.Height(14), style.TextColor(ink.Alpha(0.75)))
		ui.Text(label).Style(style.FontSize(13), style.TextColor(ink))
	})
	item.OnClick(fn)
}

// beginAlbumDelete asks before an album of the grid is deleted.
func (a *app) beginAlbumDelete(al *album) {
	d := &a.main.albumDelete
	d.album = al
	d.open.Set(true)
	a.changed()
}

// albumDialogs shows the dialogs of the albums page: the alert asking to
// delete an album, and the dialog renaming one.
func (a *app) albumDialogs() {
	d := &a.main.albumDelete
	ui.AlertDialog(d.open, func() string {
		a.rev.Get()
		if d.album == nil {
			return ""
		}
		return locales.AlbumDeleteTitle(d.album.Name)
	}, locales.AlbumDeleteDetail(),
		ui.AlertButton{Label: locales.CommonCancel()},
		ui.AlertButton{Label: locales.CommonDelete(), Destructive: true, OnClick: func() {
			al := d.album
			d.album = nil
			if al != nil {
				a.deleteAlbum(al)
			}
		}})

	r := &a.main.albumRename
	ui.Dialog(r.open, func(panel ui.Element) {
		panel.Style(style.Width(320))
		ui.Column().Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
			ui.Text(locales.AlbumRenameTitle()).Style(style.FontSize(15), style.FontWeight(600))
			ui.Field(locales.AlbumName(), func() {
				ui.TextInput(r.value).
					OnSubmit(a.saveAlbumRename).AutoFocus().Disabled(func() bool {
					a.rev.Get()
					return r.busy
				})

			}).Error(func() string {
				a.rev.Get()
				return r.err
			})
			ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
				ui.Button(locales.CommonCancel()).Disabled(func() bool {
					a.rev.Get()
					return r.busy
				}).OnClick(func() {
					r.open.Set(false)
				})
				ui.PrimaryButton(locales.CommonSave()).Disabled(func() bool {
					a.rev.Get()
					return r.busy
				}).OnClick(a.saveAlbumRename)
			})
			ui.Show(func() bool {
				a.rev.Get()
				return r.busy
			}, func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Spinner().Label(locales.AlbumRenaming())
					ui.Text(locales.AlbumRenamingEllipsis()).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
				})
			})
		})
	})
}

// beginAlbumRename opens the dialog that renames an album of the grid.
func (a *app) beginAlbumRename(al *album) {
	r := &a.main.albumRename
	r.album = al
	r.value.Set(al.Name)
	r.err = ""
	r.busy = false
	r.seq++
	r.open.Set(true)
	a.changed()
}

// saveAlbumRename gives the album the typed name, through the server.
func (a *app) saveAlbumRename() {
	r := &a.main.albumRename
	if r.album == nil || r.busy || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	name := strings.TrimSpace(r.value.Peek())
	if name == "" {
		r.err = locales.AlbumNameRequired()
		a.changed()
		return
	}
	if name == r.album.Name {
		r.open.Set(false)
		return
	}
	base, token, id := a.login.serverURL, a.login.user.Token, r.album.ID
	r.seq++
	seq := r.seq
	r.busy, r.err = true, ""
	a.changed()
	a.expectAlbumEcho(id)
	go func() {
		err := renameAlbumOnServer(base, token, id, name)
		a.update(func() {
			if r.seq != seq {
				// Another save, or another album, took the dialog over.
				return
			}
			r.busy = false
			if err != nil {
				a.forgetAlbumEcho(id)
				r.err = err.Error()
				return
			}
			for _, al := range a.main.albums.albums {
				if al.ID == id {
					al.Name = name
				}
			}
			if f := &a.main.albums; f.loading {
				// A load on its way may have read the old name: load
				// again when it ends.
				f.stale = true
			}
			r.album = nil
			r.open.Set(false)
			a.notice = locales.AlbumRenamed()
		})
	}()
}

// deleteAlbum removes an album of the grid from the server, and the grid
// drops it: the alert asking first already closed.
func (a *app) deleteAlbum(al *album) {
	if a.login.user == nil || a.login.user.Token == "" {
		return
	}
	base, token, id, name := a.login.serverURL, a.login.user.Token, al.ID, al.Name
	go func() {
		err := deleteAlbumOnServer(base, token, id)
		a.update(func() {
			if err != nil {
				a.notice = locales.AlbumDeleteFailed(err.Error())
				return
			}
			f := &a.main.albums
			f.albums = slices.DeleteFunc(f.albums, func(x *album) bool { return x.ID == id })
			if f.loading {
				// A load on its way may have read the album still there:
				// load again when it ends.
				f.stale = true
			}
			if a.main.albumOpen != nil && a.main.albumOpen.ID == id {
				a.main.albumOpen = nil
			}
			a.notice = locales.AlbumDeleted(name)
		})
	}()
}

// beginAlbumAdd opens the page that chooses photos already on the server
// for the album: the user's timeline, in place of the section, with its
// choice on.
func (a *app) beginAlbumAdd(al *album) {
	al.menu().Set(false)
	a.main.albumMenu = nil
	a.endSelect()
	f := &a.main.photos
	if !f.loaded && !f.loading && f.err == nil {
		a.loadTimeline(f)
	}
	s := &a.main.selection
	s.on = true
	s.feed = f
	s.album = al
}

// dialogMessage shows what a dialog has to tell in place of its content,
// and a button that retries a load that failed.
func (a *app) dialogMessage(msg string, ink style.Color, action string, fn func()) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(10), style.Padding(24)).Children(func() {
		ui.Text(msg).Style(style.FontSize(12.5), style.TextColor(ink), style.MaxWidth(460), style.TextAlign(style.Center))
		if action != "" && fn != nil {
			ui.Button(action).OnClick(fn)
		}
	})
}

// uploadRowH is how tall one file of the upload tasks is.
const uploadRowH = 52

// uploadTasks floats the files of the local uploads over the window: each
// one's state, how far it came, and how it ended. The panel stays while the
// rest of the window is used; the title bar's upload tasks button shows and
// hides it, and clearing the tasks removes both.
func (a *app) uploadTasks(anchor ui.Element) {
	c := ui.Current()
	u := &a.main.upload
	ui.PopoverBase(anchor, u.open, func(panel ui.Element) {
		// It grows out of the button it hangs from and fades as it comes
		// and goes. No blur: MyGo paints a blurred element into a layer of
		// its own, where the glass would read an empty backdrop and show
		// as an opaque pane until the blur ends.
		panel.Style(style.Dynamic(func() style.Attr {
			winW, winH := c.Size().Get().Width, c.Size().Get().Height
			rows := float32(min(max(len(u.files), 3), 8))
			width := min(float32(400), winW-64)
			height := min(max(120+rows*uploadRowH, 280), 540)
			height = min(height, winH-140)
			return style.Of(style.Width(width), style.Height(height), style.Padding(12), style.Gap(10), style.Radius(16),
				style.Shadow(style.BoxShadow{X: 0, Y: 10, Blur: 30, Spread: 0, Color: albumMenuShade}),
				style.Origin(0, 0),
				style.Enter(style.Scale(0.94), style.Opacity(0)),
				style.Exit(style.Scale(0.96), style.Opacity(0)),
				ui.Animate(&ui.Transition{
					Animation:    albumMenuMotion,
					Pose:         true,
					Opacity:      true,
					Colors:       true,
					Shadow:       true,
					ExitDuration: 120 * time.Millisecond,
					ExitEase:     ui.EaseOut,
				}))
		}))
		panel.Material(glass.Glass{})
		panel.Children(func() {
			a.uploadTasksHeader()
			ui.Box().Style(style.Grow(1), style.MinHeight(0)).Children(func() {
				a.uploadFileList()
			})
			a.uploadTasksFooter()
		})
	}, ui.Placement{Side: ui.SideBottom, Align: style.Start, Offset: 6, EdgeMargin: 12})
}

// uploadTasksHeader tells what the tasks are doing: the upload's progress
// while it runs.
func (a *app) uploadTasksHeader() {
	u := &a.main.upload
	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(locales.UploadTasksTitle()).Style(style.FontSize(15), style.FontWeight(600))
			ui.Spacer()
			ui.Show(func() bool {
				a.rev.Get()
				return u.busy
			}, func() {
				ui.Spinner().Style(style.Width(14), style.Height(14)).Label(locales.UploadUploading())
			})
		})
		ui.Show(func() bool {
			a.rev.Get()
			return u.busy && u.adding
		}, func() {
			ui.ProgressBar(-1).Style(style.Height(6), style.Background(style.Palette.Text.Alpha(0.14))).
				Label(locales.AddingToAlbum())
		}, func() {
			ui.Show(func() bool {
				a.rev.Get()
				return u.busy
			}, func() {
				ui.ProgressBar(func() float64 {
					a.rev.Get()
					return uploadOverall(u.batchFiles())
				}).Style(style.Height(6), style.Background(style.Palette.
					Text.Alpha(0.14))).Label(locales.UploadProgress())
			})
		})
	})
}

// uploadFileList lists the files of the upload, each row telling its own
// progress.
func (a *app) uploadFileList() {
	u := &a.main.upload
	ui.List(func() []int {
		a.rev.Get()
		out := make([]int, len(u.files))
		for i := range out {
			out[i] = i
		}
		return out
	}, func(i int) int { return i }, func(i int, _ ui.ListRow) {
		a.uploadFileRow(i)
	}).FollowEnd().Key("upload-tasks-list").Style(style.Grow(1))
}

// uploadFileRow shows one file: its name, how far it came, and, for one
// that failed, why.
func (a *app) uploadFileRow(i int) {
	u := &a.main.upload
	file := func() *uploadFile {
		a.rev.Get()
		if i < 0 || i >= len(u.files) {
			return nil
		}
		return &u.files[i]
	}
	row := ui.Row().Style(style.Height(uploadRowH), style.Gap(10), style.Align(style.Center))
	row.Label(func() string {
		f := file()
		if f == nil {
			return ""
		}
		status, _ := uploadFileStatus(f)
		return locales.NameWithStatus(f.name, status)
	})
	row.Tooltip(func() string {
		f := file()
		if f == nil {
			return ""
		}
		return f.err
	})
	row.Children(func() {
		ui.Box().Style(style.Width(28), style.Height(28), style.NoShrink(true), style.Radius(7), style.Background(glassWell), style.Align(style.Center), style.Justify(style.Center)).
			Children(func() {
				ui.Icon(func() *ui.SVG {
					f := file()
					if f == nil {
						return uploadIcon
					}
					switch f.status {
					case uploadDone:
						return checkIcon
					case uploadDuplicate:
						return errorIcon
					case uploadTrashed:
						// The server holds the file already, in the trash:
						// a bin says where it is, not an upload that still
						// comes.
						return deleteIcon
					}
					return uploadIcon
				}).Style(style.Width(14), style.Height(14), style.TextColor(func() style.Color {
					f := file()
					if f == nil {
						return style.Palette.TextMuted
					}
					switch f.status {
					case uploadDone:
						return style.Palette.Success
					case uploadDuplicate:
						return style.Palette.Warning
					}
					_, ink := uploadFileStatus(f)
					return ink
				}))
			})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(func() string {
					f := file()
					if f == nil {
						return ""
					}
					return f.name
				}).Style(style.FontSize(12.5), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
				ui.Spacer()
				ui.Text(func() string {
					f := file()
					if f == nil {
						return ""
					}
					status, _ := uploadFileStatus(f)
					return status
				}).Style(style.FontSize(11.5), style.Width(46), style.TextAlign(style.End), style.SingleLine(true), style.TextColor(func() style.Color {
					f := file()
					if f == nil {
						return style.Palette.TextMuted
					}
					_, ink := uploadFileStatus(f)
					return ink
				}))
			})
			ui.Show(func() bool {
				f := file()
				return f != nil && (f.status == uploadFailed || f.status == uploadTrashed)
			}, func() {
				ui.Text(func() string {
					f := file()
					if f == nil {
						return ""
					}
					msg := f.err
					if f.status == uploadTrashed {
						if msg == "" {
							msg = locales.UploadInTrash()
						}
					} else if msg == "" {
						msg = locales.UploadFailed()
					}
					return msg
				}).Style(style.FontSize(11), style.SingleLine(true), style.Ellipsis("…"), style.TextColor(func() style.Color {
					f := file()
					if f != nil && f.status == uploadTrashed {
						return style.Palette.Warning
					}
					return style.Palette.Danger
				}))
			}, func() {
				ui.ProgressBar(func() float64 {
					f := file()
					if f == nil {
						return 0
					}
					return uploadFileFraction(f)
				}).Style(style.Height(4), style.Background(style.Palette.Text.Alpha(0.12)), style.TextColor(func() style.Color {
					f := file()
					if f != nil && f.status == uploadWaiting {
						return style.Palette.Text.Alpha(0.35)
					}
					return style.Palette.Accent
				})).Label(func() string {
					f := file()
					if f == nil {
						return ""
					}
					return locales.UploadProgressOf(f.name)
				})
			})
		})
	})
}

// uploadTasksFooter lets the upload go on without the task list, and
// empties the list once it ends.
func (a *app) uploadTasksFooter() {
	u := &a.main.upload
	ui.Row().Style(style.Height(28), style.Align(style.Center), style.Gap(6)).Children(func() {
		ui.Show(func() bool {
			a.rev.Get()
			return u.busy
		}, func() {
			ui.Text(locales.UploadContinueNote()).
				Style(style.FontSize(11), style.TextColor(style.Palette.Text.Alpha(0.6)), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
			ui.Spacer()
			a.uploadTasksButton(locales.CommonHide(), func() { u.open.Set(false) })
		}, func() {
			ui.Spacer()
			a.uploadTasksButton(locales.UploadClear(), a.clearUploadTasks)
			a.uploadTasksButton(locales.CommonHide(), func() { u.open.Set(false) })
		})
	})
}

// uploadTasksButton is a quiet button of the task list, on its glass.
func (a *app) uploadTasksButton(label string, fn func()) {
	_, _, _, hover, press := glassControlFaces()
	b := ui.ButtonBase().Style(style.Height(26), style.Padding(0, 10), style.Radius(8),
		style.Hover(style.Background(hover)), style.Pressed(style.Background(press))).Label(label)
	b.Children(func() {
		ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(style.Palette.
			Text.Alpha(0.9)), style.SingleLine(true))
	})
	b.OnClick(func() {
		fn()
	})
}

// clearUploadTasks empties the upload task list, which takes the title
// bar's button away with it.
func (a *app) clearUploadTasks() {
	u := &a.main.upload
	if u.busy {
		return
	}
	u.files = nil
	u.total, u.done = 0, 0
	u.batchStart = 0
	u.adding = false
	u.summaryErr, u.summaryWarn = false, false
	u.album = ""
	u.open.Set(false)
	a.changed()
}

// uploadFileStatus words how one file of the upload went, and the color
// its words take.
func uploadFileStatus(f *uploadFile) (string, style.Color) {
	switch f.status {
	case uploadSending:
		if f.size > 0 {
			pct := int(min(float64(f.sent)*100/float64(f.size), 100))
			return fmt.Sprintf("%d%%", pct), style.Palette.Accent
		}
		return locales.UploadStatusUploading(), style.Palette.Accent
	case uploadDone:
		return locales.UploadStatusUploaded(), style.Palette.Text.Alpha(0.65)
	case uploadDuplicate:
		return locales.UploadStatusAdded(), style.Palette.Text.Alpha(0.65)
	case uploadFailed:
		return locales.UploadStatusFailed(), style.Palette.Danger
	case uploadTrashed:
		return locales.UploadStatusTrashed(), style.Palette.Warning
	default:
		return locales.UploadStatusWaiting(), style.Palette.Text.Alpha(0.65)
	}
}

// uploadFileFraction is how much of one file reached the server, from 0 to
// 1.
func uploadFileFraction(f *uploadFile) float64 {
	switch f.status {
	case uploadDone, uploadDuplicate, uploadTrashed:
		return 1
	case uploadSending, uploadFailed:
		if f.size > 0 {
			return min(max(float64(f.sent)/float64(f.size), 0), 1)
		}
	}
	return 0
}

// batchFiles are the files of the upload under way; the tasks of earlier
// uploads stay in the list, ahead of them.
func (u *albumUpload) batchFiles() []uploadFile {
	if u.batchStart <= 0 || u.batchStart > len(u.files) {
		return u.files
	}
	return u.files[u.batchStart:]
}

// uploadOverall is how much of all the files reached the server, from 0 to
// 1. A file that failed counts as done, as nothing more of it will come.
func uploadOverall(files []uploadFile) float64 {
	if len(files) == 0 {
		return 0
	}
	var done float64
	for i := range files {
		switch files[i].status {
		case uploadDone, uploadDuplicate, uploadFailed, uploadTrashed:
			done++
		case uploadSending:
			done += uploadFileFraction(&files[i])
		}
	}
	return done / float64(len(files))
}

// openAlbum shows an album's days in place of the grid. The album last
// open keeps its days, which show at once. reveal is the asset the image
// page's details opened the album for, which the page shows in the middle of
// the list, in a spotlight that goes out by itself, or nil.
func (a *app) openAlbum(al *album, reveal *albumReveal) {
	a.main.albumOpen = al
	a.main.albumReveal = reveal
	// The page shows now, not when the album's days land: one whose days
	// are here already loads nothing, and one whose days load waits as it
	// opens.
	a.changed()
	f := &a.main.albumFeed
	if f.source.album == al.ID && (f.loaded || f.loading) {
		if f.loading || !f.stale {
			a.revealAlbumPhoto()
			return
		}
		// The album's days are stale: they show until the fresh ones come.
		a.reloadFeed(f)
		a.revealAlbumPhoto()
		return
	}
	// The loads of the last album go on numbering, so that one finishing
	// late is not taken for the new album's.
	attempt := f.attempt
	var carried map[string]*photo
	if f.source.album == al.ID {
		// The same album loads again: its photos keep the thumbnails they
		// showed, which the fresh days take instead of loading them anew.
		a.keepThumbs(f)
		carried = f.carried
	}
	*f = feed{source: timelineSource{album: al.ID}, attempt: attempt, carried: carried}
	a.loadTimeline(f)
	a.revealAlbumPhoto()
}

// revealAlbum shows an album's page from wherever the window is, for a
// change that put assets in it. The album's days load again; when it is
// the album already shown, they keep their photos until the fresh ones
// come, rather than emptying the page.
func (a *app) revealAlbum(al *album) {
	a.selectSection(sectionAlbums)
	f := &a.main.albumFeed
	if f.source.album == al.ID {
		a.main.albumOpen = al
		if f.loading {
			// The load on its way may have started before the change:
			// load again when it ends.
			f.stale = true
			return
		}
		if f.loaded {
			a.loadTimeline(f)
			return
		}
	}
	a.openAlbum(al, nil)
}

// revealAlbumPhoto scrolls the album page to the asset the image page's
// details opened it for, into the middle of the list, and lights it up in a
// spotlight, once the day holding it has loaded.
func (a *app) revealAlbumPhoto() {
	r := a.main.albumReveal
	f := &a.main.albumFeed
	if r == nil || r.located || r.done || r.missing || !f.loaded || f.loading ||
		a.main.section != sectionAlbums || a.main.albumOpen == nil ||
		a.main.albumOpen.ID != r.album || f.source.album != r.album {
		return
	}
	// A day already loaded that holds the asset shows where it is now: the
	// timeline's watch scrolls to its row.
	if a.albumRevealRow(f) >= 0 {
		return
	}
	// The asset's day may lie in a month not loaded here, or in one loaded
	// before the album took it: load the month its day names, once, and
	// look again when the bucket lands.
	month := ""
	if len(r.day) >= 7 {
		month = r.day[:7]
	}
	for i, d := range f.days {
		if month == "" || len(d.bucket) < 7 || d.bucket[:7] != month {
			continue
		}
		if d.loaded && !d.reload && !d.loading {
			if r.retried {
				break
			}
			// The month loaded before the album last changed: load it again,
			// as the asset may have come since.
			r.retried = true
			d.reload = true
		} else {
			// The month is fresh, or on its way: its answer ends the search.
			r.retried = true
		}
		a.loadDay(f, i)
		return
	}
	// The days are here and none holds the asset: it left the album, or
	// the page does not show it.
	r.missing = true
}

// albumRevealRow is the row of the album page that holds the asset the image
// page's details opened the album for, or -1 while the page holds none of it.
// The row counts the headings and rows of the days before the asset's day, as
// the timeline's rows do.
func (a *app) albumRevealRow(f *feed) int {
	r := a.main.albumReveal
	if r == nil || r.located || r.done || r.missing || !f.loaded || f.loading ||
		f != &a.main.albumFeed || a.main.section != sectionAlbums ||
		a.main.albumOpen == nil || a.main.albumOpen.ID != r.album ||
		f.source.album != r.album {
		return -1
	}
	cols := a.timelineCols()
	row := 0
	for _, d := range f.days {
		if d.loaded {
			for j, p := range d.photos {
				if p.ID == r.asset {
					return row + 1 + j/cols
				}
			}
		}
		row += timelineDayRows(d, cols)
	}
	return -1
}

// closeAlbum leaves the open album for what opened it: the grid of albums,
// or, for an album the image page's details opened, that page again.
func (a *app) closeAlbum() {
	a.main.albumReveal = nil
	a.endSelect()
	if b := a.main.albumBack; b != nil {
		a.main.albumBack = nil
		a.restoreAlbumBack(b)
		return
	}
	a.main.albumOpen = nil
	a.reloadShown()
}

// restoreAlbumBack shows the image page an album was opened from, with the
// section behind it and, for a page browsing search results, those results.
func (a *app) restoreAlbumBack(b *albumBackdrop) {
	a.main.section = b.section
	a.main.albumOpen = b.album
	// The album opened over this one dropped its loads as they went on
	// numbering: the days still loading ask again.
	if a.main.albumFeed.attempt != b.albumFeed.attempt {
		b.albumFeed.loading = false
		for _, d := range b.albumFeed.days {
			if !d.loaded {
				d.loading = false
			}
		}
	}
	a.main.albumFeed = b.albumFeed
	if b.results.open {
		// A page on its way when the image page left was dropped by the
		// close, and loads again as the results' end shows.
		b.results.more = false
		a.main.results = b.results
		a.main.search = b.search
	}
	a.main.similar = b.similar
	a.main.similarBack = b.similarBack
	a.main.viewer = b.viewer
	// The page takes the keyboard again, as it did when it opened.
	b.viewer.focusStage = true
	// A preview on its way when the album opened was dropped, and loads
	// again here; the page otherwise shows what it did.
	if b.viewer.bm == nil {
		a.showViewerPhoto(b.viewer.feed, b.viewer.dayKey, b.viewer.id)
	} else if p := b.viewer.photo(); p != nil && p.Video {
		a.playVideo(b.viewer.id)
	}
	// The details asked for when the album opened were dropped as well.
	if b.viewer.showDetails && b.viewer.details == nil && b.viewer.detailsErr == nil {
		a.loadDetails(b.viewer)
	}
	a.changed()
}

// selectSection shows another section, loading it the first time. Asking
// for the section shown again leaves the image page, or an open album for
// the grid.
func (a *app) selectSection(s section) {
	a.endSelect()
	a.leaveSimilar()
	if a.main.section == s {
		if a.main.viewer != nil {
			a.closeViewer()
			return
		}
		if a.main.results.open {
			a.closeSearch()
			return
		}
		if s == sectionAlbums && a.main.albumOpen != nil {
			// The section asked for again shows the grid, even over an
			// album that would otherwise return to the image page.
			a.main.albumBack = nil
			a.closeAlbum()
		}
		if s == sectionExplore && a.main.explore.open != exploreHome {
			// The section asked for again shows its own page, even over a
			// page its sections opened.
			a.closeExplorePage()
		}
		return
	}
	a.closeViewer()
	if a.main.results.open {
		a.closeSearch()
	}
	a.main.albumBack = nil
	a.main.albumReveal = nil
	if s != sectionAlbums {
		a.main.albumOpen = nil
	}
	a.main.section = s
	if s == sectionTrash {
		// The days the trash counts down come from the server's config;
		// the times that failed to load are asked for again.
		a.main.trashAsked = nil
		a.loadTrashDays()
	}
	// Choosing a section shows its own page, not one it opened before.
	a.main.explore.open = exploreHome
	a.main.explore.filtersOpen.Set(false)
	if s == sectionExplore {
		a.loadExploreIfNeeded()
		a.loadPeopleIfNeeded()
		return
	}
	f := a.main.current()
	if f.loading {
		return
	}
	if f.loaded && !f.stale {
		return
	}
	if s == sectionAlbums {
		a.loadAlbums(f)
		return
	}
	f.source = timelineSource{favorites: s == sectionFavorites, trashed: s == sectionTrash}
	a.loadTimeline(f)
}

// refreshSection loads the section shown again.
func (a *app) refreshSection() {
	a.endSelect()
	if a.main.section == sectionTrash {
		// The times the tiles could not read are asked for again.
		a.main.trashAsked = nil
		a.loadTrashDays()
	}
	if a.main.section == sectionExplore {
		a.retryExploreMemories()
		a.retryExplorePeople()
		return
	}
	f := a.main.current()
	if f.loading {
		return
	}
	f.err = nil
	if a.main.section == sectionAlbums && a.main.albumOpen == nil {
		a.loadAlbums(f)
		return
	}
	a.loadTimeline(f)
}

// runSearch searches the server for the words and filter conditions of the
// header, by the way they are read, and shows the results in place of the
// section.
func (a *app) runSearch() {
	if a.login.user == nil || a.login.user.Token == "" {
		return
	}
	s := &a.main.search
	text := strings.TrimSpace(s.query.Peek())
	req := searchRequest{
		text:      text,
		mode:      s.mode.Peek(),
		mediaType: s.mediaType.Peek(),
		favorite:  s.favorite.Peek(),
		albums:    append([]string(nil), s.albumIDs...),
		noAlbum:   s.noAlbum,
		persons:   append([]string(nil), s.personIDs...),
	}
	if req.empty() {
		return
	}
	a.endSelect()
	a.leaveSimilar()
	a.closeViewer()
	s.filtersOpen.Set(false)
	s.filtersShown = true
	s.albumPicker.Set(false)
	s.albumQuery.Set("")
	s.albumSearchPending = false
	s.personPicker.Set(false)
	s.personQuery.Set("")
	s.personSearchPending = false
	r := &a.main.results
	// The loads of the last search go on numbering, so that one finishing
	// late is not taken for the new search's.
	attempt := r.feed.attempt
	r.feed = feed{
		attempt: attempt,
		// A search of favorites marks no tile, as the favorites page does.
		source: timelineSource{favorites: req.favorite == 1},
	}
	r.open = true
	r.request = req
	r.total = 0
	r.nextPage = 0
	r.more = false
	r.moreErr = nil
	a.loadSearchPage(1)
	a.changed()
}

// loadSearchPage loads one page of the results off the UI thread, the
// first or the one after those shown, publishing it through app.update.
func (a *app) loadSearchPage(page int) {
	r := &a.main.results
	f := &r.feed
	if !r.open || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	if page <= 1 {
		if f.loading {
			return
		}
		f.loading = true
		f.loaded = false
		f.err = nil
		f.attempt++
	} else {
		if r.more || r.nextPage == 0 {
			return
		}
		r.more = true
		r.moreErr = nil
	}
	attempt := f.attempt
	base, token, req := a.login.serverURL, a.login.user.Token, r.request
	go func() {
		photos, total, next, err := fetchSearchPage(base, token, req, page)
		a.update(func() {
			if attempt != f.attempt || !r.open {
				return
			}
			if page <= 1 {
				f.loading = false
				if err != nil {
					f.err = err
					return
				}
				f.loaded = true
				f.days = []*timelineDay{{
					key: "search", loaded: true, photos: photos, count: len(photos),
				}}
				r.total = total
				r.nextPage = next
				return
			}
			r.more = false
			if err != nil {
				r.moreErr = err
				if errors.Is(err, errSessionExpired) {
					f.err = err
				}
				return
			}
			if len(f.days) == 0 {
				return
			}
			d := f.days[0]
			if appendSearchPhotos(d, photos) == 0 {
				r.nextPage = 0
				return
			}
			d.count = len(d.photos)
			r.total = total
			r.nextPage = next
		})
	}()
}

// refreshSearch loads the results of the search shown again, from its
// first page.
func (a *app) refreshSearch() {
	r := &a.main.results
	if !r.open || r.feed.loading {
		return
	}
	attempt := r.feed.attempt
	r.feed = feed{
		attempt: attempt,
		source:  timelineSource{favorites: r.request.favorite == 1},
	}
	r.total = 0
	r.nextPage = 0
	r.more = false
	r.moreErr = nil
	a.loadSearchPage(1)
}

// closeSearch leaves the results, folding the search field; the words and
// conditions wait for the next search.
func (a *app) closeSearch() {
	a.closeViewer()
	r := &a.main.results
	r.open = false
	// The loads of the results go on numbering, so that one finishing after
	// they closed publishes nothing.
	r.feed = feed{attempt: r.feed.attempt + 1}
	s := &a.main.search
	s.open.Set(false)
	s.focused = false
	s.focusPending = false
	s.filtersOpen.Set(false)
	s.filtersShown = false
	s.albumPicker.Set(false)
	s.albumQuery.Set("")
	s.albumSearchPending = false
	// Changes that came while the results covered the section show now.
	a.reloadShown()
	a.changed()
}

// loadClipEnabled learns whether the server searches images by meaning, off
// the UI thread, and leaves the search on that way or, without it, on file
// names, until the user chooses one.
func (a *app) loadClipEnabled() {
	u := a.login.user
	if u == nil || u.Token == "" {
		return
	}
	base, token := a.login.serverURL, u.Token
	go func() {
		enabled, err := fetchClipEnabled(base, token)
		a.update(func() {
			if u := a.login.user; u == nil || u.Token != token {
				return
			}
			a.main.clipEnabled = err == nil && enabled
			if s := &a.main.search; !s.modeChosen {
				if a.main.clipEnabled {
					s.mode.Set(searchSmart)
				} else {
					s.mode.Set(searchFileName)
				}
			}
		})
	}()
}

// loadTrashDays asks the server how many days it keeps the assets it
// trashes, which the trash page's countdown reads.
func (a *app) loadTrashDays() {
	m := &a.main
	if m.trashDaysBusy || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	m.trashDaysBusy = true
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		days, err := fetchServerTrashDays(base, token)
		a.update(func() {
			if u := a.login.user; u == nil || u.Token != token {
				return
			}
			m.trashDaysBusy = false
			if err != nil || days == m.trashDays {
				return
			}
			m.trashDays = days
			a.changed()
		})
	}()
}

// enterMain shows the main window after a login, with the photos of the
// server, growing the window from the login card's size.
func (a *app) enterMain() {
	a.stopVideo()
	a.main = newMainState()
	a.main.explore.upcoming.Set(a.preferences.ShowUpcomingMemories)
	a.thumbs.clear()
	if a.win != nil {
		a.win.SetMinimumSize(720, 520)
		if w, h := a.win.Size(); w < 800 || h < 560 {
			a.win.SetSize(1120, 720)
		}
	}
	a.loadTimeline(&a.main.photos)
	a.loadClipEnabled()
	a.loadAvatar()
	// The window follows the server's changes; the tests' view runs
	// without a window, and without connections of its own.
	if a.win != nil {
		a.followServer()
	}
}

// loadAvatar loads the user's profile image off the UI thread, publishing
// it through app.update. Their initial stands in until it comes.
func (a *app) loadAvatar() {
	u := a.login.user
	if u == nil || u.ID == "" || u.Token == "" {
		return
	}
	base, id, token := a.login.serverURL, u.ID, u.Token
	go func() {
		bm, err := fetchAvatar(base, token, id)
		a.update(func() {
			// Another account may have signed in meanwhile.
			if u := a.login.user; u == nil || u.ID != id || u.Token != token {
				return
			}
			if err != nil {
				a.main.avatarFailed = true
				return
			}
			a.main.avatar = bm
		})
	}()
}

// refreshAlbums loads the album list, or asks the load on its way to load
// again when it ends: the answer may have been read before the change.
func (a *app) refreshAlbums() {
	f := &a.main.albums
	if f.loading {
		f.stale = true
		return
	}
	a.loadAlbums(f)
}

// loadAlbums loads the albums of the grid off the UI thread, publishing
// them through app.update, and their covers after them.
func (a *app) loadAlbums(f *feed) {
	if f.loading || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	f.loading = true
	f.stale = false
	f.err = nil
	f.attempt++
	attempt := f.attempt
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		albums, err := fetchAlbums(base, token)
		// The covers load only for an answer that still shows: a change
		// told of while the fetch ran asks for another load instead.
		covers := make(chan bool, 1)
		a.update(func() {
			if attempt != f.attempt {
				covers <- false
				return
			}
			f.loading = false
			if err != nil {
				f.err = err
				covers <- false
				return
			}
			// The albums that stay keep the covers they showed; only the
			// ones whose cover changed load it again.
			type cover struct {
				asset string
				bm    *ui.Bitmap
			}
			old := make(map[string]cover, len(f.albums))
			for _, al := range f.albums {
				old[al.ID] = cover{al.Cover, al.Bm}
			}
			for _, al := range albums {
				if o, ok := old[al.ID]; ok && o.bm != nil && o.asset == al.Cover {
					al.Bm = o.bm
				}
			}
			f.loaded = true
			f.albums = albums
			// The open album, when the list holds it, takes the fresh copy:
			// its name and count may have changed elsewhere.
			if open := a.main.albumOpen; open != nil {
				for _, al := range albums {
					if al.ID == open.ID {
						a.main.albumOpen = al
						break
					}
				}
			}
			if f.stale {
				// A change came while this load ran: load again, and let
				// the covers wait for that answer.
				a.loadAlbums(f)
				covers <- false
				return
			}
			covers <- true
		})
		if <-covers {
			a.loadAlbumCovers(f, attempt, base, token, albums)
		}
	}()
}

// loadPeople loads the people the search's picker offers off the UI thread,
// publishing them through app.update.
func (a *app) loadPeople() {
	f := &a.main.people
	if f.loading || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	f.loading = true
	f.err = nil
	f.attempt++
	attempt := f.attempt
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		people, err := fetchPeople(base, token)
		a.update(func() {
			if attempt != f.attempt {
				return
			}
			f.loading = false
			if err != nil {
				f.err = err
				return
			}
			f.loaded = true
			f.people = people
		})
	}()
}

// loadPeopleIfNeeded loads the people the picker offers, unless they loaded
// already, and asks again after a load that failed.
func (a *app) loadPeopleIfNeeded() {
	f := &a.main.people
	if f.loading || f.loaded {
		return
	}
	a.loadPeople()
}

// keepThumbs remembers the thumbnails a feed shows, so that the days that
// replace them keep the pixels they already hold.
func (a *app) keepThumbs(f *feed) {
	// Thumbnails the cache let go need no carrying.
	for id, p := range f.carried {
		if p.Bm == nil {
			delete(f.carried, id)
		}
	}
	for _, d := range f.days {
		for _, p := range d.photos {
			if p.Bm == nil {
				continue
			}
			if f.carried == nil {
				f.carried = make(map[string]*photo)
			}
			f.carried[p.ID] = p
		}
	}
}

// carryThumbs gives the photos the thumbnails an earlier load of the same
// assets holds, so that a reload does not fetch the pixels again.
func (a *app) carryThumbs(f *feed, photos []*photo) {
	for _, p := range photos {
		if len(f.carried) == 0 {
			return
		}
		if p.Bm != nil {
			continue
		}
		if old := f.carried[p.ID]; old != nil {
			a.thumbs.adopt(old, p)
			delete(f.carried, p.ID)
		}
	}
}

// mergeDays builds the days a fresh timeline shows from the buckets the
// server returned, keeping the days loaded before: the days of a bucket
// still there show their photos while it loads again, rather than emptying
// the timeline for the length of the loads.
func mergeDays(previous, buckets []*timelineDay) []*timelineDay {
	if len(previous) == 0 {
		return buckets
	}
	loaded := make(map[string][]*timelineDay, len(previous))
	for _, d := range previous {
		if d.loaded && d.bucket != "" {
			loaded[d.bucket] = append(loaded[d.bucket], d)
		}
	}
	days := make([]*timelineDay, 0, len(buckets))
	for _, b := range buckets {
		kept := loaded[b.bucket]
		if len(kept) == 0 {
			days = append(days, b)
			continue
		}
		delete(loaded, b.bucket)
		// The days keep what they showed and their bucket loads again when
		// one of them is shown. A load that was on its way is dropped by the
		// new attempt.
		for _, d := range kept {
			d.loading = false
			d.reload = true
			d.err = nil
			days = append(days, d)
		}
		// The fresh count of the bucket tells what its kept days hold
		// together: an asset left from a day on screen, and the count the
		// timeline shows takes it in now rather than when the bucket loads
		// again.
		countDays(kept, b.count)
	}
	return days
}

// countDays makes the days of a bucket kept by mergeDays add up to the count
// the server now gives the bucket. The day each asset left is known only when
// the bucket loads again, so the difference goes to the days that still hold
// assets, keeping the count the timeline shows exact meanwhile.
func countDays(days []*timelineDay, count int) {
	sum := 0
	for _, d := range days {
		sum += d.count
	}
	delta := count - sum
	for _, d := range days {
		switch {
		case delta > 0:
			d.count += delta
			delta = 0
		case delta < 0 && d.count > 0:
			n := min(d.count, -delta)
			d.count -= n
			delta += n
		}
		if delta == 0 {
			break
		}
	}
}

// loadTimeline loads a timeline off the UI thread, the user's photos,
// their favorites or an album's days, publishing what it finds through
// app.update. A load that finishes after another started is dropped.
func (a *app) loadTimeline(f *feed) {
	if f.loading || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	f.loading = true
	f.stale = false
	f.err = nil
	f.attempt++
	attempt := f.attempt
	base, token, src := a.login.serverURL, a.login.user.Token, f.source
	go func() {
		days, err := fetchTimelineDays(base, token, src)
		a.update(func() {
			if attempt != f.attempt {
				return
			}
			f.loading = false
			if err != nil {
				f.err = err
				return
			}
			a.keepThumbs(f)
			if f.stale {
				// A change came while this load ran: its answer is old
				// already, and the days it would replace stay until a
				// fresh load comes.
				a.loadTimeline(f)
				return
			}
			f.loaded = true
			// The days already loaded keep their photos while the fresh
			// ones load, so a refresh does not empty the timeline.
			f.days = mergeDays(f.days, days)
			// The top of the timeline comes first, before the list can
			// tell what it shows.
			a.loadDay(f, 0)
			// An album opened for a photo may want the month holding it.
			a.revealAlbumPhoto()
		})
	}()
}

// trashLoads is how many trash times the page asks the server for at once:
// the tiles beyond wait for a later frame, as the thumbnails' do.
var trashLoads = make(chan struct{}, 4)

// requestTrashTime asks when the server's trash took a photo, which its
// tile counts down. Only a few load at once, and a photo the page asked for
// already does not ask again.
func (a *app) requestTrashTime(p *photo) {
	m := &a.main
	if p == nil || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	if _, ok := m.trashAt[p.ID]; ok || m.trashAsked[p.ID] || m.trashAsking[p.ID] {
		return
	}
	select {
	case trashLoads <- struct{}{}:
	default:
		return
	}
	if m.trashAsked == nil {
		m.trashAsked = make(map[string]bool)
	}
	if m.trashAsking == nil {
		m.trashAsking = make(map[string]bool)
	}
	m.trashAsked[p.ID] = true
	m.trashAsking[p.ID] = true
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		at, err := fetchTrashTime(base, token, p.ID)
		// The slot goes before the result is published: the state change
		// that shows it asks the tiles waiting again, and they must find
		// the slot free.
		<-trashLoads
		a.update(func() {
			if u := a.login.user; u == nil || u.Token != token {
				return
			}
			delete(m.trashAsking, p.ID)
			if err == nil && !at.IsZero() {
				if m.trashAt == nil {
					m.trashAt = make(map[string]time.Time, 16)
				}
				m.trashAt[p.ID] = at
			}
			a.changed()
		})
	}()
}

// requestThumbnail loads one photo's thumbnail, for the tile that shows it.
// Only a few load at once; the tiles the budget waits on ask again on a
// later frame.
func (a *app) requestThumbnail(f *feed, p *photo) {
	a.loadThumbnail(p, &f.attempt)
}

// loadThumbnail loads one photo's thumbnail, for the tile that shows it:
// requestThumbnail's, with the loads of the timeline, or those of a page
// of its own, as the picker that adds photos to an album. Only a few load
// at once, and one that arrives after attempt moved on is dropped.
func (a *app) loadThumbnail(p *photo, attempt *int) {
	if a.login.user == nil || a.login.user.Token == "" {
		return
	}
	select {
	case thumbLoads <- struct{}{}:
	default:
		return
	}
	p.loading = true
	current := *attempt
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		bm, err := fetchThumbnail(base, token, p.ID)
		// The slot goes before the result is published: the state change
		// that shows it asks the tiles waiting again, and they must find
		// the slot free.
		<-thumbLoads
		a.update(func() {
			p.loading = false
			if current != *attempt {
				return
			}
			if err != nil {
				p.failed = true
				return
			}
			p.Bm = bm
			a.thumbs.put(p)
		})
	}()
}

// loadPersonThumb loads one person's thumbnail, for the row that shows
// them. Only a few thumbnails load at once; the rows the budget waits on
// ask again on a later frame.
func (a *app) loadPersonThumb(p *person, attempt *int) {
	if p.Bm != nil || p.loading || p.failed || p.Thumb == "" {
		return
	}
	if a.login.user == nil || a.login.user.Token == "" {
		return
	}
	select {
	case thumbLoads <- struct{}{}:
	default:
		return
	}
	p.loading = true
	current := *attempt
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		bm, err := fetchPersonThumbnail(base, token, p.ID)
		// The slot goes before the result is published: the state change
		// that shows it asks the faces waiting again, and they must find
		// the slot free.
		<-thumbLoads
		a.update(func() {
			p.loading = false
			if current != *attempt {
				return
			}
			if err != nil {
				p.failed = true
				return
			}
			p.Bm = bm
		})
	}()
}

// loadAlbumCovers loads the covers of the albums, four at a time.
func (a *app) loadAlbumCovers(f *feed, attempt int, base, token string, albums []*album) {
	var wg sync.WaitGroup
	workers := make(chan struct{}, 4)
	for _, al := range albums {
		if al.Bm != nil || al.Cover == "" {
			continue
		}
		wg.Add(1)
		workers <- struct{}{}
		go func(al *album) {
			defer wg.Done()
			defer func() { <-workers }()
			bm, err := fetchThumbnail(base, token, al.Cover)
			if err != nil {
				return
			}
			a.update(func() {
				if attempt != f.attempt {
					return
				}
				al.Bm = bm
			})
		}(al)
	}
	wg.Wait()
}

// serverName is the address of the server as the sidebar shows it.
func serverName(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Host
}

// initial is the letter of the user's avatar: the first of their name, or
// else of their email.
func initial(name, email string) string {
	for _, s := range []string{name, email} {
		r := []rune(strings.TrimSpace(s))
		if len(r) > 0 {
			return strings.ToUpper(string(r[0]))
		}
	}
	return "?"
}
