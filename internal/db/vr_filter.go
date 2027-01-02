package db

import (
	"fmt"

	"gorm.io/gorm"
)

func vrLocationSQL(locAlias, dirAlias string) string {
	return fmt.Sprintf(`(
		UPPER(%[1]s.filename) LIKE '%%180!_LR%%' ESCAPE '!' OR
		UPPER(%[1]s.filename) LIKE '%%180!_TB%%' ESCAPE '!' OR
		UPPER(%[1]s.filename) LIKE '%%180X180%%' OR
		UPPER(%[1]s.filename) LIKE '%%360!_LR%%' ESCAPE '!' OR
		UPPER(%[1]s.filename) LIKE '%%360!_TB%%' ESCAPE '!' OR
		UPPER(%[1]s.filename) LIKE '%%FISHEYE%%' OR
		UPPER(%[1]s.filename) LIKE '%%MKX200%%' OR
		UPPER(%[1]s.filename) LIKE '%%VRCA220%%' OR
		UPPER(%[1]s.filename) LIKE '%%VR180%%' OR
		UPPER(%[1]s.filename) LIKE '%%VR360%%' OR
		UPPER(%[1]s.filename) LIKE '%%!_LR.%%' ESCAPE '!' OR
		UPPER(%[1]s.filename) LIKE '%%!_SBS%%' ESCAPE '!' OR
		UPPER(%[1]s.filename) LIKE '%%-SBS%%' OR
		UPPER(%[1]s.filename) LIKE '%%!_3DH%%' ESCAPE '!' OR
		UPPER(%[1]s.filename) LIKE '%%!_3DV%%' ESCAPE '!' OR
		(UPPER(%[1]s.filename) LIKE 'VR%%-%%' AND UPPER(%[1]s.filename) NOT LIKE 'VRTM-%%') OR
		UPPER(%[1]s.filename) LIKE '%%VR-%%' OR
		UPPER(%[1]s.relative_path) LIKE '%%/VR/%%' OR
		UPPER(%[1]s.relative_path) LIKE '%%\VR\%%' OR
		UPPER(%[1]s.relative_path) LIKE 'VR/%%' OR
		UPPER(%[1]s.relative_path) LIKE 'VR\%%' OR
		UPPER(%[2]s.path) = 'VR' OR
		UPPER(%[2]s.path) LIKE '%%/VR' OR
		UPPER(%[2]s.path) LIKE '%%\VR' OR
		UPPER(%[2]s.path) LIKE '%%/VR/%%' OR
		UPPER(%[2]s.path) LIKE '%%\VR\%%'
	)`, locAlias, dirAlias)
}

func vrTagMatchSQL(alias string) string {
	return fmt.Sprintf(`(%[1]s.name GLOB '*VR*' OR LOWER(TRIM(%[1]s.name)) = 'vr' OR LOWER(%[1]s.name) LIKE 'vr %%' OR LOWER(%[1]s.name) LIKE '%% vr' OR LOWER(%[1]s.name) LIKE '%% vr %%')`, alias)
}

func applyJavVRFilter(query *gorm.DB, visibleTagProviders []int, directoryIDs []int64) *gorm.DB {
	locCond := vrLocationSQL("vl_vr", "d_vr")
	activeCond := activeDirectoryWhereSQL("d_vr") + directoryFilterSQL("vl_vr", directoryIDs)
	tagCond := vrTagMatchSQL("jt_vr")
	return query.Where(
		`((UPPER(jav.code) LIKE 'VR%' AND UPPER(jav.code) NOT LIKE 'VRTM-%') OR UPPER(jav.code) LIKE '%VR-%' OR `+
			`EXISTS (SELECT 1 FROM jav_tag_map jtm_vr JOIN jav_tag jt_vr ON jt_vr.id = jtm_vr.jav_tag_id WHERE jtm_vr.jav_id = jav.id AND jtm_vr.provider IN ? AND `+tagCond+`) OR `+
			`EXISTS (SELECT 1 FROM video_location vl_vr JOIN directory d_vr ON d_vr.id = vl_vr.directory_id WHERE vl_vr.jav_id = jav.id AND `+activeCond+` AND `+locCond+`))`,
		visibleTagProviders,
	)
}

func applyVideoVRFilter(query *gorm.DB, filters []VideoFilter) *gorm.DB {
	if len(filters) == 0 || !filters[0].VROnly {
		return query
	}
	locCond := vrLocationSQL("video_location", "directory")
	tagCond := vrTagMatchSQL("t_vr")
	return query.Where(
		`(` + locCond + ` OR EXISTS (SELECT 1 FROM video_tag vt_vr JOIN tag t_vr ON t_vr.id = vt_vr.tag_id WHERE vt_vr.video_id = video_location.video_id AND ` + tagCond + `))`,
	)
}
