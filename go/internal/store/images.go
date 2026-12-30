package store

import (
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/kiongahq/platform/pkg/api"
)

// ImageKind is the document kind that stores images with their build
// history, keyed by api.ImageID. One document per image makes "one build at a
// time" a decision under one row lock.
const ImageKind = "image"

var (
	// ErrImageBuildActive refuses a second build while one is unfinished.
	ErrImageBuildActive = errors.New("a build of this image is already waiting or running")
	// ErrImageDeleting refuses to build an image that is being deleted.
	ErrImageDeleting = errors.New("this image is being deleted")
	// ErrImageBuildLost refuses a build that arrived after it was given up.
	ErrImageBuildLost = errors.New("the build arrived after it was given up")
	// ErrImageBuildFinished refuses to cancel a build that has a result.
	ErrImageBuildFinished = errors.New("the build has already finished")
)

// Images lists every recorded image, newest first.
func Images(docs Documents) []api.Image {
	return ListDocs[api.Image](docs, ImageKind)
}

// GetImage returns one image or ErrNotFound.
func GetImage(docs Documents, id string) (api.Image, error) {
	return GetDoc[api.Image](docs, ImageKind, id)
}

// SaveImage creates (create=true) or replaces what an image builds, from a
// normalized request. Its history stays; an image never moves between
// projects or changes its name.
func SaveImage(docs Documents, req api.ImageRequest, create bool, actor string) (api.Image, error) {
	action := "image.updated"
	if create {
		action = "image.created"
	}
	id := api.ImageID(req.ProjectID, req.Name)
	return UpdateDoc(docs, ImageKind, id, func(current api.Image, exists bool) (api.Image, error) {
		if create && exists {
			return current, ErrConflict
		}
		if !create && !exists {
			return current, ErrNotFound
		}
		now := time.Now().UTC()
		if !exists {
			current = api.Image{ID: id, Name: req.Name, ProjectID: req.ProjectID, CreatedBy: actor, CreatedAt: now}
		} else if current.ProjectID != req.ProjectID || current.Name != req.Name {
			return current, ErrConflict
		}
		current.Description, current.Source, current.InlineDockerfile = req.Description, req.Source, req.InlineDockerfile
		current.BuildArgs, current.GitSecretRef = req.BuildArgs, req.GitSecretRef
		current.UpdatedBy, current.UpdatedAt = actor, now
		return current, nil
	}, action, actor)
}

// StartImageBuild adds a pending build named buildID and returns the image as
// it is to be built. Two starts at once give one build and one
// ErrImageBuildActive.
func StartImageBuild(docs Documents, id, buildID, actor string) (api.Image, error) {
	return UpdateDoc(docs, ImageKind, id, func(current api.Image, exists bool) (api.Image, error) {
		if !exists {
			return current, ErrNotFound
		}
		if current.Deleting {
			return current, ErrImageDeleting
		}
		if slices.ContainsFunc(current.Builds, func(build api.ImageBuild) bool { return !build.Finished() }) {
			return current, ErrImageBuildActive
		}
		current.BuildCount++
		build := api.ImageBuild{ID: buildID, Number: current.BuildCount, Status: api.ImageBuildPending, Source: current.Source, GitSecretRef: current.GitSecretRef, StartedBy: actor, CreatedAt: time.Now().UTC()}
		current.Builds = append([]api.ImageBuild{build}, current.Builds...)
		if len(current.Builds) > api.MaxImageBuildHistory {
			current.Builds = current.Builds[:api.MaxImageBuildHistory]
		}
		return current, nil
	}, "image.build_started", actor)
}

// ConfirmImageBuild tells whether the build that a start created is still
// wanted, and records with arrived that Kubernetes has it. That and giving a
// build up are decided under one lock, so only one of them happens. It is
// ErrNotFound when the image or its record of the build is gone or going.
func ConfirmImageBuild(docs Documents, id, buildID string, arrived bool) (api.ImageBuild, error) {
	var confirmed api.ImageBuild
	_, err := UpdateDoc(docs, ImageKind, id, func(current api.Image, exists bool) (api.Image, error) {
		index := slices.IndexFunc(current.Builds, func(build api.ImageBuild) bool { return build.ID == buildID })
		if !exists || current.Deleting || index < 0 {
			return current, ErrNotFound
		}
		build := &current.Builds[index]
		if build.Lost() {
			return current, ErrImageBuildLost
		}
		known := build.Arrived || !arrived
		build.Arrived = build.Arrived || arrived
		confirmed = *build
		if known {
			return current, ErrSkipWrite
		}
		return current, nil
	}, "", "")
	return confirmed, err
}

// RequestImageBuildCancel records who asked for a build to stop. The build is
// cancelled once the operator says so.
func RequestImageBuildCancel(docs Documents, id, buildID, actor string) (api.Image, error) {
	return UpdateDoc(docs, ImageKind, id, func(current api.Image, exists bool) (api.Image, error) {
		index := slices.IndexFunc(current.Builds, func(build api.ImageBuild) bool { return build.ID == buildID })
		if !exists || index < 0 {
			return current, ErrNotFound
		}
		if current.Builds[index].Finished() {
			return current, ErrImageBuildFinished
		}
		if current.Builds[index].CancelRequested {
			return current, ErrSkipWrite
		}
		current.Builds[index].CancelRequested = true
		return current, nil
	}, "image.build_cancel_requested", actor)
}

// RecordImageBuilds stores build states read back from the cluster, without
// an audit record: it is bookkeeping, not a user change. A finished build
// never changes again, whatever a slower reader brings. One that arrived is not
// changed by a reader who did not know that and has not seen it.
func RecordImageBuilds(docs Documents, id string, observed []api.ImageBuild) (api.Image, error) {
	return UpdateDoc(docs, ImageKind, id, func(current api.Image, exists bool) (api.Image, error) {
		if !exists {
			return current, ErrNotFound
		}
		changed := false
		// Oldest first, so the newest success is the latest image.
		for i := len(current.Builds) - 1; i >= 0; i-- {
			build := &current.Builds[i]
			index := slices.IndexFunc(observed, func(item api.ImageBuild) bool { return item.ID == build.ID })
			if index < 0 || build.Finished() {
				continue
			}
			next := observed[index]
			if build.Arrived && !next.Arrived {
				continue
			}
			if build.Arrived == next.Arrived && build.Status == next.Status && build.Message == next.Message && build.Image == next.Image && sameTime(build.StartedAt, next.StartedAt) && sameTime(build.CompletedAt, next.CompletedAt) {
				continue
			}
			changed = true
			build.Status, build.Message, build.Image = next.Status, next.Message, next.Image
			build.StartedAt, build.CompletedAt, build.Arrived = next.StartedAt, next.CompletedAt, next.Arrived
			if build.Status == api.ImageBuildSucceeded && build.Image != "" {
				current.LatestImage = build.Image
				if repository := imageRepository(build.Image); !slices.Contains(current.Repositories, repository) {
					current.Repositories = append(current.Repositories, repository)
				}
			}
		}
		if !changed {
			return current, ErrSkipWrite
		}
		return current, nil
	}, "", "")
}

// BeginImageDelete marks an image so that it takes no new build. The mark and
// a start are decided under one lock: a build is either recorded before the
// mark, or refused. It is ErrNotFound when somebody else deleted image since,
// also when one of that name was created again.
func BeginImageDelete(docs Documents, image api.Image, actor string) (api.Image, error) {
	return UpdateDoc(docs, ImageKind, image.ID, func(current api.Image, exists bool) (api.Image, error) {
		if !exists || !SameImage(current, image) {
			return current, ErrNotFound
		}
		if current.Deleting {
			return current, ErrSkipWrite
		}
		current.Deleting = true
		return current, nil
	}, "image.delete_requested", actor)
}

// DeleteImage removes an image and its history. It is ErrNotFound when somebody
// else deleted it since, also when an image of that name was created again.
func DeleteImage(docs Documents, image api.Image, actor string) error {
	return docs.DeleteDocumentIf(ImageKind, image.ID, func(raw json.RawMessage) error {
		var current api.Image
		if err := json.Unmarshal(raw, &current); err != nil {
			return err
		}
		if !SameImage(current, image) {
			return ErrNotFound
		}
		return nil
	}, "image.deleted", actor)
}

// SameImage tells an image from one of that name that was created after it was
// deleted: both have the same ID.
func SameImage(a, b api.Image) bool { return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt) }

func sameTime(a, b *time.Time) bool {
	return a == b || (a != nil && b != nil && a.Equal(*b))
}

// imageRepository drops the digest from an address the operator reported.
func imageRepository(address string) string {
	for i := range address {
		if address[i] == '@' {
			return address[:i]
		}
	}
	return address
}
