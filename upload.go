package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// uploadTimeout is how long one file may take to reach the server: an
// original of a video outlasts a check by far.
const uploadTimeout = 30 * time.Minute

// beginAlbumUpload asks for files on disk, uploads them to the server, and
// adds what went up to the album. The dialog of the files shows each one's
// progress; the uploads run off the UI thread and publish through app.update.
func (a *app) beginAlbumUpload(al *album) {
	u := &a.main.upload
	if u.busy || a.login.user == nil || a.login.user.Token == "" {
		return
	}
	u.busy = true
	u.open = false
	a.uploadSeq++
	u.seq = a.uploadSeq
	seq := u.seq
	u.album = al.Name
	u.total, u.done = 0, 0
	u.files = nil
	u.list = ui.ListState{}
	u.adding = false
	u.summary, u.summaryErr = "", false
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
			Title:       "上传到「" + name + "」",
			ButtonLabel: "上传",
			Filters: []mygo.FileFilter{
				{Name: "照片与视频", MIMETypes: []string{"image/*", "video/*"}},
			},
			Multiple: true,
		})
		if err != nil {
			a.update(func() {
				if !alive() {
					return
				}
				a.main.upload = albumUpload{seq: seq}
				a.notice = "无法打开文件选择器：" + err.Error()
			})
			return
		}
		if len(paths) == 0 {
			a.update(func() {
				if !alive() {
					return
				}
				a.main.upload = albumUpload{seq: seq}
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
			u.files = files
			u.total = len(files)
			u.done = 0
			u.open = true
		})
		var ids []string
		failed := 0
		var firstErr error
		for i := range files {
			path := files[i].path
			a.update(func() {
				if !alive() || !u.busy || i >= len(u.files) {
					return
				}
				f := &u.files[i]
				f.status = uploadSending
				f.sent = 0
				f.err = ""
			})
			assetID, err := uploadAsset(base, token, path, func(sent, total int64) {
				a.update(func() {
					if !alive() || i >= len(u.files) {
						return
					}
					f := &u.files[i]
					if f.status != uploadSending {
						return
					}
					f.sent = sent
					if total > 0 {
						f.size = total
					}
				})
			})
			if err != nil {
				failed++
				if firstErr == nil {
					firstErr = err
				}
			} else {
				ids = append(ids, assetID)
			}
			done := i + 1
			a.update(func() {
				if !alive() || !u.busy || i >= len(u.files) {
					return
				}
				f := &u.files[i]
				if err != nil {
					f.status = uploadFailed
					f.err = err.Error()
				} else {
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
		notice := uploadNotice(name, len(ids), failed, res, addErr, firstErr)
		a.update(func() {
			if !alive() {
				return
			}
			if addErr != nil {
				a.forgetAlbumEcho(id)
			}
			u.busy = false
			u.adding = false
			u.summary = notice
			u.summaryErr = failed > 0 || addErr != nil
			if !u.open {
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
// the ID of that copy. progress, when not nil, hears how many of the file's
// bytes the request has read.
func uploadAsset(base, token, path string, progress func(sent, total int64)) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("无法读取文件：%v", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("无法读取文件：%v", err)
	}
	if info.IsDir() {
		return "", errors.New("不能上传文件夹")
	}
	client, err := immichClientTimeout(base, token, uploadTimeout)
	if err != nil {
		return "", err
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
		return "", requestError(err)
	}
	switch code := resp.StatusCode(); code {
	case http.StatusOK, http.StatusCreated:
		var id string
		switch {
		case resp.JSON201 != nil:
			id = resp.JSON201.Id.String()
		case resp.JSON200 != nil:
			id = resp.JSON200.Id.String()
		}
		if id == "" {
			return "", errors.New("服务器没有返回资源编号")
		}
		return id, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", errSessionExpired
	case http.StatusRequestEntityTooLarge:
		return "", errors.New("文件太大，服务器拒绝了上传")
	default:
		return "", fmt.Errorf("服务器返回了 %s", resp.Status())
	}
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
// did not, and what adding the uploaded ones to the album did.
func uploadNotice(name string, uploaded, failed int, res albumAddResult, addErr, firstErr error) string {
	if uploaded == 0 {
		if firstErr != nil {
			return "上传失败：" + firstErr.Error()
		}
		return "没有文件上传成功"
	}
	if addErr != nil {
		notice := fmt.Sprintf("已上传 %d 项，但添加到相册失败：%v", uploaded, addErr)
		if failed > 0 {
			notice += fmt.Sprintf("；%d 项上传失败", failed)
		}
		return notice
	}
	notice := albumAddNotice(name, res, uploaded)
	if failed > 0 {
		notice += fmt.Sprintf("；%d 项上传失败", failed)
	}
	return notice
}
