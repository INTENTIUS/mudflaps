package docker

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/intentius/mudflaps/internal/backend"
	"github.com/intentius/mudflaps/internal/clock"
	"github.com/intentius/mudflaps/internal/flaps"
)

var _ backend.Snapshotter = (*Backend)(nil)

// LabelHelper marks the short-lived containers that copy a volume's data in
// or out. They are created, never started, and removed when done.
const LabelHelper = "mudflaps.helper"

// helperMountPoint is where a helper container mounts the volume.
const helperMountPoint = "/.mudflaps-volume"

// snapshots holds the data of the volume snapshots the backend took: one tar
// archive per snapshot under <data root>/snapshots/<app>/, as the archive API
// returns the volume's root directory.
type snapshots struct {
	mu    sync.Mutex
	files map[string]*snapshotFile // by snapshot ID
	// images is the image of the last machine booted on each volume, by
	// app/volume ID: the image helpers run, since it is surely present.
	images map[string]string
}

type snapshotFile struct {
	app   string
	path  string
	image string // the image its helper ran, to restore it with
	timer clock.Timer
}

// SnapshotVolume copies the volume's data through a helper container that
// mounts it read-only — so whether a machine runs on it does not matter —
// into a tar archive. The size is that of the files in it; the digest, the
// archive's SHA-256. The archive is dropped at expiresAt.
func (b *Backend) SnapshotVolume(ctx context.Context, app string, v flaps.Volume, snapshotID string, expiresAt time.Time) (int64, string, error) {
	if _, err := b.inspectVolume(ctx, app, v.ID); err != nil {
		return 0, "", fmt.Errorf("volume %s: %w", v.ID, err)
	}
	image, err := b.helperImage(ctx, b.volumeImage(app, v.ID))
	if err != nil {
		return 0, "", err
	}
	dir, err := pathInside(filepath.Join(b.dataRoot, "snapshots"), app)
	if err != nil {
		return 0, "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, "", err
	}
	path := filepath.Join(dir, snapshotID+".tar")
	var size int64
	var digest string
	err = b.withHelper(ctx, app, v.ID, image, true, func(cid string) error {
		archive, err := b.client.ArchiveFromContainer(ctx, cid, helperMountPoint)
		if err != nil {
			return err
		}
		defer func() { _ = archive.Close() }()
		size, digest, err = writeSnapshot(path, archive)
		return err
	})
	if err != nil {
		return 0, "", fmt.Errorf("snapshot of volume %s: %w", v.ID, err)
	}
	b.keepSnapshot(snapshotID, &snapshotFile{app: app, path: path, image: image}, expiresAt)
	return size, digest, nil
}

// RestoreVolume extracts a snapshot's archive into the volume through a
// helper container, keeping the files' owners and modes.
func (b *Backend) RestoreVolume(ctx context.Context, app string, v flaps.Volume, snapshotID string) error {
	b.snaps.mu.Lock()
	snap, ok := b.snaps.files[snapshotID]
	b.snaps.mu.Unlock()
	if !ok || snap.app != app {
		return fmt.Errorf("snapshot %s: its data is gone", snapshotID)
	}
	image, err := b.helperImage(ctx, snap.image)
	if err != nil {
		return err
	}
	archive, err := os.Open(snap.path)
	if err != nil {
		return fmt.Errorf("snapshot %s: %w", snapshotID, err)
	}
	defer func() { _ = archive.Close() }()
	err = b.withHelper(ctx, app, v.ID, image, false, func(cid string) error {
		return b.client.CopyToContainer(ctx, cid, "/", archive)
	})
	if err != nil {
		return fmt.Errorf("restore of snapshot %s into volume %s: %w", snapshotID, v.ID, err)
	}
	b.noteVolumeImage(app, v.ID, image)
	return nil
}

// writeSnapshot stores a volume's archive at path and returns the size of the
// files in it and the archive's digest.
func writeSnapshot(path string, archive io.Reader) (size int64, digest string, err error) {
	partial := path + ".partial"
	f, err := os.OpenFile(partial, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, "", err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(partial)
		}
	}()
	h := sha256.New()
	in := io.TeeReader(archive, io.MultiWriter(f, h))
	tr := tar.NewReader(in)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, "", fmt.Errorf("reading the volume's archive: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg {
			size += hdr.Size
		}
	}
	// What follows the end-of-archive marker is part of what was stored.
	if _, err := io.Copy(io.Discard, in); err != nil {
		return 0, "", err
	}
	if err := f.Close(); err != nil {
		return 0, "", err
	}
	if err := os.Rename(partial, path); err != nil {
		return 0, "", err
	}
	return size, "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// withHelper creates a helper container that mounts the volume at
// helperMountPoint (read-only or not; never filled from the image), runs fn
// with its ID, and removes it. The container is never started: the archive
// API works on created containers.
func (b *Backend) withHelper(ctx context.Context, app, volumeID, image string, readOnly bool, fn func(cid string) error) error {
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	name := b.cfg.Prefix + app + "-" + volumeID + "-helper-" + hex.EncodeToString(suffix[:])
	spec := ContainerSpec{
		Image:      image,
		Entrypoint: []string{"/mudflaps-helper"}, // never run; the daemon wants a command
		Labels:     b.labels(LabelApp, app, LabelVolume, volumeID, LabelHelper, "volume"),
		HostConfig: HostConfig{
			NetworkMode:   "none",
			RestartPolicy: RestartPolicy{Name: "no"},
			Mounts: []Mount{{Type: "volume", Source: b.volumeName(app, volumeID), Target: helperMountPoint,
				ReadOnly: readOnly, VolumeOptions: &VolumeOptions{NoCopy: true}}},
		},
	}
	cid, err := b.createContainer(ctx, app, []string{volumeID}, name, spec)
	if err != nil {
		return fmt.Errorf("helper container: %w", err)
	}
	defer func() {
		if err := b.removeContainer(context.WithoutCancel(ctx), cid); err != nil {
			b.log.Warn("docker: removing a helper container failed", "container", name, "err", err)
		}
	}()
	return fn(cid)
}

// helperImage picks the image a helper container runs, among those already
// on the daemon (it never pulls): the image of the volume's last machine,
// else HelperImage.
func (b *Backend) helperImage(ctx context.Context, machineImage string) (string, error) {
	for _, ref := range []string{machineImage, b.cfg.HelperImage} {
		if ref == "" {
			continue
		}
		ok, err := b.client.ImageExists(ctx, ref)
		if err != nil {
			return "", err
		}
		if ok {
			return ref, nil
		}
	}
	var why []string
	if machineImage == "" {
		why = append(why, "no machine has run on this volume")
	} else {
		why = append(why, "the image of its last machine, "+machineImage+", is gone")
	}
	if b.cfg.HelperImage == "" {
		why = append(why, "MUDFLAPS_DOCKER_HELPER_IMAGE is not set")
	} else {
		why = append(why, "MUDFLAPS_DOCKER_HELPER_IMAGE ("+b.cfg.HelperImage+") is not on the daemon")
	}
	return "", errors.New("no image to copy the volume's data with: " + strings.Join(why, ", and ") +
		"; mudflaps pulls no image for this, so set MUDFLAPS_DOCKER_HELPER_IMAGE to one present locally")
}

// noteVolumeImage remembers the image of a machine booted on the volume.
func (b *Backend) noteVolumeImage(app, volumeID, image string) {
	b.snaps.mu.Lock()
	defer b.snaps.mu.Unlock()
	b.snaps.images[app+"/"+volumeID] = image
}

func (b *Backend) volumeImage(app, volumeID string) string {
	b.snaps.mu.Lock()
	defer b.snaps.mu.Unlock()
	return b.snaps.images[app+"/"+volumeID]
}

// keepSnapshot records a snapshot's archive and drops it at expiresAt.
func (b *Backend) keepSnapshot(id string, snap *snapshotFile, expiresAt time.Time) {
	b.snaps.mu.Lock()
	b.snaps.files[id] = snap
	b.snaps.mu.Unlock()
	timer := b.clk.AfterFunc(expiresAt.Sub(b.clk.Now()), func() { b.dropSnapshot(id) })
	b.snaps.mu.Lock()
	snap.timer = timer
	b.snaps.mu.Unlock()
}

// dropSnapshot removes a snapshot's archive.
func (b *Backend) dropSnapshot(id string) {
	b.snaps.mu.Lock()
	snap, ok := b.snaps.files[id]
	delete(b.snaps.files, id)
	b.snaps.mu.Unlock()
	if ok {
		_ = os.Remove(snap.path)
	}
}

// forgetApp drops what the backend keeps for an app's volumes: the snapshots'
// archives and the volumes' images.
func (b *Backend) forgetApp(app string) {
	b.snaps.mu.Lock()
	for id, snap := range b.snaps.files {
		if snap.app == app {
			if snap.timer != nil {
				snap.timer.Stop()
			}
			delete(b.snaps.files, id)
		}
	}
	for key := range b.snaps.images {
		if owner, _, _ := strings.Cut(key, "/"); owner == app {
			delete(b.snaps.images, key)
		}
	}
	b.snaps.mu.Unlock()
	if dir, err := pathInside(filepath.Join(b.dataRoot, "snapshots"), app); err == nil {
		_ = os.RemoveAll(dir)
	}
}

// forgetSnapshots stops every expiry timer; Close then removes the archives
// with the data root.
func (b *Backend) forgetSnapshots() {
	b.snaps.mu.Lock()
	defer b.snaps.mu.Unlock()
	for id, snap := range b.snaps.files {
		if snap.timer != nil {
			snap.timer.Stop()
		}
		delete(b.snaps.files, id)
	}
}
