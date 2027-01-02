package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"javboss/internal/jav/scrape/metadata"
	"javboss/internal/models"
)

func TestVRFilterExcludesFalsePositivesAndMatchesRealVR(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "javboss.db")
	conn, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, err := conn.DB()
	if err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	store := NewStore(conn)

	// Directory path contains uppercase "VR" inside "NAS-SVR"; it must not flag every file inside as VR.
	svrDir := models.Directory{Path: filepath.Join(t.TempDir(), "NAS-SVR", "Movies"), Enabled: true}
	if err := conn.Create(&svrDir).Error; err != nil {
		t.Fatalf("create svrDir: %v", err)
	}
	vrOnlyTag := models.JavTag{Name: "VR専用", IsUser: false}
	if err := conn.Create(&vrOnlyTag).Error; err != nil {
		t.Fatalf("create vrOnlyTag: %v", err)
	}

	addJav := func(code, filename, relPath, fp string, withVRTag bool) models.VideoLocation {
		t.Helper()
		jav := models.Jav{Code: code, Title: code}
		if err := conn.Create(&jav).Error; err != nil {
			t.Fatalf("create jav %s: %v", code, err)
		}
		if withVRTag {
			if err := conn.Exec("INSERT INTO jav_tag_map (jav_id, jav_tag_id, provider) VALUES (?, ?, ?)", jav.ID, vrOnlyTag.ID, int(metadata.ProviderJavBus)).Error; err != nil {
				t.Fatalf("link vr tag %s: %v", code, err)
			}
		}
		video := models.Video{Fingerprint: fp, Size: 100, DurationSec: 600}
		if err := conn.Create(&video).Error; err != nil {
			t.Fatalf("create video %s: %v", fp, err)
		}
		loc := models.VideoLocation{
			VideoID:      video.ID,
			DirectoryID:  svrDir.ID,
			RelativePath: relPath,
			Filename:     filename,
			ModifiedAt:   time.Now().UTC(),
			JavID:        &jav.ID,
		}
		if err := conn.Create(&loc).Error; err != nil {
			t.Fatalf("create loc %s: %v", filename, err)
		}
		return loc
	}

	addPlain := func(filename, relPath, fp string) models.VideoLocation {
		t.Helper()
		video := models.Video{Fingerprint: fp, Size: 100, DurationSec: 600}
		if err := conn.Create(&video).Error; err != nil {
			t.Fatalf("create video %s: %v", fp, err)
		}
		loc := models.VideoLocation{
			VideoID:      video.ID,
			DirectoryID:  svrDir.ID,
			RelativePath: relPath,
			Filename:     filename,
			ModifiedAt:   time.Now().UTC(),
		}
		if err := conn.Create(&loc).Error; err != nil {
			t.Fatalf("create loc %s: %v", filename, err)
		}
		return loc
	}

	// False positives that must NOT match.
	addJav("SONE-001", "SONE-001.mp4", "SONE-001.mp4", "fp-sone", false)
	addJav("VRTM-456", "VRTM-456.mp4", "VRTM-456.mp4", "fp-vrtm", false)
	addPlain("plain.mp4", "plain.mp4", "fp-plain")
	addPlain("USBStick.mp4", "USBStick.mp4", "fp-usbs")
	addPlain("my_DSLR.mp4", "my_DSLR.mp4", "fp-dslr")

	// True VR matches.
	addJav("VRKM-100", "VRKM-100.mp4", "VRKM-100.mp4", "fp-vrkm", false)
	addJav("3DSVR-0123", "3DSVR-0123.mp4", "3DSVR-0123.mp4", "fp-3dsvr", false)
	addJav("KAVR-528", "KAVR-528.mp4", "KAVR-528.mp4", "fp-kavr", false)
	addJav("CBIKMV-036", "cbikmv-036.mp4", "cbikmv-036.mp4", "fp-cbikmv", true)
	addPlain("clip_180_LR.mp4", "clip_180_LR.mp4", "fp-180lr")
	addPlain("movie_SBS.mp4", "movie_SBS.mp4", "fp-sbs")
	addPlain("clip.mp4", "VR/clip.mp4", "fp-vr-folder")

	vrParts, vrJavTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "code", 20, 0, nil, nil, JavSearchFilters{StudioID: -1, VROnly: true})
	if err != nil {
		t.Fatalf("search vr jav parts: %v", err)
	}
	gotJavCodes := make(map[string]bool, len(vrParts))
	for _, part := range vrParts {
		gotJavCodes[part.Jav.Code] = true
	}
	wantJavCodes := []string{"3DSVR-0123", "CBIKMV-036", "KAVR-528", "VRKM-100"}
	if vrJavTotal != int64(len(wantJavCodes)) || len(gotJavCodes) != len(wantJavCodes) {
		t.Fatalf("vr jav total=%d got=%v, want %v", vrJavTotal, gotJavCodes, wantJavCodes)
	}
	for _, code := range wantJavCodes {
		if !gotJavCodes[code] {
			t.Fatalf("missing expected VR JAV %s in %v", code, gotJavCodes)
		}
	}

	vrVideos, err := store.ListVideos(ctx, 20, 0, nil, "", "filename", nil, nil, VideoFilter{HideJav: true, VROnly: true})
	if err != nil {
		t.Fatalf("list vr videos: %v", err)
	}
	vrVideoCount, err := store.CountVideos(ctx, nil, "", nil, VideoFilter{HideJav: true, VROnly: true})
	if err != nil {
		t.Fatalf("count vr videos: %v", err)
	}
	gotVideoNames := make(map[string]bool, len(vrVideos))
	for _, video := range vrVideos {
		gotVideoNames[video.Filename] = true
	}
	wantVideoNames := []string{"clip.mp4", "clip_180_LR.mp4", "movie_SBS.mp4"}
	if vrVideoCount != int64(len(wantVideoNames)) || len(gotVideoNames) != len(wantVideoNames) {
		t.Fatalf("vr video count=%d got=%v, want %v", vrVideoCount, gotVideoNames, wantVideoNames)
	}
	for _, name := range wantVideoNames {
		if !gotVideoNames[name] {
			t.Fatalf("missing expected VR video %s in %v", name, gotVideoNames)
		}
	}
}
