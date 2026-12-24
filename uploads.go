package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sync"
	"time"
)

const (
	uploadLifetime = 15 * time.Minute
	// maxUploadsHeld limits the memory used by files waiting to be sent.
	maxUploadsHeld = 2 * maxUploadBytes
	maxUploadLinks = 100
)

type uploadState int

const (
	uploadWaiting uploadState = iota
	uploadReceiving
	uploadStored
)

type upload struct {
	state    uploadState
	reserved int64
	data     []byte
	filename string
	mime     string
	sent     bool
}

// uploads holds files that clients send over plain HTTP for a later send_file
// call. A file on the client's computer can't be fetched from here, and passing
// it as base64 makes the model write out every byte. Files stay in memory only,
// so decrypted attachments never reach the disk. The zero value is ready to use.
type uploads struct {
	mu    sync.Mutex
	files map[string]*upload
	held  int64
}

// create returns the ID of a new upload link. The ID is random and is the only
// permission needed to store one file; it can't be used to read anything.
func (u *uploads) create() (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.files) >= maxUploadLinks {
		return "", errors.New("too many open upload links; wait a few minutes for older ones to expire")
	}
	if u.files == nil {
		u.files = map[string]*upload{}
	}
	id := randomToken()
	u.files[id] = &upload{}
	time.AfterFunc(uploadLifetime, func() { u.remove(id) })
	return id, nil
}

func (u *uploads) remove(id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if f := u.files[id]; f != nil {
		u.held -= f.reserved
		delete(u.files, id)
	}
}

// begin reserves space for a file of the given size.
func (u *uploads) begin(id string, size int64) (status int, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	f := u.files[id]
	switch {
	case f == nil:
		return http.StatusNotFound, errors.New("this upload link doesn't exist or has expired")
	case f.state != uploadWaiting:
		return http.StatusConflict, errors.New("this upload link has already been used")
	}
	// Files that were already sent are only kept in case they go to another room.
	for other, old := range u.files {
		if u.held+size <= maxUploadsHeld {
			break
		}
		if old.sent {
			u.held -= old.reserved
			delete(u.files, other)
		}
	}
	if u.held+size > maxUploadsHeld {
		return http.StatusServiceUnavailable, errors.New("too many files are waiting to be sent; send them or try again in a few minutes")
	}
	f.state, f.reserved = uploadReceiving, size
	u.held += size
	return 0, nil
}

// finish stores the received file. With an error, the link can be used again.
func (u *uploads) finish(id string, data []byte, filename, mime string, err error) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	f := u.files[id]
	if f == nil { // expired in the meantime
		return false
	}
	if err != nil {
		u.held -= f.reserved
		f.state, f.reserved = uploadWaiting, 0
		return true
	}
	f.state, f.data, f.filename, f.mime = uploadStored, data, filename, mime
	return true
}

// get returns a stored file. The caller must not change data.
func (u *uploads) get(id string) (data []byte, filename, mime string, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	f := u.files[id]
	switch {
	case f == nil:
		return nil, "", "", errors.New("unknown or expired upload_id; create a new one with create_upload")
	case f.state != uploadStored:
		return nil, "", "", errors.New("no file has been uploaded for this upload_id yet; PUT it to the upload link first")
	}
	return f.data, f.filename, f.mime, nil
}

func (u *uploads) markSent(id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if f := u.files[id]; f != nil {
		f.sent = true
	}
}

// Register adds the upload endpoint. It has no other authentication than the
// random ID, so clients that don't know the MCP token can use it too.
func (u *uploads) Register(mux *http.ServeMux) {
	mux.HandleFunc("PUT /upload/{id}", u.handle)
	mux.HandleFunc("PUT /upload/{id}/{filename...}", u.handle)
}

func (u *uploads) handle(w http.ResponseWriter, r *http.Request) {
	size := r.ContentLength
	switch {
	case size < 0:
		http.Error(w, "Content-Length is required", http.StatusLengthRequired)
		return
	case size == 0:
		http.Error(w, "the file is empty", http.StatusBadRequest)
		return
	case size > maxUploadBytes:
		http.Error(w, fmt.Sprintf("file larger than %d bytes", maxUploadBytes), http.StatusRequestEntityTooLarge)
		return
	}
	id := r.PathValue("id")
	if status, err := u.begin(id, size); err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	// A stalled upload must not keep its reserved space for longer than the link lives.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(uploadLifetime))
	data := make([]byte, size)
	_, err := io.ReadFull(r.Body, data)
	filename := ""
	if name := r.PathValue("filename"); name != "" {
		filename = path.Base(name)
	}
	stored := u.finish(id, data, filename, r.Header.Get("Content-Type"), err)
	switch {
	case err != nil:
		http.Error(w, "the upload was interrupted; try again", http.StatusBadRequest)
	case !stored:
		http.Error(w, "this upload link has expired", http.StatusNotFound)
	default:
		writeJSON(w, http.StatusCreated, map[string]any{"upload_id": id, "filename": filename, "size": size})
	}
}
