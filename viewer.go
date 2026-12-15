package main

import (
	"errors"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"immich-mygo/locales"
)

// The image page keeps this much room around the photo at fit, in DIPs, and
// grows it to maxViewerZoom times the fit, a zoomStep a click.
const (
	viewerPad     = 20
	maxViewerZoom = 6
	zoomStep      = 1.25
	// detailsW is the width of the details panel, in DIPs, detailsMargin how
	// far it stands from the stage's top, bottom and right edges, and
	// detailsSlide how long it takes to slide in or out, the photo making
	// room as it goes.
	detailsW      = 300
	detailsMargin = 12
	detailsSlide  = 200 * time.Millisecond
	// livePressDelay is how long a press on a live photo's still lasts
	// before its motion plays, and livePressSlop how far it may wander
	// before the press is a drag.
	livePressDelay = 300 * time.Millisecond
	livePressSlop  = 8
)

// arrowFadeMotion is how the arrows come fully out as the pointer enters the
// stage, and settle faint again as it leaves.
var arrowFadeMotion = ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut}

// viewerSlideMotion is how a photo slides in as the page walks to another,
// the one leaving going the other way.
var viewerSlideMotion = ui.Animation{Duration: 240 * time.Millisecond, Ease: ui.EaseOut}

// viewer is the image page: one asset of a timeline shown large, which the
// arrows beside it and the keyboard walk through, and which the wheel,
// pinch and drag zoom and pan.
type viewer struct {
	// feed is the timeline the page browses; id names the asset shown, and
	// dayKey the day the header names.
	feed   *feed
	id     string
	dayKey string
	// cols is how many columns the grid held the tile the page was opened
	// from: the page flies from that tile and back to it, and a grid that
	// fits another number while the page is open holds other tiles. section
	// and page are where that tile stood: the flight is tied to them too,
	// so that another page or section switching in its place makes no
	// flight from a tile that is not the one the page came from.
	cols    int
	section section
	page    cardPage
	// bm is the larger image once it loads; err why it did not. gif plays
	// an animated image in its place, whose preview is a still.
	bm  *ui.Bitmap
	gif *ui.VideoPlayer
	err error
	// zoom is how much larger than fit the photo shows, pan how far its
	// center is from the stage's, in DIPs. panning tells that the press
	// under way began on the photo, and pans it wherever the pointer goes;
	// panLastX and panLastY are where the pointer was at its last move.
	zoom       float32
	panX, panY float32
	panning    bool
	panLastX   float32
	panLastY   float32
	// attempt numbers the loads, so that one that finishes after the page
	// moved to another asset is dropped.
	attempt int
	// focusStage asks the next frame to give the stage the keyboard, as
	// the page opens: its box may take the place, and so the state, of
	// the list it replaced, which AutoFocus would take for an element
	// already there.
	focusStage bool
	// pendingKey is the day past the page's edge a move waits to enter
	// while it loads, and pendingDelta the way the move goes; both zero
	// while no move waits. navDir is the way the page last walked, 1 to the
	// photo after or -1 to the one before, 0 as it opened, which the slide
	// into another photo goes; backStreak counts the walks to the photo
	// before in a row, which a delete follows.
	pendingKey   string
	pendingDelta int
	navDir       int
	backStreak   int
	// showDetails tells whether the details panel is out; details is what
	// it shows once loaded, and detailsErr why it did not.
	showDetails    bool
	details        *assetDetails
	detailsErr     error
	detailsAttempt int
	// favorite tells that the asset shown is one of the user's favorites,
	// and favoriteBusy that a change of the mark is on its way; deleteBusy
	// tells that a move to the trash or a delete for good is.
	favorite     bool
	favoriteBusy bool
	deleteBusy   bool
	// trashDelete shows the alert that asks before the asset of the trash
	// the page shows is deleted for good.
	trashDelete *ui.Signal[bool]
	// liveAt is when the press that shows a live photo's motion began,
	// zero while none does, where it began, and liveOn tells that the
	// motion plays.
	liveAt time.Time
	liveX  float32
	liveY  float32
	liveOn bool
}

// zoomFactor is how much larger than fit the photo shows, 1 before the page
// set a zoom.
func (v *viewer) zoomFactor() float32 {
	if v.zoom < 1 {
		return 1
	}
	return v.zoom
}

// openPhoto shows the image page on a photo of a timeline. cols, section
// and page are where the grid held the photo's tile: the page's flight from
// the tile and back is tied to them.
func (a *app) openPhoto(f *feed, day, index, cols int, section section, page cardPage) {
	if day < 0 || day >= len(f.days) {
		return
	}
	d := f.days[day]
	if !d.loaded || index < 0 || index >= len(d.photos) {
		return
	}
	a.main.viewer = &viewer{focusStage: true, showDetails: a.preferences.DetailsOpen, cols: cols, section: section, page: page,
		trashDelete: ui.NewSignal(false)}
	a.showViewerPhoto(f, d.key, d.photos[index].ID)
	a.changed()
}

// showViewerPhoto shows the asset id of the timeline, loading its larger
// image off the UI thread and publishing it through app.update.
func (a *app) showViewerPhoto(f *feed, dayKey, id string) {
	v := a.main.viewer
	if v == nil {
		return
	}
	changed := v.id != id
	v.feed = f
	v.dayKey = dayKey
	v.id = id
	if v.gif != nil {
		v.gif.Close()
		v.gif = nil
	}
	v.bm = nil
	v.err = nil
	v.zoom, v.panX, v.panY = 1, 0, 0
	v.panning = false
	// A video plays in the system's player, which reads it through the
	// loopback server; another asset closes it.
	p := v.photo()
	if p != nil && p.Video {
		a.playVideo(id)
	} else {
		a.stopVideo()
	}
	if changed {
		// Another asset: its details are not this one's, nor its favorite
		// mark.
		v.details = nil
		v.detailsErr = nil
		v.detailsAttempt++
		v.favorite = false
		v.favoriteBusy = false
		if p != nil {
			v.favorite = p.Favorite
		}
		if v.showDetails {
			a.loadDetails(v)
		}
	}
	v.attempt++
	attempt := v.attempt
	base, token := a.login.serverURL, a.login.user.Token
	if p != nil && !p.Video && p.Duration > 0 {
		// An animated image: its preview is a still, so the page plays the
		// original. One that is no GIF after all falls back to the preview.
		go func() {
			dec, err := fetchGIF(base, token, id)
			if err != nil {
				a.loadViewerPreview(v, attempt, base, token, id)
				return
			}
			a.update(func() {
				if a.main.viewer != v || attempt != v.attempt {
					return
				}
				player, err := ui.NewVideoPlayer(dec)
				if err != nil {
					a.loadViewerPreview(v, attempt, base, token, id)
					return
				}
				v.gif = player.SetLoop(true)
			})
		}()
		return
	}
	a.loadViewerPreview(v, attempt, base, token, id)
	a.changed()
}

// errNoThumbhash tells that Immich has no thumbhash of the asset, as for
// one whose thumbnail job did not run: the page says the thumbnail failed.
var errNoThumbhash = errors.New("no thumbhash")

// loadViewerPreview loads the larger image of the asset shown, off the UI
// thread and published through app.update.
func (a *app) loadViewerPreview(v *viewer, attempt int, base, token, id string) {
	go func() {
		// An asset without a thumbhash has no thumbnail Immich made: the
		// page says so, rather than leaving the preview's failure to tell
		// of a picture the server does not have.
		if hash, err := fetchAssetThumbhash(base, token, id); err == nil &&
			(hash == nil || *hash == "") {
			a.update(func() {
				if a.main.viewer != v || attempt != v.attempt {
					return
				}
				v.err = errNoThumbhash
			})
			return
		}
		bm, err := fetchPreview(base, token, id)
		a.update(func() {
			if a.main.viewer != v || attempt != v.attempt {
				return
			}
			if err != nil {
				v.err = err
				return
			}
			v.bm = bm
		})
	}()
}

// reloadViewerPhoto loads the image shown again, after it failed.
func (a *app) reloadViewerPhoto() {
	v := a.main.viewer
	if v == nil || v.feed == nil {
		return
	}
	a.showViewerPhoto(v.feed, v.dayKey, v.id)
}

// closeViewer puts the timeline back.
func (a *app) closeViewer() {
	v := a.main.viewer
	a.stopVideo()
	a.stopGIF()
	a.main.viewer = nil
	if v != nil {
		// Changes the server told of while the page was open show now,
		// which the page kept from loading while it showed.
		a.reloadShown()
	}
	a.changed()
}

// stopGIF stops the animation the image page plays, if one plays.
func (a *app) stopGIF() {
	if v := a.main.viewer; v != nil && v.gif != nil {
		v.gif.Close()
		v.gif = nil
	}
}

// toggleDetails shows or hides the details panel, loading what it tells the
// first time.
func (a *app) toggleDetails() {
	v := a.main.viewer
	if v == nil {
		return
	}
	v.showDetails = !v.showDetails
	a.preferences.DetailsOpen = v.showDetails
	if err := appPrefs.save(a.preferences); err != nil {
		log.Printf("saving the preferences: %v", err)
	}
	if v.showDetails && v.details == nil && v.detailsErr == nil {
		a.loadDetails(v)
	}
	a.changed()
}

// toggleFavorite marks the asset shown as a favorite, or takes the mark
// away, off the UI thread, and keeps what the server says of it.
func (a *app) toggleFavorite(v *viewer) {
	if v == nil || v.favoriteBusy || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	id, favorite := v.id, !v.favorite
	v.favoriteBusy = true
	a.changed()
	base, token := a.login.serverURL, a.login.user.Token
	a.expectFavoriteEcho([]string{id}, favorite)
	go func() {
		got, err := setAssetFavorite(base, token, id, favorite)
		a.update(func() {
			if a.main.viewer != v || v.id != id {
				return
			}
			v.favoriteBusy = false
			if err != nil {
				a.forgetFavoriteEcho([]string{id})
				a.notice = locales.FavoriteUpdateFailed(err.Error())
				return
			}
			v.favorite = got
			// The timeline the page walks keeps the mark too, so that the
			// asset shows it when the page comes back to it.
			if p := v.photo(); p != nil {
				p.Favorite = got
			}
		})
	}()
}

// loadDetails loads what the details panel tells of the asset shown, off
// the UI thread and published through app.update.
func (a *app) loadDetails(v *viewer) {
	if a.login.user == nil || a.login.user.Token == "" {
		return
	}
	v.detailsErr = nil
	v.detailsAttempt++
	attempt := v.detailsAttempt
	id := v.id
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		d, err := fetchAssetDetails(base, token, id)
		a.update(func() {
			if a.main.viewer != v || attempt != v.detailsAttempt || v.id != id {
				return
			}
			if err != nil {
				v.detailsErr = err
				return
			}
			v.details = d
		})
	}()
}

// viewerDay is the index of the day the page's photo belongs to, or -1.
func (v *viewer) viewerDay() int {
	if v.feed == nil {
		return -1
	}
	for i, d := range v.feed.days {
		if d.key == v.dayKey {
			return i
		}
	}
	return -1
}

// photoIndex is where the photo id sits among a day's photos, or -1.
func photoIndex(d *timelineDay, id string) int {
	for j, p := range d.photos {
		if p.ID == id {
			return j
		}
	}
	return -1
}

// viewerNeighbor tells whether a photo waits delta photos along the
// timeline, loaded or not: the arrows dim at the timeline's ends.
func (a *app) viewerNeighbor(delta int) bool {
	v := a.main.viewer
	if v == nil || v.feed == nil || delta == 0 {
		return false
	}
	f := v.feed
	i := v.viewerDay()
	if i < 0 {
		return false
	}
	if j := photoIndex(f.days[i], v.id); j >= 0 {
		if next := j + delta; next >= 0 && next < len(f.days[i].photos) {
			return true
		}
	}
	step := 1
	if delta < 0 {
		step = -1
	}
	for k := i + step; k >= 0 && k < len(f.days); k += step {
		if f.days[k].count > 0 {
			return true
		}
	}
	return false
}

// viewerMove walks the image page delta photos along the timeline, as the
// arrows and keys ask, noting the way it goes for the slide into the photo
// and for the way a delete follows.
func (a *app) viewerMove(delta int) {
	v := a.main.viewer
	if v == nil || v.feed == nil || delta == 0 || v.deleteBusy {
		return
	}
	if a.viewerNeighbor(delta) {
		v.navDir = delta
		if delta < 0 {
			v.backStreak++
		} else {
			v.backStreak = 0
		}
	}
	a.viewerMoveBy(delta)
}

// viewerMoveBy walks the image page delta photos along the timeline. Past
// the photos a day shows loaded, the page enters the day after it: one
// loaded already shows its first or last photo, and one still to come does
// so when it loads.
func (a *app) viewerMoveBy(delta int) {
	v := a.main.viewer
	if v == nil || v.feed == nil || delta == 0 {
		return
	}
	f := v.feed
	i := v.viewerDay()
	if i < 0 {
		return
	}
	d := f.days[i]
	if j := photoIndex(d, v.id); j >= 0 {
		if next := j + delta; next >= 0 && next < len(d.photos) {
			v.pendingKey, v.pendingDelta = "", 0
			a.showViewerPhoto(f, d.key, d.photos[next].ID)
			return
		}
	}
	step := 1
	if delta < 0 {
		step = -1
	}
	a.viewerStepDay(f, i+step, step)
}

// viewerStepDay enters the next day with photos from day from, walking the
// way step: one loaded shows its first or last photo, one not loaded loads
// first, and the page enters it when it comes. A day that failed loads
// again, as a click on its heading asks it.
func (a *app) viewerStepDay(f *feed, from, step int) {
	v := a.main.viewer
	if v == nil || v.feed != f || step == 0 {
		return
	}
	v.pendingKey, v.pendingDelta = "", 0
	for i := from; i >= 0 && i < len(f.days); i += step {
		d := f.days[i]
		if !d.loaded {
			if d.count <= 0 {
				continue
			}
			d.err = nil
			v.pendingKey, v.pendingDelta = d.key, step
			a.loadDay(f, i)
			return
		}
		if len(d.photos) == 0 {
			continue
		}
		j := 0
		if step < 0 {
			j = len(d.photos) - 1
		}
		a.showViewerPhoto(f, d.key, d.photos[j].ID)
		return
	}
}

// viewerPosition is where the photo shown sits among the timeline's assets,
// and how many it holds: the days count as the server told them, the loaded
// ones as they loaded.
func (a *app) viewerPosition() (int, int) {
	v := a.main.viewer
	if v == nil || v.feed == nil {
		return 0, 0
	}
	before, n, total := 0, 0, 0
	found := false
	for _, d := range v.feed.days {
		total += d.count
		if found {
			continue
		}
		if d.loaded && d.key == v.dayKey {
			if j := photoIndex(d, v.id); j >= 0 {
				n = before + j + 1
				found = true
			}
		}
		if !found {
			before += d.count
		}
	}
	return n, total
}

// photo is the asset the page shows, or nil once the timeline reloads
// without it.
func (v *viewer) photo() *photo {
	if v.feed == nil {
		return nil
	}
	for _, d := range v.feed.days {
		for _, p := range d.photos {
			if p.ID == v.id {
				return p
			}
		}
	}
	return nil
}

// viewerStage is what the image page's stage shows: the video's error or
// player, an animated image, an image's error, a photo or its thumbnail, or
// the loading state.
type viewerStage uint8

const (
	viewerStageLoading viewerStage = iota
	viewerStageVideoError
	viewerStageVideo
	viewerStageGIF
	viewerStageImageError
	viewerStagePhoto
)

// viewerStageKey tells what the stage shows apart from what it showed: the
// players change under the page as the loads come. The larger image is not
// part of it: the photo follows its source, so that the preview coming in
// its place makes no new element, and so no flight the slide would lift out
// of the stage.
type viewerStageKey struct {
	kind  viewerStage
	gif   *ui.VideoPlayer
	video *ui.VideoPlayer
	live  bool
	msg   string
}

// photoPage is the card's body on the image page: the photo large on a dark
// stage, with the arrows beside it. The keyboard's left and right arrows
// walk the timeline, Escape returns to it, and +, - and 0 zoom. The wheel
// and a pinch zoom about the pointer, a double click toggles between fit
// and twice it, and dragging a zoomed photo pans it. stageSize is the card
// stage's, which is laid out before the page opens: the photo is placed by
// it on the page's first frame, and matches its tile there.
func (a *app) photoPage(v *viewer, stageSize ui.Reader[ui.Size]) {
	// The page opens afresh: the way it last walked is not the slide the
	// photo it shows comes in with.
	v.navDir = 0
	// The page stays as the viewer walks the timeline: what it shows is read
	// where it is used, from the asset the viewer is on now.
	isVideo := func() bool {
		p := v.photo()
		return p != nil && p.Video
	}
	// animated tells an animated image, which plays in a video player: the
	// stage gives it no zoom, nor the wheel, any more than a video's.
	animated := func() bool {
		p := v.photo()
		return p != nil && !p.Video && p.Duration > 0
	}
	// bm is what the stage shows: the larger image once it loads, or the
	// thumbnail standing in for it, so that the photo flies in from its
	// tile at once, not when the larger image comes.
	bm := func() *ui.Bitmap {
		if v.bm != nil {
			return v.bm
		}
		if p := v.photo(); p != nil && !p.Video {
			return p.Bm
		}
		return nil
	}
	stage := ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Hex("#0e0f13")), style.Overflow(style.Clip)).
		Focusable().FocusRing(false)
	if v.focusStage {
		stage.AutoFocus()
		v.focusStage = false
	}
	c := ui.Current()
	hover := ui.NewSignal(false)
	stage.OnHover(func(in bool) { hover.Set(in) })
	// The details panel stands over the stage's right side, clear of its
	// edges; what it covers does not zoom. It slides in and out, and the
	// photo makes room as it goes.
	panel := ui.AnimateTo(func() float32 {
		a.rev.Get()
		if v.showDetails {
			return detailsW + detailsMargin
		}
		return 0
	}, ui.Animation{Duration: detailsSlide, Ease: ui.EaseInOut})
	stageRect := func() ui.Rect {
		sz := stageSize.Get()
		return ui.Rect{W: sz.Width, H: sz.Height}
	}
	photoRect := func() ui.Rect {
		r := stageRect()
		r.W = max(r.W-panel.Get(), 0)
		return r
	}
	overPanel := func(x float32) bool {
		pw := panel.Get()
		return pw != 0 && x >= stageRect().W-pw
	}
	// livePlaying tells that a live photo's motion shows, as its still is
	// held.
	livePlaying := func() bool {
		p := v.photo()
		return p != nil && !p.Video && v.liveOn && v.bm != nil && a.video.player != nil
	}
	// A video is the player's, which sizes it to the stage: the wheel and
	// a pinch leave it at fit, as they leave a live photo's motion.
	stage.OnScroll(func(ev ui.ScrollEvent) bool {
		if v.bm == nil || isVideo() || livePlaying() || ev.DY == 0 || ev.Momentum || overPanel(ev.X) {
			return false
		}
		// A notch, or a touchpad's scroll, a little either way.
		factor := float32(math.Exp(-float64(ev.DY) * 0.002))
		a.zoomViewer(v.zoomFactor()*factor, ev.X, ev.Y, photoRect())
		return true
	})
	stage.OnPinch(func(pn ui.Pinch) {
		if v.bm == nil || isVideo() || livePlaying() || overPanel(pn.X) {
			return
		}
		a.zoomViewer(v.zoomFactor()*pn.Scale, pn.X, pn.Y, photoRect())
	})
	// A drag over the photo moves the zoomed one under the pointer. One
	// that began on the photo keeps panning wherever the pointer goes, the
	// details panel's room and the window's edge included; one that began
	// on the panel leaves the photo alone. A press held on a live photo's
	// still plays its motion, as iOS does.
	var liveTimer func()
	cancelLive := func() {
		if liveTimer != nil {
			liveTimer()
			liveTimer = nil
		}
		v.liveAt = time.Time{}
	}
	stage.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button != 0 {
				return
			}
			v.panning = !overPanel(ev.X)
			v.panLastX, v.panLastY = ev.X, ev.Y
			if !isVideo() && !animated() && !overPanel(ev.X) && ev.Clicks == 2 {
				// A double click on the photo zooms to twice the fit, and
				// back to it.
				if v.zoomFactor() > 1 {
					a.resetViewerZoom()
				} else {
					a.zoomViewer(2, ev.X, ev.Y, photoRect())
				}
				return
			}
			if p := v.photo(); !isVideo() && p != nil && p.LiveVideo != "" && v.bm != nil {
				lay := v.layout(photoRect(), v.bm)
				if lay.w > 0 && ev.X >= lay.x && ev.X < lay.x+lay.w &&
					ev.Y >= lay.y && ev.Y < lay.y+lay.h {
					v.liveAt = c.Now()
					v.liveX, v.liveY = ev.X, ev.Y
					id := p.LiveVideo
					liveTimer = c.After(livePressDelay, func() {
						liveTimer = nil
						if v.liveAt.IsZero() {
							return
						}
						dx, dy := v.panLastX-v.liveX, v.panLastY-v.liveY
						if dx > livePressSlop || dx < -livePressSlop ||
							dy > livePressSlop || dy < -livePressSlop {
							v.liveAt = time.Time{}
							return
						}
						v.liveAt = time.Time{}
						a.playLivePhoto(id)
					})
				}
			}
		case ui.PointerMove:
			dx, dy := ev.X-v.panLastX, ev.Y-v.panLastY
			v.panLastX, v.panLastY = ev.X, ev.Y
			if !v.liveAt.IsZero() {
				// A press that wanders is a drag, which pans the zoomed
				// still instead.
				if dx > livePressSlop || dx < -livePressSlop ||
					dy > livePressSlop || dy < -livePressSlop {
					cancelLive()
				}
			}
			// The moves of a press tell the button pressing: the primary's
			// alone pans.
			if ev.Button == 0 && v.panning && !isVideo() && !livePlaying() && v.zoomFactor() > 1 {
				v.panX += dx
				v.panY += dy
				a.changed()
			}
		case ui.PointerRelease, ui.PointerCancel:
			v.panning = false
			cancelLive()
			if v.liveOn {
				a.stopVideo()
				v.liveOn = false
				a.changed()
			}
		}
	})
	// The keyboard's arrows walk the timeline, Escape returns to it, Delete
	// moves the photo to the trash, or deletes one of the trash for good after
	// asking, and +, - and 0 zoom.
	stage.OnKey(func(k ui.KeyEvent) bool {
		switch k.Key {
		case ui.KeyLeft:
			a.viewerMove(-1)
			return true
		case ui.KeyRight:
			a.viewerMove(1)
			return true
		case ui.KeyEscape:
			a.closeViewer()
			return true
		case ui.KeyDelete:
			if k.Mods == 0 {
				a.deleteViewerPhoto()
				return true
			}
		case ui.KeyEqual:
			if !isVideo() && !animated() && (k.Mods == 0 || k.Mods == ui.Shift) {
				r := photoRect()
				a.zoomViewer(v.zoomFactor()*zoomStep, r.W/2, r.H/2, r)
				return true
			}
		case ui.KeyMinus:
			if !isVideo() && !animated() && k.Mods == 0 {
				r := photoRect()
				a.zoomViewer(v.zoomFactor()/zoomStep, r.W/2, r.H/2, r)
				return true
			}
		case ui.Key0:
			if !isVideo() && !animated() && k.Mods == 0 {
				a.resetViewerZoom()
				return true
			}
		case ui.KeySpace:
			if isVideo() && k.Mods == 0 {
				a.toggleVideoPlayback()
				return true
			}
		}
		return false
	})
	stage.Style(style.Cursor(func() style.CursorShape {
		a.rev.Get()
		if isVideo() || v.bm == nil || livePlaying() {
			return style.CursorDefault
		}
		if v.zoomFactor() > 1 {
			if v.panning {
				return style.CursorGrabbing
			}
			return style.CursorGrab
		}
		return style.CursorDefault
	}))
	stage.Children(func() {
		// As the page walks to another photo, the one coming slides in from
		// the side the walk goes, and the one leaving goes the other way.
		slide := ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Width(style.Fill), style.Height(style.Fill)).
			ChildExit(style.Dynamic(func() style.Attr {
				a.rev.Get()
				dir := float32(v.navDir)
				if dir == 0 {
					dir = 1
				}
				return style.TranslatePercent(-100*dir, 0)
			}))
		slide.Children(func() {
			ui.DynamicOn(func() string {
				a.rev.Get()
				return v.id
			}, func(id string) {
				dir := float32(v.navDir)
				if dir == 0 {
					dir = 1
				}
				ui.Box().Key("viewer-slide-"+id).Style(style.Width(style.Fill), style.Height(style.Fill),
					style.Enter(style.TranslatePercent(100*dir, 0)),
					style.Exit(style.TranslatePercent(-100*dir, 0)),
					ui.Animate(&ui.Transition{Animation: viewerSlideMotion, Pose: true, ExitDuration: viewerSlideMotion.Duration})).
					Children(func() {
						ui.DynamicOn(func() viewerStageKey {
							a.rev.Get()
							k := viewerStageKey{gif: v.gif, video: a.video.player, live: livePlaying()}
							vid := isVideo()
							switch {
							case vid && a.video.err != nil:
								k.kind, k.msg = viewerStageVideoError, a.video.err.Error()
							case vid && a.video.player != nil:
								k.kind = viewerStageVideo
							case v.gif != nil:
								k.kind = viewerStageGIF
							case v.err != nil:
								k.kind, k.msg = viewerStageImageError, v.err.Error()
							case bm() != nil:
								k.kind = viewerStagePhoto
							}
							return k
						}, func(k viewerStageKey) {
							switch k.kind {
							case viewerStageVideoError:
								ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Dynamic(func() style.Attr {
									return style.Padding(0, panel.Get(), 0, 0)
								})).Children(func() {
									a.viewerVideoError(a.video.err)
								})
							case viewerStageVideo:
								a.viewerVideo(v, func() float32 { return panel.Get() }, stageSize)
							case viewerStageGIF:
								a.viewerGIF(v, stageSize, func() float32 { return panel.Get() })
							case viewerStageImageError:
								// The load states center in the photo's room, not the panel's.
								ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Dynamic(func() style.Attr {
									return style.Padding(0, panel.Get(), 0, 0)
								})).Children(func() {
									a.viewerError(v)
								})
							case viewerStagePhoto:
								a.viewerPhoto(v, bm, photoRect, k.live)
							default:
								ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Dynamic(func() style.Attr {
									return style.Padding(0, panel.Get(), 0, 0)
								}), style.Align(style.Center), style.Justify(style.Center), style.Gap(10)).Children(func() {
									ui.Spinner().Label(locales.LoadingImage()).Style(style.TextColor(style.RGBA(255, 255, 255, 0.6)))
									ui.Text(locales.LoadingImageEllipsis()).Style(style.FontSize(12), style.TextColor(style.RGBA(255, 255, 255, 0.6)))
								})
							}
						})
					})
			})
		})
		// The arrows keep to the stage's sides, clear of what it centers.
		// They come fully out as the pointer comes over the stage, the
		// details panel and the photo counting, and rest faint enough to
		// leave the photo alone, as Photos' do.
		prev := ui.Column().Key("viewer-prev-zone").Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Bottom(0), style.Width(72), style.Align(style.Center), style.Justify(style.Center),
			style.Opacity(func() float32 {
				if hover.Get() {
					return 1
				}
				return 0.35
			}),
			ui.Animate(&ui.Transition{Animation: arrowFadeMotion, Opacity: true}))
		prev.Children(func() {
			a.viewerArrow(-1, backIcon)
		})
		next := ui.Column().Key("viewer-next-zone").Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Width(72), style.Align(style.Center), style.Justify(style.Center),
			style.Dynamic(func() style.Attr {
				return style.Right(panel.Get())
			}),
			style.Opacity(func() float32 {
				if hover.Get() {
					return 1
				}
				return 0.35
			}),
			ui.Animate(&ui.Transition{Animation: arrowFadeMotion, Opacity: true}))
		next.Children(func() {
			a.viewerArrow(1, forwardIcon)
		})
		ui.Show(func() bool {
			a.rev.Get()
			return v.bm != nil && !isVideo() && !livePlaying()
		}, func() {
			a.viewerZoomBar(v, photoRect, func() float32 { return 16 + panel.Get() })
		})
		ui.Show(func() bool {
			a.rev.Get()
			return v.showDetails
		}, func() {
			ui.DynamicOn(func() bool {
				return ui.Current().Theme().Dark
			}, func(dark bool) {
				a.viewerDetails(v, dark)
			})
		})
	})
}

// viewerPhoto shows the photo or its thumbnail on the stage: the larger
// image once it loads, laid out at its zoom and pan, or the still of a live
// photo while its motion plays. bm tells what the image shows now, the
// larger image once it loads or the thumbnail standing in for it. The
// image follows it rather than being made again in its place: the new
// element's Match with the one it replaces would fly, and the slide would
// lift it out of the stage, over the panel and the sidebar.
func (a *app) viewerPhoto(v *viewer, bm func() *ui.Bitmap, stage func() ui.Rect, live bool) {
	p := v.photo()
	lay := func() viewerLayout { return v.layout(stage(), bm()) }
	source := func() ui.ImageSource {
		a.rev.Get()
		if b := bm(); b != nil {
			return b
		}
		return nil
	}
	ui.Show(func() bool {
		a.rev.Get()
		return lay().w > 0
	}, func() {
		if live {
			a.viewerLiveVideo(v, lay)
		} else {
			ui.Image(source).Fit(ui.Cover).Style(style.Position(style.Absolute),
				style.Dynamic(func() style.Attr {
					a.rev.Get()
					l := lay()
					return style.Of(style.Left(l.x), style.Top(l.y), style.Width(l.w), style.Height(l.h))
				}),
				ui.Animate(photoFlight(v.id, v.cols, v.section, v.page)))
		}
	}, func() {
		// The first frame, before the stage's box is known.
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(viewerPad)).Children(func() {
			ui.Image(source).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill), ui.Animate(photoFlight(v.id, v.cols, v.section, v.page)))
		})
	})
	if p != nil && p.Video {
		a.viewerVideoMark(p.Duration)
	} else if p != nil {
		if p.Live && !live {
			a.viewerLiveMark()
		}
	}
}

// toggleVideoPlayback plays or pauses the video shown, as its button does.
func (a *app) toggleVideoPlayback() {
	p := a.video.player
	if p == nil {
		return
	}
	if p.Playing() {
		p.Pause()
	} else {
		p.Play()
	}
}

// viewerVideo shows the video of the asset on the stage: the system's
// player in the photo's room, the still until its first picture comes, and
// the controls at the bottom once it plays.
func (a *app) viewerVideo(v *viewer, panel func() float32, stageSize ui.Reader[ui.Size]) {
	p := a.video.player
	// still is what stands in for the picture until the video's first
	// comes: the larger image once it loads, or the thumbnail standing in
	// for it, so that the video flies in from its tile at once.
	still := func() *ui.Bitmap {
		if v.bm != nil {
			return v.bm
		}
		if ph := v.photo(); ph != nil {
			return ph.Bm
		}
		return nil
	}
	// stillBox is where the still shows: the video's box, in the room the
	// details panel leaves, so that the video flies to and from its tile's.
	stillBox := func(bm *ui.Bitmap) viewerLayout {
		sz := stageSize.Get()
		return v.layout(ui.Rect{W: max(sz.Width-panel(), 0), H: sz.Height}, bm)
	}
	ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Dynamic(func() style.Attr {
		return style.Padding(0, panel(), 0, 0)
	})).Children(func() {
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(viewerPad)).Children(func() {
			// The still shows until the video's first picture covers it, and
			// is the page's match with its tile: the video flies to it as
			// the page opens, and back from it as the page closes. It stays
			// under the video, so that a first picture landing mid-flight
			// covers it rather than cutting the flight short. Its source is
			// followed, not made again, so that the larger image coming
			// changes no match.
			ui.Image(func() ui.ImageSource {
				a.rev.Get()
				if bm := still(); bm != nil {
					return bm
				}
				return nil
			}).Fit(ui.Contain).Style(style.Position(style.Absolute),
				style.Dynamic(func() style.Attr {
					a.rev.Get()
					bm := still()
					if bm == nil {
						return style.Of()
					}
					l := stillBox(bm)
					return style.Of(style.Left(l.x), style.Top(l.y), style.Width(l.w), style.Height(l.h))
				}),
				style.Opacity(func() float32 {
					if p.Err() != nil {
						return 0
					}
					return 1
				}),
				ui.Animate(photoFlight(v.id, v.cols, v.section, v.page)))
			ui.Video(p).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill)).Label(locales.CommonVideo())
			ui.DynamicOn(p.Err, func(err error) {
				if err != nil {
					a.viewerVideoError(err)
				}
			})
			ui.Show(func() bool { return p.Err() == nil && !p.Ready() }, func() {
				a.viewerVideoWaiting()
			})
			ui.Show(func() bool { return p.Err() == nil && p.Ready() && p.Buffering() }, func() {
				a.viewerVideoWaiting()
			})
		})
	})
	ui.Show(func() bool { return p.Err() == nil && p.Ready() }, func() {
		a.viewerVideoControls(p, stageSize)
	})
}

// viewerGIF shows an animated image on the stage, at the box its still
// would take in the room the details panel leaves: the player taking over
// from the still then moves nothing. It shares the photo's transition with
// its thumbnail, so that closing the page flies it back as a still does.
func (a *app) viewerGIF(v *viewer, stageSize ui.Reader[ui.Size], panel func() float32) {
	lay := func() viewerLayout {
		sz := stageSize.Get()
		w, h := v.gif.Size()
		return v.layoutSize(ui.Rect{W: max(sz.Width-panel(), 0), H: sz.Height}, w, h)
	}
	ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Dynamic(func() style.Attr {
		return style.Padding(0, panel(), 0, 0)
	})).Children(func() {
		ui.DynamicOn(func() bool {
			return lay().w > 0
		}, func(known bool) {
			if known {
				ui.Video(v.gif).
					Fit(ui.Contain).Style(style.Position(style.Absolute),
					style.Dynamic(func() style.Attr {
						l := lay()
						return style.Of(style.Left(l.x), style.Top(l.y), style.Width(l.w), style.Height(l.h))
					}),
					ui.Animate(photoFlight(v.id, v.cols, v.section, v.page))).
					Label(locales.Gif())
				return
			}
			// The first frame, before the stage's box is known.
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(viewerPad)).Children(func() {
				ui.Video(v.gif).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill), ui.Animate(photoFlight(v.id, v.cols, v.section, v.page))).
					Label(locales.Gif())
			})
		})
	})
}

// viewerVideoWaiting says that the video is on its way, over its still.
func (a *app) viewerVideoWaiting() {
	ui.Column().Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0), style.Align(style.Center), style.Justify(style.Center), style.Gap(10)).Children(func() {
		ui.Spinner().Label(locales.LoadingVideo()).Style(style.TextColor(style.RGBA(255, 255, 255, 0.6)))
		ui.Text(locales.LoadingVideoEllipsis()).Style(style.FontSize(12), style.TextColor(style.RGBA(255, 255, 255, 0.6)))
	})
}

// viewerVideoError tells why the video did not play, and offers to try
// again.
func (a *app) viewerVideoError(err error) {
	ui.Column().Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0), style.Align(style.Center), style.Justify(style.Center), style.Gap(8), style.Padding(24)).
		Children(func() {
			ui.Box().Style(style.Width(48), style.Height(48), style.Radius(12), style.Background(style.RGBA(255, 255, 255, 0.08)), style.Align(style.Center), style.Justify(style.Center)).
				Children(func() {
					ui.Icon(playIcon).Style(style.Width(22), style.Height(22), style.TextColor(style.RGBA(255, 255, 255, 0.55)))
				})
			ui.Text(locales.VideoPlaybackFailed()).Style(style.FontSize(17), style.FontWeight(600), style.TextColor(style.Hex("#ffffff")))
			ui.Text(err.Error()).Style(style.FontSize(12.5), style.TextColor(style.RGBA(255, 255, 255, 0.55)), style.MaxWidth(420), style.TextAlign(style.Center))
			ui.Box().Style(style.Height(4))
			ui.PrimaryButton(locales.CommonRetry()).OnClick(a.retryVideo)
		})
}

// viewerVideoControls is the video's bar at the stage's bottom: play or
// pause, where it plays and how long it runs, a seek slider, and mute.
func (a *app) viewerVideoControls(p *ui.VideoPlayer, stageSize ui.Reader[ui.Size]) {
	barWidth := func() float32 {
		sz := stageSize.Get()
		w := min(max(sz.Width-2*72, 260), 560)
		return min(w, sz.Width)
	}
	ui.Row().Style(style.Position(style.Absolute), style.Bottom(16), style.Height(36), style.Padding(0, 8), style.Gap(10), style.Radius(18), style.Background(style.RGBA(0, 0, 0, 0.55)), style.Align(style.Center),
		style.Dynamic(func() style.Attr {
			return style.Of(style.Left((stageSize.Get().Width-barWidth())/2), style.Width(barWidth()))
		})).Children(func() {
		a.viewerVideoButton(func() *ui.SVG {
			if p.IsPlaying() {
				return pauseIcon
			}
			return playIcon
		}, func() string {
			if p.IsPlaying() {
				return locales.Pause()
			}
			return locales.Play()
		}, a.toggleVideoPlayback)
		ui.Show(func() bool { return barWidth() >= 300 }, func() {
			ui.Text(func() string {
				pos, dur := p.Position(), p.Duration()
				return durationLabel(int(pos/time.Millisecond)) + " / " +
					durationLabel(int(dur/time.Millisecond))
			}).Style(style.FontSize(11.5), style.TextColor(style.RGBA(255, 255, 255, 0.8)), style.FontFeatures("tnum"))
		})
		// The slider runs over the video's length as a fraction of it, so
		// that its range stays the same as the length becomes known; the
		// fraction follows the player's position until the user drags it.
		fraction := func() float64 {
			dur := p.Duration().Seconds()
			if dur <= 0 {
				return 0
			}
			return min(max(p.Position().Seconds()/dur, 0), 1)
		}
		seek := ui.NewSignal(fraction())
		dragging := false
		sl := ui.Slider(seek, 0, 1).Key("video-seek").
			Style(style.Grow(1), style.MinWidth(0)).Label(locales.PlaybackPosition())
		sl.OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				dragging = true
			case ui.PointerRelease, ui.PointerCancel:
				dragging = false
			}
		})
		sl.OnChange(func() {
			p.Seek(time.Duration(seek.Peek() * p.Duration().Seconds() * float64(time.Second)))
		})
		ui.Watch(func() float64 { return p.Position().Seconds() }, func(_, _ float64) {
			if !dragging {
				seek.Set(fraction())
			}
		})
		a.viewerVideoButton(func() *ui.SVG {
			a.rev.Get()
			if p.Muted() {
				return mutedIcon
			}
			return soundIcon
		}, func() string {
			a.rev.Get()
			if p.Muted() {
				return locales.Unmute()
			}
			return locales.Mute()
		}, a.toggleVideoMuted)
	})
}

// viewerVideoButton is one of the video's round buttons.
func (a *app) viewerVideoButton(icon func() *ui.SVG, label func() string, fn func()) {
	b := ui.ButtonBase().Style(style.Width(24), style.Height(24), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
		style.Hover(style.Background(style.RGBA(255, 255, 255, 0.14))),
		style.Pressed(style.Background(style.RGBA(255, 255, 255, 0.22)))).Label(label).Tooltip(label).
		KeepFocus()
	b.Children(func() {
		ui.Icon(icon).Style(style.Width(14), style.Height(14), style.TextColor(style.RGBA(255, 255, 255, 0.92)))
	})
	b.OnClick(fn)
}

// viewerLayout is where the photo draws on the stage, and how far it may
// pan from the center.
type viewerLayout struct {
	x, y, w, h float32
	maxX, maxY float32
}

// layout sizes the photo at its zoom, centers it, and keeps its pan within
// the room the zoomed photo has around the stage's center.
func (v *viewer) layout(stage ui.Rect, bm *ui.Bitmap) viewerLayout {
	iw, ih := bm.Size()
	return v.layoutSize(stage, iw, ih)
}

// layoutSize is layout of a picture of iw by ih pixels, as a video's frames
// are sized before a bitmap of them exists.
func (v *viewer) layoutSize(stage ui.Rect, iw, ih int) viewerLayout {
	innerW := max(stage.W-2*viewerPad, 0)
	innerH := max(stage.H-2*viewerPad, 0)
	if innerW <= 0 || innerH <= 0 || iw <= 0 || ih <= 0 {
		return viewerLayout{}
	}
	fw, fh := float32(iw), float32(ih)
	fit := min(innerW/fw, innerH/fh)
	z := v.zoomFactor()
	w, h := fw*fit*z, fh*fit*z
	maxX := max((w-innerW)/2, 0)
	maxY := max((h-innerH)/2, 0)
	v.panX = min(max(v.panX, -maxX), maxX)
	v.panY = min(max(v.panY, -maxY), maxY)
	return viewerLayout{
		x:    (stage.W-w)/2 + v.panX,
		y:    (stage.H-h)/2 + v.panY,
		w:    w,
		h:    h,
		maxX: maxX,
		maxY: maxY,
	}
}

// zoomViewer zooms the photo to z around the stage point (px, py), keeping
// the point of the photo under the pointer where it is.
func (a *app) zoomViewer(z, px, py float32, stage ui.Rect) {
	v := a.main.viewer
	if v == nil || v.bm == nil {
		return
	}
	z = min(max(z, 1), maxViewerZoom)
	z0 := v.zoomFactor()
	if z == z0 {
		return
	}
	innerW := max(stage.W-2*viewerPad, 0)
	innerH := max(stage.H-2*viewerPad, 0)
	if innerW <= 0 || innerH <= 0 {
		return
	}
	cx := px - viewerPad - innerW/2
	cy := py - viewerPad - innerH/2
	v.panX += (cx - v.panX) * (1 - z/z0)
	v.panY += (cy - v.panY) * (1 - z/z0)
	v.zoom = z
	v.layout(stage, v.bm)
	a.changed()
}

// resetViewerZoom shows the photo at fit again.
func (a *app) resetViewerZoom() {
	if v := a.main.viewer; v != nil {
		v.zoom, v.panX, v.panY = 1, 0, 0
		a.changed()
	}
}

// viewerZoomBar is the zoom's controls at the stage's bottom right: out,
// the percentage that goes back to fit, and in.
func (a *app) viewerZoomBar(v *viewer, stage func() ui.Rect, right func() float32) {
	ui.Row().Style(style.Position(style.Absolute), style.Bottom(16), style.Height(30), style.Padding(0, 4), style.Gap(2), style.Radius(15), style.Background(style.RGBA(0, 0, 0, 0.55)), style.Align(style.Center),
		style.Dynamic(func() style.Attr {
			return style.Right(right())
		})).Children(func() {
		a.viewerZoomButton(minusIcon, locales.ZoomOut(), func() bool {
			return v.zoomFactor() > 1
		}, func() {
			r := stage()
			a.zoomViewer(v.zoomFactor()/zoomStep, r.W/2, r.H/2, r)
		})
		pct := ui.ButtonBase().Style(style.Height(24), style.Padding(0, 8), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
			style.Hover(style.Background(style.RGBA(255, 255, 255, 0.14))),
			style.Pressed(style.Background(style.RGBA(255, 255, 255, 0.22)))).
			Label(locales.ZoomFit()).Tooltip(locales.ZoomFit()).KeepFocus()
		pct.Children(func() {
			ui.Text(func() string {
				a.rev.Get()
				return fmt.Sprintf("%d%%", int(math.Round(float64(v.zoomFactor())*100)))
			}).Style(style.FontSize(11), style.TextColor(func() style.Color {
				a.rev.Get()
				if v.zoomFactor() <= 1 {
					return style.RGBA(255, 255, 255, 0.55)
				}
				return style.RGBA(255, 255, 255, 0.92)
			}))
		})
		pct.OnClick(func() {
			a.resetViewerZoom()
		})
		a.viewerZoomButton(plusIcon, locales.ZoomIn(), func() bool {
			return v.zoomFactor() < maxViewerZoom
		}, func() {
			r := stage()
			a.zoomViewer(v.zoomFactor()*zoomStep, r.W/2, r.H/2, r)
		})
	})
}

// viewerZoomButton is one of the zoom bar's round buttons.
func (a *app) viewerZoomButton(icon *ui.SVG, label string, enabled func() bool, fn func()) {
	b := ui.ButtonBase().Style(style.Width(24), style.Height(24), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
		style.Hover(style.Background(style.RGBA(255, 255, 255, 0.14))),
		style.Pressed(style.Background(style.RGBA(255, 255, 255, 0.22)))).Label(label).Tooltip(label).
		KeepFocus()
	b.Disabled(func() bool {
		a.rev.Get()
		return !enabled()
	})
	b.Children(func() {
		ui.Icon(icon).Style(style.Width(13), style.Height(13), style.TextColor(func() style.Color {
			a.rev.Get()
			if !enabled() {
				return style.RGBA(255, 255, 255, 0.28)
			}
			return style.RGBA(255, 255, 255, 0.92)
		}))
	})
	b.OnClick(fn)
}

// viewerArrow is one of the round buttons that walk the page's photos; the
// end of the timeline dims it.
func (a *app) viewerArrow(delta int, icon *ui.SVG) {
	label := func() string {
		if delta < 0 {
			return locales.PreviousPhoto()
		}
		return locales.NextPhoto()
	}
	b := ui.ButtonBase().Style(style.Width(40), style.Height(40), style.Radius(20), style.Align(style.Center), style.Justify(style.Center), style.Background(style.RGBA(255, 255, 255, 0.10)),
		style.Hover(style.Background(style.RGBA(255, 255, 255, 0.17))),
		style.Pressed(style.Background(style.RGBA(255, 255, 255, 0.22)))).Label(label).Tooltip(label).
		KeepFocus()
	b.Disabled(func() bool {
		a.rev.Get()
		return !a.viewerNeighbor(delta) || (a.main.viewer != nil && a.main.viewer.deleteBusy)
	})
	b.Children(func() {
		ui.Icon(icon).Style(style.Width(18), style.Height(18), style.TextColor(func() style.Color {
			a.rev.Get()
			if a.viewerNeighbor(delta) {
				return style.RGBA(255, 255, 255, 0.92)
			}
			return style.RGBA(255, 255, 255, 0.28)
		}))
	})
	b.OnClick(func() {
		a.viewerMove(delta)
	})
}

// viewerError tells why the image did not come, and offers to try again.
func (a *app) viewerError(v *viewer) {
	if errors.Is(v.err, errNoThumbhash) {
		// The server has no thumbnail of the asset, as its null thumbhash
		// tells: a large broken picture says what failed.
		ui.Column().Key("viewer-no-thumbhash").Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(14), style.Padding(24)).Children(func() {
			ui.Icon(brokenImageIcon).Style(style.Width(72), style.Height(72), style.TextColor(style.RGBA(255, 255, 255, 0.5)))
			ui.Text(locales.ThumbhashFailed()).Style(style.FontSize(17), style.FontWeight(600), style.TextColor(style.Hex("#ffffff")))
		})
		return
	}
	title, action, fn := locales.ViewerPhotoUnavailable(), locales.CommonRetry(), a.reloadViewerPhoto
	if errors.Is(v.err, errSessionExpired) {
		title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
	}
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(8), style.Padding(24)).Children(func() {
		ui.Box().Style(style.Width(48), style.Height(48), style.Radius(12), style.Background(style.RGBA(255, 255, 255, 0.08)), style.Align(style.Center), style.Justify(style.Center)).
			Children(func() {
				ui.Icon(errorIcon).Style(style.Width(22), style.Height(22), style.TextColor(style.RGBA(255, 255, 255, 0.55)))
			})
		ui.Text(title).Style(style.FontSize(17), style.FontWeight(600), style.TextColor(style.Hex("#ffffff")))
		ui.Text(v.err.Error()).Style(style.FontSize(12.5), style.TextColor(style.RGBA(255, 255, 255, 0.55)), style.MaxWidth(420), style.TextAlign(style.Center))
		ui.Box().Style(style.Height(4))
		ui.PrimaryButton(action).OnClick(fn)
	})
}

// favoriteButton is the page's header button for the favorite mark: a red
// heart while the asset is a favorite, a quiet outline while it is not.
func (a *app) favoriteButton(v *viewer) {
	label := func() string {
		a.rev.Get()
		if v.favorite {
			return locales.CommonUnfavorite()
		}
		return locales.CommonFavorite()
	}
	b := ui.ButtonBase().Style(style.Width(28), style.Height(26), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Pressed(style.Background(style.Palette.SurfacePressed)),
		style.Dynamic(func() style.Attr {
			a.rev.Get()
			if v.favorite {
				return style.Background(style.Palette.SurfaceHover)
			}
			return style.Attr{}
		})).Label(label).Tooltip(label).
		KeepFocus()
	b.Children(func() {
		ui.Icon(func() *ui.SVG {
			a.rev.Get()
			if v.favorite {
				return favoritesOnIcon
			}
			return favoritesIcon
		}).Style(style.Width(15), style.Height(15), style.TextColor(func() style.Color {
			a.rev.Get()
			if v.favorite {
				return style.Palette.Danger
			}
			return style.Palette.TextMuted
		}), style.Opacity(func() float32 {
			a.rev.Get()
			if v.favoriteBusy {
				return 0.5
			}
			return 1
		}))
	})
	b.OnClick(func() {
		if !v.favoriteBusy {
			a.toggleFavorite(v)
		}
	})
}

// detailsButton is the page's header button for the details panel, lit
// while the panel is out.
func (a *app) detailsButton(v *viewer) {
	label := func() string {
		a.rev.Get()
		if v.showDetails {
			return locales.DetailsHide()
		}
		return locales.DetailsTitle()
	}
	b := ui.ButtonBase().Style(style.Width(28), style.Height(26), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Pressed(style.Background(style.Palette.SurfacePressed)),
		style.Dynamic(func() style.Attr {
			a.rev.Get()
			if v.showDetails {
				return style.Background(style.Palette.SurfaceHover)
			}
			return style.Attr{}
		})).Label(label).Tooltip(label).
		KeepFocus()
	b.Children(func() {
		ui.Icon(infoIcon).Style(style.Width(15), style.Height(15), style.TextColor(func() style.Color {
			a.rev.Get()
			if v.showDetails {
				return style.Palette.Text
			}
			return style.Palette.TextMuted
		}))
	})
	b.OnClick(func() {
		a.toggleDetails()
	})
}

// deleteButton is the page's header button for deleting the asset shown: a
// timeline's moves to the trash, and the trash's deletes for good after an
// alert asks.
func (a *app) deleteButton(v *viewer) {
	label := func() string {
		if v.feed == &a.main.trash {
			return locales.DeletePermanently()
		}
		return locales.SelectionTrash()
	}
	b := ui.ButtonBase().Style(style.Width(28), style.Height(26), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Pressed(style.Background(style.Palette.SurfacePressed)),
		style.Opacity(func() float32 {
			a.rev.Get()
			if v.deleteBusy {
				return 0.5
			}
			return 1
		})).Label(label).Tooltip(label).
		KeepFocus()
	b.Children(func() {
		ui.Icon(deleteIcon).Style(style.Width(15), style.Height(15), style.TextColor(style.Palette.TextMuted))
	})
	b.OnClick(func() {
		if !v.deleteBusy {
			a.deleteViewerPhoto()
		}
	})
	ui.AlertDialog(v.trashDelete, locales.TrashDeletePhotoTitle(), locales.TrashDeletePhotoDetail(),
		ui.AlertButton{Label: locales.CommonCancel()},
		ui.AlertButton{Label: locales.DeletePermanently(), Destructive: true, OnClick: a.deleteViewerPhotoPermanently})
}

// detailFaces are how the details panel is made in the window's theme: the
// liquid glass of its pane, and the ink of what it says, white over the
// dark pane of a dark window and near black over the light pane of a light
// one. The faint faces of its controls and rows are white on the dark pane
// and black on the light.
type detailFaces struct {
	pane     glass.Glass
	ink      style.Color
	hover    style.Color
	press    style.Color
	row      style.Color
	rowHover style.Color
	cover    style.Color
}

// detailFacesOf returns the details panel's faces for a theme.
func detailFacesOf(dark bool) detailFaces {
	if dark {
		return detailFaces{
			pane:     glass.Glass{Tint: style.RGBA(13, 14, 18, 0.5)},
			ink:      style.Hex("#ffffff"),
			hover:    style.RGBA(255, 255, 255, 0.12),
			press:    style.RGBA(255, 255, 255, 0.2),
			row:      style.RGBA(255, 255, 255, 0.04),
			rowHover: style.RGBA(255, 255, 255, 0.1),
			cover:    style.RGBA(255, 255, 255, 0.1),
		}
	}
	return detailFaces{
		pane:     glass.Glass{Tint: style.RGBA(250, 250, 252, 0.5)},
		ink:      style.Hex("#18181b"),
		hover:    style.RGBA(0, 0, 0, 0.06),
		press:    style.RGBA(0, 0, 0, 0.1),
		row:      style.RGBA(0, 0, 0, 0.05),
		rowHover: style.RGBA(0, 0, 0, 0.08),
		cover:    style.RGBA(0, 0, 0, 0.08),
	}
}

// detailsKey is what the details panel shows: the asset's details, or the
// error that kept them from coming.
type detailsKey struct {
	d   *assetDetails
	err string
}

// viewerDetails is the panel at the stage's right: what the asset says of
// itself, from its name and time to its camera and place. It is a pane of
// liquid glass over the photo, dark in a dark window and light in a light
// one, its corners round and its edges clear of the stage's; it slides in
// from the right edge as it shows and back out as it goes.
func (a *app) viewerDetails(v *viewer, dark bool) {
	f := detailFacesOf(dark)
	ui.Box().Key("viewer-details").Style(style.Position(style.Absolute), style.Right(detailsMargin), style.Top(detailsMargin), style.Bottom(detailsMargin), style.Width(detailsW), style.Radius(16), style.Padding(16, 16, 12, 16),
		style.Enter(style.TranslatePercent(100, 0), style.Translate(detailsMargin, 0), style.Opacity(0)),
		style.Exit(style.TranslatePercent(100, 0), style.Translate(detailsMargin, 0), style.Opacity(0)),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: detailsSlide, Ease: ui.EaseOut}, Pose: true, Opacity: true, ExitDuration: detailsSlide})).
		Material(f.pane).Children(func() {
		ui.Row().Style(style.Height(26), style.NoShrink(true), style.Align(style.Center)).Children(func() {
			ui.Text(locales.DetailsTitle()).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(f.ink))
			ui.Spacer()
			b := ui.ButtonBase().Style(style.Width(24), style.Height(24), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
				style.Hover(style.Background(f.hover)),
				style.Pressed(style.Background(f.press))).
				Label(locales.DetailsClose()).Tooltip(locales.DetailsClose()).KeepFocus()
			b.Children(func() {
				ui.Icon(closeIcon).Style(style.Width(13), style.Height(13), style.TextColor(f.ink.Alpha(0.65)))
			})
			b.OnClick(func() {
				a.toggleDetails()
			})
		})
		ui.DynamicOn(func() detailsKey {
			a.rev.Get()
			k := detailsKey{d: v.details}
			if v.detailsErr != nil {
				k.err = v.detailsErr.Error()
			}
			return k
		}, func(k detailsKey) {
			switch {
			case k.err != "":
				a.viewerDetailsError(f, v)
			case k.d == nil:
				ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(10)).Children(func() {
					ui.Spinner().Label(locales.DetailsLoading()).Style(style.TextColor(f.ink.Alpha(0.6)))
					ui.Text(locales.DetailsLoadingEllipsis()).Style(style.FontSize(11.5), style.TextColor(f.ink.Alpha(0.6)))
				})
			default:
				ui.ScrollView().Style(style.Grow(1)).Children(func() {
					ui.Column().Style(style.Gap(12), style.Padding(0, 4, 8, 0)).Children(func() {
						for _, row := range v.detailRows() {
							ui.Column().Style(style.Gap(2)).Children(func() {
								ui.Text(row.label).Style(style.FontSize(10.5), style.TextColor(f.ink.Alpha(0.55)))
								if row.copyable {
									ui.Row().Style(style.Gap(4), style.Align(style.Start)).Children(func() {
										ui.Text(row.value).Style(style.Grow(1), style.MinWidth(0), style.FontSize(12.5), style.TextColor(f.ink)).Selectable()
										a.detailCopyButton(f, row.value)
									})
									return
								}
								ui.Text(row.value).Style(style.FontSize(12.5), style.TextColor(f.ink))
							})
						}
						if len(k.d.Albums) > 0 {
							ui.Column().Style(style.Gap(4)).Children(func() {
								ui.Text(locales.CommonAlbums()).Style(style.FontSize(10.5), style.TextColor(f.ink.Alpha(0.55)))
								for _, al := range k.d.Albums {
									a.detailAlbumRow(f, al)
								}
							})
						}
					})
				})
			}
		})
	})
}

// similarButton offers the photos Immich finds like the asset shown, from
// the image page's title bar.
func (a *app) similarButton(v *viewer) {
	b := ui.ButtonBase().Style(style.Width(28), style.Height(26), style.Radius(6), style.Align(style.Center), style.Justify(style.Center),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Pressed(style.Background(style.Palette.SurfacePressed))).
		Label(locales.AppViewSimilar()).Tooltip(locales.AppViewSimilar()).
		KeepFocus()
	b.Children(func() {
		ui.Icon(similarIcon).Style(style.Width(15), style.Height(15), style.TextColor(style.Palette.TextMuted))
	})
	b.OnClick(func() {
		a.openSimilar()
	})
}

// openSimilar opens the page of photos Immich finds like the asset shown,
// leaving the image page for it. Closing the page returns to the image page,
// which waits behind it with what it showed. Asked from a photo of the
// similar page, the new page takes that one's place, and returns to the
// image page the last page came from.
func (a *app) openSimilar() {
	v := a.main.viewer
	if v == nil || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	back := v
	if a.main.similar != nil {
		// A photo of the similar page opens the page of its own in place of
		// this one, which returns to the image page the last one came from.
		if v.feed == &a.main.similar.feed {
			back = a.main.similarBack
		}
		// The thumbnails on their way publish nothing now.
		a.main.similar.feed.attempt++
	}
	a.stopVideo()
	a.stopGIF()
	a.main.viewer = nil
	a.main.similarBack = back
	a.main.similar = &similarResults{sourceID: v.id}
	a.loadSimilarPage(1)
	a.changed()
}

// closeSimilar leaves the similar photos for the image page that opened
// them.
func (a *app) closeSimilar() {
	s := a.main.similar
	if s == nil {
		return
	}
	// The thumbnails on their way publish nothing now.
	s.feed.attempt++
	a.main.similar = nil
	v := a.main.similarBack
	a.main.similarBack = nil
	if v == nil {
		a.changed()
		return
	}
	a.main.viewer = v
	// The page takes the keyboard again, as it did when it opened.
	v.focusStage = true
	// A preview on its way when the page left was dropped, and loads again
	// here; the page otherwise shows what it did.
	if v.bm == nil {
		a.showViewerPhoto(v.feed, v.dayKey, v.id)
	} else if p := v.photo(); p != nil && p.Video {
		a.playVideo(v.id)
	}
	// The details asked for when the page left were dropped as well.
	if v.showDetails && v.details == nil && v.detailsErr == nil {
		a.loadDetails(v)
	}
	a.changed()
}

// leaveSimilar drops the similar photos and the image page they would return
// to, as another page takes the card.
func (a *app) leaveSimilar() {
	if s := a.main.similar; s != nil {
		// The thumbnails on their way publish nothing now.
		s.feed.attempt++
		a.main.similar = nil
	}
	a.main.similarBack = nil
}

// deleteViewerPhoto deletes the asset the image page shows: a timeline's is
// moved to the trash at once, and the trash's is deleted for good after an
// alert asks.
func (a *app) deleteViewerPhoto() {
	v := a.main.viewer
	if v == nil || v.deleteBusy {
		return
	}
	if v.feed == &a.main.trash {
		v.trashDelete.Set(true)
		return
	}
	a.trashViewerPhoto()
}

// deleteViewerPhotoPermanently deletes the asset the trash page shows from
// the server for good, taking it out of the timelines loaded and walking to
// the photo beside it: the next one, or the one before when none is after it
// or the page walked back twice in a row.
func (a *app) deleteViewerPhotoPermanently() {
	v := a.main.viewer
	if v == nil || v.feed != &a.main.trash || v.deleteBusy || v.photo() == nil ||
		a.login.user == nil || a.login.user.Token == "" {
		return
	}
	id := v.id
	// The page walks off the asset before it goes, so that the photo
	// beside it shows at once.
	dir := 1
	if v.backStreak >= 2 {
		dir = -1
	}
	if !a.viewerNeighbor(dir) {
		dir = -dir
		if !a.viewerNeighbor(dir) {
			dir = 0
		}
	}
	v.deleteBusy = true
	if dir != 0 {
		v.navDir = dir
		a.viewerMoveBy(dir)
		if v.id == id && v.pendingKey == "" {
			// The page stayed after all: it leaves when the asset does.
			dir = 0
		}
	}
	a.changed()
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		err := deleteAssetsPermanently(base, token, []string{id})
		a.update(func() {
			if a.main.viewer == v {
				v.deleteBusy = false
			}
			if err != nil {
				a.notice = locales.DeletePermanentlyFailed(err.Error())
				a.changed()
				return
			}
			set := map[string]struct{}{id: {}}
			dropPhotos(&a.main.trash, set)
			a.dropPhotosEverywhere(set)
			delete(a.main.trashAt, id)
			delete(a.main.trashAsked, id)
			a.main.albums.stale = true
			a.notice = locales.DeletedPermanentlyCount(1)
			if dir == 0 && a.main.viewer == v && v.id == id {
				// The page had nowhere to go: it leaves now the asset has.
				a.closeViewer()
				return
			}
			a.changed()
		})
	}()
}

// trashViewerPhoto moves the asset the image page shows to the server's
// trash, taking it out of the timelines loaded and walking to the photo
// beside it: the next one, or the one before when none is after it or the
// page walked back twice in a row. A photo the trash page shows is already
// there, and stays.
func (a *app) trashViewerPhoto() {
	v := a.main.viewer
	if v == nil || v.feed == &a.main.trash || v.deleteBusy || v.photo() == nil || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	id := v.id
	// The page walks off the asset before it goes, so that the photo
	// beside it shows at once.
	dir := 1
	if v.backStreak >= 2 {
		dir = -1
	}
	if !a.viewerNeighbor(dir) {
		dir = -dir
		if !a.viewerNeighbor(dir) {
			dir = 0
		}
	}
	v.deleteBusy = true
	if dir != 0 {
		v.navDir = dir
		a.viewerMoveBy(dir)
		if v.id == id && v.pendingKey == "" {
			// The page stayed after all: it leaves when the asset does.
			dir = 0
		}
	}
	a.changed()
	base, token := a.login.serverURL, a.login.user.Token
	go func() {
		err := moveAssetsToTrash(base, token, []string{id})
		a.update(func() {
			if a.main.viewer == v {
				v.deleteBusy = false
			}
			if err != nil {
				a.notice = locales.MoveToTrashFailed(err.Error())
				a.changed()
				return
			}
			a.dropPhotosEverywhere(map[string]struct{}{id: {}})
			a.notice = locales.MovedPhotoToTrash()
			if dir == 0 && a.main.viewer == v && v.id == id {
				// The page had nowhere to go: it leaves now the asset has.
				a.closeViewer()
				return
			}
			a.changed()
		})
	}()
}

// detailCopyButton copies a value of the details panel, as the file's name,
// to the clipboard.
func (a *app) detailCopyButton(f detailFaces, value string) {
	c := ui.Current()
	b := ui.ButtonBase().Style(style.Width(18), style.Height(18), style.NoShrink(true), style.Radius(4), style.Align(style.Center), style.Justify(style.Center),
		style.Hover(style.Background(f.hover)),
		style.Pressed(style.Background(f.press))).
		Label(locales.DetailsCopyFilename()).Tooltip(locales.DetailsCopyFilename())
	b.Children(func() {
		ui.Icon(copyIcon).Style(style.Width(12), style.Height(12), style.TextColor(f.ink.Alpha(0.55)))
	})
	b.OnClick(func() {
		c.WriteClipboard(value)
		c.Toast(locales.DetailsFilenameCopied())
	})
}

// detailAlbumRow shows an album that holds the asset: its cover, its name
// and how many assets it holds. A click opens the album's days.
func (a *app) detailAlbumRow(f detailFaces, al assetAlbum) {
	row := ui.Row().Style(style.Height(40), style.Padding(4), style.Gap(8), style.Radius(8), style.Align(style.Center), style.Background(f.row), style.Cursor(style.CursorPointer),
		style.Hover(style.Background(f.rowHover))).
		Label(locales.AlbumOpenPhoto(al.Name))
	row.Children(func() {
		cover := ui.Box().Style(style.Width(30), style.Height(30), style.NoShrink(true), style.Radius(6), style.Overflow(style.Clip), style.Background(f.cover), style.Align(style.Center), style.Justify(style.Center))
		if al.Bm != nil {
			cover.Children(func() { ui.Image(al.Bm).Fit(ui.Cover).Style(style.Width(style.Fill), style.Height(style.Fill)) })
		} else {
			cover.Children(func() {
				ui.Icon(albumsIcon).Style(style.Width(14), style.Height(14), style.TextColor(f.ink.Alpha(0.45)))
			})
		}
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
			ui.Text(al.Name).Style(style.FontSize(12), style.SingleLine(true), style.Ellipsis("…"), style.TextColor(f.ink))
			if al.Count > 0 {
				ui.Text(locales.CountItems(al.Count)).Style(style.FontSize(10.5), style.TextColor(f.ink.Alpha(0.55)))
			}
		})
		ui.Icon(forwardIcon).Style(style.Width(12), style.Height(12), style.TextColor(f.ink.Alpha(0.3)))
	})
	row.OnClick(func() {
		a.openDetailAlbum(al)
	})
}

// openDetailAlbum shows the days of an album the image page lists, leaving
// the photo page for it. Closing the album returns to the page, which waits
// behind the album with what it showed.
func (a *app) openDetailAlbum(al assetAlbum) {
	v := a.main.viewer
	if v == nil {
		return
	}
	// The album opens on the photo's own place in it, which the page marks
	// once the day holding it has loaded.
	reveal := &albumReveal{album: al.ID, asset: v.id, day: viewerDay(v)}
	b := &albumBackdrop{
		viewer:      v,
		section:     a.main.section,
		album:       a.main.albumOpen,
		albumFeed:   a.main.albumFeed,
		similar:     a.main.similar,
		similarBack: a.main.similarBack,
	}
	if a.main.results.open {
		b.results = a.main.results
		b.search = a.main.search
		// The field may change the list of albums under the copy.
		b.search.albumIDs = append([]string(nil), a.main.search.albumIDs...)
	}
	a.leaveSimilar()
	a.closeViewer()
	if a.main.results.open {
		a.closeSearch()
	}
	a.main.albumBack = b
	a.main.section = sectionAlbums
	if f := &a.main.albums; (!f.loaded || f.stale) && !f.loading {
		a.loadAlbums(f)
	}
	a.openAlbum(&album{ID: al.ID, Name: al.Name, Count: al.Count, Cover: al.Cover, Bm: al.Bm}, reveal)
}

// viewerDay is the capture-local day of the asset the image page shows: the
// day its timeline named, or, for a page opened from search or similar
// photos, the day the details read.
func viewerDay(v *viewer) string {
	if _, err := time.Parse("2006-01-02", v.dayKey); err == nil {
		return v.dayKey
	}
	if v.details != nil && !v.details.Taken.IsZero() {
		return v.details.Taken.Format("2006-01-02")
	}
	return ""
}

// viewerDetailsError tells why the details did not come, and offers to try
// again.
func (a *app) viewerDetailsError(f detailFaces, v *viewer) {
	title, action, fn := locales.DetailsFailed(), locales.CommonRetry(), func() { a.loadDetails(v) }
	if errors.Is(v.detailsErr, errSessionExpired) {
		title, action, fn = locales.SessionExpired(), locales.AppSignInAgain(), a.signOut
	}
	ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(8), style.Padding(8)).Children(func() {
		ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(f.ink))
		ui.Text(v.detailsErr.Error()).Style(style.FontSize(11.5), style.TextColor(f.ink.Alpha(0.55)), style.MaxWidth(detailsW-48), style.TextAlign(style.Center))
		ui.PrimaryButton(action).OnClick(fn)
	})
}

// detailRow is one line the details panel tells: what it is, and its value.
type detailRow struct {
	label string
	value string
	// copyable tells that the panel offers the value for copying, as it
	// does a file's name.
	copyable bool
}

// detailRows is what the details panel tells of the asset shown, left out
// where the server had nothing.
func (v *viewer) detailRows() []detailRow {
	d := v.details
	if d == nil {
		return nil
	}
	rows := make([]detailRow, 0, 12)
	add := func(label, value string) {
		if value != "" {
			rows = append(rows, detailRow{label: label, value: value})
		}
	}
	if d.Name != "" {
		rows = append(rows, detailRow{label: locales.DetailFilename(), value: d.Name, copyable: true})
	}
	if !d.Taken.IsZero() {
		taken := formatDate(d.Taken, "yMMMdjm")
		if d.TimeZone != "" {
			taken += " · " + d.TimeZone
		}
		add(locales.DetailTaken(), taken)
	}
	if d.Width > 0 && d.Height > 0 {
		size := fmt.Sprintf("%d × %d", d.Width, d.Height)
		if mp := float64(d.Width) * float64(d.Height) / 1e6; mp >= 0.1 {
			size += fmt.Sprintf(" · %.1f MP", mp)
		}
		add(locales.DetailDimensions(), size)
	}
	if d.Size > 0 {
		add(locales.DetailSize(), byteSize(d.Size))
	}
	add(locales.DetailCamera(), cameraName(d.Make, d.Model))
	add(locales.DetailLens(), d.Lens)
	add(locales.DetailExposure(), exposureLine(d))
	add(locales.DetailLocation(), locationLine(d))
	add(locales.DetailDescription(), d.Description)
	if d.Duration > 0 {
		add(locales.DetailDuration(), durationLabel(d.Duration))
	}
	return rows
}

// cameraName is a camera's make and model, the make once.
func cameraName(make, model string) string {
	make, model = strings.TrimSpace(make), strings.TrimSpace(model)
	switch {
	case make == "":
		return model
	case model == "":
		return make
	case strings.HasPrefix(strings.ToLower(model), strings.ToLower(make)):
		return model
	}
	return make + " " + model
}

// exposureLine is a photo's camera settings, as photographers read them.
func exposureLine(d *assetDetails) string {
	var parts []string
	if d.FNumber > 0 {
		parts = append(parts, "f/"+strconv.FormatFloat(d.FNumber, 'f', -1, 64))
	}
	if e := strings.TrimSpace(d.Exposure); e != "" {
		if _, err := strconv.ParseFloat(e, 64); err == nil {
			e = locales.ExposureSeconds(e)
		}
		parts = append(parts, e)
	}
	if d.ISO > 0 {
		parts = append(parts, fmt.Sprintf("ISO %d", d.ISO))
	}
	if d.Focal > 0 {
		parts = append(parts, strconv.FormatFloat(d.Focal, 'f', -1, 64)+" mm")
	}
	return strings.Join(parts, " · ")
}

// locationLine is where a photo was taken: its city, state and country, or
// its coordinates when it names no place.
func locationLine(d *assetDetails) string {
	var parts []string
	for _, s := range []string{d.City, d.State, d.Country} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, " · ")
	}
	if d.Latitude != nil && d.Longitude != nil {
		return fmt.Sprintf("%.5f, %.5f", *d.Latitude, *d.Longitude)
	}
	return ""
}

// byteSize is a file's size, as the details panel tells it.
func byteSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// viewerVideoMark notes that the still is a video's, and how long it runs.
func (a *app) viewerVideoMark(ms int) {
	text := locales.CommonVideo()
	if ms > 0 {
		text += " · " + durationLabel(ms)
	}
	ui.Row().Style(style.Position(style.Absolute), style.Left(20), style.Bottom(20), style.Height(26), style.Padding(0, 10), style.Gap(5), style.Radius(13), style.Background(style.RGBA(0, 0, 0, 0.55)), style.Align(style.Center)).Children(func() {
		ui.Icon(playIcon).Style(style.Width(10), style.Height(10), style.TextColor(style.Hex("#ffffff")))
		ui.Text(text).Style(style.FontSize(11.5), style.TextColor(style.Hex("#ffffff")))
	})
}

// playLivePhoto plays the video of a live photo, as holding its still does:
// the page's player, without the video's controls.
func (a *app) playLivePhoto(id string) {
	a.stopVideo()
	a.playVideo(id)
	if v := a.main.viewer; v != nil {
		v.liveOn = true
	}
	a.changed()
}

// viewerLiveVideo shows a live photo's motion in its still's room, the still
// standing in until the motion's first picture comes.
func (a *app) viewerLiveVideo(v *viewer, lay func() viewerLayout) {
	p := a.video.player
	ui.Video(p).
		Fit(ui.Contain).Style(style.Position(style.Absolute), style.Dynamic(func() style.Attr {
		a.rev.Get()
		l := lay()
		return style.Of(style.Left(l.x), style.Top(l.y), style.Width(l.w), style.Height(l.h))
	}))
	ui.Show(func() bool { return !p.Ready() }, func() {
		ui.Image(v.bm).
			Fit(ui.Contain).Style(style.Position(style.Absolute), style.Dynamic(func() style.Attr {
			a.rev.Get()
			l := lay()
			return style.Of(style.Left(l.x), style.Top(l.y), style.Width(l.w), style.Height(l.h))
		}))
	})
}

// viewerLiveMark notes that the still is a live photo's.
func (a *app) viewerLiveMark() {
	ui.Row().Style(style.Position(style.Absolute), style.Left(20), style.Bottom(20), style.Height(26), style.Padding(0, 10), style.Gap(5), style.Radius(13), style.Background(style.RGBA(0, 0, 0, 0.55)), style.Align(style.Center)).Children(func() {
		ui.Icon(livePhotoIcon).Style(style.Width(13), style.Height(13), style.TextColor(style.Hex("#ffffff")))
		ui.Text(locales.CommonLivePhoto()).Style(style.FontSize(11.5), style.TextColor(style.Hex("#ffffff")))
	})
}

// viewerCaption is the day of the photo shown, as the page's header says it;
// a photo of the search results names the search instead.
func (a *app) viewerCaption() (title, week string) {
	if v := a.main.viewer; v != nil {
		if a.main.similar != nil && v.feed == &a.main.similar.feed {
			return locales.SimilarTitle(), ""
		}
		if v.feed == &a.main.results.feed {
			return locales.CommonSearch(), ""
		}
		return bucketTitle(v.dayKey, time.Now())
	}
	return "", ""
}

// viewerCounter is how far along the timeline the photo shown is.
func (a *app) viewerCounter() string {
	if n, total := a.viewerPosition(); n > 0 {
		return fmt.Sprintf("%d / %d", n, total)
	}
	return ""
}
