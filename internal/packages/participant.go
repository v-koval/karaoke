package packages

import (
	"context"
	"errors"
	"strings"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/jobs"
	"karaoke/internal/storage"
)

const (
	participantVideoPath = "video/final.mp4"
	participantWordsPath = "lyrics/words.json"
)

// ParticipantMedia is the complete participant playback capability. It
// deliberately excludes the manifest, storage keys and all other package files.
// Original and Waves are present only when the package manifest lists the
// original track and the wave data.
type ParticipantMedia struct {
	Video    SignedURL  `json:"video"`
	Words    SignedURL  `json:"words"`
	Original *SignedURL `json:"original,omitempty"`
	Waves    *SignedURL `json:"waves,omitempty"`
}

// ParticipantMedia signs only the video, the word timing file and, when the
// manifest lists them, the original track and the wave data of a package
// selected by the catalog. It loads the immutable stored manifest directly and
// never applies the staff ownership check or accepts a browser-supplied key.
func (s *Service) ParticipantMedia(ctx context.Context, actor auth.User, selected Package, ttl time.Duration) (ParticipantMedia, error) {
	if actor.ID == "" || (actor.Role != auth.RoleAdmin && actor.Role != auth.RoleEditor && actor.Role != auth.RoleParticipant) {
		return ParticipantMedia{}, ErrForbidden
	}
	if ttl <= 0 {
		return ParticipantMedia{}, invalid("invalid_ttl", "Media URL TTL must be positive")
	}
	if !uuidRe.MatchString(selected.ID) || !uuidRe.MatchString(selected.ProductionID) {
		return ParticipantMedia{}, ErrNotFound
	}
	stored, _, _, err := s.repo.pkg(ctx, strings.ToLower(selected.ID))
	if errors.Is(err, errNoRows) {
		return ParticipantMedia{}, ErrNotFound
	}
	if err != nil {
		return ParticipantMedia{}, err
	}
	if stored.ProductionID != strings.ToLower(selected.ProductionID) {
		return ParticipantMedia{}, ErrNotFound
	}
	manifestFiles, err := files(stored)
	if err != nil {
		return ParticipantMedia{}, err
	}
	listed := make(map[string]bool, len(manifestFiles))
	for _, file := range manifestFiles {
		listed[file.Path] = true
	}
	for _, path := range []string{participantVideoPath, participantWordsPath} {
		if !listed[path] {
			return ParticipantMedia{}, notFound("file_not_found", "The package has no such file")
		}
	}

	prefix := jobs.PackagePrefix(stored.ProductionID, stored.ID)
	video, err := s.store.PresignGet(ctx, storage.Public, prefix+participantVideoPath, ttl)
	if err != nil {
		return ParticipantMedia{}, err
	}
	words, err := s.store.PresignGet(ctx, storage.Public, prefix+participantWordsPath, ttl)
	if err != nil {
		return ParticipantMedia{}, err
	}
	media := ParticipantMedia{
		Video: SignedURL{URL: video.URL, ExpiresAt: video.ExpiresAt},
		Words: SignedURL{URL: words.URL, ExpiresAt: words.ExpiresAt},
	}
	for _, optional := range []struct {
		path string
		dst  **SignedURL
	}{{OriginalAudioPath, &media.Original}, {WavesPath, &media.Waves}} {
		if !listed[optional.path] {
			continue
		}
		signed, err := s.store.PresignGet(ctx, storage.Public, prefix+optional.path, ttl)
		if err != nil {
			return ParticipantMedia{}, err
		}
		*optional.dst = &SignedURL{URL: signed.URL, ExpiresAt: signed.ExpiresAt}
	}
	return media, nil
}
