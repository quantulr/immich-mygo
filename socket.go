package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"immich-mygo/locales"
)

// Immich's web client follows the account over a websocket at
// /api/socket.io, built on the Engine.IO protocol (EIO=4) and Socket.IO,
// and the server tells of the assets and albums that change. The app
// listens as the web client does, signed in with its token, and loads
// again what the window shows when a change comes from elsewhere.
const (
	// socketSettle is how long changes wait before the page loads again:
	// an upload of many photos comes as many events, and waiting afresh on
	// each one keeps a long upload to a load when it pauses.
	socketSettle = time.Second
	// socketSettleMax bounds that wait, so that a stream that never pauses
	// still loads the page now and then.
	socketSettleMax = 5 * time.Second
	// socketEchoTTL is how long a change the window asked the server for
	// is taken for its own when the server tells of it.
	socketEchoTTL = 10 * time.Second
	// socketRetryStart and socketRetryMax bound the wait before a
	// connection is tried again, which grows while the server stays away.
	socketRetryStart = 2 * time.Second
	socketRetryMax   = 30 * time.Second
	// socketHandshake is how long opening a connection may take, and how
	// far past the server's pings a silent connection is believed.
	socketHandshake = 15 * time.Second
)

// socketState is the websocket that follows the server, one per signed-in
// account. cancel ends the following, and conn is the connection it holds,
// closed to end it at once rather than after the next read.
type socketState struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	conn   *websocket.Conn
	// favorites and albums note the changes the window asked the server
	// for, so that its telling of them loads nothing again.
	favorites map[string]favoriteEcho
	albums    map[string]time.Time
}

// favoriteEcho is a favorite change the window asked the server for, and
// when it did.
type favoriteEcho struct {
	favorite bool
	at       time.Time
}

// serverChanges is what the server told of since the window last loaded:
// the assets, the album list, and which album's page changed or went.
type serverChanges struct {
	// assets tells that the account's assets changed, and with them the
	// days that hold them and the counts of the albums they are in.
	assets bool
	// albums tells that the album list changed: names, covers, counts,
	// and the albums themselves.
	albums bool
	// album is the ID of an album that changed, whose page loads again
	// when it is open.
	album string
	// gone is the ID of an album the server deleted, whose page closes
	// when it is open.
	gone string
	// trash tells that assets entered or left the trash, or left it for
	// good, so that the times the trash page keeps for them stand for a
	// stay that ended and are read again.
	trash bool
	// favorites are the assets whose favorite mark changed, which the
	// days loaded take at once, the image page included.
	favorites map[string]bool
}

// merge takes in what another telling found, so that a burst of events
// loads the page once.
func (c *serverChanges) merge(o serverChanges) {
	c.assets = c.assets || o.assets
	c.albums = c.albums || o.albums
	if o.album != "" {
		c.album = o.album
	}
	if o.gone != "" {
		c.gone = o.gone
	}
	c.trash = c.trash || o.trash
	for id, favorite := range o.favorites {
		if c.favorites == nil {
			c.favorites = make(map[string]bool, len(o.favorites))
		}
		c.favorites[id] = favorite
	}
}

// empty tells that nothing changed that a page would show.
func (c serverChanges) empty() bool {
	return !c.assets && !c.albums && c.album == "" && c.gone == "" && !c.trash && len(c.favorites) == 0
}

// followServer follows the server's changes until signOut does not.
func (a *app) followServer() {
	if a.login.user == nil || a.login.user.Token == "" {
		return
	}
	a.stopFollowingServer()
	ctx, cancel := context.WithCancel(context.Background())
	a.socket.mu.Lock()
	a.socket.cancel = cancel
	a.socket.favorites = nil
	a.socket.albums = nil
	a.socket.mu.Unlock()
	base, token := a.login.serverURL, a.login.user.Token
	go a.socketLoop(ctx, base, token)
}

// stopFollowingServer closes the websocket, if one is open, and ends the
// following of the account that opened it.
func (a *app) stopFollowingServer() {
	s := &a.socket
	s.mu.Lock()
	cancel, conn := s.cancel, s.conn
	s.cancel, s.conn = nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
}

// expectFavoriteEcho notes that the window is about to mark the assets, so
// that the server's telling of its own change loads nothing again.
func (a *app) expectFavoriteEcho(ids []string, favorite bool) {
	if len(ids) == 0 {
		return
	}
	now := time.Now()
	s := &a.socket
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.favorites == nil {
		s.favorites = make(map[string]favoriteEcho, len(ids))
	}
	for id, e := range s.favorites {
		if now.Sub(e.at) > socketEchoTTL {
			delete(s.favorites, id)
		}
	}
	for _, id := range ids {
		s.favorites[id] = favoriteEcho{favorite: favorite, at: now}
	}
}

// favoriteEcho tells whether the server's telling of the asset is the
// window's own change, taking the note away: the next telling is news again.
func (a *app) favoriteEcho(id string, favorite bool) bool {
	s := &a.socket
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.favorites[id]
	if !ok {
		return false
	}
	delete(s.favorites, id)
	return e.favorite == favorite && time.Since(e.at) <= socketEchoTTL
}

// forgetFavoriteEcho takes back the notes of changes the window asked for
// but the server did not make.
func (a *app) forgetFavoriteEcho(ids []string) {
	s := &a.socket
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		delete(s.favorites, id)
	}
}

// expectAlbumEcho notes that the window is about to change the album, so
// that the server's telling of its own change loads nothing again.
func (a *app) expectAlbumEcho(id string) {
	if id == "" {
		return
	}
	s := &a.socket
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.albums == nil {
		s.albums = make(map[string]time.Time)
	}
	now := time.Now()
	for old, at := range s.albums {
		if now.Sub(at) > socketEchoTTL {
			delete(s.albums, old)
		}
	}
	s.albums[id] = now
}

// albumEcho tells whether the server's telling of the album is the window's
// own change, taking the note away.
func (a *app) albumEcho(id string) bool {
	if id == "" {
		return false
	}
	s := &a.socket
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.albums[id]
	if !ok {
		return false
	}
	delete(s.albums, id)
	return time.Since(at) <= socketEchoTTL
}

// forgetAlbumEcho takes back the note of a change the window asked for but
// the server did not make.
func (a *app) forgetAlbumEcho(id string) {
	if id == "" {
		return
	}
	s := &a.socket
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.albums, id)
}

// socketLoop connects and reconnects while the account stays signed in,
// waiting longer between tries while the server does not answer.
func (a *app) socketLoop(ctx context.Context, base, token string) {
	wait := socketRetryStart
	connectedBefore := false
	for {
		connected, err := a.socketSession(ctx, base, token, connectedBefore)
		if ctx.Err() != nil {
			return
		}
		if connected {
			connectedBefore = true
			wait = socketRetryStart
		}
		if err != nil {
			// What the page shows stays until the connection comes back.
			log.Printf("following the server: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if !connected {
			wait = min(wait*2, socketRetryMax)
		}
	}
}

// socketSession follows the server over one websocket, from the opening
// handshake to the drop. It tells whether the connection was made, and
// leaves the changes it saw to load the page.
func (a *app) socketSession(ctx context.Context, base, token string, connectedBefore bool) (bool, error) {
	location, origin, err := socketAddress(base)
	if err != nil {
		return false, err
	}
	config, err := websocket.NewConfig(location, origin)
	if err != nil {
		return false, err
	}
	config.Header.Set("Authorization", "Bearer "+token)
	config.Dialer = &net.Dialer{Timeout: socketHandshake}
	ws, err := websocket.DialConfig(config)
	if err != nil {
		return false, err
	}
	// A stop between the dial and the bookkeeping below closes the
	// connection here, rather than leaving it to read until the server
	// pings again.
	a.socket.mu.Lock()
	if ctx.Err() != nil {
		a.socket.mu.Unlock()
		_ = ws.Close()
		return false, ctx.Err()
	}
	a.socket.conn = ws
	a.socket.mu.Unlock()
	defer func() {
		a.socket.mu.Lock()
		if a.socket.conn == ws {
			a.socket.conn = nil
		}
		a.socket.mu.Unlock()
		_ = ws.Close()
	}()

	changes := &socketChanges{}
	defer changes.flush(ctx, a)

	// Engine.IO opens with its settings; the server then pings as often as
	// they say, and a connection that stays quiet past a ping's time is
	// gone.
	_ = ws.SetReadDeadline(time.Now().Add(socketHandshake))
	msg, err := socketReceive(ws)
	if err != nil {
		return false, err
	}
	if !strings.HasPrefix(msg, "0") {
		return false, errors.New(locales.ErrUnexpectedData(fmt.Sprintf("%q", msg)))
	}
	var open struct {
		PingInterval int `json:"pingInterval"`
		PingTimeout  int `json:"pingTimeout"`
	}
	if err := json.Unmarshal([]byte(msg[1:]), &open); err != nil {
		return false, errors.New(locales.ErrServerTime(err.Error()))
	}
	if open.PingInterval <= 0 {
		open.PingInterval = 25000
	}
	if open.PingTimeout <= 0 {
		open.PingTimeout = 20000
	}
	idle := time.Duration(open.PingInterval+open.PingTimeout) * time.Millisecond
	socketAlive := func() {
		_ = ws.SetReadDeadline(time.Now().Add(idle + socketHandshake))
	}
	socketAlive()

	// Socket.IO connects to its default namespace, the token again in the
	// packet for servers that read it there rather than from the header.
	auth, _ := json.Marshal(map[string]string{"token": token})
	if err := socketSend(ws, "40"+string(auth)); err != nil {
		return false, err
	}

	connected := false
	for {
		socketAlive()
		msg, err := socketReceive(ws)
		if err != nil {
			return connected, err
		}
		switch {
		case msg == "2":
			// The server's ping: every Engine.IO connection answers.
			if err := socketSend(ws, "3"); err != nil {
				return connected, err
			}
		case msg == "40" || strings.HasPrefix(msg, "40{"):
			connected = true
			if connectedBefore {
				// Changes may have come while the connection was away.
				changes.add(ctx, a, serverChanges{assets: true, albums: true})
			}
		case strings.HasPrefix(msg, "44"):
			return connected, errors.New(locales.ErrConnectionRejected())
		case strings.HasPrefix(msg, "42"):
			name, args, ok := socketEvent(msg)
			if !ok {
				continue
			}
			if change, ok := a.socketChangesOf(name, args); ok {
				changes.add(ctx, a, change)
			}
		case msg == "41" || strings.HasPrefix(msg, "1"):
			// The server ended the namespace or the connection.
			return connected, nil
		}
	}
}

// socketAddress is where the server's websocket listens, and the origin
// the opening request tells, from the address normalizeServerURL returned.
func socketAddress(base string) (location, origin string, err error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", "", errors.New(locales.ErrBadServerURL())
	}
	scheme, origin := "ws", "http://"+u.Host
	if u.Scheme == "https" {
		scheme, origin = "wss", "https://"+u.Host
	}
	location = scheme + "://" + u.Host + strings.TrimRight(u.Path, "/") +
		"/api/socket.io/?EIO=4&transport=websocket"
	return location, origin, nil
}

// socketEvent reads a Socket.IO event packet, 42["name", ...args], for the
// name and the arguments after it.
func socketEvent(msg string) (name string, args []json.RawMessage, ok bool) {
	start := strings.IndexByte(msg, '[')
	if start < 0 {
		return "", nil, false
	}
	var parts []json.RawMessage
	if err := json.Unmarshal([]byte(msg[start:]), &parts); err != nil || len(parts) == 0 {
		return "", nil, false
	}
	if err := json.Unmarshal(parts[0], &name); err != nil || name == "" {
		return "", nil, false
	}
	return name, parts[1:], true
}

// socketChangesOf is what an event of the server asks the window to load
// again, and whether it is one the window follows. A change the window
// asked for itself is taken in without loading: its marks and its lists
// already show it, and only the favorites' own days may still miss it.
func (a *app) socketChangesOf(name string, args []json.RawMessage) (serverChanges, bool) {
	switch name {
	case "on_upload_success":
		return serverChanges{assets: true, albums: true}, true
	case "on_asset_update":
		var asset struct {
			ID         string `json:"id"`
			IsFavorite bool   `json:"isFavorite"`
		}
		if len(args) == 0 || json.Unmarshal(args[0], &asset) != nil || asset.ID == "" {
			return serverChanges{assets: true}, true
		}
		favorites := map[string]bool{asset.ID: asset.IsFavorite}
		if a.favoriteEcho(asset.ID, asset.IsFavorite) {
			// The window made this change: the days it loaded carry the
			// mark already, and the favorites' days load when shown.
			return serverChanges{favorites: favorites}, true
		}
		return serverChanges{assets: true, favorites: favorites}, true
	case "on_asset_trash", "on_asset_restore", "on_asset_delete":
		return serverChanges{assets: true, albums: true, trash: true}, true
	case "on_asset_hidden":
		return serverChanges{assets: true}, true
	case "on_album_update":
		id := socketArgID(args)
		if a.albumEcho(id) {
			// The window's own change: its grid, its page and the albums
			// it loaded after the change already show it.
			return serverChanges{}, false
		}
		return serverChanges{albums: true, album: id}, true
	case "on_album_delete":
		return serverChanges{albums: true, gone: socketArgID(args)}, true
	default:
		return serverChanges{}, false
	}
}

// socketArgID reads an album's ID from an event's argument: a string in
// the server's events, the album's own "id" in older ones.
func socketArgID(args []json.RawMessage) string {
	if len(args) == 0 {
		return ""
	}
	var id string
	if err := json.Unmarshal(args[0], &id); err == nil {
		return id
	}
	var album struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args[0], &album); err == nil {
		return album.ID
	}
	return ""
}

// socketReceive reads one packet of the websocket.
func socketReceive(ws *websocket.Conn) (string, error) {
	var msg string
	if err := websocket.Message.Receive(ws, &msg); err != nil {
		return "", err
	}
	return msg, nil
}

// socketSend writes one packet of the websocket.
func socketSend(ws *websocket.Conn, msg string) error {
	return websocket.Message.Send(ws, msg)
}

// socketChanges gathers what the server told of, and loads the page again
// once the telling pauses: a burst of events loads it once, or once every
// socketSettleMax while it never pauses.
type socketChanges struct {
	mu    sync.Mutex
	set   serverChanges
	timer *time.Timer
	// first is when the changes waiting began, which bounds how long a
	// stream of events can hold the page from loading.
	first time.Time
}

// add takes in a telling and asks for the page to load once it pauses:
// every telling waits afresh, so a long upload loads the page when it
// pauses rather than once a second while it runs.
func (c *socketChanges) add(ctx context.Context, a *app, change serverChanges) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set.merge(change)
	now := time.Now()
	if c.timer == nil {
		c.first = now
	}
	wait := socketSettle
	if left := c.first.Add(socketSettleMax).Sub(now); left < wait {
		wait = max(left, 0)
	}
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timer = time.AfterFunc(wait, func() { c.flush(ctx, a) })
}

// flush loads what the tellings changed on the pages that show it, if the
// following still goes on.
func (c *socketChanges) flush(ctx context.Context, a *app) {
	c.mu.Lock()
	change := c.set
	c.set = serverChanges{}
	c.first = time.Time{}
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.mu.Unlock()
	if change.empty() || ctx.Err() != nil {
		return
	}
	a.update(func() {
		if ctx.Err() != nil {
			return
		}
		a.applyServerChanges(change)
	})
}

// applyServerChanges brings what the window shows up to date with what the
// server told of. A change the window made itself is noted without a load,
// its marks and lists already showing it, and only the favorites' days,
// whose membership it changed, load when shown.
func (a *app) applyServerChanges(change serverChanges) {
	if a.login.user == nil || a.login.user.Token == "" {
		return
	}
	// The favorite marks show on the photos of the days loaded and on the
	// image page; the loads below leave those as they are.
	for id, favorite := range change.favorites {
		set := map[string]struct{}{id: {}}
		a.markFavorites(set, favorite)
		if v := a.main.viewer; v != nil && v.id == id && !v.favoriteBusy {
			v.favorite = favorite
		}
		// The favorites' own days stay whole under the image page, which
		// walks them while it shows.
		if !favorite && (a.main.viewer == nil || a.main.viewer.feed != &a.main.favorites) {
			dropPhotos(&a.main.favorites, set)
		}
	}
	if len(change.favorites) > 0 {
		// A mark changes which assets the favorites hold: their days load
		// again when shown, even for the window's own change, whose days on
		// screen carry the mark already.
		a.main.favorites.stale = true
	}
	// What the sections hold changed, whether or not one of them shows
	// now: those that are not shown load again when they are.
	if change.assets {
		a.main.photos.stale = true
		a.main.favorites.stale = true
		a.main.albumFeed.stale = true
		a.main.trash.stale = true
		a.main.explore.stale = true
	}
	if change.trash {
		// A time the trash page kept stands for an asset's stay in the
		// trash that ended: the tiles read them again as they show.
		a.main.trashAt = nil
		a.main.trashAsked = nil
	}
	if change.album != "" && a.main.albumFeed.source.album == change.album {
		a.main.albumFeed.stale = true
	}
	if change.albums {
		a.main.albums.stale = true
	}
	// A page of its own covers the section: the image page, the search
	// results, the photos similar to one of them, or a choice of many, which
	// the loads would disturb.
	if a.main.viewer != nil || a.main.results.open || a.main.similar != nil || a.main.selection.on {
		return
	}
	if change.gone != "" {
		if al := a.main.albumOpen; al != nil && al.ID == change.gone {
			a.main.albumBack = nil
			a.closeAlbum()
		}
	}
	if change.album != "" {
		if al := a.main.albumOpen; al != nil && al.ID == change.album {
			a.reloadFeed(&a.main.albumFeed)
		}
	}
	// The album list loads at once while its grid shows, and for an album
	// whose name or cover changed elsewhere; the counts an asset event
	// changes load it when the grid shows again.
	gridShown := a.main.section == sectionAlbums && a.main.albumOpen == nil
	if change.albums && (change.album != "" || gridShown) {
		if f := &a.main.albums; f.loaded && !f.loading {
			a.loadAlbums(f)
		}
	}
	if change.assets {
		switch {
		case a.main.section == sectionExplore:
			// The page's memories may hold the assets that changed.
			if a.main.explore.loaded && !a.main.explore.loading {
				a.loadExplore()
			}
		case a.main.section != sectionAlbums || a.main.albumOpen != nil:
			// The timeline shown loads now.
			a.reloadFeed(a.main.current())
		}
	}
}

// reloadFeed loads a feed again, unless it is loading already or never
// loaded: one that never showed loads when it does.
func (a *app) reloadFeed(f *feed) {
	if !f.loaded || f.loading {
		return
	}
	a.loadTimeline(f)
}

// reloadShown loads what the section shows again when the server told of
// changes while a page of its own covered it.
func (a *app) reloadShown() {
	if a.main.section == sectionExplore {
		if ex := &a.main.explore; ex.loaded && !ex.loading && ex.stale {
			a.loadExplore()
		}
		return
	}
	f := a.main.current()
	if !f.loaded || f.loading || !f.stale {
		return
	}
	if f == &a.main.albums {
		a.loadAlbums(f)
		return
	}
	a.loadTimeline(f)
}
