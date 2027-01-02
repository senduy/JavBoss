package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"javboss/internal/models"
)

func TestSearchVisibleJavIdolsAndSearchMatchIdolIDs(t *testing.T) {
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

	vrIdol := models.JavIdol{Name: "彩月七緒", ChineseName: "彩月七绪", RomanName: "Ayatsuki Nao"}
	plainIdol := models.JavIdol{Name: "三上悠亜", ChineseName: "三上悠亚", RomanName: "Mikami Yua"}
	emptyIdol := models.JavIdol{Name: "无作品女优", ChineseName: "无作品女优", RomanName: "Empty Idol"}
	for _, idol := range []*models.JavIdol{&vrIdol, &plainIdol, &emptyIdol} {
		if err := conn.Create(idol).Error; err != nil {
			t.Fatalf("create idol %s: %v", idol.Name, err)
		}
	}
	if err := conn.Create(&models.JavIdolAlias{JavIdolID: vrIdol.ID, Alias: "七绪"}).Error; err != nil {
		t.Fatalf("create vrIdol alias: %v", err)
	}
	if err := conn.Create(&models.JavIdolAlias{JavIdolID: plainIdol.ID, Alias: "鬼頭桃菜"}).Error; err != nil {
		t.Fatalf("create plainIdol alias: %v", err)
	}

	vrJav := models.Jav{Code: "KAVR-528", Title: "VR Work Without Actress Name", Idols: []models.JavIdol{vrIdol}}
	plainJav := models.Jav{Code: "SSIS-001", Title: "2D Work Without Actress Name", Idols: []models.JavIdol{plainIdol}}
	for _, item := range []struct {
		jav      *models.Jav
		fp       string
		filename string
	}{
		{&vrJav, "fp-kavr", "KAVR-528_180_LR.mp4"},
		{&plainJav, "fp-ssis", "SSIS-001.mp4"},
	} {
		if err := conn.Create(item.jav).Error; err != nil {
			t.Fatalf("create jav %s: %v", item.jav.Code, err)
		}
		vid := models.Video{Fingerprint: item.fp, Size: 100, DurationSec: 600}
		if err := conn.Create(&vid).Error; err != nil {
			t.Fatalf("create video %s: %v", item.fp, err)
		}
		loc := models.VideoLocation{
			VideoID:      vid.ID,
			DirectoryID:  dir.ID,
			RelativePath: item.filename,
			Filename:     item.filename,
			ModifiedAt:   time.Now().UTC(),
			JavID:        &item.jav.ID,
		}
		if err := conn.Create(&loc).Error; err != nil {
			t.Fatalf("create loc %s: %v", item.filename, err)
		}
	}

	// Counts exclude idols with zero active works.
	allCount, err := store.CountVisibleJavIdols(ctx, false)
	if err != nil || allCount != 2 {
		t.Fatalf("CountVisibleJavIdols(false)=%d err=%v, want 2", allCount, err)
	}
	vrCount, err := store.CountVisibleJavIdols(ctx, true)
	if err != nil || vrCount != 1 {
		t.Fatalf("CountVisibleJavIdols(true)=%d err=%v, want 1", vrCount, err)
	}

	for _, tc := range []struct {
		name   string
		query  string
		vrOnly bool
		wantID []int64
	}{
		{"simplified chinese", "彩月七绪", false, []int64{vrIdol.ID}},
		{"traditional japanese", "彩月七緒", false, []int64{vrIdol.ID}},
		{"traditional japanese plain", "三上悠亜", false, []int64{plainIdol.ID}},
		{"simplified matches traditional alias", "鬼头桃菜", false, []int64{plainIdol.ID}},
		{"alias direct", "七绪", false, []int64{vrIdol.ID}},
		{"romaji partial", "ayatsuki", false, []int64{vrIdol.ID}},
		{"romaji without space", "mikamiyua", false, []int64{plainIdol.ID}},
		{"full pinyin vr", "caiyue", false, []int64{vrIdol.ID}},
		{"full pinyin plain", "sanshangyouya", false, []int64{plainIdol.ID}},
		{"pinyin initials vr", "cyqx", false, []int64{vrIdol.ID}},
		{"pinyin initials plain", "ssyy", false, []int64{plainIdol.ID}},
		{"vrOnly excludes 2d idol", "ssyy", true, nil},
		{"vrOnly matches vr idol", "cyqx", true, []int64{vrIdol.ID}},
		{"code does not match idol", "KAVR-528", false, nil},
		{"short 2-letter VR does not pinyin match", "VR", false, nil},
		{"code token 3D does not match idol", "3D", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			matches, err := store.SearchVisibleJavIdols(ctx, tc.query, tc.vrOnly)
			if err != nil {
				t.Fatalf("SearchVisibleJavIdols(%q, %v): %v", tc.query, tc.vrOnly, err)
			}
			if len(matches) != len(tc.wantID) {
				t.Fatalf("query=%q vrOnly=%v got %+v, want IDs %v", tc.query, tc.vrOnly, matches, tc.wantID)
			}
			for i, id := range tc.wantID {
				if matches[i].ID != id {
					t.Fatalf("query=%q got ID=%d, want %d", tc.query, matches[i].ID, id)
				}
			}
		})
	}

	// SearchJavParts matches JAVs via SearchMatchIdolIDs even when name is absent from title/code.
	parts, total, err := store.SearchJavParts(ctx, nil, nil, "cyqx", "", "recent", 10, 0, nil, nil, JavSearchFilters{
		StudioID:           -1,
		SearchMatchIdolIDs: []int64{vrIdol.ID},
	})
	if err != nil {
		t.Fatalf("SearchJavParts with SearchMatchIdolIDs: %v", err)
	}
	if total != 1 || len(parts) != 1 || parts[0].Jav.Code != "KAVR-528" {
		t.Fatalf("unexpected parts: total=%d parts=%+v", total, parts)
	}

	// GetJavIdolByName resolves by alias.
	found, err := store.GetJavIdolByName(ctx, "七绪")
	if err != nil || found == nil || found.ID != vrIdol.ID {
		t.Fatalf("GetJavIdolByName alias got %+v err=%v, want idol %d", found, err, vrIdol.ID)
	}
	found2, err := store.GetJavIdolByName(ctx, "鬼頭桃菜")
	if err != nil || found2 == nil || found2.ID != plainIdol.ID {
		t.Fatalf("GetJavIdolByName plain alias got %+v err=%v, want idol %d", found2, err, plainIdol.ID)
	}
}
