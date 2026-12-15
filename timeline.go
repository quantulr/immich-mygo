package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"
	"github.com/google/uuid"
	// DecodeBitmap decodes what image.Decode knows, and MyGo 1.0 registers
	// only PNG, JPEG and GIF: Immich keeps thumbnails and previews as WebP.
	_ "golang.org/x/image/webp"

	"immich-mygo/immichapi"
	"immich-mygo/locales"
)

// timelineDay is a day of the timeline: how many assets it holds, and the
// assets themselves once its bucket loads.
type timelineDay struct {
	// bucket is the server's time bucket the day came from: a month, whose
	// key is its first day. The days of one bucket share it.
	bucket string
	// key is the day's local date, "2006-01-02".
	key string
	// placeholder tells a bucket that has not loaded yet: one stand-in for
	// the days the month holds, which its load replaces.
	placeholder bool
	count       int
	// photos is nil until the bucket loads; loaded tells that the day's
	// assets came, as an empty day has none.
	photos  []*photo
	loaded  bool
	loading bool
	// reload tells that a day kept from an earlier load loads again with
	// its bucket, its photos staying until the fresh ones come.
	reload bool
	err    error
}

// photo is an asset of the timeline, and its thumbnail once it loads. Only
// the photos the timeline shows load theirs; thumbCache may let the ones
// scrolled away go.
type photo struct {
	ID    string
	Video bool
	// Favorite tells that the user marked the asset as a favorite.
	Favorite bool
	// Live tells a live photo: a still with a video of its own, which the
	// timeline marks as one; LiveVideo is the ID of that video.
	Live      bool
	LiveVideo string
	// Duration is how long a video or an animated image runs, in
	// milliseconds; zero for a still.
	Duration int
	Bm       *ui.Bitmap
	// loading tells a thumbnail is on its way; failed that it did not come,
	// so that the tile does not ask again.
	loading bool
	failed  bool
}

// assetAlbum is an album that holds the asset of the image page: what the
// details panel lists, and the thumbnail of its cover once it loads.
type assetAlbum struct {
	ID    string
	Name  string
	Count int
	// Cover is the asset whose thumbnail stands for the album, or "".
	Cover string
	Bm    *ui.Bitmap
}

// assetDetails is what the image page's details panel tells of an asset.
type assetDetails struct {
	Name        string
	Taken       time.Time
	TimeZone    string
	Width       int
	Height      int
	Size        int64
	Make        string
	Model       string
	Lens        string
	FNumber     float64
	Exposure    string
	ISO         int
	Focal       float64
	City        string
	State       string
	Country     string
	Latitude    *float64
	Longitude   *float64
	Description string
	// Albums are the albums that hold the asset.
	Albums []assetAlbum
	// Duration is how long a video runs, in milliseconds.
	Duration int
}

// album is an album of the server, and the thumbnail of its cover once it
// loads.
type album struct {
	ID    string
	Name  string
	Count int
	// Latest is when the album's newest asset was taken, zero for an album
	// without assets.
	Latest time.Time
	// Cover is the asset whose thumbnail stands for the album, or "".
	Cover string
	Bm    *ui.Bitmap
	// menuOpen tells that the album's context menu shows.
	menuOpen *ui.Signal[bool]
}

// menu is the signal the album's context menu follows, made for an album
// built without one.
func (al *album) menu() *ui.Signal[bool] {
	if al.menuOpen == nil {
		al.menuOpen = ui.NewSignal(false)
	}
	return al.menuOpen
}

// person is someone the server's face recognition knows, and the thumbnail
// of their face once it loads.
type person struct {
	ID   string
	Name string
	// Thumb is the server's thumbnail of the person, or "" when it has none.
	Thumb string
	Bm    *ui.Bitmap
	// loading tells a thumbnail is on its way; failed that it did not come,
	// so that the row does not ask again.
	loading bool
	failed  bool
}

// timelineSource is whose assets a timeline shows: the user's, their
// favorites, an album's, or those in the server's trash.
type timelineSource struct {
	favorites bool
	// album is the ID of the album whose assets the timeline shows, or "".
	album string
	// trashed tells that the timeline shows the assets in the server's
	// trash, whatever their visibility.
	trashed bool
}

// fetchTimelineDays returns the timeline's time buckets, newest first, each
// a month keyed by its first day. A bucket stands in for the days it holds
// until it loads, which splits it by local date.
func fetchTimelineDays(base, token string, src timelineSource) ([]*timelineDay, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, err
	}
	order := immichapi.AssetOrderDesc
	albumID, favorite, trashed, visibility, err := sourceParams(src)
	if err != nil {
		return nil, err
	}
	params := &immichapi.GetTimeBucketsParams{
		Order:      &order,
		AlbumId:    albumID,
		IsFavorite: favorite,
		IsTrashed:  trashed,
		Visibility: visibility,
	}
	resp, err := client.GetTimeBucketsWithResponse(ctx, params)
	if err != nil {
		return nil, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrNoTimeline()); err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, errors.New(locales.ErrNoTimelineData())
	}

	days := make([]*timelineDay, 0, len(*resp.JSON200))
	for _, bucket := range *resp.JSON200 {
		if bucket.Count <= 0 {
			continue
		}
		days = append(days, &timelineDay{
			bucket: bucket.TimeBucket, key: bucket.TimeBucket,
			count: bucket.Count, placeholder: true,
		})
	}
	return days, nil
}

// sourceParams is what a timeline's queries ask for: an album's assets, those
// of the whole timeline, its favorites, or its trash. An album shows its
// assets whatever their visibility, and the trash shows the assets in it
// whatever visibility they had.
func sourceParams(src timelineSource) (albumID *uuid.UUID, favorite, trashed *bool, visibility *immichapi.AssetVisibility, err error) {
	if src.album != "" {
		id, err := uuid.Parse(src.album)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		albumID = &id
	} else if !src.trashed {
		visible := immichapi.Timeline
		visibility = &visible
	}
	if src.favorites {
		yes := true
		favorite = &yes
	}
	if src.trashed {
		yes := true
		trashed = &yes
	}
	return albumID, favorite, trashed, visibility, nil
}

// fetchBucketDays returns the days a bucket of a timeline holds, newest
// first: the server buckets by month, and each asset's local date splits
// the month into the days the timeline shows.
func fetchBucketDays(base, token, bucket string, src timelineSource) ([]*timelineDay, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, err
	}
	return fetchBucket(ctx, client, bucket, src)
}

// fetchBucket returns the days of one bucket of a timeline.
func fetchBucket(ctx context.Context, client *immichapi.ClientWithResponses, bucket string, src timelineSource) ([]*timelineDay, error) {
	order := immichapi.AssetOrderDesc
	albumID, favorite, trashed, visibility, err := sourceParams(src)
	if err != nil {
		return nil, err
	}
	params := &immichapi.GetTimeBucketParams{
		TimeBucket: bucket,
		Order:      &order,
		AlbumId:    albumID,
		IsFavorite: favorite,
		IsTrashed:  trashed,
		Visibility: visibility,
	}
	resp, err := client.GetTimeBucketWithResponse(ctx, params)
	if err != nil {
		return nil, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrMonthPhotos()); err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, errors.New(locales.ErrNoAssets())
	}

	d := resp.JSON200
	days := make([]*timelineDay, 0, 8)
	byDay := make(map[string]*timelineDay, 8)
	for i, id := range d.Id {
		p := &photo{ID: id}
		if i < len(d.IsImage) {
			p.Video = !d.IsImage[i]
		}
		if i < len(d.IsFavorite) {
			p.Favorite = d.IsFavorite[i]
		}
		if i < len(d.Duration) && d.Duration[i] != nil {
			p.Duration = *d.Duration[i]
		}
		if i < len(d.LivePhotoVideoId) && d.LivePhotoVideoId[i] != nil &&
			*d.LivePhotoVideoId[i] != "" {
			p.Live = true
			p.LiveVideo = *d.LivePhotoVideoId[i]
		}
		day := bucket
		if i < len(d.FileCreatedAt) {
			offset := 0.0
			if i < len(d.LocalOffsetHours) {
				offset = d.LocalOffsetHours[i]
			}
			day = localDay(d.FileCreatedAt[i], offset, bucket)
		}
		g := byDay[day]
		if g == nil {
			g = &timelineDay{bucket: bucket, key: day, loaded: true}
			byDay[day] = g
			days = append(days, g)
		}
		g.photos = append(g.photos, p)
		g.count = len(g.photos)
	}
	return days, nil
}

// localDay is the local date an asset was taken, from the UTC timestamp the
// bucket gives and the offset of the zone it was taken in. The bucket renders
// its timestamps with `at time zone 'utc'` and JSONifies them in SQL, so they
// carry no zone and read as UTC; a timestamp that does not parse leaves the
// asset on the bucket's first day.
func localDay(created string, offsetHours float64, fallback string) string {
	t, err := time.Parse(time.RFC3339, created)
	if err != nil {
		t, err = time.Parse("2006-01-02T15:04:05", created)
		if err != nil {
			return fallback
		}
	}
	if offsetHours != 0 {
		t = t.Add(time.Duration(offsetHours * float64(time.Hour)))
	}
	return t.Format("2006-01-02")
}

// searchPageSize is how many results a search asks for at a time, and
// searchTimeout how long it may wait: a server that reads its images to
// search them takes longer than a check allows.
const (
	searchPageSize = 100
	searchTimeout  = 30 * time.Second
)

// The ways a search reads its words: by the meaning of images the server's
// machine learning learned, by the file names, or by the text OCR read of
// them.
const (
	searchSmart = iota
	searchFileName
	searchOCR
)

// searchRequest is what a search asks the server for: its words, the way
// they are searched, and the filter conditions chosen.
type searchRequest struct {
	text      string
	mode      int
	mediaType int
	favorite  int
	// albums are the albums the search asks for; noAlbum asks for the assets
	// that no album holds instead. persons are the people it asks for.
	albums  []string
	noAlbum bool
	persons []string
}

// empty tells that a search asks for nothing: no words and no condition.
func (r searchRequest) empty() bool {
	return strings.TrimSpace(r.text) == "" && r.mediaType == 0 && r.favorite == 0 &&
		len(r.albums) == 0 && !r.noAlbum && len(r.persons) == 0
}

// fetchClipEnabled tells whether the server searches images by meaning, as
// its machine learning does; without it, a search reads file names.
func fetchClipEnabled(base, token string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return false, err
	}
	resp, err := client.GetUserConfigWithResponse(ctx)
	if err != nil {
		return false, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(), locales.ErrConfigRead()); err != nil {
		return false, err
	}
	if resp.JSON200 == nil {
		return false, errors.New(locales.ErrNoConfig())
	}
	return resp.JSON200.MachineLearning.Clip.Enabled, nil
}

// fetchServerTrashDays returns how many days the server keeps a trashed
// asset before deleting it for good, which the trash page counts down.
func fetchServerTrashDays(base, token string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return 0, err
	}
	resp, err := client.GetServerConfigWithResponse(ctx)
	if err != nil {
		return 0, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrConfigRead()); err != nil {
		return 0, err
	}
	if resp.JSON200 == nil {
		return 0, errors.New(locales.ErrNoConfig())
	}
	return resp.JSON200.TrashDays, nil
}

// fetchSearchPage returns a page of the results of a search, page 1 first,
// with how many assets matched in all and the page after it, 0 at the end.
func fetchSearchPage(base, token string, req searchRequest, page int) (photos []*photo, total, next int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), searchTimeout)
	defer cancel()

	client, err := immichClientTimeout(base, token, searchTimeout)
	if err != nil {
		return nil, 0, 0, err
	}
	typ, favorite, visibility := searchParams(req)
	albumIDs, notInAlbum := searchAlbumParams(req)
	personIDs := searchPersonParams(req)
	size := searchPageSize
	if req.mode == searchSmart && req.text != "" {
		query := req.text
		resp, err := client.SearchSmartWithResponse(ctx, immichapi.SmartSearchDto{
			Query:        &query,
			Page:         &page,
			Size:         &size,
			Type:         typ,
			IsFavorite:   favorite,
			Visibility:   visibility,
			AlbumIds:     albumIDs,
			IsNotInAlbum: notInAlbum,
			PersonIds:    personIDs,
		})
		if err != nil {
			return nil, 0, 0, requestError(err)
		}
		if resp.StatusCode() == http.StatusBadRequest {
			return nil, 0, 0, errors.New(locales.ErrSmartSearchOff())
		}
		if err := statusErr(resp.StatusCode(), resp.Status(), locales.ErrNoSearchResults()); err != nil {
			return nil, 0, 0, err
		}
		return searchPageAssets(resp.JSON200)
	}

	dto := immichapi.MetadataSearchDto{
		Page:         &page,
		Size:         &size,
		Type:         typ,
		IsFavorite:   favorite,
		Visibility:   visibility,
		AlbumIds:     albumIDs,
		IsNotInAlbum: notInAlbum,
		PersonIds:    personIDs,
	}
	order := immichapi.AssetOrderDesc
	dto.Order = &order
	if req.text != "" {
		switch req.mode {
		case searchFileName:
			dto.OriginalFileName = &req.text
		case searchOCR:
			dto.Ocr = &req.text
		}
	}
	resp, err := client.SearchAssetsWithResponse(ctx, &immichapi.SearchAssetsParams{}, dto)
	if err != nil {
		return nil, 0, 0, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(), locales.ErrNoSearchResults()); err != nil {
		return nil, 0, 0, err
	}
	return searchPageAssets(resp.JSON200)
}

// fetchSimilarPage returns a page of the assets Immich finds similar to the
// asset id, page 1 first, with how many it found in all and the page after
// it, 0 at the end. Immich searches its images by meaning for it, as the
// smart search reads the words.
func fetchSimilarPage(base, token, id string, page int) (photos []*photo, total, next int, err error) {
	assetID, err := uuid.Parse(id)
	if err != nil {
		return nil, 0, 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), searchTimeout)
	defer cancel()

	client, err := immichClientTimeout(base, token, searchTimeout)
	if err != nil {
		return nil, 0, 0, err
	}
	size := searchPageSize
	resp, err := client.SearchSmartWithResponse(ctx, immichapi.SmartSearchDto{
		QueryAssetId: &assetID,
		Page:         &page,
		Size:         &size,
	})
	if err != nil {
		return nil, 0, 0, requestError(err)
	}
	if resp.StatusCode() == http.StatusBadRequest {
		return nil, 0, 0, errors.New(locales.ErrSimilarOff())
	}
	if err := statusErr(resp.StatusCode(), resp.Status(), locales.ErrSimilarResults()); err != nil {
		return nil, 0, 0, err
	}
	if resp.JSON200 == nil {
		return nil, 0, 0, errors.New(locales.ErrSimilarResults())
	}
	return searchPageAssets(resp.JSON200)
}

// searchParams is what a search asks beside its words: an asset type and a
// favorite mark, both left out when the condition is all, and the timeline's
// visibility.
func searchParams(req searchRequest) (typ *immichapi.AssetTypeEnum, favorite *bool, visibility *immichapi.AssetVisibility) {
	switch req.mediaType {
	case 1:
		t := immichapi.IMAGE
		typ = &t
	case 2:
		t := immichapi.VIDEO
		typ = &t
	}
	switch req.favorite {
	case 1:
		f := true
		favorite = &f
	case 2:
		f := false
		favorite = &f
	}
	visible := immichapi.Timeline
	return typ, favorite, &visible
}

// searchAlbumParams is the album condition of a search: the IDs of the
// albums it asks for, or that it asks for the assets no album holds. Both
// are left out when the condition is all.
func searchAlbumParams(req searchRequest) (ids *[]uuid.UUID, notInAlbum *bool) {
	if req.noAlbum {
		no := true
		return nil, &no
	}
	if len(req.albums) == 0 {
		return nil, nil
	}
	chosen := make([]uuid.UUID, 0, len(req.albums))
	for _, raw := range req.albums {
		id, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		chosen = append(chosen, id)
	}
	if len(chosen) == 0 {
		return nil, nil
	}
	return &chosen, nil
}

// searchPersonParams is the people condition of a search: the IDs of the
// people it asks for, left out when the condition is all.
func searchPersonParams(req searchRequest) *[]uuid.UUID {
	if len(req.persons) == 0 {
		return nil
	}
	chosen := make([]uuid.UUID, 0, len(req.persons))
	for _, raw := range req.persons {
		id, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		chosen = append(chosen, id)
	}
	if len(chosen) == 0 {
		return nil
	}
	return &chosen
}

// searchPageAssets turns a page of the server's search into the photos of
// the timeline, and reads where the page after it begins.
func searchPageAssets(dto *immichapi.SearchResponseDto) (photos []*photo, total, next int, err error) {
	if dto == nil {
		return nil, 0, 0, errors.New(locales.ErrSearchResults())
	}
	assets := dto.Assets
	photos = make([]*photo, 0, len(assets.Items))
	for _, d := range assets.Items {
		p := &photo{
			ID:       d.Id.String(),
			Video:    d.Type == immichapi.VIDEO,
			Favorite: d.IsFavorite,
			Duration: intOf(d.Duration),
		}
		if id := stringOf(d.LivePhotoVideoId); id != "" {
			p.Live = true
			p.LiveVideo = id
		}
		photos = append(photos, p)
	}
	if assets.NextPage != nil {
		if n, err := strconv.Atoi(*assets.NextPage); err == nil && n > 0 {
			next = n
		}
	}
	return photos, assets.Total, next, nil
}

// appendSearchPhotos appends the photos of the next page that the results do
// not hold yet, and tells how many it added: a page that adds none repeats
// the ones shown, and ends the search.
func appendSearchPhotos(d *timelineDay, photos []*photo) int {
	seen := make(map[string]struct{}, len(d.photos))
	for _, p := range d.photos {
		seen[p.ID] = struct{}{}
	}
	added := 0
	for _, p := range photos {
		if _, ok := seen[p.ID]; ok {
			continue
		}
		seen[p.ID] = struct{}{}
		d.photos = append(d.photos, p)
		added++
	}
	return added
}

// fetchAlbums returns the user's albums, those whose newest asset is the
// most recent first.
func fetchAlbums(base, token string) ([]*album, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, err
	}
	resp, err := client.GetAllAlbumsWithResponse(ctx, &immichapi.GetAllAlbumsParams{})
	if err != nil {
		return nil, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrNoAlbums()); err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, errors.New(locales.ErrServerNoAlbums())
	}

	albums := make([]*album, 0, len(*resp.JSON200))
	for _, d := range *resp.JSON200 {
		a := &album{ID: d.Id.String(), Name: d.AlbumName, Count: d.AssetCount}
		if d.EndDate != nil {
			a.Latest = *d.EndDate
		}
		if d.AlbumThumbnailAssetId != nil {
			a.Cover = d.AlbumThumbnailAssetId.String()
		}
		albums = append(albums, a)
	}
	// The newest assets lead; albums without any keep the server's order
	// at the end.
	sort.SliceStable(albums, func(i, j int) bool {
		return albums[i].Latest.After(albums[j].Latest)
	})
	return albums, nil
}

// fetchPeople returns the people the server's face recognition knows, those
// with a name first, in name order.
func fetchPeople(base, token string) ([]*person, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, err
	}
	size, page := 1000, 1
	var people []*person
	for {
		params := &immichapi.GetAllPeopleParams{Page: &page, Size: &size}
		resp, err := client.GetAllPeopleWithResponse(ctx, params)
		if err != nil {
			return nil, requestError(err)
		}
		if err := statusErr(resp.StatusCode(), resp.Status(),
			locales.ErrNoPeople()); err != nil {
			return nil, err
		}
		if resp.JSON200 == nil {
			return nil, errors.New(locales.ErrServerNoPeople())
		}
		for _, d := range resp.JSON200.People {
			people = append(people, &person{
				ID:    d.Id.String(),
				Name:  d.Name,
				Thumb: d.ThumbnailPath,
			})
		}
		if resp.JSON200.HasNextPage == nil || !*resp.JSON200.HasNextPage {
			break
		}
		page++
	}
	// The people who have a name lead, in it; the others keep the server's
	// order after them.
	sort.SliceStable(people, func(i, j int) bool {
		if people[i].Name == "" {
			return false
		}
		if people[j].Name == "" {
			return true
		}
		return strings.ToLower(people[i].Name) < strings.ToLower(people[j].Name)
	})
	return people, nil
}

// fetchAvatar returns the profile image of a user.
func fetchAvatar(base, token, id string) (*ui.Bitmap, error) {
	userID, err := uuid.Parse(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, err
	}
	resp, err := client.GetProfileImageWithResponse(ctx, userID)
	if err != nil {
		return nil, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(), locales.ErrNoAvatar()); err != nil {
		return nil, err
	}
	bm, err := ui.DecodeBitmap(resp.Body)
	if err != nil {
		return nil, errors.New(locales.ErrAvatarRead(err.Error()))
	}
	return bm, nil
}

// fetchPersonThumbnail returns the thumbnail of a person's face.
func fetchPersonThumbnail(base, token, id string) (*ui.Bitmap, error) {
	personID, err := uuid.Parse(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, err
	}
	resp, err := client.GetPersonThumbnailWithResponse(ctx, personID)
	if err != nil {
		return nil, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrNotFoundOf(locales.MediaThumbnail())); err != nil {
		return nil, err
	}
	bm, err := ui.DecodeBitmap(resp.Body)
	if err != nil {
		return nil, errors.New(locales.ErrReadOf(locales.MediaThumbnail(), err.Error()))
	}
	return bm, nil
}

// fetchThumbnail returns the thumbnail of an asset.
func fetchThumbnail(base, token, id string) (*ui.Bitmap, error) {
	return fetchAssetImage(base, token, id, immichapi.AssetMediaSizeThumbnail, locales.MediaThumbnail())
}

// fetchPreview returns the larger image of an asset, as the image page
// shows it: the size Immich keeps for the screen, short of the original's.
func fetchPreview(base, token, id string) (*ui.Bitmap, error) {
	return fetchAssetImage(base, token, id, immichapi.AssetMediaSizePreview, locales.MediaImage())
}

// fetchAssetThumbhash returns the thumbhash Immich keeps of an asset, nil
// when it has none, as for one whose thumbnail job did not run.
func fetchAssetThumbhash(base, token, id string) (*string, error) {
	assetID, err := uuid.Parse(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, err
	}
	resp, err := client.GetAssetInfoWithResponse(ctx, assetID, &immichapi.GetAssetInfoParams{})
	if err != nil {
		return nil, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrAssetNotFound()); err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, errors.New(locales.ErrNoAssetInfo())
	}
	return resp.JSON200.Thumbhash, nil
}

// fetchAssetImage returns one of the images Immich stores of an asset.
func fetchAssetImage(base, token, id string, size immichapi.AssetMediaSize, what string) (*ui.Bitmap, error) {
	assetID, err := uuid.Parse(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, err
	}
	resp, err := client.ViewAssetWithResponse(ctx, assetID, &immichapi.ViewAssetParams{Size: &size})
	if err != nil {
		return nil, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrNotFoundOf(what)); err != nil {
		return nil, err
	}
	bm, err := ui.DecodeBitmap(resp.Body)
	if err != nil {
		return nil, errors.New(locales.ErrReadOf(what, err.Error()))
	}
	return bm, nil
}

// gifTimeout is how long reading an animated image's original may wait:
// originals run larger than the images Immich keeps for the screen, and a
// slow connection takes longer than a check to upload one.
const gifTimeout = 30 * time.Second

// fetchGIF returns a decoder of the animated GIF an asset's original holds.
// The preview of an animated image is a still, so the page reads the
// original to play it. An asset whose original is not a GIF fails here, and
// the page shows its preview's picture instead.
func fetchGIF(base, token, id string) (ui.VideoDecoder, error) {
	assetID, err := uuid.Parse(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), gifTimeout)
	defer cancel()

	client, err := immichClientTimeout(base, token, gifTimeout)
	if err != nil {
		return nil, err
	}
	size := immichapi.AssetMediaSizeOriginal
	resp, err := client.ViewAssetWithResponse(ctx, assetID, &immichapi.ViewAssetParams{Size: &size})
	if err != nil {
		return nil, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrNoOriginal()); err != nil {
		return nil, err
	}
	dec, err := ui.NewGIFDecoder(resp.Body)
	if err != nil {
		return nil, errors.New(locales.ErrGifRead(err.Error()))
	}
	return dec, nil
}

// fetchAssetDetails returns what the image page's details panel tells of an
// asset: its name and time, its dimensions and size, and the camera, lens
// and place its EXIF data names.
func fetchAssetDetails(base, token, id string) (*assetDetails, error) {
	assetID, err := uuid.Parse(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return nil, err
	}
	resp, err := client.GetAssetInfoWithResponse(ctx, assetID, &immichapi.GetAssetInfoParams{})
	if err != nil {
		return nil, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrAssetNotFound()); err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, errors.New(locales.ErrNoDetails())
	}

	d := resp.JSON200
	ad := &assetDetails{
		Name:     d.OriginalFileName,
		Taken:    d.LocalDateTime,
		Width:    intOf(d.Width),
		Height:   intOf(d.Height),
		Duration: intOf(d.Duration),
	}
	if e := d.ExifInfo; e != nil {
		ad.TimeZone = stringOf(e.TimeZone)
		ad.Size = int64(intOf(e.FileSizeInByte))
		ad.Make, ad.Model = stringOf(e.Make), stringOf(e.Model)
		ad.Lens = stringOf(e.LensModel)
		ad.FNumber = floatOf(e.FNumber)
		ad.Exposure = stringOf(e.ExposureTime)
		ad.ISO = intOf(e.Iso)
		ad.Focal = floatOf(e.FocalLength)
		ad.City, ad.State, ad.Country = stringOf(e.City), stringOf(e.State), stringOf(e.Country)
		ad.Latitude, ad.Longitude = e.Latitude, e.Longitude
		ad.Description = stringOf(e.Description)
		// The EXIF dimensions are the camera's own; the asset's may be the
		// preview's.
		if w := intOf(e.ExifImageWidth); w > 0 {
			ad.Width = w
		}
		if h := intOf(e.ExifImageHeight); h > 0 {
			ad.Height = h
		}
	}
	// The albums that hold the asset, and their covers; a failure leaves
	// them out rather than hiding the details.
	if albums, err := client.GetAllAlbumsWithResponse(ctx,
		&immichapi.GetAllAlbumsParams{AssetId: &assetID}); err == nil && albums.JSON200 != nil {
		for _, al := range *albums.JSON200 {
			aa := assetAlbum{ID: al.Id.String(), Name: al.AlbumName, Count: al.AssetCount}
			if al.AlbumThumbnailAssetId != nil {
				aa.Cover = al.AlbumThumbnailAssetId.String()
			}
			ad.Albums = append(ad.Albums, aa)
		}
	}
	for i := range ad.Albums {
		if cover := ad.Albums[i].Cover; cover != "" {
			if bm, err := fetchThumbnail(base, token, cover); err == nil {
				ad.Albums[i].Bm = bm
			}
		}
	}
	return ad, nil
}

// fetchTrashTime returns when the server's trash took an asset. Immich
// tells no trash time of an asset of its own; the record's updated time
// moves as the asset enters the trash, and stands for it.
func fetchTrashTime(base, token, id string) (time.Time, error) {
	assetID, err := uuid.Parse(id)
	if err != nil {
		return time.Time{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return time.Time{}, err
	}
	resp, err := client.GetAssetInfoWithResponse(ctx, assetID, &immichapi.GetAssetInfoParams{})
	if err != nil {
		return time.Time{}, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrAssetNotFound()); err != nil {
		return time.Time{}, err
	}
	if resp.JSON200 == nil {
		return time.Time{}, errors.New(locales.ErrNoDetails())
	}
	return resp.JSON200.UpdatedAt, nil
}

// trashDaysLeft is how many days the server's trash has left for an asset
// it took at at, rounding up a part of a day, and zero once its days ran
// out.
func trashDaysLeft(days int, at, now time.Time) int {
	total := time.Duration(days) * 24 * time.Hour
	left := total - now.Sub(at)
	if left <= 0 {
		return 0
	}
	if left > total {
		// A clock ahead of the server's would otherwise count past the
		// days the trash keeps.
		left = total
	}
	return int(math.Ceil(float64(left) / float64(24*time.Hour)))
}

// setAssetFavorite marks an asset as a favorite, or takes the mark away,
// and returns the mark the server keeps.
func setAssetFavorite(base, token, id string, favorite bool) (bool, error) {
	assetID, err := uuid.Parse(id)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := immichClient(base, token)
	if err != nil {
		return false, err
	}
	resp, err := client.UpdateAssetWithResponse(ctx, assetID,
		immichapi.UpdateAssetDto{IsFavorite: &favorite})
	if err != nil {
		return false, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(),
		locales.ErrAssetNotFound()); err != nil {
		return false, err
	}
	if resp.JSON200 != nil {
		return resp.JSON200.IsFavorite, nil
	}
	return favorite, nil
}

// setAssetsFavorite marks the assets of ids as favorites, or takes the
// mark away, in one request.
func setAssetsFavorite(base, token string, ids []string, favorite bool) error {
	assets := assetIDs(ids)
	if len(assets) == 0 {
		return errors.New(locales.ErrNoPhotos())
	}
	client, err := immichClientTimeout(base, token, bulkTimeout)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), bulkTimeout)
	defer cancel()
	resp, err := client.UpdateAssetsWithResponse(ctx,
		immichapi.AssetBulkUpdateDto{Ids: assets, IsFavorite: &favorite})
	if err != nil {
		return requestError(err)
	}
	return bulkStatusErr(resp.StatusCode(), resp.Status())
}

// moveAssetsToTrash moves the assets of ids to the server's trash, where
// they wait to be restored or removed for good.
func moveAssetsToTrash(base, token string, ids []string) error {
	assets := assetIDs(ids)
	if len(assets) == 0 {
		return errors.New(locales.ErrNoPhotos())
	}
	client, err := immichClientTimeout(base, token, bulkTimeout)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), bulkTimeout)
	defer cancel()
	resp, err := client.DeleteAssetsWithResponse(ctx,
		immichapi.AssetBulkDeleteDto{Ids: assets})
	if err != nil {
		return requestError(err)
	}
	return bulkStatusErr(resp.StatusCode(), resp.Status())
}

// restoreTrashedAssets takes the assets out of the server's trash.
func restoreTrashedAssets(base, token string, ids []string) error {
	assets := assetIDs(ids)
	if len(assets) == 0 {
		return errors.New(locales.ErrNoPhotos())
	}
	client, err := immichClientTimeout(base, token, bulkTimeout)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), bulkTimeout)
	defer cancel()
	resp, err := client.RestoreAssetsWithResponse(ctx,
		immichapi.BulkIdsDto{Ids: assets})
	if err != nil {
		return requestError(err)
	}
	return bulkStatusErr(resp.StatusCode(), resp.Status())
}

// deleteAssetsPermanently deletes the assets from the server for good,
// rather than moving them to its trash.
func deleteAssetsPermanently(base, token string, ids []string) error {
	assets := assetIDs(ids)
	if len(assets) == 0 {
		return errors.New(locales.ErrNoPhotos())
	}
	client, err := immichClientTimeout(base, token, bulkTimeout)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), bulkTimeout)
	defer cancel()
	force := true
	resp, err := client.DeleteAssetsWithResponse(ctx,
		immichapi.AssetBulkDeleteDto{Ids: assets, Force: &force})
	if err != nil {
		return requestError(err)
	}
	return bulkStatusErr(resp.StatusCode(), resp.Status())
}

// assetIDs are the IDs of ids that the server can take, as UUIDs.
func assetIDs(ids []string) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ids))
	for _, raw := range ids {
		if id, err := uuid.Parse(raw); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// bulkStatusErr names the status of a change to many assets: one that
// worked has no body to read, and a 404 means the assets are gone.
func bulkStatusErr(code int, status string) error {
	switch code {
	case http.StatusOK, http.StatusNoContent:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errSessionExpired
	case http.StatusNotFound:
		return errors.New(locales.ErrPhotosNotFound())
	default:
		return errors.New(locales.ErrServerStatus(status))
	}
}

// stringOf is the string an optional response field holds, or "".
func stringOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// intOf is the int an optional response field holds, or 0.
func intOf(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// floatOf is the float an optional response field holds, or 0.
func floatOf(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// appLocale is the language the app shows; before MyGo resolves one, it is
// the source language of the catalogs, which their messages fall back to.
func appLocale() string {
	if tag := i18n.Locale(); tag != "" {
		return tag
	}
	return locales.Catalog.Source()
}

// formatDate writes a date in the app's language: its fields in the order
// and the words of that language.
func formatDate(t time.Time, skeleton string) string {
	return i18n.FormatDate(appLocale(), t, i18n.DateOptions{Skeleton: skeleton})
}

// bucketTitle is the heading of a day of the timeline: its date, or the
// month or the year of a coarser bucket, and the day of the week of a day.
func bucketTitle(bucket string, now time.Time) (title, week string) {
	if t, err := time.Parse("2006-01-02", bucket); err == nil {
		if t.Year() == now.Year() {
			title = formatDate(t, "MMMd")
		} else {
			title = formatDate(t, "yMMMd")
		}
		return title, formatDate(t, "EEE")
	}
	if t, err := time.Parse("2006-01", bucket); err == nil {
		return formatDate(t, "yMMMM"), ""
	}
	if t, err := time.Parse("2006", bucket); err == nil {
		return locales.YearTitle(t.Format("2006")), ""
	}
	return bucket, ""
}

// bucketMonthTitle words the month a bucket covers, which heads the bucket
// until its days load.
func bucketMonthTitle(bucket string, now time.Time) string {
	t, err := time.Parse("2006-01-02", bucket)
	if err != nil {
		return bucket
	}
	if t.Year() == now.Year() {
		return formatDate(t, "MMM")
	}
	return formatDate(t, "yMMMM")
}

// durationLabel is how long a video runs, as a badge tells it: minutes and
// seconds, and hours where they are.
func durationLabel(ms int) string {
	s := max(ms, 0) / 1000
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// statusErr names a response status in the user's words; a refused token
// is errSessionExpired, and a 404 means the server found nothing, which
// missing tells for the request that asked.
func statusErr(code int, status, missing string) error {
	switch {
	case code == http.StatusOK:
		return nil
	case code == http.StatusUnauthorized, code == http.StatusForbidden:
		return errSessionExpired
	case code == http.StatusNotFound:
		return errors.New(missing)
	default:
		return errors.New(locales.ErrServerStatus(status))
	}
}
