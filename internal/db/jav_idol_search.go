package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"javboss/internal/models"
	"javboss/internal/util"

	"github.com/mozillazg/go-pinyin"
	"gorm.io/gorm"
)

// VisibleIdolMatch represents an actress with at least one visible active work.
type VisibleIdolMatch struct {
	ID          int64
	Name        string
	ChineseName string
	RomanName   string
	Aliases     []string
	WorkCount   int64
}

func (store *Store) buildVisibleVRIdolWorkCountQuery(ctx context.Context) *gorm.DB {
	vrJavs := store.buildJavFilter(ctx, nil, nil, "", "", nil, JavSearchFilters{
		StudioID: -1,
		VROnly:   true,
	}).Select("DISTINCT jav.id")
	return store.conn.WithContext(ctx).
		Table("jav_idol_map jim").
		Select("jim.jav_idol_id, COUNT(DISTINCT jim.jav_id) AS work_count").
		Joins("JOIN (?) vr_javs ON vr_javs.id = jim.jav_id", vrJavs).
		Group("jim.jav_idol_id")
}

// CountVisibleJavIdols returns the number of idols with at least one visible work
// (or at least one visible VR work when vrOnly is true).
func (store *Store) CountVisibleJavIdols(ctx context.Context, vrOnly bool) (int64, error) {
	var counts *gorm.DB
	if vrOnly {
		counts = store.buildVisibleVRIdolWorkCountQuery(ctx)
	} else {
		counts = store.buildVisibleIdolWorkCountQuery(ctx, nil)
	}
	var total int64
	if err := store.conn.WithContext(ctx).
		Table("(?) idol_counts", counts).
		Count(&total).Error; err != nil {
		return 0, fmt.Errorf("count visible jav idols: %w", err)
	}
	return total, nil
}

// SearchVisibleJavIdols lists visible idols ordered by work count descending.
// Non-empty search matches primary name, Chinese name, Romaji, aliases,
// Simplified/Traditional variants, full pinyin, and pinyin initials.
func (store *Store) SearchVisibleJavIdols(ctx context.Context, search string, vrOnly bool) ([]VisibleIdolMatch, error) {
	var counts *gorm.DB
	if vrOnly {
		counts = store.buildVisibleVRIdolWorkCountQuery(ctx)
	} else {
		counts = store.buildVisibleIdolWorkCountQuery(ctx, nil)
	}

	type idolRow struct {
		ID          int64  `gorm:"column:id"`
		Name        string `gorm:"column:name"`
		ChineseName string `gorm:"column:chinese_name"`
		RomanName   string `gorm:"column:roman_name"`
		WorkCount   int64  `gorm:"column:work_count"`
		Aliases     string `gorm:"column:aliases"`
	}
	var rows []idolRow
	if err := store.conn.WithContext(ctx).
		Table("jav_idol ji").
		Select(`ji.id, ji.name, ji.chinese_name, ji.roman_name,
			idol_work_counts.work_count,
			(SELECT GROUP_CONCAT(jia.alias, char(10)) FROM jav_idol_alias jia WHERE jia.jav_idol_id = ji.id) AS aliases`).
		Joins("JOIN (?) idol_work_counts ON idol_work_counts.jav_idol_id = ji.id", counts).
		Order("idol_work_counts.work_count DESC, ji.name ASC, ji.id ASC").
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("search visible jav idols: %w", err)
	}

	trimmed := strings.TrimSpace(search)
	qRaw := strings.ToLower(trimmed)
	qSimp := strings.ToLower(util.SimplifyChineseName(trimmed))
	qCompact := removeWhitespace(qRaw)
	pureASCII := isPureASCIILetters(qCompact)

	readings := make(map[rune]string)
	results := make([]VisibleIdolMatch, 0, len(rows))
	for _, row := range rows {
		var aliases []string
		if row.Aliases != "" {
			for _, alias := range strings.Split(row.Aliases, "\n") {
				if clean := strings.TrimSpace(alias); clean != "" {
					aliases = append(aliases, clean)
				}
			}
		}
		if trimmed != "" && !matchesIdolQuery(row.Name, row.ChineseName, row.RomanName, aliases, qRaw, qSimp, qCompact, pureASCII, readings) {
			continue
		}
		results = append(results, VisibleIdolMatch{
			ID:          row.ID,
			Name:        row.Name,
			ChineseName: row.ChineseName,
			RomanName:   row.RomanName,
			Aliases:     aliases,
			WorkCount:   row.WorkCount,
		})
	}
	return results, nil
}

// GetJavTag loads a single JAV tag by ID with SimplifiedName populated.
func (store *Store) GetJavTag(ctx context.Context, tagID int64) (*models.JavTag, error) {
	if tagID <= 0 {
		return nil, errors.New("tag id must be positive")
	}
	var tag models.JavTag
	err := store.conn.WithContext(ctx).First(&tag, tagID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("get jav tag: %w", err)
	}
	tag.SimplifiedName = util.SimplifyChineseName(tag.Name)
	return &tag, nil
}

func matchesIdolQuery(name, chineseName, romanName string, aliases []string, qRaw, qSimp, qCompact string, pureASCII bool, readings map[rune]string) bool {
	candidates := make([]string, 0, 3+len(aliases))
	for _, cand := range []string{name, chineseName, romanName} {
		if strings.TrimSpace(cand) != "" {
			candidates = append(candidates, cand)
		}
	}
	candidates = append(candidates, aliases...)

	for _, cand := range candidates {
		lower := strings.ToLower(cand)
		if strings.Contains(lower, qRaw) {
			return true
		}
		if !pureASCII && qSimp != "" && strings.Contains(strings.ToLower(util.SimplifyChineseName(cand)), qSimp) {
			return true
		}
		if pureASCII && len(qCompact) >= 2 && strings.Contains(removeWhitespace(lower), qCompact) {
			return true
		}
		if pureASCII && len(qCompact) >= 3 && hasNonASCIIRune(cand) {
			fullPinyin, initials := candidatePinyin(cand, readings)
			if strings.Contains(fullPinyin, qCompact) || strings.HasPrefix(initials, qCompact) {
				return true
			}
		}
	}
	return false
}

func candidatePinyin(text string, readings map[rune]string) (full, initials string) {
	var fullBuf, initBuf strings.Builder
	for _, r := range text {
		if r < 128 {
			continue
		}
		reading, ok := readings[r]
		if !ok {
			if syllables := pinyin.SinglePinyin(r, pinyin.Args{Style: pinyin.Normal}); len(syllables) > 0 {
				reading = syllables[0]
			}
			readings[r] = reading
		}
		if reading != "" {
			fullBuf.WriteString(reading)
			initBuf.WriteByte(reading[0])
		}
	}
	return fullBuf.String(), initBuf.String()
}

func removeWhitespace(text string) string {
	var buf strings.Builder
	buf.Grow(len(text))
	for _, r := range text {
		if !unicode.IsSpace(r) {
			buf.WriteRune(r)
		}
	}
	return buf.String()
}

func isPureASCIILetters(text string) bool {
	if text == "" {
		return false
	}
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if ch < 'a' || ch > 'z' {
			return false
		}
	}
	return true
}

func hasNonASCIIRune(text string) bool {
	for _, r := range text {
		if r >= 128 {
			return true
		}
	}
	return false
}
