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

// albumEditTimeout is how long a change to an album may wait: adding many
// photos at once takes longer than a check.
const albumEditTimeout = 30 * time.Second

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

// addAssetsToAlbum puts the assets of ids in the album id, through the
// server, and returns how many it took: one the album held already fails
// on its own, the others still go in.
func addAssetsToAlbum(base, token, albumID string, ids []string) (int, error) {
	album, err := uuid.Parse(albumID)
	if err != nil {
		return 0, errors.New("相册的编号无效，请刷新")
	}
	assets := make([]uuid.UUID, 0, len(ids))
	for _, raw := range ids {
		id, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		assets = append(assets, id)
	}
	if len(assets) == 0 {
		return 0, errors.New("没有可添加的照片")
	}
	client, err := immichClientTimeout(base, token, albumEditTimeout)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), albumEditTimeout)
	defer cancel()
	resp, err := client.AddAssetsToAlbumWithResponse(ctx, album,
		immichapi.AddAssetsToAlbumJSONRequestBody{Ids: assets})
	if err != nil {
		return 0, requestError(err)
	}
	if err := statusErr(resp.StatusCode(), resp.Status(), "没有找到相册，请刷新"); err != nil {
		return 0, err
	}
	added := 0
	if resp.JSON200 != nil {
		for _, r := range *resp.JSON200 {
			if r.Success {
				added++
			}
		}
	}
	if added == 0 {
		return 0, errors.New("相册没有接受这些照片")
	}
	return added, nil
}
