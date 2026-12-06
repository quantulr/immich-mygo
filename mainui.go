package main

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/loading"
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

// selectBarMotion is how the selection's bar comes up from the card's edge,
// and goes back down: a spring short enough to answer the tap that opened
// it, with a hint of bounce at the end.
var selectBarMotion = ui.Animation{Spring: ui.SpringOptions{Duration: 260 * time.Millisecond, Bounce: 0.08}}

// photoMatch is the identity a photo's thumbnail shares with its image
// page, which tells the frames that the two are one.
type photoMatch struct{ id string }

// photoFlight is how a photo goes between its thumbnail and the image
// page: from the one's box to the other's, its picture scaled on the way.
func photoFlight(id string) ui.ElementTransition {
	return ui.ElementTransition{
		Duration:     260 * time.Millisecond,
		Ease:         ui.CubicBezier(0.25, 1, 0.5, 1),
		Match:        photoMatch{id},
		Fly:          true,
		ScaleContent: true,
		// Colors is on, leaving Position and Size off: a tile goes where
		// the grid puts it at once, and only the flight moves it.
		Colors: true,
	}
}

// photoStageFlight fades the image page in over the timeline as a photo
// flies in, and the timeline back over it as the photo returns.
var photoStageFlight = ui.ElementTransition{
	Duration: 220 * time.Millisecond,
	Ease:     ui.CubicBezier(0.25, 1, 0.5, 1),
	Enter:    &ui.Motion{},
	Exit:     &ui.Motion{},
	Colors:   true,
}

// section is a page the main window's sidebar leads to.
type section uint8

const (
	sectionPhotos section = iota
	sectionFavorites
	sectionAlbums
	sectionExplore
)

func (s section) title() string {
	switch s {
	case sectionFavorites:
		return locales.CommonFavorites()
	case sectionAlbums:
		return locales.CommonAlbums()
	case sectionExplore:
		return locales.CommonExplore()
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
	grid    ui.GridState
	list    ui.ListState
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
	// searchPersonFace is how wide a face is in the people grid: the panel's
	// content in three columns with two gaps, less a tile's padding. Half of
	// it rounds the face to a circle.
	searchPersonFace = 72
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
	open         bool
	query        string
	focused      bool
	focusPending bool
	// filtersOpen shows the filter panel; filtersGrown tells that its first
	// frame passed, so that it grows downward from nothing. filtersShown
	// tells that this widening opened it once, so that a search submitted
	// from it does not open it again.
	filtersOpen  bool
	filtersGrown bool
	filtersShown bool
	// mediaType and favorite are the filter conditions chosen: 0 for all,
	// 1 for the first choice, and 2 for the second. albumIDs are the albums
	// the search asks for, noAlbum asks for the assets that no album holds,
	// and albumName is the name of the one chosen, which the row shows.
	// albumPick is what the row's drop-down shows, which choosing the picker
	// opens instead of a condition, and albumsTried tells that the albums
	// the picker offers were asked for, once. mode is the way the words are
	// searched, and modeChosen tells that the user chose it rather than the
	// server's machine learning deciding it.
	mediaType   int
	favorite    int
	albumIDs    []string
	noAlbum     bool
	albumName   string
	albumPick   string
	albumsTried bool
	// albumPicker shows the albums in place of the conditions; albumQuery
	// narrows them by name, and albumSearchPending asks the focus of its
	// field until it has it. albumMulti tells that a click adds an album to
	// the choice rather than choosing it alone.
	albumPicker        bool
	albumQuery         string
	albumSearchPending bool
	albumMulti         bool
	// personIDs are the people the search asks for; personPicker shows the
	// people in place of the conditions, personQuery narrows them by name,
	// and personSearchPending asks the focus of its field until it has it.
	// personMulti tells that a click adds a person to the choice rather
	// than choosing them alone.
	personIDs           []string
	personPicker        bool
	personQuery         string
	personSearchPending bool
	personMulti         bool
	mode                int
	modeChosen          bool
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

// albumBackdrop is where an album the image page's details opened returns
// to: the image page it left, the section behind it, and the album that
// page browsed, with the days and the search results it showed.
type albumBackdrop struct {
	viewer    *viewer
	section   section
	album     *album
	albumFeed feed
	results   searchResults
	search    searchState
}

// albumRenameState is the dialog that gives an album of the grid another
// name: the album it renames, the name being typed, and how saving it
// went. seq tells the save in flight from one started after it.
type albumRenameState struct {
	open  bool
	album *album
	value string
	err   string
	busy  bool
	seq   int
}

// albumDeleteState is the alert that asks before an album of the grid is
// deleted from the server.
type albumDeleteState struct {
	open  bool
	album *album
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
	open  bool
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
	list       ui.ListState
	// scrollEnd asks the next build to show the end of the list, where a
	// new upload's files joined the earlier ones.
	scrollEnd bool
	// adding tells that the files are in and the album is taking them.
	adding bool
	// summaryErr and summaryWarn mark how the last upload went, which the
	// title bar's tasks button shows: the error's icon for a failure, and
	// the warning's for files that were already in the trash.
	summaryErr  bool
	summaryWarn bool
}

// selectState is the timeline's choice of many assets at once: the ones
// chosen, the timeline they belong to, and the request that takes them all.
// albumPick shows the albums they can be added to, and trashAsk asks before
// they go to the trash.
type selectState struct {
	on     bool
	chosen ui.Selection[string]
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
	// albumPick shows the albums of the dialog that adds the chosen to one,
	// which its list draws from albumPickList.
	albumPick     bool
	albumPickList ui.ListState
	trashAsk      bool
}

// mainState is the main window: the section shown, and each section's
// content, loaded once and kept.
type mainState struct {
	section   section
	photos    feed
	favorites feed
	albums    feed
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
	albumQuery string
	// albumRename and albumDelete are the dialogs of the grid: the one
	// gives an album another name, the other asks before deleting it.
	albumRename albumRenameState
	albumDelete albumDeleteState
	// albumMenu is the album whose context menu shows.
	albumMenu string
	// upload is a local upload on its way into an album, whose files the
	// task list floats over the window while the title bar's button shows
	// or hides it.
	upload albumUpload
	// selection is the timeline's choice of many assets at once, with the
	// bar that acts on them.
	selection selectState
	// viewer is the image page shown in place of the timeline, or nil.
	viewer *viewer
	// sidebarHidden hides the sidebar, which the card's header then offers
	// to bring back. sidebarProgress is how far it shows this frame, 0 to
	// 1, which the header reads.
	sidebarHidden   bool
	sidebarProgress float32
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

func (m *mainState) current() *feed {
	switch m.section {
	case sectionFavorites:
		return &m.favorites
	case sectionAlbums:
		if m.albumOpen != nil {
			return &m.albumFeed
		}
		return &m.albums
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
	// favoritesOnIcon is the heart filled, for the asset that is one.
	favoritesOnIcon = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="currentColor"><path d="M8 13.1S2.6 9.8 2.6 6.2A3 3 0 0 1 8 4.3a3 3 0 0 1 5.4 1.9c0 3.6-5.4 6.9-5.4 6.9z"/></svg>`))
	albumsIcon      = svgIcon(`<rect x="2.5" y="3.5" width="11" height="9" rx="2"/><path d="M2.5 10l3-2.4 2.4 1.9 2-1.4 3.6 2.4"/>`)
	exploreIcon     = svgIcon(`<circle cx="8" cy="8" r="5.6"/><path d="M6.1 9.9l1.2-3.5 3.5-1.2-1.2 3.5z"/>`)
	filterIcon      = svgIcon(`<path d="M2.8 3.4h10.4L9.1 8.2v4.4l-2.2 1.1V8.2z"/>`)
	addPhotosIcon   = svgIcon(`<rect x="1.8" y="2.8" width="8.6" height="8.6" rx="1.6"/><path d="M1.8 9l2.5-2.1 2.1 1.7 1.6-1.2 2.4 1.8"/><path d="M12.4 8.4v5.2"/><path d="M9.8 11h5.2"/>`)
	minusPhotosIcon = svgIcon(`<rect x="1.8" y="2.8" width="8.6" height="8.6" rx="1.6"/><path d="M1.8 9l2.5-2.1 2.1 1.7 1.6-1.2 2.4 1.8"/><path d="M9.8 11h5.2"/>`)
	uploadIcon      = svgIcon(`<path d="M8 10.4V2.8"/><path d="M5.1 5.6L8 2.7l2.9 2.9"/><path d="M2.9 9.6v2.5a1.4 1.4 0 0 0 1.4 1.4h7.4a1.4 1.4 0 0 0 1.4-1.4V9.6"/>`)
	renameIcon      = svgIcon(`<path d="M3.1 12.9l.8-3.1 7.3-7.3a1.5 1.5 0 0 1 2.1 0l.2.2a1.5 1.5 0 0 1 0 2.1l-7.3 7.3z"/><path d="M9.8 3.9l2.3 2.3"/>`)
	deleteIcon      = svgIcon(`<path d="M3.2 4.6h9.6"/><path d="M6.4 4.6V3.4a.9.9 0 0 1 .9-.9h1.4a.9.9 0 0 1 .9.9v1.2"/><path d="M4.7 4.6l.6 8a1 1 0 0 0 1 .9h3.4a1 1 0 0 0 1-.9l.6-8"/><path d="M6.8 7v4"/><path d="M9.2 7v4"/>`)
	searchIcon      = svgIcon(`<circle cx="7.1" cy="7.1" r="4.1"/><path d="M10.2 10.2l3.3 3.3"/>`)
	signOutIcon     = svgIcon(`<path d="M6.6 3H4.7A1.7 1.7 0 0 0 3 4.7v6.6A1.7 1.7 0 0 0 4.7 13h1.9"/><path d="M10.2 5.4L12.8 8l-2.6 2.6"/><path d="M6.6 8h6.2"/>`)
	errorIcon       = svgIcon(`<circle cx="8" cy="8" r="5.6"/><path d="M8 5.2v3.4"/><path d="M8 10.9v.1"/>`)
	sidebarIcon     = svgIcon(`<rect x="2" y="3" width="12" height="10" rx="2"/><path d="M6 3v10"/>`)
	settingsIcon    = svgIcon(`<path d="M2.6 5h3.1"/><path d="M9.1 5h4.3"/><path d="M2.6 11h6.3"/><path d="M12.5 11h.9"/><circle cx="7.7" cy="5" r="1.5"/><circle cx="10.9" cy="11" r="1.5"/>`)
	appearanceIcon  = svgIcon(`<circle cx="8" cy="8" r="3.1"/><path d="M8 1.8v1.4"/><path d="M8 12.8v1.4"/><path d="M1.8 8h1.4"/><path d="M12.8 8h1.4"/><path d="M3.6 3.6l1 1"/><path d="M11.4 11.4l1 1"/><path d="M12.4 3.6l-1 1"/><path d="M4.6 11.4l-1 1"/>`)
	backIcon        = svgIcon(`<path d="M9.8 3.5L5.3 8l4.5 4.5"/><path d="M5.5 8h7"/>`)
	forwardIcon     = svgIcon(`<path d="M6.2 3.5L10.7 8l-4.5 4.5"/><path d="M10.5 8h-7"/>`)
	chevronDownIcon = svgIcon(`<path d="M4.2 6.3L8 10l3.8-3.7"/>`)
	checkIcon       = svgIcon(`<path d="M3.3 8.4l3.1 3.1 6.3-7"/>`)
	personIcon      = svgIcon(`<circle cx="8" cy="5.3" r="2.6"/><path d="M3.2 13.3a4.8 4.8 0 0 1 9.6 0"/>`)
	selectIcon      = svgIcon(`<rect x="2.5" y="2.5" width="11" height="11" rx="3"/><path d="M5.3 8.2l1.8 1.8 3.5-3.9"/>`)
	copyIcon        = svgIcon(`<rect x="5.8" y="5.8" width="7.4" height="7.4" rx="1.3"/><path d="M4.6 10.2H4.1A1.5 1.5 0 0 1 2.6 8.7V4.1A1.5 1.5 0 0 1 4.1 2.6h4.6a1.5 1.5 0 0 1 1.5 1.5v.5"/>`)
	minusIcon       = svgIcon(`<path d="M4 8h8"/>`)
	plusIcon        = svgIcon(`<path d="M8 4v8"/><path d="M4 8h8"/>`)
	infoIcon        = svgIcon(`<circle cx="8" cy="8" r="5.6"/><path d="M8 7.2v3.4"/><path d="M8 4.9v.1"/>`)
	brokenImageIcon = svgIcon(`<rect x="1.8" y="2.8" width="12.4" height="10.4" rx="2"/><circle cx="5.3" cy="6.2" r="1"/><path d="M1.8 11.6l3-2.7 2.3 1.8"/><path d="M9.3 2.8L8 5.7l1.7 1.5-1.5 1.9 1.4 1.7-.9 2.4"/>`)
	playIcon        = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><path d="M5 3.4l7 4.6-7 4.6z" fill="currentColor"/></svg>`))
	pauseIcon       = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><path d="M4.6 3.2h2.2v9.6H4.6zM9.2 3.2h2.2v9.6H9.2z" fill="currentColor"/></svg>`))
	livePhotoIcon   = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 109.9608154296875 110.1083984375"><g transform="matrix(1 0 0 1 -8.740190429687573 90.2841796875)"><path d="M 63.7207 -90.1367 C 62.3047 -90.1367 61.0352 -88.8672 61.0352 -87.4023 C 61.0352 -85.9863 62.3047 -84.7656 63.7207 -84.7656 C 65.2344 -84.7656 66.4062 -85.9863 66.4062 -87.4023 C 66.4062 -88.8672 65.2344 -90.1367 63.7207 -90.1367 Z M 54.5898 -89.3555 C 53.1738 -89.3555 51.9043 -88.0371 51.9043 -86.5723 C 51.9043 -85.1562 53.1738 -83.9355 54.5898 -83.9355 C 56.1523 -83.9355 57.2754 -85.1562 57.2754 -86.5723 C 57.2754 -88.0371 56.1523 -89.3555 54.5898 -89.3555 Z M 72.8516 -89.3555 C 71.2891 -89.3555 70.166 -88.0371 70.166 -86.5723 C 70.166 -85.1562 71.2891 -83.9355 72.8516 -83.9355 C 74.2676 -83.9355 75.5371 -85.1562 75.5371 -86.5723 C 75.5371 -88.0371 74.2676 -89.3555 72.8516 -89.3555 Z M 45.8008 -87.0117 C 44.3848 -87.0117 43.1152 -85.6934 43.1152 -84.2285 C 43.1152 -82.8125 44.3848 -81.5918 45.8008 -81.5918 C 47.3633 -81.5918 48.4863 -82.8125 48.4863 -84.2285 C 48.4863 -85.6934 47.3633 -87.0117 45.8008 -87.0117 Z M 81.6406 -87.0117 C 80.0781 -87.0117 78.9062 -85.6934 78.9062 -84.2285 C 78.9062 -82.8125 80.0781 -81.5918 81.6406 -81.5918 C 83.0566 -81.5918 84.3262 -82.8125 84.3262 -84.2285 C 84.3262 -85.6934 83.0566 -87.0117 81.6406 -87.0117 Z M 37.5488 -83.1055 C 36.1328 -83.1055 34.8633 -81.8359 34.8633 -80.3711 C 34.8633 -78.9551 36.1328 -77.7344 37.5488 -77.7344 C 39.1113 -77.7344 40.2344 -78.9551 40.2344 -80.3711 C 40.2344 -81.8359 39.1113 -83.1055 37.5488 -83.1055 Z M 89.8926 -83.1055 C 88.3301 -83.1055 87.1582 -81.8359 87.1582 -80.3711 C 87.1582 -78.9551 88.3301 -77.7344 89.8926 -77.7344 C 91.3086 -77.7344 92.5781 -78.9551 92.5781 -80.3711 C 92.5781 -81.8359 91.3086 -83.1055 89.8926 -83.1055 Z M 30.0293 -77.8809 C 28.6621 -77.8809 27.3438 -76.6113 27.3438 -75.1465 C 27.3438 -73.7305 28.6621 -72.5098 30.0293 -72.5098 C 31.5918 -72.5098 32.7637 -73.7305 32.7637 -75.1465 C 32.7637 -76.6113 31.5918 -77.8809 30.0293 -77.8809 Z M 97.3633 -77.8809 C 95.8496 -77.8809 94.6777 -76.6113 94.6777 -75.1465 C 94.6777 -73.7305 95.8496 -72.5098 97.3633 -72.5098 C 98.7793 -72.5098 100.098 -73.7305 100.098 -75.1465 C 100.098 -76.6113 98.7793 -77.8809 97.3633 -77.8809 Z M 63.7207 4.88281 C 85.8398 4.88281 103.76 -12.9883 103.76 -35.1562 C 103.76 -57.1777 85.7422 -75.1465 63.7207 -75.1465 C 41.5039 -75.1465 23.6816 -57.2754 23.6816 -35.1562 C 23.6816 -12.8418 41.4551 4.88281 63.7207 4.88281 Z M 23.6328 -71.4355 C 22.2168 -71.4355 20.8984 -70.166 20.8984 -68.7012 C 20.8984 -67.2852 22.2168 -66.0645 23.6328 -66.0645 C 25.1465 -66.0645 26.3184 -67.2852 26.3184 -68.7012 C 26.3184 -70.166 25.1465 -71.4355 23.6328 -71.4355 Z M 103.809 -71.4355 C 102.295 -71.4355 101.123 -70.166 101.123 -68.7012 C 101.123 -67.2852 102.295 -66.0645 103.809 -66.0645 C 105.225 -66.0645 106.543 -67.2852 106.543 -68.7012 C 106.543 -70.166 105.225 -71.4355 103.809 -71.4355 Z M 63.7207 -0.488281 C 44.3848 -0.488281 29.0527 -15.8203 29.0527 -35.1562 C 29.0527 -54.3457 44.5312 -69.7754 63.7207 -69.7754 C 82.8125 -69.7754 98.3398 -54.248 98.3398 -35.1562 C 98.3398 -15.918 82.9102 -0.488281 63.7207 -0.488281 Z M 18.4082 -63.9648 C 16.9922 -63.9648 15.7227 -62.6465 15.7227 -61.1816 C 15.7227 -59.7656 16.9922 -58.5449 18.4082 -58.5449 C 19.9219 -58.5449 21.0938 -59.7656 21.0938 -61.1816 C 21.0938 -62.6465 19.9219 -63.9648 18.4082 -63.9648 Z M 109.033 -63.9648 C 107.52 -63.9648 106.348 -62.6465 106.348 -61.1816 C 106.348 -59.7656 107.52 -58.5449 109.033 -58.5449 C 110.449 -58.5449 111.719 -59.7656 111.719 -61.1816 C 111.719 -62.6465 110.449 -63.9648 109.033 -63.9648 Z M 14.5508 -55.6641 C 13.1348 -55.6641 11.8652 -54.3945 11.8652 -52.9297 C 11.8652 -51.5137 13.1348 -50.293 14.5508 -50.293 C 16.1133 -50.293 17.2363 -51.5137 17.2363 -52.9297 C 17.2363 -54.3945 16.1133 -55.6641 14.5508 -55.6641 Z M 112.891 -55.6641 C 111.328 -55.6641 110.205 -54.3945 110.205 -52.9297 C 110.205 -51.5137 111.328 -50.293 112.891 -50.293 C 114.307 -50.293 115.576 -51.5137 115.576 -52.9297 C 115.576 -54.3945 114.307 -55.6641 112.891 -55.6641 Z M 51.9043 -22.168 C 51.9043 -19.3848 53.8574 -18.3594 56.543 -19.873 L 78.9551 -32.666 C 81.2988 -33.9844 81.2988 -36.377 78.9551 -37.6953 L 56.543 -50.5371 C 53.9062 -52.002 51.9043 -51.0254 51.9043 -48.2422 Z M 12.207 -46.9238 C 10.791 -46.9238 9.52148 -45.6055 9.52148 -44.1406 C 9.52148 -42.7246 10.791 -41.5039 12.207 -41.5039 C 13.7695 -41.5039 14.9414 -42.7246 14.9414 -44.1406 C 14.9414 -45.6055 13.7695 -46.9238 12.207 -46.9238 Z M 115.234 -46.9238 C 113.672 -46.9238 112.5 -45.6055 112.5 -44.1406 C 112.5 -42.7246 113.672 -41.5039 115.234 -41.5039 C 116.65 -41.5039 117.92 -42.7246 117.92 -44.1406 C 117.92 -45.6055 116.65 -46.9238 115.234 -46.9238 Z M 116.016 -37.8418 C 114.453 -37.8418 113.281 -36.5723 113.281 -35.1074 C 113.281 -33.6914 114.453 -32.4707 116.016 -32.4707 C 117.432 -32.4707 118.701 -33.6914 118.701 -35.1074 C 118.701 -36.5723 117.432 -37.8418 116.016 -37.8418 Z M 11.4258 -37.8418 C 10.0098 -37.8418 8.74023 -36.5723 8.74023 -35.1074 C 8.74023 -33.6914 10.0098 -32.4707 11.4258 -32.4707 C 12.9883 -32.4707 14.1113 -33.6914 14.1113 -35.1074 C 14.1113 -36.5723 12.9883 -37.8418 11.4258 -37.8418 Z M 12.207 -23.3887 C 13.7695 -23.3887 14.9414 -24.6582 14.9414 -26.123 C 14.9414 -27.5391 13.7695 -28.7598 12.207 -28.7598 C 10.791 -28.7598 9.52148 -27.5391 9.52148 -26.123 C 9.52148 -24.6582 10.791 -23.3887 12.207 -23.3887 Z M 115.234 -23.3887 C 116.65 -23.3887 117.92 -24.6582 117.92 -26.123 C 117.92 -27.5391 116.65 -28.7598 115.234 -28.7598 C 113.672 -28.7598 112.5 -27.5391 112.5 -26.123 C 112.5 -24.6582 113.672 -23.3887 115.234 -23.3887 Z M 14.5508 -14.5996 C 16.1133 -14.5996 17.2363 -15.918 17.2363 -17.3828 C 17.2363 -18.7988 16.1133 -20.0195 14.5508 -20.0195 C 13.1348 -20.0195 11.8652 -18.7988 11.8652 -17.3828 C 11.8652 -15.918 13.1348 -14.5996 14.5508 -14.5996 Z M 112.891 -14.5996 C 114.307 -14.5996 115.576 -15.918 115.576 -17.3828 C 115.576 -18.7988 114.307 -20.0195 112.891 -20.0195 C 111.328 -20.0195 110.205 -18.7988 110.205 -17.3828 C 110.205 -15.918 111.328 -14.5996 112.891 -14.5996 Z M 18.4082 -6.34766 C 19.9219 -6.34766 21.0938 -7.61719 21.0938 -9.08203 C 21.0938 -10.498 19.9219 -11.7188 18.4082 -11.7188 C 16.9922 -11.7188 15.7227 -10.498 15.7227 -9.08203 C 15.7227 -7.61719 16.9922 -6.34766 18.4082 -6.34766 Z M 109.033 -6.34766 C 110.449 -6.34766 111.719 -7.61719 111.719 -9.08203 C 111.719 -10.498 110.449 -11.7188 109.033 -11.7188 C 107.52 -11.7188 106.348 -10.498 106.348 -9.08203 C 106.348 -7.61719 107.52 -6.34766 109.033 -6.34766 Z M 23.6328 1.12305 C 25.1465 1.12305 26.3184 -0.146484 26.3184 -1.61133 C 26.3184 -3.02734 25.1465 -4.24805 23.6328 -4.24805 C 22.2168 -4.24805 20.8984 -3.02734 20.8984 -1.61133 C 20.8984 -0.146484 22.2168 1.12305 23.6328 1.12305 Z M 103.809 1.12305 C 105.225 1.12305 106.543 -0.146484 106.543 -1.61133 C 106.543 -3.02734 105.225 -4.24805 103.809 -4.24805 C 102.295 -4.24805 101.123 -3.02734 101.123 -1.61133 C 101.123 -0.146484 102.295 1.12305 103.809 1.12305 Z M 30.0293 7.61719 C 31.5918 7.61719 32.7637 6.29883 32.7637 4.83398 C 32.7637 3.41797 31.5918 2.19727 30.0293 2.19727 C 28.6621 2.19727 27.3438 3.41797 27.3438 4.83398 C 27.3438 6.29883 28.6621 7.61719 30.0293 7.61719 Z M 97.3633 7.61719 C 98.7793 7.61719 100.098 6.29883 100.098 4.83398 C 100.098 3.41797 98.7793 2.19727 97.3633 2.19727 C 95.8496 2.19727 94.6777 3.41797 94.6777 4.83398 C 94.6777 6.29883 95.8496 7.61719 97.3633 7.61719 Z M 37.5488 12.793 C 39.1113 12.793 40.2344 11.5234 40.2344 10.0586 C 40.2344 8.64258 39.1113 7.42188 37.5488 7.42188 C 36.1328 7.42188 34.8633 8.64258 34.8633 10.0586 C 34.8633 11.5234 36.1328 12.793 37.5488 12.793 Z M 89.8926 12.793 C 91.3086 12.793 92.5781 11.5234 92.5781 10.0586 C 92.5781 8.64258 91.3086 7.42188 89.8926 7.42188 C 88.3301 7.42188 87.1582 8.64258 87.1582 10.0586 C 87.1582 11.5234 88.3301 12.793 89.8926 12.793 Z M 45.8008 16.6992 C 47.3633 16.6992 48.4863 15.4297 48.4863 13.9648 C 48.4863 12.5488 47.3633 11.2793 45.8008 11.2793 C 44.3848 11.2793 43.1152 12.5488 43.1152 13.9648 C 43.1152 15.4297 44.3848 16.6992 45.8008 16.6992 Z M 81.6406 16.6992 C 83.0566 16.6992 84.3262 15.4297 84.3262 13.9648 C 84.3262 12.5488 83.0566 11.2793 81.6406 11.2793 C 80.0781 11.2793 78.9062 12.5488 78.9062 13.9648 C 78.9062 15.4297 80.0781 16.6992 81.6406 16.6992 Z M 54.5898 19.043 C 56.1523 19.043 57.2754 17.7734 57.2754 16.3086 C 57.2754 14.8926 56.1523 13.6719 54.5898 13.6719 C 53.1738 13.6719 51.9043 14.8926 51.9043 16.3086 C 51.9043 17.7734 53.1738 19.043 54.5898 19.043 Z M 72.8516 19.043 C 74.2676 19.043 75.5371 17.7734 75.5371 16.3086 C 75.5371 14.8926 74.2676 13.6719 72.8516 13.6719 C 71.2891 13.6719 70.166 14.8926 70.166 16.3086 C 70.166 17.7734 71.2891 19.043 72.8516 19.043 Z M 63.7207 19.8242 C 65.2344 19.8242 66.4062 18.5547 66.4062 17.0898 C 66.4062 15.6738 65.2344 14.4531 63.7207 14.4531 C 62.3047 14.4531 61.0352 15.6738 61.0352 17.0898 C 61.0352 18.5547 62.3047 19.8242 63.7207 19.8242 Z"></path></g></svg>`))
	soundIcon       = svgIcon(`<path d="M3 6.1h2.3L8.6 3.4v9.2L5.3 9.9H3z"/><path d="M10.8 6.3a2.4 2.4 0 0 1 0 3.4"/><path d="M12.4 4.9a4.7 4.7 0 0 1 0 6.2"/>`)
	mutedIcon       = svgIcon(`<path d="M3 6.1h2.3L8.6 3.4v9.2L5.3 9.9H3z"/><path d="M11 6.4l3 3.2"/><path d="M14 6.4l-3 3.2"/>`)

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
func (a *app) mainView(c *ui.Context) {
	t := c.Theme()
	row := ui.Row(c).Fill().AlignItems(ui.Stretch).Background(windowTint(t))
	progress := row.AnimateTo("sidebar", b2f(!a.main.sidebarHidden), sidebarMotion)
	a.main.sidebarProgress = progress
	sideW := float32(math.Round(float64(sidebarWidth * min(max(progress, 0), 1))))
	row.Children(func() {
		ui.Row(c).Width(sideW).Shrink(0).AlignItems(ui.Stretch).ClipX().Children(func() {
			// The tint and the drag area belong to this column, which the
			// row stretches to the window's height: a column of its own
			// would be no taller than what the sidebar lists.
			ui.Column(c).Width(sidebarWidth).Shrink(0).DragWindow().
				Padding(0, 10, 10, 10).Margin(0, 0, 0, sideW-sidebarWidth).
				Opacity(0.4 + 0.6*progress).Children(func() {
				a.mainSidebar(c)
			})
		})
		ui.Column(c).Grow(1).MinWidth(0).Padding(8).DragWindow().Clip().Children(func() {
			ui.Column(c).Grow(1).MinHeight(0).Radius(12).Background(cardFace(t)).
				Border(1, t.Border).Clip().Children(func() {
				a.cardHeader(c)
				a.cardBody(c)
				a.selectBar(c)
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

// windowTint is the window's fill behind the sidebar and around the card:
// one color for all that is not content, a shade off the card's in the
// light, the theme's background in the dark.
func windowTint(t *ui.Theme) ui.Color {
	if t.Dark {
		return t.Background
	}
	return ui.Hex("#eceef4")
}

// cardFace is the card's fill: white in the light, the theme's surface in
// the dark, where it stands above the window.
func cardFace(t *ui.Theme) ui.Color {
	if t.Dark {
		return t.Surface
	}
	return t.Background
}

// rowHover is what a sidebar row's fill becomes under the pointer.
func rowHover(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(255, 255, 255, 0.06)
	}
	return ui.RGBA(0, 0, 0, 0.045)
}

// rowPress is what a sidebar row's fill becomes while the pointer holds it.
func rowPress(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(255, 255, 255, 0.10)
	}
	return ui.RGBA(0, 0, 0, 0.08)
}

// mainSidebar lists where the app goes, and who is signed in, in the
// column mainView wraps.
func (a *app) mainSidebar(c *ui.Context) {
	t := c.Theme()
	bar := c.TitleBar()
	// The room the traffic lights take on macOS, before the header's own
	// edge; the window controls elsewhere sit over the card's header.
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
			ui.Text(c, serverName(a.login.serverURL)).FontSize(11).TextColor(t.TextMuted).
				SingleLine().Ellipsis("…")
		})
		a.iconButton(c, sidebarIcon, locales.AppHideSidebar(), a.toggleSidebar)
	})
	ui.Column(c).Gap(2).Margin(8, 0, 0, 0).Children(func() {
		a.sideSection(c, sectionPhotos, photosIcon)
		a.sideSection(c, sectionFavorites, favoritesIcon)
		a.sideSection(c, sectionAlbums, albumsIcon)
		a.sideSection(c, sectionExplore, exploreIcon)
	})
	ui.Spacer(c)
	if a.login.storageErr != "" {
		ui.Text(c, a.login.storageErr).FontSize(11).TextColor(t.Warning).
			MaxWidth(220).Margin(0, 0, 8, 0)
	}
	a.sideUser(c)
}

// sideSection is a row of the sidebar: a page of the app.
func (a *app) sideSection(c *ui.Context, s section, icon *ui.SVG) {
	t := c.Theme()
	selected := a.main.section == s
	row := ui.Row(c).Height(34).Padding(0, 10).Gap(9).Radius(7).AlignItems(ui.Center).Label(s.title())
	switch {
	case selected:
		row.Background(cardFace(t)).Border(1, t.Border)
	case row.Pressed():
		row.Background(rowPress(t))
	case row.Hovered():
		row.Background(rowHover(t))
	}
	fg := t.TextMuted
	if selected {
		fg = t.Text
	}
	row.Children(func() {
		iconFg := fg
		if selected {
			iconFg = t.Accent
		}
		ui.Icon(c, icon).Size(15, 15).TextColor(iconFg)
		ui.Text(c, s.title()).FontSize(13.5).TextColor(fg)
	})
	if row.Clicked() {
		a.selectSection(s)
	}
}

// sideUser shows who is signed in, and signs them out.
func (a *app) sideUser(c *ui.Context) {
	t := c.Theme()
	name, email := locales.AppUserYou(), ""
	if a.login.user != nil {
		if a.login.user.Name != "" {
			name = a.login.user.Name
		}
		email = a.login.user.Email
	}
	ui.Row(c).Height(42).Padding(0, 6).Gap(9).AlignItems(ui.Center).Children(func() {
		avatar := ui.Box(c).Size(28, 28).Radius(14).Clip().Center()
		if bm := a.main.avatar; bm != nil {
			avatar.Children(func() {
				ui.Image(c, bm).Fill().Fit(ui.Cover).Label(locales.AppAvatar())
			})
		} else {
			avatar.Background(t.Accent).Children(func() {
				ui.Text(c, initial(name, email)).FontSize(12).Bold().TextColor(t.AccentText)
			})
		}
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, name).FontSize(12.5).SingleLine().Ellipsis("…")
			if email != "" {
				ui.Text(c, email).FontSize(10.5).TextColor(t.TextMuted).SingleLine().Ellipsis("…")
			}
		})
		a.iconButton(c, settingsIcon, locales.CommonSettings(), a.openSettings)
		b := ui.ButtonBase(c).Size(26, 26).Radius(6).Center().Label(locales.AppSignOut()).Tooltip(locales.AppSignOut())
		if b.Pressed() {
			b.Background(t.SurfacePressed)
		} else if b.Hovered() {
			b.Background(t.SurfaceHover)
		}
		b.Children(func() { ui.Icon(c, signOutIcon).Size(15, 15).TextColor(t.TextMuted) })
		if b.Clicked() {
			a.signOut()
		}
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
func (a *app) cardHeader(c *ui.Context) {
	t := c.Theme()
	p := a.main.sidebarProgress
	pad := 18 + 34*(1-p)
	viewer := a.main.viewer
	viewerOpen := viewer != nil
	resultsOpen := !viewerOpen && a.main.results.open
	album := a.main.albumOpen
	albumOpen := !viewerOpen && !resultsOpen && a.main.section == sectionAlbums && album != nil
	h := ui.Row(c).Height(headerH).Shrink(0).Padding(0, 12, 0, pad).Gap(8).AlignItems(ui.Center).DragWindow()
	var taskAnchor ui.Element
	h.Children(func() {
		if p < 0.5 {
			ui.Row(c).Absolute().Left(6).Top(0).Bottom(0).AlignItems(ui.Center).
				Opacity(1 - 2*p).Children(func() {
				a.iconButton(c, sidebarIcon, locales.AppShowSidebar(), a.toggleSidebar)
			})
		}
		title := a.main.section.title()
		var week, count string
		pickerOpen := a.pickingForAlbum()
		switch {
		case pickerOpen:
			a.iconButton(c, backIcon, locales.AppCancelAdd(), a.cancelAlbumPick)
			title = locales.AppPickPhotos()
		case viewerOpen:
			back := locales.AppBackTimeline()
			if viewer.feed == &a.main.results.feed {
				back = locales.AppBackResults()
			}
			a.iconButton(c, backIcon, back, a.closeViewer)
			title, week = a.viewerCaption()
			count = a.viewerCounter()
		case albumOpen:
			back := locales.AppBackAlbum()
			if a.main.albumBack != nil {
				back = locales.AppBackPhoto()
			}
			a.iconButton(c, backIcon, back, a.closeAlbum)
			title = album.Name
			if n := a.albumCount(); n > 0 {
				count = locales.CountItems(n)
			}
		case resultsOpen:
			a.iconButton(c, backIcon, locales.AppBack(), a.closeSearch)
			title = locales.CommonSearch()
			if n := a.main.results.total; n > 0 {
				count = locales.CountItems(n)
			}
		case a.main.section == sectionExplore && a.main.explore.open != exploreHome:
			a.iconButton(c, backIcon, locales.AppBackExplore(), a.closeExplorePage)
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
		ui.Text(c, title).FontSize(15).FontWeight(600).
			SingleLine().Ellipsis("…").Shrink(1).MinWidth(0)
		if week != "" {
			ui.Text(c, week).FontSize(11.5).TextColor(t.TextMuted)
		}
		if count != "" {
			ui.Text(c, count).FontSize(11.5).TextColor(t.TextMuted)
		}
		if len(a.main.upload.files) > 0 {
			taskAnchor = a.uploadStatusButton(c)
		}
		if a.refreshing() {
			// The page loads: the body keeps what it showed or shows
			// its own loading state, and the title bar tells it too.
			loading.BouncingDots(c, loading.Options{Size: 12, Color: t.TextMuted}).
				Label(locales.AppRefreshing())
		}
		ui.Spacer(c)
		if albumOpen && !pickerOpen {
			// An open album takes more photos: from the library, chosen on
			// its own timeline, and from the disk.
			a.iconButton(c, addPhotosIcon, locales.AppAddPhotos(), func() { a.beginAlbumAdd(album) })
			a.iconButton(c, uploadIcon, locales.AppUploadPhotos(), func() { a.beginAlbumUpload(album) })
		}
		if !pickerOpen {
			if a.main.section == sectionExplore && a.main.explore.open == exploreOpenMemories {
				a.memoriesFilterControl(c)
			}
			a.searchControl(c)
		}
		if viewerOpen {
			a.favoriteButton(c, viewer)
			a.detailsButton(c, viewer.showDetails)
		} else if !pickerOpen && a.timelineShown() {
			a.selectButton(c)
		}
		if ownControls {
			ui.Box(c).Width(controlsW + 6)
		}
	})
	// The task list floats over the window, below the button that shows
	// and hides it.
	a.uploadTasks(c, taskAnchor)
}

// refreshing tells that the page the title bar names is loading: its old
// content stays while the server's answer comes.
func (a *app) refreshing() bool {
	switch {
	case a.pickingForAlbum():
		return a.main.photos.loading
	case a.main.viewer != nil || a.main.results.open:
		return false
	case a.main.section == sectionExplore:
		return a.main.explore.loading || (a.main.people.loading && !a.main.people.loaded)
	default:
		return a.main.current().loading
	}
}

// uploadStatusButton is the title bar's way into the upload tasks: it
// counts the files and tells while they are on their way, and shows or
// hides their list. It exists only while there are tasks.
func (a *app) uploadStatusButton(c *ui.Context) ui.Element {
	t := c.Theme()
	u := &a.main.upload
	tip := locales.AppShowTaskList()
	if u.open {
		tip = locales.AppHideTaskList()
	}
	words := locales.UploadTaskCount(len(u.files))
	switch {
	case u.adding:
		words = locales.AddingToAlbum()
	case u.busy:
		words = locales.UploadProgressCount(u.done, u.total)
	}
	b := ui.ButtonBase(c.Key("upload-tasks-button")).Height(22).
		Padding(0, 6).Gap(6).Radius(6).Label(locales.LabelWithTip(words, tip)).Tooltip(tip)
	b.AlignItems(ui.Center)
	switch {
	case b.Pressed():
		b.Background(t.SurfacePressed)
	case u.open:
		b.Background(t.SurfaceHover)
	case b.Hovered():
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		switch {
		case u.busy:
			ui.Spinner(c).Size(11, 11).Label(locales.UploadUploading())
		case u.summaryErr:
			ui.Icon(c, errorIcon).Size(12, 12).TextColor(t.Danger)
		case u.summaryWarn:
			ui.Icon(c, errorIcon).Size(12, 12).TextColor(t.Warning)
		default:
			ui.Icon(c, uploadIcon).Size(12, 12).TextColor(t.TextMuted)
		}
		ui.Text(c, words).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
	})
	if b.Clicked() {
		u.open = !u.open
	}
	return b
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

// toggleSidebar hides the sidebar, or brings it back.
func (a *app) toggleSidebar() {
	a.main.sidebarHidden = !a.main.sidebarHidden
}

// iconButton is a quiet square button with an icon, as in a toolbar.
func (a *app) iconButton(c *ui.Context, icon *ui.SVG, label string, fn func()) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Size(28, 26).Radius(6).Center().Label(label).Tooltip(label)
	if b.Pressed() {
		b.Background(t.SurfacePressed)
	} else if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() { ui.Icon(c, icon).Size(15, 15).TextColor(t.TextMuted) })
	if b.Clicked() {
		fn()
	}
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
func (a *app) selectButton(c *ui.Context) {
	t := c.Theme()
	if !a.main.selection.on {
		a.iconButton(c, selectIcon, locales.AppPickPhotos(), a.beginSelect)
		return
	}
	b := ui.ButtonBase(c).Size(28, 26).Radius(6).Center().Label(locales.AppDoneSelecting()).Tooltip(locales.AppDoneSelecting())
	switch {
	case b.Pressed():
		b.Background(t.Accent.Alpha(0.26))
	case b.Hovered():
		b.Background(t.Accent.Alpha(0.2))
	default:
		b.Background(t.Accent.Alpha(0.14))
	}
	b.Children(func() { ui.Icon(c, checkIcon).Size(15, 15).TextColor(t.Accent) })
	if b.Clicked() {
		a.endSelectShown()
	}
}

// windowControls are the window's minimize, maximize and close buttons,
// which the hidden title bar leaves the view to draw (ownControls), as
// kero draws its own: over the card's header in the main view, and at the
// login window's top right. The settings window draws them too.
func (a *app) windowControls(c *ui.Context, win *mygo.Window) {
	if !ownControls {
		return
	}
	t := c.Theme()
	top, right := float32(barMid-13), float32(18)
	if win == a.win && a.login.stage != stageSignedIn {
		top, right = 10, 10
	}
	ui.Row(c).Absolute().Right(right).Top(top).Gap(2).AlignItems(ui.Center).DragWindow().Children(func() {
		a.controlButtons(c, t, win)
	})
}

// controlButtons are the window controls' three buttons.
func (a *app) controlButtons(c *ui.Context, t *ui.Theme, win *mygo.Window) {
	minimize := a.controlButton(c, t, minimizeIcon, locales.AppMinimize())
	if minimize.Clicked() && win != nil {
		win.Minimize()
	}

	maximized := win != nil && win.IsMaximized()
	icon, label := maximizeIcon, locales.AppMaximize()
	if maximized {
		icon, label = restoreIcon, locales.AppRestore()
	}
	maximize := a.controlButton(c, t, icon, label)
	// The system's maximize button for the pointer, which brings Windows
	// 11's snap layouts as it rests there.
	maximize.MaximizeButton()
	if maximize.Clicked() && win != nil {
		if maximized {
			win.Unmaximize()
		} else {
			win.Maximize()
		}
	}

	close := ui.ButtonBase(c).Size(28, 26).Radius(6).Center().Label(locales.AppCloseWindow()).Tooltip(locales.AppCloseWindow())
	fg := t.TextMuted
	if close.Hovered() || close.Pressed() {
		close.Background(t.Danger)
		fg = ui.Hex("#ffffff")
	}
	close.Children(func() { ui.Icon(c, closeIcon).Size(15, 15).TextColor(fg) })
	if close.Clicked() && win != nil {
		win.Close()
	}
}

// searchControl is the header's search button: clicking the magnifying
// glass expands it into a search field, which closes when it loses the
// focus while empty; once widened, the field opens a panel of filter
// conditions beneath itself.
func (a *app) searchControl(c *ui.Context) {
	s := &a.main.search
	t := c.Theme()
	row := ui.Row(c.Key("header-search")).Height(28).Shrink(0).
		ClipX().AlignItems(ui.Center)
	progress := row.AnimateTo("expanded", b2f(s.open), searchMotion)
	row.Width(28 + (searchWidth-28)*progress).Children(func() {
		if !s.open && progress < 0.01 {
			b := ui.ButtonBase(c).Size(28, 26).Radius(6).Center().
				Label(locales.CommonSearch()).Tooltip(locales.AppSearchPhotos())
			if b.Pressed() {
				b.Background(t.SurfacePressed)
			} else if b.Hovered() {
				b.Background(t.SurfaceHover)
			}
			b.Children(func() {
				ui.Icon(c, searchIcon).Size(15, 15).TextColor(t.TextMuted)
			})
			if b.Clicked() {
				s.open = true
				s.focusPending = true
				s.focused = false
			}
			return
		}
		field := ui.SearchField(c.Key("header-search-field"), &s.query).Grow(1).MinWidth(0).
			Placeholder(locales.AppSearchPhotos()).Label(locales.AppSearchPhotos()).Radius(14)
		// The field asks for the focus each frame until it has it: the
		// frames before the click's own rebuild may build it before it
		// exists to take it.
		if s.focusPending {
			if field.Focused() {
				s.focusPending = false
			} else {
				field.Focus()
			}
		}
		focused := field.Focused()
		if focused {
			s.focused = true
		}
		if strings.TrimSpace(s.query) == "" && s.focused && !focused && !s.filtersOpen &&
			!a.main.results.open {
			s.open = false
			s.focused = false
		}
		// The results keep the field, and a press in it brings the filter
		// conditions back, as the search bar of a page offers them.
		if a.main.results.open && !s.filtersOpen && field.PressedInside() {
			s.filtersOpen = true
			s.filtersShown = true
			s.filtersGrown = false
			c.After(0)
		}
		if field.Submitted() {
			a.runSearch()
		}
	})
	// The filter panel comes once the field has widened, and grows downward
	// from its first frame. A search submitted from the panel leaves it
	// closed for the rest of this widening.
	if !s.open {
		s.filtersOpen = false
		s.filtersShown = false
		s.albumPicker = false
		s.albumQuery = ""
		s.albumSearchPending = false
	} else {
		if !s.albumsTried {
			s.albumsTried = true
			// The picker shares the albums of the grid, covers and all.
			if f := &a.main.albums; (!f.loaded || f.stale) && !f.loading {
				a.loadAlbums(f)
			}
		}
		if !s.filtersOpen && !s.filtersShown && progress > 0.999 {
			s.filtersOpen = true
			s.filtersShown = true
			s.filtersGrown = false
			c.After(0)
		}
	}
	a.searchFilters(c, row)
}

// searchFilters is the panel of filter conditions below the search field. It
// opens once the field has widened, grows downward, and closes when pressed
// outside or dismissed with Escape: with the whole search, unless the
// results keep the field.
func (a *app) searchFilters(c *ui.Context, anchor ui.Element) {
	s := &a.main.search
	if !s.filtersOpen {
		return
	}
	t := c.Theme()
	panel := ui.PopoverBase(c, anchor, &s.filtersOpen, func(panel ui.Element) {
		target := float32(0)
		if s.filtersGrown {
			target = searchFiltersH
			switch {
			case s.albumPicker:
				target = searchPickerH
			case s.personPicker:
				target = searchPeoplePickerH
			}
		}
		h := panel.AnimateTo("grow", target, searchMotion)
		panel.AttachTo(anchor, ui.AnchorBottomRight, ui.AnchorTopRight).
			Margin(6, 0, 0, 0).Width(searchWidth).Height(h).Clip().
			Radius(16).Material(glass.Glass{})
		panel.Children(func() {
			if s.albumPicker {
				a.searchAlbumPicker(c)
				return
			}
			if s.personPicker {
				a.searchPersonPicker(c)
				return
			}
			ui.Column(c).Gap(10).Padding(12).Children(func() {
				ui.Row(c).Height(18).AlignItems(ui.Center).Children(func() {
					ui.Text(c, locales.SearchFilters()).FontSize(13).FontWeight(600).TextColor(t.Text)
					ui.Spacer(c)
					a.clearFiltersButton(c)
				})
				a.searchModeRow(c)
				a.searchFilterRow(c, locales.SearchType(), &s.mediaType, locales.CommonAll(), locales.CommonPhotos(), locales.CommonVideos())
				a.searchFilterRow(c, locales.SearchFavorite(), &s.favorite, locales.CommonAll(), locales.SearchFavorited(), locales.SearchNotFavorited())
				a.searchPersonRow(c)
				a.searchAlbumRow(c)
				empty := strings.TrimSpace(s.query) == "" && s.mediaType == 0 && s.favorite == 0 &&
					len(s.albumIDs) == 0 && !s.noAlbum && len(s.personIDs) == 0
				ui.Row(c).Height(30).Children(func() {
					ui.PrimaryButton(c, locales.CommonSearch()).Fill().Disabled(empty).OnClick(a.runSearch)
				})
			})
		})
		if !s.filtersGrown {
			s.filtersGrown = true
			c.After(0)
		}
	})
	if panel.Dismissed() {
		s.filtersOpen = false
		s.albumPicker = false
		s.albumQuery = ""
		s.albumSearchPending = false
		s.personPicker = false
		s.personQuery = ""
		s.personSearchPending = false
		// The results keep the search field, which the page's back button
		// closes instead.
		if !a.main.results.open {
			s.open = false
			s.focused = false
			s.focusPending = false
		}
	}
}

// searchFilterRow is one filter condition: its name, and the choices.
func (a *app) searchFilterRow(c *ui.Context, label string, selected *int, choices ...string) {
	ui.Row(c).Height(28).AlignItems(ui.Center).Gap(8).Children(func() {
		a.glassRowLabel(c, label)
		glassSegmented(c, selected, choices...).Grow(1).MinWidth(0).
			Label(locales.SearchFilterBy(label))
	})
}

// searchModeRow is the way the words are searched: by the meaning of the
// images, by their file names, or by the text OCR read of them.
func (a *app) searchModeRow(c *ui.Context) {
	s := &a.main.search
	ui.Row(c).Height(28).AlignItems(ui.Center).Gap(8).Children(func() {
		a.glassRowLabel(c, locales.SearchMethod())
		seg := glassSegmented(c, &s.mode, locales.SearchSmart(), locales.SearchFilename(), locales.SearchOCR()).Grow(1).MinWidth(0).
			Label(locales.SearchChooseMethod())
		if seg.Changed() {
			s.modeChosen = true
		}
	})
}

// searchAlbumRow is the album filter: any album, any of the albums, or the
// assets that no album holds.
func (a *app) searchAlbumRow(c *ui.Context) {
	ui.Row(c.Key("search-albums")).Height(28).AlignItems(ui.Center).Gap(8).Children(func() {
		a.glassRowLabel(c, locales.SearchAlbum())
		a.searchAlbumSelect(c)
	})
}

// searchAlbumSelect is the drop-down of the album row: any album, the
// assets that no album holds, or the way into the picker. It is on the
// glass as the segmented controls are: a faint well for the trigger, and a
// pill for the option under the pointer or the keys.
func (a *app) searchAlbumSelect(c *ui.Context) {
	s := &a.main.search
	t := c.Theme()
	well, pill, _, hover, press := glassControlFaces(t)
	sel := ui.SelectBase(c, &s.albumPick)
	trigger := sel.Trigger.Height(28).Padding(0, 10).Radius(t.Space(2)).
		Grow(1).MinWidth(0).Background(well).Label(locales.SearchFilterByAlbum())
	if trigger.Pressed() {
		trigger.Background(press)
	} else if trigger.Hovered() {
		trigger.Background(hover)
	}
	trigger.Children(func() {
		ui.Text(c, a.searchAlbumLabel()).SingleLine().FontSize(13.5).TextColor(t.Text)
		ui.Spacer(c)
		ui.Icon(c, chevronDownIcon).Size(12, 12).TextColor(t.Text.Alpha(0.6))
	})
	sel.Popup(func(panel ui.Element) {
		panel.Padding(4).Height(3*27 + 8).Radius(12).Clip().Material(glass.Glass{}).
			Children(func() {
				ui.Column(c).Gap(1).FillWidth().Children(func() {
					a.searchAlbumItem(c, sel, "", locales.CommonAll(), pill)
					a.searchAlbumItem(c, sel, searchNoAlbum, locales.SearchNoAlbum(), pill)
					a.searchAlbumItem(c, sel, searchPickAlbum, locales.SearchChooseAlbum(), pill)
				})
			})
	})
	if sel.Trigger.Changed() {
		switch s.albumPick {
		case searchPickAlbum:
			// The picker takes the row's place instead of choosing a
			// condition; the row goes on showing the choice it had.
			s.albumPicker = true
			s.albumQuery = ""
			s.albumSearchPending = true
			switch {
			case s.albumMulti && len(s.albumIDs) > 0:
				s.albumPick = searchMultiAlbum
			case len(s.albumIDs) > 0:
				s.albumPick = s.albumIDs[0]
			case s.noAlbum:
				s.albumPick = searchNoAlbum
			default:
				s.albumPick = ""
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
		c.After(0)
	}
}

// searchAlbumItem is one option of the album drop-down.
func (a *app) searchAlbumItem(c *ui.Context, sel ui.SelectParts[string], value, label string, pill ui.Color) {
	t := c.Theme()
	item := sel.Item(value).Height(26).Padding(0, 8).Radius(t.Space(1.5)).AlignItems(ui.Center)
	if item.Highlighted() {
		item.Background(pill)
	}
	item.Children(func() {
		ui.Text(c, label).SingleLine().FontSize(13.5).TextColor(t.Text)
	})
}

// searchAlbumPicker shows the albums in the panel in place of the
// conditions, each with its cover and a check when chosen, a field that
// narrows them by name, and a switch between choosing one album and
// choosing several. A click chooses the album alone and returns to the
// conditions, or adds it to the choice or takes it out when the switch is
// on.
func (a *app) searchAlbumPicker(c *ui.Context) {
	s := &a.main.search
	t := c.Theme()
	well, pill, _, hover, press := glassControlFaces(t)
	ui.Column(c).Gap(10).Padding(12).Fill().Children(func() {
		ui.Row(c).Height(20).AlignItems(ui.Center).Gap(6).Children(func() {
			back := ui.ButtonBase(c).Size(18, 18).Radius(4).Label(locales.SearchBackToFilters())
			if back.Pressed() {
				back.Background(press)
			} else if back.Hovered() {
				back.Background(hover)
			}
			back.Children(func() {
				ui.Icon(c, backIcon).Size(14, 14).TextColor(t.Text.Alpha(0.7))
			})
			if back.Clicked() {
				s.albumPicker = false
				s.albumQuery = ""
				s.albumSearchPending = false
				c.After(0)
			}
			ui.Text(c, locales.SearchChooseAlbumTitle()).FontSize(13).FontWeight(600).TextColor(t.Text)
			ui.Spacer(c)
			if len(s.albumIDs) > 0 || s.noAlbum {
				clear := ui.ButtonBase(c).Height(18).Padding(0, 6).Radius(4).Label(locales.SearchClearAlbum())
				if clear.Pressed() {
					clear.Background(press)
				} else if clear.Hovered() {
					clear.Background(hover)
				}
				clear.Children(func() { ui.Text(c, locales.CommonClear()).FontSize(12).TextColor(t.Text.Alpha(0.7)) })
				if clear.Clicked() {
					s.albumIDs, s.noAlbum, s.albumName, s.albumPick = nil, false, "", ""
				}
			}
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				ui.Text(c, locales.SearchMultiSelect()).FontSize(12).TextColor(t.Text.Alpha(0.7))
				multi := ui.Switch(c.Key("search-album-multi"), &s.albumMulti).Label(locales.SearchMultiSelectAlbums())
				if multi.Changed() {
					switch {
					case !s.albumMulti && len(s.albumIDs) > 1:
						// Single-select keeps the album chosen last.
						last := s.albumIDs[len(s.albumIDs)-1]
						s.albumIDs = []string{last}
						s.albumName = a.albumNameOf(last)
						s.albumPick = last
					case !s.albumMulti && len(s.albumIDs) == 1:
						s.albumPick = s.albumIDs[0]
					case s.albumMulti && len(s.albumIDs) > 0:
						s.albumPick = searchMultiAlbum
					}
				}
			})
		})
		field := ui.SearchField(c.Key("search-album-field"), &s.albumQuery).
			Height(28).Radius(t.Space(2)).Background(well).Border(0, ui.Transparent).
			Placeholder(locales.SearchFilterAlbums()).Label(locales.SearchFilterAlbums())
		if s.albumSearchPending {
			if field.Focused() {
				s.albumSearchPending = false
			} else {
				field.Focus()
			}
		}
		shown := a.filteredAlbums()
		if len(shown) == 0 {
			msg := locales.SearchNoMatchingAlbums()
			switch {
			case a.main.albums.loading:
				msg = locales.LoadingAlbumsEllipsis()
			case a.main.albums.err != nil:
				msg = locales.SearchAlbumsFailed()
			}
			ui.Box(c).Grow(1).MinHeight(0).Center().Children(func() {
				ui.Text(c, msg).FontSize(12.5).TextColor(t.TextMuted)
			})
			return
		}
		ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
			ui.Column(c).Gap(1).FillWidth().Children(func() {
				for _, al := range shown {
					a.searchAlbumChoice(c, al, pill, hover, press)
				}
			})
		})
	})
}

// searchAlbumChoice is one album of the picker: its cover, its name, and
// the check of the ones chosen. A click chooses it alone, and closes the
// picker, or with multi-select adds it to the choice, or takes it out.
func (a *app) searchAlbumChoice(c *ui.Context, al *album, pill, hover, press ui.Color) {
	s := &a.main.search
	t := c.Theme()
	chosen := slices.Contains(s.albumIDs, al.ID)
	row := ui.ButtonBase(c.Key("search-album-"+al.ID)).Height(36).FillWidth().Padding(0, 6).
		Gap(8).AlignItems(ui.Center).Radius(t.Space(1.5)).Label(al.Name)
	switch {
	case chosen:
		row.Background(pill)
	case row.Pressed():
		row.Background(press)
	case row.Hovered():
		row.Background(hover)
	}
	row.Children(func() {
		cover := ui.Box(c).Size(26, 26).Shrink(0).Radius(6).Clip().Background(t.SurfaceHover)
		if al.Bm != nil {
			cover.Children(func() { ui.Image(c, al.Bm).Fill().Fit(ui.Cover) })
		} else {
			cover.Center().Children(func() {
				ui.Icon(c, albumsIcon).Size(14, 14).TextColor(t.TextMuted)
			})
		}
		ui.Text(c, al.Name).Grow(1).MinWidth(0).SingleLine().Ellipsis("…").
			FontSize(13).FontWeight(500).TextColor(t.Text)
		mark := ui.Box(c).Size(14, 14).Shrink(0)
		if chosen {
			mark.Children(func() {
				ui.Icon(c, checkIcon).Size(14, 14).TextColor(t.Text.Alpha(0.8))
			})
		}
	})
	if row.Clicked() {
		if !s.albumMulti {
			s.albumIDs = []string{al.ID}
			s.albumName = al.Name
			s.noAlbum = false
			s.albumPick = al.ID
			s.albumPicker = false
			s.albumQuery = ""
			s.albumSearchPending = false
			c.After(0)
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
			s.albumPick = searchMultiAlbum
		case s.noAlbum:
			s.albumPick = searchNoAlbum
		default:
			s.albumPick = ""
		}
	}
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
	q := strings.ToLower(strings.TrimSpace(a.main.search.albumQuery))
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
func (a *app) searchPersonRow(c *ui.Context) {
	ui.Row(c.Key("search-persons")).Height(28).AlignItems(ui.Center).Gap(8).Children(func() {
		a.glassRowLabel(c, locales.SearchPerson())
		a.searchPersonSelect(c)
	})
}

// searchPersonSelect is the people row's way into its picker, drawn on the
// glass as the album drop-down is: a faint well that shows the choice.
func (a *app) searchPersonSelect(c *ui.Context) {
	s := &a.main.search
	t := c.Theme()
	well, _, _, hover, press := glassControlFaces(t)
	b := ui.ButtonBase(c.Key("search-person-select")).Height(28).Padding(0, 10).
		Radius(t.Space(2)).Grow(1).MinWidth(0).Background(well).
		Label(locales.SearchFilterByPersons())
	if b.Pressed() {
		b.Background(press)
	} else if b.Hovered() {
		b.Background(hover)
	}
	b.Children(func() {
		ui.Row(c).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
			a.searchPersonSummary(c)
		})
		ui.Icon(c, chevronDownIcon).Size(12, 12).TextColor(t.Text.Alpha(0.6))
	})
	if b.Clicked() {
		s.personPicker = true
		s.personQuery = ""
		s.personSearchPending = true
		a.loadPeopleIfNeeded()
		c.After(0)
	}
}

// searchPersonPicker shows the people in the panel in place of the
// conditions, as a grid of faces with their names: a field narrows them by
// name, and a switch chooses between one person and several. A click
// chooses the person alone and returns to the conditions, or adds them to
// the choice or takes them out when the switch is on.
func (a *app) searchPersonPicker(c *ui.Context) {
	s := &a.main.search
	t := c.Theme()
	well, pill, _, hover, press := glassControlFaces(t)
	ui.Column(c).Gap(10).Padding(12).Fill().Children(func() {
		ui.Row(c).Height(20).AlignItems(ui.Center).Gap(6).Children(func() {
			back := ui.ButtonBase(c).Size(18, 18).Radius(4).Label(locales.SearchBackToFilters())
			if back.Pressed() {
				back.Background(press)
			} else if back.Hovered() {
				back.Background(hover)
			}
			back.Children(func() {
				ui.Icon(c, backIcon).Size(14, 14).TextColor(t.Text.Alpha(0.7))
			})
			if back.Clicked() {
				s.personPicker = false
				s.personQuery = ""
				s.personSearchPending = false
				c.After(0)
			}
			ui.Text(c, locales.SearchChoosePersonTitle()).FontSize(13).FontWeight(600).TextColor(t.Text)
			ui.Spacer(c)
			if len(s.personIDs) > 0 {
				clear := ui.ButtonBase(c).Height(18).Padding(0, 6).Radius(4).Label(locales.SearchClearPerson())
				if clear.Pressed() {
					clear.Background(press)
				} else if clear.Hovered() {
					clear.Background(hover)
				}
				clear.Children(func() { ui.Text(c, locales.CommonClear()).FontSize(12).TextColor(t.Text.Alpha(0.7)) })
				if clear.Clicked() {
					s.personIDs = nil
				}
			}
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				ui.Text(c, locales.SearchMultiSelect()).FontSize(12).TextColor(t.Text.Alpha(0.7))
				multi := ui.Switch(c.Key("search-person-multi"), &s.personMulti).Label(locales.SearchMultiSelectPersons())
				if multi.Changed() && !s.personMulti && len(s.personIDs) > 1 {
					// Single-select keeps the person chosen last.
					last := s.personIDs[len(s.personIDs)-1]
					s.personIDs = []string{last}
				}
			})
		})
		field := ui.SearchField(c.Key("search-person-field"), &s.personQuery).
			Height(28).Radius(t.Space(2)).Background(well).Border(0, ui.Transparent).
			Placeholder(locales.SearchFilterPersons()).Label(locales.SearchFilterPersons())
		if s.personSearchPending {
			if field.Focused() {
				s.personSearchPending = false
			} else {
				field.Focus()
			}
		}
		f := &a.main.people
		shown := a.filteredPeople()
		if len(shown) == 0 {
			msg := locales.SearchNoMatchingPersons()
			switch {
			case f.loading:
				msg = locales.LoadingPeopleEllipsis()
			case f.err != nil:
				msg = locales.SearchPersonsFailed()
			}
			ui.Box(c).Grow(1).MinHeight(0).Center().Children(func() {
				ui.Text(c, msg).FontSize(12.5).TextColor(t.TextMuted)
			})
			return
		}
		ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
			ui.Grid(c).Columns(3).Gap(8).FillWidth().Children(func() {
				for _, p := range shown {
					a.searchPersonTile(c, p, pill, hover, press)
				}
			})
		})
	})
}

// searchPersonTile is one person of the picker's grid: their face, their
// name beneath it when they have one, and a check over the people chosen. A
// click chooses them alone, and closes the picker, or with multi-select adds
// them to the choice, or takes them out. The text keeps its line without a
// name, so the tiles of a row stay even.
func (a *app) searchPersonTile(c *ui.Context, p *person, pill, hover, press ui.Color) {
	s := &a.main.search
	t := c.Theme()
	chosen := slices.Contains(s.personIDs, p.ID)
	tile := ui.ButtonBase(c.Key("search-person-" + p.ID)).FillWidth().Padding(4).
		Radius(t.Space(2)).Gap(5).Label(personLabel(p))
	switch {
	case chosen:
		tile.Background(pill)
	case tile.Pressed():
		tile.Background(press)
	case tile.Hovered():
		tile.Background(hover)
	}
	tile.Children(func() {
		ui.Column(c).FillWidth().Gap(5).Children(func() {
			face := ui.Box(c).FillWidth().AspectRatio(1).Radius(searchPersonFace / 2).Clip().
				Background(t.SurfaceHover)
			a.loadPersonThumb(p, &a.main.people.attempt)
			if p.Bm != nil {
				face.Children(func() { ui.Image(c, p.Bm).Fill().Fit(ui.Cover) })
			} else {
				face.Center().Children(func() {
					ui.Icon(c, personIcon).Size(20, 20).TextColor(t.TextMuted)
				})
			}
			ui.Text(c, p.Name).FillWidth().MinWidth(0).SingleLine().Ellipsis("…").
				TextAlign(ui.Center).FontSize(12).FontWeight(500).TextColor(t.Text)
		})
		if chosen {
			ui.Box(c).Absolute().Right(4).Top(4).Size(18, 18).Radius(9).
				Background(t.Accent).Center().IgnoreInput(true).Children(func() {
				ui.Icon(c, checkIcon).Size(10, 10).TextColor(t.AccentText)
			})
		}
	})
	if tile.Clicked() {
		if !s.personMulti {
			s.personIDs = []string{p.ID}
			s.personPicker = false
			s.personQuery = ""
			s.personSearchPending = false
			c.After(0)
			return
		}
		if i := slices.Index(s.personIDs, p.ID); i >= 0 {
			s.personIDs = slices.Delete(s.personIDs, i, i+1)
		} else {
			s.personIDs = append(s.personIDs, p.ID)
		}
	}
}

// filteredPeople returns the people that the picker offers: those whose
// name holds what its field asked for.
func (a *app) filteredPeople() []*person {
	people := a.main.people.people
	q := strings.ToLower(strings.TrimSpace(a.main.search.personQuery))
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
func (a *app) searchPersonSummary(c *ui.Context) {
	s := &a.main.search
	t := c.Theme()
	if len(s.personIDs) == 0 {
		ui.Text(c, locales.CommonAll()).SingleLine().FontSize(13.5).TextColor(t.Text)
		return
	}
	if len(s.personIDs) == 1 {
		p := a.personOf(s.personIDs[0])
		a.personFace(c, p, 20)
		name := locales.CountPersons(1)
		if p != nil && p.Name != "" {
			name = p.Name
		}
		ui.Text(c, name).Grow(1).MinWidth(0).SingleLine().Ellipsis("…").
			FontSize(13.5).TextColor(t.Text)
		return
	}
	// The faces lead; the count follows when not all of them fit.
	shown := min(len(s.personIDs), 4)
	for i := 0; i < shown; i++ {
		a.personFace(c, a.personOf(s.personIDs[i]), 20)
	}
	if shown < len(s.personIDs) {
		ui.Text(c, locales.CountPersons(len(s.personIDs))).SingleLine().
			FontSize(13.5).TextColor(t.Text)
	}
}

// personFace draws a person's face in a round box, their silhouette while
// the thumbnail loads or when there is none.
func (a *app) personFace(c *ui.Context, p *person, size float32) {
	t := c.Theme()
	face := ui.Box(c).Size(size, size).Shrink(0).Radius(size / 2).Clip().
		Background(t.SurfaceHover)
	if p != nil {
		a.loadPersonThumb(p, &a.main.people.attempt)
		if p.Bm != nil {
			face.Children(func() { ui.Image(c, p.Bm).Fill().Fit(ui.Cover) })
			return
		}
	}
	face.Center().Children(func() {
		ui.Icon(c, personIcon).Size(size*0.6, size*0.6).TextColor(t.TextMuted)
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
func (a *app) glassRowLabel(c *ui.Context, label string) {
	t := c.Theme()
	ui.Text(c, label).Width(34).Shrink(0).FontSize(13).FontWeight(500).TextColor(t.Text.Alpha(0.7))
}

// glassSegmented is a segmented control for the filter panel. Its track is
// a faint well instead of a face of its own, and the chosen segment a soft
// pill raised from it, so that the control sits on the glass rather than
// cutting a hole in it. Its words are one size below a button's, in the
// text color, as the glass thins secondary text.
func glassSegmented(c *ui.Context, selected *int, labels ...string) ui.Element {
	t := c.Theme()
	well, pill, shadow, hover, press := glassControlFaces(t)
	parts := ui.SegmentedBase(c, selected, len(labels))
	track := parts.Track.AlignItems(ui.Stretch).Padding(t.Space(0.5)).Gap(t.Space(0.5)).
		Radius(t.Space(2)).Background(well)
	track.Children(func() {
		for i, label := range labels {
			s := parts.Segment(i)
			s.Padding(t.Space(1), t.Space(2)).Radius(max(t.Space(2)-t.Space(0.5), 0))
			switch {
			case i == *selected:
				s.Background(pill).Shadow(0, 1, 2, 0, shadow)
			case s.Pressed():
				s.Background(press)
			case s.Hovered():
				s.Background(hover)
			}
			s.Children(func() {
				text := ui.Text(c, label).SingleLine().FontSize(13.5)
				if i == *selected {
					text.FontWeight(600).TextColor(t.Text)
				} else {
					text.TextColor(t.Text.Alpha(0.78))
				}
			})
		}
	})
	return track.FillEqually()
}

// glassControlFaces are the faces of the controls on the glass panel: the
// well of a segmented control's track, the pill of its chosen segment and
// the pill's shadow, and the faint hover and press of everything else.
func glassControlFaces(t *ui.Theme) (well, pill, shadow, hover, press ui.Color) {
	if t.Dark {
		return ui.RGBA(255, 255, 255, 0.07), ui.RGBA(255, 255, 255, 0.16), ui.RGBA(0, 0, 0, 0.3),
			ui.RGBA(255, 255, 255, 0.06), ui.RGBA(255, 255, 255, 0.1)
	}
	return ui.RGBA(0, 0, 0, 0.06), ui.RGBA(255, 255, 255, 0.9), ui.RGBA(0, 0, 0, 0.1),
		ui.RGBA(0, 0, 0, 0.05), ui.RGBA(0, 0, 0, 0.09)
}

// clearFiltersButton takes every filter condition back to all.
func (a *app) clearFiltersButton(c *ui.Context) {
	s := &a.main.search
	t := c.Theme()
	_, _, _, hover, press := glassControlFaces(t)
	b := ui.ButtonBase(c).Height(18).Padding(0, 6).Radius(4).Label(locales.CommonClearFilters())
	if b.Pressed() {
		b.Background(press)
	} else if b.Hovered() {
		b.Background(hover)
	}
	b.Children(func() { ui.Text(c, locales.CommonClear()).FontSize(12).TextColor(t.Text.Alpha(0.7)) })
	if b.Clicked() {
		s.mediaType, s.favorite = 0, 0
		s.albumIDs, s.noAlbum, s.albumName, s.albumPick = nil, false, "", ""
		s.personIDs = nil
	}
}

// controlButton is one of the window's own buttons: quiet, and lighting
// under the pointer.
func (a *app) controlButton(c *ui.Context, t *ui.Theme, icon *ui.SVG, label string) ui.Element {
	b := ui.ButtonBase(c).Size(28, 26).Radius(6).Center().Label(label).Tooltip(label)
	fg := t.TextMuted
	if b.Pressed() {
		b.Background(t.SurfacePressed)
		fg = t.Text
	} else if b.Hovered() {
		b.Background(t.SurfaceHover)
		fg = t.Text
	}
	b.Children(func() { ui.Icon(c, icon).Size(15, 15).TextColor(fg) })
	return b
}

// cardBody shows the section: its days, its albums, the image page, or how
// loading them went. The image page and the section cross-fade in a box
// that stays, so that a photo may fly from its tile to the page and back.
func (a *app) cardBody(c *ui.Context) {
	ui.Box(c.Key("card-stage")).Grow(1).MinHeight(0).Clip().Children(func() {
		if v := a.main.viewer; v != nil {
			ui.Box(c.Key("card-photo-page")).Absolute().Fill().
				Transition(photoStageFlight).Children(func() {
				a.photoPage(c, v)
			})
			return
		}
		ui.Box(c.Key("card-section")).Absolute().Fill().
			Transition(photoStageFlight).Children(func() {
			if a.main.results.open {
				a.searchPage(c)
				return
			}
			if a.pickingForAlbum() {
				a.albumPickPage(c)
				return
			}
			a.sectionBody(c)
		})
	})
}

// sectionBody shows the section the sidebar names.
func (a *app) sectionBody(c *ui.Context) {
	if a.main.section == sectionExplore {
		a.explorePage(c)
		return
	}
	f := a.main.current()
	switch {
	case f.err != nil:
		title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.refreshSection
		if errors.Is(f.err, errSessionExpired) {
			title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
		}
		a.emptyState(c, errorIcon, title, f.err.Error(), action, fn)
	case !f.loaded && !f.loading:
		a.emptyState(c, photosIcon, locales.EmptyNothing(), "", locales.CommonRefresh(), a.refreshSection)
	case !f.loaded:
		a.loadingState(c)
	case a.main.section == sectionAlbums:
		if a.main.albumOpen != nil {
			if len(f.days) == 0 {
				a.emptyState(c, albumsIcon, locales.EmptyAlbum(), locales.EmptyAlbumDetail(), locales.CommonRefresh(), a.refreshSection)
				return
			}
			a.timeline(c, f)
			return
		}
		if len(f.albums) == 0 {
			a.emptyState(c, albumsIcon, locales.EmptyAlbums(), locales.EmptyAlbumsDetail(), locales.CommonRefresh(), a.refreshSection)
			return
		}
		a.albumsPage(c, f)
	case len(f.days) == 0:
		title, detail := locales.EmptyPhotos(), locales.EmptyPhotosDetail()
		if a.main.section == sectionFavorites {
			title, detail = locales.EmptyFavorites(), locales.EmptyFavoritesDetail()
		}
		a.emptyState(c, favoritesIcon, title, detail, locales.CommonRefresh(), a.refreshSection)
	default:
		a.timeline(c, f)
	}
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
func (a *app) albumPickPage(c *ui.Context) {
	f := &a.main.photos
	switch {
	case f.err != nil:
		title, action, fn := locales.LoadFailed(), locales.CommonRetry(), a.refreshAlbumPick
		if errors.Is(f.err, errSessionExpired) {
			title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
		}
		a.emptyState(c, errorIcon, title, f.err.Error(), action, fn)
	case !f.loaded && !f.loading, f.loaded && len(f.days) == 0:
		a.emptyState(c, photosIcon, locales.EmptyPhotos(),
			locales.EmptyPhotosDetail(), locales.CommonRefresh(), a.refreshAlbumPick)
	case !f.loaded:
		a.loadingState(c)
	default:
		a.timeline(c, f)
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
func (a *app) loadingState(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Center().Gap(10).Children(func() {
		ui.Spinner(c).Label(locales.CommonLoading())
		ui.Text(c, locales.CommonLoadingEllipsis()).FontSize(12).TextColor(t.TextMuted)
	})
}

// emptyState centers a message in the card, with an action.
func (a *app) emptyState(c *ui.Context, icon *ui.SVG, title, detail, action string, fn func()) {
	t := c.Theme()
	ui.Column(c).Fill().Center().Gap(6).Padding(24).Children(func() {
		ui.Box(c).Size(48, 48).Radius(12).Background(t.SurfaceHover).Center().
			Margin(0, 0, 8, 0).Children(func() {
			ui.Icon(c, icon).Size(22, 22).TextColor(t.TextMuted)
		})
		ui.Text(c, title).FontSize(17).FontWeight(600)
		if detail != "" {
			ui.Text(c, detail).FontSize(12.5).TextColor(t.TextMuted).
				MaxWidth(400).TextAlign(ui.Center)
		}
		ui.Box(c).Height(6)
		ui.PrimaryButton(c, action).OnClick(fn)
	})
}

// timeline shows the section's days: a heading a day, its photos under it
// in rows the card fits, and the heading held at the top as they scroll
// under it. The days the list shows load as they come into view.
func (a *app) timeline(c *ui.Context, f *feed) {
	cols := a.timelineCols(c)
	starts := make([]int, len(f.days)+1)
	for i, d := range f.days {
		starts[i+1] = starts[i] + timelineDayRows(d, cols)
	}
	dayAt := func(row int) (int, int) {
		i := sort.Search(len(f.days), func(i int) bool { return starts[i+1] > row })
		i = min(i, len(f.days)-1)
		return i, row - starts[i]
	}
	f.list.Header = func(row int) bool {
		_, k := dayAt(row)
		return k == 0
	}
	f.list.Key = func(row int) any {
		i, k := dayAt(row)
		return timelineRowKey{day: f.days[i].key, row: k}
	}
	// The bar of the selection floats over the list's end: while it shows,
	// the list keeps room beneath its last row to scroll clear of it.
	bottom := float32(12)
	if a.main.selection.on {
		bottom += selectionBarH + 16
	}
	ui.List(c, &f.list, starts[len(starts)-1], func(row int) {
		i, k := dayAt(row)
		d := f.days[i]
		if k == 0 {
			a.dayHeading(c, f, i, d)
			return
		}
		n := d.count
		if d.loaded {
			n = len(d.photos)
		}
		from := (k - 1) * cols
		to := min(from+cols, n)
		ui.Grid(c).Columns(cols).Gap(photoGap).Margin(0, 0, photoGap, 0).Children(func() {
			for j := from; j < to; j++ {
				a.photoTile(c, f, i, d, j)
			}
		})
	}).Grow(1).Padding(12, 12, bottom, 12)
	a.loadShownDays(f, starts)
}

// searchPage shows the results of the header's search: a grid of what
// matched, more pages coming as it scrolls to its end.
func (a *app) searchPage(c *ui.Context) {
	r := &a.main.results
	f := &r.feed
	switch {
	case f.err != nil:
		title, action, fn := locales.SearchFailed(), locales.CommonRetry(), a.refreshSearch
		if errors.Is(f.err, errSessionExpired) {
			title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
		}
		a.emptyState(c, errorIcon, title, f.err.Error(), action, fn)
	case !f.loaded:
		a.loadingState(c)
	case len(f.days) == 0 || len(f.days[0].photos) == 0:
		a.emptyState(c, searchIcon, locales.CommonNoResults(), locales.SearchNoResultsDetail(), locales.AppBack(), a.closeSearch)
	default:
		a.searchGrid(c, f)
	}
}

// searchGrid shows the results in the rows the card fits, with a footer for
// the pages still to come.
func (a *app) searchGrid(c *ui.Context, f *feed) {
	r := &a.main.results
	cols := a.timelineCols(c)
	d := f.days[0]
	n := len(d.photos)
	rows := (n + cols - 1) / cols
	footer := r.nextPage > 0 || r.more || r.moreErr != nil
	if footer {
		rows++
	}
	ui.List(c, &f.list, rows, func(row int) {
		if footer && row == rows-1 {
			a.searchFooter(c)
			return
		}
		from := row * cols
		to := min(from+cols, n)
		ui.Grid(c).Columns(cols).Gap(photoGap).Margin(0, 0, photoGap, 0).Children(func() {
			for j := from; j < to; j++ {
				a.photoTile(c, f, 0, d, j)
			}
		})
	}).Grow(1).Padding(12)
	a.loadSearchMoreIfNeeded()
}

// searchFooter is the last row of the results: a page on its way, or one
// that failed and asks for another try.
func (a *app) searchFooter(c *ui.Context) {
	r := &a.main.results
	t := c.Theme()
	row := ui.Row(c).Height(40).Center().Gap(8)
	row.Children(func() {
		switch {
		case r.moreErr != nil:
			ui.Text(c, locales.LoadMoreFailed()).FontSize(11.5).TextColor(t.Danger)
		case r.more:
			ui.Spinner(c).Size(14, 14).Label(locales.CommonLoadingMore())
			ui.Text(c, locales.CommonLoadingMoreEllipsis()).FontSize(11.5).TextColor(t.TextMuted)
		}
	})
	if r.moreErr != nil && row.Clicked() {
		r.moreErr = nil
		a.loadSearchPage(r.nextPage)
	}
}

// loadSearchMoreIfNeeded loads the page after the results as the list shows
// their end, until it has more than the card or the server has no more.
func (a *app) loadSearchMoreIfNeeded() {
	r := &a.main.results
	if !r.feed.loaded || r.nextPage == 0 || r.more || r.moreErr != nil {
		return
	}
	if r.feed.list.AtEnd() {
		a.loadSearchPage(r.nextPage)
	}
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
func (a *app) timelineCols(c *ui.Context) int {
	winW, _ := c.Size()
	p := math.Min(math.Max(float64(a.main.sidebarProgress), 0), 1)
	sideW := math.Round(sidebarWidth * p)
	avail := float64(winW) - sideW - 2*8 - 2 - 2*12
	cols := int((avail + photoGap) / (photoMinW + photoGap))
	return max(cols, 1)
}

// dayHeading heads a day of the timeline: its date and weekday, and what
// it holds. It stays at the top of the list while its day scrolls under
// it.
func (a *app) dayHeading(c *ui.Context, f *feed, i int, d *timelineDay) {
	t := c.Theme()
	title, week := bucketTitle(d.key, time.Now())
	if d.placeholder {
		// The month has not split into its days yet: its heading names the
		// month, not the first day of it.
		title, week = bucketMonthTitle(d.bucket, time.Now()), ""
	}
	h := ui.Row(c).Height(40).AlignItems(ui.Center).Gap(8).Background(cardFace(t))
	h.Children(func() {
		ui.Text(c, title).FontSize(14).FontWeight(600)
		if week != "" {
			ui.Text(c, week).FontSize(11.5).TextColor(t.TextMuted)
		}
		ui.Spacer(c)
		switch {
		case d.err != nil:
			ui.Text(c, locales.LoadFailedRetry()).FontSize(11.5).TextColor(t.Danger)
		case d.loading && !d.loaded:
			ui.Text(c, locales.CommonLoadingEllipsis()).FontSize(11.5).TextColor(t.TextMuted)
		default:
			ui.Text(c, locales.CountItems(d.count)).FontSize(11.5).TextColor(t.TextMuted)
		}
	})
	if d.err != nil && h.Clicked() {
		d.err = nil
		// A day that kept its photos while a fresh load failed loads
		// them again.
		d.reload = d.reload || d.loaded
		a.loadDay(f, i)
	}
}

// photoTile is one photo of the timeline, its thumbnail once it loads, and
// for a video how long it runs. A click opens it on the image page, or,
// while the timeline chooses, takes it into the selection or out of it.
func (a *app) photoTile(c *ui.Context, f *feed, day int, d *timelineDay, j int) {
	t := c.Theme()
	s := &a.main.selection
	tile := ui.Box(c).Height(photoTileH).Radius(8).Clip().Background(t.SurfaceHover)
	var p *photo
	if d.loaded && j < len(d.photos) {
		p = d.photos[j]
	}
	chosen := p != nil && s.on && s.chosen.Has(p.ID)
	// A press shows at once, rather than when the viewer opens.
	// PressedButton leaves the hover flag alone, which Pressed reads to
	// light the row: over a grid, that would rebuild the page as the
	// pointer crosses each tile.
	pressed := false
	if b, ok := tile.PressedButton(); ok && b == 0 && p != nil {
		pressed = true
	}
	if p != nil {
		label := locales.TilePhotoNumber(j + 1)
		if p.Video {
			label = locales.TileVideoNumber(j + 1)
		}
		if chosen {
			label += locales.CommonSelectedSuffix()
		}
		tile.Label(label).Cursor(ui.CursorPointer)
		if s.on {
			tile.Tooltip(locales.CommonSelect())
		} else {
			tile.Tooltip(locales.CommonView())
		}
		// Only what the timeline shows has a thumbnail, and the cache
		// keeps what it shows lately.
		switch {
		case p.Bm != nil:
			a.thumbs.touch(p)
		case !p.loading && !p.failed:
			a.requestThumbnail(f, p)
		}
	}
	switch {
	case p != nil && p.Bm != nil:
		tile.Children(func() {
			img := ui.Image(c, p.Bm).Fill().Fit(ui.Cover)
			if !p.Video {
				img.Transition(photoFlight(p.ID))
			}
			switch {
			case p.Video:
				a.videoBadge(c, p.Duration)
			case p.Live:
				a.livePhotoBadge(c)
			}
		})
	case p != nil && p.Video:
		tile.Center().Children(func() {
			ui.Icon(c, playIcon).Size(20, 20).TextColor(t.TextMuted)
		})
	default:
		icon := photosIcon
		if p != nil && p.Live {
			icon = livePhotoIcon
		}
		tile.Center().Children(func() {
			ui.Icon(c, icon).Size(20, 20).TextColor(t.TextMuted)
		})
	}
	if p != nil && p.Favorite && !f.source.favorites {
		tile.Children(func() { a.favoriteBadge(c) })
	}
	if s.on && p != nil {
		tile.Children(func() { a.photoSelectMark(c, chosen) })
	}
	if pressed {
		// Last, so that the marks beside it keep their places, and out of
		// the pointer's way, so that the tile keeps the click.
		tile.Children(func() {
			ui.Box(c).Absolute().Fill().IgnoreInput(true).
				Background(ui.RGBA(0, 0, 0, 0.10))
		})
	}
	if p != nil && tile.Clicked() {
		if s.on {
			if chosen {
				s.chosen.Remove(p.ID)
			} else {
				s.chosen.Add(p.ID)
			}
			return
		}
		a.openPhoto(f, day, j)
	}
}

// photoSelectMark marks a tile of the timeline's selection: an empty circle
// on every tile, and over the chosen ones a check that springs up, and a
// veil that dims the photo.
func (a *app) photoSelectMark(c *ui.Context, chosen bool) {
	t := c.Theme()
	ui.Box(c.Key("select-dot")).Absolute().Left(6).Top(6).Size(20, 20).Radius(10).
		Background(ui.RGBA(0, 0, 0, 0.3)).Border(1, ui.RGBA(255, 255, 255, 0.85)).
		IgnoreInput(true)
	if !chosen {
		return
	}
	veil := ui.Box(c.Key("select-veil")).Absolute().Fill().IgnoreInput(true).
		Background(ui.RGBA(0, 0, 0, 0.18))
	veil.Transition(ui.ElementTransition{
		Animation:    &albumPickFade,
		ExitDuration: 90 * time.Millisecond,
		Enter:        &ui.Motion{},
		Exit:         &ui.Motion{},
	})
	mark := ui.Box(c.Key("select-check")).Absolute().Left(6).Top(6).Size(20, 20).Radius(10).
		Background(t.Accent).Center().IgnoreInput(true)
	mark.Transition(ui.ElementTransition{
		Animation:    &albumPickPop,
		ExitDuration: 90 * time.Millisecond,
		Enter:        &ui.Motion{Scale: 0.4},
		Exit:         &ui.Motion{Scale: 0.6},
	})
	mark.Children(func() {
		ui.Icon(c, checkIcon).Size(11, 11).TextColor(t.AccentText)
	})
}

// favoriteBadge marks a favorite's tile as one; the favorites page leaves
// it out, where every tile is a favorite's.
func (a *app) favoriteBadge(c *ui.Context) {
	ui.Box(c).Absolute().Right(6).Top(6).Size(20, 20).Radius(10).
		Background(ui.RGBA(0, 0, 0, 0.55)).Center().Label(locales.CommonFavorited()).Children(func() {
		ui.Icon(c, favoritesOnIcon).Size(12, 12).TextColor(ui.Hex("#ffffff"))
	})
}

// videoBadge marks a video tile, and how long it runs.
func (a *app) videoBadge(c *ui.Context, ms int) {
	ui.Row(c).Absolute().Left(6).Bottom(6).Height(20).Padding(0, 6).Gap(4).
		Radius(10).Background(ui.RGBA(0, 0, 0, 0.55)).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, playIcon).Size(9, 9).TextColor(ui.Hex("#ffffff"))
		if ms > 0 {
			ui.Text(c, durationLabel(ms)).FontSize(10.5).TextColor(ui.Hex("#ffffff"))
		}
	})
}

// livePhotoBadge marks a live photo's tile: a still the server keeps a
// video of, as the image page tells.
func (a *app) livePhotoBadge(c *ui.Context) {
	ui.Box(c).Absolute().Left(6).Bottom(6).Size(20, 20).Radius(10).
		Background(ui.RGBA(0, 0, 0, 0.55)).Center().Label(locales.CommonLivePhoto()).Children(func() {
		ui.Icon(c, livePhotoIcon).Size(13, 13).TextColor(ui.Hex("#ffffff"))
	})
}

// beginSelect starts choosing the assets of the timeline shown.
func (a *app) beginSelect() {
	if !a.timelineShown() {
		return
	}
	s := &a.main.selection
	s.on = true
	s.feed = a.main.current()
	s.album = nil
	s.chosen.Clear()
	s.busy, s.action = false, ""
	s.albumPick, s.trashAsk = false, false
}

// selectionInAlbum tells that the selection chooses what an open album's
// page shows, whose photos can leave the album.
func (a *app) selectionInAlbum() bool {
	return a.main.albumOpen != nil && a.main.selection.feed == &a.main.albumFeed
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
	s.albumPick, s.trashAsk = false, false
}

// endSelectShown leaves choosing, and loads the section again if the server
// told of changes while the choice kept it from loading.
func (a *app) endSelectShown() {
	a.endSelect()
	a.reloadShown()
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
	for id := range s.chosen.All() {
		ids = append(ids, id)
		set[id] = struct{}{}
	}
	return ids, set
}

// dropPhotos takes the assets out of the loaded days of a feed, and the
// days they leave empty.
func dropPhotos(f *feed, ids map[string]struct{}) {
	if f == nil {
		return
	}
	days := f.days[:0]
	for _, d := range f.days {
		if d.loaded {
			d.photos = slices.DeleteFunc(d.photos, func(p *photo) bool {
				_, ok := ids[p.ID]
				return ok
			})
			d.count = len(d.photos)
			if len(d.photos) == 0 {
				continue
			}
		}
		days = append(days, d)
	}
	f.days = days
}

// dropPhotosEverywhere takes the assets out of every timeline loaded, so
// that a section opened after the change does not show them.
func (a *app) dropPhotosEverywhere(ids map[string]struct{}) {
	dropPhotos(&a.main.photos, ids)
	dropPhotos(&a.main.favorites, ids)
	dropPhotos(&a.main.albumFeed, ids)
	dropPhotos(&a.main.results.feed, ids)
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
func (a *app) selectBar(c *ui.Context) {
	if !a.main.selection.on {
		return
	}
	// Escape leaves the selection, unless a dialog or a focused field
	// handles the key first.
	ui.Overlay(c, func() {
		esc := ui.Box(c)
		if esc.OverlayShortcut(0, ui.KeyEscape) {
			a.endSelectShown()
		}
	})
	a.selectionBar(c)
	a.selectionDialogs(c)
}

// selectionBar draws the floating bar: how many assets are chosen, and the
// actions that take them all, on Liquid Glass as the albums' menus.
func (a *app) selectionBar(c *ui.Context) {
	t := c.Theme()
	s := &a.main.selection
	n := s.chosen.Len()
	// The glass lights its own rim but casts no shadow: over the photos,
	// the shade gives it the depth it needs.
	shade := ui.RGBA(0, 0, 0, 0.22)
	if t.Dark {
		shade = ui.RGBA(0, 0, 0, 0.5)
	}
	bar := ui.Row(c.Key("select-bar")).Absolute().Bottom(16).LeftPercent(50).
		TranslatePercent(-50, 0).Height(selectionBarH).Padding(6, 8).Gap(2).
		Radius(selectionBarH/2).AlignItems(ui.Center).Material(glass.Glass{}).
		Shadow(0, 8, 24, 0, shade).
		// It rises from the card's edge as it comes, and sinks as it goes,
		// fading either way. It comes in without a blur, as the albums'
		// menus do: MyGo paints a blurred element into a layer of its own,
		// where the glass would read an empty backdrop and show as an
		// opaque pane until the blur ends. Only where the bar is animates:
		// its size shows at once, as the count and the buttons' words
		// change it. Animating the size lays the content out at each width
		// on the way, and the count, a fraction short of its words while
		// the box grows, wraps to two lines and back.
		Transition(ui.ElementTransition{
			Animation: &selectBarMotion,
			Position:  true,
			Enter:     &ui.Motion{Y: 20},
			Exit:      &ui.Motion{Y: 20},
		})
	bar.Children(func() {
		if s.busy {
			ui.Spinner(c).Size(14, 14).Label(s.action)
		}
		count := ui.Text(c, locales.CountSelected(n)).FontSize(12.5).
			FontWeight(600).Padding(0, 6).SingleLine()
		if n > 0 {
			count.TextColor(t.Accent)
		} else {
			count.TextColor(t.TextMuted)
		}
		ui.Box(c).Width(1).Height(18).Background(t.Text.Alpha(0.16))
		if s.album != nil {
			// The page that chooses for an album acts on nothing but adding
			// to it, which names the album.
			a.selectionAction(c, addPhotosIcon, albumPickLabel(s.album.Name),
				false, n == 0 || s.busy, func() { a.addChosenToAlbum(s.album) })
			return
		}
		disabled := n == 0 || s.busy
		icon, label := favoritesIcon, locales.CommonFavorite()
		if a.allChosenFavorite() {
			icon, label = favoritesOnIcon, locales.CommonUnfavorite()
		}
		a.selectionAction(c, icon, label, false, disabled, a.setChosenFavorite)
		a.selectionAction(c, addPhotosIcon, locales.SelectionAddToAlbum(), false, disabled, a.openAlbumPick)
		if a.selectionInAlbum() {
			// The photos of an album's page can leave that album, which
			// keeps them on the server.
			a.selectionAction(c, minusPhotosIcon, locales.SelectionRemoveFromAlbum(), false, disabled,
				a.removeChosenFromAlbum)
		}
		a.selectionAction(c, deleteIcon, locales.SelectionTrash(), true, disabled, a.askTrashChosen)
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
// one that removes.
func (a *app) selectionAction(c *ui.Context, icon *ui.SVG, label string, danger, disabled bool, fn func()) {
	t := c.Theme()
	_, _, _, hover, press := glassControlFaces(t)
	b := ui.ButtonBase(c).Height(32).Padding(0, 10).Gap(6).Radius(16).
		Label(label).Tooltip(label).Disabled(disabled)
	b.AlignItems(ui.Center)
	switch {
	case b.Pressed():
		b.Background(press)
	case b.Hovered():
		b.Background(hover)
	}
	ink := t.Text.Alpha(0.86)
	if danger {
		ink = t.Danger
	}
	b.Children(func() {
		ui.Icon(c, icon).Size(14, 14).TextColor(ink)
		ui.Text(c, label).FontSize(12.5).FontWeight(500).TextColor(ink).SingleLine()
	})
	if b.Clicked() {
		fn()
	}
}

// selectionDialogs shows what the bar's actions ask: the albums the chosen
// assets can be added to, and the alert before they go to the trash.
func (a *app) selectionDialogs(c *ui.Context) {
	s := &a.main.selection
	if s.trashAsk {
		title := locales.MoveToTrashTitle(s.chosen.Len())
		if ui.AlertDialog(c, &s.trashAsk, title,
			locales.MoveToTrashDetail(),
			locales.CommonCancel(), locales.SelectionTrash()) == 1 {
			a.trashChosen()
		}
	}
	if s.albumPick {
		a.selectionAlbumDialog(c)
	}
}

// selectionAlbumDialog lists the albums the chosen assets can be added to.
func (a *app) selectionAlbumDialog(c *ui.Context) {
	s := &a.main.selection
	f := &a.main.albums
	t := c.Theme()
	ui.Modal(c, &s.albumPick, func() {
		winW, winH := c.Size()
		// The dialog grows with the albums it lists, up to eight rows, so
		// that a few do not sit in a tall empty panel.
		rows := float32(min(max(len(f.albums), 3), 8))
		height := min(max(96+rows*40, 240), 420)
		height = min(height, winH-120)
		ui.Column(c).Width(min(float32(360), winW-96)).Height(height).
			Gap(10).Children(func() {
			ui.Text(c, locales.AddToAlbumTitle(s.chosen.Len())).
				FontSize(15).FontWeight(600).SingleLine().Ellipsis("…")
			ui.Box(c).Grow(1).MinHeight(0).Children(func() {
				switch {
				case f.err != nil:
					a.dialogMessage(c, locales.LoadAlbumsFailed(f.err.Error()),
						t.Danger, locales.CommonRetry(), func() { a.loadAlbums(f) })
				case !f.loaded:
					ui.Column(c).Fill().Center().Gap(8).Children(func() {
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Spinner(c).Label(locales.LoadingAlbums())
							ui.Text(c, locales.LoadingAlbumsEllipsis()).FontSize(12).TextColor(t.TextMuted)
						})
					})
				case len(f.albums) == 0:
					a.dialogMessage(c, locales.NoAlbumsCreate(),
						t.TextMuted, "", nil)
				default:
					a.selectionAlbumList(c, f)
				}
			})
			ui.Row(c).Height(30).AlignItems(ui.Center).Children(func() {
				ui.Spacer(c)
				if ui.Button(c, locales.CommonCancel()).Clicked() {
					s.albumPick = false
				}
			})
		})
	})
}

// selectionAlbumList is the dialog's list of albums: a click adds the
// chosen assets to the one clicked.
func (a *app) selectionAlbumList(c *ui.Context, f *feed) {
	t := c.Theme()
	s := &a.main.selection
	ui.List(c, &s.albumPickList, len(f.albums), func(i int) {
		al := f.albums[i]
		row := ui.Row(c).Height(40).Padding(0, 8).Gap(10).Radius(8).
			AlignItems(ui.Center).Cursor(ui.CursorPointer).
			Label(locales.AlbumAddTo(al.Name))
		pressed := false
		if b, ok := row.PressedButton(); ok && b == 0 {
			pressed = true
		}
		switch {
		case pressed:
			row.Background(t.SurfacePressed)
		case row.Hovered():
			row.Background(t.SurfaceHover)
		}
		row.Children(func() {
			ui.Box(c).Size(26, 26).Radius(6).Background(t.SurfaceHover).Center().Children(func() {
				ui.Icon(c, albumsIcon).Size(14, 14).TextColor(t.TextMuted)
			})
			ui.Text(c, al.Name).FontSize(13).SingleLine().Ellipsis("…").
				Shrink(1).MinWidth(0)
			ui.Spacer(c)
			ui.Text(c, locales.CountItems(al.Count)).FontSize(11.5).TextColor(t.TextMuted)
		})
		if row.Clicked() {
			a.addChosenToAlbum(al)
		}
	}).Grow(1)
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

// askTrashChosen asks before the chosen assets go to the trash.
func (a *app) askTrashChosen() {
	s := &a.main.selection
	if s.busy || s.chosen.Len() == 0 {
		return
	}
	s.trashAsk = true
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

// openAlbumPick shows the albums the chosen assets can be added to,
// loading them the first time.
func (a *app) openAlbumPick() {
	s := &a.main.selection
	if s.busy || s.chosen.Len() == 0 {
		return
	}
	s.albumPick = true
	s.albumPickList = ui.ListState{}
	if f := &a.main.albums; (!f.loaded || f.stale) && !f.loading && f.err == nil {
		a.loadAlbums(f)
	}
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
	s.albumPick = false
	s.seq++
	seq := s.seq
	s.busy, s.action = true, locales.AddingToAlbum()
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

// loadShownDays loads the days the timeline shows, and those just past its
// end, so that a scroll finds them ready; a day a refresh kept loads again
// when it is shown.
func (a *app) loadShownDays(f *feed, starts []int) {
	first, last := f.list.Visible()
	if last < first {
		// Nothing laid out yet: the top of the timeline shows.
		a.loadDay(f, 0)
		return
	}
	ahead := last + 8
	for i := range f.days {
		if starts[i] > ahead {
			break
		}
		if starts[i+1] <= first {
			continue
		}
		a.loadDay(f, i)
	}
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

// albumsPage shows the grid of albums, under the field that narrows it to
// the albums whose names hold what is typed.
func (a *app) albumsPage(c *ui.Context, f *feed) {
	t := c.Theme()
	q := strings.ToLower(strings.TrimSpace(a.main.albumQuery))
	shown := f.albums
	if q != "" {
		shown = make([]*album, 0, len(f.albums))
		for _, al := range f.albums {
			if strings.Contains(strings.ToLower(al.Name), q) {
				shown = append(shown, al)
			}
		}
	}
	ui.Column(c).Fill().Children(func() {
		a.albumDialogs(c)
		ui.Row(c).Height(28).Margin(12, 12, 0, 12).Children(func() {
			ui.SearchField(c.Key("album-filter"), &a.main.albumQuery).
				Width(albumFilterW).Radius(14).
				Placeholder(locales.AlbumFilter()).Label(locales.AlbumFilter())
		})
		if len(shown) == 0 {
			ui.Column(c).Grow(1).Center().Gap(6).Padding(24).Children(func() {
				ui.Text(c, locales.SearchNoMatchingAlbums()).FontSize(15).FontWeight(600)
				ui.Text(c, locales.AlbumFilterEmpty()).FontSize(12.5).
					TextColor(t.TextMuted).MaxWidth(400).TextAlign(ui.Center)
			})
			return
		}
		a.albumGrid(c, f, shown)
	})
}

// albumGrid shows the albums of the grid: a cover, a name and its count.
// A click opens the album's days; a press dims its cover at once.
func (a *app) albumGrid(c *ui.Context, f *feed, albums []*album) {
	t := c.Theme()
	ui.GridView(c, &f.grid, len(albums), 168, 176, func(i int) {
		al := albums[i]
		cell := ui.Column(c).Fill().Gap(4).Label(al.Name).Cursor(ui.CursorPointer)
		pressed := false
		if b, ok := cell.PressedButton(); ok && b == 0 {
			pressed = true
		}
		cell.Children(func() {
			cover := ui.Box(c).Grow(1).MinHeight(0).Radius(10).Clip().Background(t.SurfaceHover)
			if al.Bm != nil {
				cover.Children(func() { ui.Image(c, al.Bm).Fill().Fit(ui.Cover) })
			} else {
				cover.Center().Children(func() {
					ui.Icon(c, albumsIcon).Size(20, 20).TextColor(t.TextMuted)
				})
			}
			if pressed {
				cover.Children(func() {
					ui.Box(c).Absolute().Fill().IgnoreInput(true).
						Background(ui.RGBA(0, 0, 0, 0.10))
				})
			}
			ui.Text(c, al.Name).FontSize(12.5).FontWeight(500).SingleLine().Ellipsis("…")
			ui.Text(c, locales.CountItems(al.Count)).FontSize(11).TextColor(t.TextMuted)
		})
		a.albumContextMenu(c, cell, al)
		if cell.Clicked() {
			a.openAlbum(al)
		}
	}).Grow(1).
		// The scroll view starts clear of the field above it, the bar with
		// it, while its albums keep their room from the card's edges.
		Margin(12, 0, 0, 0).Padding(0, 12, 12, 12)
}

// albumContextMenu gives an album of the grid its context menu, drawn in
// the window on Liquid Glass: uploading photos from disk, adding photos
// already on the server, and the changes that need the server.
func (a *app) albumContextMenu(c *ui.Context, target ui.Element, al *album) {
	if al.menuOpen && a.main.albumMenu != al.ID {
		// Another album's menu opened since: this one closes.
		al.menuOpen = false
	}
	if al.menuOpen {
		// While the menu shows, a press anywhere else only closes it, as a
		// menu of the platform's does: the shield, built before the panel
		// in the overlay, takes that press, so nothing under the pointer
		// is chosen, and the pointer's hover freezes with it.
		ui.Overlay(c, func() {
			shield := ui.Box(c).Absolute().Fill()
			if shield.Pressed() {
				al.menuOpen = false
				a.main.albumMenu = ""
			}
		})
	}
	m := ui.ContextMenuBase(c, target, &al.menuOpen)
	m.Popup(func(panel ui.Element) {
		a.main.albumMenu = al.ID
		a.albumMenuPanel(c, m, panel, al)
	})
}

// albumMenuPanel fills the glass of an album's context menu with its items:
// each a glyph and its name, the last to delete the album in the warning's
// color.
func (a *app) albumMenuPanel(c *ui.Context, m ui.MenuParts, panel ui.Element, al *album) {
	t := c.Theme()
	// The glass lights its own rim but casts no shadow, as the system's
	// does not: over the busy grid, the shade gives it the depth it needs.
	shade := ui.RGBA(0, 0, 0, 0.22)
	if t.Dark {
		shade = ui.RGBA(0, 0, 0, 0.5)
	}
	panel.Padding(5).Gap(1).MinWidth(188).Radius(14).Material(glass.Glass{}).
		Shadow(0, 10, 30, 0, shade).
		// It grows out of the point it opened at, as a menu does from the
		// pointer. It comes in by scale and fade, never a blur: MyGo paints
		// a blurred element into a layer of its own, where the glass would
		// read an empty backdrop and show as an opaque pane until the blur
		// ends.
		TransformOrigin(0, 0).
		Transition(ui.ElementTransition{
			Animation: &albumMenuMotion,
			Enter:     &ui.Motion{Scale: 0.92},
		})
	panel.Children(func() {
		a.albumMenuItem(c, m, uploadIcon, locales.AlbumUploadLocal(), t.Text, func() { a.beginAlbumUpload(al) })
		a.albumMenuItem(c, m, addPhotosIcon, locales.AlbumAddPhotosMenu(), t.Text, func() { a.beginAlbumAdd(al) })
		ui.Box(c).Height(1).AlignSelf(ui.Stretch).Margin(4, 2).
			Background(t.Border.Alpha(0.7))
		a.albumMenuItem(c, m, renameIcon, locales.AlbumRenameMenu(), t.Text, func() { a.beginAlbumRename(al) })
		a.albumMenuItem(c, m, deleteIcon, locales.AlbumDeleteMenu(), t.Danger, func() { a.beginAlbumDelete(al) })
	})
}

// albumMenuItem is one item of the album menu: a glyph, a name, and a
// highlight that reads on the glass. The pointer going down on it deepens
// the highlight at once, before the choice lands on release.
func (a *app) albumMenuItem(c *ui.Context, m ui.MenuParts, icon *ui.SVG, label string, ink ui.Color, fn func()) {
	t := c.Theme()
	_, _, _, hover, press := glassControlFaces(t)
	item := m.Item().Height(30).Padding(0, 9).Gap(9).Radius(8).AlignItems(ui.Center)
	pressed := false
	if b, ok := item.PressedButton(); ok && b == 0 {
		pressed = true
	}
	switch {
	case pressed:
		item.Background(press)
	case item.Highlighted():
		item.Background(hover)
	}
	item.Children(func() {
		ui.Icon(c, icon).Size(14, 14).TextColor(ink.Alpha(0.75))
		ui.Text(c, label).FontSize(13).TextColor(ink)
	})
	if item.Clicked() {
		fn()
	}
}

// beginAlbumDelete asks before an album of the grid is deleted.
func (a *app) beginAlbumDelete(al *album) {
	d := &a.main.albumDelete
	d.album, d.open = al, true
}

// albumDialogs shows the dialogs of the albums page: the alert asking to
// delete an album, and the dialog renaming one.
func (a *app) albumDialogs(c *ui.Context) {
	d := &a.main.albumDelete
	if d.album != nil {
		al := d.album
		switch ui.AlertDialog(c, &d.open, locales.AlbumDeleteTitle(al.Name),
			locales.AlbumDeleteDetail(), locales.CommonCancel(), locales.CommonDelete()) {
		case 1:
			d.album = nil
			a.deleteAlbum(al)
		case 0, ui.AlertDismissed:
			d.album = nil
		}
	}
	t := c.Theme()
	r := &a.main.albumRename
	ui.Modal(c, &r.open, func() {
		ui.Column(c).Width(320).Gap(10).Children(func() {
			ui.Text(c, locales.AlbumRenameTitle()).FontSize(15).FontWeight(600)
			ui.Field(c, locales.AlbumName(), func() {
				ui.TextInput(c, &r.value).AutoFocus().Disabled(r.busy).
					OnSubmit(a.saveAlbumRename)
			}).Error(r.err)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, locales.CommonCancel()).Disabled(r.busy).Clicked() {
					r.open = false
				}
				ui.PrimaryButton(c, locales.CommonSave()).Disabled(r.busy).
					OnClick(a.saveAlbumRename)
			})
			if r.busy {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Spinner(c).Label(locales.AlbumRenaming())
					ui.Text(c, locales.AlbumRenamingEllipsis()).FontSize(12).TextColor(t.TextMuted)
				})
			}
		})
	})
}

// beginAlbumRename opens the dialog that renames an album of the grid.
func (a *app) beginAlbumRename(al *album) {
	r := &a.main.albumRename
	*r = albumRenameState{open: true, album: al, value: al.Name, seq: r.seq + 1}
}

// saveAlbumRename gives the album the typed name, through the server.
func (a *app) saveAlbumRename() {
	r := &a.main.albumRename
	if r.album == nil || r.busy || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	name := strings.TrimSpace(r.value)
	if name == "" {
		r.err = locales.AlbumNameRequired()
		return
	}
	if name == r.album.Name {
		r.open = false
		return
	}
	base, token, id := a.login.serverURL, a.login.user.Token, r.album.ID
	r.seq++
	seq := r.seq
	r.busy, r.err = true, ""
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
			r.album, r.open = nil, false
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
	al.menuOpen = false
	a.main.albumMenu = ""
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
func (a *app) dialogMessage(c *ui.Context, msg string, ink ui.Color, action string, fn func()) {
	ui.Column(c).Fill().Center().Gap(10).Padding(24).Children(func() {
		ui.Text(c, msg).FontSize(12.5).TextColor(ink).MaxWidth(460).
			TextAlign(ui.Center)
		if action != "" && fn != nil {
			ui.Button(c, action).OnClick(fn)
		}
	})
}

// uploadRowH is how tall one file of the upload tasks is.
const uploadRowH = 52

// uploadTasks floats the files of the local uploads over the window: each
// one's state, how far it came, and how it ended. The panel stays while the
// rest of the window is used; the title bar's upload tasks button shows and
// hides it, and clearing the tasks removes both.
func (a *app) uploadTasks(c *ui.Context, anchor ui.Element) {
	u := &a.main.upload
	if !u.open || len(u.files) == 0 || !anchor.Valid() {
		return
	}
	t := c.Theme()
	winW, winH := c.Size()
	rows := float32(min(max(len(u.files), 3), 8))
	width := min(float32(400), winW-64)
	height := min(max(120+rows*uploadRowH, 280), 540)
	height = min(height, winH-140)
	// The glass lights its own rim but casts no shadow: over the window,
	// the shade gives it the depth it needs.
	shade := ui.RGBA(0, 0, 0, 0.22)
	if t.Dark {
		shade = ui.RGBA(0, 0, 0, 0.5)
	}
	ui.Overlay(c, func() {
		panel := ui.Column(c.Key("upload-tasks")).Width(width).Height(height).
			Padding(12).Gap(10).Radius(16).Material(glass.Glass{}).
			Shadow(0, 10, 30, 0, shade).
			AttachTo(anchor, ui.AnchorBottomLeft, ui.AnchorTopLeft).
			Margin(6, 0, 0, 0).AttachEdgeMargin(12).
			// It grows out of the button it hangs from and fades as it
			// comes and goes. No blur: MyGo paints a blurred element into
			// a layer of its own, where the glass would read an empty
			// backdrop and show as an opaque pane until the blur ends.
			TransformOrigin(0, 0).
			Transition(ui.ElementTransition{
				Animation:    &albumMenuMotion,
				Enter:        &ui.Motion{Scale: 0.94},
				Exit:         &ui.Motion{Scale: 0.96},
				ExitDuration: 120 * time.Millisecond,
				ExitEase:     ui.EaseOut,
			})
		panel.Children(func() {
			a.uploadTasksHeader(c)
			ui.Box(c).Grow(1).MinHeight(0).Children(func() {
				a.uploadFileList(c)
			})
			a.uploadTasksFooter(c)
		})
	})
}

// uploadTasksHeader tells what the tasks are doing: the upload's progress
// while it runs.
func (a *app) uploadTasksHeader(c *ui.Context) {
	t := c.Theme()
	u := &a.main.upload
	ui.Column(c).Gap(6).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, locales.UploadTasksTitle()).FontSize(15).FontWeight(600)
			ui.Spacer(c)
			if u.busy {
				ui.Spinner(c).Size(14, 14).Label(locales.UploadUploading())
			}
		})
		switch {
		case u.busy && u.adding:
			ui.Progress(c, -1).Height(6).Background(t.Text.Alpha(0.14)).
				Label(locales.AddingToAlbum())
		case u.busy:
			ui.Progress(c, uploadOverall(u.batchFiles())).Height(6).
				Background(t.Text.Alpha(0.14)).Label(locales.UploadProgress())
		}
	})
}

// uploadFileList lists the files of the upload, each row telling its own
// progress.
func (a *app) uploadFileList(c *ui.Context) {
	u := &a.main.upload
	if u.scrollEnd {
		u.list.ScrollToEnd()
		u.scrollEnd = false
	}
	ui.List(c.Key("upload-tasks-list"), &u.list, len(u.files), func(i int) {
		a.uploadFileRow(c, &u.files[i])
	})
}

// uploadFileRow shows one file: its name, how far it came, and, for one
// that failed, why.
func (a *app) uploadFileRow(c *ui.Context, f *uploadFile) {
	t := c.Theme()
	well, _, _, _, _ := glassControlFaces(t)
	status, ink := uploadFileStatus(t, f)
	icon, iconInk := uploadIcon, ink
	switch f.status {
	case uploadDone:
		icon, iconInk = checkIcon, t.Success
	case uploadDuplicate:
		icon, iconInk = errorIcon, t.Warning
	case uploadTrashed:
		// The server holds the file already, in the trash: a bin says
		// where it is, not an upload that still comes.
		icon = deleteIcon
	}
	row := ui.Row(c).Height(uploadRowH).Gap(10).
		AlignItems(ui.Center).Label(locales.NameWithStatus(f.name, status))
	if f.err != "" {
		row.Tooltip(f.err)
	}
	row.Children(func() {
		ui.Box(c).Size(28, 28).Shrink(0).Radius(7).Background(well).Center().
			Children(func() {
				ui.Icon(c, icon).Size(14, 14).TextColor(iconInk)
			})
		ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, f.name).FontSize(12.5).SingleLine().Ellipsis("…").
					Shrink(1).MinWidth(0)
				ui.Spacer(c)
				ui.Text(c, status).FontSize(11.5).TextColor(ink).
					Width(46).TextAlign(ui.End).SingleLine()
			})
			if f.status == uploadFailed || f.status == uploadTrashed {
				msg := f.err
				ink := t.Danger
				if f.status == uploadTrashed {
					ink = t.Warning
					if msg == "" {
						msg = locales.UploadInTrash()
					}
				} else if msg == "" {
					msg = locales.UploadFailed()
				}
				ui.Text(c, msg).FontSize(11).TextColor(ink).
					SingleLine().Ellipsis("…")
				return
			}
			barInk := t.Accent
			if f.status == uploadWaiting {
				barInk = t.Text.Alpha(0.35)
			}
			ui.Progress(c, uploadFileFraction(f)).Height(4).
				Background(t.Text.Alpha(0.12)).TextColor(barInk).
				Label(locales.UploadProgressOf(f.name))
		})
	})
}

// uploadTasksFooter lets the upload go on without the task list, and
// empties the list once it ends.
func (a *app) uploadTasksFooter(c *ui.Context) {
	t := c.Theme()
	u := &a.main.upload
	ui.Row(c).Height(28).AlignItems(ui.Center).Gap(6).Children(func() {
		if u.busy {
			ui.Text(c, locales.UploadContinueNote()).
				FontSize(11).TextColor(t.Text.Alpha(0.6)).SingleLine().
				Ellipsis("…").Shrink(1).MinWidth(0)
			ui.Spacer(c)
			a.uploadTasksButton(c, locales.CommonHide(), func() { u.open = false })
			return
		}
		ui.Spacer(c)
		a.uploadTasksButton(c, locales.UploadClear(), a.clearUploadTasks)
		a.uploadTasksButton(c, locales.CommonHide(), func() { u.open = false })
	})
}

// uploadTasksButton is a quiet button of the task list, on its glass.
func (a *app) uploadTasksButton(c *ui.Context, label string, fn func()) {
	t := c.Theme()
	_, _, _, hover, press := glassControlFaces(t)
	b := ui.ButtonBase(c).Height(26).Padding(0, 10).Radius(8).Label(label)
	switch {
	case b.Pressed():
		b.Background(press)
	case b.Hovered():
		b.Background(hover)
	}
	b.Children(func() {
		ui.Text(c, label).FontSize(12.5).FontWeight(500).
			TextColor(t.Text.Alpha(0.9)).SingleLine()
	})
	if b.Clicked() {
		fn()
	}
}

// clearUploadTasks empties the upload task list, which takes the title
// bar's button away with it.
func (a *app) clearUploadTasks() {
	u := &a.main.upload
	if u.busy {
		return
	}
	a.main.upload = albumUpload{seq: u.seq}
}

// uploadFileStatus words how one file of the upload went, and the color
// its words take.
func uploadFileStatus(t *ui.Theme, f *uploadFile) (string, ui.Color) {
	switch f.status {
	case uploadSending:
		if f.size > 0 {
			pct := int(min(float64(f.sent)*100/float64(f.size), 100))
			return fmt.Sprintf("%d%%", pct), t.Accent
		}
		return locales.UploadStatusUploading(), t.Accent
	case uploadDone:
		return locales.UploadStatusUploaded(), t.Text.Alpha(0.65)
	case uploadDuplicate:
		return locales.UploadStatusAdded(), t.Text.Alpha(0.65)
	case uploadFailed:
		return locales.UploadStatusFailed(), t.Danger
	case uploadTrashed:
		return locales.UploadStatusTrashed(), t.Warning
	default:
		return locales.UploadStatusWaiting(), t.Text.Alpha(0.65)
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
// open keeps its days, which show at once.
func (a *app) openAlbum(al *album) {
	a.main.albumOpen = al
	f := &a.main.albumFeed
	if f.source.album == al.ID && (f.loaded || f.loading) {
		if f.loading || !f.stale {
			return
		}
		// The album's days are stale: they show until the fresh ones come.
		a.reloadFeed(f)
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
	a.openAlbum(al)
}

// closeAlbum leaves the open album for what opened it: the grid of albums,
// or, for an album the image page's details opened, that page again.
func (a *app) closeAlbum() {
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
}

// selectSection shows another section, loading it the first time. Asking
// for the section shown again leaves the image page, or an open album for
// the grid.
func (a *app) selectSection(s section) {
	a.endSelect()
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
	if s != sectionAlbums {
		a.main.albumOpen = nil
	}
	a.main.section = s
	// Choosing a section shows its own page, not one it opened before.
	a.main.explore.open = exploreHome
	a.main.explore.filtersOpen = false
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
	f.source = timelineSource{favorites: s == sectionFavorites}
	a.loadTimeline(f)
}

// refreshSection loads the section shown again.
func (a *app) refreshSection() {
	a.endSelect()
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
	text := strings.TrimSpace(s.query)
	req := searchRequest{
		text:      text,
		mode:      s.mode,
		mediaType: s.mediaType,
		favorite:  s.favorite,
		albums:    append([]string(nil), s.albumIDs...),
		noAlbum:   s.noAlbum,
		persons:   append([]string(nil), s.personIDs...),
	}
	if req.empty() {
		return
	}
	a.endSelect()
	a.closeViewer()
	s.filtersOpen = false
	s.filtersShown = true
	s.albumPicker = false
	s.albumQuery = ""
	s.albumSearchPending = false
	s.personPicker = false
	s.personQuery = ""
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
	s.open = false
	s.focused = false
	s.focusPending = false
	s.filtersOpen = false
	s.filtersShown = false
	s.albumPicker = false
	s.albumQuery = ""
	s.albumSearchPending = false
	// Changes that came while the results covered the section show now.
	a.reloadShown()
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
					s.mode = searchSmart
				} else {
					s.mode = searchFileName
				}
			}
		})
	}()
}

// enterMain shows the main window after a login, with the photos of the
// server, growing the window from the login card's size.
func (a *app) enterMain() {
	a.stopVideo()
	a.main = mainState{}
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
	}
	return days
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
		defer func() { <-thumbLoads }()
		bm, err := fetchThumbnail(base, token, p.ID)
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
		defer func() { <-thumbLoads }()
		bm, err := fetchPersonThumbnail(base, token, p.ID)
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
