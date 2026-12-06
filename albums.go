package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"immich-mygo/immichapi"
	"immich-mygo/locales"
)

// bulkTimeout is how long a change to many assets may wait: adding them to
// an album, marking them favorites, or moving them to the trash takes
// longer than a check.
const bulkTimeout = 30 * time.Second

// renameAlbumOnServer gives the album id another name, through the
// server.
func renameAlbumOnServer(base, token, id, name string) error {
	albumID, err := uuid.Parse(id)
	if err != nil {
		return errors.New(locales.ErrAlbumID())
	}
	client, err := immichClient(base, token)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	resp, err := client.UpdateAlbumInfoWithResponse(ctx, albumID,
		immichapi.UpdateAlbumInfoJSONRequestBody{AlbumName: &name})
	if err != nil {
		return requestError(err)
	}
	return statusErr(resp.StatusCode(), resp.Status(), locales.ErrNoAlbums())
}

// deleteAlbumOnServer removes the album id from the server. The album's
// assets stay: the server keeps them outside it.
func deleteAlbumOnServer(base, token, id string) error {
	albumID, err := uuid.Parse(id)
	if err != nil {
		return errors.New(locales.ErrAlbumID())
	}
	client, err := immichClient(base, token)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	resp, err := client.DeleteAlbumWithResponse(ctx, albumID)
	if err != nil {
		return requestError(err)
	}
	switch code := resp.StatusCode(); code {
	case http.StatusOK, http.StatusNoContent:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errSessionExpired
	case http.StatusNotFound:
		return errors.New(locales.ErrNoAlbums())
	default:
		return errors.New(locales.ErrServerStatus(resp.Status()))
	}
}

// albumAddResult is what adding assets to an album did: how many went in,
// and how many the album held already.
type albumAddResult struct {
	Added      int
	Duplicates int
}

// addAssetsToAlbum puts the assets of ids in the album id, through the
// server. One the album holds already is not a failure: it is counted
// apart, while the others go in.
func addAssetsToAlbum(base, token, albumID string, ids []string) (albumAddResult, error) {
	album, err := uuid.Parse(albumID)
	if err != nil {
		return albumAddResult{}, errors.New(locales.ErrAlbumID())
	}
	assets := assetIDs(ids)
	if len(assets) == 0 {
		return albumAddResult{}, errors.New(locales.ErrAlbumNoPhotos())
	}
	client, err := immichClientTimeout(base, token, bulkTimeout)
	if err != nil {
		return albumAddResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), bulkTimeout)
	defer cancel()
	resp, err := client.AddAssetsToAlbumWithResponse(ctx, album,
		immichapi.AddAssetsToAlbumJSONRequestBody{Ids: assets})
	if err != nil {
		return albumAddResult{}, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(), locales.ErrNoAlbums()); err != nil {
		return albumAddResult{}, err
	}
	var res albumAddResult
	if resp.JSON200 != nil {
		for _, r := range *resp.JSON200 {
			switch {
			case r.Success:
				res.Added++
			case r.Error != nil && *r.Error == immichapi.BulkIdErrorReasonDuplicate:
				res.Duplicates++
			}
		}
	}
	if res.Added == 0 && res.Duplicates == 0 {
		return res, errors.New(locales.ErrAlbumRejected())
	}
	return res, nil
}

// removeAssetsFromAlbum takes the assets of ids out of the album id, through
// the server, and returns the IDs the album no longer holds. The assets
// themselves stay on the server.
func removeAssetsFromAlbum(base, token, albumID string, ids []string) ([]string, error) {
	album, err := uuid.Parse(albumID)
	if err != nil {
		return nil, errors.New(locales.ErrAlbumID())
	}
	assets := assetIDs(ids)
	if len(assets) == 0 {
		return nil, errors.New(locales.ErrAlbumNoPhotosRemove())
	}
	client, err := immichClientTimeout(base, token, bulkTimeout)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), bulkTimeout)
	defer cancel()
	resp, err := client.RemoveAssetFromAlbumWithResponse(ctx, album,
		immichapi.RemoveAssetFromAlbumJSONRequestBody{Ids: assets})
	if err != nil {
		return nil, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(), locales.ErrNoAlbums()); err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		// No answer for the assets one by one: the album took them all out.
		out := make([]string, len(assets))
		for i, id := range assets {
			out[i] = id.String()
		}
		return out, nil
	}
	removed := make([]string, 0, len(assets))
	for _, r := range *resp.JSON200 {
		if r.Success {
			removed = append(removed, r.Id.String())
		}
	}
	if len(removed) == 0 {
		return nil, errors.New(locales.ErrAlbumNotRemoved())
	}
	return removed, nil
}

// albumAddNotice words what adding assets to an album did, the ones it held
// already apart from the ones it refused.
func albumAddNotice(name string, res albumAddResult, total int) string {
	failed := total - res.Added - res.Duplicates
	switch {
	case failed > 0:
		return locales.AlbumAddPartial(name, res.Added, failed)
	case res.Added == 0:
		return locales.AlbumAddAlready(name)
	case res.Duplicates > 0:
		return locales.AlbumAddPartialAlready(name, res.Added, res.Duplicates)
	}
	return locales.AlbumAddDone(name, res.Added)
}
