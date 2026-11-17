package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"immich-mygo/immichapi"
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
		return errors.New("相册的编号无效，请刷新")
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
	return statusErr(resp.StatusCode(), resp.Status(), "没有找到相册，请刷新")
}

// deleteAlbumOnServer removes the album id from the server. The album's
// assets stay: the server keeps them outside it.
func deleteAlbumOnServer(base, token, id string) error {
	albumID, err := uuid.Parse(id)
	if err != nil {
		return errors.New("相册的编号无效，请刷新")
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
		return errors.New("没有找到相册，请刷新")
	default:
		return fmt.Errorf("服务器返回了 %s", resp.Status())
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
		return albumAddResult{}, errors.New("相册的编号无效，请刷新")
	}
	assets := assetIDs(ids)
	if len(assets) == 0 {
		return albumAddResult{}, errors.New("没有可添加的照片")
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
	if err := statusErr(resp.StatusCode(), resp.Status(), "没有找到相册，请刷新"); err != nil {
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
		return res, errors.New("相册没有接受这些照片")
	}
	return res, nil
}

// removeAssetsFromAlbum takes the assets of ids out of the album id, through
// the server, and returns the IDs the album no longer holds. The assets
// themselves stay on the server.
func removeAssetsFromAlbum(base, token, albumID string, ids []string) ([]string, error) {
	album, err := uuid.Parse(albumID)
	if err != nil {
		return nil, errors.New("相册的编号无效，请刷新")
	}
	assets := assetIDs(ids)
	if len(assets) == 0 {
		return nil, errors.New("没有可移除的照片")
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
	if err := statusErr(resp.StatusCode(), resp.Status(), "没有找到相册，请刷新"); err != nil {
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
		return nil, errors.New("相册没有移除这些照片")
	}
	return removed, nil
}

// albumAddNotice words what adding assets to an album did, the ones it held
// already apart from the ones it refused.
func albumAddNotice(name string, res albumAddResult, total int) string {
	failed := total - res.Added - res.Duplicates
	switch {
	case failed > 0:
		return fmt.Sprintf("已向「%s」添加 %d 项，%d 项未能添加", name, res.Added, failed)
	case res.Added == 0:
		return fmt.Sprintf("这些照片已在「%s」中", name)
	case res.Duplicates > 0:
		return fmt.Sprintf("已向「%s」添加 %d 项，%d 项已在相册中",
			name, res.Added, res.Duplicates)
	}
	return fmt.Sprintf("已向「%s」添加 %d 项", name, res.Added)
}
