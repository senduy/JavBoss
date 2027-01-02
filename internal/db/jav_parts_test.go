package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"javboss/internal/jav/scrape/metadata"
	"javboss/internal/models"
)

func TestSearchJavPartsAndLocationPartInfo(t *testing.T) {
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

	activeDir := models.Directory{Path: filepath.Join(t.TempDir(), "active"), Enabled: true}
	if err := conn.Create(&activeDir).Error; err != nil {
		t.Fatalf("create active dir: %v", err)
	}
	disabledDir := models.Directory{Path: filepath.Join(t.TempDir(), "disabled"), Enabled: true}
	if err := conn.Create(&disabledDir).Error; err != nil {
		t.Fatalf("create disabled dir: %v", err)
	}
	if err := conn.Model(&disabledDir).Update("enabled", false).Error; err != nil {
		t.Fatalf("disable dir: %v", err)
	}

	singleJav := models.Jav{Code: "AAA-001", Title: "Single Work", CreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
	multiJav := models.Jav{Code: "KAVR-528", Title: "Multi Part VR", CreatedAt: time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)}
	if err := conn.Create(&singleJav).Error; err != nil {
		t.Fatalf("create single jav: %v", err)
	}
	if err := conn.Create(&multiJav).Error; err != nil {
		t.Fatalf("create multi jav: %v", err)
	}

	createLoc := func(fp string, dirID int64, filename string, javID *int64) models.VideoLocation {
		video := models.Video{Fingerprint: fp, Size: 100, DurationSec: 600}
		if err := conn.Create(&video).Error; err != nil {
			t.Fatalf("create video %s: %v", fp, err)
		}
		loc := models.VideoLocation{
			VideoID:      video.ID,
			DirectoryID:  dirID,
			RelativePath: filename,
			Filename:     filename,
			ModifiedAt:   time.Now().UTC(),
			JavID:        javID,
		}
		if err := conn.Create(&loc).Error; err != nil {
			t.Fatalf("create loc %s: %v", filename, err)
		}
		return loc
	}

	singleLoc := createLoc("fp-aaa-1", activeDir.ID, "AAA-001.mp4", &singleJav.ID)
	// Insert part 2 before part 1 to verify ordering uses filename, not location ID.
	part2Loc := createLoc("fp-kavr-2", activeDir.ID, "KAVR-528_2_restored.mp4", &multiJav.ID)
	part1Loc := createLoc("fp-kavr-1", activeDir.ID, "KAVR-528_1_restored.mp4", &multiJav.ID)
	// Third part in a disabled directory must be excluded and must not inflate PartCount.
	createLoc("fp-kavr-3-disabled", disabledDir.ID, "KAVR-528_3_restored.mp4", &multiJav.ID)
	// Unscraped video should be ignored by GetJavLocationPartInfo.
	plainLoc := createLoc("fp-plain", activeDir.ID, "plain.mp4", nil)

	parts, total, err := store.SearchJavParts(ctx, nil, nil, "", "", "code", 10, 0, nil, nil, JavSearchFilters{StudioID: -1})
	if err != nil {
		t.Fatalf("search jav parts: %v", err)
	}
	if total != 3 || len(parts) != 3 {
		t.Fatalf("total=%d len=%d, want 3", total, len(parts))
	}
	wantOrder := []struct {
		locID int64
		idx   int
		count int
	}{
		{singleLoc.ID, 1, 1},
		{part1Loc.ID, 1, 2},
		{part2Loc.ID, 2, 2},
	}
	for i, want := range wantOrder {
		if parts[i].Video.LocationID != want.locID || parts[i].PartIndex != want.idx || parts[i].PartCount != want.count {
			t.Fatalf("part[%d]=(loc=%d idx=%d count=%d), want (loc=%d idx=%d count=%d)",
				i, parts[i].Video.LocationID, parts[i].PartIndex, parts[i].PartCount, want.locID, want.idx, want.count)
		}
	}

	// Pagination across the multi-part boundary must be exact.
	for offset, want := range wantOrder {
		page, pageTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "code", 1, offset, nil, nil, JavSearchFilters{StudioID: -1})
		if err != nil {
			t.Fatalf("offset %d: %v", offset, err)
		}
		if pageTotal != 3 || len(page) != 1 {
			t.Fatalf("offset %d: total=%d len=%d, want 3/1", offset, pageTotal, len(page))
		}
		if page[0].Video.LocationID != want.locID || page[0].PartIndex != want.idx || page[0].PartCount != want.count {
			t.Fatalf("offset %d: got (loc=%d idx=%d count=%d), want (loc=%d idx=%d count=%d)",
				offset, page[0].Video.LocationID, page[0].PartIndex, page[0].PartCount, want.locID, want.idx, want.count)
		}
	}

	// Reverse code sort keeps parts adjacent and ordered Part 1 then Part 2.
	descParts, descTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "code_desc", 10, 0, nil, nil, JavSearchFilters{StudioID: -1})
	if err != nil {
		t.Fatalf("code_desc: %v", err)
	}
	if descTotal != 3 || descParts[0].Video.LocationID != part1Loc.ID || descParts[1].Video.LocationID != part2Loc.ID || descParts[2].Video.LocationID != singleLoc.ID {
		t.Fatalf("unexpected code_desc order: %+v", descParts)
	}

	// VR-only filter returns both parts of KAVR-528.
	vrParts, vrTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "recent", 10, 0, nil, nil, JavSearchFilters{StudioID: -1, VROnly: true})
	if err != nil {
		t.Fatalf("vr_only: %v", err)
	}
	if vrTotal != 2 || len(vrParts) != 2 || vrParts[0].Video.LocationID != part1Loc.ID || vrParts[1].Video.LocationID != part2Loc.ID {
		t.Fatalf("unexpected vr_only parts: total=%d parts=%+v", vrTotal, vrParts)
	}

	// Random sort keeps both parts of KAVR-528 adjacent in Part 1 -> Part 2 order.
	seed := int64(42)
	randParts, randTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "random", 10, 0, &seed, nil, JavSearchFilters{StudioID: -1})
	if err != nil {
		t.Fatalf("random: %v", err)
	}
	if randTotal != 3 || len(randParts) != 3 {
		t.Fatalf("random total=%d len=%d, want 3", randTotal, len(randParts))
	}
	foundAdjacent := false
	for i := 0; i < len(randParts)-1; i++ {
		if randParts[i].Video.LocationID == part1Loc.ID && randParts[i+1].Video.LocationID == part2Loc.ID {
			foundAdjacent = true
		}
	}
	if !foundAdjacent {
		t.Fatalf("expected KAVR-528 parts adjacent under random sort: %+v", randParts)
	}

	// GetJavLocationPartInfo reports exact 1-based positions and skips unscraped videos.
	videos := []models.Video{
		{LocationID: singleLoc.ID, JavID: &singleJav.ID},
		{LocationID: part2Loc.ID, JavID: &multiJav.ID},
		{LocationID: part1Loc.ID, JavID: &multiJav.ID},
		{LocationID: plainLoc.ID},
	}
	info, err := store.GetJavLocationPartInfo(ctx, videos)
	if err != nil {
		t.Fatalf("get location part info: %v", err)
	}
	if info[singleLoc.ID] != (JavLocationPartInfo{PartIndex: 1, PartCount: 1}) {
		t.Fatalf("single info=%+v", info[singleLoc.ID])
	}
	if info[part1Loc.ID] != (JavLocationPartInfo{PartIndex: 1, PartCount: 2}) {
		t.Fatalf("part1 info=%+v", info[part1Loc.ID])
	}
	if info[part2Loc.ID] != (JavLocationPartInfo{PartIndex: 2, PartCount: 2}) {
		t.Fatalf("part2 info=%+v", info[part2Loc.ID])
	}
	if _, exists := info[plainLoc.ID]; exists {
		t.Fatalf("expected unscraped plain video omitted from part info")
	}
}

func TestSearchJavPartsFiltersAndHydrateVideosMetadata(t *testing.T) {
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

	dir := models.Directory{Path: filepath.Join(t.TempDir(), "media"), Enabled: true}
	if err := conn.Create(&dir).Error; err != nil {
		t.Fatalf("create dir: %v", err)
	}
	studio := models.JavStudio{Name: "TestStudio"}
	if err := conn.Create(&studio).Error; err != nil {
		t.Fatalf("create studio: %v", err)
	}
	idol := models.JavIdol{Name: "Actress One"}
	if err := conn.Create(&idol).Error; err != nil {
		t.Fatalf("create idol: %v", err)
	}
	tag := models.JavTag{Name: "VR専用"}
	if err := conn.Create(&tag).Error; err != nil {
		t.Fatalf("create tag: %v", err)
	}

	jav2024 := models.Jav{
		Code:        "KAVR-200",
		Title:       "Multi Part 2024",
		ReleaseUnix: time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC).Unix(),
		StudioID:    &studio.ID,
		Idols:       []models.JavIdol{idol},
	}
	jav2025 := models.Jav{
		Code:        "SONE-2025",
		Title:       "Single 2025",
		ReleaseUnix: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).Unix(),
		WatchedMS:   5000,
	}
	for _, jav := range []*models.Jav{&jav2024, &jav2025} {
		if err := conn.Create(jav).Error; err != nil {
			t.Fatalf("create jav %s: %v", jav.Code, err)
		}
	}
	if err := conn.Exec("INSERT INTO jav_tag_map (jav_id, jav_tag_id, provider) VALUES (?, ?, ?)", jav2024.ID, tag.ID, int(metadata.ProviderJavBus)).Error; err != nil {
		t.Fatalf("link tag: %v", err)
	}
	favGroup, err := store.CreateJavFavoriteGroup(ctx, JavFavoriteEntityJav, "Favs")
	if err != nil {
		t.Fatalf("create fav group: %v", err)
	}
	if _, err := store.AddJavsToFavoriteGroups(ctx, []int64{jav2024.ID}, []int64{favGroup.ID}); err != nil {
		t.Fatalf("add fav: %v", err)
	}

	addLoc := func(fp, filename string, javID *int64, watchedMS, playCount int64) models.VideoLocation {
		t.Helper()
		video := models.Video{Fingerprint: fp, Size: 100, DurationSec: 600, WatchedMS: watchedMS, PlayCount: playCount}
		if err := conn.Create(&video).Error; err != nil {
			t.Fatalf("create video %s: %v", fp, err)
		}
		loc := models.VideoLocation{
			VideoID:      video.ID,
			DirectoryID:  dir.ID,
			RelativePath: filename,
			Filename:     filename,
			ModifiedAt:   time.Now().UTC(),
			JavID:        javID,
		}
		if err := conn.Create(&loc).Error; err != nil {
			t.Fatalf("create loc %s: %v", filename, err)
		}
		return loc
	}

	part1Loc := addLoc("fp-kavr-1", "KAVR-200_1.mp4", &jav2024.ID, 0, 0)
	part2Loc := addLoc("fp-kavr-2", "KAVR-200_2.mp4", &jav2024.ID, 12000, 1)
	singleLoc := addLoc("fp-sone-2025", "SONE-2025.mp4", &jav2025.ID, 0, 0)

	// Years filter.
	yearParts, yearTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "code", 10, 0, nil, nil, JavSearchFilters{StudioID: -1}, JavPartFilter{Years: []int{2024}})
	if err != nil || yearTotal != 2 || len(yearParts) != 2 {
		t.Fatalf("year 2024: total=%d len=%d err=%v", yearTotal, len(yearParts), err)
	}

	// FavoriteOnly filter.
	favParts, favTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "code", 10, 0, nil, nil, JavSearchFilters{StudioID: -1}, JavPartFilter{FavoriteOnly: true})
	if err != nil || favTotal != 2 || len(favParts) != 2 {
		t.Fatalf("favorite: total=%d len=%d err=%v", favTotal, len(favParts), err)
	}

	// Played filter keeps multi-part index/count intact and honors jav.watched_ms for single-part items.
	played := true
	playedParts, playedTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "code", 10, 0, nil, nil, JavSearchFilters{StudioID: -1}, JavPartFilter{Played: &played})
	if err != nil {
		t.Fatalf("played filter: %v", err)
	}
	if playedTotal != 2 || len(playedParts) != 2 {
		t.Fatalf("played total=%d len=%d, want 2", playedTotal, len(playedParts))
	}
	if playedParts[0].Video.LocationID != part2Loc.ID || playedParts[0].PartIndex != 2 || playedParts[0].PartCount != 2 {
		t.Fatalf("played[0]=(loc=%d idx=%d count=%d), want part 2/2", playedParts[0].Video.LocationID, playedParts[0].PartIndex, playedParts[0].PartCount)
	}
	if playedParts[1].Video.LocationID != singleLoc.ID || playedParts[1].PartIndex != 1 || playedParts[1].PartCount != 1 {
		t.Fatalf("played[1]=(loc=%d idx=%d count=%d), want single 1/1", playedParts[1].Video.LocationID, playedParts[1].PartIndex, playedParts[1].PartCount)
	}

	// Unplayed filter returns only Part 1/2.
	unplayed := false
	unplayedParts, unplayedTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "code", 10, 0, nil, nil, JavSearchFilters{StudioID: -1}, JavPartFilter{Played: &unplayed})
	if err != nil {
		t.Fatalf("unplayed filter: %v", err)
	}
	if unplayedTotal != 1 || len(unplayedParts) != 1 || unplayedParts[0].Video.LocationID != part1Loc.ID || unplayedParts[0].PartIndex != 1 || unplayedParts[0].PartCount != 2 {
		t.Fatalf("unplayed total=%d parts=%+v, want part 1/2 only", unplayedTotal, unplayedParts)
	}

	// RestrictLocations preserves part 2/2 numbering, and empty list returns 0.
	resParts, resTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "code", 10, 0, nil, nil, JavSearchFilters{StudioID: -1}, JavPartFilter{RestrictLocations: true, LocationIDs: []int64{part2Loc.ID}})
	if err != nil || resTotal != 1 || len(resParts) != 1 || resParts[0].PartIndex != 2 || resParts[0].PartCount != 2 {
		t.Fatalf("restrict loc: total=%d parts=%+v err=%v", resTotal, resParts, err)
	}
	emptyParts, emptyTotal, err := store.SearchJavParts(ctx, nil, nil, "", "", "code", 10, 0, nil, nil, JavSearchFilters{StudioID: -1}, JavPartFilter{RestrictLocations: true, LocationIDs: nil})
	if err != nil || emptyTotal != 0 || len(emptyParts) != 0 {
		t.Fatalf("restrict empty: total=%d len=%d err=%v", emptyTotal, len(emptyParts), err)
	}

	// HydrateVideosJavMetadata populates Studio, Idols, Tags, and FavoriteCount on ListVideos results.
	videos, err := store.ListVideos(ctx, 10, 0, nil, "KAVR-200", "filename", nil, nil)
	if err != nil {
		t.Fatalf("list videos: %v", err)
	}
	if len(videos) != 2 {
		t.Fatalf("list videos len=%d, want 2", len(videos))
	}
	if err := store.HydrateVideosJavMetadata(ctx, videos); err != nil {
		t.Fatalf("hydrate metadata: %v", err)
	}
	for _, video := range videos {
		if video.Jav == nil || video.Jav.Studio == nil || video.Jav.Studio.Name != "TestStudio" || len(video.Jav.Idols) != 1 || len(video.Jav.Tags) != 1 || video.Jav.FavoriteCount != 1 {
			t.Fatalf("incomplete hydrated metadata for %s: %+v", video.Filename, video.Jav)
		}
	}
}
