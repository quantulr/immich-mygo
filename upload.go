package main

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/google/uuid"

	"immich-mygo/immichapi"
	"immich-mygo/locales"
)

// uploadTimeout is how long one file may take to reach the server: an
// original of a video outlasts a check by far.
const uploadTimeout = 30 * time.Minute

// beginAlbumUpload asks for files on disk, uploads them to the server, and
// adds what went up to the album. The task list shows each file's
// progress; the uploads run off the UI thread and publish through app.update.
func (a *app) beginAlbumUpload(al *album) {
	u := &a.main.upload
	if u.busy || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	u.busy = true
	a.uploadSeq++
	u.seq = a.uploadSeq
	seq := u.seq
	u.album = al.Name
	u.total, u.done = 0, 0
	u.batchStart = len(u.files)
	u.adding = false
	a.changed()
	// The tasks of earlier uploads stay: this upload's files join them
	// when the user chooses them, rather than taking the list over.
	parent := a.win
	base, token := a.login.serverURL, a.login.user.Token
	id, name := al.ID, al.Name
	// alive tells that this upload still owns the state: a new sign-in or
	// upload has not taken it over.
	alive := func() bool {
		return a.main.upload.seq == seq && a.login.user != nil && a.login.user.Token == token
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      parent,
			Title:       locales.UploadToAlbum(name),
			ButtonLabel: locales.UploadButton(),
			Filters: []mygo.FileFilter{
				{Name: locales.UploadPhotosAndVideos(), MIMETypes: []string{"image/*", "video/*"}},
			},
			Multiple: true,
		})
		if err != nil {
			a.update(func() {
				if !alive() {
					return
				}
				u.busy = false
				u.adding = false
				a.notice = locales.FilePickerFailed(err.Error())
			})
			return
		}
		if len(paths) == 0 {
			// No files chosen: the tasks already listed stay as they are.
			a.update(func() {
				if !alive() {
					return
				}
				u.busy = false
				u.adding = false
			})
			return
		}
		files := make([]uploadFile, len(paths))
		for i, path := range paths {
			files[i].path = path
			files[i].name = filepath.Base(path)
		}
		a.update(func() {
			if !alive() {
				return
			}
			u.batchStart = len(u.files)
			u.files = append(u.files, files...)
			u.total = len(files)
			u.done = 0
			u.open.Set(true)
		})
		var ids []string
		failed, trashed := 0, 0
		var firstErr error
		for i := range files {
			path := files[i].path
			a.update(func() {
				idx := u.batchStart + i
				if !alive() || !u.busy || idx >= len(u.files) {
					return
				}
				f := &u.files[idx]
				f.status = uploadSending
				f.sent = 0
				f.err = ""
			})
			assetID, duplicate, inTrash, err := uploadAsset(base, token, path, func(sent, total int64) {
				a.update(func() {
					idx := u.batchStart + i
					if !alive() || idx >= len(u.files) {
						return
					}
					f := &u.files[idx]
					if f.status != uploadSending {
						return
					}
					f.sent = sent
					if total > 0 {
						f.size = total
					}
				})
			})
			switch {
			case err != nil:
				failed++
				if firstErr == nil {
					firstErr = err
				}
			case inTrash:
				// The server holds the file already, in the trash, which
				// keeps it out of an album until it is restored.
				trashed++
			default:
				ids = append(ids, assetID)
			}
			done := i + 1
			a.update(func() {
				idx := u.batchStart + i
				if !alive() || !u.busy || idx >= len(u.files) {
					return
				}
				f := &u.files[idx]
				switch {
				case err != nil:
					f.status = uploadFailed
					f.err = err.Error()
				case inTrash:
					f.status = uploadTrashed
					f.sent = f.size
					f.err = locales.UploadInTrash()
				case duplicate:
					// The server held the file already: the album took
					// that copy, which was not uploaded again.
					f.status = uploadDuplicate
					f.sent = f.size
				default:
					f.status = uploadDone
					f.sent = f.size
				}
				u.done = done
			})
		}
		var res albumAddResult
		var addErr error
		if len(ids) > 0 {
			a.update(func() {
				if !alive() || !u.busy {
					return
				}
				u.adding = true
			})
			a.expectAlbumEcho(id)
			res, addErr = addAssetsToAlbum(base, token, id, ids)
		}
		notice := uploadNotice(name, len(ids), failed, trashed, res, addErr, firstErr)
		a.update(func() {
			if !alive() {
				return
			}
			if addErr != nil {
				a.forgetAlbumEcho(id)
			}
			u.busy = false
			u.adding = false
			u.summaryErr = failed > 0 || addErr != nil
			u.summaryWarn = !u.summaryErr && trashed > 0
			if !u.open.Peek() {
				a.notice = notice
			}
			if len(ids) > 0 && addErr == nil {
				a.refreshAlbums()
				// The uploads are in the album: show it.
				a.revealAlbum(al)
			}
		})
	}()
}

// uploadAsset sends the file at path to the server as an asset, and returns
// the ID it holds there. A file the server holds already comes back with
// the ID of that copy, duplicate telling that it did; inTrash tells that
// the copy is in the trash, which keeps it out of an album. progress, when
// not nil, hears how many of the file's bytes the request has read.
func uploadAsset(base, token, path string, progress func(sent, total int64)) (id string, duplicate, inTrash bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, false, errors.New(locales.ErrUploadRead(err.Error()))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", false, false, errors.New(locales.ErrUploadRead(err.Error()))
	}
	if info.IsDir() {
		return "", false, false, errors.New(locales.ErrUploadFolder())
	}
	client, err := immichClientTimeout(base, token, uploadTimeout)
	if err != nil {
		return "", false, false, err
	}
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		err := writeAssetForm(mw, f, info, progress)
		if closeErr := mw.Close(); err == nil {
			err = closeErr
		}
		pw.CloseWithError(err)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), uploadTimeout)
	defer cancel()
	resp, err := client.UploadAssetWithBodyWithResponse(ctx, nil, mw.FormDataContentType(), pr)
	if err != nil {
		return "", false, false, requestError(err)
	}
	switch code := resp.StatusCode(); code {
	case http.StatusOK, http.StatusCreated:
		var id string
		var status immichapi.AssetMediaStatus
		switch {
		case resp.JSON201 != nil:
			id, status = resp.JSON201.Id.String(), resp.JSON201.Status
		case resp.JSON200 != nil:
			id, status = resp.JSON200.Id.String(), resp.JSON200.Status
		}
		if id == "" {
			return "", false, false, errors.New(locales.ErrUploadNoAssetID())
		}
		if status == immichapi.AssetMediaStatusDuplicate {
			return id, true, assetInTrash(client, id), nil
		}
		return id, false, false, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", false, false, errSessionExpired
	case http.StatusRequestEntityTooLarge:
		return "", false, false, errors.New(locales.ErrUploadTooLarge())
	default:
		return "", false, false, errors.New(locales.ErrServerStatus(resp.Status()))
	}
}

// assetInTrash tells whether the asset a duplicate upload matched is in the
// trash. Immich refuses to add a trashed asset to an album, although the
// upload itself comes back with that asset's ID as a duplicate; a lookup
// that fails leaves the file to the album's own answer.
func assetInTrash(client *immichapi.ClientWithResponses, id string) bool {
	assetID, err := uuid.Parse(id)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	resp, err := client.GetAssetInfoWithResponse(ctx, assetID, &immichapi.GetAssetInfoParams{})
	if err != nil || resp.JSON200 == nil {
		return false
	}
	return resp.JSON200.IsTrashed
}

// writeAssetForm fills the multipart form of an upload: the dates and the
// name Immich keeps of the file, and the file itself.
func writeAssetForm(mw *multipart.Writer, f *os.File, info os.FileInfo, progress func(sent, total int64)) error {
	created := info.ModTime().UTC().Format(time.RFC3339Nano)
	for _, field := range [][2]string{
		{"fileCreatedAt", created},
		{"fileModifiedAt", created},
		{"filename", info.Name()},
	} {
		if err := mw.WriteField(field[0], field[1]); err != nil {
			return err
		}
	}
	part, err := mw.CreateFormFile("assetData", info.Name())
	if err != nil {
		return err
	}
	_, err = io.Copy(part, &uploadProgressReader{
		r: f, total: info.Size(), report: progress,
	})
	return err
}

// uploadProgressStep is how often a file tells how far it came while its
// multipart body is read.
const uploadProgressStep = 100 * time.Millisecond

// uploadProgressReader counts the bytes of a file as the multipart body
// reads them, telling now and then how far it came.
type uploadProgressReader struct {
	r      io.Reader
	total  int64
	sent   int64
	last   time.Time
	report func(sent, total int64)
}

func (r *uploadProgressReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.sent += int64(n)
		now := time.Now()
		done := r.total > 0 && r.sent >= r.total
		if r.report != nil && (done || now.Sub(r.last) >= uploadProgressStep) {
			r.last = now
			r.report(r.sent, r.total)
		}
	}
	return n, err
}

// uploadNotice words what an upload did: how many files went up, how many
// did not, how many were already in the trash, and what adding the uploaded
// ones to the album did.
func uploadNotice(name string, uploaded, failed, trashed int, res albumAddResult, addErr, firstErr error) string {
	if uploaded == 0 {
		switch {
		case firstErr != nil:
			notice := locales.UploadFailedDetail(firstErr.Error())
			if trashed > 0 {
				notice += locales.UploadInTrashSuffix(trashed)
			}
			return notice
		case trashed > 0:
			return locales.UploadInTrashCount(trashed)
		default:
			return locales.UploadFailedNone()
		}
	}
	if addErr != nil {
		notice := locales.UploadAddFailed(uploaded, addErr.Error())
		if failed > 0 {
			notice += locales.UploadFailedCountSuffix(failed)
		}
		if trashed > 0 {
			notice += locales.UploadInTrashSuffix(trashed)
		}
		return notice
	}
	notice := albumAddNotice(name, res, uploaded)
	if failed > 0 {
		notice += locales.UploadFailedCountSuffix(failed)
	}
	if trashed > 0 {
		notice += locales.UploadInTrashNotAddedSuffix(trashed)
	}
	return notice
}
