package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"javboss/internal/common"
	"javboss/internal/db"
	"javboss/internal/jav/scrape/metadata"
	"javboss/internal/models"

	"gorm.io/gorm"
)

type fakeAuth struct {
	mu       sync.Mutex
	password string
	version  uint64
	failures int
}

func (auth *fakeAuth) VerifyPassword(_ string, password string) (uint64, time.Duration, error) {
	auth.mu.Lock()
	defer auth.mu.Unlock()
	if password != auth.password {
		auth.failures++
		if auth.failures >= 5 {
			return 0, 30 * time.Second, ErrLoginLocked
		}
		return 0, 0, ErrInvalidCredentials
	}
	auth.failures = 0
	return auth.version, 0, nil
}

func (auth *fakeAuth) SessionVersion() uint64 {
	auth.mu.Lock()
	defer auth.mu.Unlock()
	return auth.version
}

func (auth *fakeAuth) rotatePassword(next string) {
	auth.mu.Lock()
	defer auth.mu.Unlock()
	auth.password = next
	auth.version++
}

type testFixture struct {
	gormDB    *gorm.DB
	store     *db.Store
	auth      *fakeAuth
	handler   *Handler
	dirPath   string
	dataDir   string
	coverDir  string
	avatarDir string
	jav       models.Jav
	video     models.Video
	loc       models.VideoLocation
	plainVid  models.Video
	plainLoc  models.VideoLocation
	idol      models.JavIdol
	studio    models.JavStudio
	tag       models.JavTag
	favGroup  *models.JavFavoriteGroup
	preset    *models.JavFilterPreset
}

func setupFixture(t *testing.T) *testFixture {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	mediaDir := filepath.Join(tmp, "media")
	coverDir := filepath.Join(dataDir, "covers")
	avatarDir := filepath.Join(dataDir, "avatars")
	for _, dir := range []string{dataDir, mediaDir, coverDir, avatarDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	dbPath := filepath.Join(dataDir, "javboss.db")
	gormDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, err := gormDB.DB()
	if err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	store := db.NewStore(gormDB)
	previousStore := db.SetDefault(store)
	t.Cleanup(func() { db.SetDefault(previousStore) })

	previousCfg := common.SetConfig(&common.Config{
		DatabasePath: dbPath,
		JavCoverDir:  coverDir,
	})
	t.Cleanup(func() { common.SetConfig(previousCfg) })

	dir := models.Directory{Path: mediaDir, Enabled: true}
	if err := gormDB.Create(&dir).Error; err != nil {
		t.Fatalf("create dir: %v", err)
	}

	vrName := "3DSVR-0123_180_LR.mp4"
	vrPath := filepath.Join(mediaDir, vrName)
	vrData := []byte("0123456789abcdefVR-VIDEO-PAYLOAD")
	if err := os.WriteFile(vrPath, vrData, 0o644); err != nil {
		t.Fatalf("write video: %v", err)
	}
	srtName := "3DSVR-0123_180_LR.zh-CN.srt"
	srtContent := "1\n00:00:01,000 --> 00:00:03,000\n你好 VR\n"
	if err := os.WriteFile(filepath.Join(mediaDir, srtName), []byte(srtContent), 0o644); err != nil {
		t.Fatalf("write srt: %v", err)
	}
	coverData := append([]byte("\x89PNG\r\n\x1a\nfake-cover"), bytes.Repeat([]byte("x"), 5*1024)...)
	if err := os.WriteFile(filepath.Join(coverDir, "3dsvr-0123.png"), coverData, 0o644); err != nil {
		t.Fatalf("write cover: %v", err)
	}

	plainName := "clip_2d.mp4"
	if err := os.WriteFile(filepath.Join(mediaDir, plainName), []byte("plain-clip-bytes"), 0o644); err != nil {
		t.Fatalf("write plain clip: %v", err)
	}

	studio := models.JavStudio{Name: "VRStudio"}
	if err := gormDB.Create(&studio).Error; err != nil {
		t.Fatalf("create studio: %v", err)
	}
	idol := models.JavIdol{Name: "Test Idol", ChineseName: "测试女优"}
	if err := gormDB.Create(&idol).Error; err != nil {
		t.Fatalf("create idol: %v", err)
	}
	var avatarBuf bytes.Buffer
	if err := png.Encode(&avatarBuf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatalf("encode avatar: %v", err)
	}
	if err := os.WriteFile(filepath.Join(avatarDir, strconv.FormatInt(idol.ID, 10)+".png"), avatarBuf.Bytes(), 0o644); err != nil {
		t.Fatalf("write avatar: %v", err)
	}
	tag := models.JavTag{Name: "VR測試", IsUser: false}
	if err := gormDB.Create(&tag).Error; err != nil {
		t.Fatalf("create tag: %v", err)
	}

	release := time.Date(2025, 6, 15, 0, 0, 0, 0, time.UTC).Unix()
	jav := models.Jav{
		Code:           "3DSVR-0123",
		Title:          "Original VR Title",
		ZhTitle:        "中文 VR 标题",
		StudioID:       &studio.ID,
		ReleaseUnix:    release,
		DurationMin:    60,
		FavoriteRating: 4.5,
		Idols:          []models.JavIdol{idol},
	}
	if err := gormDB.Create(&jav).Error; err != nil {
		t.Fatalf("create jav: %v", err)
	}
	if err := gormDB.Exec("INSERT INTO jav_tag_map (jav_id, jav_tag_id, provider) VALUES (?, ?, ?)", jav.ID, tag.ID, int(metadata.ProviderJavBus)).Error; err != nil {
		t.Fatalf("link jav tag: %v", err)
	}

	video := models.Video{
		Fingerprint: "fp-vr-1",
		Size:        int64(len(vrData)),
		DurationSec: 3600,
		MediaInfo: models.MediaInfo{
			Version:    models.MediaInfoVersion,
			Container:  "mp4",
			VideoCodec: "hevc",
			AudioCodec: "aac",
			Width:      4096,
			Height:     2048,
			FPS:        60,
		},
	}
	if err := gormDB.Create(&video).Error; err != nil {
		t.Fatalf("create video: %v", err)
	}
	loc := models.VideoLocation{
		VideoID:      video.ID,
		DirectoryID:  dir.ID,
		RelativePath: vrName,
		Filename:     vrName,
		ModifiedAt:   time.Now().UTC(),
		JavID:        &jav.ID,
	}
	if err := gormDB.Create(&loc).Error; err != nil {
		t.Fatalf("create location: %v", err)
	}

	plainVid := models.Video{
		Fingerprint: "fp-plain-1",
		Size:        16,
		DurationSec: 120,
		MediaInfo: models.MediaInfo{
			Version:    models.MediaInfoVersion,
			Container:  "mp4",
			VideoCodec: "h264",
			AudioCodec: "aac",
			Width:      1920,
			Height:     1080,
		},
	}
	if err := gormDB.Create(&plainVid).Error; err != nil {
		t.Fatalf("create plain video: %v", err)
	}
	plainLoc := models.VideoLocation{
		VideoID:      plainVid.ID,
		DirectoryID:  dir.ID,
		RelativePath: plainName,
		Filename:     plainName,
		ModifiedAt:   time.Now().UTC(),
	}
	if err := gormDB.Create(&plainLoc).Error; err != nil {
		t.Fatalf("create plain location: %v", err)
	}

	// Non-VR-code JAV tagged with "VR専用" should appear in VR 专区.
	vrOnlyTag := models.JavTag{Name: "VR専用", IsUser: false}
	if err := gormDB.Create(&vrOnlyTag).Error; err != nil {
		t.Fatalf("create vrOnlyTag: %v", err)
	}
	vrTagJav := models.Jav{Code: "CBIKMV-036", Title: "Tagged VR Work"}
	if err := gormDB.Create(&vrTagJav).Error; err != nil {
		t.Fatalf("create vrTagJav: %v", err)
	}
	if err := gormDB.Exec("INSERT INTO jav_tag_map (jav_id, jav_tag_id, provider) VALUES (?, ?, ?)", vrTagJav.ID, vrOnlyTag.ID, int(metadata.ProviderJavBus)).Error; err != nil {
		t.Fatalf("link vrTagJav tag: %v", err)
	}
	vrTagName := "cbikmv-036.mp4"
	if err := os.WriteFile(filepath.Join(mediaDir, vrTagName), []byte("vr-tag-bytes"), 0o644); err != nil {
		t.Fatalf("write vr tag video: %v", err)
	}
	vrTagVid := models.Video{Fingerprint: "fp-vr-tag", Size: 12, DurationSec: 1800}
	if err := gormDB.Create(&vrTagVid).Error; err != nil {
		t.Fatalf("create vrTagVid: %v", err)
	}
	if err := gormDB.Create(&models.VideoLocation{
		VideoID: vrTagVid.ID, DirectoryID: dir.ID, RelativePath: vrTagName, Filename: vrTagName, ModifiedAt: time.Now().UTC(), JavID: &vrTagJav.ID,
	}).Error; err != nil {
		t.Fatalf("create vrTagLoc: %v", err)
	}

	// Regular 2D JAV with lowercase "vr" inside "Lover" must NOT appear in VR 专区.
	loverTag := models.JavTag{Name: "Lover", IsUser: false}
	if err := gormDB.Create(&loverTag).Error; err != nil {
		t.Fatalf("create loverTag: %v", err)
	}
	nonVRJav := models.Jav{Code: "SONE-001", Title: "Regular 2D Work"}
	if err := gormDB.Create(&nonVRJav).Error; err != nil {
		t.Fatalf("create nonVRJav: %v", err)
	}
	if err := gormDB.Exec("INSERT INTO jav_tag_map (jav_id, jav_tag_id, provider) VALUES (?, ?, ?)", nonVRJav.ID, loverTag.ID, int(metadata.ProviderJavBus)).Error; err != nil {
		t.Fatalf("link nonVRJav tag: %v", err)
	}
	nonVRName := "sone-001.mp4"
	if err := os.WriteFile(filepath.Join(mediaDir, nonVRName), []byte("non-vr-bytes"), 0o644); err != nil {
		t.Fatalf("write non-vr video: %v", err)
	}
	nonVRVid := models.Video{Fingerprint: "fp-non-vr", Size: 12, DurationSec: 1800}
	if err := gormDB.Create(&nonVRVid).Error; err != nil {
		t.Fatalf("create nonVRVid: %v", err)
	}
	if err := gormDB.Create(&models.VideoLocation{
		VideoID: nonVRVid.ID, DirectoryID: dir.ID, RelativePath: nonVRName, Filename: nonVRName, ModifiedAt: time.Now().UTC(), JavID: &nonVRJav.ID,
	}).Error; err != nil {
		t.Fatalf("create nonVRLoc: %v", err)
	}

	// Unscraped VR video should appear in VR 其它视频.
	vrPlainName := "sample_180_LR.mp4"
	if err := os.WriteFile(filepath.Join(mediaDir, vrPlainName), []byte("vr-plain-bytes"), 0o644); err != nil {
		t.Fatalf("write vr plain clip: %v", err)
	}
	vrPlainVid := models.Video{Fingerprint: "fp-vr-plain", Size: 14, DurationSec: 300}
	if err := gormDB.Create(&vrPlainVid).Error; err != nil {
		t.Fatalf("create vrPlainVid: %v", err)
	}
	if err := gormDB.Create(&models.VideoLocation{
		VideoID: vrPlainVid.ID, DirectoryID: dir.ID, RelativePath: vrPlainName, Filename: vrPlainName, ModifiedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("create vrPlainLoc: %v", err)
	}

	favGroup, err := store.CreateJavFavoriteGroup(ctx, db.JavFavoriteEntityJav, "VR 精选")
	if err != nil {
		t.Fatalf("create favorite group: %v", err)
	}
	if _, err := store.AddJavsToFavoriteGroups(ctx, []int64{jav.ID}, []int64{favGroup.ID}); err != nil {
		t.Fatalf("add favorite: %v", err)
	}

	studioID := studio.ID
	presetName := "VRStudio 精选"
	preset, err := store.SaveJavFilterPreset(ctx, 0, &presetName, &models.JavPresetFilters{StudioID: &studioID})
	if err != nil {
		t.Fatalf("create preset: %v", err)
	}

	auth := &fakeAuth{password: "secret", version: 1}
	handler, err := NewHandler(ctx, store, auth)
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}
	return &testFixture{
		gormDB:    gormDB,
		store:     store,
		auth:      auth,
		handler:   handler,
		dirPath:   mediaDir,
		dataDir:   dataDir,
		coverDir:  coverDir,
		avatarDir: avatarDir,
		jav:       jav,
		video:     video,
		loc:       loc,
		plainVid:  plainVid,
		plainLoc:  plainLoc,
		idol:      idol,
		studio:    studio,
		tag:       tag,
		favGroup:  favGroup,
		preset:    preset,
	}
}

func (fixture *testFixture) request(method, target string, body any, token string, headers map[string]string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, target, reader)
	req.RemoteAddr = "192.168.1.50:54321"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	for headerKey, headerVal := range headers {
		req.Header.Set(headerKey, headerVal)
	}
	rec := httptest.NewRecorder()
	fixture.handler.ServeHTTP(rec, req)
	return rec
}

func (fixture *testFixture) login(t *testing.T) string {
	t.Helper()
	rec := fixture.request(http.MethodPost, "/Users/AuthenticateByName", map[string]string{
		"Username": "admin",
		"Pw":       "secret",
	}, "", map[string]string{
		"X-Emby-Authorization": `MediaBrowser Client="SKYBOX", Device="Quest 3", DeviceId="quest-3-abc", Version="2.1.0"`,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", rec.Code, rec.Body)
	}
	var result AuthenticationResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode login: %v", err)
	}
	if result.AccessToken == "" || result.ServerId == "" || result.User.Id == "" {
		t.Fatalf("incomplete login response: %+v", result)
	}
	return result.AccessToken
}

func TestIDCodecRoundTripAndTamperRejection(t *testing.T) {
	codec, err := NewIDCodec([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("new codec: %v", err)
	}
	encoded := codec.Encode(KindJav, 42)
	if len(encoded) != 32 {
		t.Fatalf("encoded len=%d, want 32", len(encoded))
	}
	kind, id, ok := codec.Decode(encoded)
	if !ok || kind != KindJav || id != 42 {
		t.Fatalf("decode=%v kind=%d id=%d", ok, kind, id)
	}
	// Accept hyphenated UUID representation and uppercase hex.
	hyphenated := strings.ToUpper(encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:])
	kind, id, ok = codec.Decode(hyphenated)
	if !ok || kind != KindJav || id != 42 {
		t.Fatalf("decode hyphenated=%v kind=%d id=%d", ok, kind, id)
	}
	if _, _, ok := codec.Decode(strings.Repeat("a", 32)); ok {
		t.Fatal("expected tampered GUID to fail decode")
	}
	if _, _, ok := codec.Decode("not-a-guid"); ok {
		t.Fatal("expected invalid GUID to fail decode")
	}
}

func TestExtractClientAuthFormats(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/Items?api_key=qtok", nil)
	req.Header.Set("Authorization", `MediaBrowser Client="SKYBOX", Device="Meta Quest", DeviceId="dev1", Version="2.1", Token="htok"`)
	auth := ExtractClientAuth(req)
	if auth.Client != "SKYBOX" || auth.Device != "Meta Quest" || auth.DeviceID != "dev1" || auth.Version != "2.1" || auth.Token != "htok" {
		t.Fatalf("unexpected auth: %+v", auth)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/Items?api_key=qtok", nil)
	if got := ExtractClientAuth(req2).Token; got != "qtok" {
		t.Fatalf("query token=%q, want qtok", got)
	}
}

func TestAuthTokenRevocationAndPublicEndpoints(t *testing.T) {
	fixture := setupFixture(t)
	if rec := fixture.request(http.MethodGet, "/System/Info/Public", nil, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("public info status=%d", rec.Code)
	}
	if rec := fixture.request(http.MethodGet, "/emby/System/Ping", nil, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("ping status=%d", rec.Code)
	}
	if rec := fixture.request(http.MethodGet, "/QuickConnect/Enabled", nil, "", nil); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "false" {
		t.Fatalf("quickconnect status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := fixture.request(http.MethodGet, "/UserViews", nil, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed views status=%d, want 401", rec.Code)
	}
	if rec := fixture.request(http.MethodPost, "/Users/AuthenticateByName", map[string]string{"Username": "other", "Pw": "secret"}, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong user status=%d, want 401", rec.Code)
	}
	if rec := fixture.request(http.MethodPost, "/Users/AuthenticateByName", map[string]string{"Username": "admin", "Pw": "wrong"}, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password status=%d, want 401", rec.Code)
	}

	javGUID := fixture.handler.ids.Encode(KindJav, fixture.jav.ID)
	// Downloads and DELETE endpoints require authentication.
	if rec := fixture.request(http.MethodGet, "/Items/"+javGUID+"/Download", nil, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed download status=%d, want 401", rec.Code)
	}
	if rec := fixture.request(http.MethodDelete, "/Items/"+javGUID, nil, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed delete status=%d, want 401", rec.Code)
	}

	token := fixture.login(t)
	if rec := fixture.request(http.MethodGet, "/UserViews", nil, token, nil); rec.Code != http.StatusOK {
		t.Fatalf("authed views status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := fixture.request(http.MethodGet, "/Items/"+javGUID+"/Download", nil, token, nil); rec.Code != http.StatusOK {
		t.Fatalf("authed download status=%d, want 200", rec.Code)
	}
	if rec := fixture.request(http.MethodDelete, "/Items/"+javGUID, nil, token, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("delete item status=%d, want 403", rec.Code)
	}

	// Non-destructive DELETE endpoints succeed without mutating JavBoss favorites or files.
	if rec := fixture.request(http.MethodDelete, "/Users/"+fixture.handler.userID+"/FavoriteItems/"+javGUID, nil, token, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete favorite status=%d body=%s", rec.Code, rec.Body)
	}
	fixture.handler.playback.SetResumePosition(fixture.loc.ID, 60*ticksPerSecond, 3600*ticksPerSecond)
	if rec := fixture.request(http.MethodDelete, "/Users/"+fixture.handler.userID+"/PlayedItems/"+javGUID, nil, token, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete played status=%d body=%s", rec.Code, rec.Body)
	}
	if got := fixture.handler.playback.ResumePosition(fixture.loc.ID); got != 0 {
		t.Fatalf("expected resume cleared after DELETE PlayedItems, got %d", got)
	}
	if rec := fixture.request(http.MethodDelete, "/Videos/ActiveEncodings", nil, token, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete active encodings status=%d, want 204", rec.Code)
	}
	// Favorite mapping in JavBoss remains untouched.
	stillFav, err := fixture.store.GetJav(context.Background(), fixture.jav.ID, nil)
	if err != nil || stillFav == nil || stillFav.FavoriteCount != 1 {
		t.Fatalf("expected favorite preserved in DB, got %+v err=%v", stillFav, err)
	}

	// Capture DirectStreamUrl (embeds api_key) before password rotation.
	pbRec := fixture.request(http.MethodPost, "/Items/"+javGUID+"/PlaybackInfo", map[string]any{}, token, nil)
	if pbRec.Code != http.StatusOK {
		t.Fatalf("playback info status=%d body=%s", pbRec.Code, pbRec.Body)
	}
	var pb PlaybackInfoResponse
	if err := json.Unmarshal(pbRec.Body.Bytes(), &pb); err != nil || len(pb.MediaSources) != 1 {
		t.Fatalf("decode playback info: err=%v pb=%+v", err, pb)
	}
	streamURL := pb.MediaSources[0].DirectStreamUrl
	if rec := fixture.request(http.MethodGet, streamURL, nil, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("stream with valid token status=%d, want 200", rec.Code)
	}

	// Rotating the password increments sessionVersion and revokes existing Jellyfin tokens and tokenized stream URLs.
	fixture.auth.rotatePassword("new-secret")
	if rec := fixture.request(http.MethodGet, "/UserViews", nil, token, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token status=%d, want 401", rec.Code)
	}
	if rec := fixture.request(http.MethodGet, streamURL, nil, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked DirectStreamUrl status=%d, want 401", rec.Code)
	}
	// Tokenless stream requests addressed by unguessable AES-128 GUID remain compatible for native decoders.
	if rec := fixture.request(http.MethodGet, "/Videos/"+javGUID+"/stream?static=true", nil, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("tokenless stream status=%d, want 200", rec.Code)
	}
}

func TestViewsItemsLatestSearchAndMetadataEndpoints(t *testing.T) {
	fixture := setupFixture(t)
	token := fixture.login(t)

	viewsRec := fixture.request(http.MethodGet, "/UserViews", nil, token, nil)
	if viewsRec.Code != http.StatusOK {
		t.Fatalf("views status=%d body=%s", viewsRec.Code, viewsRec.Body)
	}
	var views ItemsResult
	if err := json.Unmarshal(viewsRec.Body.Bytes(), &views); err != nil {
		t.Fatalf("decode views: %v", err)
	}
	if len(views.Items) != 8 {
		t.Fatalf("got %d views, want 8 (VR JAV, VR Idols, VR Videos, All JAV, All Idols, All Videos, Favorite, Preset): %+v", len(views.Items), views.Items)
	}
	if views.Items[0].Name != "VR 专区" || views.Items[1].Name != "VR 女优" || views.Items[2].Name != "VR 其它视频" ||
		views.Items[3].Name != "全部 JAV" || views.Items[4].Name != "全部女优" || views.Items[5].Name != "全部视频" {
		t.Fatalf("unexpected leading views: %q, %q, %q, %q, %q, %q",
			views.Items[0].Name, views.Items[1].Name, views.Items[2].Name,
			views.Items[3].Name, views.Items[4].Name, views.Items[5].Name)
	}
	vrJavID := fixture.handler.ids.Encode(KindView, ViewVRJav)
	vrVideosID := fixture.handler.ids.Encode(KindView, ViewVRVideos)
	allJavID := fixture.handler.ids.Encode(KindView, ViewAllJav)
	allVideosID := fixture.handler.ids.Encode(KindView, ViewAllVideos)
	favViewID := fixture.handler.ids.Encode(KindFavoriteGroup, fixture.favGroup.ID)
	presetViewID := fixture.handler.ids.Encode(KindPreset, fixture.preset.ID)

	for _, tc := range []struct {
		name  string
		query string
		want  int64
	}{
		{"vr jav", "/Items?ParentId=" + vrJavID + "&Recursive=true", 2},
		{"vr videos", "/Items?ParentId=" + vrVideosID + "&Recursive=true", 1},
		{"vr videos with person filter", "/Items?ParentId=" + vrVideosID + "&PersonIds=" + fixture.handler.ids.Encode(KindIdol, fixture.idol.ID), 0},
		{"all jav", "/Items?ParentId=" + allJavID + "&Recursive=true", 3},
		{"all videos", "/Items?ParentId=" + allVideosID + "&Recursive=true", 5},
		{"favorite group view", "/Items?ParentId=" + favViewID + "&Recursive=true", 1},
		{"preset view", "/Items?ParentId=" + presetViewID + "&Recursive=true", 1},
		{"filter favorite", "/Items?Recursive=true&Filters=IsFavorite", 1},
		{"filter year match", "/Items?Recursive=true&Years=2025", 1},
		{"filter year miss", "/Items?Recursive=true&Years=2020", 0},
		{"filter played and unplayed conflict", "/Items?Recursive=true&Filters=IsPlayed,IsUnplayed", 0},
		{"search code", "/Items?Recursive=true&SearchTerm=3DSVR-0123", 1},
		{"search person", "/Items?Recursive=true&PersonIds=" + fixture.handler.ids.Encode(KindIdol, fixture.idol.ID), 1},
		{"search genre", "/Items?Recursive=true&GenreIds=" + fixture.handler.ids.Encode(KindTag, fixture.tag.ID), 1},
		{"search studio", "/Items?Recursive=true&StudioIds=" + fixture.handler.ids.Encode(KindStudio, fixture.studio.ID), 1},
		{"include item types movie", "/Items?Recursive=true&IncludeItemTypes=Movie", 3},
		{"include item types series empty", "/Items?Recursive=true&IncludeItemTypes=Series", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := fixture.request(http.MethodGet, tc.query, nil, token, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
			}
			var res ItemsResult
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if res.TotalRecordCount != tc.want {
				t.Fatalf("total=%d, want %d (items=%d)", res.TotalRecordCount, tc.want, len(res.Items))
			}
		})
	}

	// Verify VR 专区 contains 3DSVR-0123 and CBIKMV-036 and excludes SONE-001.
	vrJavRec := fixture.request(http.MethodGet, "/Items?ParentId="+vrJavID+"&Recursive=true", nil, token, nil)
	var vrJavRes ItemsResult
	if err := json.Unmarshal(vrJavRec.Body.Bytes(), &vrJavRes); err != nil {
		t.Fatalf("decode vr jav: %v", err)
	}
	vrJavNames := make(map[string]bool)
	for _, item := range vrJavRes.Items {
		vrJavNames[item.SortName] = true
	}
	if !vrJavNames["3DSVR-0123"] || !vrJavNames["CBIKMV-036"] || vrJavNames["SONE-001"] {
		t.Fatalf("unexpected VR 专区 items: %+v", vrJavNames)
	}

	// Verify 全部视频 hydrates Studio, People, Genres, and IsFavorite on JAV-linked items.
	allVidRec := fixture.request(http.MethodGet, "/Items?ParentId="+allVideosID+"&Recursive=true", nil, token, nil)
	var allVidRes ItemsResult
	if err := json.Unmarshal(allVidRec.Body.Bytes(), &allVidRes); err != nil {
		t.Fatalf("decode all videos: %v", err)
	}
	foundHydratedJav := false
	for _, item := range allVidRes.Items {
		if strings.HasPrefix(item.Name, "3DSVR-0123") {
			foundHydratedJav = true
			if len(item.Studios) != 1 || len(item.People) != 1 || len(item.Genres) != 1 || item.UserData == nil || !item.UserData.IsFavorite {
				t.Fatalf("expected hydrated metadata on 全部视频 JAV item, got studios=%+v people=%+v genres=%+v userData=%+v",
					item.Studios, item.People, item.Genres, item.UserData)
			}
		}
	}
	if !foundHydratedJav {
		t.Fatalf("missing 3DSVR-0123 in 全部视频: %+v", allVidRes.Items)
	}

	// Verify VR 其它视频 contains only sample_180_LR.mp4.
	vrVidRec := fixture.request(http.MethodGet, "/Items?ParentId="+vrVideosID+"&Recursive=true", nil, token, nil)
	var vrVidRes ItemsResult
	if err := json.Unmarshal(vrVidRec.Body.Bytes(), &vrVidRes); err != nil {
		t.Fatalf("decode vr videos: %v", err)
	}
	if len(vrVidRes.Items) != 1 || vrVidRes.Items[0].Name != "sample_180_LR.mp4" {
		t.Fatalf("unexpected VR 其它视频 items: %+v", vrVidRes.Items)
	}

	// /Items/Counts
	countsRec := fixture.request(http.MethodGet, "/Items/Counts", nil, token, nil)
	if countsRec.Code != http.StatusOK {
		t.Fatalf("counts status=%d body=%s", countsRec.Code, countsRec.Body)
	}
	var counts struct {
		MovieCount int64 `json:"MovieCount"`
		ItemCount  int64 `json:"ItemCount"`
	}
	if err := json.Unmarshal(countsRec.Body.Bytes(), &counts); err != nil {
		t.Fatalf("decode counts: %v", err)
	}
	if counts.MovieCount != 3 || counts.ItemCount != 5 {
		t.Fatalf("counts=%+v, want MovieCount=3 ItemCount=5", counts)
	}

	// /Items/Latest must return a bare JSON array.
	latestRec := fixture.request(http.MethodGet, "/Items/Latest?ParentId="+vrJavID+"&Limit=10", nil, token, nil)
	if latestRec.Code != http.StatusOK {
		t.Fatalf("latest status=%d body=%s", latestRec.Code, latestRec.Body)
	}
	var latest []BaseItemDto
	if err := json.Unmarshal(latestRec.Body.Bytes(), &latest); err != nil {
		t.Fatalf("latest must be JSON array: %v body=%s", err, latestRec.Body)
	}
	if len(latest) != 2 {
		t.Fatalf("unexpected latest vr count: %+v", latest)
	}
	found3DSVR := false
	for _, item := range latest {
		if item.SortName == "SONE-001" {
			t.Fatalf("2D JAV leaked into VR latest: %+v", item)
		}
		if item.Name == "3DSVR-0123 中文 VR 标题" {
			found3DSVR = true
		}
	}
	if !found3DSVR {
		t.Fatalf("missing 3DSVR-0123 in VR latest: %+v", latest)
	}

	// SKYBOX 2.1.0 compatibility endpoints.
	recsRec := fixture.request(http.MethodGet, "/Movies/Recommendations?ParentId="+allJavID, nil, token, nil)
	if recsRec.Code != http.StatusOK || strings.TrimSpace(recsRec.Body.String()) != "[]" {
		t.Fatalf("recommendations status=%d body=%s", recsRec.Code, recsRec.Body)
	}
	for _, emptyItemsPath := range []string{
		"/Shows/NextUp",
		"/Shows/Upcoming",
		"/Users/" + fixture.handler.userID + "/Suggestions",
		"/Items/" + fixture.handler.ids.Encode(KindJav, fixture.jav.ID) + "/Intros",
		"/Years",
	} {
		rec := fixture.request(http.MethodGet, emptyItemsPath, nil, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", emptyItemsPath, rec.Code, rec.Body)
		}
		var res ItemsResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode %s: %v", emptyItemsPath, err)
		}
		if res.TotalRecordCount != 0 || len(res.Items) != 0 {
			t.Fatalf("%s expected empty ItemsResult, got %+v", emptyItemsPath, res)
		}
	}
	for _, okPath := range []string{
		"/Users/" + fixture.handler.userID + "/Items/Filters",
		"/Users/" + fixture.handler.userID + "/Items/Counts",
		"/DisplayPreferences/usersettings",
		"/Library/MediaFolders",
	} {
		if rec := fixture.request(http.MethodGet, okPath, nil, token, nil); rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", okPath, rec.Code, rec.Body)
		}
	}

	// POST & GET UserData updates in-memory resume position.
	javGUID := fixture.handler.ids.Encode(KindJav, fixture.jav.ID)
	udPostRec := fixture.request(http.MethodPost, "/Users/"+fixture.handler.userID+"/Items/"+javGUID+"/UserData", map[string]any{
		"PlaybackPositionTicks": 1200000000,
	}, token, nil)
	if udPostRec.Code != http.StatusOK {
		t.Fatalf("POST UserData status=%d body=%s", udPostRec.Code, udPostRec.Body)
	}
	var ud UserItemDataDto
	if err := json.Unmarshal(udPostRec.Body.Bytes(), &ud); err != nil {
		t.Fatalf("decode POST UserData: %v", err)
	}
	if ud.PlaybackPositionTicks != 1200000000 {
		t.Fatalf("POST UserData ticks=%d, want 1200000000", ud.PlaybackPositionTicks)
	}
	udGetRec := fixture.request(http.MethodGet, "/UserItems/"+javGUID+"/UserData", nil, token, nil)
	if udGetRec.Code != http.StatusOK {
		t.Fatalf("GET UserData status=%d body=%s", udGetRec.Code, udGetRec.Body)
	}
	resumeRec := fixture.request(http.MethodGet, "/UserItems/Resume", nil, token, nil)
	if resumeRec.Code != http.StatusOK {
		t.Fatalf("resume status=%d", resumeRec.Code)
	}
	var resumeRes ItemsResult
	if err := json.Unmarshal(resumeRec.Body.Bytes(), &resumeRes); err != nil {
		t.Fatalf("decode resume: %v", err)
	}
	if resumeRes.TotalRecordCount != 1 || resumeRes.Items[0].UserData.PlaybackPositionTicks != 1200000000 {
		t.Fatalf("unexpected resume after POST UserData: %+v", resumeRes)
	}

	// /Search/Hints
	hintsRec := fixture.request(http.MethodGet, "/Search/Hints?SearchTerm=3DSVR", nil, token, nil)
	if hintsRec.Code != http.StatusOK {
		t.Fatalf("hints status=%d body=%s", hintsRec.Code, hintsRec.Body)
	}
	var hints SearchHintsResult
	if err := json.Unmarshal(hintsRec.Body.Bytes(), &hints); err != nil {
		t.Fatalf("decode hints: %v", err)
	}
	if hints.TotalRecordCount != 1 {
		t.Fatalf("hints total=%d, want 1", hints.TotalRecordCount)
	}

	// /Genres, /Studios, /Persons
	for _, tc := range []struct {
		endpoint string
		want     int64
	}{
		{"/Genres", 3},
		{"/Studios", 1},
		{"/Persons", 1},
	} {
		rec := fixture.request(http.MethodGet, tc.endpoint, nil, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", tc.endpoint, rec.Code, rec.Body)
		}
		var res ItemsResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode %s: %v", tc.endpoint, err)
		}
		if res.TotalRecordCount != tc.want {
			t.Fatalf("%s total=%d, want %d", tc.endpoint, res.TotalRecordCount, tc.want)
		}
	}
	personByNameRec := fixture.request(http.MethodGet, "/Persons/测试女优", nil, token, nil)
	if personByNameRec.Code != http.StatusOK {
		t.Fatalf("person by chinese name status=%d body=%s", personByNameRec.Code, personByNameRec.Body)
	}
	var personByName BaseItemDto
	if err := json.Unmarshal(personByNameRec.Body.Bytes(), &personByName); err != nil {
		t.Fatalf("decode person by name: %v", err)
	}
	if personByName.OriginalTitle != "Test Idol" || personByName.ChildCount != 1 || personByName.ImageTags["Primary"] == "" {
		t.Fatalf("unexpected person by name dto: %+v", personByName)
	}
	// /Persons/{name}/Images/Primary requires auth.
	if rec := fixture.request(http.MethodGet, "/Persons/测试女优/Images/Primary", nil, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed person image status=%d, want 401", rec.Code)
	}
	if rec := fixture.request(http.MethodGet, "/Persons/测试女优/Images/Primary", nil, token, nil); rec.Code != http.StatusOK {
		t.Fatalf("authed person image status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestImagesStreamingSubtitlesAndPlaybackTracking(t *testing.T) {
	fixture := setupFixture(t)
	token := fixture.login(t)
	javGUID := fixture.handler.ids.Encode(KindJav, fixture.jav.ID)

	// Image endpoints work with valid unguessable GUID (and reject tampered GUID).
	if rec := fixture.request(http.MethodGet, "/Items/"+javGUID+"/Images/Primary", nil, "", nil); rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("fake-cover")) {
		t.Fatalf("cover status=%d len=%d", rec.Code, rec.Body.Len())
	}
	if rec := fixture.request(http.MethodGet, "/Items/"+strings.Repeat("b", 32)+"/Images/Primary", nil, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("tampered image GUID status=%d, want 404", rec.Code)
	}

	// PlaybackInfo preserves real VR filename and exposes local sidecar subtitle.
	pbRec := fixture.request(http.MethodPost, "/Items/"+javGUID+"/PlaybackInfo", map[string]any{}, token, nil)
	if pbRec.Code != http.StatusOK {
		t.Fatalf("playback info status=%d body=%s", pbRec.Code, pbRec.Body)
	}
	var pb PlaybackInfoResponse
	if err := json.Unmarshal(pbRec.Body.Bytes(), &pb); err != nil {
		t.Fatalf("decode playback info: %v", err)
	}
	if len(pb.MediaSources) != 1 {
		t.Fatalf("media sources=%d, want 1", len(pb.MediaSources))
	}
	src := pb.MediaSources[0]
	if src.Path != "3DSVR-0123_180_LR.mp4" || src.Name != "3DSVR-0123_180_LR.mp4" {
		t.Fatalf("VR filename not preserved: path=%q name=%q", src.Path, src.Name)
	}
	if !src.SupportsDirectPlay || src.SupportsTranscoding {
		t.Fatalf("unexpected playback flags: %+v", src)
	}

	var subURL string
	for _, stream := range src.MediaStreams {
		if stream.Type == "Subtitle" {
			subURL = stream.DeliveryUrl
		}
	}
	if subURL == "" {
		t.Fatalf("expected external subtitle stream in %+v", src.MediaStreams)
	}
	srtRec := fixture.request(http.MethodGet, subURL, nil, "", nil)
	if srtRec.Code != http.StatusOK || !strings.Contains(srtRec.Body.String(), "你好 VR") {
		t.Fatalf("srt status=%d body=%s", srtRec.Code, srtRec.Body)
	}
	vttURL := strings.Replace(subURL, "Stream.srt", "Stream.vtt", 1)
	vttRec := fixture.request(http.MethodGet, vttURL, nil, "", nil)
	if vttRec.Code != http.StatusOK || !strings.HasPrefix(vttRec.Body.String(), "WEBVTT") {
		t.Fatalf("vtt status=%d body=%s", vttRec.Code, vttRec.Body)
	}

	// Range streaming returns 206 Partial Content.
	rangeRec := fixture.request(http.MethodGet, src.DirectStreamUrl, nil, "", map[string]string{"Range": "bytes=16-23"})
	if rangeRec.Code != http.StatusPartialContent || rangeRec.Body.String() != "VR-VIDEO" {
		t.Fatalf("range stream status=%d body=%q", rangeRec.Code, rangeRec.Body.String())
	}

	// Playback reporting updates play count, watched time, and resume list.
	now := time.Now()
	fixture.handler.playback.now = func() time.Time { return now }
	headers := map[string]string{"X-Emby-Authorization": `MediaBrowser DeviceId="quest-test"`}
	if rec := fixture.request(http.MethodPost, "/Sessions/Playing", map[string]any{
		"ItemId":        javGUID,
		"MediaSourceId": src.Id,
		"PlaySessionId": "sess-1",
		"PositionTicks": 0,
	}, token, headers); rec.Code != http.StatusNoContent {
		t.Fatalf("playing status=%d", rec.Code)
	}
	// Duplicate /Sessions/Playing for the same session & video must not double-increment PlayCount.
	if rec := fixture.request(http.MethodPost, "/Sessions/Playing", map[string]any{
		"ItemId":        javGUID,
		"MediaSourceId": src.Id,
		"PlaySessionId": "sess-1",
		"PositionTicks": 10 * ticksPerSecond,
	}, token, headers); rec.Code != http.StatusNoContent {
		t.Fatalf("duplicate playing status=%d", rec.Code)
	}
	now = now.Add(2 * time.Second)
	if rec := fixture.request(http.MethodPost, "/Sessions/Playing/Progress", map[string]any{
		"ItemId":        javGUID,
		"MediaSourceId": src.Id,
		"PlaySessionId": "sess-1",
		"PositionTicks": 60 * ticksPerSecond,
		"IsPaused":      false,
	}, token, headers); rec.Code != http.StatusNoContent {
		t.Fatalf("progress status=%d", rec.Code)
	}
	resumeRec := fixture.request(http.MethodGet, "/UserItems/Resume", nil, token, nil)
	if resumeRec.Code != http.StatusOK {
		t.Fatalf("resume status=%d", resumeRec.Code)
	}
	var resume ItemsResult
	if err := json.Unmarshal(resumeRec.Body.Bytes(), &resume); err != nil {
		t.Fatalf("decode resume: %v", err)
	}
	if resume.TotalRecordCount != 1 || resume.Items[0].UserData.PlaybackPositionTicks != 60*ticksPerSecond {
		t.Fatalf("unexpected resume: %+v", resume)
	}
	now = now.Add(2 * time.Second)
	if rec := fixture.request(http.MethodPost, "/Sessions/Playing/Stopped", map[string]any{
		"ItemId":        javGUID,
		"MediaSourceId": src.Id,
		"PlaySessionId": "sess-1",
		"PositionTicks": 3500 * ticksPerSecond, // >= 90% of 3600s clears resume
	}, token, headers); rec.Code != http.StatusNoContent {
		t.Fatalf("stopped status=%d", rec.Code)
	}
	if got := fixture.handler.playback.ResumePosition(fixture.loc.ID); got != 0 {
		t.Fatalf("expected resume cleared after completion, got %d", got)
	}
	updatedVid, err := fixture.store.GetVideo(context.Background(), fixture.video.ID)
	if err != nil {
		t.Fatalf("get video: %v", err)
	}
	if updatedVid.PlayCount != 1 {
		t.Fatalf("play count=%d, want 1", updatedVid.PlayCount)
	}
	if updatedVid.WatchedMS != 4000 {
		t.Fatalf("video watched_ms=%d, want 4000", updatedVid.WatchedMS)
	}
	updatedJav, err := fixture.store.GetJav(context.Background(), fixture.jav.ID, nil)
	if err != nil {
		t.Fatalf("get jav: %v", err)
	}
	if updatedJav.WatchedMS != 4000 {
		t.Fatalf("jav watched_ms=%d, want 4000", updatedJav.WatchedMS)
	}
}

func TestManagerLiveToggleRebindAndRollback(t *testing.T) {
	freePort := func(t *testing.T) int {
		t.Helper()
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("find free port: %v", err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		_ = listener.Close()
		return port
	}

	manager := NewManager(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	manager.listen = func(network, addr string) (net.Listener, error) {
		_, port, _ := net.SplitHostPort(addr)
		return net.Listen(network, net.JoinHostPort("127.0.0.1", port))
	}
	t.Cleanup(manager.Close)

	port1 := freePort(t)
	saved := false
	if err := manager.Update(true, port1, func() error {
		saved = true
		return nil
	}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	running, gotPort, lastErr := manager.Status()
	if !saved || !running || gotPort != port1 || lastErr != "" {
		t.Fatalf("status=%v port=%d err=%q saved=%v", running, gotPort, lastErr, saved)
	}

	// Binding an already-occupied port returns ErrBindFailed.
	occupiedListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy port: %v", err)
	}
	defer occupiedListener.Close()
	occupiedPort := occupiedListener.Addr().(*net.TCPAddr).Port
	if err := manager.Update(true, occupiedPort, func() error {
		t.Fatal("save must not be called when bind fails")
		return nil
	}); !errors.Is(err, ErrBindFailed) {
		t.Fatalf("occupied port err=%v, want ErrBindFailed", err)
	}

	// Failed save rolls back without switching ports.
	port2 := freePort(t)
	if err := manager.Update(true, port2, func() error {
		return errors.New("db write failed")
	}); err == nil {
		t.Fatal("expected save error")
	}
	running, gotPort, _ = manager.Status()
	if !running || gotPort != port1 {
		t.Fatalf("after rollback running=%v port=%d, want true/%d", running, gotPort, port1)
	}

	// Rebind succeeds to port2.
	if err := manager.Update(true, port2, func() error { return nil }); err != nil {
		t.Fatalf("rebind: %v", err)
	}
	running, gotPort, _ = manager.Status()
	if !running || gotPort != port2 {
		t.Fatalf("after rebind running=%v port=%d, want true/%d", running, gotPort, port2)
	}

	// Disable stops listener.
	if err := manager.Update(false, port2, func() error { return nil }); err != nil {
		t.Fatalf("disable: %v", err)
	}
	running, _, _ = manager.Status()
	if running {
		t.Fatal("expected manager stopped after disable")
	}

	// Updates after Close are rejected with http.ErrServerClosed.
	manager.Close()
	if err := manager.Update(true, port2, func() error {
		t.Fatal("save must not be called after Close")
		return nil
	}); !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("update after close err=%v, want http.ErrServerClosed", err)
	}
}

func TestMultiPartJavItemsPlaybackAndPagination(t *testing.T) {
	fixture := setupFixture(t)
	token := fixture.login(t)

	// Find active directory ID from the fixture.
	var dir models.Directory
	if err := fixture.gormDB.First(&dir).Error; err != nil {
		t.Fatalf("find dir: %v", err)
	}

	multiJav := models.Jav{
		Code:     "KAVR-528",
		Title:    "Multi Part VR Original",
		ZhTitle:  "多集 VR 测试",
		StudioID: &fixture.studio.ID,
		Idols:    []models.JavIdol{fixture.idol},
	}
	if err := fixture.gormDB.Create(&multiJav).Error; err != nil {
		t.Fatalf("create multiJav: %v", err)
	}
	if err := fixture.gormDB.Exec("INSERT INTO jav_tag_map (jav_id, jav_tag_id, provider) VALUES (?, ?, ?)", multiJav.ID, fixture.tag.ID, int(metadata.ProviderJavBus)).Error; err != nil {
		t.Fatalf("link multiJav tag: %v", err)
	}
	coverData := append([]byte("\x89PNG\r\n\x1a\nkavr-cover"), bytes.Repeat([]byte("c"), 5*1024)...)
	if err := os.WriteFile(filepath.Join(fixture.coverDir, "kavr-528.png"), coverData, 0o644); err != nil {
		t.Fatalf("write kavr cover: %v", err)
	}

	addPart := func(fp, filename, payload, srtText string) models.VideoLocation {
		if err := os.WriteFile(filepath.Join(fixture.dirPath, filename), []byte(payload), 0o644); err != nil {
			t.Fatalf("write %s: %v", filename, err)
		}
		srtName := strings.TrimSuffix(filename, ".mp4") + ".zh-CN.srt"
		srt := "1\n00:00:01,000 --> 00:00:03,000\n" + srtText + "\n"
		if err := os.WriteFile(filepath.Join(fixture.dirPath, srtName), []byte(srt), 0o644); err != nil {
			t.Fatalf("write %s: %v", srtName, err)
		}
		video := models.Video{
			Fingerprint: fp,
			Size:        int64(len(payload)),
			DurationSec: 1800,
			MediaInfo: models.MediaInfo{
				Version:    models.MediaInfoVersion,
				Container:  "mp4",
				VideoCodec: "hevc",
				AudioCodec: "aac",
				Width:      4096,
				Height:     2048,
			},
		}
		if err := fixture.gormDB.Create(&video).Error; err != nil {
			t.Fatalf("create video %s: %v", fp, err)
		}
		loc := models.VideoLocation{
			VideoID:      video.ID,
			DirectoryID:  dir.ID,
			RelativePath: filename,
			Filename:     filename,
			ModifiedAt:   time.Now().UTC(),
			JavID:        &multiJav.ID,
		}
		if err := fixture.gormDB.Create(&loc).Error; err != nil {
			t.Fatalf("create loc %s: %v", filename, err)
		}
		return loc
	}

	// Insert part 2 first to confirm natural filename ordering.
	part2Name := "KAVR-528_2_180_LR.mp4"
	part1Name := "KAVR-528_1_180_LR.mp4"
	part2Loc := addPart("fp-kavr-528-2", part2Name, "PART-TWO-PAYLOAD", "第二集字幕")
	part1Loc := addPart("fp-kavr-528-1", part1Name, "PART-ONE-PAYLOAD", "第一集字幕")
	part1ID := fixture.handler.ids.Encode(KindLocation, part1Loc.ID)
	part2ID := fixture.handler.ids.Encode(KindLocation, part2Loc.ID)

	vrJavID := fixture.handler.ids.Encode(KindView, ViewVRJav)
	allJavID := fixture.handler.ids.Encode(KindView, ViewAllJav)
	allVideosID := fixture.handler.ids.Encode(KindView, ViewAllVideos)

	checkContainsBothParts := func(t *testing.T, label string, items []BaseItemDto) {
		t.Helper()
		var idx1, idx2 = -1, -1
		for i, item := range items {
			switch item.Id {
			case part1ID:
				idx1 = i
				if item.Name != "KAVR-528 [1/2] 多集 VR 测试" {
					t.Fatalf("%s part1 name=%q", label, item.Name)
				}
			case part2ID:
				idx2 = i
				if item.Name != "KAVR-528 [2/2] 多集 VR 测试" {
					t.Fatalf("%s part2 name=%q", label, item.Name)
				}
			}
			if strings.HasPrefix(item.Name, "3DSVR-0123") && item.Name != "3DSVR-0123 中文 VR 标题" {
				t.Fatalf("%s single-part title unexpectedly badged: %q", label, item.Name)
			}
		}
		if idx1 < 0 || idx2 < 0 || idx1 >= idx2 {
			t.Fatalf("%s expected part1 before part2 (idx1=%d idx2=%d) in %+v", label, idx1, idx2, items)
		}
	}

	// VR 专区, 全部 JAV, and 全部视频 include both parts in order.
	for _, tc := range []struct {
		name      string
		query     string
		wantTotal int64
	}{
		{"VR 专区", "/Items?ParentId=" + vrJavID + "&Recursive=true", 4},
		{"全部 JAV", "/Items?ParentId=" + allJavID + "&Recursive=true", 5},
		{"全部视频", "/Items?ParentId=" + allVideosID + "&Recursive=true", 7},
	} {
		rec := fixture.request(http.MethodGet, tc.query, nil, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", tc.name, rec.Code, rec.Body)
		}
		var res ItemsResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("%s decode: %v", tc.name, err)
		}
		if res.TotalRecordCount != tc.wantTotal {
			t.Fatalf("%s total=%d, want %d", tc.name, res.TotalRecordCount, tc.wantTotal)
		}
		checkContainsBothParts(t, tc.name, res.Items)
	}

	// /Items/Latest returns both parts in order.
	latestRec := fixture.request(http.MethodGet, "/Items/Latest?ParentId="+vrJavID+"&Limit=10", nil, token, nil)
	if latestRec.Code != http.StatusOK {
		t.Fatalf("latest status=%d body=%s", latestRec.Code, latestRec.Body)
	}
	var latest []BaseItemDto
	if err := json.Unmarshal(latestRec.Body.Bytes(), &latest); err != nil {
		t.Fatalf("latest decode: %v", err)
	}
	checkContainsBothParts(t, "latest", latest)

	// /Search/Hints returns both parts.
	hintsRec := fixture.request(http.MethodGet, "/Search/Hints?SearchTerm=KAVR-528", nil, token, nil)
	if hintsRec.Code != http.StatusOK {
		t.Fatalf("hints status=%d body=%s", hintsRec.Code, hintsRec.Body)
	}
	var hints SearchHintsResult
	if err := json.Unmarshal(hintsRec.Body.Bytes(), &hints); err != nil {
		t.Fatalf("hints decode: %v", err)
	}
	if hints.TotalRecordCount != 2 || hints.SearchHints[0].Id != part1ID || hints.SearchHints[1].Id != part2ID {
		t.Fatalf("unexpected hints: %+v", hints)
	}

	// Pagination across parts returns exact TotalRecordCount and ordering.
	page1Rec := fixture.request(http.MethodGet, "/Items?SearchTerm=KAVR-528&Recursive=true&StartIndex=0&Limit=1", nil, token, nil)
	page2Rec := fixture.request(http.MethodGet, "/Items?SearchTerm=KAVR-528&Recursive=true&StartIndex=1&Limit=1", nil, token, nil)
	var page1, page2 ItemsResult
	if err := json.Unmarshal(page1Rec.Body.Bytes(), &page1); err != nil {
		t.Fatalf("page1 decode: %v", err)
	}
	if err := json.Unmarshal(page2Rec.Body.Bytes(), &page2); err != nil {
		t.Fatalf("page2 decode: %v", err)
	}
	if page1.TotalRecordCount != 2 || len(page1.Items) != 1 || page1.Items[0].Id != part1ID {
		t.Fatalf("unexpected page1: %+v", page1)
	}
	if page2.TotalRecordCount != 2 || len(page2.Items) != 1 || page2.Items[0].Id != part2ID {
		t.Fatalf("unexpected page2: %+v", page2)
	}

	// Detail endpoint for part 2 preserves ID, title, overview, metadata, and cover.
	detailRec := fixture.request(http.MethodGet, "/Users/"+fixture.handler.userID+"/Items/"+part2ID, nil, token, nil)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", detailRec.Code, detailRec.Body)
	}
	var detail BaseItemDto
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("detail decode: %v", err)
	}
	if detail.Id != part2ID || detail.Name != "KAVR-528 [2/2] 多集 VR 测试" {
		t.Fatalf("unexpected detail id/name: %s / %q", detail.Id, detail.Name)
	}
	if !strings.Contains(detail.Overview, "分集: 2/2") || !strings.Contains(detail.Overview, part2Name) {
		t.Fatalf("unexpected detail overview: %q", detail.Overview)
	}
	if len(detail.Studios) != 1 || len(detail.People) != 1 || len(detail.Genres) != 1 {
		t.Fatalf("missing JAV metadata on part2 detail: studios=%+v people=%+v genres=%+v", detail.Studios, detail.People, detail.Genres)
	}

	imgRec := fixture.request(http.MethodGet, "/Items/"+part2ID+"/Images/Primary", nil, "", nil)
	if imgRec.Code != http.StatusOK || !bytes.Contains(imgRec.Body.Bytes(), []byte("kavr-cover")) {
		t.Fatalf("part2 cover status=%d len=%d", imgRec.Code, imgRec.Body.Len())
	}

	// PlaybackInfo, streaming, and sidecar subtitles stay isolated per part.
	for _, tc := range []struct {
		id       string
		filename string
		payload  string
		subText  string
	}{
		{part1ID, part1Name, "PART-ONE-PAYLOAD", "第一集字幕"},
		{part2ID, part2Name, "PART-TWO-PAYLOAD", "第二集字幕"},
	} {
		pbRec := fixture.request(http.MethodPost, "/Items/"+tc.id+"/PlaybackInfo", map[string]any{}, token, nil)
		if pbRec.Code != http.StatusOK {
			t.Fatalf("playback %s status=%d body=%s", tc.filename, pbRec.Code, pbRec.Body)
		}
		var pb PlaybackInfoResponse
		if err := json.Unmarshal(pbRec.Body.Bytes(), &pb); err != nil {
			t.Fatalf("decode pb %s: %v", tc.filename, err)
		}
		if len(pb.MediaSources) != 1 || pb.MediaSources[0].Name != tc.filename {
			t.Fatalf("unexpected media sources for %s: %+v", tc.filename, pb.MediaSources)
		}
		src := pb.MediaSources[0]
		streamRec := fixture.request(http.MethodGet, src.DirectStreamUrl, nil, "", nil)
		if streamRec.Code != http.StatusOK || streamRec.Body.String() != tc.payload {
			t.Fatalf("stream %s status=%d body=%q", tc.filename, streamRec.Code, streamRec.Body.String())
		}
		subURL := ""
		for _, stream := range src.MediaStreams {
			if stream.Type == "Subtitle" {
				subURL = stream.DeliveryUrl
			}
		}
		if subURL == "" {
			t.Fatalf("missing subtitle for %s", tc.filename)
		}
		srtRec := fixture.request(http.MethodGet, subURL, nil, "", nil)
		if srtRec.Code != http.StatusOK || !strings.Contains(srtRec.Body.String(), tc.subText) {
			t.Fatalf("subtitle %s status=%d body=%q", tc.filename, srtRec.Code, srtRec.Body.String())
		}
	}

	// Independent resume position on part 2 does not affect part 1.
	udPostRec := fixture.request(http.MethodPost, "/Users/"+fixture.handler.userID+"/Items/"+part2ID+"/UserData", map[string]any{
		"PlaybackPositionTicks": 300 * ticksPerSecond,
	}, token, nil)
	if udPostRec.Code != http.StatusOK {
		t.Fatalf("POST part2 UserData status=%d body=%s", udPostRec.Code, udPostRec.Body)
	}
	resumeRec := fixture.request(http.MethodGet, "/UserItems/Resume", nil, token, nil)
	if resumeRec.Code != http.StatusOK {
		t.Fatalf("resume status=%d body=%s", resumeRec.Code, resumeRec.Body)
	}
	var resume ItemsResult
	if err := json.Unmarshal(resumeRec.Body.Bytes(), &resume); err != nil {
		t.Fatalf("decode resume: %v", err)
	}
	if resume.TotalRecordCount != 1 || resume.Items[0].Id != part2ID || resume.Items[0].Name != "KAVR-528 [2/2] 多集 VR 测试" {
		t.Fatalf("unexpected resume items: %+v", resume)
	}
	ud1Rec := fixture.request(http.MethodGet, "/UserItems/"+part1ID+"/UserData", nil, token, nil)
	var ud1 UserItemDataDto
	if err := json.Unmarshal(ud1Rec.Body.Bytes(), &ud1); err != nil {
		t.Fatalf("decode part1 userdata: %v", err)
	}
	if ud1.PlaybackPositionTicks != 0 {
		t.Fatalf("part1 resume leaked: %d", ud1.PlaybackPositionTicks)
	}

	// /Items/Counts reflects both parts in MovieCount.
	countsRec := fixture.request(http.MethodGet, "/Items/Counts", nil, token, nil)
	if countsRec.Code != http.StatusOK {
		t.Fatalf("counts status=%d body=%s", countsRec.Code, countsRec.Body)
	}
	var counts struct {
		MovieCount int64 `json:"MovieCount"`
		ItemCount  int64 `json:"ItemCount"`
	}
	if err := json.Unmarshal(countsRec.Body.Bytes(), &counts); err != nil {
		t.Fatalf("decode counts: %v", err)
	}
	if counts.MovieCount != 5 || counts.ItemCount != 7 {
		t.Fatalf("counts=%+v, want MovieCount=5 ItemCount=7", counts)
	}
}

func TestActressSearchAndBrowsing(t *testing.T) {
	fixture := setupFixture(t)
	token := fixture.login(t)

	var dir models.Directory
	if err := fixture.gormDB.First(&dir).Error; err != nil {
		t.Fatalf("find dir: %v", err)
	}

	actress := models.JavIdol{
		Name:        "彩月七緒",
		ChineseName: "彩月七绪",
		RomanName:   "Ayatsuki Nao",
	}
	if err := fixture.gormDB.Create(&actress).Error; err != nil {
		t.Fatalf("create actress: %v", err)
	}
	if err := fixture.gormDB.Create(&models.JavIdolAlias{JavIdolID: actress.ID, Alias: "七绪"}).Error; err != nil {
		t.Fatalf("create actress alias: %v", err)
	}

	vrJav := models.Jav{
		Code:     "KAVR-528",
		Title:    "VR Movie Without Name",
		ZhTitle:  "VR 影片测试",
		StudioID: &fixture.studio.ID,
		Idols:    []models.JavIdol{actress},
	}
	plainJav := models.Jav{
		Code:     "SONE-888",
		Title:    "2D Movie Without Name",
		ZhTitle:  "普通影片测试",
		StudioID: &fixture.studio.ID,
		Idols:    []models.JavIdol{actress},
	}
	for _, item := range []struct {
		jav      *models.Jav
		fp       string
		filename string
	}{
		{&vrJav, "fp-actress-vr", "KAVR-528_180_LR.mp4"},
		{&plainJav, "fp-actress-2d", "SONE-888.mp4"},
	} {
		if err := fixture.gormDB.Create(item.jav).Error; err != nil {
			t.Fatalf("create jav %s: %v", item.jav.Code, err)
		}
		if err := os.WriteFile(filepath.Join(fixture.dirPath, item.filename), []byte(item.fp), 0o644); err != nil {
			t.Fatalf("write file %s: %v", item.filename, err)
		}
		vid := models.Video{Fingerprint: item.fp, Size: int64(len(item.fp)), DurationSec: 1200}
		if err := fixture.gormDB.Create(&vid).Error; err != nil {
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
		if err := fixture.gormDB.Create(&loc).Error; err != nil {
			t.Fatalf("create loc %s: %v", item.filename, err)
		}
	}

	// Cover exists for KAVR-528, while actress has NO avatar file on disk.
	coverData := append([]byte("\x89PNG\r\n\x1a\nkavr-avatar-fallback"), bytes.Repeat([]byte("a"), 5*1024)...)
	if err := os.WriteFile(filepath.Join(fixture.coverDir, "kavr-528.png"), coverData, 0o644); err != nil {
		t.Fatalf("write kavr cover: %v", err)
	}

	vrJavID := fixture.handler.ids.Encode(KindView, ViewVRJav)
	vrIdolsViewID := fixture.handler.ids.Encode(KindView, ViewVRIdols)
	allIdolsViewID := fixture.handler.ids.Encode(KindView, ViewAllIdols)
	idolGUID := fixture.handler.ids.Encode(KindIdol, actress.ID)
	vrIdolGUID := fixture.handler.ids.Encode(KindVRIdol, actress.ID)
	tagGUID := fixture.handler.ids.Encode(KindTag, fixture.tag.ID)
	studioGUID := fixture.handler.ids.Encode(KindStudio, fixture.studio.ID)

	// 1. Global search by actress Chinese name returns both VR and 2D movies.
	globalRec := fixture.request(http.MethodGet, "/Items?SearchTerm="+url.QueryEscape("彩月七绪")+"&Recursive=true", nil, token, nil)
	if globalRec.Code != http.StatusOK {
		t.Fatalf("global search status=%d body=%s", globalRec.Code, globalRec.Body)
	}
	var globalRes ItemsResult
	if err := json.Unmarshal(globalRec.Body.Bytes(), &globalRes); err != nil {
		t.Fatalf("global search decode: %v", err)
	}
	if globalRes.TotalRecordCount != 2 {
		t.Fatalf("global search total=%d, want 2 (%+v)", globalRes.TotalRecordCount, globalRes.Items)
	}

	// 2. VR 专区 search by initials, full pinyin, romaji, traditional name, and alias returns ONLY KAVR-528.
	for _, term := range []string{"cyqx", "caiyue", "Ayatsuki", "彩月七緒", "七绪"} {
		rec := fixture.request(http.MethodGet, "/Items?ParentId="+vrJavID+"&SearchTerm="+url.QueryEscape(term)+"&Recursive=true", nil, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("vr search %q status=%d body=%s", term, rec.Code, rec.Body)
		}
		var res ItemsResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("vr search %q decode: %v", term, err)
		}
		if res.TotalRecordCount != 1 || res.Items[0].SortName != "KAVR-528" {
			t.Fatalf("vr search %q got total=%d items=%+v, want KAVR-528 only", term, res.TotalRecordCount, res.Items)
		}
	}

	// 3. /Items?IncludeItemTypes=Person and /Persons?SearchTerm=cyqx return the actress.
	for _, query := range []string{
		"/Items?SearchTerm=" + url.QueryEscape("彩月") + "&IncludeItemTypes=Person&Recursive=true",
		"/Persons?SearchTerm=cyqx",
	} {
		rec := fixture.request(http.MethodGet, query, nil, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", query, rec.Code, rec.Body)
		}
		var res ItemsResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("%s decode: %v", query, err)
		}
		if res.TotalRecordCount != 1 || res.Items[0].Name != "彩月七绪" || res.Items[0].Type != "Person" {
			t.Fatalf("%s unexpected result: %+v", query, res)
		}
	}

	// 4. /Search/Hints returns both Person hint and Movie hints.
	hintsRec := fixture.request(http.MethodGet, "/Search/Hints?SearchTerm="+url.QueryEscape("彩月七绪"), nil, token, nil)
	if hintsRec.Code != http.StatusOK {
		t.Fatalf("hints status=%d body=%s", hintsRec.Code, hintsRec.Body)
	}
	var hints SearchHintsResult
	if err := json.Unmarshal(hintsRec.Body.Bytes(), &hints); err != nil {
		t.Fatalf("hints decode: %v", err)
	}
	hasPerson, hasMovie := false, false
	for _, hint := range hints.SearchHints {
		if hint.Type == "Person" && hint.Id == idolGUID {
			hasPerson = true
		}
		if hint.Type == "Movie" {
			hasMovie = true
		}
	}
	if !hasPerson || !hasMovie {
		t.Fatalf("expected both Person and Movie hints, got %+v", hints.SearchHints)
	}

	// 5. Detail endpoints for Person, Genre, and Studio return 200 OK.
	for _, tc := range []struct {
		name     string
		id       string
		wantType string
	}{
		{"person", idolGUID, "Person"},
		{"vr idol", vrIdolGUID, "Folder"},
		{"genre", tagGUID, "Genre"},
		{"studio", studioGUID, "Studio"},
	} {
		rec := fixture.request(http.MethodGet, "/Users/"+fixture.handler.userID+"/Items/"+tc.id, nil, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s detail status=%d body=%s", tc.name, rec.Code, rec.Body)
		}
		var dto BaseItemDto
		if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
			t.Fatalf("%s detail decode: %v", tc.name, err)
		}
		if dto.Type != tc.wantType {
			t.Fatalf("%s type=%q, want %q", tc.name, dto.Type, tc.wantType)
		}
	}

	// 5b. Movie detail sets PrimaryImageTag on People even when no local avatar file exists.
	vrDetailRec := fixture.request(http.MethodGet, "/Users/"+fixture.handler.userID+"/Items/"+fixture.handler.ids.Encode(KindJav, vrJav.ID), nil, token, nil)
	if vrDetailRec.Code != http.StatusOK {
		t.Fatalf("vr detail status=%d body=%s", vrDetailRec.Code, vrDetailRec.Body)
	}
	var vrDetail BaseItemDto
	if err := json.Unmarshal(vrDetailRec.Body.Bytes(), &vrDetail); err != nil {
		t.Fatalf("vr detail decode: %v", err)
	}
	if len(vrDetail.People) != 1 || vrDetail.People[0].PrimaryImageTag == "" {
		t.Fatalf("expected PrimaryImageTag on actress without avatar file, got %+v", vrDetail.People)
	}

	// 6. Avatar endpoint falls back to movie cover when actress has no avatar file.
	avatarRec := fixture.request(http.MethodGet, "/Items/"+idolGUID+"/Images/Primary", nil, "", nil)
	if avatarRec.Code != http.StatusOK || !bytes.Contains(avatarRec.Body.Bytes(), []byte("kavr-avatar-fallback")) {
		t.Fatalf("avatar fallback status=%d len=%d", avatarRec.Code, avatarRec.Body.Len())
	}

	// 7. VR 女优 lists actress folders and KindVRIdol scopes movies to VR only.
	vrFolderRec := fixture.request(http.MethodGet, "/Items?ParentId="+vrIdolsViewID, nil, token, nil)
	if vrFolderRec.Code != http.StatusOK {
		t.Fatalf("VR 女优 status=%d body=%s", vrFolderRec.Code, vrFolderRec.Body)
	}
	var vrFolders ItemsResult
	if err := json.Unmarshal(vrFolderRec.Body.Bytes(), &vrFolders); err != nil {
		t.Fatalf("VR 女优 decode: %v", err)
	}
	foundVRFolder := false
	for _, item := range vrFolders.Items {
		if item.Id == vrIdolGUID && item.Type == "Folder" && item.IsFolder && item.ChildCount == 1 {
			foundVRFolder = true
		}
	}
	if !foundVRFolder {
		t.Fatalf("missing VR idol folder for actress: %+v", vrFolders.Items)
	}

	vrMoviesRec := fixture.request(http.MethodGet, "/Items?ParentId="+vrIdolGUID, nil, token, nil)
	var vrMovies ItemsResult
	if err := json.Unmarshal(vrMoviesRec.Body.Bytes(), &vrMovies); err != nil {
		t.Fatalf("VR idol movies decode: %v", err)
	}
	if vrMovies.TotalRecordCount != 1 || vrMovies.Items[0].SortName != "KAVR-528" {
		t.Fatalf("VR idol movies=%+v, want KAVR-528 only", vrMovies)
	}

	allMoviesRec := fixture.request(http.MethodGet, "/Items?ParentId="+allIdolsViewID, nil, token, nil)
	var allIdols ItemsResult
	if err := json.Unmarshal(allMoviesRec.Body.Bytes(), &allIdols); err != nil {
		t.Fatalf("全部女优 decode: %v", err)
	}
	foundAllFolder := false
	for _, item := range allIdols.Items {
		if item.Id == idolGUID && item.Type == "Folder" && item.IsFolder && item.ChildCount == 2 {
			foundAllFolder = true
		}
	}
	if !foundAllFolder {
		t.Fatalf("missing all-idol folder for actress: %+v", allIdols.Items)
	}

	idolMoviesRec := fixture.request(http.MethodGet, "/Items?ParentId="+idolGUID, nil, token, nil)
	var idolMovies ItemsResult
	if err := json.Unmarshal(idolMoviesRec.Body.Bytes(), &idolMovies); err != nil {
		t.Fatalf("idol movies decode: %v", err)
	}
	if idolMovies.TotalRecordCount != 2 {
		t.Fatalf("all idol movies total=%d, want 2", idolMovies.TotalRecordCount)
	}
}
