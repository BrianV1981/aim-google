package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/api/googleapi"
	"google.golang.org/api/youtube/v3"

	"github.com/BrianV1981/aim-google/internal/outfmt"
	"github.com/BrianV1981/aim-google/internal/ui"
)

// maxThumbnailBytes is YouTube's hard limit for a custom thumbnail.
const maxThumbnailBytes int64 = 2 * 1024 * 1024

const youtubeWatchURL = "https://www.youtube.com/watch?v="

// YouTubeUploadCmd uploads a local video file through the Data API v3.
type YouTubeUploadCmd struct {
	File        string   `arg:"" help:"Path to the video file to upload" type:"path"`
	Title       string   `help:"Video title (required)"`
	Description string   `help:"Video description, or @path to read it from a file"`
	Tags        string   `help:"Comma-separated tags"`
	Category    string   `help:"YouTube category ID (27=Education, 22=People & Blogs)" default:"22"`
	Privacy     string   `help:"Visibility: private, unlisted or public" default:"unlisted" enum:"private,unlisted,public"`
	PublishAt   string   `name:"publish-at" help:"RFC3339 time to publish (forces private until then)"`
	Language    string   `help:"Default language, e.g. en-US"`
	MadeForKids bool     `name:"made-for-kids" help:"Declare the video as made for kids"`
	Playlists   []string `name:"playlist" help:"Playlist ID to add the video to (repeatable)"`
	Thumbnail   string   `help:"Path to a JPG/PNG custom thumbnail (max 2 MB)"`
	ChunkSizeMB int      `name:"chunk-size-mb" help:"Resumable upload chunk size in MiB" default:"8"`
}

type youtubeUploadPlan struct {
	File      string
	SizeBytes int64
	Parts     []string
	Video     *youtube.Video
	Thumbnail string
	Playlists []string
	ChunkSize int64
}

type youtubePlaylistOutcome struct {
	PlaylistID string `json:"playlistId"`
	Status     string `json:"status"`
	Error      string `json:"error,omitempty"`
}

type youtubeUploadResult struct {
	VideoID       string                   `json:"videoId"`
	WatchURL      string                   `json:"watchUrl"`
	PrivacyStatus string                   `json:"privacyStatus"`
	PublishAt     string                   `json:"publishAt,omitempty"`
	Thumbnail     string                   `json:"thumbnail,omitempty"`
	ThumbnailErr  string                   `json:"thumbnailError,omitempty"`
	Playlists     []youtubePlaylistOutcome `json:"playlists,omitempty"`
}

// plan validates inputs and builds the request without touching the network.
func (c *YouTubeUploadCmd) plan() (*youtubeUploadPlan, error) {
	path := strings.TrimSpace(c.File)
	if path == "" {
		return nil, fmt.Errorf("a video file path is required")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("video file: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("video file %q is a directory", path)
	}
	if info.Size() == 0 {
		return nil, fmt.Errorf("video file %q is empty", path)
	}

	title := strings.TrimSpace(c.Title)
	if title == "" {
		return nil, fmt.Errorf("--title is required")
	}

	description, err := c.description()
	if err != nil {
		return nil, err
	}

	privacy := strings.ToLower(strings.TrimSpace(c.Privacy))
	if privacy == "" {
		privacy = "unlisted"
	}
	switch privacy {
	case visibilityPrivate, "unlisted", visibilityPublic:
	default:
		return nil, fmt.Errorf("--privacy must be private, unlisted or public (got %q)", c.Privacy)
	}

	publishAt := strings.TrimSpace(c.PublishAt)
	if publishAt != "" {
		parsed, parseErr := time.Parse(time.RFC3339, publishAt)
		if parseErr != nil {
			return nil, fmt.Errorf("--publish-at must be RFC3339: %w", parseErr)
		}
		publishAt = parsed.UTC().Format(time.RFC3339)
		// YouTube only honours publishAt on a private video.
		privacy = visibilityPrivate
	}

	category := strings.TrimSpace(c.Category)
	if category == "" {
		category = "22"
	}
	for _, r := range category {
		if r < '0' || r > '9' {
			return nil, fmt.Errorf("--category must be a numeric YouTube category ID (got %q)", c.Category)
		}
	}

	chunkBytes := int64(c.ChunkSizeMB) * 1024 * 1024
	if c.ChunkSizeMB <= 0 {
		chunkBytes = int64(8) * 1024 * 1024
	}

	thumbnail, err := c.thumbnail()
	if err != nil {
		return nil, err
	}

	var playlists []string
	for _, id := range c.Playlists {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			playlists = append(playlists, trimmed)
		}
	}

	snippet := &youtube.VideoSnippet{
		Title:       title,
		Description: description,
		CategoryId:  category,
	}
	if tags := splitTags(c.Tags); len(tags) > 0 {
		snippet.Tags = tags
	}
	if lang := strings.TrimSpace(c.Language); lang != "" {
		snippet.DefaultLanguage = lang
	}

	return &youtubeUploadPlan{
		File:      path,
		SizeBytes: info.Size(),
		Parts:     []string{"snippet", "status"},
		Video: &youtube.Video{
			Snippet: snippet,
			Status: &youtube.VideoStatus{
				PrivacyStatus:           privacy,
				PublishAt:               publishAt,
				SelfDeclaredMadeForKids: c.MadeForKids,
			},
		},
		Thumbnail: thumbnail,
		Playlists: playlists,
		ChunkSize: chunkBytes,
	}, nil
}

func (c *YouTubeUploadCmd) description() (string, error) {
	desc := c.Description
	if strings.HasPrefix(desc, "@") {
		path := strings.TrimSpace(strings.TrimPrefix(desc, "@"))
		if path == "" {
			return "", fmt.Errorf("--description @path is empty")
		}
		data, err := os.ReadFile(path) //nolint:gosec // user-provided path
		if err != nil {
			return "", fmt.Errorf("read description file: %w", err)
		}
		return string(data), nil
	}
	return desc, nil
}

func (c *YouTubeUploadCmd) thumbnail() (string, error) {
	path := strings.TrimSpace(c.Thumbnail)
	if path == "" {
		return "", nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("thumbnail: %w", err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("thumbnail %q is a directory", path)
	}
	if info.Size() > maxThumbnailBytes {
		return "", fmt.Errorf("thumbnail %q is %d bytes; YouTube allows at most %d", path, info.Size(), maxThumbnailBytes)
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png":
	default:
		return "", fmt.Errorf("thumbnail must be a JPG or PNG (got %q)", filepath.Ext(path))
	}
	return path, nil
}

func splitTags(raw string) []string {
	var tags []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			tags = append(tags, trimmed)
		}
	}
	return tags
}

func (c *YouTubeUploadCmd) Run(ctx context.Context, f *RootFlags) error {
	u := ui.FromContext(ctx)

	plan, err := c.plan()
	if err != nil {
		return err
	}

	if f.DryRun {
		if outfmt.IsJSON(ctx) {
			return outfmt.WriteJSON(ctx, os.Stdout, map[string]any{
				"dryRun":      true,
				"file":        plan.File,
				"sizeBytes":   plan.SizeBytes,
				"parts":       plan.Parts,
				"snippet":     plan.Video.Snippet,
				"status":      plan.Video.Status,
				"thumbnail":   plan.Thumbnail,
				"playlists":   plan.Playlists,
				"chunkSizeMB": plan.ChunkSize / (1024 * 1024),
			})
		}
		u.Out().Printf("DRY RUN: would upload %s (%d bytes)", plan.File, plan.SizeBytes)
		u.Out().Printf("  title:    %s", plan.Video.Snippet.Title)
		u.Out().Printf("  category: %s", plan.Video.Snippet.CategoryId)
		u.Out().Printf("  privacy:  %s", plan.Video.Status.PrivacyStatus)
		if plan.Video.Status.PublishAt != "" {
			u.Out().Printf("  publish:  %s", plan.Video.Status.PublishAt)
		}
		if plan.Thumbnail != "" {
			u.Out().Printf("  thumb:    %s", plan.Thumbnail)
		}
		for _, p := range plan.Playlists {
			u.Out().Printf("  playlist: %s", p)
		}
		return nil
	}

	account, err := requireAccount(f)
	if err != nil {
		return err
	}

	svc, err := newYouTubeService(ctx, account)
	if err != nil {
		return err
	}

	file, err := os.Open(plan.File)
	if err != nil {
		return fmt.Errorf("open video file: %w", err)
	}
	defer func() { _ = file.Close() }()

	insert := svc.Videos.Insert(plan.Parts, plan.Video).
		Media(file, googleapi.ChunkSize(int(plan.ChunkSize)))
	insert = insert.Context(ctx)

	uploaded, err := insert.Do()
	if err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	if uploaded.Id == "" {
		return fmt.Errorf("upload: YouTube returned no video ID")
	}

	result := &youtubeUploadResult{
		VideoID:       uploaded.Id,
		WatchURL:      youtubeWatchURL + uploaded.Id,
		PrivacyStatus: plan.Video.Status.PrivacyStatus,
		PublishAt:     plan.Video.Status.PublishAt,
	}

	if plan.Thumbnail != "" {
		thumbFile, openErr := os.Open(plan.Thumbnail)
		if openErr != nil {
			result.ThumbnailErr = openErr.Error()
		} else {
			_, setErr := svc.Thumbnails.Set(uploaded.Id).Media(thumbFile).Context(ctx).Do()
			_ = thumbFile.Close()
			if setErr != nil {
				result.ThumbnailErr = setErr.Error()
			} else {
				result.Thumbnail = plan.Thumbnail
			}
		}
	}

	for _, playlistID := range plan.Playlists {
		outcome := youtubePlaylistOutcome{PlaylistID: playlistID, Status: "added"}
		item := &youtube.PlaylistItem{
			Snippet: &youtube.PlaylistItemSnippet{
				PlaylistId: playlistID,
				ResourceId: &youtube.ResourceId{Kind: "youtube#video", VideoId: uploaded.Id},
			},
		}
		if _, addErr := svc.PlaylistItems.Insert([]string{"snippet"}, item).Context(ctx).Do(); addErr != nil {
			outcome.Status = "failed"
			outcome.Error = addErr.Error()
		}
		result.Playlists = append(result.Playlists, outcome)
	}

	if outfmt.IsJSON(ctx) {
		return outfmt.WriteJSON(ctx, os.Stdout, result)
	}

	u.Out().Printf("Uploaded video: %s", result.VideoID)
	u.Out().Printf("URL: %s", result.WatchURL)
	u.Out().Printf("Privacy: %s", result.PrivacyStatus)
	if result.PublishAt != "" {
		u.Out().Printf("Publish at: %s", result.PublishAt)
	}
	if result.Thumbnail != "" {
		u.Out().Printf("Thumbnail: set")
	}
	if result.ThumbnailErr != "" {
		u.Err().Printf("Thumbnail failed: %s", result.ThumbnailErr)
	}
	for _, p := range result.Playlists {
		if p.Error != "" {
			u.Err().Printf("Playlist %s failed: %s", p.PlaylistID, p.Error)
			continue
		}
		u.Out().Printf("Added to playlist: %s", p.PlaylistID)
	}
	return nil
}
