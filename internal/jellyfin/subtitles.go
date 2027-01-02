package jellyfin

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"javboss/internal/models"
	"javboss/internal/subtitle"
)

// ExternalSubtitle describes a local sidecar or cached subtitle exposed via Jellyfin.
type ExternalSubtitle struct {
	Index    int
	Path     string
	Codec    string
	Language string
	Title    string
	Default  bool
}

var (
	subtitleSuffixes = []struct {
		suffix string
		lang   string
		title  string
	}{
		{".zh-CN", "zho", "简体中文"},
		{".zh-TW", "zho", "繁體中文"},
		{".zh", "zho", "中文"},
		{".chs", "zho", "简体中文"},
		{".cht", "zho", "繁體中文"},
		{".chi", "zho", "中文"},
		{".en", "eng", "English"},
		{".ja", "jpn", "日本語"},
		{"", "und", "外挂字幕"},
	}
	subtitleExts = []string{".srt", ".ass", ".ssa", ".vtt"}
)

// DiscoverSubtitles locates local sidecar and cached JavBoss subtitles without invoking network providers.
func DiscoverSubtitles(ctx context.Context, video *models.Video, videoPath, dataDir string, languages []string, startIndex int) []ExternalSubtitle {
	if video == nil || videoPath == "" {
		return nil
	}
	var subs []ExternalSubtitle
	seen := make(map[string]struct{})
	add := func(path, codec, lang, title string) {
		clean := filepath.Clean(path)
		if _, dup := seen[strings.ToLower(clean)]; dup {
			return
		}
		info, err := os.Stat(clean)
		if err != nil || !info.Mode().IsRegular() || info.Size() > subtitle.MaxBytes {
			return
		}
		seen[strings.ToLower(clean)] = struct{}{}
		subs = append(subs, ExternalSubtitle{
			Index:    startIndex + len(subs),
			Path:     clean,
			Codec:    codec,
			Language: lang,
			Title:    title,
			Default:  len(subs) == 0,
		})
	}

	dir := filepath.Dir(videoPath)
	baseName := strings.TrimSuffix(filepath.Base(videoPath), filepath.Ext(videoPath))
	if entries, err := os.ReadDir(dir); err == nil {
		entryMap := make(map[string]string, len(entries))
		for _, entry := range entries {
			if !entry.IsDir() {
				entryMap[strings.ToLower(entry.Name())] = filepath.Join(dir, entry.Name())
			}
		}
		for _, suffix := range subtitleSuffixes {
			for _, ext := range subtitleExts {
				target := strings.ToLower(baseName + suffix.suffix + ext)
				if fullPath, ok := entryMap[target]; ok {
					codec := strings.TrimPrefix(ext, ".")
					title := suffix.title
					add(fullPath, codec, suffix.lang, title)
				}
			}
		}
	}

	if dataDir != "" && video.Jav != nil {
		code := strings.TrimSpace(video.Jav.Code)
		if code != "" && !subtitle.IsSplit(code, video.Filename) {
			if len(languages) == 0 {
				languages = []string{"zh-CN", "zh-TW"}
			}
			svc := subtitle.NewService()
			cached, err := svc.Cached(ctx, subtitle.Request{
				Query:     subtitle.Query{Code: code},
				CacheDir:  filepath.Join(dataDir, "subtitles"),
				Languages: languages,
			})
			if err == nil && cached != nil && cached.Path != "" {
				codec := strings.TrimPrefix(strings.ToLower(filepath.Ext(cached.Path)), ".")
				if codec == "" {
					codec = "srt"
				}
				title := "中文 (缓存)"
				if cached.Language == "zh-TW" {
					title = "繁體中文 (缓存)"
				}
				add(cached.Path, codec, "zho", title)
			}
		}
	}

	return subs
}

// ServeSubtitle serves a discovered subtitle file, converting SRT to WebVTT with offset when requested.
func ServeSubtitle(w http.ResponseWriter, r *http.Request, sub ExternalSubtitle, format string, offsetMS int64) {
	info, err := os.Stat(sub.Path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > subtitle.MaxBytes {
		writeJSON(w, http.StatusNotFound, map[string]any{})
		return
	}
	data, err := os.ReadFile(sub.Path)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{})
		return
	}
	target := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(format), "."))
	if target == "vtt" && sub.Codec == "srt" {
		converted, convErr := subtitle.WebVTTWithOffset(data, offsetMS)
		if convErr == nil {
			data = converted
		}
	}
	contentType := subtitleMimeType(target, sub.Codec)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func subtitleMimeType(format, fallbackCodec string) string {
	codec := format
	if codec == "" {
		codec = fallbackCodec
	}
	switch codec {
	case "vtt":
		return "text/vtt; charset=utf-8"
	case "ass", "ssa":
		return "text/x-ssa; charset=utf-8"
	default:
		return "application/x-subrip; charset=utf-8"
	}
}
