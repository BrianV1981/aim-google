package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/api/youtube/v3"
)

func writeTempFile(t *testing.T, dir, name string, size int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func TestYouTubeUploadCmdPlan_Defaults(t *testing.T) {
	dir := t.TempDir()
	video := writeTempFile(t, dir, "episode.mp4", 1024)

	plan, err := (&YouTubeUploadCmd{File: video, Title: "  Episode 11  "}).plan()
	if err != nil {
		t.Fatalf("plan: %v", err)
	}

	if got := plan.Video.Snippet.Title; got != "Episode 11" {
		t.Errorf("title not trimmed: %q", got)
	}
	if got := plan.Video.Snippet.CategoryId; got != "22" {
		t.Errorf("default category = %q, want 22", got)
	}
	if got := plan.Video.Status.PrivacyStatus; got != "unlisted" {
		t.Errorf("default privacy = %q, want unlisted", got)
	}
	if plan.Video.Status.PublishAt != "" {
		t.Errorf("publishAt should be empty by default, got %q", plan.Video.Status.PublishAt)
	}
	if plan.Video.Status.SelfDeclaredMadeForKids {
		t.Errorf("made-for-kids should default to false")
	}
	if len(plan.Parts) != 2 || plan.Parts[0] != "snippet" || plan.Parts[1] != "status" {
		t.Errorf("parts = %v, want [snippet status]", plan.Parts)
	}
	if plan.ChunkSize != 8*1024*1024 {
		t.Errorf("chunk size = %d, want 8 MiB", plan.ChunkSize)
	}
	if plan.SizeBytes != 1024 {
		t.Errorf("size = %d, want 1024", plan.SizeBytes)
	}
}

func TestYouTubeUploadCmdPlan_DescriptionFromFile(t *testing.T) {
	dir := t.TempDir()
	video := writeTempFile(t, dir, "episode.mp4", 16)
	desc := filepath.Join(dir, "desc.txt")
	if err := os.WriteFile(desc, []byte("line one\nline two"), 0o600); err != nil {
		t.Fatalf("write desc: %v", err)
	}

	plan, err := (&YouTubeUploadCmd{File: video, Title: "T", Description: "@" + desc}).plan()
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if got := plan.Video.Snippet.Description; got != "line one\nline two" {
		t.Errorf("description = %q", got)
	}

	if _, err := (&YouTubeUploadCmd{File: video, Title: "T", Description: "@" + filepath.Join(dir, "missing.txt")}).plan(); err == nil {
		t.Errorf("expected error for missing description file")
	}
}

func TestYouTubeUploadCmdPlan_PublishAtForcesPrivate(t *testing.T) {
	dir := t.TempDir()
	video := writeTempFile(t, dir, "episode.mp4", 16)

	plan, err := (&YouTubeUploadCmd{
		File:      video,
		Title:     "T",
		Privacy:   "public",
		PublishAt: "2026-12-02T17:30:00-05:00",
	}).plan()
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if plan.Video.Status.PrivacyStatus != "private" {
		t.Errorf("publishAt should force private, got %q", plan.Video.Status.PrivacyStatus)
	}
	if plan.Video.Status.PublishAt != "2026-12-02T22:30:00Z" {
		t.Errorf("publishAt = %q, want UTC normalised", plan.Video.Status.PublishAt)
	}

	if _, err := (&YouTubeUploadCmd{File: video, Title: "T", PublishAt: "tomorrow"}).plan(); err == nil {
		t.Errorf("expected error for non-RFC3339 publish-at")
	}
}

func TestYouTubeUploadCmdPlan_TagsLanguagePlaylists(t *testing.T) {
	dir := t.TempDir()
	video := writeTempFile(t, dir, "episode.mp4", 16)

	plan, err := (&YouTubeUploadCmd{
		File:      video,
		Title:     "T",
		Tags:      " a, b ,, c ",
		Language:  "en-US",
		Category:  "27",
		Privacy:   "private",
		Playlists: []string{" PL1 ", "", "PL2"},
	}).plan()
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Video.Snippet.Tags) != 3 {
		t.Fatalf("tags = %v, want 3 trimmed entries", plan.Video.Snippet.Tags)
	}
	if plan.Video.Snippet.DefaultLanguage != "en-US" {
		t.Errorf("language = %q", plan.Video.Snippet.DefaultLanguage)
	}
	if plan.Video.Snippet.CategoryId != "27" {
		t.Errorf("category = %q", plan.Video.Snippet.CategoryId)
	}
	if len(plan.Playlists) != 2 || plan.Playlists[0] != "PL1" || plan.Playlists[1] != "PL2" {
		t.Errorf("playlists = %v, want [PL1 PL2]", plan.Playlists)
	}
}

func TestYouTubeUploadCmdPlan_ThumbnailRules(t *testing.T) {
	dir := t.TempDir()
	video := writeTempFile(t, dir, "episode.mp4", 16)

	ok := writeTempFile(t, dir, "thumb.jpg", 2048)
	plan, err := (&YouTubeUploadCmd{File: video, Title: "T", Thumbnail: ok}).plan()
	if err != nil {
		t.Fatalf("plan with jpg thumbnail: %v", err)
	}
	if plan.Thumbnail != ok {
		t.Errorf("thumbnail = %q", plan.Thumbnail)
	}

	tooBig := writeTempFile(t, dir, "big.png", int(maxThumbnailBytes)+1)
	if _, err := (&YouTubeUploadCmd{File: video, Title: "T", Thumbnail: tooBig}).plan(); err == nil {
		t.Errorf("expected error for oversized thumbnail")
	}

	wrongExt := writeTempFile(t, dir, "thumb.gif", 128)
	if _, err := (&YouTubeUploadCmd{File: video, Title: "T", Thumbnail: wrongExt}).plan(); err == nil {
		t.Errorf("expected error for non-JPG/PNG thumbnail")
	}
}

func TestYouTubeUploadCmdPlan_RejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	video := writeTempFile(t, dir, "episode.mp4", 16)
	empty := writeTempFile(t, dir, "empty.mp4", 0)

	cases := []struct {
		name string
		cmd  YouTubeUploadCmd
	}{
		{"missing file", YouTubeUploadCmd{Title: "T"}},
		{"nonexistent file", YouTubeUploadCmd{File: filepath.Join(dir, "nope.mp4"), Title: "T"}},
		{"empty file", YouTubeUploadCmd{File: empty, Title: "T"}},
		{"missing title", YouTubeUploadCmd{File: video}},
		{"bad privacy", YouTubeUploadCmd{File: video, Title: "T", Privacy: "secret"}},
		{"bad category", YouTubeUploadCmd{File: video, Title: "T", Category: "education"}},
		{"directory as file", YouTubeUploadCmd{File: dir, Title: "T"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := tc.cmd
			if _, err := cmd.plan(); err == nil {
				t.Fatalf("%s: expected an error", tc.name)
			}
		})
	}
}

func TestYouTubeUploadCmd_DryRunMakesNoNetworkCall(t *testing.T) {
	origNew := newYouTubeService
	t.Cleanup(func() { newYouTubeService = origNew })
	newYouTubeService = func(context.Context, string) (*youtube.Service, error) {
		t.Fatalf("dry-run must not create a YouTube service")
		return nil, errors.New("unexpected newYouTubeService call")
	}

	dir := t.TempDir()
	video := writeTempFile(t, dir, "episode.mp4", 64)

	out := captureStdout(t, func() {
		_ = captureStderr(t, func() {
			err := Execute([]string{
				"--account", "a@b.com",
				"--dry-run",
				"youtube", "upload", video,
				"--title", "Dry Run Title",
				"--category", "27",
				"--privacy", "private",
				"--publish-at", "2026-12-03T12:00:00-05:00",
				"--playlist", "PLabc",
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
		})
	})

	for _, want := range []string{"DRY RUN", "Dry Run Title", "27", "PLabc"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output missing %q:\n%s", want, out)
		}
	}
}
