// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/checksum"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// uploadLife is how long a jar sent is kept.
const uploadLife = time.Hour

// uploads is the zone of the jars sent, each called by its SHA-512.
func (d *daemon) uploads() string { return filepath.Join(d.restoreWork(), "uploads") }

func (d *daemon) uploadPath(sha string) string { return filepath.Join(d.uploads(), sha+".jar") }

// UploadMod keeps the jar of body to be added as name, if it is whole and of the server's
// loader. The oldest beyond mods.MaxUploads go.
func (d *daemon) UploadMod(ctx context.Context, user, name string, body io.Reader, size int64) (api.ModUpload, error) {
	m, l, err := d.moddable()
	if err != nil {
		return api.ModUpload{}, err
	}
	if err := d.notChanging(); err != nil {
		return api.ModUpload{}, err
	}
	if !mods.SafeName(name) {
		return api.ModUpload{}, api.Fail(http.StatusBadRequest, "mods.upload_bad_name", logs.Sanitize(name))
	}
	if size > mods.MaxJarSize {
		return api.ModUpload{}, api.Fail(http.StatusRequestEntityTooLarge, "api.too_large")
	}
	d.sweepUploads("")
	j, err := d.receive(body, size)
	if err != nil {
		return api.ModUpload{}, err
	}
	j.File = name
	if err := uploadable(m, j); err != nil {
		d.dropUpload(j.SHA512)
		return api.ModUpload{}, err
	}
	d.sweepUploads(j.SHA512)
	up := api.ModUpload{File: name, SHA512: j.SHA512, Name: mods.Clean(j.Label(), mods.MaxTitle), Own: true}
	if !mods.ForGame(j.Meta.Games, m.GameVersion, m.Loader == "paper") {
		up.OtherGame = mods.Clean(j.Meta.Games, mods.MaxNumber)
	}
	jars, _, err := d.modJars(l)
	if err != nil {
		return api.ModUpload{}, err
	}
	up.Replaces = replaced(jars, j)
	known, err := d.o.modrinth.Identify(ctx, []string{j.SHA512})
	if v, ok := known[j.SHA512]; ok && fromModrinth(v, m, j.SHA512) {
		up.Project, up.Version, up.Own = v.Project, v.ID, false
	}
	up.Offline = err != nil
	d.log.Printf("%s sent %s as %s", user, up.Name, up.File)
	return up, nil
}

// uploadable fails unless j, a jar sent, is whole and of the loader of m.
func uploadable(m instance.Manifest, j mods.Jar) error {
	switch {
	case j.SHA512 == "" || j.Meta.Loader == "":
		return api.Fail(http.StatusUnprocessableEntity, "mods.upload_not_jar")
	case j.Meta.Loader != m.Loader:
		return api.Fail(http.StatusUnprocessableEntity, "mods.upload_other_loader", kindOf(j.Meta.Loader), loaderTitle(j.Meta.Loader), loaderTitle(m.Loader))
	case j.Meta.Partial:
		return api.Fail(http.StatusUnprocessableEntity, "mods.unreadable_new", mods.Clean(j.Label(), mods.MaxTitle))
	}
	return nil
}

func kindOf(loader string) string {
	if loader == "paper" {
		return "plugin"
	}
	return "mod"
}

func loaderTitle(loader string) string {
	return map[string]string{"fabric": "Fabric", "paper": "Paper"}[loader]
}

// fromModrinth reports whether v, the version of the jar sent with the hash sha, can be added
// from Modrinth to the server of m with that very jar.
func fromModrinth(v mods.Version, m instance.Manifest, sha string) bool {
	f, ok := v.Primary()
	return ok && f.SHA512 == sha && !v.BadFile && mods.ValidID(v.Project) && mods.ValidID(v.ID) && mods.Offered(v, m.Loader, m.GameVersion)
}

// replaced is the jar of jars that up would replace, the one with its id, an active one first.
func replaced(jars []mods.Jar, up mods.Jar) string {
	var file string
	for _, j := range jars {
		if up.Meta.ID != "" && j.Meta.ID == up.Meta.ID && (file == "" || !j.Disabled) {
			file = j.File
		}
	}
	return file
}

// receive writes body in the zone as its SHA-512, and reads it there: at most size bytes,
// or mods.MaxJarSize if size is -1. Nothing is left if it fails.
func (d *daemon) receive(body io.Reader, size int64) (mods.Jar, error) {
	zone, err := d.uploadZone()
	if err != nil {
		return mods.Jar{}, err
	}
	most := size
	if most < 0 {
		most = mods.MaxJarSize
	}
	var offer *backup.Store
	if store, err := d.backups(); err == nil && sameDisk(store.Dir, d.p.ServerDir) {
		offer = &store
	}
	guard, err := d.room("mods.no_space", d.p.ServerDir, most, offer)
	if err != nil {
		return mods.Jar{}, err
	}
	f, err := os.CreateTemp(zone, ".upload-*")
	if err != nil {
		return mods.Jar{}, cannotUse(zone, err)
	}
	renamed := false
	defer func() {
		if !renamed {
			os.Remove(f.Name())
		}
	}()
	h := sha512.New()
	in := &reading{r: io.LimitReader(body, most+1)}
	n, err := io.Copy(guard.wrap(io.MultiWriter(f, h)), in)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	switch {
	case in.err != nil, err == nil && size >= 0 && n < size:
		return mods.Jar{}, api.Fail(http.StatusBadRequest, "mods.upload_cut")
	case err != nil:
		if low, ok := errors.AsType[*lowSpace](err); ok {
			return mods.Jar{}, low
		}
		return mods.Jar{}, cannotUse(f.Name(), err)
	case n > most:
		return mods.Jar{}, api.Fail(http.StatusRequestEntityTooLarge, "api.too_large")
	}
	sum := hex.EncodeToString(h.Sum(nil))
	path := d.uploadPath(sum)
	d.uploadMu.Lock()
	err = os.Rename(f.Name(), path)
	renamed = err == nil
	if renamed {
		err = fsutil.SyncDir(zone)
	}
	d.uploadMu.Unlock()
	if err != nil {
		return mods.Jar{}, cannotUse(path, err)
	}
	j := mods.ReadJar(path)
	if j.SHA512 != sum { // it is not the file written
		d.dropUpload(sum)
		return mods.Jar{}, api.Fail(http.StatusUnprocessableEntity, "mods.upload_not_jar")
	}
	return j, nil
}

// reading keeps the error of r, which is the sender's, not the disk's.
type reading struct {
	r   io.Reader
	err error
}

func (r *reading) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

// uploadZone makes the zone of the jars sent, which only the service reads, and fails if it is
// not a folder.
func (d *daemon) uploadZone() (string, error) {
	zone := d.uploads()
	if err := os.MkdirAll(d.restoreWork(), 0o750); err != nil {
		return "", cannotUse(d.restoreWork(), err)
	}
	if err := os.Mkdir(zone, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", cannotUse(zone, err)
	}
	if info, err := os.Lstat(zone); err != nil || !info.IsDir() {
		return "", cannotUse(zone, cmp.Or(err, error(syscall.ENOTDIR)))
	}
	return zone, nil
}

// sweepUploads removes from the zone what is older than uploadLife and the oldest jars beyond
// mods.MaxUploads, never the one with the hash keep.
func (d *daemon) sweepUploads(keep string) {
	d.uploadMu.Lock()
	defer d.uploadMu.Unlock()
	entries, err := os.ReadDir(d.uploads())
	if err != nil {
		return
	}
	var jars []fs.FileInfo
	for _, e := range entries {
		info, err := e.Info()
		switch {
		case err != nil:
		case d.o.now().Sub(info.ModTime()) > uploadLife:
			d.removeUpload(e.Name())
		case e.Type().IsRegular() && e.Name() != keep+".jar" && isUpload(e.Name()):
			jars = append(jars, info)
		}
	}
	slices.SortFunc(jars, func(a, b fs.FileInfo) int { return b.ModTime().Compare(a.ModTime()) })
	room := mods.MaxUploads
	if keep != "" {
		room--
	}
	for _, info := range jars[min(room, len(jars)):] {
		d.removeUpload(info.Name())
	}
}

func isUpload(name string) bool {
	sha, ok := strings.CutSuffix(name, ".jar")
	return ok && checksum.Valid("sha512", sha)
}

// removeUpload removes name from the zone, with uploadMu held.
func (d *daemon) removeUpload(name string) {
	path := filepath.Join(d.uploads(), name)
	if err := os.RemoveAll(path); err != nil {
		d.log.Printf("cannot remove a jar that was sent: %s", english(cannotUse(path, err)))
	}
}

// dropUpload removes the jar sent with the hash sha.
func (d *daemon) dropUpload(sha string) {
	if !checksum.Valid("sha512", sha) {
		return
	}
	d.uploadMu.Lock()
	defer d.uploadMu.Unlock()
	d.removeUpload(sha + ".jar")
}

// dropUploads removes the jars sent that updates put in place.
func (d *daemon) dropUploads(updates []mods.Update) {
	for _, u := range updates {
		d.dropUpload(u.To.SHA512)
	}
}

// linkUpload links the jar sent with the hash sha at dest, the new jar of a change; false if
// there is none, whole.
func (d *daemon) linkUpload(sha, dest string) bool {
	if !checksum.Valid("sha512", sha) {
		return false
	}
	d.uploadMu.Lock()
	src := d.uploadPath(sha)
	info, err := os.Lstat(src)
	if err == nil && info.Mode().IsRegular() {
		err = os.Link(src, dest)
	} else if err == nil {
		err = fs.ErrInvalid
	}
	d.uploadMu.Unlock()
	if err != nil {
		return false
	}
	if mods.ReadJar(dest).SHA512 != sha {
		os.Remove(dest)
		return false
	}
	return true
}

// uploadsOf are the jars sent, still kept and of the server of m, that the adds of changes
// name, as they would be named, by SHA-512.
func (d *daemon) uploadsOf(m instance.Manifest, changes []state.ModChange) map[string]mods.Jar {
	out := map[string]mods.Jar{}
	for _, c := range changes {
		if mods.Action(c.Action) != mods.ActionAdd || c.Project != "" || !mods.SafeName(c.File) || !checksum.Valid("sha512", c.SHA512) {
			continue
		}
		j := mods.ReadJar(d.uploadPath(c.SHA512))
		if j.SHA512 == c.SHA512 && uploadable(m, j) == nil {
			j.File = c.File
			out[c.SHA512] = j
		}
	}
	return out
}
