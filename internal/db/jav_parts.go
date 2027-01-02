package db

import (
	"context"
	"fmt"
	"strings"
	"time"

	"javboss/internal/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const sqliteBatchSize = 500

// JavPart represents one active video location belonging to a JAV record,
// annotated with its 1-based position and total part count within that JAV.
type JavPart struct {
	Jav       models.Jav
	Video     models.Video
	PartIndex int
	PartCount int
}

// JavPartFilter applies optional SQL-level item filters to SearchJavParts
// while preserving multi-part numbering across each JAV's active locations.
type JavPartFilter struct {
	Years             []int
	FavoriteOnly      bool
	Played            *bool
	RestrictLocations bool
	LocationIDs       []int64
}

// JavLocationPartInfo records a location's 1-based part order within its JAV.
type JavLocationPartInfo struct {
	PartIndex int
	PartCount int
}

func chunkInt64s(ids []int64, size int) [][]int64 {
	if len(ids) == 0 || size <= 0 {
		return nil
	}
	chunks := make([][]int64, 0, (len(ids)+size-1)/size)
	for start := 0; start < len(ids); start += size {
		chunks = append(chunks, ids[start:min(start+size, len(ids))])
	}
	return chunks
}

func applyChunkedIn(query *gorm.DB, column string, ids []int64) *gorm.DB {
	chunks := chunkInt64s(ids, sqliteBatchSize)
	if len(chunks) == 0 {
		return query
	}
	if len(chunks) == 1 {
		return query.Where(column+" IN ?", chunks[0])
	}
	clauses := make([]string, len(chunks))
	args := make([]any, len(chunks))
	for i, chunk := range chunks {
		clauses[i] = column + " IN ?"
		args[i] = chunk
	}
	return query.Where("("+strings.Join(clauses, " OR ")+")", args...)
}

func applyJavLevelPartFilter(query *gorm.DB, partFilter JavPartFilter, locFilterIDs []int64) *gorm.DB {
	if partFilter.FavoriteOnly {
		query = query.Where(
			"EXISTS (SELECT 1 FROM jav_favorite_map jfm_fav WHERE jfm_fav.entity_id = jav.id AND jfm_fav.entity_type = ?)",
			JavFavoriteEntityJav,
		)
	}
	if len(partFilter.Years) > 0 {
		clauses := make([]string, 0, len(partFilter.Years))
		args := make([]any, 0, len(partFilter.Years)*2)
		for _, year := range partFilter.Years {
			if year <= 0 {
				continue
			}
			startUnix := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC).Unix()
			endUnix := time.Date(year+1, time.January, 1, 0, 0, 0, 0, time.UTC).Unix()
			clauses = append(clauses, "(jav.release_unix >= ? AND jav.release_unix < ?)")
			args = append(args, startUnix, endUnix)
		}
		if len(clauses) > 0 {
			query = query.Where("("+strings.Join(clauses, " OR ")+")", args...)
		}
	}
	if partFilter.RestrictLocations && len(locFilterIDs) > 0 {
		chunks := chunkInt64s(locFilterIDs, sqliteBatchSize)
		clauses := make([]string, len(chunks))
		args := make([]any, len(chunks))
		for i, chunk := range chunks {
			clauses[i] = "vl_res.id IN ?"
			args[i] = chunk
		}
		query = query.Where(
			"jav.id IN (SELECT DISTINCT vl_res.jav_id FROM video_location vl_res WHERE ("+strings.Join(clauses, " OR ")+") AND vl_res.jav_id IS NOT NULL)",
			args...,
		)
	}
	return query
}

func buildPartOrder(sort, partTieBreak string, seed *int64) (string, clause.Expr, bool) {
	order := "jav.created_at DESC, jav.id DESC, " + partTieBreak
	switch sort {
	case "code", "code_asc":
		return "jav.code ASC, jav.id ASC, " + partTieBreak, clause.Expr{}, false
	case "code_desc":
		return "jav.code DESC, jav.id DESC, " + partTieBreak, clause.Expr{}, false
	case "duration", "duration_desc":
		return "jav.duration_min DESC, jav.created_at DESC, jav.id DESC, " + partTieBreak, clause.Expr{}, false
	case "duration_asc":
		return "jav.duration_min ASC, jav.created_at ASC, jav.id ASC, " + partTieBreak, clause.Expr{}, false
	case "watched", "watched_desc", "play_count", "play_count_desc":
		return "jav.watched_ms DESC, jav.created_at DESC, jav.id DESC, " + partTieBreak, clause.Expr{}, false
	case "watched_asc", "play_count_asc":
		return "jav.watched_ms ASC, jav.created_at ASC, jav.id ASC, " + partTieBreak, clause.Expr{}, false
	case "release", "release_desc":
		return "jav.release_unix IS NULL, jav.release_unix DESC, jav.code ASC, jav.id ASC, " + partTieBreak, clause.Expr{}, false
	case "release_asc":
		return "jav.release_unix IS NULL, jav.release_unix ASC, jav.code ASC, jav.id ASC, " + partTieBreak, clause.Expr{}, false
	case "favorite_rating", "favorite_rating_desc":
		return "jav.favorite_rating DESC, jav.created_at DESC, jav.id DESC, " + partTieBreak, clause.Expr{}, false
	case "favorite_rating_asc":
		return "jav.favorite_rating = 0 ASC, jav.favorite_rating ASC, jav.created_at DESC, jav.id DESC, " + partTieBreak, clause.Expr{}, false
	case "recent_asc":
		return "jav.created_at ASC, jav.id ASC, " + partTieBreak, clause.Expr{}, false
	case "random":
		effectiveSeed := int64(0)
		if seed != nil && *seed > 0 {
			effectiveSeed = *seed
		} else {
			effectiveSeed = time.Now().UnixNano()
			if effectiveSeed == 0 {
				effectiveSeed = 1
			}
		}
		return "", clause.Expr{
			SQL:  "stable_random_rank(jav.id, ?), jav.id, " + partTieBreak,
			Vars: []any{effectiveSeed},
		}, true
	case "recent", "":
		return order, clause.Expr{}, false
	default:
		return order, clause.Expr{}, false
	}
}

func (store *Store) applyPartLevelFilters(query *gorm.DB, partFilter JavPartFilter, locFilterIDs []int64) *gorm.DB {
	if partFilter.RestrictLocations {
		query = applyChunkedIn(query, "part_rows.location_id", locFilterIDs)
	}
	if partFilter.Played != nil {
		if *partFilter.Played {
			query = query.Where("(COALESCE(part_rows.video_watched_ms, 0) > 0 OR COALESCE(part_rows.video_play_count, 0) > 0 OR (part_rows.part_count <= 1 AND COALESCE(jav.watched_ms, 0) > 0))")
		} else {
			query = query.Where("(COALESCE(part_rows.video_watched_ms, 0) <= 0 AND COALESCE(part_rows.video_play_count, 0) <= 0 AND (part_rows.part_count > 1 OR COALESCE(jav.watched_ms, 0) <= 0))")
		}
	}
	return query
}

func (store *Store) loadHydratedJavs(ctx context.Context, javIDs []int64) ([]models.Jav, error) {
	if len(javIDs) == 0 {
		return nil, nil
	}
	javs := make([]models.Jav, 0, len(javIDs))
	for _, chunk := range chunkInt64s(javIDs, sqliteBatchSize) {
		var batch []models.Jav
		if err := store.conn.WithContext(ctx).
			Preload("Studio").
			Preload("Idols").
			Preload("Series").
			Where("id IN ?", chunk).
			Find(&batch).Error; err != nil {
			return nil, fmt.Errorf("load jav part metadata: %w", err)
		}
		javs = append(javs, batch...)
	}
	if err := store.attachVisibleJavTags(ctx, javs); err != nil {
		return nil, err
	}
	if err := store.attachJavFavoriteCounts(ctx, javs); err != nil {
		return nil, err
	}
	return javs, nil
}

// SearchJavParts lists active JAV video locations using the same filter set as
// SearchJavWithPrefixFilters while keeping parts of each JAV contiguous and
// ordered by filename (case-insensitive ASCII) then location ID.
func (store *Store) SearchJavParts(ctx context.Context, idolIDs []int64, tagIDs []int64, search, prefix, sort string, limit, offset int, seed *int64, directoryIDs []int64, filters JavSearchFilters, partFilters ...JavPartFilter) ([]JavPart, int64, error) {
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	var partFilter JavPartFilter
	if len(partFilters) > 0 {
		partFilter = partFilters[0]
	}
	var locFilterIDs []int64
	if partFilter.RestrictLocations {
		locFilterIDs = uniqueInt64s(partFilter.LocationIDs)
		if len(locFilterIDs) == 0 {
			return []JavPart{}, 0, nil
		}
	}

	idolIDs = uniqueInt64s(idolIDs)
	tagIDs = uniqueInt64s(tagIDs)
	search = strings.TrimSpace(search)
	prefix = normalizeJavCodePrefix(prefix)
	sort = strings.ToLower(strings.TrimSpace(sort))

	type partRow struct {
		LocationID int64 `gorm:"column:location_id"`
		JavID      int64 `gorm:"column:jav_id"`
		PartIndex  int   `gorm:"column:part_index"`
		PartCount  int   `gorm:"column:part_count"`
	}

	var total int64
	var rows []partRow
	needsPartLevelFilter := partFilter.Played != nil || partFilter.RestrictLocations
	if !needsPartLevelFilter {
		countMatched := applyJavLevelPartFilter(store.buildJavFilter(ctx, idolIDs, tagIDs, search, prefix, directoryIDs, filters), partFilter, locFilterIDs).Select("DISTINCT jav.id")
		countBase := store.conn.WithContext(ctx).
			Table("(?) matched", countMatched).
			Joins("JOIN video_location vl ON vl.jav_id = matched.id").
			Joins("JOIN directory d ON d.id = vl.directory_id").
			Joins("JOIN video v ON v.id = vl.video_id").
			Where(activeDirectoryWhereSQL("d"))
		countBase = applyDirectoryFilter(countBase, "vl", directoryIDs)
		if err := countBase.Count(&total).Error; err != nil {
			return nil, 0, fmt.Errorf("count jav parts: %w", err)
		}

		pageMatched := applyJavLevelPartFilter(store.buildJavFilter(ctx, idolIDs, tagIDs, search, prefix, directoryIDs, filters), partFilter, locFilterIDs).Select("DISTINCT jav.id")
		pageBase := store.conn.WithContext(ctx).
			Table("(?) matched", pageMatched).
			Joins("JOIN jav ON jav.id = matched.id").
			Joins("JOIN video_location vl ON vl.jav_id = matched.id").
			Joins("JOIN directory d ON d.id = vl.directory_id").
			Joins("JOIN video v ON v.id = vl.video_id").
			Where(activeDirectoryWhereSQL("d"))
		pageBase = applyDirectoryFilter(pageBase, "vl", directoryIDs)

		order, orderExpr, useExpr := buildPartOrder(sort, "vl.filename COLLATE NOCASE ASC, vl.id ASC", seed)
		query := pageBase.
			Select(`vl.id AS location_id,
				vl.jav_id AS jav_id,
				ROW_NUMBER() OVER (PARTITION BY vl.jav_id ORDER BY vl.filename COLLATE NOCASE ASC, vl.id ASC) AS part_index,
				COUNT(*) OVER (PARTITION BY vl.jav_id) AS part_count`).
			Limit(limit).
			Offset(offset)
		if useExpr {
			query = query.Order(clause.OrderBy{Expression: orderExpr})
		} else {
			query = query.Order(order)
		}
		if err := query.Scan(&rows).Error; err != nil {
			return nil, 0, fmt.Errorf("list jav parts: %w", err)
		}
	} else {
		// Compute part numbering across all active locations before filtering by
		// individual location attributes (played state or resume location IDs).
		buildAllPartsSubquery := func() *gorm.DB {
			matched := applyJavLevelPartFilter(store.buildJavFilter(ctx, idolIDs, tagIDs, search, prefix, directoryIDs, filters), partFilter, locFilterIDs).Select("DISTINCT jav.id")
			subquery := store.conn.WithContext(ctx).
				Table("(?) matched", matched).
				Joins("JOIN video_location vl ON vl.jav_id = matched.id").
				Joins("JOIN directory d ON d.id = vl.directory_id").
				Joins("JOIN video v ON v.id = vl.video_id").
				Where(activeDirectoryWhereSQL("d"))
			return applyDirectoryFilter(subquery, "vl", directoryIDs).
				Select(`vl.id AS location_id,
					vl.jav_id AS jav_id,
					vl.filename AS filename,
					v.watched_ms AS video_watched_ms,
					v.play_count AS video_play_count,
					ROW_NUMBER() OVER (PARTITION BY vl.jav_id ORDER BY vl.filename COLLATE NOCASE ASC, vl.id ASC) AS part_index,
					COUNT(*) OVER (PARTITION BY vl.jav_id) AS part_count`)
		}

		countBase := store.applyPartLevelFilters(
			store.conn.WithContext(ctx).
				Table("(?) part_rows", buildAllPartsSubquery()).
				Joins("JOIN jav ON jav.id = part_rows.jav_id"),
			partFilter,
			locFilterIDs,
		)
		if err := countBase.Count(&total).Error; err != nil {
			return nil, 0, fmt.Errorf("count filtered jav parts: %w", err)
		}

		pageBase := store.applyPartLevelFilters(
			store.conn.WithContext(ctx).
				Table("(?) part_rows", buildAllPartsSubquery()).
				Joins("JOIN jav ON jav.id = part_rows.jav_id"),
			partFilter,
			locFilterIDs,
		)
		order, orderExpr, useExpr := buildPartOrder(sort, "part_rows.filename COLLATE NOCASE ASC, part_rows.location_id ASC", seed)
		query := pageBase.
			Select("part_rows.location_id, part_rows.jav_id, part_rows.part_index, part_rows.part_count").
			Limit(limit).
			Offset(offset)
		if useExpr {
			query = query.Order(clause.OrderBy{Expression: orderExpr})
		} else {
			query = query.Order(order)
		}
		if err := query.Scan(&rows).Error; err != nil {
			return nil, 0, fmt.Errorf("list filtered jav parts: %w", err)
		}
	}

	if len(rows) == 0 {
		return []JavPart{}, total, nil
	}

	javIDs := make([]int64, 0, len(rows))
	locIDs := make([]int64, 0, len(rows))
	seenJavs := make(map[int64]struct{}, len(rows))
	for _, row := range rows {
		locIDs = append(locIDs, row.LocationID)
		if _, exists := seenJavs[row.JavID]; !exists {
			seenJavs[row.JavID] = struct{}{}
			javIDs = append(javIDs, row.JavID)
		}
	}

	javs, err := store.loadHydratedJavs(ctx, javIDs)
	if err != nil {
		return nil, 0, err
	}
	javByID := make(map[int64]models.Jav, len(javs))
	for _, jav := range javs {
		javByID[jav.ID] = jav
	}

	locations := make([]models.VideoLocation, 0, len(locIDs))
	for _, chunk := range chunkInt64s(locIDs, sqliteBatchSize) {
		var batch []models.VideoLocation
		if err := store.conn.WithContext(ctx).
			Model(&models.VideoLocation{}).
			Where("id IN ?", chunk).
			Preload("DirectoryRef").
			Preload("Video").
			Preload("Video.Tags").
			Find(&batch).Error; err != nil {
			return nil, 0, fmt.Errorf("load jav part locations: %w", err)
		}
		locations = append(locations, batch...)
	}
	locByID := make(map[int64]models.VideoLocation, len(locations))
	for _, loc := range locations {
		locByID[loc.ID] = loc
	}

	parts := make([]JavPart, 0, len(rows))
	for _, row := range rows {
		jav, hasJav := javByID[row.JavID]
		loc, hasLoc := locByID[row.LocationID]
		if !hasJav || !hasLoc || loc.Video.ID == 0 {
			continue
		}
		javCopy := jav
		video := videoFromLocation(loc)
		video.Jav = &javCopy
		javCopy.Videos = []models.Video{video}
		parts = append(parts, JavPart{
			Jav:       javCopy,
			Video:     video,
			PartIndex: row.PartIndex,
			PartCount: row.PartCount,
		})
	}
	return parts, total, nil
}

// HydrateVideosJavMetadata enriches JAV-linked videos in place with Studio,
// Idols, Series, visible Tags, and FavoriteCount metadata.
func (store *Store) HydrateVideosJavMetadata(ctx context.Context, videos []models.Video) error {
	seen := make(map[int64]struct{})
	javIDs := make([]int64, 0)
	for i := range videos {
		if videos[i].JavID == nil || *videos[i].JavID <= 0 {
			continue
		}
		javID := *videos[i].JavID
		if _, exists := seen[javID]; exists {
			continue
		}
		seen[javID] = struct{}{}
		javIDs = append(javIDs, javID)
	}
	if len(javIDs) == 0 {
		return nil
	}
	javs, err := store.loadHydratedJavs(ctx, javIDs)
	if err != nil {
		return err
	}
	javByID := make(map[int64]models.Jav, len(javs))
	for _, jav := range javs {
		javByID[jav.ID] = jav
	}
	for i := range videos {
		if videos[i].JavID == nil || *videos[i].JavID <= 0 {
			continue
		}
		if jav, exists := javByID[*videos[i].JavID]; exists {
			javCopy := jav
			videos[i].Jav = &javCopy
		}
	}
	return nil
}

// GetJavLocationPartInfo returns 1-based part order and total active part count
// for each JAV-linked video location in videos.
func (store *Store) GetJavLocationPartInfo(ctx context.Context, videos []models.Video) (map[int64]JavLocationPartInfo, error) {
	result := make(map[int64]JavLocationPartInfo)
	seen := make(map[int64]struct{})
	javIDs := make([]int64, 0)
	for _, video := range videos {
		if video.JavID == nil || *video.JavID <= 0 {
			continue
		}
		if _, exists := seen[*video.JavID]; exists {
			continue
		}
		seen[*video.JavID] = struct{}{}
		javIDs = append(javIDs, *video.JavID)
	}
	if len(javIDs) == 0 {
		return result, nil
	}

	type locRow struct {
		JavID      int64 `gorm:"column:jav_id"`
		LocationID int64 `gorm:"column:location_id"`
	}
	var rows []locRow
	for _, chunk := range chunkInt64s(javIDs, sqliteBatchSize) {
		var batch []locRow
		if err := store.conn.WithContext(ctx).
			Table("video_location vl").
			Select("vl.jav_id AS jav_id, vl.id AS location_id").
			Joins("JOIN directory d ON d.id = vl.directory_id").
			Joins("JOIN video v ON v.id = vl.video_id").
			Where("vl.jav_id IN ?", chunk).
			Where(activeDirectoryWhereSQL("d")).
			Order("vl.jav_id ASC, vl.filename COLLATE NOCASE ASC, vl.id ASC").
			Scan(&batch).Error; err != nil {
			return nil, fmt.Errorf("load jav location part info: %w", err)
		}
		rows = append(rows, batch...)
	}

	grouped := make(map[int64][]int64, len(javIDs))
	for _, row := range rows {
		grouped[row.JavID] = append(grouped[row.JavID], row.LocationID)
	}
	for _, locIDs := range grouped {
		total := len(locIDs)
		for idx, locID := range locIDs {
			result[locID] = JavLocationPartInfo{
				PartIndex: idx + 1,
				PartCount: total,
			}
		}
	}
	return result, nil
}
